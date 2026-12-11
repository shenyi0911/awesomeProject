package port

import (
	"context"
	"io"

	"algorithm-platform/internal/domain/do/entity"
)

// SyncSource is the central-side data source used by an offline deployment.
type SyncSource interface {
	// Snapshot returns the full central-authoritative export.
	Snapshot(ctx context.Context) (*entity.SyncSnapshot, error)
	// OpenFile streams one version file identified by its version and relative name.
	OpenFile(ctx context.Context, versionID, name string) (io.ReadCloser, error)
}

// SyncRepository applies a central-authoritative snapshot locally.
type SyncRepository interface {
	// ApplyAlgorithmSnapshot replaces the local versions and files of one algorithm with the
	// central snapshot inside a single transaction. The algorithm is matched by code; when the
	// IDs differ the central identity wins and the local rows are replaced.
	ApplyAlgorithmSnapshot(ctx context.Context, algo *entity.Algorithm, versions []entity.AlgorithmVersion) error
}
