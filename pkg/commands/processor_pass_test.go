package commands

// Tests for the deferred annotation-processor pass (audit item (f),
// K05): kapt runs stubs-only, and the processor runs once over the
// Java sources plus the kapt stubs.

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// collectKaptStubs returns every .java stub kapt generated, in
// lexical order — including error/NonExistentClass.java, which kapt
// writes alongside the real stubs — and nil when kapt never ran.
func TestCollectKaptStubs(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	// No stubs dir at all (a Java-only project): nil, no error.
	stubs, err := bc.collectKaptStubs()
	if err != nil {
		t.Fatalf("collectKaptStubs (absent dir): %v", err)
	}
	if len(stubs) != 0 {
		t.Fatalf("collectKaptStubs (absent dir) = %v, want none", stubs)
	}

	stubsDir := filepath.Join(fs.BuildKaptDir(), "stubs", "com", "example")
	if err := os.MkdirAll(stubsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(fs.BuildKaptDir(), "stubs", "error"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"com/example/KtOptions.java",
		"com/example/Speed.java",
		"error/NonExistentClass.java",
	} {
		if err := os.WriteFile(filepath.Join(fs.BuildKaptDir(), "stubs", name), []byte("class X {}"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// A non-Java file in the stubs dir must not be collected.
	if err := os.WriteFile(filepath.Join(fs.BuildKaptDir(), "stubs", "com", "example", "KtOptions.kapt_metadata"), []byte("meta"), 0644); err != nil {
		t.Fatal(err)
	}

	stubs, err = bc.collectKaptStubs()
	if err != nil {
		t.Fatalf("collectKaptStubs: %v", err)
	}
	want := []string{
		filepath.Join(fs.BuildKaptDir(), "stubs", "com", "example", "KtOptions.java"),
		filepath.Join(fs.BuildKaptDir(), "stubs", "com", "example", "Speed.java"),
		filepath.Join(fs.BuildKaptDir(), "stubs", "error", "NonExistentClass.java"),
	}
	if len(stubs) != len(want) {
		t.Fatalf("collectKaptStubs = %v, want %v", stubs, want)
	}
	for i := range want {
		if stubs[i] != want[i] {
			t.Errorf("stub %d = %q, want %q", i, stubs[i], want[i])
		}
	}
}
