package buildstate

import (
	"os"
	"path/filepath"
	"testing"
)

// C-P2-26: WriteLastBuild wrote via a CreateTemp file and renamed it
// without a chmod, so last-build.json ended up 0600.
func TestP2C26_WriteLastBuildPreservesMode(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	path := filepath.Join(fs.BuildDir(), "last-build.json")
	if err := os.MkdirAll(fs.BuildDir(), 0755); err != nil {
		t.Fatal(err)
	}
	// Replace case: an existing state file keeps its mode.
	if err := os.WriteFile(path, []byte(`{"version":"1.0"}`), 0640); err != nil {
		t.Fatal(err)
	}
	if err := WriteLastBuild(fs, LastBuild{Version: "1.0", Fingerprint: "abc"}); err != nil {
		t.Fatalf("WriteLastBuild: %v", err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0640 {
		t.Fatalf("replaced state mode = %v, want 0640", st.Mode())
	}
	// Create-new case: a fresh state file gets 0644, not 0600.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := WriteLastBuild(fs, LastBuild{Version: "1.0", Fingerprint: "abc"}); err != nil {
		t.Fatalf("WriteLastBuild (new): %v", err)
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0644 {
		t.Fatalf("new state mode = %v, want 0644", st.Mode())
	}
}
