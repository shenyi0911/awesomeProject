package gormrepo

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/enum"
	"algorithm-platform/internal/domain/errs"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/idgen"
	"algorithm-platform/internal/repository/dao"
)

// gormVersionRepo is the GORM implementation of the version repository and version resolver.
type gormVersionRepo struct {
	db *gorm.DB
}

var (
	_ port.VersionRepository = (*gormVersionRepo)(nil)
	_ port.VersionResolver   = (*gormVersionRepo)(nil)
)

// NewGORMVersionRepository creates the version repository.
func NewGORMVersionRepository(db *gorm.DB) *gormVersionRepo {
	return &gormVersionRepo{db: db}
}

// saveFilesTx rewrites the version file set in one transaction (idempotent).
func saveFilesTx(tx *gorm.DB, versionID, algorithmID string, files []entity.AlgorithmFile) error {
	if err := tx.Where("version_id = ?", versionID).Delete(&dao.VersionFileModel{}).Error; err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	now := time.Now()
	models := make([]dao.VersionFileModel, 0, len(files))
	for i, f := range files {
		models = append(models, dao.NewVersionFileModel(idgen.New("f"), versionID, algorithmID, f, i, now))
	}
	return tx.Omit(clause.Associations).Create(&models).Error
}

func (r *gormVersionRepo) Create(ctx context.Context, v *entity.AlgorithmVersion) error {
	if v.IsActive && v.Status != enum.VersionStatusReleased {
		return errs.New(errs.KindConflict, "only a released version can be active")
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialize lifecycle decisions per algorithm. The partial unique indexes on
		// PostgreSQL are a second line of defense; this lock also protects MySQL.
		if err := lockAlgorithm(tx, v.AlgorithmID); err != nil {
			return err
		}
		if v.Status == enum.VersionStatusDraft {
			var count int64
			if err := tx.Model(&dao.VersionModel{}).
				Where("algorithm_id = ? AND status = ?", v.AlgorithmID, string(enum.VersionStatusDraft)).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return errs.New(errs.KindConflict, "an algorithm can have only one draft version")
			}
		}
		if v.IsActive {
			var count int64
			if err := tx.Model(&dao.VersionModel{}).
				Where("algorithm_id = ? AND is_active = ?", v.AlgorithmID, true).
				Count(&count).Error; err != nil {
				return err
			}
			if count > 0 {
				return errs.New(errs.KindConflict, "an algorithm can have only one active version")
			}
		}
		m := dao.NewVersionModel(v)
		if err := tx.Omit(clause.Associations).Create(&m).Error; err != nil {
			return err
		}
		return saveFilesTx(tx, v.ID, v.AlgorithmID, v.Files)
	})
	if err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return errs.New(errs.KindConflict, "version already exists: "+v.Version)
		}
		return err
	}
	return nil
}

// UpdateMeta updates version metadata only, leaving status and files untouched.
func (r *gormVersionRepo) UpdateMeta(ctx context.Context, v *entity.AlgorithmVersion) error {
	res := r.db.WithContext(ctx).Model(&dao.VersionModel{}).
		Where("id = ? AND status = ?", v.ID, "draft").
		Updates(map[string]any{
			"description":    v.Description,
			"entry_point":    v.EntryPoint,
			"parameter_spec": v.ParameterSpec,
			"release_note":   v.ReleaseNote,
			"updated_at":     time.Now(),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		// The status guard also covers a concurrent publish between the service check and this update.
		return errs.New(errs.KindConflict, "only draft version can be edited; archived/published versions are immutable")
	}
	return nil
}

// SaveFiles overwrites version files. The revision check turns concurrent edits into a conflict,
// and the status guard makes released/archived versions immutable at the database level: since
// status transitions no longer bump the revision, a concurrent publish must not be able to slip
// past an in-flight upload.
func (r *gormVersionRepo) SaveFiles(ctx context.Context, versionID, algorithmID string, files []entity.AlgorithmFile, expectedRevision int64) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&dao.VersionModel{}).
			Where("id = ? AND revision = ? AND status = ?", versionID, expectedRevision, "draft").
			Updates(map[string]any{
				"revision":   gorm.Expr("revision + 1"),
				"updated_at": time.Now(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errs.New(errs.KindConflict, "version files were modified concurrently or the version is no longer draft")
		}
		return saveFilesTx(tx, versionID, algorithmID, files)
	})
}

