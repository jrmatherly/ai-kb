package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	apperrors "github.com/jrmatherly/ai-kb/internal/errors"
	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/redis/go-redis/v9"
)

// clientRegistrationName is sent as client_name during dynamic client
// registration (RFC 7591).
const clientRegistrationName = "AI KB"

// oauthCallbackTimeout bounds token exchange after the browser lands on the
// public callback route. The Gin request context is canceled once the client
// receives the redirect, so CompleteAuthorization must detach from it.
const oauthCallbackTimeout = 60 * time.Second

var errServiceURLChanged = errors.New("the service URL changed during authorization")

// OAuthManager orchestrates the MCP OAuth2 authorization-code flow:
// discovery, dynamic client registration, the authorize redirect, and the
// callback code exchange. Tokens are persisted per (tenant, principal, service);
// the registered client is persisted per (tenant, service) and reused.
type OAuthManager struct {
	repo        interfaces.MCPOAuthRepository
	serviceRepo interfaces.MCPServiceRepository
	states      *oauthStateStore
}

// NewOAuthManager constructs the OAuth manager. rdb may be nil (Lite mode),
// in which case in-flight authorization states are kept in memory.
func NewOAuthManager(
	repo interfaces.MCPOAuthRepository,
	serviceRepo interfaces.MCPServiceRepository,
	rdb *redis.Client,
) *OAuthManager {
	return &OAuthManager{
		repo:        repo,
		serviceRepo: serviceRepo,
		states:      newOAuthStateStore(rdb),
	}
}

// newHandler builds an OAuth handler bound to a service + per-principal token store.
// client is the stored registration, or nil when there is none.
func (m *OAuthManager) newHandler(
	service *types.MCPService, client *types.MCPOAuthClient,
	tenantID uint64, principal types.Principal, redirectURI string,
) (*transport.OAuthHandler, error) {
	if service.URL == nil || *service.URL == "" {
		return nil, fmt.Errorf("MCP service URL is required for OAuth")
	}
	if err := ValidateServiceOutboundURLs(service); err != nil {
		return nil, err
	}
	httpCfg := secutils.DefaultSSRFSafeHTTPClientConfig()
	httpCfg.SameOriginRedirectsOnly = true
	httpCfg.Timeout = 30 * time.Second
	cfg := transport.OAuthConfig{
		RedirectURI:           redirectURI,
		Scopes:                service.AuthConfig.Scopes,
		TokenStore:            newDBTokenStore(m.repo, tenantID, principal, service.ID, *service.URL),
		PKCEEnabled:           true,
		AuthServerMetadataURL: service.AuthConfig.AuthServerMetadataURL,
		HTTPClient:            secutils.NewSSRFSafeHTTPClient(httpCfg),
	}
	if client != nil {
		cfg.ClientID = client.ClientID
		cfg.ClientSecret = client.ClientSecret
		cfg.CredentialsIssuer = client.Issuer
	}
	return newOAuthHandler(cfg, *service.URL), nil
}

