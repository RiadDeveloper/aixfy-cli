package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A2-L3: the three classpath helpers drop a later copy of a class by
// name only — when the dropped bytes differ from the kept copy, the
// build must warn naming the class and both jars (the C-1 merge
// warning's counterpart for the provided classpath, which the merge
// never sees). Byte-identical overlap stays silent: the common case
// (annotations.jar vs AndroidRuntime.jar) must not start warning.

// makeNamedTestJar writes a jar with the given file name and
// per-entry contents, so a warning naming both jars can be told
// apart (makeTestClassJar names every jar test.jar).
func makeNamedTestJar(t *testing.T, name string, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test jar %s: %v", name, err)
	}
	zw := zip.NewWriter(f)
	for entry, content := range entries {
		w, err := zw.Create(entry)
		if err != nil {
			t.Fatalf("create entry %s: %v", entry, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write entry %s: %v", entry, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test jar %s: %v", name, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test jar file %s: %v", name, err)
	}
	return path
}

// (Warning output is captured with captureStdout from
// build_diagnostics_test.go — the build logger writes to stdout.)

func TestDeduplicateClasspathJarsWarnsOnDifferingBytes(t *testing.T) {
	bc := newTestBuildCommand()
	jarA := makeNamedTestJar(t, "first.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
	})
	// Fully shadowed by A, but with different bytes for the shared
	// class: dropping it must warn naming the class and both jars.
	jarB := makeNamedTestJar(t, "second.jar", map[string]string{
		"com/example/Shared.class": "shared-v2",
	})
	out := captureStdout(t, func() {
		kept := bc.deduplicateClasspathJars([]string{jarA, jarB})
		if len(kept) != 1 || kept[0] != jarA {
			t.Fatalf("dedup kept %v, want [%s]", kept, jarA)
		}
	})
	for _, want := range []string{"com/example/Shared.class", "first.jar", "second.jar", "different content"} {
		if !strings.Contains(out, want) {
			t.Errorf("differing-bytes warning does not name %q in: %s", want, out)
		}
	}
	// Byte-identical overlap stays silent: the jar is still
	// dropped, but with no differing-bytes warning.
	jarC := makeNamedTestJar(t, "third.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
	})
	out = captureStdout(t, func() {
		kept := bc.deduplicateClasspathJars([]string{jarA, jarC})
		if len(kept) != 1 || kept[0] != jarA {
			t.Fatalf("dedup kept %v, want [%s]", kept, jarA)
		}
	})
	if strings.Contains(out, "different content") {
		t.Errorf("byte-identical duplicate warned about differing bytes: %s", out)
	}
	// A partially-overlapping jar is KEPT whole by this pass —
	// its duplicate class is dropped downstream by the trim, which
	// warns for it there — so a differing duplicate in a kept jar
	// must not warn here, or the same class is warned about twice.
	jarD := makeNamedTestJar(t, "fourth.jar", map[string]string{
		"com/example/Shared.class": "shared-v2",
		"com/example/Unique.class": "unique",
	})
	out = captureStdout(t, func() {
		kept := bc.deduplicateClasspathJars([]string{jarA, jarD})
		if len(kept) != 2 {
			t.Fatalf("dedup kept %v, want [jarA jarD]", kept)
		}
	})
	if strings.Contains(out, "different content") {
		t.Errorf("partially-overlapping kept jar warned about differing bytes (the trim owns that warning): %s", out)
	}
}

func TestTrimOverlappingClasspathJarsWarnsOnDifferingBytes(t *testing.T) {
	bc := newTestBuildCommand()
	tmp := t.TempDir()
	jarA := makeNamedTestJar(t, "first.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
	})
	// Partial overlap: the shared class (different bytes) is
	// trimmed out of B, the unique class survives.
	jarB := makeNamedTestJar(t, "second.jar", map[string]string{
		"com/example/Shared.class": "shared-v2",
		"com/example/Unique.class": "unique",
	})
	var trimmed []string
	out := captureStdout(t, func() {
		var err error
		trimmed, err = bc.trimOverlappingClasspathJars([]string{jarA, jarB}, tmp)
		if err != nil {
			t.Fatalf("trim: %v", err)
		}
	})
	if len(trimmed) != 2 {
		t.Fatalf("trim returned %d jars, want 2; got %v", len(trimmed), trimmed)
	}
	for _, want := range []string{"com/example/Shared.class", "first.jar", "second.jar", "different content", "dropping the one from second.jar"} {
		if !strings.Contains(out, want) {
			t.Errorf("differing-bytes warning does not contain %q in: %s", want, out)
		}
	}
	// Byte-identical overlap trims silently.
	jarC := makeNamedTestJar(t, "third.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
		"com/example/Unique.class": "unique",
	})
	out = captureStdout(t, func() {
		if _, err := bc.trimOverlappingClasspathJars([]string{jarA, jarC}, tmp); err != nil {
			t.Fatalf("trim: %v", err)
		}
	})
	if strings.Contains(out, "different content") {
		t.Errorf("byte-identical overlap warned about differing bytes: %s", out)
	}
}

func TestFilterJarsAgainstLibJarWarnsOnDifferingBytes(t *testing.T) {
	bc := newTestBuildCommand()
	libJar := makeNamedTestJar(t, "android.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
	})
	// Fully shadowed by the lib jar, but with different bytes:
	// dropping it must warn naming the class and both jars.
	jarB := makeNamedTestJar(t, "second.jar", map[string]string{
		"com/example/Shared.class": "shared-v2",
	})
	out := captureStdout(t, func() {
		kept := bc.filterJarsAgainstLibJar([]string{jarB}, libJar)
		if len(kept) != 0 {
			t.Fatalf("filter kept %v, want []", kept)
		}
	})
	for _, want := range []string{"com/example/Shared.class", "android.jar", "second.jar", "different content", "dropping the one from second.jar"} {
		if !strings.Contains(out, want) {
			t.Errorf("differing-bytes warning does not contain %q in: %s", want, out)
		}
	}
	// Byte-identical shadowing stays silent.
	jarC := makeNamedTestJar(t, "third.jar", map[string]string{
		"com/example/Shared.class": "shared-v1",
	})
	out = captureStdout(t, func() {
		kept := bc.filterJarsAgainstLibJar([]string{jarC}, libJar)
		if len(kept) != 0 {
			t.Fatalf("filter kept %v, want []", kept)
		}
	})
	if strings.Contains(out, "different content") {
		t.Errorf("byte-identical shadowing warned about differing bytes: %s", out)
	}
}