func (r *gormVersionRepo) Delete(ctx context.Context, id string) error {
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&dao.VersionModel{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.NotFoundf("version not found: %s", id)
	}
	return nil
}

// loadFiles returns the files of one version in stable order.
func (r *gormVersionRepo) loadFiles(ctx context.Context, versionID string) ([]entity.AlgorithmFile, error) {
	var models []dao.VersionFileModel
	if err := r.db.WithContext(ctx).
		Where("version_id = ?", versionID).
		Order("sort_order ASC, id ASC").
		Find(&models).Error; err != nil {
		return nil, err
	}
	files := make([]entity.AlgorithmFile, 0, len(models))
	for _, m := range models {
		files = append(files, m.ToEntity())
	}
	return files, nil
}

// loadFilesBatch loads files for multiple versions at once, avoiding N+1 queries in list scenarios.
func (r *gormVersionRepo) loadFilesBatch(ctx context.Context, versionIDs []string) (map[string][]entity.AlgorithmFile, error) {
	out := make(map[string][]entity.AlgorithmFile, len(versionIDs))
	if len(versionIDs) == 0 {
		return out, nil
	}
	var models []dao.VersionFileModel
	if err := r.db.WithContext(ctx).
		Where("version_id IN ?", versionIDs).
		Order("sort_order ASC, id ASC").
		Find(&models).Error; err != nil {
		return nil, err
	}
	for _, m := range models {
		out[m.VersionID] = append(out[m.VersionID], m.ToEntity())
	}
	return out, nil
}

func (r *gormVersionRepo) GetByID(ctx context.Context, id string) (*entity.AlgorithmVersion, error) {
	var m dao.VersionModel
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.NotFoundf("version not found: %s", id)
		}
		return nil, err
	}
	v := m.ToEntity()
	files, err := r.loadFiles(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	v.Files = files
	return v, nil
}

// versionFilter builds the shared algorithm/version/status filter.
func (r *gormVersionRepo) versionFilter(ctx context.Context, algorithmID, version, status string) *gorm.DB {
	q := r.db.WithContext(ctx).Model(&dao.VersionModel{}).Where("algorithm_id = ?", algorithmID)
	if version != "" {
		q = q.Where("LOWER(version) LIKE ?", likePattern(version))
	}
	if status != "" {
		q = q.Where("status = ?", status)
	}
	return q
}

func (r *gormVersionRepo) ListByAlgorithm(ctx context.Context, algorithmID string, filter request.VersionFilter) ([]entity.AlgorithmVersion, int, error) {
	status := string(filter.Status)
	var total int64
	if err := r.versionFilter(ctx, algorithmID, filter.Version, status).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	q := r.versionFilter(ctx, algorithmID, filter.Version, status)
	if filter.AfterID != "" {
		anchor, err := r.versionCursorAnchor(ctx, filter.AfterID)
		if err != nil {
			return nil, 0, err
		}
		// Keyset seek: only rows strictly before the anchor in (created_at DESC, id DESC).
		q = q.Where("(created_at < ? OR (created_at = ? AND id < ?))",
			anchor.CreatedAt, anchor.CreatedAt, anchor.ID)
	}

	var models []dao.VersionModel
	if err := q.Order("created_at DESC, id DESC").
		Limit(filter.Limit).
		Offset(filter.Offset).
		Find(&models).Error; err != nil {
		return nil, 0, err
	}

	ids := make([]string, 0, len(models))
	result := make([]entity.AlgorithmVersion, 0, len(models))
	for i := range models {
		result = append(result, *models[i].ToEntity())
		ids = append(ids, models[i].ID)
	}
	files, err := r.loadFilesBatch(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	for i := range result {
		result[i].Files = files[result[i].ID]
		if result[i].Files == nil {
			result[i].Files = []entity.AlgorithmFile{}
		}
	}
	return result, int(total), nil
}

// versionCursorAnchor resolves an afterId cursor to its sort key.
func (r *gormVersionRepo) versionCursorAnchor(ctx context.Context, id string) (*dao.VersionModel, error) {
	var anchor dao.VersionModel
	err := r.db.WithContext(ctx).Select("id", "created_at").Where("id = ?", id).First(&anchor).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.New(errs.KindBadRequest, "invalid afterId cursor")
	}
	if err != nil {
		return nil, err
	}
	return &anchor, nil
}

