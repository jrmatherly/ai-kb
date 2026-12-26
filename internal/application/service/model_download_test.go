package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jrmatherly/ai-kb/internal/application/repository"
	"github.com/jrmatherly/ai-kb/internal/models/utils/ollama"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// A download can take minutes. Another model made the default meanwhile must
// stay the default when it ends.
func TestFinishedDownloadKeepsNewerDefault(t *testing.T) {
	downloading := make(chan struct{})
	finish := sync.OnceFunc(func() { close(downloading) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			<-downloading
			_, _ = w.Write([]byte(`{"models":[{"name":"slow:latest","model":"slow:latest"}]}`))
		}
	}))
	defer srv.Close()
	defer finish() // srv.Close waits for the handler
	t.Setenv("OLLAMA_BASE_URL", srv.URL)
	ollamaService, err := ollama.GetOllamaService()
	require.NoError(t, err)

	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Model{}))
	repo := repository.NewModelRepository(db)
	svc := NewModelService(repo, nil, nil, ollamaService, nil, nil)
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))

	model := func(id, name string, source types.ModelSource) *types.Model {
		return &types.Model{
			ID: id, TenantID: 7, Name: name, Type: types.ModelTypeKnowledgeQA, Source: source, IsDefault: true,
		}
	}
	require.NoError(t, svc.CreateModel(ctx, model("slow", "slow:latest", types.ModelSourceLocal)))
	require.NoError(t, svc.CreateModel(ctx, model("newer", "newer", types.ModelSourceRemote)))
	finish()

	var slow *types.Model
	require.Eventually(t, func() bool {
		slow, err = repo.GetByID(ctx, 7, "slow")
		return err == nil && slow.Status == types.ModelStatusActive
	}, 5*time.Second, 10*time.Millisecond)
	assert.False(t, slow.IsDefault)
	newer, err := repo.GetByID(ctx, 7, "newer")
	require.NoError(t, err)
	assert.True(t, newer.IsDefault)
}
