package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression (AdMob simulation, 2026-12-17): with a bad inherited
// TMPDIR the build's package phase died in os.MkdirTemp("") even
// though every child spawn was sanitised. The CLI now sanitises
// its own environment at startup.
func TestSanitizeProcessTmpEnv(t *testing.T) {
	home := t.TempDir()
	blocker := filepath.Join(home, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	t.Setenv("AIXFY_HOME", home)
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", filepath.Join(blocker, "usr", "tmp"))
	sanitizeProcessTmpEnv()
	want := filepath.Join(home, "temp")
	if got := os.Getenv("TMPDIR"); got != want {
		t.Fatalf("TMPDIR = %q, want app-owned %q", got, want)
	}
	dir, err := os.MkdirTemp("", "aixfy-aix-so-*")
	if err != nil {
		t.Fatalf("MkdirTemp after sanitise: %v", err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != want {
		t.Fatalf("MkdirTemp dir = %q, want under %q", dir, want)
	}
}