// ListAllByAlgorithm returns all versions of an algorithm (used by internal rules and stats).
func (r *gormVersionRepo) ListAllByAlgorithm(ctx context.Context, algorithmID string) ([]entity.AlgorithmVersion, error) {
	var models []dao.VersionModel
	if err := r.db.WithContext(ctx).
		Where("algorithm_id = ?", algorithmID).
		Order("created_at DESC, id DESC").
		Find(&models).Error; err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(models))
	result := make([]entity.AlgorithmVersion, 0, len(models))
	for i := range models {
		result = append(result, *models[i].ToEntity())
		ids = append(ids, models[i].ID)
	}
	files, err := r.loadFilesBatch(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range result {
		result[i].Files = files[result[i].ID]
		if result[i].Files == nil {
			result[i].Files = []entity.AlgorithmFile{}
		}
	}
	return result, nil
}

// ListAllByAlgorithms loads all versions for the supplied algorithms and batch-loads
// their file metadata with a single additional query. The result is ordered by
// algorithm ID, then newest version first.
func (r *gormVersionRepo) ListAllByAlgorithms(ctx context.Context, algorithmIDs []string) ([]entity.AlgorithmVersion, error) {
	if len(algorithmIDs) == 0 {
		return []entity.AlgorithmVersion{}, nil
	}

	// Remove empty and duplicate IDs to keep the query bounded and deterministic.
	ids := make([]string, 0, len(algorithmIDs))
	seen := make(map[string]struct{}, len(algorithmIDs))
	for _, id := range algorithmIDs {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return []entity.AlgorithmVersion{}, nil
	}

	var models []dao.VersionModel
	if err := r.db.WithContext(ctx).
		Where("algorithm_id IN ?", ids).
		Order("algorithm_id ASC, created_at DESC, id DESC").
		Find(&models).Error; err != nil {
		return nil, err
	}

	versionIDs := make([]string, 0, len(models))
	result := make([]entity.AlgorithmVersion, 0, len(models))
	for i := range models {
		result = append(result, *models[i].ToEntity())
		versionIDs = append(versionIDs, models[i].ID)
	}
	files, err := r.loadFilesBatch(ctx, versionIDs)
	if err != nil {
		return nil, err
	}
	for i := range result {
		result[i].Files = files[result[i].ID]
		if result[i].Files == nil {
			result[i].Files = []entity.AlgorithmFile{}
		}
	}
	return result, nil
}

// GetFile returns one version file by its version and relative name.
func (r *gormVersionRepo) GetFile(ctx context.Context, versionID, name string) (*entity.AlgorithmFile, error) {
	var m dao.VersionFileModel
	err := r.db.WithContext(ctx).Where("version_id = ? AND name = ?", versionID, name).Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.NotFoundf("version file not found: %s", name)
	}
	if err != nil {
		return nil, err
	}
	f := m.ToEntity()
	return &f, nil
}

func (r *gormVersionRepo) GetActiveByAlgorithm(ctx context.Context, algorithmID string) (*entity.AlgorithmVersion, error) {
	var m dao.VersionModel
	if err := r.db.WithContext(ctx).
		Where("algorithm_id = ? AND is_active = ?", algorithmID, true).
		First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.NotFoundf("no active version for algorithm: %s", algorithmID)
		}
		return nil, err
	}
	v := m.ToEntity()
	files, err := r.loadFiles(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	v.Files = files
	return v, nil
}

// lockAlgorithm serializes concurrent publishes by locking the algorithm row (SELECT ... FOR UPDATE).
func lockAlgorithm(tx *gorm.DB, algorithmID string) error {
	var m dao.AlgorithmModel
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
		Select("id").
		Where("id = ?", algorithmID).
		First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errs.NotFoundf("algorithm not found: %s", algorithmID)
	}
	return err
}

