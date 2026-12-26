package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
)

const (
	oauthRefreshSkew       = 30 * time.Second
	oauthRefreshLease      = 45 * time.Second
	oauthRefreshPoll       = 100 * time.Millisecond
	oauthDiscoveryTimeout  = 15 * time.Second // the lease allows this on top of the token request
	oauthStateAuthorized   = "authorized"
	oauthStateRefreshable  = "refreshable"
	oauthStateReauthNeeded = "reauth_required"
)

// OAuthAuthorizationStatus distinguishes a currently usable access token from
// an expired token that can still be refreshed. This prevents a stale database
// row from being presented as an already successful authorization.
type OAuthAuthorizationStatus struct {
	Authorized       bool       `json:"authorized"`
	State            string     `json:"state"`
	RefreshAvailable bool       `json:"refresh_available"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
}

// OAuthReauthorizationRequiredError means no usable access token can be
// recovered without interactive user consent.
type OAuthReauthorizationRequiredError struct {
	Reason string
}

func (e *OAuthReauthorizationRequiredError) Error() string {
	if e.Reason == "" {
		return "MCP OAuth authorization required"
	}
	return "MCP OAuth authorization required: " + e.Reason
}

// OAuthRefreshTemporaryError preserves a token when refresh failed for a
// transient reason. Callers must surface/retry this as an operational failure,
// not open a new consent popup.
type OAuthRefreshTemporaryError struct {
	Err error
}

func (e *OAuthRefreshTemporaryError) Error() string {
	return fmt.Sprintf("MCP OAuth token refresh temporarily failed: %v", e.Err)
}

func (e *OAuthRefreshTemporaryError) Unwrap() error { return e.Err }

// errOAuthNoIssuer is a fault in the authorization server's configuration (RFC
// 8414 requires an issuer). Neither a retry nor a new consent can fix it, so it
// is neither of the two errors above.
var errOAuthNoIssuer = errors.New("the MCP OAuth server metadata does not name an issuer")

type oauthRuntime struct {
	repo          interfaces.MCPOAuthRepository
	tenantID      uint64
	principal     types.Principal
	serviceID     string
	baseURL       string
	cfg           transport.OAuthConfig
	leaseDuration time.Duration
}

func newOAuthRuntime(
	repo interfaces.MCPOAuthRepository,
	tenantID uint64,
	principal types.Principal,
	serviceID, baseURL string,
	cfg transport.OAuthConfig,
) *oauthRuntime {
	leaseDuration := oauthRefreshLease
	if cfg.HTTPClient != nil && cfg.HTTPClient.Timeout > 0 {
		leaseDuration = max(leaseDuration, cfg.HTTPClient.Timeout+oauthDiscoveryTimeout)
	}
	return &oauthRuntime{
		repo:          repo,
		tenantID:      tenantID,
		principal:     principal.Normalize(),
		serviceID:     serviceID,
		baseURL:       baseURL,
		cfg:           cfg,
		leaseDuration: leaseDuration,
	}
}

// newOAuthHandler drops the query and fragment of the service URL, as mcp-go's
// transports do for their own handler: it compares the rest with the resource
// that the server's metadata declares.
func newOAuthHandler(cfg transport.OAuthConfig, serviceURL string) *transport.OAuthHandler {
	h := transport.NewOAuthHandler(cfg)
	if u, err := url.Parse(serviceURL); err == nil {
		u.RawQuery, u.Fragment = "", ""
		serviceURL = u.String()
	}
	h.SetBaseURL(serviceURL)
	return h
}

// discoveryGuessed reports metadata that mcp-go made up because discovery found
// none: the default endpoints under an origin, which it also takes as the issuer.
// A guess is no evidence that the server changed. mcp-go does not export its own
// flag. Real metadata of this exact shape names no other server either.
func discoveryGuessed(metadata *transport.AuthServerMetadata) bool {
	return len(metadata.ResponseTypesSupported) == 0 &&
		metadata.AuthorizationEndpoint == metadata.Issuer+"/authorize" &&
		metadata.TokenEndpoint == metadata.Issuer+"/token" &&
		metadata.RegistrationEndpoint == metadata.Issuer+"/register"
}

// sameAuthServer reports whether discovery still names the server that a row
// recorded. An MCP server can publish metadata that claims another server's
// issuer, so the endpoint that receives the secrets has to match too. Empty
// values were not recorded and match anything.
func sameAuthServer(metadata *transport.AuthServerMetadata, issuer, tokenEndpoint string) bool {
	return (issuer == "" || issuer == metadata.Issuer) &&
		(tokenEndpoint == "" || tokenEndpoint == metadata.TokenEndpoint)
}

// logAuthServerMismatch lets an operator tell a server that moved from one that
// only spells its issuer differently.
func logAuthServerMismatch(
	ctx context.Context, tenantID uint64, serviceID string,
	metadata *transport.AuthServerMetadata, issuer, tokenEndpoint string,
) {
	logger.GetLogger(ctx).Warnf(
		"MCP OAuth server mismatch: tenant=%d service=%s recorded=%s %s discovered=%s %s guessed=%t",
		tenantID, serviceID, secutils.SanitizeForLog(issuer), secutils.SanitizeForLog(tokenEndpoint),
		secutils.SanitizeForLog(metadata.Issuer), secutils.SanitizeForLog(metadata.TokenEndpoint),
		discoveryGuessed(metadata),
	)
}

// refreshHandler builds a handler for one refresh. The transport's own handler
// is shared by parallel calls: a 401 on one of them resets its discovery, and
// mcp-go then drops the token another call has just refreshed, after the server
// has already spent the old refresh token. A handler also keeps the issuer it
// guesses while discovery is down, which must not outlive the outage.
//
// The credentials come from the stored client, not from the one this connection
// was built with: that row is what the server is checked against.
func (r *oauthRuntime) refreshHandler(
	registered *types.MCPOAuthClient, resourceMetadataURL string,
) *transport.OAuthHandler {
	cfg := r.cfg
	cfg.ClientID, cfg.ClientSecret = registered.ClientID, registered.ClientSecret
	cfg.CredentialsIssuer = registered.Issuer
	h := newOAuthHandler(cfg, r.baseURL)
	if resourceMetadataURL != "" {
		// Goes through the 401 path because that one checks the URL's origin.
		h.HandleUnauthorizedResponse(&http.Response{Header: http.Header{
			"Www-Authenticate": {fmt.Sprintf("Bearer resource_metadata=%q", resourceMetadataURL)},
		}})
	}
	return h
}

func tokenStatus(token *types.MCPOAuthToken, now time.Time) OAuthAuthorizationStatus {
	status := OAuthAuthorizationStatus{State: oauthStateReauthNeeded}
	if token == nil || token.AccessToken == "" {
		return status
	}
	status.RefreshAvailable = token.RefreshToken != ""
	if !token.ExpiresAt.IsZero() {
		expiresAt := token.ExpiresAt
		status.ExpiresAt = &expiresAt
	}
	if token.ExpiresAt.IsZero() || token.ExpiresAt.After(now) {
		status.Authorized = true
		status.State = oauthStateAuthorized
		return status
	}
	if status.RefreshAvailable {
		status.State = oauthStateRefreshable
	}
	return status
}

func (r *oauthRuntime) storedToken(ctx context.Context) (*types.MCPOAuthToken, error) {
	return tokenForService(ctx, r.repo, r.tenantID, r.principal, r.serviceID, r.baseURL)
}

// ensureFresh refreshes the stored token when it is about to expire, or always
// with force. resourceMetadataURL is the one a 401 advertised, if any.
func (r *oauthRuntime) ensureFresh(ctx context.Context, force bool, resourceMetadataURL string) error {
	row, err := r.storedToken(ctx)
	if err != nil {
		return fmt.Errorf("load MCP OAuth token: %w", err)
	}
	if row == nil || row.AccessToken == "" {
		return &OAuthReauthorizationRequiredError{Reason: "no token is stored"}
	}
	now := time.Now()
	if !force {
		if row.ExpiresAt.IsZero() || row.ExpiresAt.After(now.Add(oauthRefreshSkew)) {
			return nil
		}
		// Tokens issued without refresh_token remain usable through their actual
		// expiry; the refresh skew must not shorten their lifetime.
		if row.RefreshToken == "" && row.ExpiresAt.After(now) {
			return nil
		}
	}
	if row.RefreshToken == "" {
		_ = r.repo.DeleteTokenForPrincipal(ctx, r.tenantID, r.principal, r.serviceID)
		return &OAuthReauthorizationRequiredError{Reason: "the access token expired and no refresh token is available"}
	}
	return r.refreshWithLease(ctx, row, resourceMetadataURL)
}

func (r *oauthRuntime) refreshWithLease(
	ctx context.Context, observed *types.MCPOAuthToken, resourceMetadataURL string,
) error {
	for {
		leaseID := uuid.NewString()
		leaseDuration := r.leaseDuration
		if leaseDuration <= 0 {
			leaseDuration = oauthRefreshLease
		}
		leaseUntil := time.Now().Add(leaseDuration)
		acquired, err := r.repo.TryAcquireTokenRefreshLease(
			ctx, r.tenantID, r.principal, r.serviceID, leaseID, leaseUntil,
		)
		if err != nil {
			return fmt.Errorf("claim MCP OAuth token refresh: %w", err)
		}
		if acquired {
			return r.refreshAsLeaseOwner(ctx, observed, leaseID, resourceMetadataURL)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(oauthRefreshPoll):
		}
		current, err := r.storedToken(ctx)
		if err != nil {
			return fmt.Errorf("reload MCP OAuth token after concurrent refresh: %w", err)
		}
		if current == nil || current.AccessToken == "" {
			return &OAuthReauthorizationRequiredError{Reason: "the refresh token is no longer valid"}
		}
		if oauthTokenMaterialChanged(current, observed) {
			if current.ExpiresAt.IsZero() || current.ExpiresAt.After(time.Now().Add(oauthRefreshSkew)) {
				return nil
			}
			observed = current
		}
	}
}

func (r *oauthRuntime) refreshAsLeaseOwner(
	ctx context.Context, observed *types.MCPOAuthToken, leaseID, resourceMetadataURL string,
) error {
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := r.repo.ReleaseTokenRefreshLease(
			releaseCtx, r.tenantID, r.principal, r.serviceID, leaseID,
		); err != nil {
			logger.GetLogger(releaseCtx).Warnf("failed to release MCP OAuth refresh lease: %v", err)
		}
	}()

	current, err := r.storedToken(ctx)
	if err != nil {
		return fmt.Errorf("reload MCP OAuth token before refresh: %w", err)
	}
	if current == nil || current.AccessToken == "" {
		return &OAuthReauthorizationRequiredError{Reason: "no token is stored"}
	}
	// Another owner may have completed a refresh immediately before this lease
	// was acquired. Never consume its newly rotated refresh token unnecessarily.
	if oauthTokenMaterialChanged(current, observed) &&
		(current.ExpiresAt.IsZero() || current.ExpiresAt.After(time.Now().Add(oauthRefreshSkew))) {
		return nil
	}
	if current.RefreshToken == "" {
		return r.invalidateToken(ctx, false, "no refresh token is available")
	}

	registered, err := r.repo.GetClient(ctx, r.tenantID, r.serviceID)
	if err != nil {
		return fmt.Errorf("load MCP OAuth client: %w", err)
	}
	if registered == nil {
		registered = &types.MCPOAuthClient{}
	}
	handler := r.refreshHandler(registered, resourceMetadataURL)
	discoveryCtx, cancel := context.WithTimeout(ctx, oauthDiscoveryTimeout)
	defer cancel()
	metadata, err := handler.GetServerMetadata(discoveryCtx)
	if err != nil {
		return &OAuthRefreshTemporaryError{Err: err}
	}
	if metadata.Issuer == "" {
		return errOAuthNoIssuer
	}
	// The token has its own record: another user's authorization can replace the
	// client row, which must not redirect tokens issued before that.
	for _, recorded := range [][2]string{
		{current.Issuer, current.TokenEndpoint}, {registered.Issuer, registered.TokenEndpoint},
	} {
		if sameAuthServer(metadata, recorded[0], recorded[1]) {
			continue
		}
		logAuthServerMismatch(ctx, r.tenantID, r.serviceID, metadata, recorded[0], recorded[1])
		if discoveryGuessed(metadata) {
			return &OAuthRefreshTemporaryError{Err: errors.New("authorization server discovery is unavailable")}
		}
		return &OAuthReauthorizationRequiredError{Reason: "the authorization server changed"}
	}
	refreshed, refreshErr := handler.RefreshToken(withAuthServer(ctx, metadata), current.RefreshToken)
	if refreshErr == nil && refreshed != nil && refreshed.AccessToken != "" {
		recordClientServer(ctx, r.repo, r.tenantID, r.serviceID, handler.GetClientID(), metadata)
		logger.GetLogger(ctx).Infof("MCP OAuth token refreshed: service=%s principal=%s", r.serviceID, r.principal.StorageID())
		return nil
	}
	if refreshErr == nil {
		refreshErr = errors.New("authorization server returned an empty access token")
	}
	permanent, resetClient := permanentRefreshFailure(refreshErr)
	if permanent {
		return r.invalidateToken(ctx, resetClient, "the refresh token or OAuth client is no longer valid")
	}
	return &OAuthRefreshTemporaryError{Err: refreshErr}
}

// recordClientServer completes a client row saved before the authorization server
// was stored, once that server has accepted the client.
func recordClientServer(
	ctx context.Context, repo interfaces.MCPOAuthRepository,
	tenantID uint64, serviceID, clientID string, metadata *transport.AuthServerMetadata,
) {
	if discoveryGuessed(metadata) {
		return
	}
	if err := repo.BindClientServer(
		ctx, tenantID, serviceID, clientID, metadata.Issuer, metadata.TokenEndpoint,
	); err != nil {
		logger.GetLogger(ctx).Warnf(
			"failed to record the server of the MCP OAuth client: tenant=%d service=%s: %v", tenantID, serviceID, err,
		)
	}
}

func oauthTokenMaterialChanged(current, observed *types.MCPOAuthToken) bool {
	if current == nil || observed == nil {
		return current != observed
	}
	return current.AccessToken != observed.AccessToken ||
		current.RefreshToken != observed.RefreshToken ||
		!current.ExpiresAt.Equal(observed.ExpiresAt)
}

func (r *oauthRuntime) invalidateToken(ctx context.Context, resetClient bool, reason string) error {
	if err := r.repo.DeleteTokenForPrincipal(ctx, r.tenantID, r.principal, r.serviceID); err != nil {
		return fmt.Errorf("delete invalid MCP OAuth token: %w", err)
	}
	if resetClient {
		if err := r.repo.DeleteClient(ctx, r.tenantID, r.serviceID); err != nil {
			return fmt.Errorf("delete invalid MCP OAuth client registration: %w", err)
		}
	}
	return &OAuthReauthorizationRequiredError{Reason: reason}
}

func permanentRefreshFailure(err error) (permanent bool, resetClient bool) {
	var oauthErr transport.OAuthError
	if errors.As(err, &oauthErr) {
		switch strings.ToLower(oauthErr.ErrorCode) {
		case "invalid_grant", "invalid_token", "bad_refresh_token", "expired_token":
			return true, false
		case "invalid_client", "unauthorized_client":
			return true, true
		}
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "status 400") {
		return true, false
	}
	if strings.Contains(lower, "status 401") {
		return true, true
	}
	return false, false
}

func isOAuthAuthorizationFailure(err error) bool {
	if err == nil {
		return false
	}
	var reauth *OAuthReauthorizationRequiredError
	return errors.As(err, &reauth) || client.IsOAuthAuthorizationRequiredError(err) ||
		client.IsAuthorizationRequiredError(err)
}
