package port

import (
	"context"
	"time"

	"algorithm-platform/internal/domain/do/entity"
)

// InstanceLeaseRepository provides database-backed process registration and fencing.
// Lease time is evaluated by the database so application host clock skew cannot decide ownership.
type InstanceLeaseRepository interface {
	Claim(ctx context.Context, lease *entity.PlatformInstanceLease, ttl time.Duration) error
	Renew(ctx context.Context, instanceID, ownerToken string, generation int64, ttl time.Duration) error
	Release(ctx context.Context, instanceID, ownerToken string, generation int64) error
	IsCurrent(ctx context.Context, instanceID, ownerToken string, generation int64) (bool, error)
}

// InstanceLeaseHealth exposes the local process lease's readiness check to stateful
// invocation so an instance that has lost its lease refuses new session work.
type InstanceLeaseHealth interface {
	Healthy(ctx context.Context) bool
}

// InstanceDirectory provides routable metadata for currently leased platform processes.
// Returned records must never expose owner tokens.
type InstanceDirectory interface {
	GetActive(ctx context.Context, instanceID string, generation int64) (*entity.PlatformInstanceLease, error)
	ListActive(ctx context.Context) ([]entity.PlatformInstanceLease, error)
}
