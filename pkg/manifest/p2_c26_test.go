package manifest

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// C-P2-26: Merge wrote the merged manifest via a CreateTemp file and
// renamed it without a chmod, so the output ended up 0600.
func TestP2C26_MergePreservesMode(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "AndroidManifest_main.xml")
	mainContent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-permission android:name="android.permission.INTERNET" />
    <application>
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	if err := os.WriteFile(mainPath, []byte(mainContent), 0644); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(dir, "AndroidManifest_out.xml")
	// Create-new case: a fresh merged manifest gets 0644, not 0600.
	if err := Merge(mainPath, nil, outputPath); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertions only run on
	// Unix. The content checks below run everywhere, so the test
	// still proves the merge landed on Windows.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(outputPath); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("new manifest mode = %v, want 0644", st.Mode())
		}
	}
	if data, err := os.ReadFile(outputPath); err != nil || !strings.Contains(string(data), "MainActivity") {
		t.Fatalf("merged manifest content = %q, err %v", data, err)
	}
	// Replace case: an existing output keeps its mode.
	if err := os.Chmod(outputPath, 0640); err != nil {
		t.Fatal(err)
	}
	if err := Merge(mainPath, nil, outputPath); err != nil {
		t.Fatalf("Merge (replace): %v", err)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(outputPath); err != nil || st.Mode().Perm() != 0640 {
			t.Fatalf("replaced manifest mode = %v, want 0640", st.Mode())
		}
	}
	if data, err := os.ReadFile(outputPath); err != nil || !strings.Contains(string(data), "MainActivity") {
		t.Fatalf("replaced manifest content = %q, err %v", data, err)
	}
}
