package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// C7 (audit 2026-11-23): devDepsNeedSync checked the processor jar,
// the desugar jar and (for Kotlin projects) the compiler/kapt/runtime
// jars — but nothing Xtend. After any event that loses the Xtend
// toolchain from the build-libs box, a Kotlin build re-synced itself
// while an Xtend build failed later with "Xtend compiler not found …
// run aixfy sync first". The Xtend check mirrors the Kotlin one.

func setupC7(t *testing.T, xtend bool, seedXtend bool) (*BuildCommand, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// Scope the shared dev boxes to a temp home so the test never
	// touches the real ~/.aixfy cache.
	fs.AIXFYHomeDir = t.TempDir()
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// Satisfy the processor/desugar checks that run first.
	seed := map[string]resolver.Artifact{
		services.AIXFYApCoord: {Coordinate: services.AIXFYApCoord, Scope: resolver.ScopeCompile, ArtifactFile: "/nonexistent/processor.jar", Packaging: "jar"},
		services.DesugarCoord: {Coordinate: services.DesugarCoord, Scope: resolver.ScopeCompile, ArtifactFile: "/nonexistent/desugar.jar", Packaging: "jar"},
	}
	if seedXtend {
		seed[services.XtendCoreCoord] = resolver.Artifact{Coordinate: services.XtendCoreCoord, Scope: resolver.ScopeCompile, ArtifactFile: "/nonexistent/xtend-core.jar", Packaging: "jar"}
	}
	if err := lib.BuildLibsBox.PutAll(seed); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Xtend = xtend
	return &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}, cfg
}

func TestDevDepsNeedSyncXtendMissing(t *testing.T) {
	bc, cfg := setupC7(t, true, false)
	if !bc.devDepsNeedSync(cfg) {
		t.Fatal("an Xtend project with no Xtend toolchain in the box must need a sync")
	}
}

func TestDevDepsNeedSyncXtendPresent(t *testing.T) {
	bc, cfg := setupC7(t, true, true)
	if bc.devDepsNeedSync(cfg) {
		t.Fatal("an Xtend project with the toolchain present must not need a sync")
	}
}

func TestDevDepsNeedSyncNoXtendNoCheck(t *testing.T) {
	bc, cfg := setupC7(t, false, false)
	if bc.devDepsNeedSync(cfg) {
		t.Fatal("a non-Xtend project must not need a sync just because the Xtend toolchain is absent")
	}
}

// Phase 1 (AixfyXtend): the bundled driver jar counts as the
// toolchain — an Xtend project with it present must not need a
// sync even when the build-libs box is empty.
func TestDevDepsNeedSyncXtendBundledJar(t *testing.T) {
	dir := t.TempDir()
	jarDir := filepath.Join(dir, "compilers", "xtend-compiler")
	if err := os.MkdirAll(jarDir, 0755); err != nil {
		t.Fatalf("mkdir compilers/xtend-compiler: %v", err)
	}
	if err := os.WriteFile(filepath.Join(jarDir, "aixfy-xtend-compiler-2.38.0.jar"), []byte("fake"), 0644); err != nil {
		t.Fatalf("write fake driver jar: %v", err)
	}
	if err := os.WriteFile(filepath.Join(jarDir, services.XtendEngineJarName), []byte("fake engine"), 0644); err != nil {
		t.Fatalf("write fake engine jar: %v", err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// Scope the shared dev boxes to a temp home so the test never
	// touches the real ~/.aixfy cache.
	fs.AIXFYHomeDir = t.TempDir()
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// Satisfy the processor/desugar checks that run first; the
	// Xtend box entry is deliberately absent.
	seed := map[string]resolver.Artifact{
		services.AIXFYApCoord: {Coordinate: services.AIXFYApCoord, Scope: resolver.ScopeCompile, ArtifactFile: "/nonexistent/processor.jar", Packaging: "jar"},
		services.DesugarCoord: {Coordinate: services.DesugarCoord, Scope: resolver.ScopeCompile, ArtifactFile: "/nonexistent/desugar.jar", Packaging: "jar"},
	}
	if err := lib.BuildLibsBox.PutAll(seed); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Xtend = true
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	if bc.devDepsNeedSync(cfg) {
		t.Fatal("an Xtend project with the bundled AixfyXtend jar must not need a sync just because the box is empty")
	}
}
