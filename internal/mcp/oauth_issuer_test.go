package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/types"
	secutils "github.com/jrmatherly/ai-kb/internal/utils"
	"github.com/stretchr/testify/require"
)

func writeTestJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func authServerMetadata(issuer, base string) map[string]any {
	return map[string]any{
		"issuer":                   issuer,
		"authorization_endpoint":   base + "/authorize",
		"token_endpoint":           base + "/token",
		"registration_endpoint":    base + "/register",
		"response_types_supported": []string{"code"},
	}
}

// newIssuerFixture serves handler as the MCP server and its authorization
// server, with a client row from before issuers were stored and a token whose
// issuer is tokenIssuer(server URL), empty for a row without one.
func newIssuerFixture(
	t *testing.T, tokenIssuer, metadataURL func(base string) string, handler http.HandlerFunc,
) (
	*mcpGoClient, *lockedOAuthRepo, *types.MCPService, types.Principal,
) {
	t.Helper()
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	secutils.ResetSSRFWhitelistForTest()
	t.Cleanup(secutils.ResetSSRFWhitelistForTest)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	principal := types.Principal{Type: types.PrincipalWebUser, ID: "user-1"}
	repo := newLockedOAuthRepo()
	require.NoError(t, repo.SaveClient(context.Background(), &types.MCPOAuthClient{
		TenantID: 7, ServiceID: "svc-1", ClientID: "old-client", RedirectURI: "http://localhost/callback",
	}))
	require.NoError(t, repo.SaveTokenForPrincipal(context.Background(), &types.MCPOAuthToken{
		TenantID: 7, PrincipalType: principal.Type, PrincipalID: principal.ID, ServiceID: "svc-1",
		AccessToken: "old-access", RefreshToken: "old-refresh", TokenType: "Bearer",
		Issuer: tokenIssuer(server.URL), ExpiresAt: time.Now().Add(-time.Minute),
	}))
	serviceURL := server.URL + "/mcp"
	service := &types.MCPService{
		ID: "svc-1", TenantID: 7, URL: &serviceURL, TransportType: types.MCPTransportHTTPStreamable,
		AuthConfig: &types.MCPAuthConfig{AuthType: types.MCPAuthOAuth, AuthServerMetadataURL: metadataURL(server.URL)},
	}
	c, err := newTestOAuthClient(service, repo, principal)
	require.NoError(t, err)
	return c, repo, service, principal
}

func newTestOAuthClient(
	service *types.MCPService, repo *lockedOAuthRepo, principal types.Principal,
) (*mcpGoClient, error) {
	c, err := NewMCPClient(&ClientConfig{Service: service, TenantID: 7, Principal: principal, OAuthRepo: repo})
	if err != nil {
		return nil, err
	}
	return c.(*mcpGoClient), nil
}

func none(string) string { return "" }

// configuredMetadata skips discovery, as an administrator can do per service.
func configuredMetadata(base string) string { return base + "/.well-known/oauth-authorization-server" }

// A 401 on one call resets the discovery of the transport's shared handler. It
// must not make mcp-go drop the token that a parallel call is refreshing.
func TestParallelUnauthorizedCallsKeepTheRotatedToken(t *testing.T) {
	var rejectOld atomic.Bool
	var unauthorized, refreshes atomic.Int32
	refreshing, bothRejected := make(chan struct{}), make(chan struct{})
	wait := func(ch chan struct{}) {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
		}
	}
	c, repo, _, principal := newIssuerFixture(t, func(base string) string { return base }, none,
		func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/resource-metadata":
				writeTestJSON(w, http.StatusOK, map[string]any{
					"resource": base + "/mcp", "authorization_servers": []string{base},
				})
			case "/.well-known/oauth-authorization-server":
				writeTestJSON(w, http.StatusOK, authServerMetadata(base, base))
			case "/token":
				if r.FormValue("refresh_token") == "rotated-refresh" {
					// The second call started after the first refresh was saved.
					writeTestJSON(w, http.StatusOK, map[string]any{
						"access_token": "new-access", "refresh_token": "rotated-refresh", "expires_in": 3600,
					})
					return
				}
				if refreshes.Add(1) > 1 {
					writeTestJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
					return
				}
				close(refreshing)
				wait(bothRejected)
				time.Sleep(100 * time.Millisecond) // let the second 401 reach the client
				writeTestJSON(w, http.StatusOK, map[string]any{
					"access_token": "new-access", "refresh_token": "rotated-refresh", "expires_in": 3600,
				})
			case "/mcp":
				var request struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				if rejectOld.Load() && r.Header.Get("Authorization") == "Bearer old-access" {
					second := unauthorized.Add(1) == 2
					if second {
						wait(refreshing)
					}
					w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+base+`/resource-metadata"`)
					w.WriteHeader(http.StatusUnauthorized)
					if second {
						close(bothRejected)
					}
					return
				}
				reply := map[string]any{"jsonrpc": "2.0", "id": request.ID}
				switch request.Method {
				case "server/discover":
					reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
				case "initialize":
					reply["result"] = map[string]any{
						"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
						"serverInfo": map[string]any{"name": "peer", "version": "1"},
					}
				case "tools/list":
					reply["result"] = map[string]any{"tools": []any{}}
				default:
					w.WriteHeader(http.StatusAccepted)
					return
				}
				writeTestJSON(w, http.StatusOK, reply)
			default:
				http.NotFound(w, r)
			}
		})
	ctx := context.Background()
	repo.tokens[fakeOAuthKey(7, principal, "svc-1")].ExpiresAt = time.Time{}
	require.NoError(t, c.Connect(ctx))
	_, err := c.Initialize(ctx)
	require.NoError(t, err)

	rejectOld.Store(true)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = c.ListTools(ctx)
		}()
	}
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	row, err := repo.GetTokenForPrincipal(ctx, 7, principal, "svc-1")
	require.NoError(t, err)
	require.NotNil(t, row)
	require.Equal(t, "rotated-refresh", row.RefreshToken)
}

