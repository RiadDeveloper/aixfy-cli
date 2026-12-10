package services

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeTestAar writes a minimal valid AAR (AndroidManifest.xml +
// classes.jar holding one marker entry) to path.
func writeTestAar(t *testing.T, path, marker string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()
	mf, err := w.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mf.Write([]byte("<manifest package=\"com.fu1\"/>")); err != nil {
		t.Fatal(err)
	}
	cf, err := w.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	// A nested zip is overkill for the test: the marker bytes just
	// have to differ per AAR so the extraction can be told apart.
	if _, err := cf.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
}

// Two local AARs sharing a basename must extract to different
// directories (P2 FU1) — each keeping its own classes.jar.
func TestExtractAarsSameBasenameCollision(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	aarA := filepath.Join(dir, "deps", "a", "foo.aar")
	aarB := filepath.Join(dir, "deps", "b", "foo.aar")
	writeTestAar(t, aarA, "MARKER-A")
	writeTestAar(t, aarB, "MARKER-B")

	if _, err := ls.ExtractAars([]string{aarA, aarB}); err != nil {
		t.Fatalf("ExtractAars: %v", err)
	}
	entries, err := os.ReadDir(fs.BuildAarsDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("expected 2 extraction dirs, got %d (%v)", len(entries), names)
	}
	var markers []string
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(fs.BuildAarsDir(), e.Name(), "classes.jar"))
		if err != nil {
			t.Fatalf("classes.jar missing in %s: %v", e.Name(), err)
		}
		markers = append(markers, string(raw))
	}
	joined := strings.Join(markers, ",")
	if !strings.Contains(joined, "MARKER-A") || !strings.Contains(joined, "MARKER-B") {
		t.Fatalf("both markers must survive extraction, got %q", joined)
	}
}

// A top-level local AAR still extracts to the plain stem dir.
func TestExtractAarsTopLevelKeepsPlainName(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	aar := filepath.Join(dir, "deps", "foo.aar")
	writeTestAar(t, aar, "MARKER")
	if _, err := ls.ExtractAars([]string{aar}); err != nil {
		t.Fatalf("ExtractAars: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.BuildAarsDir(), "foo", "classes.jar")); err != nil {
		t.Fatalf("top-level AAR must extract to extracted-aars/foo: %v", err)
	}
}
