package router

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/jrmatherly/ai-kb/internal/application/repository"
	"github.com/jrmatherly/ai-kb/internal/application/service"
	"github.com/jrmatherly/ai-kb/internal/config"
	"github.com/jrmatherly/ai-kb/internal/handler"
	"github.com/jrmatherly/ai-kb/internal/middleware"
	modelruntime "github.com/jrmatherly/ai-kb/internal/models/runtime"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/utils"
)

const (
	platformKey  = "sk-platform-secret"
	workspaceKey = "sk-workspace-secret"
	cloudSecret  = "cloud-app-secret"
	overlayKey   = "sk-overlay-secret"
)

// recordingServer stands in for a model provider and keeps what it was sent.
type recordingServer struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
}

func newRecordingServer(t *testing.T) *recordingServer {
	t.Helper()
	s := &recordingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var dump strings.Builder
		dump.WriteString(r.URL.String() + "\n")
		_ = r.Header.Write(&dump)
		dump.Write(body)
		s.mu.Lock()
		s.requests = append(s.requests, dump.String())
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "embeddings"):
			_, _ = io.WriteString(w, `{"data":[{"index":0,"embedding":[0.1,0.2]}]}`)
		case strings.Contains(r.URL.Path, "rerank"):
			_, _ = io.WriteString(w, `{"results":[{"index":0,"relevance_score":0.9}]}`)
		case strings.Contains(r.URL.Path, "transcriptions"):
			_, _ = io.WriteString(w, `{"text":"ok"}`)
		default:
			_, _ = io.WriteString(w,
				`{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *recordingServer) received() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.requests, "\n")
}

func (s *recordingServer) host() string { return strings.TrimPrefix(s.URL, "http://") }

type modelCaller struct {
	systemAdmin bool
	apiKey      bool
}

// newModelRoutes serves the real model and test-connection routes over SQLite.
// A path is POSTed to unless it starts with another method ("PUT /models/x").
// The caller is an administrator of workspace 2; built-in models belong to 1.
func newModelRoutes(t *testing.T, models ...*types.Model) func(modelCaller, string, any) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("SYSTEM_AES_KEY", "0123456789abcdef0123456789abcdef")
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Model{}))
	for _, m := range models {
		m.Source, m.Status = types.ModelSourceRemote, types.ModelStatusActive
		require.NoError(t, db.Create(m).Error)
	}

	enforce := true
	cfg := &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enforce}}
	svc := service.NewModelService(repository.NewModelRepository(db), nil, nil, nil, nil, nil)
	tenant := &types.Tenant{ID: 2, Credentials: &types.CredentialsConfig{
		WeKnoraCloud: &types.WeKnoraCloudCredentials{AppID: "cloud-app", AppSecret: cloudSecret},
	}}

	var caller modelCaller
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler(), func(c *gin.Context) {
		ctx := c.Request.Context()
		set := func(key types.ContextKey, value any) {
			ctx = context.WithValue(ctx, key, value)
			c.Set(key.String(), value)
		}
		set(types.TenantIDContextKey, tenant.ID)
		set(types.TenantInfoContextKey, tenant)
		role := types.TenantRoleAdmin
		if caller.apiKey {
			role = types.TenantRoleViewer
		}
		set(types.TenantRoleContextKey, role)
		set(types.SystemAdminContextKey, caller.systemAdmin)
		if caller.apiKey {
			scope := types.TenantAPIKeyScope{
				KeyID: 9, ScopeType: types.APIKeyScopeTenant,
				Capabilities: types.StringArray{string(types.APIKeyCapabilityManageModels)},
			}
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalAPITenant, ID: "9"})
			ctx = types.WithTenantAPIKeyScope(ctx, scope)
			c.Set(types.TenantAPIKeyScopeContextKey.String(), scope.Normalize())
		}
		c.Request = c.Request.WithContext(ctx)
	})
	g := newRBACGuards(cfg, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	v1 := engine.Group("/api/v1")
	v1.Use(g.apiKeyAuthorizer.Middleware())
	RegisterInitializationRoutes(v1,
		handler.NewInitializationHandler(cfg, nil, svc, nil, nil, nil, nil, nil, nil), g)
	RegisterModelRoutes(v1, handler.NewModelHandler(svc, nil), handler.NewModelCredentialsHandler(svc, nil), g)

	return func(as modelCaller, path string, payload any) *httptest.ResponseRecorder {
		caller = as
		body, contentType := "", "application/json"
		if form, ok := payload.(url.Values); ok {
			body, contentType = form.Encode(), "application/x-www-form-urlencoded"
		} else {
			raw, err := json.Marshal(payload)
			require.NoError(t, err)
			body = string(raw)
		}
		method := http.MethodPost
		if m, rest, ok := strings.Cut(path, " "); ok {
			method, path = m, rest
		}
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}
}

var modelTestRoutes = []struct {
	path      string
	modelType types.ModelType
}{
	{"/initialization/remote/check", types.ModelTypeKnowledgeQA},
	{"/initialization/embedding/test", types.ModelTypeEmbedding},
	{"/initialization/rerank/check", types.ModelTypeRerank},
	{"/initialization/asr/check", types.ModelTypeASR},
}

func storedModel(id, baseURL, key string, builtin bool) *types.Model {
	m := &types.Model{
		ID: id, TenantID: 2, Name: "m", Type: types.ModelTypeKnowledgeQA, IsBuiltin: builtin,
		Parameters: types.ModelParameters{
			BaseURL: baseURL, APIKey: key, Provider: "generic",
			ExtraConfig: map[string]string{"secret_key": key, "remote_model_name": "stored-name"},
		},
	}
	if builtin {
		m.TenantID = 1
	}
	return m
}

func TestConnectionTestRefusesBuiltinModelToWorkspaceAdmins(t *testing.T) {
	home, other := newRecordingServer(t), newRecordingServer(t)
	for _, route := range modelTestRoutes {
		m := storedModel("builtin", home.URL+"/v1", platformKey, true)
		m.Type = route.modelType
		call := newModelRoutes(t, m)
		for _, caller := range []modelCaller{{}, {apiKey: true}} {
			for _, target := range []string{other.URL + "/v1", home.URL + "/v1"} {
				rec := call(caller, route.path, gin.H{
					"modelId": "builtin", "modelName": "m", "provider": "generic", "baseUrl": target,
				})
				assert.Equal(t, http.StatusForbidden, rec.Code, "%s %+v: %s", route.path, caller, rec.Body)
			}
		}
	}
	assert.Empty(t, other.received())
	assert.Empty(t, home.received())
}

func TestConnectionTestSendsStoredKeyOnlyToItsServer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		model  *types.Model
		caller modelCaller
	}{
		{"workspace model", storedModel("stored", "", workspaceKey, false), modelCaller{}},
		{"built-in as system admin", storedModel("stored", "", platformKey, true), modelCaller{systemAdmin: true}},
	} {
		for _, route := range modelTestRoutes {
			t.Run(tc.name+route.path, func(t *testing.T) {
				home, other := newRecordingServer(t), newRecordingServer(t)
				m := *tc.model
				m.Type = route.modelType
				m.Parameters.BaseURL = home.URL + "/v1"
				key := m.Parameters.APIKey
				call := newModelRoutes(t, &m)
				test := func(fields gin.H) *httptest.ResponseRecorder {
					body := gin.H{"modelId": "stored", "modelName": "m", "provider": "generic"}
					for k, v := range fields {
						body[k] = v
					}
					return call(tc.caller, route.path, body)
				}

				rec := test(gin.H{"baseUrl": other.URL + "/v1"})
				assert.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				assert.Contains(t, rec.Body.String(), "Enter the credentials for the new server")
				assert.NotContains(t, rec.Body.String(), key)

				rec = test(gin.H{"baseUrl": other.URL + "/v1", "apiKey": "sk-typed"})
				assert.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				assert.Contains(t, other.received(), "sk-typed")

				// The path is appended to the base URL, so it could name a host.
				rec = test(gin.H{
					"baseUrl": home.URL,
					"spec":    gin.H{"compat": gin.H{"path": "@" + other.host() + "/x"}},
				})
				assert.NotContains(t, rec.Body.String(), `"available":true`)
				assert.NotContains(t, other.received(), key)

				rec = test(gin.H{"baseUrl": home.URL + "/v2"})
				assert.Contains(t, rec.Body.String(), `"available":true`)
				assert.Contains(t, home.received(), "Bearer "+key)
			})
		}
	}
}

// The cloud secret belongs to the workspace, so no modelId is needed to use it.
func TestCloudSecretOnlyGoesToTheCloud(t *testing.T) {
	other := newRecordingServer(t)
	call := newModelRoutes(t)
	for _, route := range modelTestRoutes {
		rec := call(modelCaller{}, route.path, gin.H{
			"modelName": "m", "provider": "weknoracloud", "baseUrl": other.URL,
		})
		assert.NotContains(t, rec.Body.String(), `"available":true`, route.path)
	}
	assert.NotContains(t, other.received(), cloudSecret)

	// Nor may it sign a request of a vendor that brings its own key pair.
	for _, provider := range []string{"Volcengine", ""} {
		rec := call(modelCaller{}, "/initialization/rerank/check", gin.H{
			"modelName": "m", "provider": provider, "baseUrl": other.URL + "/volcengine", "apiKey": "AK",
		})
		assert.NotContains(t, rec.Body.String(), `"available":true`, "provider %q", provider)
	}
	assert.NotContains(t, other.received(), "Signature=")
}

func TestDeploymentKeyOnlyGoesToItsProvider(t *testing.T) {
	home, other := newRecordingServer(t), newRecordingServer(t)
	require.NoError(t, modelruntime.ApplyOverlay([]byte(`{"providers":{"deepseek":{
		"base_url":"`+home.URL+`/v1","api_key":"`+overlayKey+`",
		"headers":{"X-Team":"`+overlayKey+`"}}}}`), t.TempDir()))
	t.Cleanup(func() { require.NoError(t, modelruntime.Reload([]byte(`{}`), "")) })
	call := newModelRoutes(t)
	for _, target := range []*recordingServer{other, home} {
		call(modelCaller{}, "/initialization/remote/check", gin.H{
			"modelName": "m", "provider": "deepseek", "baseUrl": target.URL + "/v1",
		})
	}
	assert.NotEmpty(t, other.received())
	assert.NotContains(t, other.received(), overlayKey)
	assert.Contains(t, home.received(), "Bearer "+overlayKey)
	assert.Contains(t, home.received(), "X-Team: "+overlayKey)
}

func TestDebugPreviewHidesBuiltinConfigFromWorkspaceAdmins(t *testing.T) {
	home := newRecordingServer(t)
	m := storedModel("builtin", home.URL+"/v1", platformKey, true)
	m.Type = types.ModelTypeRerank
	m.Parameters.CustomHeaders = map[string]string{"X-Internal": "1"}
	call := newModelRoutes(t, m)
	body := url.Values{"input": {"q"}, "documents": {`["d"]`}}
	for _, caller := range []modelCaller{{}, {systemAdmin: true}} {
		rec := call(caller, "/models/builtin/debug", body)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, caller.systemAdmin, strings.Contains(rec.Body.String(), "stored-name"))
		assert.Equal(t, caller.systemAdmin, strings.Contains(rec.Body.String(), "X-Internal"))
	}
}

func TestSavedModelKeepsSecretsOnlyOnItsServer(t *testing.T) {
	home, other := newRecordingServer(t), newRecordingServer(t)
	m := storedModel("stored", home.URL+"/v1", workspaceKey, false)
	m.Parameters.AppSecret = "stored-app-secret"
	call := newModelRoutes(t, m)
	save := func(baseURL string) string {
		// The fields the CLI sends: no type and no source.
		rec := call(modelCaller{}, "PUT /models/stored", gin.H{
			"name": "m", "parameters": gin.H{"base_url": baseURL, "provider": "generic"},
		})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	use := func() {
		rec := call(modelCaller{}, "/models/stored/debug", url.Values{"input": {"q"}})
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	}

	body := save(home.URL + "/v2")
	assert.Contains(t, body, `"api_key":{"configured":true}`)
	assert.Contains(t, body, `"type":"KnowledgeQA"`)
	assert.Contains(t, body, `"source":"remote"`)
	use()
	assert.Contains(t, home.received(), "Bearer "+workspaceKey)

	// Without parameters the connection is left alone.
	rec := call(modelCaller{}, "PUT /models/stored", gin.H{"display_name": "New name"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), home.URL+"/v2")
	assert.Contains(t, rec.Body.String(), `"api_key":{"configured":true}`)

	body = save(other.URL + "/v1")
	for _, field := range []string{"api_key", "app_secret", "secret_key"} {
		assert.NotContains(t, body, `"`+field+`":{"configured":true}`)
	}
	use()
	assert.NotEmpty(t, other.received())
	assert.NotContains(t, other.received(), workspaceKey)

	// Moving back does not revive the key, and a new one works.
	save(home.URL + "/v1")
	rec = call(modelCaller{}, "PUT /models/stored/credentials", gin.H{"api_key": "sk-new"})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	use()
	assert.Contains(t, home.received(), "Bearer sk-new")
}

// GET hides the base URL from an API key that may only manage models. Sending
// that answer back with a new name is not a move to another server.
func TestSavingAHiddenConnectionKeepsIt(t *testing.T) {
	home := newRecordingServer(t)
	m := storedModel("stored", home.URL+"/v1", workspaceKey, false)
	m.Description = "kept"
	m.Parameters.CustomHeaders = map[string]string{"X-Team": "rag"}
	call := newModelRoutes(t, m)
	scoped := modelCaller{apiKey: true}

	rec := call(scoped, "GET /models/stored", nil)
	var got struct {
		Data struct {
			Parameters map[string]any `json:"parameters"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got), rec.Body.String())
	require.Empty(t, got.Data.Parameters["base_url"])

	rec = call(scoped, "PUT /models/stored", gin.H{"display_name": "New", "parameters": got.Data.Parameters})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"api_key":{"configured":true}`)
	assert.Contains(t, rec.Body.String(), `"description":"kept"`)

	rec = call(modelCaller{}, "/models/stored/debug", url.Values{"input": {"q"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, home.received(), "Bearer "+workspaceKey)
	assert.Contains(t, home.received(), "X-Team: rag")
}

// A caller that cannot see the headers and the spec keeps them with their
// server, and does not carry them to another one.
func TestHiddenModelHeadersStayWithTheirServer(t *testing.T) {
	scoped := modelCaller{apiKey: true}
	for _, tc := range []struct {
		name string
		body func(home, other string) gin.H
		kept bool
	}{
		{"other path", func(home, _ string) gin.H {
			return gin.H{"parameters": gin.H{"base_url": home + "/v2", "provider": "generic"}}
		}, true},
		{"parameters omitted", func(_, _ string) gin.H { return gin.H{"display_name": "New"} }, true},
		{"other server", func(_, other string) gin.H {
			return gin.H{"parameters": gin.H{"base_url": other + "/v1", "provider": "generic"}}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, other := newRecordingServer(t), newRecordingServer(t)
			m := storedModel("stored", home.URL+"/v1", workspaceKey, false)
			m.Parameters.CustomHeaders = map[string]string{"X-Team": "rag"}
			call := newModelRoutes(t, m)

			rec := call(scoped, "PUT /models/stored", tc.body(home.URL, other.URL))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			rec = call(modelCaller{}, "GET /models/stored", nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, tc.kept, strings.Contains(rec.Body.String(), "X-Team"), rec.Body.String())
		})
	}
}

// With a blank base URL the vendor decides the server, so a new vendor is a move.
func TestHiddenModelHeadersDoNotFollowAnotherVendor(t *testing.T) {
	m := storedModel("stored", "", workspaceKey, false)
	m.Parameters.Provider = "deepseek"
	m.Parameters.CustomHeaders = map[string]string{"X-Team": "rag"}
	call := newModelRoutes(t, m)

	rec := call(modelCaller{apiKey: true}, "PUT /models/stored",
		gin.H{"parameters": gin.H{"base_url": "", "provider": "moonshot"}})
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	rec = call(modelCaller{}, "GET /models/stored", nil)
	assert.NotContains(t, rec.Body.String(), "X-Team")
}

func TestMultimodalTestRouteIsGone(t *testing.T) {
	rec := newModelRoutes(t)(modelCaller{systemAdmin: true}, "/initialization/multimodal/test", gin.H{})
	assert.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
}
