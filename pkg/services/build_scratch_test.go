package services

import (
	"path/filepath"
	"strings"
	"testing"
)

// The build-scratch redirect applies only inside the Android
// app with the project on shared (FUSE) storage and internal
// app storage to move to; everywhere else intermediates stay
// in .AIXFY/build. AIXFY_BUILD_SCRATCH=0/1 overrides both ways.
func TestBuildScratchDir(t *testing.T) {
	phone := &FileService{
		Cwd:          "/storage/emulated/0/AixfyProjects/Demo",
		AIXFYHomeDir: "/data/user/0/com.riaddeveloper.aixfy/files",
	}
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	t.Setenv("AIXFY_BUILD_SCRATCH", "")
	got := phone.buildScratchDir()
	if !strings.HasPrefix(got, "/data/user/0/com.riaddeveloper.aixfy/files/build-scratch/") ||
		!strings.HasSuffix(got, "/build") {
		t.Fatalf("phone scratch = %q, want under app files build-scratch", got)
	}
	// Same project, same scratch; another project, another dir.
	if again := phone.buildScratchDir(); again != got {
		t.Errorf("scratch not stable: %q vs %q", got, again)
	}
	other := &FileService{Cwd: "/storage/emulated/0/AixfyProjects/Other", AIXFYHomeDir: phone.AIXFYHomeDir}
	if other.buildScratchDir() == got {
		t.Error("two projects must not share a scratch dir")
	}
	// Opt-out wins even on the phone shape.
	t.Setenv("AIXFY_BUILD_SCRATCH", "0")
	if phone.buildScratchDir() != "" {
		t.Error("AIXFY_BUILD_SCRATCH=0 must disable the redirect")
	}
	// Desktop: no redirect without the app env...
	t.Setenv("AIXFY_BUILD_SCRATCH", "")
	t.Setenv("AIXFY_TERMUX_ENV", "")
	desk := &FileService{Cwd: "/home/user/Demo", AIXFYHomeDir: "/home/user/.aixfy"}
	if desk.buildScratchDir() != "" {
		t.Error("desktop project must not redirect")
	}
	// ...and no redirect for an internal-storage project.
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	internal := &FileService{Cwd: "/data/user/0/com.riaddeveloper.aixfy/files/Demo", AIXFYHomeDir: phone.AIXFYHomeDir}
	if internal.buildScratchDir() != "" {
		t.Error("internal-storage project must not redirect")
	}
	// Force works anywhere with an absolute home.
	t.Setenv("AIXFY_TERMUX_ENV", "")
	t.Setenv("AIXFY_BUILD_SCRATCH", "1")
	if forced := desk.buildScratchDir(); !strings.HasPrefix(forced, filepath.Join(desk.AIXFYHomeDir, "build-scratch")) {
		t.Errorf("forced scratch = %q, want under home build-scratch", forced)
	}
}

// Xtend gen output must stay project-local even when build
// scratch is redirected: XtendBatchCompiler requires source and
// output folders to share a common parent (2026-12-16 phone
// failure on shared storage).
func TestBuildGenXtendDirStaysProjectLocal(t *testing.T) {
	root := t.TempDir()
	phone := &FileService{
		Cwd:          filepath.Join(root, "Hkv"),
		AIXFYHomeDir: filepath.Join(root, "files"),
	}
	t.Setenv("AIXFY_BUILD_SCRATCH", "1")
	if phone.buildScratchDir() == "" {
		t.Fatal("expected scratch redirect when forced")
	}
	got := phone.BuildGenXtendDir()
	want := filepath.Join(phone.Cwd, ".AIXFY", "build", "gen", "xtend")
	if got != want {
		t.Errorf("BuildGenXtendDir = %q, want project-local %q", got, want)
	}
}