// ActivateVersion captures the previous active version and atomically publishes the target.
// The expected revision binds the transition to the exact file set validated by the service.
// Revision is deliberately left untouched: it tracks only file-set changes, not status changes.
func (r *gormVersionRepo) ActivateVersion(ctx context.Context, algorithmID, versionID, parameterSpec string, expectedRevision int64) (string, error) {
	var previousActiveID string
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAlgorithm(tx, algorithmID); err != nil {
			return err
		}
		// Read the fallback version while holding the same lock as the state transition.
		// This avoids restoring a version that was archived before this publish actually won.
		var active dao.VersionModel
		err := tx.Select("id").Where("algorithm_id = ? AND is_active = ?", algorithmID, true).First(&active).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && active.ID != versionID {
			previousActiveID = active.ID
		}

		now := time.Now()
		if err := tx.Model(&dao.VersionModel{}).
			Where("algorithm_id = ? AND id <> ? AND status <> ?", algorithmID, versionID, string(enum.VersionStatusArchived)).
			Updates(map[string]any{
				"status":     "archived",
				"is_active":  false,
				"updated_at": now,
			}).Error; err != nil {
			return err
		}
		res := tx.Model(&dao.VersionModel{}).
			Where("id = ? AND algorithm_id = ? AND status = ? AND revision = ?", versionID, algorithmID, string(enum.VersionStatusDraft), expectedRevision).
			Updates(map[string]any{
				"status":         "released",
				"is_active":      true,
				"parameter_spec": parameterSpec,
				"updated_at":     now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			var count int64
			if err := tx.Model(&dao.VersionModel{}).Where("id = ? AND algorithm_id = ?", versionID, algorithmID).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return errs.NotFoundf("version not belong to algorithm: %s", versionID)
			}
			return errs.New(errs.KindConflict, "version changed or is no longer a draft; reload and retry publishing")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return previousActiveID, nil
}

// RollbackPublish reverts draftVersionID to draft and optionally restores restoreVersionID.
// Revision is left untouched for the same reason as ActivateVersion: status-only changes must
// not look like file-set changes to the offline sync comparator.
func (r *gormVersionRepo) RollbackPublish(ctx context.Context, algorithmID, draftVersionID, restoreVersionID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAlgorithm(tx, algorithmID); err != nil {
			return err
		}
		now := time.Now()
		res := tx.Model(&dao.VersionModel{}).
			Where("id = ? AND algorithm_id = ? AND status = ?", draftVersionID, algorithmID, string(enum.VersionStatusReleased)).
			Updates(map[string]any{
				"status":     "draft",
				"is_active":  false,
				"updated_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errs.New(errs.KindConflict, "only a released version can be rolled back")
		}
		if restoreVersionID == "" {
			return nil
		}
		res = tx.Model(&dao.VersionModel{}).
			Where("id = ? AND algorithm_id = ? AND status = ?", restoreVersionID, algorithmID, string(enum.VersionStatusArchived)).
			Updates(map[string]any{
				"status":     "released",
				"is_active":  true,
				"updated_at": now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errs.New(errs.KindConflict, "previous version is no longer restorable")
		}
		return nil
	})
}

// ArchiveVersion marks a version as archived and clears its active flag. Revision is untouched:
// archiving does not change the file set, so offline syncs must not re-download its files.
func (r *gormVersionRepo) ArchiveVersion(ctx context.Context, versionID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var version dao.VersionModel
		if err := tx.Select("id", "algorithm_id").Where("id = ?", versionID).First(&version).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errs.NotFoundf("version not found: %s", versionID)
			}
			return err
		}
		if err := lockAlgorithm(tx, version.AlgorithmID); err != nil {
			return err
		}
		res := tx.Model(&dao.VersionModel{}).
			Where("id = ? AND algorithm_id = ? AND status <> ?", versionID, version.AlgorithmID, string(enum.VersionStatusArchived)).
			Updates(map[string]any{
				"status":     "archived",
				"is_active":  false,
				"updated_at": time.Now(),
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errs.New(errs.KindConflict, "version is already archived")
		}
		return nil
	})
}

func (r *gormVersionRepo) CountStatusByAlgorithm(ctx context.Context, algorithmID string) (map[string]int, error) {
	q := r.db.WithContext(ctx).Model(&dao.VersionModel{}).Where("algorithm_id = ?", algorithmID)
	return statusCounts(q)
}

func (r *gormVersionRepo) GlobalStatusCounts(ctx context.Context) (map[string]int, error) {
	return statusCounts(r.db.WithContext(ctx).Model(&dao.VersionModel{}))
}

