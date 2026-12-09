package request

import "algorithm-platform/internal/domain/enum"

// VersionFilter filters version queries.
type VersionFilter struct {
	Version string
	Status  enum.VersionStatus
	// AfterID is a keyset cursor: only rows strictly before this ID in the default ordering
	// (created_at DESC, id DESC) are returned. Empty means "start from the top".
	AfterID string
	Limit   int
	Offset  int
}
