package request

// DeleteAlgorithmRequest identifies the algorithm to delete.
type DeleteAlgorithmRequest struct {
	ID string `json:"id" binding:"required"`
}
