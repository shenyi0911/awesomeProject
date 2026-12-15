package gormrepo

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/repository/dao"
)

// gormSessionRepo is the GORM implementation of the session repository.
type gormSessionRepo struct {
	db *gorm.DB
}

var _ port.SessionRepository = (*gormSessionRepo)(nil)

// NewGORMSessionRepository creates the session repository.
func NewGORMSessionRepository(db *gorm.DB) *gormSessionRepo {
	return &gormSessionRepo{db: db}
}

func (r *gormSessionRepo) Create(ctx context.Context, s *entity.Session) error {
	m := dao.NewSessionModel(s)
	return r.db.WithContext(ctx).Omit(clause.Associations).Create(&m).Error
}

// CreateLimited inserts only when the algorithm has fewer than limit active sessions.
// Locking the algorithm row (SELECT ... FOR UPDATE) serializes the count+insert pair,
// replacing the former PostgreSQL advisory lock with a portable row lock.
func (r *gormSessionRepo) CreateLimited(ctx context.Context, s *entity.Session, limit int) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var algo dao.AlgorithmModel
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("id").
			Where("code = ?", s.AlgorithmCode).
			First(&algo).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var active int64
		if err := tx.Model(&dao.SessionModel{}).
			Where("algorithm_code = ? AND status = ? AND expires_at > ?", s.AlgorithmCode, "active", s.CreatedAt).
			Count(&active).Error; err != nil {
			return err
		}
		if active >= int64(limit) {
			return entity.ErrTooMany
		}
		m := dao.NewSessionModel(s)
		return tx.Omit(clause.Associations).Create(&m).Error
	})
}

func (r *gormSessionRepo) Get(ctx context.Context, sessionID string) (*entity.Session, error) {
	var m dao.SessionModel
	if err := r.db.WithContext(ctx).Where("session_id = ?", sessionID).First(&m).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, entity.ErrNotFound
		}
		return nil, err
	}
	return m.ToEntity(), nil
}

// ValidateActive checks the persisted session state instead of trusting a previously loaded
// entity. This matters when another API instance or the expiry collector changes the row.
func (r *gormSessionRepo) ValidateActive(ctx context.Context, sessionID string, now time.Time) error {
	var m dao.SessionModel
	err := r.db.WithContext(ctx).Select("session_id", "status", "expires_at").
		Where("session_id = ?", sessionID).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return entity.ErrNotFound
	}
	if err != nil {
		return err
	}
	if m.Status != enum.StatusActive {
		return entity.ErrInactive
	}
	if !m.ExpiresAt.After(now) {
		return entity.ErrExpired
	}
	return nil
}

// Touch atomically renews only a session that is still active and unexpired. The predicates
// prevent a stale Resolve read from reviving a session after closure or expiry.
func (r *gormSessionRepo) Touch(ctx context.Context, sessionID string, now, expiresAt time.Time) error {
	res := r.db.WithContext(ctx).Model(&dao.SessionModel{}).
		Where("session_id = ? AND status = ? AND expires_at > ?", sessionID, enum.StatusActive, now).
		Updates(map[string]any{
			"last_active_at": now,
			"expires_at":     expiresAt,
			"request_count":  gorm.Expr("request_count + 1"),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return r.ValidateActive(ctx, sessionID, now)
	}
	return nil
}

func (r *gormSessionRepo) Delete(ctx context.Context, sessionID string) error {
	return r.db.WithContext(ctx).Where("session_id = ?", sessionID).Delete(&dao.SessionModel{}).Error
}

// DeleteByCode removes all sessions of an algorithm (called when the algorithm is deleted).
func (r *gormSessionRepo) DeleteByCode(ctx context.Context, code string) error {
	return r.db.WithContext(ctx).Where("algorithm_code = ?", code).Delete(&dao.SessionModel{}).Error
}

// DeleteExpired removes all expired sessions and returns the number deleted.
func (r *gormSessionRepo) DeleteExpired(ctx context.Context, now time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Where("expires_at < ?", now).Delete(&dao.SessionModel{})
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}
