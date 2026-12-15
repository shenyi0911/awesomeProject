package app

import (
	"context"
	"testing"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/port"
)

type snapshotAlgoRepo struct {
	port.AlgorithmRepository
	algorithms []entity.Algorithm
}

func (r snapshotAlgoRepo) ListAll(context.Context) ([]entity.Algorithm, error) {
	return r.algorithms, nil
}

type snapshotVersionRepo struct {
	port.VersionRepository
	calls    int
	gotIDs   []string
	versions []entity.AlgorithmVersion
}

func (r *snapshotVersionRepo) ListAllByAlgorithms(_ context.Context, ids []string) ([]entity.AlgorithmVersion, error) {
	r.calls++
	r.gotIDs = append([]string(nil), ids...)
	return r.versions, nil
}

func TestSnapshotLoadsVersionsInOneBatchAndPreservesAlgorithmOrder(t *testing.T) {
	algorithms := []entity.Algorithm{
		{ID: "algo-b", Code: "b"},
		{ID: "algo-a", Code: "a"},
	}
	versions := &snapshotVersionRepo{versions: []entity.AlgorithmVersion{
		{ID: "version-a", AlgorithmID: "algo-a", Revision: 3},
		{ID: "version-b", AlgorithmID: "algo-b", Revision: 5},
	}}
	app := NewSyncApp(SyncOptions{
		AlgoRepo: snapshotAlgoRepo{algorithms: algorithms},
		VerRepo:  versions,
	})

	got, err := app.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot() error = %v", err)
	}
	if versions.calls != 1 {
		t.Fatalf("batch repository calls = %d, want 1", versions.calls)
	}
	if len(versions.gotIDs) != 2 || versions.gotIDs[0] != "algo-b" || versions.gotIDs[1] != "algo-a" {
		t.Fatalf("batch algorithm IDs = %v, want [algo-b algo-a]", versions.gotIDs)
	}
	if len(got.Algorithms) != 2 || got.Algorithms[0].ID != "algo-b" || got.Algorithms[1].ID != "algo-a" {
		t.Fatalf("snapshot algorithm order = %+v, want original algorithm order", got.Algorithms)
	}
	if len(got.Algorithms[0].Versions) != 1 || got.Algorithms[0].Versions[0].ID != "version-b" || got.Algorithms[0].Versions[0].Revision != 5 {
		t.Fatalf("algo-b versions = %+v, want version-b revision 5", got.Algorithms[0].Versions)
	}
	if len(got.Algorithms[1].Versions) != 1 || got.Algorithms[1].Versions[0].ID != "version-a" || got.Algorithms[1].Versions[0].Revision != 3 {
		t.Fatalf("algo-a versions = %+v, want version-a revision 3", got.Algorithms[1].Versions)
	}
}

func TestSnapshotWithNoAlgorithmsStillUsesEmptyBatch(t *testing.T) {
	versions := &snapshotVersionRepo{}
	app := NewSyncApp(SyncOptions{
		AlgoRepo: snapshotAlgoRepo{},
		VerRepo:  versions,
	})

	got, err := app.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot() error = %v", err)
	}
	if versions.calls != 1 || len(versions.gotIDs) != 0 {
		t.Fatalf("batch calls/IDs = %d/%v, want 1/empty", versions.calls, versions.gotIDs)
	}
	if len(got.Algorithms) != 0 {
		t.Fatalf("snapshot algorithms = %v, want empty", got.Algorithms)
	}
}
