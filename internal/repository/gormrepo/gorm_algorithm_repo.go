package gormrepo

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/errs"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/repository/dao"
)

// gormAlgorithmRepo is the GORM implementation of the algorithm repository.
type gormAlgorithmRepo struct {
	db *gorm.DB
}

var _ port.AlgorithmRepository = (*gormAlgorithmRepo)(nil)

// NewGORMAlgorithmRepository creates the algorithm repository.
func NewGORMAlgorithmRepository(db *gorm.DB) *gormAlgorithmRepo {
	return &gormAlgorithmRepo{db: db}
}

// latestVersionJoin attaches the newest version of each algorithm (created_at DESC, id DESC as
// the tie-break). The anti-join form uses the (algorithm_id, created_at) index on every dialect,
// unlike a ROW_NUMBER() window that has to sort the whole versions table per list query.
const latestVersionJoin = `LEFT JOIN algorithm_versions lv
	ON lv.algorithm_id = algorithms.id
	AND NOT EXISTS (
		SELECT 1 FROM algorithm_versions newer
		WHERE newer.algorithm_id = lv.algorithm_id
		  AND (newer.created_at > lv.created_at
		       OR (newer.created_at = lv.created_at AND newer.id > lv.id))
	)`

const algorithmListSelect = `algorithms.*, COALESCE(lv.version, '') AS latest_version, COALESCE(lv.status, '') AS latest_version_status`

// likePattern builds a case-insensitive contains pattern; LOWER() keeps the query portable
// instead of relying on PostgreSQL's ILIKE.
func likePattern(v string) string {
	return "%" + strings.ToLower(v) + "%"
}

// filtered applies list filters before both counting and paging.
func (r *gormAlgorithmRepo) filtered(ctx context.Context, filter request.AlgorithmFilter) *gorm.DB {
	q := r.db.WithContext(ctx).Table("algorithms")
	if filter.Name != "" {
		q = q.Where("LOWER(name) LIKE ?", likePattern(filter.Name))
	}
	if filter.Code != "" {
		q = q.Where("LOWER(code) LIKE ?", likePattern(filter.Code))
	}
	if len(filter.ExcludeCodes) > 0 {
		q = q.Where("algorithms.code NOT IN ?", filter.ExcludeCodes)
	}
	return q
}

func (r *gormAlgorithmRepo) Create(ctx context.Context, algo *entity.Algorithm) error {
	m := dao.NewAlgorithmModel(algo)
	if err := r.db.WithContext(ctx).Omit(clause.Associations).Create(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrDuplicatedKey) {
			return errs.New(errs.KindConflict, "algorithm code already exists: "+algo.Code)
		}
		return err
	}
	return nil
}

func (r *gormAlgorithmRepo) Update(ctx context.Context, algo *entity.Algorithm) error {
	res := r.db.WithContext(ctx).Model(&dao.AlgorithmModel{}).
		Where("id = ?", algo.ID).
		Updates(map[string]any{
			"name":        algo.Name,
			"code":        algo.Code,
			"description": algo.Description,
			"category":    algo.Category,
			"author":      algo.Author,
			"language":    string(algo.Language),
			"scene":       algo.Scene,
			"stateful":    algo.Stateful,
			"port":        algo.Port,
			"update_user": algo.UpdateUser,
			"updated_at":  time.Now(),
		})
	if res.Error != nil {
		if errors.Is(res.Error, gorm.ErrDuplicatedKey) {
			return errs.New(errs.KindConflict, "algorithm code already exists: "+algo.Code)
		}
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.NotFoundf("algorithm not found: %s", algo.ID)
	}
	return nil
}

func (r *gormAlgorithmRepo) Delete(ctx context.Context, id string) error {
	var released int64
	if err := r.db.WithContext(ctx).Model(&dao.VersionModel{}).
		Where("algorithm_id = ? AND status = ? AND is_active = ?", id, "released", true).
		Count(&released).Error; err != nil {
		return err
	}
	if released > 0 {
		return errs.New(errs.KindConflict, "algorithm has a released version and cannot be deleted; archive it first")
	}
	res := r.db.WithContext(ctx).Where("id = ?", id).Delete(&dao.AlgorithmModel{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		// Mirrors the previous guard: a missing row and a blocked delete are indistinguishable.
		return errs.New(errs.KindConflict, "algorithm has a released version and cannot be deleted; archive it first")
	}
	return nil
}

func (r *gormAlgorithmRepo) GetByID(ctx context.Context, id string) (*entity.Algorithm, error) {
	var m dao.AlgorithmModel
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.NotFoundf("algorithm not found: %s", id)
		}
		return nil, err
	}
	return m.ToEntity(), nil
}

