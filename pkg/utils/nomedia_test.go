package utils

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureNoMedia(t *testing.T) {
	dir := t.TempDir()
	EnsureNoMedia(dir)
	fi, err := os.Stat(filepath.Join(dir, ".nomedia"))
	if err != nil || fi.Size() != 0 {
		t.Fatalf(".nomedia must exist and be empty, stat=%v err=%v", fi, err)
	}

	// An existing .nomedia is left exactly as it is.
	if err := os.WriteFile(filepath.Join(dir, ".nomedia"), []byte("mine"), 0644); err != nil {
		t.Fatal(err)
	}
	EnsureNoMedia(dir)
	data, err := os.ReadFile(filepath.Join(dir, ".nomedia"))
	if err != nil || string(data) != "mine" {
		t.Fatalf("existing .nomedia must not be touched, got %q err=%v", data, err)
	}

	// A missing dir stays missing, and empty input is a no-op.
	missing := filepath.Join(dir, "nope")
	EnsureNoMedia(missing)
	EnsureNoMedia("")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing dir must not be created, stat err=%v", err)
	}
}