// StartAuthorization performs discovery + (one-time) dynamic client
// registration, then returns the authorization URL and an opaque attempt ID.
// redirectURI is the backend callback URL registered with the auth server;
// frontendRedirect is where the callback bounces the browser when finished.
func (m *OAuthManager) StartAuthorization(
	ctx context.Context,
	service *types.MCPService,
	tenantID uint64,
	principal types.Principal,
	redirectURI, frontendRedirect string,
) (authorizationURL, attemptID string, err error) {
	if !service.AuthConfig.IsOAuth() {
		return "", "", fmt.Errorf("MCP service %s does not use OAuth", service.ID)
	}
	principal = principal.Normalize()
	if !principal.Valid() {
		return "", "", fmt.Errorf("principal context is required to authorize OAuth MCP service %s", service.ID)
	}

	frontendRedirect, err = validateFrontendRedirect(frontendRedirect)
	if err != nil {
		return "", "", apperrors.NewBadRequestError(err.Error())
	}

	existing, err := m.repo.GetClient(ctx, tenantID, service.ID)
	if err != nil {
		return "", "", fmt.Errorf("load MCP OAuth client: %w", err)
	}
	h, err := m.newHandler(service, existing, tenantID, principal, redirectURI)
	if err != nil {
		return "", "", apperrors.NewBadRequestError(err.Error())
	}

	// Register a client dynamically if we don't have one yet for this service, or
	// if the service moved to another authorization server.
	metadata, err := h.GetServerMetadata(ctx)
	if err != nil {
		return "", "", apperrors.NewBadGatewayError("authorization server discovery failed: " + err.Error())
	}
	if existing != nil && !sameAuthServer(metadata, existing.Issuer, existing.TokenEndpoint) {
		logAuthServerMismatch(ctx, tenantID, service.ID, metadata, existing.Issuer, existing.TokenEndpoint)
		if discoveryGuessed(metadata) {
			return "", "", apperrors.NewBadGatewayError("authorization server discovery is unavailable")
		}
		existing = nil
	}
	if existing == nil {
		if err := h.RegisterClient(ctx, clientRegistrationName); err != nil {
			return "", "", apperrors.NewBadGatewayError("dynamic client registration failed: " + err.Error())
		}
		clientID := h.GetClientID()
		if clientID == "" {
			return "", "", apperrors.NewBadGatewayError("dynamic client registration returned an empty client_id")
		}
		// The code exchange and later refreshes run with a handler rebuilt
		// from this row, so a secret issued with the client has to be kept.
		if err := m.repo.SaveClient(ctx, &types.MCPOAuthClient{
			TenantID:      tenantID,
			ServiceID:     service.ID,
			ClientID:      clientID,
			ClientSecret:  h.GetClientSecret(),
			RedirectURI:   redirectURI,
			Issuer:        metadata.Issuer,
			TokenEndpoint: metadata.TokenEndpoint,
		}); err != nil {
			// The callback would refuse the consent: it needs this row.
			return "", "", fmt.Errorf("save MCP OAuth client: %w", err)
		}
	}

	verifier, err := transport.GenerateCodeVerifier()
	if err != nil {
		return "", "", fmt.Errorf("failed to generate PKCE verifier: %w", err)
	}
	challenge := transport.GenerateCodeChallenge(verifier)
	state, err := transport.GenerateState()
	if err != nil {
		return "", "", fmt.Errorf("failed to generate state: %w", err)
	}

	authURL, err := h.GetAuthorizationURL(ctx, state, challenge)
	if err != nil {
		return "", "", apperrors.NewBadGatewayError("failed to build authorization URL: " + err.Error())
	}

	if err := m.states.Put(ctx, state, OAuthState{
		TenantID:         tenantID,
		UserID:           principal.StorageID(),
		Principal:        principal,
		ServiceID:        service.ID,
		CodeVerifier:     verifier,
		ClientID:         h.GetClientID(),
		RedirectURI:      redirectURI,
		Issuer:           metadata.Issuer,
		TokenEndpoint:    metadata.TokenEndpoint,
		ServiceURL:       *service.URL,
		FrontendRedirect: frontendRedirect,
	}); err != nil {
		return "", "", fmt.Errorf("failed to persist authorization state: %w", err)
	}

	return authURL, state, nil
}

// StartAuthorizationForService loads the MCP service by ID and starts the
// authorization-code flow, returning the URL the user must open. It is a
// convenience for callers (e.g. IM channels) that only hold a service ID and
// cannot reach the MCP service lookup directly.
func (m *OAuthManager) StartAuthorizationForService(
	ctx context.Context,
	tenantID uint64,
	principal types.Principal,
	serviceID, redirectURI, frontendRedirect string,
) (string, error) {
	service, err := m.serviceRepo.GetByID(ctx, tenantID, serviceID)
	if err != nil {
		return "", fmt.Errorf("failed to load MCP service: %w", err)
	}
	if service == nil {
		return "", fmt.Errorf("MCP service not found")
	}
	authURL, _, err := m.StartAuthorization(ctx, service, tenantID, principal, redirectURI, frontendRedirect)
	return authURL, err
}

