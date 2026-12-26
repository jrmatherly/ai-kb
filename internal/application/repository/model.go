package repository

import (
	"context"
	"errors"

	"github.com/jrmatherly/ai-kb/internal/types"
	"github.com/jrmatherly/ai-kb/internal/types/interfaces"
	"gorm.io/gorm"
)

// modelRepository implements the model repository interface
type modelRepository struct {
	db *gorm.DB
}

// NewModelRepository creates a new model repository
func NewModelRepository(db *gorm.DB) interfaces.ModelRepository {
	return &modelRepository{db: db}
}

// Create creates a new model
func (r *modelRepository) Create(ctx context.Context, m *types.Model) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(m).Error; err != nil {
			return err
		}
		return clearOtherDefaults(tx, m)
	})
}

// clearOtherDefaults keeps one default per workspace and type. Built-in rows
// have their own: they belong to an ordinary workspace, whose admins must not
// unset the default that every other workspace falls back to. A model that is
// still downloading, or failed to, does not replace a working default; the
// update that makes it active does.
func clearOtherDefaults(tx *gorm.DB, m *types.Model) error {
	if !m.IsDefault || m.Status == types.ModelStatusDownloading || m.Status == types.ModelStatusDownloadFailed {
		return nil
	}
	return tx.Model(&types.Model{}).Where(
		"tenant_id = ? AND type = ? AND is_builtin = ? AND is_default = ? AND id <> ?",
		m.TenantID, m.Type, m.IsBuiltin, true, m.ID,
	).Update("is_default", false).Error
}

// GetByID retrieves a model by ID
func (r *modelRepository) GetByID(ctx context.Context, tenantID uint64, id string) (*types.Model, error) {
	var m types.Model
	if err := r.db.WithContext(ctx).Where("id = ?", id).Where(
		"(tenant_id = ? OR is_builtin = true)", tenantID,
	).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &m, nil
}

// List lists models with optional filtering
func (r *modelRepository) List(
	ctx context.Context, tenantID uint64, modelType types.ModelType, source types.ModelSource,
) ([]*types.Model, error) {
	var models []*types.Model
	query := r.db.WithContext(ctx).Where(
		"(tenant_id = ? OR is_builtin = true)", tenantID,
	)

	if modelType != "" {
		query = query.Where("type = ?", modelType)
	}

	if source != "" {
		query = query.Where("source = ?", source)
	}

	if err := query.Find(&models).Error; err != nil {
		return nil, err
	}

	return models, nil
}

// Update updates a model
func (r *modelRepository) Update(ctx context.Context, m *types.Model) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Use Select to explicitly update all fields, including zero values like false
		res := tx.Debug().Model(&types.Model{}).Where(
			"id = ? AND tenant_id = ?", m.ID, m.TenantID,
		).Select("*").Updates(m)
		if res.Error != nil || res.RowsAffected == 0 {
			return res.Error // a deleted model replaces no default
		}
		return clearOtherDefaults(tx, m)
	})
}

// Delete deletes a model
func (r *modelRepository) Delete(ctx context.Context, tenantID uint64, id string) error {
	return r.db.WithContext(ctx).Where(
		"id = ? AND tenant_id = ?", id, tenantID,
	).Delete(&types.Model{}).Error
}
