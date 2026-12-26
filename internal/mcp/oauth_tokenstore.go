package mcp

import (
	"context"
	"fmt"
	"time"

	"github.com/jrmatherly/ai-kb/internal/logger"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/mark3labs/mcp-go/client/transport"
)

// dbTokenStore is a transport.TokenStore backed by the MCPOAuthRepository,
// scoped to a single (tenant, principal, service) tuple. The mcp-go OAuth handler
// calls SaveToken after a successful authorization or refresh. Runtime MCP
// transports receive the managedTokenStore wrapper below so refresh decisions
// stay in AI KB's coordinated lifecycle instead of the dependency.
type dbTokenStore struct {
	repo      interfaces.MCPOAuthRepository
	tenantID  uint64
	principal types.Principal
	serviceID string
	// serviceURL is saved with a token and has to match to read it back.
	serviceURL string
}

// tokenForService returns the principal's token, or nil when there is none or
// when it was issued for another URL of the service. A refresh or a callback can
// save a token after an edit of the service has deleted the old ones, on another
// replica too, so the deletion alone does not keep it from the new server.
func tokenForService(
	ctx context.Context, repo interfaces.MCPOAuthRepository,
	tenantID uint64, principal types.Principal, serviceID, serviceURL string,
) (*types.MCPOAuthToken, error) {
	row, err := repo.GetTokenForPrincipal(ctx, tenantID, principal, serviceID)
	if err != nil || row == nil {
		return nil, err
	}
	if row.ServiceURL != serviceURL {
		// Names no URL: a path or query can hold a secret.
		logger.GetLogger(ctx).Warnf(
			"MCP OAuth token ignored, it was issued for another service URL: tenant=%d service=%s url_recorded=%t",
			tenantID, serviceID, row.ServiceURL != "",
		)
		return nil, nil
	}
	return row, nil
}

// managedTokenStore hides local expiry from mcp-go transports. AI KB checks
// the persisted ExpiresAt before every operation and performs the coordinated
// refresh itself; allowing the dependency to also auto-refresh would bypass
// the cross-instance lease and collapse refresh failures into a generic
// authorization-required error.
type managedTokenStore struct {
	*dbTokenStore
}

func newManagedTokenStore(
	repo interfaces.MCPOAuthRepository, tenantID uint64, principal types.Principal, serviceID, serviceURL string,
) *managedTokenStore {
	return &managedTokenStore{dbTokenStore: newDBTokenStore(repo, tenantID, principal, serviceID, serviceURL)}
}

func (s *managedTokenStore) GetToken(ctx context.Context) (*transport.Token, error) {
	token, err := s.dbTokenStore.GetToken(ctx)
	if err != nil {
		return nil, err
	}
	token.ExpiresAt = time.Time{}
	return token, nil
}

type authServerKey struct{}

// withAuthServer tells the token store which server the coming token request
// goes to. A saved token keeps that server's endpoint, which mcp-go's Token has
// no field for. A row from before issuers were stored is read with its issuer;
// the row itself changes only when a new token is saved.
func withAuthServer(ctx context.Context, metadata *transport.AuthServerMetadata) context.Context {
	return context.WithValue(ctx, authServerKey{}, metadata)
}

func authServerFrom(ctx context.Context) transport.AuthServerMetadata {
	if metadata, ok := ctx.Value(authServerKey{}).(*transport.AuthServerMetadata); ok {
		return *metadata
	}
	return transport.AuthServerMetadata{}
}

// newDBTokenStore creates a per-principal, per-service token store.
func newDBTokenStore(
	repo interfaces.MCPOAuthRepository, tenantID uint64, principal types.Principal, serviceID, serviceURL string,
) *dbTokenStore {
	return &dbTokenStore{
		repo:       repo,
		tenantID:   tenantID,
		principal:  principal.Normalize(),
		serviceID:  serviceID,
		serviceURL: serviceURL,
	}
}

// GetToken returns the persisted token, or transport.ErrNoToken when the user
// has not authorized this service yet.
func (s *dbTokenStore) GetToken(ctx context.Context) (*transport.Token, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	row, err := tokenForService(ctx, s.repo, s.tenantID, s.principal, s.serviceID, s.serviceURL)
	if err != nil {
		return nil, err
	}
	if row == nil || row.AccessToken == "" {
		return nil, transport.ErrNoToken
	}
	issuer := row.Issuer
	if issuer == "" {
		issuer = authServerFrom(ctx).Issuer
	}
	return &transport.Token{
		Issuer:       issuer,
		AccessToken:  row.AccessToken,
		RefreshToken: row.RefreshToken,
		TokenType:    row.TokenType,
		ExpiresAt:    row.ExpiresAt,
	}, nil
}

// SaveToken persists a freshly issued or refreshed token.
func (s *dbTokenStore) SaveToken(ctx context.Context, token *transport.Token) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if token == nil || token.AccessToken == "" {
		return fmt.Errorf("OAuth token response did not contain an access_token")
	}
	if token.TokenType == "" {
		token.TokenType = "Bearer"
	}
	expiresAt := token.ExpiresAt
	if expiresAt.IsZero() && token.ExpiresIn > 0 {
		expiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	principal := s.principal.Normalize()
	return s.repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
		TenantID:      s.tenantID,
		PrincipalType: principal.Type,
		PrincipalID:   principal.ID,
		UserID:        principal.StorageID(),
		ServiceID:     s.serviceID,
		AccessToken:   token.AccessToken,
		RefreshToken:  token.RefreshToken,
		TokenType:     token.TokenType,
		Issuer:        token.Issuer,
		TokenEndpoint: authServerFrom(ctx).TokenEndpoint,
		ServiceURL:    s.serviceURL,
		ExpiresAt:     expiresAt,
	})
}