// OAuthAuthorizationResult describes the authorization attempt a provider
// callback belonged to.
type OAuthAuthorizationResult struct {
	// FrontendRedirect is where the browser is sent next. It is set even when
	// the callback fails, as soon as the attempt's state has been read.
	FrontendRedirect string
	// TenantID and ServiceID identify the service the attempt authorized.
	TenantID  uint64
	ServiceID string
	// Principal is the identity the token was issued for.
	Principal types.Principal
}

// CompleteAuthorization handles the provider callback: it validates state,
// exchanges the code for tokens (PKCE), and persists the per-user token.
// The result identifies the authorized service and principal so the caller can
// recycle the cached connections the new authorization leaves outdated.
func (m *OAuthManager) CompleteAuthorization(
	ctx context.Context, state, code, iss string,
) (OAuthAuthorizationResult, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthCallbackTimeout)
	defer cancel()

	st, err := m.states.Take(ctx, state)
	if err != nil {
		return OAuthAuthorizationResult{}, err
	}
	frontendRedirect, err := validateFrontendRedirect(st.FrontendRedirect)
	if err != nil {
		return OAuthAuthorizationResult{FrontendRedirect: "/"}, err
	}
	result := OAuthAuthorizationResult{
		FrontendRedirect: frontendRedirect,
		TenantID:         st.TenantID,
		ServiceID:        st.ServiceID,
	}
	principal := st.Principal.Normalize()
	if !principal.Valid() && st.UserID != "" {
		principal = types.Principal{Type: types.PrincipalWebUser, ID: st.UserID}.Normalize()
	}
	if !principal.Valid() {
		return result, fmt.Errorf("principal context is missing from OAuth state")
	}
	result.Principal = principal

	service, err := m.serviceRepo.GetByID(ctx, st.TenantID, st.ServiceID)
	if err != nil {
		return result, fmt.Errorf("failed to load MCP service: %w", err)
	}
	if service == nil {
		return result, fmt.Errorf("MCP service not found")
	}

	client, err := m.repo.GetClient(ctx, st.TenantID, st.ServiceID)
	if err != nil {
		return result, fmt.Errorf("load MCP OAuth client: %w", err)
	}
	h, err := m.newHandler(service, client, st.TenantID, principal, st.RedirectURI)
	if err != nil {
		return result, err
	}
	if st.ServiceURL != *service.URL {
		return result, errServiceURLChanged
	}
	// Re-prime the expected state so the library's CSRF check passes after
	// reconstructing the handler in this separate request.
	h.SetExpectedState(state)
	metadata, err := h.GetServerMetadata(ctx)
	if err != nil {
		return result, fmt.Errorf("token exchange failed: %w", err)
	}
	if !sameAuthServer(metadata, st.Issuer, st.TokenEndpoint) {
		logAuthServerMismatch(ctx, st.TenantID, st.ServiceID, metadata, st.Issuer, st.TokenEndpoint)
		return result, fmt.Errorf("token exchange refused: the authorization server changed during authorization")
	}
	// The client may have been replaced meanwhile, with credentials for another server.
	if st.ClientID != "" && st.ClientID != h.GetClientID() {
		return result, fmt.Errorf("token exchange refused: the OAuth client changed during authorization")
	}
	// RFC 9207: a code that names another issuer must not go to this server. This
	// includes a server without metadata, which can redirect to another one.
	issMissing := iss == "" && metadata.AuthorizationResponseIssParameterSupported
	if issMissing || (iss != "" && iss != metadata.Issuer) {
		logAuthServerMismatch(ctx, st.TenantID, st.ServiceID, metadata, iss, "")
		return result, fmt.Errorf("token exchange refused: the response came from another authorization server")
	}

	if err := h.ProcessAuthorizationResponse(withAuthServer(ctx, metadata), code, state, st.CodeVerifier); err != nil {
		return result, fmt.Errorf("token exchange failed: %w", err)
	}
	recordClientServer(ctx, m.repo, st.TenantID, st.ServiceID, h.GetClientID(), metadata)
	// The service can change during the exchange. The token is then of no use to
	// it, so the user must not be told that the sign-in worked.
	service, err = m.serviceRepo.GetByID(ctx, st.TenantID, st.ServiceID)
	if err != nil {
		return result, fmt.Errorf("failed to reload MCP service: %w", err)
	}
	if service == nil || service.URL == nil || *service.URL != st.ServiceURL {
		return result, errServiceURLChanged
	}
	if err := m.states.CompleteAttempt(ctx, state); err != nil {
		return result, fmt.Errorf("failed to record authorization completion: %w", err)
	}
	// ProcessAuthorizationResponse persists the token via the TokenStore.
	logger.GetLogger(ctx).Infof(
		"MCP OAuth authorized: service=%s principal=%s", st.ServiceID, principal.StorageID(),
	)
	return result, nil
}