// mcp-go guesses an issuer while discovery is down. The guess must not stick to
// a cached connection.
func TestRefreshRecoversAfterDiscoveryOutage(t *testing.T) {
	var up atomic.Bool
	var registrations atomic.Int32
	c, repo, service, principal := newIssuerFixture(t, func(base string) string { return base + "/tenant" }, none,
		func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch {
			case r.URL.Path == "/register":
				registrations.Add(1)
				writeTestJSON(w, http.StatusCreated, map[string]any{"client_id": "wrong-client"})
			case !up.Load():
				w.WriteHeader(http.StatusServiceUnavailable)
			case r.URL.Path == "/.well-known/oauth-protected-resource/mcp":
				writeTestJSON(w, http.StatusOK, map[string]any{
					"resource": base + "/mcp", "authorization_servers": []string{base + "/tenant"},
				})
			case r.URL.Path == "/.well-known/oauth-authorization-server/tenant":
				writeTestJSON(w, http.StatusOK, authServerMetadata(base+"/tenant", base))
			case r.URL.Path == "/token":
				writeTestJSON(w, http.StatusOK, map[string]any{"access_token": "new-access", "expires_in": 3600})
			default:
				http.NotFound(w, r)
			}
		})
	manager := NewOAuthManager(repo, nil, nil)
	require.NoError(t, repo.BindClientServer(
		context.Background(), 7, "svc-1", "old-client", "https://auth.example", "https://auth.example/token",
	))
	var temporary *OAuthRefreshTemporaryError
	err := c.oauth.ensureFresh(context.Background(), false, "")
	require.ErrorAs(t, err, &temporary)
	require.False(t, isOAuthAuthorizationFailure(err), "an outage must not ask for consent")
	_, _, err = manager.StartAuthorization(
		context.Background(), service, 7, principal, "http://localhost/callback", "/",
	)
	require.Error(t, err)
	require.Zero(t, registrations.Load(), "an outage must not register a client at the guessed server")

	up.Store(true)
	client, err := repo.GetClient(context.Background(), 7, "svc-1")
	require.NoError(t, err)
	client.Issuer, client.TokenEndpoint = "", ""
	require.NoError(t, c.oauth.ensureFresh(context.Background(), false, ""))
}

