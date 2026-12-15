package serviceimpl

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"algorithm-platform/internal/domain/do/entity"
	"algorithm-platform/internal/domain/do/request"
	"algorithm-platform/internal/domain/enum"
	"algorithm-platform/internal/domain/port"
)

// fakeAlgoRepo implements port.AlgorithmRepository for publish tests.
type fakeAlgoRepo struct {
	algo *entity.Algorithm
}

func (f *fakeAlgoRepo) Create(context.Context, *entity.Algorithm) error { return nil }
func (f *fakeAlgoRepo) Update(context.Context, *entity.Algorithm) error { return nil }
func (f *fakeAlgoRepo) Delete(context.Context, string) error            { return nil }
func (f *fakeAlgoRepo) GetByID(context.Context, string) (*entity.Algorithm, error) {
	return f.algo, nil
}
func (f *fakeAlgoRepo) GetByCode(context.Context, string) (*entity.Algorithm, error) {
	return f.algo, nil
}
func (f *fakeAlgoRepo) List(context.Context, request.AlgorithmFilter) ([]entity.Algorithm, int, error) {
	return nil, 0, nil
}
func (f *fakeAlgoRepo) ListAll(context.Context) ([]entity.Algorithm, error) { return nil, nil }
func (f *fakeAlgoRepo) Count(context.Context) (int, error)                  { return 0, nil }
func (f *fakeAlgoRepo) CategoryCounts(context.Context) (map[string]int, error) {
	return nil, nil
}
func (f *fakeAlgoRepo) PortForCode(context.Context, string) (int, error) { return 0, nil }
func (f *fakeAlgoRepo) SetPort(context.Context, string, int) error       { return nil }

// fakeVerRepo implements port.VersionRepository for publish tests.
type fakeVerRepo struct {
	versions          map[string]*entity.AlgorithmVersion
	rollbackRestoreID string
	rollbackCtxErr    error
}

func (f *fakeVerRepo) Create(context.Context, *entity.AlgorithmVersion) error { return nil }
func (f *fakeVerRepo) UpdateMeta(context.Context, *entity.AlgorithmVersion) error {
	return nil
}
func (f *fakeVerRepo) SaveFiles(context.Context, string, string, []entity.AlgorithmFile, int64) error {
	return nil
}
func (f *fakeVerRepo) Delete(_ context.Context, id string) error {
	delete(f.versions, id)
	return nil
}
func (f *fakeVerRepo) GetByID(_ context.Context, id string) (*entity.AlgorithmVersion, error) {
	if v, ok := f.versions[id]; ok {
		cp := *v
		return &cp, nil
	}
	return nil, errsNotFound()
}
func (f *fakeVerRepo) ListByAlgorithm(context.Context, string, request.VersionFilter) ([]entity.AlgorithmVersion, int, error) {
	return nil, 0, nil
}
func (f *fakeVerRepo) ListAllByAlgorithm(_ context.Context, algorithmID string) ([]entity.AlgorithmVersion, error) {
	var out []entity.AlgorithmVersion
	for _, v := range f.versions {
		if v.AlgorithmID == algorithmID {
			out = append(out, *v)
		}
	}
	return out, nil
}
func (f *fakeVerRepo) ListAllByAlgorithms(_ context.Context, algorithmIDs []string) ([]entity.AlgorithmVersion, error) {
	wanted := make(map[string]struct{}, len(algorithmIDs))
	for _, id := range algorithmIDs {
		wanted[id] = struct{}{}
	}
	var out []entity.AlgorithmVersion
	for _, v := range f.versions {
		if _, ok := wanted[v.AlgorithmID]; ok {
			out = append(out, *v)
		}
	}
	return out, nil
}
func (f *fakeVerRepo) GetFile(context.Context, string, string) (*entity.AlgorithmFile, error) {
	return nil, errsNotFound()
}
func (f *fakeVerRepo) GetActiveByAlgorithm(context.Context, string) (*entity.AlgorithmVersion, error) {
	return nil, errsNotFound()
}
func (f *fakeVerRepo) ActivateVersion(_ context.Context, _, versionID, _ string, _ int64) (string, error) {
	previousActiveID := ""
	for _, v := range f.versions {
		if v.ID != versionID && v.IsActive {
			previousActiveID = v.ID
		}
	}
	for _, v := range f.versions {
		if v.ID == versionID {
			v.Status = enum.VersionStatusReleased
			v.IsActive = true
			continue
		}
		if v.Status != enum.VersionStatusArchived {
			v.Status = enum.VersionStatusArchived
			v.IsActive = false
		}
	}
	return previousActiveID, nil
}
func (f *fakeVerRepo) RollbackPublish(ctx context.Context, _, draftVersionID, restoreVersionID string) error {
	f.rollbackRestoreID = restoreVersionID
	f.rollbackCtxErr = ctx.Err()
	if v, ok := f.versions[draftVersionID]; ok {
		v.Status = enum.VersionStatusDraft
		v.IsActive = false
	}
	if restoreVersionID != "" {
		if v, ok := f.versions[restoreVersionID]; ok {
			v.Status = enum.VersionStatusReleased
			v.IsActive = true
		}
	}
	return nil
}
func (f *fakeVerRepo) ArchiveVersion(context.Context, string) error { return nil }
func (f *fakeVerRepo) CountStatusByAlgorithm(context.Context, string) (map[string]int, error) {
	return nil, nil
}
func (f *fakeVerRepo) GlobalStatusCounts(context.Context) (map[string]int, error) {
	return nil, nil
}
func (f *fakeVerRepo) CreateChangeLog(context.Context, *entity.VersionChangeLog) error {
	return nil
}
func (f *fakeVerRepo) ListChangeLog(context.Context, string, int, int, string) ([]entity.VersionChangeLog, int, error) {
	return nil, 0, nil
}
func (f *fakeVerRepo) DeleteChangeLogs(context.Context, string) error { return nil }

