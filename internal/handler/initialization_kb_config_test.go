package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	apperrors "github.com/jrmatherly/ai-kb/internal/errors"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func configuredKB() *types.KnowledgeBase {
	backend := "backend-1"
	return &types.KnowledgeBase{
		ID: "kb-1", TenantID: 7, SummaryModelID: "old", EmbeddingModelID: "emb",
		ChunkingConfig: types.ChunkingConfig{
			ChunkSize: 800, ChunkOverlap: 120, Separators: []string{"\n"}, EnableParentChild: true,
			ParserEngineRules: []types.ParserEngineRule{{FileTypes: []string{"pdf"}, Engine: "mineru"}},
		},
		VLMConfig: types.VLMConfig{Enabled: true, ModelID: "vlm", DescriptionLanguage: "English"},
		ASRConfig: types.ASRConfig{Enabled: true, ModelID: "asr", Language: "en"},
		ExtractConfig: &types.ExtractConfig{
			Enabled: true, Text: "Ann knows Bob", Tags: []string{"knows"},
			Nodes:     []*types.GraphNode{{Name: "Ann"}, {Name: "Bob"}},
			Relations: []*types.GraphRelation{{Node1: "Ann", Node2: "Bob", Type: "knows"}},
		},
		QuestionGenerationConfig: &types.QuestionGenerationConfig{Enabled: true, QuestionCount: 5},
		StorageProviderConfig:    &types.StorageProviderConfig{Provider: "minio"},
		StorageBackendID:         &backend,
	}
}

// PUT /initialization/config changes what the body names. The CLI and the SDK
// send only model IDs, which must not reset everything else.
func TestUpdateKBConfigKeepsOmittedSettings(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		change     func(*types.KnowledgeBase)
	}{
		{name: "models only", body: `{}`, change: func(*types.KnowledgeBase) {}},
		{
			name: "vision model switched off", body: `{"vlm_config":{"enabled":false,"model_id":"vlm"}}`,
			change: func(kb *types.KnowledgeBase) { kb.VLMConfig = types.VLMConfig{} },
		},
		{
			name: "one chunking value", body: `{"documentSplitting":{"chunkSize":512}}`,
			change: func(kb *types.KnowledgeBase) { kb.ChunkingConfig.ChunkSize = 512 },
		},
		{
			name: "chunking cleared",
			body: `{"documentSplitting":{"chunkOverlap":0,"parserEngineRules":[],"enableParentChild":false}}`,
			change: func(kb *types.KnowledgeBase) {
				kb.ChunkingConfig.ChunkOverlap = 0
				kb.ChunkingConfig.ParserEngineRules = []types.ParserEngineRule{}
				kb.ChunkingConfig.EnableParentChild = false
			},
		},
		{
			name: "vision off", body: `{"multimodal":{"enabled":false}}`,
			change: func(kb *types.KnowledgeBase) { kb.VLMConfig = types.VLMConfig{} },
		},
		{
			name: "vision on without a model", body: `{"multimodal":{"enabled":true}}`,
			change: func(*types.KnowledgeBase) {},
		},
		{
			name: "vision model only", body: `{"vlm_config":{"enabled":true,"model_id":"vlm-2"}}`,
			change: func(kb *types.KnowledgeBase) { kb.VLMConfig = types.VLMConfig{Enabled: true, ModelID: "vlm-2"} },
		},
		{
			name: "vision section",
			body: `{"vlm_config":{"enabled":true,"model_id":"v",` +
				`"description_language":"French","custom_instructions":"c"}}`,
			change: func(kb *types.KnowledgeBase) {
				kb.VLMConfig = types.VLMConfig{
					Enabled: true, ModelID: "v", DescriptionLanguage: "French", CustomInstructions: "c",
				}
			},
		},
		{
			name:   "vision off wins over its model",
			body:   `{"multimodal":{"enabled":false},"vlm_config":{"enabled":true,"model_id":"v"}}`,
			change: func(kb *types.KnowledgeBase) { kb.VLMConfig = types.VLMConfig{} },
		},
		{
			name: "speech off", body: `{"asr_config":{"enabled":false}}`,
			change: func(kb *types.KnowledgeBase) { kb.ASRConfig = types.ASRConfig{} },
		},
		{
			name: "graph off", body: `{"nodeExtract":{"enabled":false}}`,
			change: func(kb *types.KnowledgeBase) { kb.ExtractConfig.Enabled = false },
		},
		{
			name: "questions off", body: `{"questionGeneration":{"enabled":false}}`,
			change: func(kb *types.KnowledgeBase) { kb.QuestionGenerationConfig = &types.QuestionGenerationConfig{} },
		},
		{
			name: "storage", body: `{"storageProvider":"local"}`,
			change: func(kb *types.KnowledgeBase) { kb.StorageProviderConfig.Provider = "local" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			updated, errs := putKBConfig(t, configuredKB(), tc.body)
			require.Empty(t, errs)
			want := configuredKB()
			want.SummaryModelID = "new"
			tc.change(want)
			assert.Equal(t, want, updated)
		})
	}
}

