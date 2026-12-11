package entity

import (
	"time"

	"algorithm-platform/internal/domain/enum"
)

// SyncSnapshot is the central-authoritative export consumed by offline deployments.
// It carries algorithm metadata, every version and the file references needed to mirror the
// object store. Sessions and change logs are intentionally excluded: they are local runtime or
// audit state and must not be copied across deployments.
type SyncSnapshot struct {
	GeneratedAt time.Time       `json:"generatedAt"`
	Algorithms  []SyncAlgorithm `json:"algorithms"`
}

// SyncAlgorithm is one algorithm together with all of its versions.
type SyncAlgorithm struct {
	Algorithm
	Versions []AlgorithmVersion `json:"versions"`
}

// ActiveReleasedVersionID returns the ID of the version that should be running, or "".
func (a *SyncAlgorithm) ActiveReleasedVersionID() string {
	for i := range a.Versions {
		v := &a.Versions[i]
		if v.IsActive && v.Status == enum.VersionStatusReleased {
			return v.ID
		}
	}
	return ""
}

// SyncResult summarizes one offline pull.
type SyncResult struct {
	GeneratedAt       time.Time   `json:"generatedAt"`
	AlgorithmsUpdated int         `json:"algorithmsUpdated"`
	AlgorithmsSkipped int         `json:"algorithmsSkipped"`
	VersionsUpdated   int         `json:"versionsUpdated"`
	FilesDownloaded   int         `json:"filesDownloaded"`
	FilesSkipped      int         `json:"filesSkipped"`
	Launched          []string    `json:"launched"`
	Warnings          []string    `json:"warnings"`
	Errors            []SyncError `json:"errors"`
}

// SyncError reports a per-algorithm failure; the remaining algorithms still sync.
type SyncError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}