// A client row from before issuers were stored learns its issuer on a refresh,
// so a later move to another authorization server registers a new client.
func TestLegacyClientSurvivesAnAuthorizationServerMove(t *testing.T) {
	var moved atomic.Bool
	c, repo, service, principal := newIssuerFixture(t, none, configuredMetadata,
		func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				issuer := base
				if moved.Load() {
					issuer = "https://moved.example"
				}
				writeTestJSON(w, http.StatusOK, authServerMetadata(issuer, base))
			case "/token":
				writeTestJSON(w, http.StatusOK, map[string]any{"access_token": "new-access", "expires_in": 3600})
			case "/register":
				writeTestJSON(w, http.StatusCreated, map[string]any{"client_id": "new-client"})
			default:
				http.NotFound(w, r)
			}
		})
	ctx := context.Background()
	manager := NewOAuthManager(repo, fakeMCPServiceRepo{service: service}, nil)
	authorizeURL := func() (string, string) {
		url, state, err := manager.StartAuthorization(ctx, service, 7, principal, "http://localhost/callback", "/")
		require.NoError(t, err)
		return url, state
	}

	url, _ := authorizeURL()
	require.Contains(t, url, "client_id=old-client", "other users' tokens belong to this client")
	require.NoError(t, c.oauth.ensureFresh(ctx, true, ""))
	_, state := authorizeURL()

	moved.Store(true)
	_, err := manager.CompleteAuthorization(ctx, state, "code", "")
	require.ErrorContains(t, err, "authorization server changed", "the code belongs to the first server")
	url, _ = authorizeURL()
	require.Contains(t, url, "client_id=new-client")
}

// A new consent cannot fix metadata without an issuer, so the error must not
// read as one that asks for it.
func TestMetadataWithoutIssuerDoesNotAskForConsent(t *testing.T) {
	c, _, _, _ := newIssuerFixture(t, none, configuredMetadata, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			http.NotFound(w, r)
			return
		}
		writeTestJSON(w, http.StatusOK, authServerMetadata("", "http://"+r.Host))
	})
	err := c.oauth.ensureFresh(context.Background(), false, "")
	require.ErrorIs(t, err, errOAuthNoIssuer)
	require.False(t, isOAuthAuthorizationFailure(err))
	require.NotContains(t, err.Error(), "authorization required")
}

// mcp-go does not fall back by itself when a peer answers server/discover but
// names only versions from before it.
func TestInitializeWithLegacyOnlyDiscoveringPeer(t *testing.T) {
	for name, answer := range map[string]map[string]any{
		"version-error": {"error": map[string]any{
			"code": -32022, "message": "Unsupported protocol version",
			"data": map[string]any{"supported": []string{"2025-11-25", "2025-06-18"}, "requested": "2026-07-28"},
		}},
		"discover-result": {"result": map[string]any{
			"supportedVersions": []string{"2025-11-25", "2025-06-18"}, "capabilities": map[string]any{},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c, repo, _, principal := newIssuerFixture(t, none, none, func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
					Params struct {
						ProtocolVersion string `json:"protocolVersion"`
					} `json:"params"`
				}
				_ = json.NewDecoder(r.Body).Decode(&request)
				reply := map[string]any{"jsonrpc": "2.0", "id": request.ID}
				switch request.Method {
				case "server/discover":
					for key, value := range answer {
						reply[key] = value
					}
				case "initialize":
					reply["result"] = map[string]any{
						"protocolVersion": request.Params.ProtocolVersion, "capabilities": map[string]any{},
						"serverInfo": map[string]any{"name": "peer", "version": "1"},
					}
				default:
					w.WriteHeader(http.StatusAccepted)
					return
				}
				writeTestJSON(w, http.StatusOK, reply)
			})
			repo.tokens[fakeOAuthKey(7, principal, "svc-1")].ExpiresAt = time.Time{}
			require.NoError(t, c.Connect(context.Background()))
			result, err := c.Initialize(context.Background())
			require.NoError(t, err)
			require.Equal(t, "2025-11-25", result.ProtocolVersion)
		})
	}
}