// IsAuthorizationAttemptComplete reports whether this exact authorization
// attempt completed for the requested principal and service. A pre-existing
// token must never satisfy a newly opened OAuth popup.
func (m *OAuthManager) IsAuthorizationAttemptComplete(
	ctx context.Context,
	tenantID uint64,
	principal types.Principal,
	serviceID, attemptID string,
) (bool, error) {
	attempt, err := m.states.Attempt(ctx, attemptID)
	if err != nil {
		return false, err
	}
	principal = principal.Normalize()
	attemptPrincipal := attempt.Principal.Normalize()
	if attempt.TenantID != tenantID || attempt.ServiceID != serviceID ||
		attemptPrincipal.Type != principal.Type || attemptPrincipal.ID != principal.ID {
		return false, fmt.Errorf("oauth authorization attempt does not match the current principal or service")
	}
	return attempt.Completed, nil
}

// AuthorizationStatus reports whether the stored access token is usable now,
// or is expired but still has a refresh token that runtime use can rotate.
func (m *OAuthManager) AuthorizationStatus(
	ctx context.Context, tenantID uint64, principal types.Principal, serviceID string,
) (OAuthAuthorizationStatus, error) {
	service, err := m.serviceRepo.GetByID(ctx, tenantID, serviceID)
	if err != nil {
		return OAuthAuthorizationStatus{}, err
	}
	if service == nil || service.URL == nil {
		return tokenStatus(nil, time.Now()), nil
	}
	tok, err := tokenForService(ctx, m.repo, tenantID, principal, serviceID, *service.URL)
	if err != nil {
		return OAuthAuthorizationStatus{}, err
	}
	return tokenStatus(tok, time.Now()), nil
}

// IsAuthorized reports whether the given principal has an access token that is
// usable now. An expired row is not authorization success merely because its
// encrypted token columns remain non-empty.
func (m *OAuthManager) IsAuthorized(
	ctx context.Context, tenantID uint64, principal types.Principal, serviceID string,
) (bool, error) {
	status, err := m.AuthorizationStatus(ctx, tenantID, principal, serviceID)
	if err != nil {
		return false, err
	}
	return status.Authorized, nil
}

// Revoke removes the principal's stored token for the service.
func (m *OAuthManager) Revoke(
	ctx context.Context, tenantID uint64, principal types.Principal, serviceID string,
) error {
	return m.repo.DeleteTokenForPrincipal(ctx, tenantID, principal, serviceID)
}

// validateFrontendRedirect accepts application-relative paths or the explicitly
// configured frontend origin. Request Host/Origin headers are not trusted.
func validateFrontendRedirect(raw string) (string, error) {
	if raw == "" {
		return "/", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Fragment != "" ||
		strings.ContainsAny(raw, "\\\r\n\t") || strings.ContainsAny(u.Path, "\\\r\n\t") {
		return "", fmt.Errorf("invalid frontend_redirect")
	}
	if u.IsAbs() || u.Host != "" {
		trusted, err := url.Parse(strings.TrimSpace(os.Getenv("APP_EXTERNAL_URL")))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || trusted.Host == "" ||
			!strings.EqualFold(u.Scheme, trusted.Scheme) || !strings.EqualFold(u.Host, trusted.Host) {
			return "", fmt.Errorf("frontend_redirect origin is not configured")
		}
	} else if !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return "", fmt.Errorf("frontend_redirect must be an application-relative path")
	}
	return u.String(), nil
}
