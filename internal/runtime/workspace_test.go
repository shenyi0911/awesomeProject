package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceWritable(t *testing.T) {
	if !workspaceWritable(t.TempDir()) {
		t.Fatal("expected a fresh temp directory to be writable")
	}
}

func TestDefaultWorkspaceFallsBackWhenCacheIsBlocked(t *testing.T) {
	base := t.TempDir()
	// Point the cache directory at a regular file so creating a child directory fails.
	blocked := filepath.Join(base, "blocked-cache")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tempRoot := filepath.Join(base, "tmp")
	if err := os.MkdirAll(tempRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LocalAppData", blocked)
	t.Setenv("XDG_CACHE_HOME", blocked)
	t.Setenv("TMP", tempRoot)
	t.Setenv("TEMP", tempRoot)
	t.Setenv("TMPDIR", tempRoot)

	got := DefaultWorkspace()
	want := filepath.Join(tempRoot, "algorithm-platform", "runtime-workspace")
	if got != want {
		t.Fatalf("DefaultWorkspace() = %q, want %q", got, want)
	}
}