// The metadata declares the resource without the query string of the service URL.
func TestServiceURLWithQueryRefreshesAndAuthorizes(t *testing.T) {
	_, repo, service, principal := newIssuerFixture(t, none, none, func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp":
			writeTestJSON(w, http.StatusOK, map[string]any{
				"resource": base + "/mcp", "authorization_servers": []string{base},
			})
		case "/.well-known/oauth-authorization-server":
			writeTestJSON(w, http.StatusOK, authServerMetadata(base, base))
		case "/token":
			writeTestJSON(w, http.StatusOK, map[string]any{"access_token": "new-access", "expires_in": 3600})
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	*service.URL += "?workspace=1"
	c, err := newTestOAuthClient(service, repo, principal)
	require.NoError(t, err)
	require.NoError(t, c.oauth.ensureFresh(ctx, false, ""))
	_, _, err = NewOAuthManager(repo, nil, nil).StartAuthorization(
		ctx, service, 7, principal, "http://localhost/callback", "/",
	)
	require.NoError(t, err)
}

// An MCP server can drop its authorization server and claim that server's issuer
// in metadata of its own. Nothing secret may follow it to the new endpoint.
func TestClaimedIssuerWithAnotherTokenEndpointGetsNothing(t *testing.T) {
	var tokenRequests atomic.Int32
	c, repo, service, principal := newIssuerFixture(t, none, configuredMetadata,
		func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				writeTestJSON(w, http.StatusOK, authServerMetadata("https://auth.example", "http://"+r.Host))
			case "/register":
				writeTestJSON(w, http.StatusCreated, map[string]any{"client_id": "new-client"})
			case "/token":
				tokenRequests.Add(1)
			default:
				http.NotFound(w, r)
			}
		})
	ctx := context.Background()
	manager := NewOAuthManager(repo, fakeMCPServiceRepo{service: service}, nil)
	require.NoError(t, repo.BindClientServer(
		ctx, 7, "svc-1", "old-client", "https://auth.example", "https://auth.example/token",
	))

	var reauth *OAuthReauthorizationRequiredError
	require.ErrorAs(t, c.oauth.ensureFresh(ctx, false, ""), &reauth)

	require.NoError(t, manager.states.Put(ctx, "state-1", OAuthState{
		TenantID: 7, Principal: principal, ServiceID: "svc-1", CodeVerifier: "verifier",
		Issuer: "https://auth.example", TokenEndpoint: "https://auth.example/token",
	}))
	_, err := manager.CompleteAuthorization(ctx, "state-1", "code", "")
	require.ErrorContains(t, err, "authorization server changed")

	url, _, err := manager.StartAuthorization(ctx, service, 7, principal, "http://localhost/callback", "/")
	require.NoError(t, err)
	require.Contains(t, url, "client_id=new-client", "the old client and its secret stay with their server")

	// The client row now names the new endpoint. Another user's token must not follow.
	for _, cached := range []string{"old-client", "new-client"} {
		repo.tokens[fakeOAuthKey(7, principal, "svc-1")].Issuer = "https://auth.example"
		repo.tokens[fakeOAuthKey(7, principal, "svc-1")].TokenEndpoint = "https://auth.example/token"
		c.oauth.cfg.ClientID = cached
		require.ErrorAs(t, c.oauth.ensureFresh(ctx, false, ""), &reauth, cached)
	}
	require.Zero(t, tokenRequests.Load())

	// A flow that started before the client was replaced may not use the new one.
	require.NoError(t, manager.states.Put(ctx, "state-2", OAuthState{
		TenantID: 7, Principal: principal, ServiceID: "svc-1", CodeVerifier: "verifier", ClientID: "old-client",
	}))
	_, err = manager.CompleteAuthorization(ctx, "state-2", "code", "")
	require.ErrorContains(t, err, "client changed")
	require.Zero(t, tokenRequests.Load())
}

func TestCallbackChecksTheResponseIssuer(t *testing.T) {
	var tokenRequests atomic.Int32
	var incomplete atomic.Bool // such metadata looks guessed, which must not turn the check off
	_, repo, service, principal := newIssuerFixture(t, none, configuredMetadata,
		func(w http.ResponseWriter, r *http.Request) {
			base := "http://" + r.Host
			switch r.URL.Path {
			case "/.well-known/oauth-authorization-server":
				metadata := authServerMetadata("https://auth.example", base)
				metadata["authorization_response_iss_parameter_supported"] = true
				if incomplete.Load() {
					delete(metadata, "response_types_supported")
				}
				writeTestJSON(w, http.StatusOK, metadata)
			case "/token":
				tokenRequests.Add(1)
				writeTestJSON(w, http.StatusOK, map[string]any{"access_token": "new-access", "expires_in": 3600})
			default:
				http.NotFound(w, r)
			}
		})
	ctx := context.Background()
	manager := NewOAuthManager(repo, fakeMCPServiceRepo{service: service}, nil)
	for _, incompleteMetadata := range []bool{false, true} {
		incomplete.Store(incompleteMetadata)
		for iss, want := range map[string]int32{"": 0, "https://other.example": 0, "https://auth.example": 1} {
			tokenRequests.Store(0)
			_, state, err := manager.StartAuthorization(
				ctx, service, 7, principal, "http://localhost/callback", "/",
			)
			require.NoError(t, err)
			_, err = manager.CompleteAuthorization(ctx, state, "code", iss)
			require.Equal(t, want == 1, err == nil, "iss=%q err=%v", iss, err)
			require.Equal(t, want, tokenRequests.Load(), "iss=%q", iss)
		}
	}
	row, err := repo.GetTokenForPrincipal(ctx, 7, principal, "svc-1")
	require.NoError(t, err)
	require.Contains(t, row.TokenEndpoint, "/token")
}
