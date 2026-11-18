package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// TestRestoreJetified: on a failed jetify run, every file this run
// already rewrote is restored from its backup.
func TestRestoreJetified(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "lib.jar")
	backup := filepath.Join(dir, "lib.jar.bak")
	if err := os.WriteFile(backup, []byte("original-bytes"), 0644); err != nil {
		t.Fatalf("write backup: %v", err)
	}
	if err := os.WriteFile(orig, []byte("jetified-bytes"), 0644); err != nil {
		t.Fatalf("write jetified: %v", err)
	}
	j := &JetifyCommand{}
	j.restoreJetified([]jetifiedEntry{
		{Path: orig, BackedUp: true, BackupPath: backup},
		{Path: filepath.Join(dir, "local.jar"), BackedUp: false},
	})
	data, err := os.ReadFile(orig)
	if err != nil {
		t.Fatalf("read restored: %v", err)
	}
	if string(data) != "original-bytes" {
		t.Fatalf("restoreJetified left %q, want original bytes", data)
	}
}
