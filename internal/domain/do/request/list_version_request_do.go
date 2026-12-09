package request

import "algorithm-platform/internal/domain/enum"

// ListVersionRequest is a request to list versions.
type ListVersionRequest struct {
	AlgorithmID string             `form:"algorithmId" binding:"required"`
	Version     string             `form:"version"`
	Status      enum.VersionStatus `form:"status"`
	AfterID     string             `form:"afterId"`
	Limit       int                `form:"limit,default=20"`
	Offset      int                `form:"offset,default=0"`
}
