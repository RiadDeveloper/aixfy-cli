package services

// P2 fix-F repro tests (2026-11-21, T5 4a): aarExtractionValid
// required classes.jar + AndroidManifest.xml, so a resource-only AAR
// (no classes.jar by design) was never valid and re-extracted on
// every build. A resource-only extraction is valid when the manifest
// is present and fresh and the AAR itself ships no classes.jar.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// writeResourceOnlyAar writes an AAR with a manifest and a resource
// but no classes.jar.
func writeResourceOnlyAar(t *testing.T, path string) {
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
	if _, err := mf.Write([]byte("<manifest package=\"com.resonly\"/>")); err != nil {
		t.Fatal(err)
	}
	rf, err := w.Create("res/values/values.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rf.Write([]byte("<resources/>")); err != nil {
		t.Fatal(err)
	}
}

func TestFixF_ResourceOnlyAarNotReextracted(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	aar := filepath.Join(dir, "deps", "resonly.aar")
	writeResourceOnlyAar(t, aar)
	if n, err := ls.ExtractAars([]string{aar}); err != nil {
		t.Fatalf("ExtractAars: %v", err)
	} else if n != 1 {
		t.Fatalf("first ExtractAars extracted %d, want 1", n)
	}
	dest := filepath.Join(fs.BuildAarsDir(), "resonly")
	if _, err := os.Stat(filepath.Join(dest, "AndroidManifest.xml")); err != nil {
		t.Fatalf("manifest missing after extraction: %v", err)
	}
	// A marker inside the extraction dir: re-extraction starts
	// with RemoveAll(dest), so a surviving marker proves the
	// second call reused the extraction.
	marker := filepath.Join(dest, "marker.txt")
	if err := os.WriteFile(marker, []byte("keep-me"), 0644); err != nil {
		t.Fatal(err)
	}
	if n, err := ls.ExtractAars([]string{aar}); err != nil {
		t.Fatalf("second ExtractAars: %v", err)
	} else if n != 0 {
		t.Fatalf("second ExtractAars extracted %d, want 0 (warm reuse)", n)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("resource-only AAR was re-extracted on the second call (marker gone): %v", err)
	}
}

func TestFixF_PartialExtractionStillReextracted(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// A normal AAR (with classes.jar) whose extraction only has the
	// manifest is partial and must still be redone.
	aar := filepath.Join(dir, "deps", "foo.aar")
	writeTestAar(t, aar, "MARKER")
	dest := filepath.Join(fs.BuildAarsDir(), "foo")
	if err := os.MkdirAll(dest, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "AndroidManifest.xml"), []byte("<manifest/>"), 0644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dest, "marker.txt")
	if err := os.WriteFile(marker, []byte("keep-me"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ls.ExtractAars([]string{aar}); err != nil {
		t.Fatalf("ExtractAars: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("a partial extraction of a normal AAR must be re-extracted (marker survived)")
	}
	if _, err := os.Stat(filepath.Join(dest, "classes.jar")); err != nil {
		t.Fatalf("classes.jar missing after re-extraction: %v", err)
	}
}