// Turning on graph indexing stores a config without an example. The caller
// that sets the models did not touch it.
func TestUpdateKBConfigIgnoresStoredGraphConfig(t *testing.T) {
	kb := configuredKB()
	kb.ExtractConfig = &types.ExtractConfig{Enabled: true}
	updated, errs := putKBConfig(t, kb, `{}`)
	require.Empty(t, errs)
	assert.Equal(t, "new", updated.SummaryModelID)
	assert.True(t, updated.ExtractConfig.Enabled)

	_, errs = putKBConfig(t, configuredKB(), `{"nodeExtract":{"enabled":true}}`)
	assert.NotEmpty(t, errs, "a sent graph config still needs its example")
}

// The answer must not be "updated" when the sent model cannot be used, or when
// the files that forbid a change cannot be counted.
func TestUpdateKBConfigRefusesWhatItCannotCheck(t *testing.T) {
	for _, body := range []string{
		`{"vlm_config":{"enabled":true,"model_id":"missing"}}`,
		`{"asr_config":{"enabled":true,"model_id":"missing"}}`,
		`{"embeddingModelId":"count-fails"}`,
		`{"storageBackendId":"count-fails"}`,
		`{"vlm_config":{"enabled":true}}`,
		`{"multimodal":{"enabled":true},"vlm_config":{"enabled":true,"model_id":""}}`,
		`{"asr_config":{"enabled":true}}`,
	} {
		updated, errs := putKBConfig(t, configuredKB(), body)
		require.NotEmpty(t, errs, body)
		assert.Nil(t, updated, body)
		want := http.StatusBadRequest
		if strings.Contains(body, "count-fails") {
			want = http.StatusInternalServerError
		}
		var appErr *apperrors.AppError
		require.ErrorAs(t, errs[0].Err, &appErr, body)
		assert.Equal(t, want, appErr.HTTPCode, body)
	}
}

// The GET config reports multimodal.enabled as true for any non-local storage,
// so sending it back must not fail when there is no vision model.
func TestUpdateKBConfigAcceptsReportedMultimodalFlag(t *testing.T) {
	kb := configuredKB()
	kb.VLMConfig = types.VLMConfig{}
	updated, errs := putKBConfig(t, kb, `{"multimodal":{"enabled":true}}`)
	require.Empty(t, errs)
	assert.Empty(t, updated.VLMConfig)
}

// putKBConfig sends body, plus the required chat model, and returns the row
// that was saved.
func putKBConfig(t *testing.T, kb *types.KnowledgeBase, body string) (*types.KnowledgeBase, []*gin.Error) {
	t.Helper()
	repo := &stubInitializationKBRepo{}
	h := &InitializationHandler{
		kbService:    &stubInitializationKBService{kb: kb},
		kbRepository: repo,
		modelService: &stubTenantStampModelService{
			getModelByID: func(_ context.Context, id string) (*types.Model, error) {
				if id == "missing" {
					return nil, errors.New("model is currently downloading")
				}
				return &types.Model{ID: id, TenantID: 7}, nil
			},
		},
		knowledgeService: &stubKnowledgeCount{fails: strings.Contains(body, "count-fails")},
		storageResolver:  stubStorageResolver{},
	}
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Params = gin.Params{{Key: "kbId", Value: "kb-1"}}
	body = strings.Replace(body, "{", `{"llmModelId":"new",`, 1)
	body = strings.Replace(body, ",}", "}", 1)
	req := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req.WithContext(types.WithCaller(req.Context(), types.Caller{
		TenantID: 7, UserID: "u", Role: types.TenantRoleAdmin,
	}))

	h.UpdateKBConfig(c)
	return repo.updated, c.Errors
}

type stubStorageResolver struct {
	interfaces.StorageBackendResolver
}

func (stubStorageResolver) ResolveBackend(
	_ context.Context, _ *types.Tenant, id, _ string,
) (*types.StorageBackend, error) {
	return &types.StorageBackend{ID: id, Provider: "minio"}, nil
}

type stubKnowledgeCount struct {
	interfaces.KnowledgeService
	fails bool
}

func (s *stubKnowledgeCount) ListPagedKnowledgeByKnowledgeBaseID(
	context.Context, string, *types.Pagination, types.KnowledgeListFilter,
) (*types.PageResult, error) {
	if s.fails {
		return nil, errors.New("database is down")
	}
	return &types.PageResult{}, nil
}
