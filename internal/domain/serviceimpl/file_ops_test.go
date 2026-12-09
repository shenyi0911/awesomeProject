package serviceimpl

import (
	"strings"
	"testing"

	"algorithm-platform/internal/domain/do/entity"
)

func TestNormalizeUploadPath(t *testing.T) {
	tests := []struct {
		rel, filename string
		want          string
		wantErr       bool
	}{
		{rel: "", filename: "main.py", want: "main.py"},
		{rel: "src\\main.py", filename: "main.py", want: "src/main.py"},
		{rel: "a/./b.py", filename: "b.py", want: "a/b.py"},
		{rel: "../evil.py", filename: "evil.py", wantErr: true},
		{rel: "/abs.py", filename: "abs.py", wantErr: true},
		{rel: "a/b:stream", filename: "b", wantErr: true},
	}
	for _, tc := range tests {
		got, err := normalizeUploadPath(tc.rel, tc.filename)
		if tc.wantErr {
			if err == nil {
				t.Errorf("normalizeUploadPath(%q, %q) = %q, want error", tc.rel, tc.filename, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("normalizeUploadPath(%q, %q) = %q, %v; want %q", tc.rel, tc.filename, got, err, tc.want)
		}
	}
}

func TestZipEntryName(t *testing.T) {
	tests := map[string]string{
		"a/b.py":       "a/b.py",
		"a/../b.py":    "a/b.py",
		"a\\b\\c.py":   "a/b/c.py",
		"/abs/path.py": "abs/path.py",
		"a/b:stream":   "a",
		"../..":        "file",
	}
	for in, want := range tests {
		if got := zipEntryName(in); got != want {
			t.Errorf("zipEntryName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestReplaceFile(t *testing.T) {
	current := []entity.AlgorithmFile{
		{Name: "a.py", Path: "k1"},
		{Name: "b.py", Path: "k2"},
	}
	files, superseded := replaceFile(current, entity.AlgorithmFile{Name: "a.py", Path: "k3"})
	if len(files) != 2 {
		t.Fatalf("files = %v, want 2 entries", files)
	}
	if files[0].Name != "b.py" || files[1].Name != "a.py" || files[1].Path != "k3" {
		t.Fatalf("replacement produced unexpected order: %v", files)
	}
	if len(superseded) != 1 || superseded[0] != "k1" {
		t.Fatalf("superseded = %v, want [k1]", superseded)
	}
}

func TestEntryMainFile(t *testing.T) {
	if got := entryMainFile("dotnet SvyCalc.dll"); got != "SvyCalc.dll" {
		t.Fatalf("entryMainFile = %q", got)
	}
	if got := entryMainFile("python main.py --flag"); got != "--flag" {
		t.Fatalf("entryMainFile should return the last field: %q", got)
	}
}

func TestNextVersionNumber(t *testing.T) {
	versions := []entity.AlgorithmVersion{
		{Version: "v1"},
		{Version: "v3.2"},
	}
	if got := nextVersionNumber(versions); got != "v4" {
		t.Fatalf("nextVersionNumber = %q, want v4", got)
	}
	if got := nextVersionNumber(nil); got != "v1" {
		t.Fatalf("nextVersionNumber(nil) = %q, want v1", got)
	}
	if got := parseMajorVersion("v2.1.0"); got != 2 {
		t.Fatalf("parseMajorVersion = %d, want 2", got)
	}
}

func TestValidateVersion(t *testing.T) {
	for _, v := range []string{"v1", "v1.0.0", "1", "release-2"} {
		if err := validateVersion(v); err != nil {
			t.Errorf("validateVersion(%q) = %v, want nil", v, err)
		}
	}
	for _, v := range []string{"", "..", "v 1", "abc", "v/1", "v.."} {
		if err := validateVersion(v); err == nil {
			t.Errorf("validateVersion(%q) = nil, want error", v)
		}
	}
}

func TestBatchUploadDesc(t *testing.T) {
	if got := batchUploadDesc([]string{"a.py", "b.py"}); got != "upload files: a.py, b.py (2 files)" {
		t.Fatalf("batchUploadDesc = %q", got)
	}
	names := []string{"a", "b", "c", "d", "e", "f"}
	if got := batchUploadDesc(names); got != "upload files: a, b, c and more (6 files)" {
		t.Fatalf("batchUploadDesc = %q", got)
	}
}

func TestBuildVersionFileKey(t *testing.T) {
	got := buildVersionFileKey("ver-1", "src/../main.py")
	if !strings.HasPrefix(got, "versions/ver-1/") {
		t.Fatalf("buildVersionFileKey = %q, want prefix versions/ver-1/", got)
	}
	if strings.Contains(got, "..") {
		t.Fatalf("buildVersionFileKey = %q, traversal segments must be replaced", got)
	}
}
