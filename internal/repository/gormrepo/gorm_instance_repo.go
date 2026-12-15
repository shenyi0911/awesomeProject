package gormrepo

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/port"
	"algorithm-platform/internal/repository/dao"
)

var (
	ErrInstanceAlreadyLeased = errors.New("platform instance ID already has a live owner")
	ErrInstanceLeaseLost     = errors.New("platform instance lease lost")
)

type gormInstanceLeaseRepo struct{ db *gorm.DB }

var _ port.InstanceLeaseRepository = (*gormInstanceLeaseRepo)(nil)

func NewGORMInstanceLeaseRepository(db *gorm.DB) *gormInstanceLeaseRepo {
	return &gormInstanceLeaseRepo{db: db}
}

// databaseClockExpr returns a dialect-specific wall-clock expression. PostgreSQL's
// CURRENT_TIMESTAMP is fixed at transaction start, so clock_timestamp is required when
// a row lock may have waited. MySQL CURRENT_TIMESTAMP(3) preserves millisecond precision.
func databaseClockExpr(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return "clock_timestamp()"
	}
	return "CURRENT_TIMESTAMP(3)"
}

func databaseNow(db *gorm.DB) (time.Time, error) {
	var now time.Time
	if err := db.Raw("SELECT " + databaseClockExpr(db)).Scan(&now).Error; err != nil {
		return time.Time{}, err
	}
	return now.UTC(), nil
}

func (r *gormInstanceLeaseRepo) Claim(ctx context.Context, lease *entity.PlatformInstanceLease, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("instance lease TTL must be positive")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row dao.PlatformInstanceModel
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("instance_id = ?", lease.InstanceID).First(&row).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			now, clockErr := databaseNow(tx)
			if clockErr != nil {
				return clockErr
			}
			expiresAt := now.Add(ttl)
			row = dao.PlatformInstanceModel{InstanceID: lease.InstanceID, OwnerToken: lease.OwnerToken,
				Generation: 1, Status: "active", AdvertiseURL: lease.AdvertiseURL, HeartbeatAt: now, LeaseExpiresAt: expiresAt,
				CreatedAt: now, UpdatedAt: now}
			if err := tx.Create(&row).Error; err != nil {
				if errors.Is(err, gorm.ErrDuplicatedKey) {
					return ErrInstanceAlreadyLeased
				}
				return err
			}
			lease.Generation = row.Generation
			lease.HeartbeatAt, lease.LeaseExpiresAt = now, expiresAt
			return nil
		}
		if err != nil {
			return err
		}
		now, clockErr := databaseNow(tx)
		if clockErr != nil {
			return clockErr
		}
		expiresAt := now.Add(ttl)
		if row.LeaseExpiresAt.After(now) && row.OwnerToken != lease.OwnerToken {
			return ErrInstanceAlreadyLeased
		}
		row.OwnerToken = lease.OwnerToken
		row.Generation++
		row.Status = "active"
		row.HeartbeatAt, row.LeaseExpiresAt, row.UpdatedAt = now, expiresAt, now
		if err := tx.Model(&dao.PlatformInstanceModel{}).Where("instance_id = ?", lease.InstanceID).
			Updates(map[string]any{"owner_token": row.OwnerToken, "generation": row.Generation, "status": row.Status, "advertise_url": lease.AdvertiseURL,
				"heartbeat_at": now, "lease_expires_at": expiresAt, "updated_at": now}).Error; err != nil {
			return err
		}
		lease.Generation = row.Generation
		lease.HeartbeatAt, lease.LeaseExpiresAt = now, expiresAt
		return nil
	})
}

func (r *gormInstanceLeaseRepo) Renew(ctx context.Context, id, token string, generation int64, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("instance lease TTL must be positive")
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Lock the exact lease row before reading database time. Reading the clock first
		// can produce a stale expiry if this UPDATE/transaction waits behind another writer.
		var row dao.PlatformInstanceModel
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(
			"instance_id = ? AND owner_token = ? AND generation = ? AND status = ?",
			id, token, generation, "active",
		).First(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrInstanceLeaseLost
			}
			return err
		}
		now, err := databaseNow(tx)
		if err != nil {
			return err
		}
		if !row.LeaseExpiresAt.After(now) {
			return ErrInstanceLeaseLost
		}
		expiresAt := now.Add(ttl)
		result := tx.Model(&dao.PlatformInstanceModel{}).Where(
			"instance_id = ? AND owner_token = ? AND generation = ? AND status = ?",
			id, token, generation, "active",
		).Updates(map[string]any{"heartbeat_at": now, "lease_expires_at": expiresAt, "updated_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrInstanceLeaseLost
		}
		return nil
	})
}

func (r *gormInstanceLeaseRepo) Release(ctx context.Context, id, token string, generation int64) error {
	res := r.db.WithContext(ctx).Model(&dao.PlatformInstanceModel{}).
		Where("instance_id = ? AND owner_token = ? AND generation = ? AND status = ?", id, token, generation, "active").
		Updates(map[string]any{"status": "stopped", "lease_expires_at": gorm.Expr("" + databaseClockExpr(r.db)), "updated_at": gorm.Expr("" + databaseClockExpr(r.db))})
	return res.Error
}

func (r *gormInstanceLeaseRepo) IsCurrent(ctx context.Context, id, token string, generation int64) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&dao.PlatformInstanceModel{}).
		Where("instance_id = ? AND owner_token = ? AND generation = ? AND status = ? AND lease_expires_at > "+databaseClockExpr(r.db), id, token, generation, "active").
		Count(&count).Error
	return count == 1, err
}

// GetActive returns one currently leased instance without its private owner token.
func (r *gormInstanceLeaseRepo) GetActive(ctx context.Context, id string, generation int64) (*entity.PlatformInstanceLease, error) {
	var row dao.PlatformInstanceModel
	err := r.db.WithContext(ctx).Where("instance_id = ? AND generation = ? AND status = ? AND lease_expires_at > "+databaseClockExpr(r.db), id, generation, "active").First(&row).Error
	if err != nil {
		return nil, err
	}
	return &entity.PlatformInstanceLease{InstanceID: row.InstanceID, Generation: row.Generation, AdvertiseURL: row.AdvertiseURL, Status: row.Status, HeartbeatAt: row.HeartbeatAt, LeaseExpiresAt: row.LeaseExpiresAt}, nil
}

// ListActive returns all instances whose leases are live according to the database clock.
func (r *gormInstanceLeaseRepo) ListActive(ctx context.Context) ([]entity.PlatformInstanceLease, error) {
	var rows []dao.PlatformInstanceModel
	err := r.db.WithContext(ctx).Where("status = ? AND lease_expires_at > "+databaseClockExpr(r.db), "active").Order("instance_id ASC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]entity.PlatformInstanceLease, 0, len(rows))
	for _, row := range rows {
		out = append(out, entity.PlatformInstanceLease{InstanceID: row.InstanceID, Generation: row.Generation, AdvertiseURL: row.AdvertiseURL, Status: row.Status, HeartbeatAt: row.HeartbeatAt, LeaseExpiresAt: row.LeaseExpiresAt})
	}
	return out, nil
}

var _ port.InstanceDirectory = (*gormInstanceLeaseRepo)(nil)
