package repository

import (
	"context"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newMCPOAuthTestRepo(t *testing.T) *mcpOAuthRepository {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.MCPOAuthClient{}, &types.MCPOAuthToken{}))

	return NewMCPOAuthRepository(db).(*mcpOAuthRepository)
}

func TestMCPOAuthRepositoryTokenForPrincipalIsolated(t *testing.T) {
	repo := newMCPOAuthTestRepo(t)
	ctx := context.Background()
	expiresAt := time.Now().Add(time.Hour).UTC()

	webPrincipal := types.Principal{Type: types.PrincipalWebUser, ID: "u1"}
	apiPrincipal := types.Principal{Type: types.PrincipalAPIExternalUser, ID: "7:external-u1"}

	require.NoError(t, repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
		TenantID:      7,
		UserID:        webPrincipal.StorageID(),
		PrincipalType: webPrincipal.Type,
		PrincipalID:   webPrincipal.ID,
		ServiceID:     "svc1",
		AccessToken:   "web-token",
		RefreshToken:  "web-refresh",
		TokenType:     "Bearer",
		ExpiresAt:     expiresAt,
	}))
	require.NoError(t, repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
		TenantID:      7,
		UserID:        apiPrincipal.StorageID(),
		PrincipalType: apiPrincipal.Type,
		PrincipalID:   apiPrincipal.ID,
		ServiceID:     "svc1",
		AccessToken:   "api-token",
		RefreshToken:  "api-refresh",
		TokenType:     "Bearer",
		ExpiresAt:     expiresAt,
	}))

	webToken, err := repo.GetTokenForPrincipal(ctx, 7, webPrincipal, "svc1")
	require.NoError(t, err)
	require.Equal(t, "web-token", webToken.AccessToken)

	apiToken, err := repo.GetTokenForPrincipal(ctx, 7, apiPrincipal, "svc1")
	require.NoError(t, err)
	require.Equal(t, "api-token", apiToken.AccessToken)
}

func TestMCPOAuthRepositoryLegacyUserTokenUsesWebPrincipal(t *testing.T) {
	repo := newMCPOAuthTestRepo(t)
	ctx := context.Background()

	require.NoError(t, repo.SaveToken(ctx, &types.MCPOAuthToken{
		TenantID:     7,
		UserID:       "u1",
		ServiceID:    "svc1",
		AccessToken:  "legacy-token",
		RefreshToken: "legacy-refresh",
		TokenType:    "Bearer",
		ExpiresAt:    time.Now().Add(time.Hour).UTC(),
	}))

	token, err := repo.GetTokenForPrincipal(ctx, 7, types.Principal{Type: types.PrincipalWebUser, ID: "u1"}, "svc1")
	require.NoError(t, err)
	require.Equal(t, "legacy-token", token.AccessToken)
}

func TestMCPOAuthRepositoryRefreshLeaseHasSingleOwner(t *testing.T) {
	repo := newMCPOAuthTestRepo(t)
	ctx := context.Background()
	principal := types.Principal{Type: types.PrincipalWebUser, ID: "u1"}
	require.NoError(t, repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
		TenantID:      7,
		UserID:        principal.StorageID(),
		PrincipalType: principal.Type,
		PrincipalID:   principal.ID,
		ServiceID:     "svc1",
		AccessToken:   "access",
		RefreshToken:  "refresh",
		ExpiresAt:     time.Now().Add(-time.Minute),
	}))

	first, err := repo.TryAcquireTokenRefreshLease(
		ctx, 7, principal, "svc1", "lease-1", time.Now().Add(time.Minute),
	)
	require.NoError(t, err)
	require.True(t, first)

	second, err := repo.TryAcquireTokenRefreshLease(
		ctx, 7, principal, "svc1", "lease-2", time.Now().Add(time.Minute),
	)
	require.NoError(t, err)
	require.False(t, second)

	// A non-owner cannot release the current owner's lease.
	require.NoError(t, repo.ReleaseTokenRefreshLease(ctx, 7, principal, "svc1", "lease-2"))
	second, err = repo.TryAcquireTokenRefreshLease(
		ctx, 7, principal, "svc1", "lease-2", time.Now().Add(time.Minute),
	)
	require.NoError(t, err)
	require.False(t, second)

	require.NoError(t, repo.ReleaseTokenRefreshLease(ctx, 7, principal, "svc1", "lease-1"))
	second, err = repo.TryAcquireTokenRefreshLease(
		ctx, 7, principal, "svc1", "lease-2", time.Now().Add(time.Minute),
	)
	require.NoError(t, err)
	require.True(t, second)
}

