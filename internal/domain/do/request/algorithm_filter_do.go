package request

// AlgorithmFilter filters algorithm queries.
type AlgorithmFilter struct {
	Name         string
	Code         string
	ExcludeCodes []string
	// AfterID is a keyset cursor: only rows strictly before this ID in the default ordering
	// (created_at DESC, id DESC) are returned. Empty means "start from the top".
	AfterID string
	Limit   int
	Offset  int
}
