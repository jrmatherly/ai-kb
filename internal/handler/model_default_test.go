package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubDefaultModelService struct {
	stubUpdateModelService
	created *types.Model
}

func (s *stubDefaultModelService) CreateModel(_ context.Context, m *types.Model) error {
	s.created = m
	return nil
}

func serveModelDefault(t *testing.T, svc *stubDefaultModelService, method, path, body string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := &ModelHandler{service: svc}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(7)) })
	r.POST("/models", h.CreateModel)
	r.PUT("/models/:id", h.UpdateModel)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Less(t, w.Code, http.StatusBadRequest, w.Body.String())
}

func TestCreateModelStoresIsDefault(t *testing.T) {
	for body, want := range map[string]bool{
		`{"name":"m","type":"KnowledgeQA","source":"remote","parameters":{},"is_default":true}`: true,
		`{"name":"m","type":"KnowledgeQA","source":"remote","parameters":{}}`:                   false,
	} {
		svc := &stubDefaultModelService{}
		serveModelDefault(t, svc, http.MethodPost, "/models", body)
		require.NotNil(t, svc.created, body)
		assert.Equal(t, want, svc.created.IsDefault, body)
	}
}

func TestUpdateModelIsDefault(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		stored, want bool
	}{
		{name: "set", body: `{"is_default":true}`, want: true},
		{name: "unset", body: `{"is_default":false}`, stored: true},
		// The model editor never sends the field.
		{name: "omitted keeps it", body: `{"display_name":"n"}`, stored: true, want: true},
		{name: "another type drops it", body: `{"type":"Rerank"}`, stored: true},
		{name: "another type sets it", body: `{"type":"Rerank","is_default":true}`, stored: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &stubDefaultModelService{}
			svc.stored = &types.Model{ID: "m", Name: "m", Type: types.ModelTypeKnowledgeQA, IsDefault: tc.stored}
			serveModelDefault(t, svc, http.MethodPut, "/models/m", tc.body)
			require.NotNil(t, svc.updated)
			assert.Equal(t, tc.want, svc.updated.IsDefault)
		})
	}
}