// statusCounts groups versions by status with one aggregation query.
func statusCounts(q *gorm.DB) (map[string]int, error) {
	var rows []struct {
		Status string
		Total  int
	}
	if err := q.Select("status, COUNT(*) AS total").Group("status").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.Status] = row.Total
	}
	return out, nil
}

// DeleteChangeLogs deletes all change logs of a version (called on cascade deletion).
func (r *gormVersionRepo) DeleteChangeLogs(ctx context.Context, versionID string) error {
	return r.db.WithContext(ctx).Where("version_id = ?", versionID).Delete(&dao.ChangeLogModel{}).Error
}

func (r *gormVersionRepo) CreateChangeLog(ctx context.Context, log *entity.VersionChangeLog) error {
	m := dao.NewChangeLogModel(log)
	err := r.db.WithContext(ctx).Omit(clause.Associations).Create(&m).Error
	if errors.Is(err, gorm.ErrDuplicatedKey) {
		return nil // Change logs are written idempotently; ignore duplicates.
	}
	return err
}

func (r *gormVersionRepo) ListChangeLog(ctx context.Context, versionID string, limit, offset int, afterID string) ([]entity.VersionChangeLog, int, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&dao.ChangeLogModel{}).
		Where("version_id = ?", versionID).
		Count(&total).Error; err != nil {
		return nil, 0, err
	}

	q := r.db.WithContext(ctx).Where("version_id = ?", versionID)
	if afterID != "" {
		var anchor dao.ChangeLogModel
		err := r.db.WithContext(ctx).Select("id", "change_time").Where("id = ?", afterID).First(&anchor).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, 0, errs.New(errs.KindBadRequest, "invalid afterId cursor")
		}
		if err != nil {
			return nil, 0, err
		}
		// Keyset seek: only rows strictly before the anchor in (change_time DESC, id DESC).
		q = q.Where("(change_time < ? OR (change_time = ? AND id < ?))",
			anchor.ChangeTime, anchor.ChangeTime, anchor.ID)
	}

	var models []dao.ChangeLogModel
	if err := q.Order("change_time DESC, id DESC").
		Limit(limit).
		Offset(offset).
		Find(&models).Error; err != nil {
		return nil, 0, err
	}
	logs := make([]entity.VersionChangeLog, 0, len(models))
	for i := range models {
		logs = append(logs, *models[i].ToEntity())
	}
	return logs, int(total), nil
}

// LatestReleasedVersion returns (versionID, version, status) of the latest version for code.
// When no version exists it returns empty strings without an error; callers apply fail-closed handling.
func (r *gormVersionRepo) LatestReleasedVersion(ctx context.Context, code string) (versionID, ver, status string, err error) {
	var row struct {
		ID      string
		Version string
		Status  string
	}
	err = r.db.WithContext(ctx).Table("algorithm_versions AS v").
		Select("v.id, v.version, v.status").
		Joins("JOIN algorithms AS a ON a.id = v.algorithm_id").
		Where("a.code = ? AND v.status = ? AND v.is_active = ?", code, "released", true).
		Order("v.created_at DESC, v.id DESC").
		Limit(1).
		Scan(&row).Error
	if err != nil {
		return "", "", "", err
	}
	return row.ID, row.Version, row.Status, nil
}

// VersionFiles returns the object storage file list of a version.
func (r *gormVersionRepo) VersionFiles(ctx context.Context, versionID string) ([]port.FileRef, error) {
	var rows []struct {
		Name string
		Path string
	}
	if err := r.db.WithContext(ctx).Table("version_files").
		Select("name, path").
		Where("version_id = ?", versionID).
		Order("sort_order ASC, id ASC").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]port.FileRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, port.FileRef{Key: row.Path, RelPath: row.Name})
	}
	return out, nil
}

// ListReleasedCodes returns all algorithm codes whose latest version is released.
func (r *gormVersionRepo) ListReleasedCodes(ctx context.Context) ([]string, error) {
	codes := []string{}
	err := r.db.WithContext(ctx).Table("algorithms AS a").
		Joins("JOIN algorithm_versions v ON v.algorithm_id = a.id").
		Where("v.status = ? AND v.is_active = ?", "released", true).
		Distinct("a.code").
		Order("a.code").
		Pluck("a.code", &codes).Error
	if err != nil {
		return nil, err
	}
	return codes, nil
}