// fakeStorage implements port.FileStorage for publish tests.
type fakeStorage struct {
	objects map[string][]byte
}

func (f *fakeStorage) Upload(_ context.Context, key string, r io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.objects[key] = data
	return nil
}
func (f *fakeStorage) Download(_ context.Context, key string) (io.ReadCloser, error) {
	if data, ok := f.objects[key]; ok {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
	return nil, errors.New("object not found")
}
func (f *fakeStorage) Delete(_ context.Context, key string) error {
	delete(f.objects, key)
	return nil
}
func (f *fakeStorage) PresignURL(_ context.Context, key string, _ time.Duration) (string, error) {
	return "http://example.invalid/" + key, nil
}
func (f *fakeStorage) Health(context.Context) error { return nil }

// fakeRuntime implements port.Runtime for publish tests.
type fakeRuntime struct {
	launchErrs    []error
	launchCalls   int
	maybeKillCall int
	invalidates   int
}

func (f *fakeRuntime) Start(context.Context) {}
func (f *fakeRuntime) Stop()                 {}
func (f *fakeRuntime) Launch(context.Context, string) error {
	f.launchCalls++
	if len(f.launchErrs) > 0 {
		err := f.launchErrs[0]
		f.launchErrs = f.launchErrs[1:]
		return err
	}
	return nil
}
func (f *fakeRuntime) MaybeKill(context.Context, string) { f.maybeKillCall++ }
func (f *fakeRuntime) Kill(string)                       {}
func (f *fakeRuntime) Invoke(context.Context, string, string, string, []byte, http.Header) ([]byte, int, error) {
	return nil, http.StatusOK, nil
}
func (f *fakeRuntime) Instance(string) (port.InstanceInfo, bool) {
	return port.InstanceInfo{}, false
}
func (f *fakeRuntime) ReleaseCheck(context.Context, string) (bool, int, string) { return true, 0, "" }
func (f *fakeRuntime) InvalidateRelease(string)                                 { f.invalidates++ }

func errsNotFound() error {
	return errors.New("not found")
}

func publishFixture() (*versionService, *fakeVerRepo, *fakeRuntime, *fakeStorage) {
	ar := &fakeAlgoRepo{algo: &entity.Algorithm{ID: "algo-1", Code: "demo"}}
	v1 := &entity.AlgorithmVersion{
		ID: "ver-1", AlgorithmID: "algo-1", Version: "v1",
		Status: enum.VersionStatusReleased, IsActive: true,
		Files: []entity.AlgorithmFile{{Name: "main.py", Path: "versions/ver-1/f1/main.py"}},
	}
	v2 := &entity.AlgorithmVersion{
		ID: "ver-2", AlgorithmID: "algo-1", Version: "v2",
		Status: enum.VersionStatusDraft, IsActive: false,
		Files: []entity.AlgorithmFile{
			{Name: "algorithm.yaml", Path: "versions/ver-2/f1/algorithm.yaml"},
			{Name: "main.py", Path: "versions/ver-2/f2/main.py"},
		},
	}
	vr := &fakeVerRepo{versions: map[string]*entity.AlgorithmVersion{"ver-1": v1, "ver-2": v2}}
	st := &fakeStorage{objects: map[string][]byte{
		"versions/ver-2/f1/algorithm.yaml": []byte("entry: python main.py\nhealth: /health\n"),
	}}
	rt := &fakeRuntime{launchErrs: []error{errors.New("launch failed")}}
	return NewVersionService(ar, vr, st, rt), vr, rt, st
}

// TestPublishRollbackRelaunchesRestoredVersion covers the regression where a failed publish left
// the restored released version running nowhere until the next manual publish.
func TestPublishRollbackRelaunchesRestoredVersion(t *testing.T) {
	svc, vr, rt, _ := publishFixture()
	_, err := svc.Publish(context.Background(), "ver-2", "tester")
	if err == nil {
		t.Fatal("publish should fail when the runtime launch fails")
	}
	if rt.launchCalls != 2 {
		t.Fatalf("launchCalls = %d, want 2 (initial publish + restored-version relaunch)", rt.launchCalls)
	}
	if rt.maybeKillCall != 0 {
		t.Fatalf("maybeKillCalls = %d, want 0 when a previous released version exists", rt.maybeKillCall)
	}
	if rt.invalidates == 0 {
		t.Fatal("release cache must be invalidated after the rollback")
	}
	if vr.rollbackRestoreID != "ver-1" {
		t.Fatalf("rollbackRestoreID = %q, want ver-1", vr.rollbackRestoreID)
	}
	if vr.rollbackCtxErr != nil {
		t.Fatalf("rollback context error = %v, want a live recovery context", vr.rollbackCtxErr)
	}
	if vr.versions["ver-1"].Status != enum.VersionStatusReleased || !vr.versions["ver-1"].IsActive {
		t.Fatal("previous version must be restored to released+active")
	}
	if vr.versions["ver-2"].Status != enum.VersionStatusDraft || vr.versions["ver-2"].IsActive {
		t.Fatal("failed version must be rolled back to draft")
	}
}

// TestPublishWithoutPreviousVersionKillsAfterRollback: with no released version to restore, the
// runtime must reclaim any process instead of relaunching.
func TestPublishWithoutPreviousVersionKillsAfterRollback(t *testing.T) {
	svc, vr, rt, _ := publishFixture()
	delete(vr.versions, "ver-1")
	_, err := svc.Publish(context.Background(), "ver-2", "tester")
	if err == nil {
		t.Fatal("publish should fail when the runtime launch fails")
	}
	if rt.launchCalls != 1 {
		t.Fatalf("launchCalls = %d, want 1", rt.launchCalls)
	}
	if rt.maybeKillCall != 1 {
		t.Fatalf("maybeKillCalls = %d, want 1 when nothing can be restored", rt.maybeKillCall)
	}
}

func TestPublishSuccessInvalidatesRelease(t *testing.T) {
	svc, _, rt, _ := publishFixture()
	rt.launchErrs = nil
	v, err := svc.Publish(context.Background(), "ver-2", "tester")
	if err != nil {
		t.Fatalf("publish failed unexpectedly: %v", err)
	}
	if rt.launchCalls != 1 {
		t.Fatalf("launchCalls = %d, want 1", rt.launchCalls)
	}
	if rt.invalidates == 0 {
		t.Fatal("release cache must be invalidated after a successful publish")
	}
	if v.Status != enum.VersionStatusReleased || !v.IsActive {
		t.Fatal("published version must be released and active")
	}
}

// TestVersionDeleteCleansObjects verifies that deleting a version removes its objects from
// storage after the database rows are gone, without leaving orphaned files behind.
func TestVersionDeleteCleansObjects(t *testing.T) {
	_, vr, _, st := publishFixture()
	key := "versions/ver-1/f1/main.py"
	st.objects[key] = []byte("payload")

	svc := NewVersionService(&fakeAlgoRepo{}, vr, st, &fakeRuntime{})
	if err := svc.Delete(context.Background(), "ver-1"); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if _, ok := vr.versions["ver-1"]; ok {
		t.Fatal("version row must be deleted")
	}
	if _, ok := st.objects[key]; ok {
		t.Fatal("object must be removed from storage")
	}
	// Other versions' objects must stay untouched.
	if _, ok := vr.versions["ver-2"]; !ok {
		t.Fatal("other versions must survive")
	}
}
