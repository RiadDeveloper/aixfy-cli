package services

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// --yml support: ConfigFile returns the override file when one is set
// (SetConfigFile), and the default aixfy.yml / aixfy.yaml / AIXFY.yml /
// AIXFY.yaml search otherwise. These tests pin both halves.

func TestConfigFileDefaultSearch(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	// No config file at all: the default name, so LoadConfig fails
	// on a missing aixfy.yml (and says so) instead of an empty path.
	if got := fs.ConfigFile(); got != filepath.Join(dir, "aixfy.yml") {
		t.Errorf("ConfigFile() with no config = %q, want %q", got, filepath.Join(dir, "aixfy.yml"))
	}

	// Only AIXFY.yml on disk: it is returned as-is.
	if err := os.WriteFile(filepath.Join(dir, "AIXFY.yml"), []byte("version: 1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := fs.ConfigFile(); got != filepath.Join(dir, "AIXFY.yml") {
		t.Errorf("ConfigFile() with only AIXFY.yml = %q, want %q", got, filepath.Join(dir, "AIXFY.yml"))
	}

	// First candidate wins: aixfy.yml beats AIXFY.yml — but only
	// where the two names are two files. On a case-insensitive
	// filesystem (Windows, macOS) the second write lands in the
	// same file the first write created, so there is still one
	// file and its on-disk name is the first-created one
	// (AIXFY.yml); ConfigFile correctly returns that name, and
	// opening it reads the config either way.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: 1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if got := fs.ConfigFile(); got != filepath.Join(dir, "AIXFY.yml") {
			t.Errorf("ConfigFile() with both spellings on a case-insensitive FS = %q, want the single on-disk file AIXFY.yml", got)
		}
	} else if got := fs.ConfigFile(); got != filepath.Join(dir, "aixfy.yml") {
		t.Errorf("ConfigFile() with both = %q, want aixfy.yml", got)
	}
}

func TestConfigFileOverride(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: 1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	alt := filepath.Join(dir, "alt.yml")
	if err := os.WriteFile(alt, []byte("version: 2.0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// A relative override resolves against the project directory.
	fs.SetConfigFile("alt.yml")
	if got := fs.ConfigFile(); got != alt {
		t.Errorf("ConfigFile() after SetConfigFile(\"alt.yml\") = %q, want %q", got, alt)
	}

	// An absolute override is used as-is.
	fs.SetConfigFile(alt)
	if got := fs.ConfigFile(); got != alt {
		t.Errorf("ConfigFile() after SetConfigFile(absolute) = %q, want %q", got, alt)
	}

	// A missing override file is still returned — the caller (or
	// LoadConfig) fails loudly on it, naming the path, instead of
	// silently falling back to the default config.
	fs.SetConfigFile("nope.yml")
	if got := fs.ConfigFile(); got != filepath.Join(dir, "nope.yml") {
		t.Errorf("ConfigFile() after SetConfigFile(\"nope.yml\") = %q, want %q", got, filepath.Join(dir, "nope.yml"))
	}

	// Clearing the override restores the default search.
	fs.SetConfigFile("")
	if got := fs.ConfigFile(); got != filepath.Join(dir, "aixfy.yml") {
		t.Errorf("ConfigFile() after SetConfigFile(\"\") = %q, want the default aixfy.yml", got)
	}
}
