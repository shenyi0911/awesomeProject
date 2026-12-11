package app

import (
	"testing"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/enum"
)

func syncFixture() (*entity.Algorithm, []entity.AlgorithmVersion, *entity.SyncAlgorithm) {
	algo := entity.Algorithm{
		ID:          "algo-1",
		Name:        "demo",
		Code:        "demo",
		Description: "desc",
		Category:    "通用",
		Author:      "tester",
		Language:    enum.LanguagePython,
		Scene:       "test",
		Stateful:    true,
		Port:        19001, // machine-local, must be ignored
	}
	version := entity.AlgorithmVersion{
		ID:            "ver-1",
		AlgorithmID:   algo.ID,
		Version:       "1.0.0",
		Status:        enum.VersionStatusReleased,
		IsActive:      true,
		EntryPoint:    "main.py",
		ParameterSpec: `[{"name":"x"}]`,
		Revision:      2,
		Files: []entity.AlgorithmFile{
			{Name: "main.py", Path: "versions/ver-1/main.py", Size: 10, Type: "py", ContentType: "text/x-python"},
		},
	}
	remoteVersion := version
	remoteVersion.Files = append([]entity.AlgorithmFile(nil), version.Files...)
	remote := &entity.SyncAlgorithm{
		Algorithm: algo,
		Versions:  []entity.AlgorithmVersion{remoteVersion},
	}
	remote.Port = 0
	return &algo, []entity.AlgorithmVersion{version}, remote
}

func TestSameSnapshotIgnoresPort(t *testing.T) {
	local, versions, remote := syncFixture()
	if !sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = false, want true (port must be ignored)")
	}
}

func TestSameSnapshotDetectsMetadataChange(t *testing.T) {
	local, versions, remote := syncFixture()
	remote.Name = "renamed"
	if sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = true, want false after name change")
	}
}

func TestSameSnapshotDetectsVersionStatusChange(t *testing.T) {
	local, versions, remote := syncFixture()
	remote.Versions[0].Status = enum.VersionStatusDraft
	if sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = true, want false after status change")
	}
}

func TestSameSnapshotDetectsFileChange(t *testing.T) {
	local, versions, remote := syncFixture()
	remote.Versions[0].Files[0].Size = 11
	if sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = true, want false after file size change")
	}
}

func TestSameSnapshotDetectsIdentityConflict(t *testing.T) {
	local, versions, remote := syncFixture()
	remote.ID = "algo-2"
	if sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = true, want false when IDs differ")
	}
}

func TestSameSnapshotDetectsMissingVersion(t *testing.T) {
	local, versions, remote := syncFixture()
	extra := remote.Versions[0]
	extra.ID = "ver-2"
	extra.IsActive = false
	extra.Status = enum.VersionStatusArchived
	remote.Versions = append(remote.Versions, extra)
	if sameSnapshot(local, versions, remote) {
		t.Fatal("sameSnapshot = true, want false when the central version set has an extra version")
	}
}

func TestActiveReleasedVersionID(t *testing.T) {
	_, _, remote := syncFixture()
	if got := remote.ActiveReleasedVersionID(); got != "ver-1" {
		t.Fatalf("ActiveReleasedVersionID = %q, want ver-1", got)
	}
	remote.Versions[0].Status = enum.VersionStatusDraft
	if got := remote.ActiveReleasedVersionID(); got != "" {
		t.Fatalf("ActiveReleasedVersionID = %q, want empty for a draft", got)
	}
}
