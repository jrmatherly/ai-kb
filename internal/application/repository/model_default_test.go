package repository

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestModelRepositoryKeepsOneDefaultPerType(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Model{}))
	repo := NewModelRepository(db)
	ctx := context.Background()

	model := func(id string, tenantID uint64, modelType types.ModelType, isDefault bool) *types.Model {
		return &types.Model{ID: id, TenantID: tenantID, Name: id, Type: modelType, IsDefault: isDefault}
	}
	// Built-in rows live in an ordinary workspace; its admins must not be able
	// to unset the default every other workspace falls back to.
	builtin := model("builtin", 1, types.ModelTypeKnowledgeQA, true)
	builtin.IsBuiltin = true
	for _, m := range []*types.Model{
		builtin,
		model("rerank", 1, types.ModelTypeRerank, true),
		model("other-workspace", 2, types.ModelTypeKnowledgeQA, true),
		model("first", 1, types.ModelTypeKnowledgeQA, true),
	} {
		require.NoError(t, repo.Create(ctx, m))
	}
	defaults := func() []string {
		var ids []string
		require.NoError(t, db.Model(&types.Model{}).Where("is_default = ?", true).Order("id").Pluck("id", &ids).Error)
		return ids
	}
	require.Equal(t, []string{"builtin", "first", "other-workspace", "rerank"}, defaults())

	second := model("second", 1, types.ModelTypeKnowledgeQA, true)
	require.NoError(t, repo.Create(ctx, second))
	assert.Equal(t, []string{"builtin", "other-workspace", "rerank", "second"}, defaults(), "create")

	require.NoError(t, repo.Update(ctx, model("first", 1, types.ModelTypeKnowledgeQA, true)))
	assert.Equal(t, []string{"builtin", "first", "other-workspace", "rerank"}, defaults(), "update")

	require.NoError(t, repo.Update(ctx, builtin))
	assert.Equal(t, []string{"builtin", "first", "other-workspace", "rerank"}, defaults(), "built-in update")

	require.NoError(t, repo.Update(ctx, model("first", 1, types.ModelTypeKnowledgeQA, false)))
	assert.Equal(t, []string{"builtin", "other-workspace", "rerank"}, defaults(), "unset")

	// A model that cannot run yet does not replace the working default.
	require.NoError(t, repo.Update(ctx, second))
	pulling := model("pulling", 1, types.ModelTypeKnowledgeQA, true)
	pulling.Status = types.ModelStatusDownloading
	require.NoError(t, repo.Create(ctx, pulling))
	assert.Contains(t, defaults(), "second", "while downloading")
	pulling.Status = types.ModelStatusDownloadFailed
	require.NoError(t, repo.Update(ctx, pulling))
	assert.Contains(t, defaults(), "second", "after a failed download")
	pulling.Status = types.ModelStatusActive
	require.NoError(t, repo.Update(ctx, pulling))
	assert.NotContains(t, defaults(), "second", "once it is active")

	require.NoError(t, repo.Delete(ctx, 1, second.ID))
	require.NoError(t, repo.Update(ctx, second))
	assert.Contains(t, defaults(), "pulling", "after an update of a deleted model")
}
