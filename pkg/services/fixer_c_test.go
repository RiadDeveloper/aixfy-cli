package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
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
	ls := fakeKotlincLib(t, "2.4.21", "annotations-13.0.jar")
	if jars, err := ls.KotlinRuntimeJars("2.4.21"); err == nil {
		t.Fatalf("stdlib missing but KotlinRuntimeJars succeeded with %v", jars)
	}

	ls = fakeKotlincLib(t, "2.4.21", "kotlin-stdlib.jar", "annotations-13.0.jar")
	jars, err := ls.KotlinRuntimeJars("2.4.21")
	if err != nil {
		t.Fatalf("stdlib present but KotlinRuntimeJars failed: %v", err)
	}
	if len(jars) != 2 {
		t.Fatalf("want stdlib + annotations, got %v", jars)
	}

	// Stdlib alone (no annotations) is still a usable runtime.
	ls = fakeKotlincLib(t, "2.4.21", "kotlin-stdlib.jar")
	jars, err = ls.KotlinRuntimeJars("2.4.21")
	if err != nil {
		t.Fatalf("stdlib-only KotlinRuntimeJars failed: %v", err)
	}
	if len(jars) != 1 || filepath.Base(jars[0]) != "kotlin-stdlib.jar" {
		t.Fatalf("want only the stdlib, got %v", jars)
	}
}

// A4-L1: the stdlib's home as a dev dependency is the provided box
// (ensureKotlinDevDeps fetches it there), so KotlinRuntimeJars
// must consult that box too — a stdlib an older sync fetched there
// used to be invisible to the fallback, which then warned and let
// the gate fail the build.
func TestKotlinRuntimeJarsFindsStdlibInProvidedBox(t *testing.T) {
	ls := fakeKotlincLib(t, "2.4.21", "annotations-13.0.jar")
	if jars, err := ls.KotlinRuntimeJars("2.4.21"); err == nil {
		t.Fatalf("no stdlib in any box but KotlinRuntimeJars succeeded with %v", jars)
	}

	// Seed the provided box with the stdlib, the way a sync does.
	fakeJar := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	if err := os.WriteFile(fakeJar, []byte("fake stdlib"), 0644); err != nil {
		t.Fatal(err)
	}
	coord := "org.jetbrains.kotlin:kotlin-stdlib:2.4.21"
	if err := ls.Ai2ProvidedDepsBox.Put(coord, resolver.Artifact{
		Coordinate:   coord,
		Scope:        resolver.ScopeCompile,
		ArtifactFile: fakeJar,
		Packaging:    "jar",
	}); err != nil {
		t.Fatalf("seeding the provided box: %v", err)
	}
	jars, err := ls.KotlinRuntimeJars("2.4.21")
	if err != nil {
		t.Fatalf("stdlib in the provided box but KotlinRuntimeJars failed: %v", err)
	}
	// The kotlinc lib dir's annotations-13.0.jar rides along (it
	// was already in `jars` when the lib-dir lookup fell through
	// to the cache); the stdlib itself must come from the
	// provided box.
	if len(jars) != 2 || jars[1] != fakeJar {
		t.Fatalf("want [annotations, provided-box stdlib %q], got %v", fakeJar, jars)
	}
}
func TestKaptJarsRejectsAnnotationsJar(t *testing.T) {
	ls := fakeKotlincLib(t, "2.4.21", "annotations-13.0.jar")
	if jars, err := ls.KaptJars("2.4.21"); err == nil {
		t.Fatalf("no kapt jar present but KaptJars succeeded with %v", jars)
	}

	ls = fakeKotlincLib(t, "2.4.21", "annotations-13.0.jar", "kotlin-annotation-processing-embeddable.jar")
	jars, err := ls.KaptJars("2.4.21")
	if err != nil {
		t.Fatalf("embeddable kapt jar present but KaptJars failed: %v", err)
	}
	if len(jars) != 1 || filepath.Base(jars[0]) != "kotlin-annotation-processing-embeddable.jar" {
		t.Fatalf("want the embeddable kapt jar, got %v", jars)
	}

	ls = fakeKotlincLib(t, "2.4.21", "annotations-13.0.jar", "kotlin-annotation-processing.jar")
	jars, err = ls.KaptJars("2.4.21")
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

// Item 8: a runtime-only kotlinc lib dir (kotlin-stdlib.jar
// shipped in the tool tree so builds never download it) is NOT
// a Kotlin toolchain. HasLocalKotlin must stay false without a
// compiler jar — otherwise sync stops fetching the compiler/kapt
// jars the KaptCli fallback needs — and KotlincJars must fall
// through to the box instead of handing back a stdlib-only
// "compiler" classpath.
func TestRuntimeOnlyKotlincLibIsNotLocalKotlin(t *testing.T) {
	ls := fakeKotlincLib(t, "2.4.21", "kotlin-stdlib.jar")
	if ls.HasLocalKotlin("2.4.21") {
		t.Fatal("runtime-only lib dir counted as local Kotlin")
	}
	if jars, err := ls.KotlincJars("2.4.21"); err == nil {
		t.Fatalf("runtime-only lib dir returned compiler jars: %v", jars)
	}

	// With a compiler jar beside the stdlib, the dir counts.
	ls = fakeKotlincLib(t, "2.4.21", "kotlin-stdlib.jar", "kotlin-compiler-embeddable.jar")
	if !ls.HasLocalKotlin("2.4.21") {
		t.Fatal("lib dir with a compiler jar did not count as local Kotlin")
	}
	jars, err := ls.KotlincJars("2.4.21")
	if err != nil {
		t.Fatalf("lib dir with a compiler jar but KotlincJars failed: %v", err)
	}
	if len(jars) != 2 {
		t.Fatalf("want both lib-dir jars, got %v", jars)
	}

	// The stock distribution's name counts too.
	ls = fakeKotlincLib(t, "2.4.21", "kotlin-stdlib.jar", "kotlin-compiler.jar")
	if !ls.HasLocalKotlin("2.4.21") {
		t.Fatal("lib dir with kotlin-compiler.jar did not count as local Kotlin")
	}
}