func (r *gormAlgorithmRepo) GetByCode(ctx context.Context, code string) (*entity.Algorithm, error) {
	var m dao.AlgorithmModel
	if err := r.db.WithContext(ctx).Where("code = ?", code).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errs.NotFoundf("algorithm not found: %s", code)
		}
		return nil, err
	}
	return m.ToEntity(), nil
}

// List returns a page of algorithms with the latest version and status.
// Paging is normalized by the caller (service); the repository does not truncate.
func (r *gormAlgorithmRepo) List(ctx context.Context, filter request.AlgorithmFilter) ([]entity.Algorithm, int, error) {
	var total int64
	if err := r.filtered(ctx, filter).Count(&total).Error; err != nil {
		return nil, 0, err
	}

	q := r.filtered(ctx, filter)
	if filter.AfterID != "" {
		anchor, err := r.algorithmCursorAnchor(ctx, filter.AfterID)
		if err != nil {
			return nil, 0, err
		}
		// Keyset seek: only rows strictly before the anchor in (created_at DESC, id DESC).
		q = q.Where("(algorithms.created_at < ? OR (algorithms.created_at = ? AND algorithms.id < ?))",
			anchor.CreatedAt, anchor.CreatedAt, anchor.ID)
	}

	var rows []dao.AlgorithmWithLatest
	err := q.Select(algorithmListSelect).
		Joins(latestVersionJoin).
		Order("algorithms.created_at DESC, algorithms.id DESC").
		Limit(filter.Limit).
		Offset(filter.Offset).
		Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	result := make([]entity.Algorithm, 0, len(rows))
	for i := range rows {
		result = append(result, *rows[i].ToEntity())
	}
	return result, int(total), nil
}

// algorithmCursorAnchor resolves an afterId cursor to its sort key.
func (r *gormAlgorithmRepo) algorithmCursorAnchor(ctx context.Context, id string) (*dao.AlgorithmModel, error) {
	var anchor dao.AlgorithmModel
	err := r.db.WithContext(ctx).Select("id", "created_at").Where("id = ?", id).First(&anchor).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errs.New(errs.KindBadRequest, "invalid afterId cursor")
	}
	if err != nil {
		return nil, err
	}
	return &anchor, nil
}

// ListAll returns all algorithms without pagination (used by internal rules and stats).
func (r *gormAlgorithmRepo) ListAll(ctx context.Context) ([]entity.Algorithm, error) {
	var rows []dao.AlgorithmWithLatest
	err := r.db.WithContext(ctx).Table("algorithms").
		Select(algorithmListSelect).
		Joins(latestVersionJoin).
		Order("algorithms.created_at DESC, algorithms.id DESC").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	result := make([]entity.Algorithm, 0, len(rows))
	for i := range rows {
		result = append(result, *rows[i].ToEntity())
	}
	return result, nil
}

func (r *gormAlgorithmRepo) Count(ctx context.Context) (int, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&dao.AlgorithmModel{}).Count(&total).Error; err != nil {
		return 0, err
	}
	return int(total), nil
}

func (r *gormAlgorithmRepo) CategoryCounts(ctx context.Context) (map[string]int, error) {
	var rows []struct {
		Category string
		Total    int
	}
	err := r.db.WithContext(ctx).Table("algorithms").
		Select("COALESCE(category, '') AS category, COUNT(*) AS total").
		Group("category").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, row := range rows {
		out[row.Category] = row.Total
	}
	return out, nil
}

// PortForCode returns the listen port recorded for the algorithm.
func (r *gormAlgorithmRepo) PortForCode(ctx context.Context, code string) (int, error) {
	var m dao.AlgorithmModel
	if err := r.db.WithContext(ctx).Select("port").Where("code = ?", code).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, errs.NotFoundf("algorithm not found: %s", code)
		}
		return 0, err
	}
	return m.Port, nil
}

// SetPort writes back the listen port actually assigned by the runtime.
func (r *gormAlgorithmRepo) SetPort(ctx context.Context, code string, port int) error {
	res := r.db.WithContext(ctx).Model(&dao.AlgorithmModel{}).
		Where("code = ?", code).
		Updates(map[string]any{"port": port, "updated_at": time.Now()})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errs.NotFoundf("algorithm not found: %s", code)
	}
	return nil
}
