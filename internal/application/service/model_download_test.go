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
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type downloadFixture struct {
	svc  interfaces.ModelService
	repo interfaces.ModelRepository
	ctx  context.Context
}

func newDownloadFixture(t *testing.T, ollamaURL string) downloadFixture {
	t.Helper()
	t.Setenv("OLLAMA_BASE_URL", ollamaURL)
	ollamaService, err := ollama.GetOllamaService()
	require.NoError(t, err)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // the download writes from its own goroutine
	require.NoError(t, db.AutoMigrate(&types.Model{}))
	repo := repository.NewModelRepository(db)
	return downloadFixture{
		svc:  NewModelService(repo, nil, nil, ollamaService, nil, nil),
		repo: repo,
		ctx:  context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7)),
	}
}

func (f downloadFixture) createDefault(t *testing.T, id string, source types.ModelSource) {
	t.Helper()
	require.NoError(t, f.svc.CreateModel(f.ctx, &types.Model{
		ID: id, TenantID: 7, Name: id + ":latest", Type: types.ModelTypeKnowledgeQA, Source: source, IsDefault: true,
	}))
}

func (f downloadFixture) model(t *testing.T, id string) *types.Model {
	t.Helper()
	m, err := f.repo.GetByID(f.ctx, 7, id)
	require.NoError(t, err)
	require.NotNil(t, m)
	return m
}

func (f downloadFixture) waitForStatus(t *testing.T, id string, want types.ModelStatus) {
	t.Helper()
	require.Eventually(t, func() bool {
		return f.model(t, id).Status != types.ModelStatusDownloading
	}, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, want, f.model(t, id).Status)
}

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
	f := newDownloadFixture(t, srv.URL)

	f.createDefault(t, "slow", types.ModelSourceLocal)
	f.createDefault(t, "newer", types.ModelSourceRemote)
	finish()

	f.waitForStatus(t, "slow", types.ModelStatusActive)
	assert.False(t, f.model(t, "slow").IsDefault)
	assert.True(t, f.model(t, "newer").IsDefault)
}

// The API and the SDK also accept a vendor as the source. Ollama has nothing to
// download for it.
func TestCreateModelDownloadsOnlyLocalModels(t *testing.T) {
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	f := newDownloadFixture(t, stopped.URL)
	f.createDefault(t, "vendor", types.ModelSource("jina"))
	assert.Equal(t, types.ModelStatusActive, f.model(t, "vendor").Status)
}

func TestFailedDownloadKeepsWorkingDefault(t *testing.T) {
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[]}`))
		case "/api/pull":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"no such model"}`))
		}
	}))
	defer refusing.Close()
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()

	for name, url := range map[string]string{"pull refused": refusing.URL, "ollama unreachable": stopped.URL} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("OLLAMA_OPTIONAL", "true")
			f := newDownloadFixture(t, url)
			f.createDefault(t, "working", types.ModelSourceRemote)
			f.createDefault(t, "missing", types.ModelSourceLocal)

			f.waitForStatus(t, "missing", types.ModelStatusDownloadFailed)
			assert.True(t, f.model(t, "working").IsDefault)
		})
	}
}
