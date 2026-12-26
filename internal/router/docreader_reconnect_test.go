package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/jrmatherly/ai-kb/internal/config"
	"github.com/jrmatherly/ai-kb/internal/handler"
	"github.com/jrmatherly/ai-kb/internal/middleware"
	"github.com/jrmatherly/ai-kb/internal/types"
)

// The document reader is shared by every workspace, so a workspace role or an
// API key must not be able to replace it.
func TestDocReaderReconnectNeedsSystemAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fullKey := &types.TenantAPIKeyScope{ScopeType: types.APIKeyScopeTenant, FullAccess: true}
	for _, enforce := range []bool{false, true} {
		for _, tc := range []struct {
			name        string
			systemAdmin bool
			key         *types.TenantAPIKeyScope
			want        int
		}{
			{"workspace owner", false, nil, http.StatusForbidden},
			{"full-access API key", false, fullKey, http.StatusForbidden},
			// Past the guard: the handler refuses the blank address.
			{"system administrator", true, nil, http.StatusBadRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				g := &rbacGuards{
					cfg:              &config.Config{Tenant: &config.TenantConfig{EnableRBAC: &enforce}},
					apiKeyAuthorizer: middleware.NewAPIKeyRouteAuthorizer(),
				}
				engine := gin.New()
				engine.Use(middleware.ErrorHandler(), func(c *gin.Context) {
					ctx := types.WithCaller(c.Request.Context(), types.Caller{
						TenantID: 1, UserID: "u", Role: types.TenantRoleOwner,
					})
					ctx = context.WithValue(ctx, types.SystemAdminContextKey, tc.systemAdmin)
					if tc.key != nil {
						ctx = types.WithTenantAPIKeyScope(ctx, *tc.key)
					}
					c.Request = c.Request.WithContext(ctx)
				}, g.apiKeyAuthorizer.Middleware())
				RegisterSystemRoutes(engine.Group("/api/v1"), &handler.SystemHandler{}, g)

				w := httptest.NewRecorder()
				engine.ServeHTTP(w, httptest.NewRequest(
					http.MethodPost, "/api/v1/system/docreader/reconnect", strings.NewReader(`{"addr":" "}`)))
				require.Equal(t, tc.want, w.Code, w.Body.String())
			})
		}
	}
}
