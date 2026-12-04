package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 8, area B — one targeted test per
// finding (B8-01…B8-07). B8-06 lives in pkg/services
// (lib_service_find_artifact_test.go: findArtifact is unexported);
// B8-07's exit-code change is pinned by the updated
// TestUpgradeToCurrentVersionNeedsForce /
// TestUpgradeToCurrentVersionRefusesOffline in upgrade_to_test.go.

// B8-01: `aixfy add` on a pure-Xtend project failed with "no
// component source found under src/", although `create -l xtend`
// scaffolds Xtend as one of its three languages. The package must
// come from the @DesignerComponent file, like the Kotlin test
// (TestFindComponentPackageKotlin) pins for .kt.
func TestCycle8B_FindComponentPackageXtend(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	// Lexically-first helper in another package must NOT win.
	if err := os.WriteFile(filepath.Join(src, "AAAHelper.xtend"), []byte("package com.example.helper\n\nclass AAAHelper {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "MyExt.xtend"), []byte("package com.example\n\n@DesignerComponent(version = 1, description = \"x\", iconName = \"icon.png\")\nclass MyExt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ac := NewAddCommand(fs, services.NewLogger())
	pkg, lang, err := ac.findComponentPackage()
	if err != nil {
		t.Fatal(err)
	}
	if pkg != "com.example" || lang != "xtend" {
		t.Fatalf("package = %q (%s), want com.example (xtend)", pkg, lang)
	}
}

// B8-01, end to end: create -l xtend, then `add Helper` must exit
// 0 and write Helper.xtend in the same package.
func TestCycle8B_AddXtendProject(t *testing.T) {
	dir := createTestProject(t, "xt", "com.example", "xtend", false, false)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	add := NewAddCommand(fs, services.NewLogger())
	if code := add.Run("Helper"); code != 0 {
		t.Fatalf("add Helper on an Xtend project returned %d, want 0", code)
	}
	helper := filepath.Join(dir, "src", "com", "example", "xt", "Helper.xtend")
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatalf("add did not write Helper.xtend: %v", err)
	}
	if !strings.Contains(string(data), "package com.example.xt") {
		t.Fatalf("Helper.xtend has the wrong package line:\n%s", string(data))
	}
	if !strings.Contains(string(data), "class Helper") {
		t.Fatalf("Helper.xtend does not declare class Helper:\n%s", string(data))
	}
}

// B8-02: the non-TTY refusal must name exactly the flags still
// missing AFTER derivation — a flag that was given, or derived,
// must never be named.
func TestCycle8B_CreateNonTTYErrorNamesOnlyMissing(t *testing.T) {
	if got := createNonTTYError("com.example.x", "Tester"); got != "" {
		t.Fatalf("nothing missing, want no error, got %q", got)
	}
	got := createNonTTYError("", "Tester")
	if !strings.Contains(got, "--package") {
		t.Errorf("package missing: error %q does not name --package", got)
	}
	if strings.Contains(got, "--author") {
		t.Errorf("author given: error %q must not name --author", got)
	}
	if !strings.Contains(got, "not a valid package segment") {
		t.Errorf("package error %q does not say why the package could not be derived", got)
	}
	got = createNonTTYError("com.example.x", "")
	if !strings.Contains(got, "--author") {
		t.Errorf("author missing: error %q does not name --author", got)
	}
	if strings.Contains(got, "--package") {
		t.Errorf("package given: error %q must not name --package", got)
	}
	if !strings.Contains(got, "no git user.name is configured") {
		t.Errorf("author error %q does not name the git user.name derivation", got)
	}
	got = createNonTTYError("", "")
	if !strings.Contains(got, "--package") || !strings.Contains(got, "--author") {
		t.Errorf("both missing: error %q must name both flags", got)
	}
}

// B8-03: a stale provided-deps box entry (file deleted) must not
// land in any editor file of a fresh project, and the warning must
// name the coordinate and the dead path.
// B8R2-01: the same holds for the entry's sources jar when it still
// exists on disk — a stale binary jar's orphaned sources jar must
// not land in any editor file either.
func TestCycle8B_CreateSkipsStaleProvidedJar(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// A box entry pointing at a path that was never created — the
	// shape a deleted test temp dir (or a moved cache) leaves.
	// B8R2-01: the artifact also carries a sources jar that DOES
	// still exist on disk, so the stale binary's orphaned sources
	// must not leak into any editor file either.
	dead := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	sources := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0o644); err != nil {
		t.Fatalf("write sources jar: %v", err)
	}
	stale := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: dead, Packaging: "jar", SourcesJar: sources,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		stale.Coordinate: stale,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() { code = cc.Run("StaleTest", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0: %q", code, out)
	}
	if !strings.Contains(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21") {
		t.Fatalf("create did not warn about the stale provided jar: %q", out)
	}
	if !strings.Contains(out, dead) {
		t.Fatalf("the warning does not name the dead path %s: %q", dead, out)
	}
	proj := filepath.Join(dir, "StaleTest")
	for _, f := range []string{
		filepath.Join(proj, ".idea", "libraries", "provided-deps.xml"),
		filepath.Join(proj, ".classpath"),
		filepath.Join(proj, ".vscode", "settings.json"),
	} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(data), dead) {
			t.Errorf("dead path %s leaked into %s", dead, f)
		}
		if strings.Contains(string(data), sources) {
			t.Errorf("orphaned sources jar %s leaked into %s", sources, f)
		}
	}
}

// B8-04: `build --against missing.aix` must fail up front, with
// the same message the late snapshot used to produce.
func TestCycle8B_ValidateAgainstAix(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	// No --against: nothing to validate.
	if err := bc.validateAgainstAix(); err != nil {
		t.Fatalf("no --against: validateAgainstAix = %v, want nil", err)
	}

	// A missing explicit file fails with the snapshot's message.
	bc.againstAix = "missing.aix"
	err = bc.validateAgainstAix()
	if err == nil {
		t.Fatal("missing --against: validateAgainstAix = nil, want an error")
	}
	if !strings.Contains(err.Error(), `cannot read --against "missing.aix"`) {
		t.Fatalf("missing --against: error = %v, want it to name the --against path", err)
	}

	// An existing .aix with a readable components.json passes.
	aix := filepath.Join(dir, "prev.aix")
	f, err := os.Create(aix)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("com.example/files/components.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(`[{"name":"Prev","version":"1"}]`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	bc.againstAix = "prev.aix"
	if err := bc.validateAgainstAix(); err != nil {
		t.Fatalf("existing --against: validateAgainstAix = %v, want nil", err)
	}
}

// B8-05: `aixfy classes` on a jar-less .aix must warn that there
// are no code jars to list, and still exit 0.
func TestCycle8B_ClassesWarnsOnJarlessAix(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "mini.aix")
	f, err := os.Create(aix)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{
		"com.example.mini/files/components.json",
		"com.example.mini/files/component_build_infos.json",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(`[]`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var code int
	out, errOut := captureStdoutStderr(t, func() { code = runClassesCommand(aix, "") })
	if code != 0 {
		t.Fatalf("classes on a jar-less .aix exited %d, want 0 (stdout %q, stderr %q)", code, out, errOut)
	}
	if !strings.Contains(errOut, "WARNING: "+aix+" holds no .jar/.aar entries — no classes to list") {
		t.Fatalf("no jar-less warning in stderr %q", errOut)
	}
	if !strings.Contains(errOut, "0 classes in "+aix) {
		t.Fatalf("count line missing from stderr %q", errOut)
	}
}
