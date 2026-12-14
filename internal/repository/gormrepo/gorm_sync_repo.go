package gormrepo

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/idgen"
	"algorithm-platform/internal/repository/dao"
)

// gormSyncRepo applies central-authoritative snapshots on an offline deployment.
type gormSyncRepo struct {
	db *gorm.DB
}

var _ port.SyncRepository = (*gormSyncRepo)(nil)

// NewGORMSyncRepository creates the sync repository.
func NewGORMSyncRepository(db *gorm.DB) *gormSyncRepo {
	return &gormSyncRepo{db: db}
}

// ApplyAlgorithmSnapshot makes the local rows of one algorithm match the central snapshot.
// Everything runs in one transaction so a failure never leaves a half-applied version set.
func (r *gormSyncRepo) ApplyAlgorithmSnapshot(ctx context.Context, algo *entity.Algorithm, versions []entity.AlgorithmVersion) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := upsertSyncedAlgorithm(tx, algo); err != nil {
			return err
		}
		return replaceSyncedVersions(tx, algo.ID, versions)
	})
}

// upsertSyncedAlgorithm writes the algorithm row, adopting the central identity when the local
// row has the same code but a different ID (central is authoritative).
func upsertSyncedAlgorithm(tx *gorm.DB, algo *entity.Algorithm) error {
	var local dao.AlgorithmModel
	err := tx.Where("code = ?", algo.Code).Take(&local).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		return tx.Create(syncedAlgorithmModel(algo)).Error
	case err != nil:
		return err
	case local.ID != algo.ID:
		if err := deleteAlgorithmRows(tx, local.ID); err != nil {
			return err
		}
		return tx.Create(syncedAlgorithmModel(algo)).Error
	default:
		return tx.Model(&dao.AlgorithmModel{}).Where("id = ?", algo.ID).Updates(map[string]any{
			"name":        algo.Name,
			"description": algo.Description,
			"category":    algo.Category,
			"author":      algo.Author,
			"language":    string(algo.Language),
			"scene":       algo.Scene,
			"stateful":    algo.Stateful,
			"update_user": algo.UpdateUser,
			"updated_at":  algo.UpdatedAt,
		}).Error
	}
}

// syncedAlgorithmModel builds the persisted row; the listen port is assigned by the local
// runtime and must never be copied from another machine.
func syncedAlgorithmModel(algo *entity.Algorithm) *dao.AlgorithmModel {
	m := dao.NewAlgorithmModel(algo)
	m.Port = 0
	return &m
}

// deleteAlgorithmRows removes an algorithm and its dependent rows explicitly so the replacement
// works on every dialect, including databases without FK cascade.
func deleteAlgorithmRows(tx *gorm.DB, algorithmID string) error {
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.VersionFileModel{}).Error; err != nil {
		return err
	}
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.ChangeLogModel{}).Error; err != nil {
		return err
	}
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.VersionModel{}).Error; err != nil {
		return err
	}
	return tx.Where("id = ?", algorithmID).Delete(&dao.AlgorithmModel{}).Error
}

// replaceSyncedVersions rewrites the whole version set of an algorithm. Clearing the previous
// rows first avoids conflicts with the unique (algorithm_id, version) index and the partial
// one-active index while the snapshot is inserted.
// Change logs are deleted on purpose: the offline deployment is a read-only mirror of the
// central data, so local audit rows (and sessions, dropped by the caller) are discarded when
// central data replaces them; the central node keeps the authoritative audit history.
// TODO(ops): objects uploaded before a failed apply, and objects of versions deleted centrally,
// become orphaned blobs that are never reclaimed; add a storage GC or a cleanup manifest later.
func replaceSyncedVersions(tx *gorm.DB, algorithmID string, versions []entity.AlgorithmVersion) error {
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.VersionFileModel{}).Error; err != nil {
		return err
	}
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.ChangeLogModel{}).Error; err != nil {
		return err
	}
	if err := tx.Where("algorithm_id = ?", algorithmID).Delete(&dao.VersionModel{}).Error; err != nil {
		return err
	}

	now := time.Now()
	activeID := ""
	for i := range versions {
		v := &versions[i]
		m := dao.NewVersionModel(v)
		m.AlgorithmID = algorithmID
		m.IsActive = false
		if err := tx.Create(&m).Error; err != nil {
			return err
		}
		for j := range v.Files {
			fm := dao.NewVersionFileModel(idgen.New("f"), v.ID, algorithmID, v.Files[j], j, now)
			if err := tx.Create(&fm).Error; err != nil {
				return err
			}
		}
		if v.IsActive {
			activeID = v.ID
		}
	}
	if activeID == "" {
		return nil
	}
	return tx.Model(&dao.VersionModel{}).Where("id = ?", activeID).Update("is_active", true).Error
}
