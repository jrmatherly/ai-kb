package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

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
	require.ErrorIs(t, err, errServiceURLChanged)
	require.EqualValues(t, 1, f.tokenRequests.Load())
	completed, err := f.manager.IsAuthorizationAttemptComplete(ctx, 7, f.principal, "svc-1", state)
	require.NoError(t, err)
	require.False(t, completed, "the user would be told that the sign-in worked")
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
	require.ErrorIs(t, err, errServiceURLChanged)
	require.Zero(t, f.tokenRequests.Load())
	f.requireNothingFollows(t)
}

// A connection that another replica built before the edit must not take the
// token of the new server to the old one, or delete it before a refresh.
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

// leaseHookRepo runs a step between the first read of the token and the lease.
type leaseHookRepo struct {
	*lockedOAuthRepo
	onLease func() (denied bool)
}

func (r *leaseHookRepo) TryAcquireTokenRefreshLease(
	ctx context.Context, tenantID uint64, principal types.Principal, serviceID, leaseID string, until time.Time,
) (bool, error) {
	if hook := r.onLease; hook != nil {
		r.onLease = nil
		if hook() {
			return false, nil
		}
	}
	return r.lockedOAuthRepo.TryAcquireTokenRefreshLease(ctx, tenantID, principal, serviceID, leaseID, until)
}

// The service moves and the user signs in to the new server after an old
// connection has read the old token.
func TestRefreshNeverTakesTheNewServersToken(t *testing.T) {
	for name, tc := range map[string]struct {
		denied    bool
		expiresIn time.Duration
	}{
		"as lease owner":              {false, -time.Minute}, // expired, or the refresh ends before /token
		"waiting for another replica": {true, time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			f := newServiceEditFixture(t)
			ctx := context.Background()
			f.client.oauth.repo = &leaseHookRepo{lockedOAuthRepo: f.repo, onLease: func() bool {
				f.edit()
				require.NoError(t, f.repo.SaveTokenForPrincipal(ctx, &types.MCPOAuthToken{
					TenantID: 7, PrincipalType: f.principal.Type, PrincipalID: f.principal.ID, ServiceID: "svc-1",
					ServiceURL: *f.services.service.URL, AccessToken: "access-of-new-server",
					RefreshToken: "refresh-of-new-server", ExpiresAt: time.Now().Add(tc.expiresIn),
				}))
				return tc.denied
			}}
			var reauth *OAuthReauthorizationRequiredError
			require.ErrorAs(t, f.client.oauth.ensureFresh(ctx, false, ""), &reauth)
			require.Zero(t, f.tokenRequests.Load(), "the old server received the new server's refresh token")
			row, err := f.repo.GetTokenForPrincipal(ctx, 7, f.principal, "svc-1")
			require.NoError(t, err)
			require.Equal(t, "access-of-new-server", row.AccessToken)
		})
	}
}

// The previous version records no URL, neither on a token nor in a sign-in that
// it started. Unlike an unrecorded issuer, that must not match anything.
func TestUnrecordedServiceURLIsRefused(t *testing.T) {
	f := newServiceEditFixture(t)
	ctx := context.Background()
	row, err := f.repo.GetTokenForPrincipal(ctx, 7, f.principal, "svc-1")
	require.NoError(t, err)
	row.ServiceURL, row.ExpiresAt = "", time.Now().Add(time.Hour)
	require.NoError(t, f.repo.SaveTokenForPrincipal(ctx, row))
	_, err = f.client.oauth.cfg.TokenStore.GetToken(ctx)
	require.Error(t, err)

	require.NoError(t, f.manager.states.Put(ctx, "state", OAuthState{
		TenantID: 7, Principal: f.principal, ServiceID: "svc-1", CodeVerifier: "verifier",
	}))
	_, err = f.manager.CompleteAuthorization(ctx, "state", "code", "")
	require.ErrorIs(t, err, errServiceURLChanged)
	require.Zero(t, f.tokenRequests.Load())
}

func TestStatusWithoutServiceOrURL(t *testing.T) {
	f := newServiceEditFixture(t)
	noURL := *f.original
	noURL.URL = nil
	for _, service := range []*types.MCPService{nil, &noURL} {
		f.services.service = service
		authorized, err := f.manager.IsAuthorized(context.Background(), 7, f.principal, "svc-1")
		require.NoError(t, err)
		require.False(t, authorized)
	}
}
