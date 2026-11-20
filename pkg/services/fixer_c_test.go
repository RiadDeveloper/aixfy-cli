package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the round-3 P2 Auditor C fixes.

// fakeKotlincLib creates lib/compilers/kotlinc/<version>/lib under dir
// holding exactly the named jars, and returns a LibService rooted at
// dir (portable mode: dir/lib exists, so AIXFYHomeDir == dir).
func fakeKotlincLib(t *testing.T, version string, jars ...string) *LibService {
	t.Helper()
	dir := t.TempDir()
	libDir := filepath.Join(dir, "lib", "compilers", "kotlinc", version, "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, j := range jars {
		if err := os.WriteFile(filepath.Join(libDir, j), []byte("fake jar"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

// C1: annotations-13.0.jar alone is not a Kotlin runtime — the
// stdlib is required; only the stdlib's presence earns an early
// return, otherwise the cache lookup must run and error.
func TestKotlinRuntimeJarsRequiresStdlib(t *testing.T) {
	ls := fakeKotlincLib(t, "1.9.24", "annotations-13.0.jar")
	if jars, err := ls.KotlinRuntimeJars("1.9.24"); err == nil {
		t.Fatalf("stdlib missing but KotlinRuntimeJars succeeded with %v", jars)
	}

	ls = fakeKotlincLib(t, "1.9.24", "kotlin-stdlib.jar", "annotations-13.0.jar")
	jars, err := ls.KotlinRuntimeJars("1.9.24")
	if err != nil {
		t.Fatalf("stdlib present but KotlinRuntimeJars failed: %v", err)
	}
	if len(jars) != 2 {
		t.Fatalf("want stdlib + annotations, got %v", jars)
	}

	// Stdlib alone (no annotations) is still a usable runtime.
	ls = fakeKotlincLib(t, "1.9.24", "kotlin-stdlib.jar")
	jars, err = ls.KotlinRuntimeJars("1.9.24")
	if err != nil {
		t.Fatalf("stdlib-only KotlinRuntimeJars failed: %v", err)
	}
	if len(jars) != 1 || filepath.Base(jars[0]) != "kotlin-stdlib.jar" {
		t.Fatalf("want only the stdlib, got %v", jars)
	}
}

// C2: the kapt fallback must match the exact kapt jar name —
// annotations-13.0.jar merely contains "annotation" and is not an
// annotation processor.
func TestKaptJarsRejectsAnnotationsJar(t *testing.T) {
	ls := fakeKotlincLib(t, "1.9.24", "annotations-13.0.jar")
	if jars, err := ls.KaptJars("1.9.24"); err == nil {
		t.Fatalf("no kapt jar present but KaptJars succeeded with %v", jars)
	}

	ls = fakeKotlincLib(t, "1.9.24", "annotations-13.0.jar", "kotlin-annotation-processing-embeddable.jar")
	jars, err := ls.KaptJars("1.9.24")
	if err != nil {
		t.Fatalf("embeddable kapt jar present but KaptJars failed: %v", err)
	}
	if len(jars) != 1 || filepath.Base(jars[0]) != "kotlin-annotation-processing-embeddable.jar" {
		t.Fatalf("want the embeddable kapt jar, got %v", jars)
	}

	ls = fakeKotlincLib(t, "1.9.24", "annotations-13.0.jar", "kotlin-annotation-processing.jar")
	jars, err = ls.KaptJars("1.9.24")
	if err != nil {
		t.Fatalf("exact kapt jar present but KaptJars failed: %v", err)
	}
	if len(jars) != 1 || filepath.Base(jars[0]) != "kotlin-annotation-processing.jar" {
		t.Fatalf("want the exact kapt jar, got %v", jars)
	}
}

// C3: portable mode with lib/ in the cwd must set AIXFYHomeDir to
// the cwd — not to the executable's directory.
func TestPortableModeCwdLibSetsHomeToCwd(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if fs.AIXFYHomeDir != dir {
		t.Fatalf("AIXFYHomeDir = %q, want cwd %q", fs.AIXFYHomeDir, dir)
	}
	// And a file under cwd/lib resolves through it.
	if err := os.WriteFile(filepath.Join(dir, "lib", "icon.png"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if p, ok := fs.ResolveLibPath("icon.png"); !ok || !strings.HasPrefix(filepath.Clean(p), filepath.Clean(dir)) {
		t.Fatalf("icon.png did not resolve under the cwd: %q %v", p, ok)
	}
}
