package runtime

import (
	"context"
	"errors"
	"testing"

	"algorithm-platform/internal/domain/port"
)

// fakeResolver is a minimal VersionResolver for unit tests.
type fakeResolver struct {
	versionID string
	status    string
	err       error
}

func (f *fakeResolver) LatestReleasedVersion(context.Context, string) (string, string, string, error) {
	return f.versionID, "", f.status, f.err
}

func (f *fakeResolver) VersionFiles(context.Context, string) ([]port.FileRef, error) {
	return nil, nil
}

func (f *fakeResolver) ListReleasedCodes(context.Context) ([]string, error) {
	return nil, nil
}

// TestRunningCurrentVersion verifies that a healthy instance is only treated as current when it
// actually serves the released version, and that lookup failures never tear down a process.
func TestRunningCurrentVersion(t *testing.T) {
	ctx := context.Background()
	inst := &AlgoInstance{Code: "demo", versionID: "ver-1"}
	m := &Manager{opts: Options{Resolver: &fakeResolver{versionID: "ver-1", status: statusReleased}}}

	if !m.runningCurrentVersion(ctx, inst) {
		t.Fatal("instance serving the released version should be considered current")
	}

	m.opts.Resolver = &fakeResolver{versionID: "ver-2", status: statusReleased}
	if m.runningCurrentVersion(ctx, inst) {
		t.Fatal("instance serving an older version must not be considered current")
	}

	m.opts.Resolver = &fakeResolver{err: errors.New("db down")}
	if !m.runningCurrentVersion(ctx, inst) {
		t.Fatal("a lookup failure must keep the running process")
	}

	m.opts.Resolver = nil
	if !m.runningCurrentVersion(ctx, inst) {
		t.Fatal("a missing resolver must keep the running process")
	}

	inst.versionID = ""
	m.opts.Resolver = &fakeResolver{versionID: "ver-2", status: statusReleased}
	if !m.runningCurrentVersion(ctx, inst) {
		t.Fatal("an instance without a bound version must keep the running process")
	}
}
