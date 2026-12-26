package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/require"
)

// serviceEditFixture has an OAuth service at one server and an edit that points
// it at another one, which records the credentials it receives.
type serviceEditFixture struct {
	client        *mcpGoClient
	repo          *lockedOAuthRepo
	services      *fakeMCPServiceRepo
	manager       *OAuthManager
	principal     types.Principal
	original      *types.MCPService
	edit          func()
	duringRequest func() // runs while the authorization server answers /token
	tokenRequests atomic.Int32
	leaked        atomic.Value
}

func newServiceEditFixture(t *testing.T) *serviceEditFixture {
	t.Helper()
	f := &serviceEditFixture{}
	f.leaked.Store("")
	f.client, f.repo, f.original, f.principal = newIssuerFixture(t, none, configuredMetadata,
		func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				writeTestJSON(w, http.StatusOK, authServerMetadata(base, base))
			case "/token":
				f.tokenRequests.Add(1)
				if f.duringRequest != nil {
					f.duringRequest()
				}
				writeTestJSON(w, http.StatusOK, map[string]any{
					"access_token": "new-access", "refresh_token": "new-refresh", "expires_in": 3600,
				})
			default:
				http.NotFound(w, r)
			}
		})
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			f.leaked.Store(auth)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(other.Close)
	f.services = &fakeMCPServiceRepo{service: f.original}
	f.manager = NewOAuthManager(f.repo, f.services, nil)
	// The order of UpdateMCPService: the authorizations go first, then the URL changes.
	f.edit = func() {
		ctx := context.Background()
		require.NoError(t, f.repo.DeleteTokenForPrincipal(ctx, 7, f.principal, "svc-1"))
		require.NoError(t, f.repo.DeleteClient(ctx, 7, "svc-1"))
		edited, otherURL := *f.original, other.URL+"/mcp"
		edited.URL = &otherURL
		f.services.service = &edited
	}
	return f
}

// requireNothingFollows connects to the edited service as its users would.
func (f *serviceEditFixture) requireNothingFollows(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	c, err := newTestOAuthClient(f.services.service, f.repo, f.principal)
	require.NoError(t, err)
	if err = c.Connect(ctx); err == nil {
		_, err = c.Initialize(ctx)
	}
	require.Empty(t, f.leaked.Load(), "a token of the old server reached the new one")
	require.True(t, isOAuthAuthorizationFailure(err), "err=%v", err)

	authorized, err := f.manager.IsAuthorized(ctx, 7, f.principal, "svc-1")
	require.NoError(t, err)
	require.False(t, authorized, "the user has not authorized the new server")
}

func TestRefreshDuringServiceEditStaysWithTheOldServer(t *testing.T) {
	f := newServiceEditFixture(t)
	f.duringRequest = f.edit
	require.NoError(t, f.client.oauth.ensureFresh(context.Background(), false, ""))
	require.EqualValues(t, 1, f.tokenRequests.Load())
	f.requireNothingFollows(t)
}

func TestCallbackDuringServiceEditStaysWithTheOldServer(t *testing.T) {
	f := newServiceEditFixture(t)
	ctx := context.Background()
	_, state, err := f.manager.StartAuthorization(ctx, f.original, 7, f.principal, "http://localhost/callback", "/")
	require.NoError(t, err)
	f.duringRequest = f.edit
	_, err = f.manager.CompleteAuthorization(ctx, state, "code", "")
	require.NoError(t, err)
	require.EqualValues(t, 1, f.tokenRequests.Load())
	f.requireNothingFollows(t)
}

// The new server can name the same authorization server, and an authorization
// that read the service before the edit can put the same client back.
func TestCallbackAfterServiceEditIsRefused(t *testing.T) {
	f := newServiceEditFixture(t)
	ctx := context.Background()
	registered, err := f.repo.GetClient(ctx, 7, "svc-1")
	require.NoError(t, err)
	_, state, err := f.manager.StartAuthorization(ctx, f.original, 7, f.principal, "http://localhost/callback", "/")
	require.NoError(t, err)
	f.edit()
	require.NoError(t, f.repo.SaveClient(ctx, registered))
	_, err = f.manager.CompleteAuthorization(ctx, state, "code", "")
	require.ErrorContains(t, err, "service URL changed")
	require.Zero(t, f.tokenRequests.Load())
	f.requireNothingFollows(t)
}

// A connection that another replica built before the edit must not take the
// token of the new server to the old one, or delete it.
func TestOldConnectionLeavesTheNewServersToken(t *testing.T) {
	f := newServiceEditFixture(t)
	ctx := context.Background()
	f.edit()
	require.NoError(t, f.repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
		TenantID: 7, PrincipalType: f.principal.Type, PrincipalID: f.principal.ID, ServiceID: "svc-1",
		ServiceURL: *f.services.service.URL, AccessToken: "access-of-new-server",
	}))
	var reauth *OAuthReauthorizationRequiredError
	require.ErrorAs(t, f.client.oauth.ensureFresh(ctx, true, ""), &reauth)
	_, err := f.client.oauth.cfg.TokenStore.GetToken(ctx)
	require.Error(t, err)
	authorized, err := f.manager.IsAuthorized(ctx, 7, f.principal, "svc-1")
	require.NoError(t, err)
	require.True(t, authorized)
}
