package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// A3-L4: the stdlib-collapse warning (F6) must print once per build,
// not once per step that recomputes the collapse. A build with a
// stdlib skew — closure ships 1.9.25, provided box carries 2.4.21 —
// used to warn once from compile(), once from the shrinker step and
// once more from D8 (buildCompileClasspath + providedLibraryJars in
// execR8/execProGuard + execD8), three identical warnings with the
// same versions. This drives that exact production sequence over a
// seeded skew and counts the warning.
func TestStdlibCollapseWarnsOncePerBuild(t *testing.T) {
	// B8-03: the seeded fake artifacts used to be PutAll'd into
	// the shared per-user box (~/.config/aixfy/cache), so a later
	// `create` wrote the deleted test temp-dir paths into fresh
	// projects' editor files. Isolate AIXFY_HOME per test.
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// The OneSignal shape: the closure ships stdlib 1.9.25 (a
	// dependency root in the extension box) while the provided box
	// carries 2.4.21 (synced by a Kotlin project, stored with scope
	// "compile" by the dev sync). The two versions must live in
	// different boxes: two versions of one library in the same box
	// collapse to the highest before the collapse ever sees them.
	closure := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:1.9.25", Scope: resolver.ScopeCompile,
		ArtifactFile: filepath.Join(dir, "kotlin-stdlib-1.9.25.jar"), Packaging: "jar",
	}
	provided := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeCompile,
		ArtifactFile: filepath.Join(dir, "kotlin-stdlib-2.4.21.jar"), Packaging: "jar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		closure.Coordinate: closure,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		provided.Coordinate: provided,
	}); err != nil {
		t.Fatalf("PutAll provided box: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "maven"
	cfg.Dependencies = []string{"org.jetbrains.kotlin:kotlin-stdlib:1.9.25"}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	out := captureStdout(t, func() {
		if _, err := bc.buildCompileClasspath(cfg); err != nil {
			t.Fatalf("buildCompileClasspath: %v", err)
		}
		if _, err := bc.providedLibraryJars(cfg, "R8"); err != nil {
			t.Fatalf("providedLibraryJars (R8): %v", err)
		}
		if _, err := bc.providedLibraryJars(cfg, "D8"); err != nil {
			t.Fatalf("providedLibraryJars (D8): %v", err)
		}
	})
	if n := strings.Count(out, "dropping provided kotlin-stdlib"); n != 1 {
		t.Fatalf("want the collapse warning exactly once per build, got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, "1.9.25") || !strings.Contains(out, "2.4.21") {
		t.Fatalf("the one warning must name both versions in:\n%s", out)
	}
}

// warnOnce itself: the same text twice logs once, a different text
// still logs.
func TestWarnOnceDedupsByText(t *testing.T) {
	bc := newTestBuildCommand()
	out := captureStdout(t, func() {
		bc.warnOnce("same warning")
		bc.warnOnce("same warning")
		bc.warnOnce("another warning")
	})
	if n := strings.Count(out, "same warning"); n != 1 {
		t.Fatalf("want the repeated warning once, got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, "another warning") {
		t.Fatalf("a different warning must still print in:\n%s", out)
	}
}

// The sync side has the same dedup shape (DepsCommand.warnOnce,
// IdeCommand.warnOnce): the editor-lists collapse and the
// refreshIDEFiles collapse are the same fact in one sync.
func TestDepsAndIdeWarnOnceDedupsByText(t *testing.T) {
	lgr := services.NewLogger()
	dc := NewDepsCommand(nil, lgr, nil)
	ic := NewIdeCommand(nil, lgr, nil)
	out := captureStdout(t, func() {
		dc.warnOnce("same warning")
		dc.warnOnce("same warning")
		ic.warnOnce("same warning")
		ic.warnOnce("same warning")
		ic.warnOnce("another warning")
	})
	if n := strings.Count(out, "same warning"); n != 1 {
		// The shared logger dedups identical warnings across
		// commands too (2026-12-17): one fact, one line.
		t.Fatalf("want the identical warning once in total, got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, "another warning") {
		t.Fatalf("a different warning must still print in:\n%s", out)
	}
}

// A3-L4, sync phase: the same skew used to warn twice inside the
// auto-sync alone — once from the editor-lists collapse
// (deps.go) and once from refreshIDEFiles — and once more from
// the compile classpath, three identical warnings per build even
// after the build steps were deduped. This drives the whole
// production sequence over the seeded skew — sync editor-lists
// collapse, sync refreshIDEFiles, compile classpath, shrinker
// (R8), D8 — with the sync's DepsCommand sharing the build's
// dedup set exactly as build.go wires it, and counts the warning.
func TestStdlibCollapseWarnsOnceAcrossSyncAndBuild(t *testing.T) {
	// B8-03: isolate AIXFY_HOME — see TestStdlibCollapseWarnsOncePerBuild.
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	closure := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:1.9.25", Scope: resolver.ScopeCompile,
		ArtifactFile: filepath.Join(dir, "kotlin-stdlib-1.9.25.jar"), Packaging: "jar",
	}
	provided := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeCompile,
		ArtifactFile: filepath.Join(dir, "kotlin-stdlib-2.4.21.jar"), Packaging: "jar",
	}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		closure.Coordinate: closure,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		provided.Coordinate: provided,
	}); err != nil {
		t.Fatalf("PutAll provided box: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "maven"
	cfg.Dependencies = []string{"org.jetbrains.kotlin:kotlin-stdlib:1.9.25"}
	lgr := services.NewLogger()
	bc := &BuildCommand{fs: fs, lib: lib, lgr: lgr}
	dc := NewDepsCommand(fs, lgr, lib)
	// The build.go wiring: the sync's DepsCommand shares the
	// build's dedup set, so the sync and build phases warn once
	// between them.
	if bc.warnedMessages == nil {
		bc.warnedMessages = make(map[string]bool)
	}
	dc.warned = bc.warnedMessages
	out := captureStdout(t, func() {
		collapseProvidedStdlib(lib, cfg, []resolver.Artifact{provided}, dc.warnOnce)
		if err := refreshIDEFiles(fs, lib, cfg, dc.warnOnce); err != nil {
			t.Fatalf("refreshIDEFiles: %v", err)
		}
		if _, err := bc.buildCompileClasspath(cfg); err != nil {
			t.Fatalf("buildCompileClasspath: %v", err)
		}
		if _, err := bc.providedLibraryJars(cfg, "R8"); err != nil {
			t.Fatalf("providedLibraryJars (R8): %v", err)
		}
		if _, err := bc.providedLibraryJars(cfg, "D8"); err != nil {
			t.Fatalf("providedLibraryJars (D8): %v", err)
		}
	})
	if n := strings.Count(out, "dropping provided kotlin-stdlib"); n != 1 {
		t.Fatalf("want the collapse warning exactly once across sync + build, got %d in:\n%s", n, out)
	}
}
