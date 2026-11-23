package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// C4 (audit 2026-11-23): deps/*.jar/.aar enters the build ONLY when
// aixfy.yml names it — auto-include is NOT safe (a stale jar would
// resurrect, two versions cannot be disambiguated, a filename cannot
// say which scope the file belongs to). The gap was the silence:
// unlisted files were ignored with no word, and listed-but-missing
// files surfaced only later as a javac/zip error.

func setupC4Project(t *testing.T, files []string) *services.FileService {
	t.Helper()
	dir := t.TempDir()
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		p := filepath.Join(depsDir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return fs
}

func TestCheckLocalDepsWarnsUnlisted(t *testing.T) {
	fs := setupC4Project(t, []string{"listed.jar", "stray.jar", "sub/nested.aar", "notes.txt"})
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"listed.jar"}
	var warnings []string
	if err := checkLocalDeps(fs, cfg, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("expected one warning, got %v", warnings)
	}
	for _, want := range []string{"stray.jar", "sub/nested.aar"} {
		if !strings.Contains(warnings[0], want) {
			t.Errorf("warning must name unlisted %s, got %q", want, warnings[0])
		}
	}
	for _, notWant := range []string{"listed.jar", "notes.txt"} {
		if strings.Contains(warnings[0], notWant) {
			t.Errorf("warning must not name %s, got %q", notWant, warnings[0])
		}
	}
}

func TestCheckLocalDepsFailsListedMissing(t *testing.T) {
	fs := setupC4Project(t, []string{"present.jar"})
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"present.jar", "gone.jar"}
	cfg.SharedDeps = []string{"alsogone.aar"}
	err := checkLocalDeps(fs, cfg, nil)
	if err == nil {
		t.Fatal("expected an error for listed-but-missing files")
	}
	for _, want := range []string{"gone.jar", "alsogone.aar"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error must name missing %s, got %v", want, err)
		}
	}
}

func TestCheckLocalDepsListedInSubdirOk(t *testing.T) {
	fs := setupC4Project(t, []string{"sub/foo.aar"})
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"sub/foo.aar"}
	var warnings []string
	if err := checkLocalDeps(fs, cfg, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("expected no warning, got %v", warnings)
	}
}

func TestCheckLocalDepsNoDepsDirOk(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	cfg := config.NewDefaultConfig()
	if err := checkLocalDeps(fs, cfg, func(string) { t.Error("unexpected warning with no deps/ dir") }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCheckLocalDepsOverrideCountsAsListed(t *testing.T) {
	fs := setupC4Project(t, []string{"repl.jar"})
	cfg := config.NewDefaultConfig()
	cfg.Override = []string{"repl.jar"}
	var warnings []string
	if err := checkLocalDeps(fs, cfg, func(msg string) { warnings = append(warnings, msg) }); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("an override-listed file must not warn, got %v", warnings)
	}
}