func TestMCPOAuthRepositoryUpdatesIssuer(t *testing.T) {
	repo := newMCPOAuthTestRepo(t)
	ctx := context.Background()
	principal := types.Principal{Type: types.PrincipalWebUser, ID: "u1"}

	for _, issuer := range []string{"", "https://auth.example"} {
		require.NoError(t, repo.SaveClient(ctx, &types.MCPOAuthClient{
			TenantID: 7, ServiceID: "svc1", ClientID: "client", Issuer: issuer, TokenEndpoint: issuer + "/token",
		}))
		require.NoError(t, repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
			TenantID: 7, PrincipalType: principal.Type, PrincipalID: principal.ID, ServiceID: "svc1",
			AccessToken: "access", Issuer: issuer, TokenEndpoint: issuer + "/token", ServiceURL: issuer + "/mcp",
		}))
		client, err := repo.GetClient(ctx, 7, "svc1")
		require.NoError(t, err)
		require.Equal(t, issuer, client.Issuer)
		require.Equal(t, issuer+"/token", client.TokenEndpoint)
		token, err := repo.GetTokenForPrincipal(ctx, 7, principal, "svc1")
		require.NoError(t, err)
		require.Equal(t, issuer, token.Issuer)
		require.Equal(t, issuer+"/token", token.TokenEndpoint)
		require.Equal(t, issuer+"/mcp", token.ServiceURL)
	}
}

func TestMCPOAuthRepositoryBindsClientServerOnce(t *testing.T) {
	repo := newMCPOAuthTestRepo(t)
	ctx := context.Background()
	require.NoError(t, repo.SaveClient(ctx, &types.MCPOAuthClient{
		TenantID: 7, ServiceID: "svc1", ClientID: "client", ClientSecret: "secret",
	}))
	require.NoError(t, repo.SaveClient(ctx, &types.MCPOAuthClient{
		TenantID: 8, ServiceID: "svc1", ClientID: "client",
	}))
	// Same state as a row from before the migration.
	require.NoError(t, repo.db.Exec("UPDATE mcp_oauth_clients SET issuer = NULL").Error)
	tokens := map[string]*types.MCPOAuthToken{
		"unbound": {ServiceID: "svc1"},
		"bound":   {ServiceID: "svc1", Issuer: "https://earlier.example"},
		"other":   {ServiceID: "svc2"},
	}
	for user, token := range tokens {
		token.TenantID, token.UserID, token.AccessToken, token.RefreshToken = 7, user, "access", "refresh"
		require.NoError(t, repo.SaveToken(ctx, token))
	}

	for _, step := range []struct{ clientID, issuer, want string }{
		{"another-client", "https://other.example", ""},
		{"client", "https://auth.example", "https://auth.example"},
		{"client", "https://other.example", "https://auth.example"},
	} {
		require.NoError(t, repo.BindClientServer(ctx, 7, "svc1", step.clientID, step.issuer, step.issuer+"/token"))
		client, err := repo.GetClient(ctx, 7, "svc1")
		require.NoError(t, err)
		require.Equal(t, step.want, client.Issuer)
		if step.want != "" {
			require.Equal(t, step.want+"/token", client.TokenEndpoint)
		}
		require.Equal(t, "secret", client.ClientSecret)
	}
	for user, want := range map[string]string{
		"unbound": "https://auth.example", "bound": "https://earlier.example", "other": "",
	} {
		token, err := repo.GetToken(ctx, 7, user, tokens[user].ServiceID)
		require.NoError(t, err)
		require.Equal(t, want, token.Issuer, user)
		require.Equal(t, "refresh", token.RefreshToken, user)
	}
	otherTenant, err := repo.GetClient(ctx, 8, "svc1")
	require.NoError(t, err)
	require.Empty(t, otherTenant.Issuer)

	require.NoError(t, repo.DeleteService(ctx, 7, "svc1"))
	client, err := repo.GetClient(ctx, 7, "svc1")
	require.NoError(t, err)
	require.Nil(t, client)
	for user, deleted := range map[string]bool{"unbound": true, "bound": true, "other": false} {
		token, err := repo.GetToken(ctx, 7, user, tokens[user].ServiceID)
		require.NoError(t, err)
		require.Equal(t, deleted, token == nil, user)
	}
	otherTenant, err = repo.GetClient(ctx, 8, "svc1")
	require.NoError(t, err)
	require.NotNil(t, otherTenant)
}
