package app

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"algorithm-platform/internal/domain/do/entity"
)

type fakeSyncStorage struct {
	uploaded []string
}

func (f *fakeSyncStorage) Upload(_ context.Context, key string, _ io.Reader, _ int64, _ string) error {
	f.uploaded = append(f.uploaded, key)
	return nil
}

func (f *fakeSyncStorage) Download(context.Context, string) (io.ReadCloser, error) {
	return nil, nil
}

func (f *fakeSyncStorage) Delete(context.Context, string) error { return nil }

func (f *fakeSyncStorage) PresignURL(context.Context, string, time.Duration) (string, error) {
	return "", nil
}

func (f *fakeSyncStorage) Health(context.Context) error { return nil }

type fakeSyncSource struct{}

func (f *fakeSyncSource) Snapshot(context.Context) (*entity.SyncSnapshot, error) {
	return nil, nil
}

func (f *fakeSyncSource) OpenFile(context.Context, string, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("x")), nil
}

func fileRef(name string) entity.AlgorithmFile {
	return entity.AlgorithmFile{Name: name, Path: "key/" + name, Size: 3, ContentType: "text/plain"}
}

// TestDownloadChangedFilesRevisionMismatchDownloadsWholeVersion guards the regression where a
// central file replaced with identical name/size was never re-downloaded.
func TestDownloadChangedFilesRevisionMismatchDownloadsWholeVersion(t *testing.T) {
	st := &fakeSyncStorage{}
	a := &syncApp{storage: st, source: &fakeSyncSource{}, concurrency: 2}

	local := &entity.Algorithm{ID: "algo-1"}
	localVersions := []entity.AlgorithmVersion{{
		ID: "ver-1", Revision: 1,
		Files: []entity.AlgorithmFile{fileRef("a.py"), fileRef("b.py")},
	}}
	remote := &entity.SyncAlgorithm{
		Algorithm: entity.Algorithm{ID: "algo-1", Code: "demo"},
		Versions: []entity.SyncVersion{{
			AlgorithmVersion: entity.AlgorithmVersion{
				ID:    "ver-1",
				Files: []entity.AlgorithmFile{fileRef("a.py"), fileRef("b.py")},
			},
			Revision: 2,
		}},
	}

	down, skip, err := a.downloadChangedFiles(context.Background(), local, localVersions, remote)
	if err != nil {
		t.Fatalf("downloadChangedFiles: %v", err)
	}
	if down != 2 || skip != 0 {
		t.Fatalf("down/skip = %d/%d, want 2/0 for a stale revision", down, skip)
	}
	if len(st.uploaded) != 2 {
		t.Fatalf("uploaded = %v, want both files of the stale version", st.uploaded)
	}
}

func TestDownloadChangedFilesSameRevisionSkipsIdenticalFiles(t *testing.T) {
	st := &fakeSyncStorage{}
	a := &syncApp{storage: st, source: &fakeSyncSource{}, concurrency: 2}

	local := &entity.Algorithm{ID: "algo-1"}
	localVersions := []entity.AlgorithmVersion{{
		ID: "ver-1", Revision: 2,
		Files: []entity.AlgorithmFile{fileRef("a.py")},
	}}
	remote := &entity.SyncAlgorithm{
		Algorithm: entity.Algorithm{ID: "algo-1", Code: "demo"},
		Versions: []entity.SyncVersion{{
			AlgorithmVersion: entity.AlgorithmVersion{
				ID:    "ver-1",
				Files: []entity.AlgorithmFile{fileRef("a.py")},
			},
			Revision: 2,
		}},
	}

	down, skip, err := a.downloadChangedFiles(context.Background(), local, localVersions, remote)
	if err != nil {
		t.Fatalf("downloadChangedFiles: %v", err)
	}
	if down != 0 || skip != 1 {
		t.Fatalf("down/skip = %d/%d, want 0/1 for an identical version", down, skip)
	}
	if len(st.uploaded) != 0 {
		t.Fatalf("uploaded = %v, want no uploads", st.uploaded)
	}
}
