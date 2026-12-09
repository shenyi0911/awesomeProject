package runtime

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSanitizeRel(t *testing.T) {
	tests := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "a/b.py", want: "a/b.py"},
		{in: "a\\b.py", want: "a/b.py"},
		{in: "./a/./b.py", want: "a/b.py"},
		{in: "/abs/path.py", wantErr: true},
		{in: "../escape.py", wantErr: true},
		{in: "a/../b.py", wantErr: true},
		{in: "a/b:stream", wantErr: true},
		{in: "a/b\x00c", wantErr: true},
	}
	for _, tc := range tests {
		got, err := sanitizeRel(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("sanitizeRel(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("sanitizeRel(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestLocateManifest(t *testing.T) {
	rels := []string{"src/main.py", "algorithm.yaml", "lib/util.py"}
	got, err := locateManifest(rels)
	if err != nil || got != "algorithm.yaml" {
		t.Fatalf("locateManifest = %q, %v; want algorithm.yaml", got, err)
	}

	// Multiple manifests at the same depth are ambiguous.
	_, err = locateManifest([]string{"a/algorithm.yaml", "b/algorithm.yaml"})
	if err == nil {
		t.Fatal("expected an error for multiple manifests at the same depth")
	}

	// Root manifest wins over deeper ones.
	got, err = locateManifest([]string{"sub/algorithm.yaml", "algorithm.yaml"})
	if err != nil || got != "algorithm.yaml" {
		t.Fatalf("locateManifest = %q, %v; want algorithm.yaml", got, err)
	}
}

func TestStagingDirRejectsTraversal(t *testing.T) {
	ws := filepath.Join(os.TempDir(), "awesome-staging-test")
	m := &Manager{opts: Options{Workspace: ws}}

	if _, err := m.stagingDir("demo", "v1"); err != nil {
		t.Fatalf("valid version rejected: %v", err)
	}
	for _, ver := range []string{"..", "../x", "..\\x", "a/../../b"} {
		if _, err := m.stagingDir("demo", ver); err == nil {
			t.Errorf("stagingDir accepted escaping version %q", ver)
		}
	}
}

func TestDepsSignatureDeterministic(t *testing.T) {
	a := depsSignature([]string{"numpy==1.0", "pandas"})
	b := depsSignature([]string{"pandas", "numpy==1.0"})
	if a == b {
		t.Fatal("signature must be order-sensitive")
	}
	if depsSignature([]string{"numpy==1.0", "pandas"}) != a {
		t.Fatal("signature must be deterministic")
	}
}

func TestRewriteEntryPython(t *testing.T) {
	got := rewriteEntryPython("python main.py --flag", ".venv/bin/python")
	if got != ".venv/bin/python main.py --flag" {
		t.Fatalf("rewriteEntryPython = %q", got)
	}
	got = rewriteEntryPython("uvicorn app:app", ".venv/bin/python")
	if got != ".venv/bin/python uvicorn app:app" {
		t.Fatalf("rewriteEntryPython = %q", got)
	}
}

func TestProxyMethodLabeling(t *testing.T) {
	if proxyMethod("/calculate") != "calculate" {
		t.Fatal("expected method label calculate")
	}
	if proxyMethod("/healthz") != "" || proxyMethod("/dapr/config") != "" || proxyMethod("/") != "" {
		t.Fatal("health/metrics/dapr probes must be skipped")
	}
	if proxyMethod("/../escape") != "other" {
		t.Fatal("unsafe paths must map to other")
	}
}

func TestValidDaprMethod(t *testing.T) {
	for _, m := range []string{"calculate", "v1.calc", "calc_v1"} {
		if !validDaprMethod(m) {
			t.Errorf("validDaprMethod(%q) = false, want true", m)
		}
	}
	for _, m := range []string{"../x", "a/b", "a b", ""} {
		if validDaprMethod(m) {
			t.Errorf("validDaprMethod(%q) = true, want false", m)
		}
	}
}

func TestCollectRelPaths(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("b"), 0o644)
	got, err := collectRelPaths(dir)
	if err != nil {
		t.Fatalf("collectRelPaths: %v", err)
	}
	want := []string{"a.txt", "sub/b.txt"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("collectRelPaths = %v, want %v", got, want)
	}
}

func TestPruneInstanceLogsKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"instance-20260101-000000.000.log",
		"instance-20260101-010000.000.log",
		"instance-20260101-020000.000.log",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Fill beyond the retention limit with older files.
	for i := 0; i < instanceLogKeep+2; i++ {
		name := fmt.Sprintf("instance-20250101-%06d.000.log", i)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pruneInstanceLogs(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != instanceLogKeep {
		t.Fatalf("log files after prune = %d, want %d", len(entries), instanceLogKeep)
	}
	// The three newest files must survive.
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name()] = true
	}
	if !names["instance-20260101-020000.000.log"] {
		t.Fatal("newest log file was pruned")
	}
}

func TestWaitPortFree(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	if !waitPortFree(freePort, time.Second) {
		t.Fatal("an unbound port must be reported free immediately")
	}

	l, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if waitPortFree(l.Addr().(*net.TCPAddr).Port, 200*time.Millisecond) {
		t.Fatal("a bound port must not be reported free")
	}
}
