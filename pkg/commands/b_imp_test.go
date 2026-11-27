package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// B-IMP-3: a test run must start with an empty test-reports dir —
// stale reports from an earlier run (a deleted/renamed test's XML)
// used to stay in place and look like current results.
func TestCleanTestReportsDirRemovesStaleReports(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	reportsDir := filepath.Join(fs.BuildDir(), "test-reports")
	if err := os.MkdirAll(filepath.Join(reportsDir, "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TEST-StaleOld.xml", "nested/TEST-AlsoStale.xml"} {
		if err := os.WriteFile(filepath.Join(reportsDir, name), []byte("<stale/>"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if got := tc.cleanTestReportsDir(); got != reportsDir {
		t.Fatalf("cleanTestReportsDir = %q, want %q", got, reportsDir)
	}
	entries, err := os.ReadDir(reportsDir)
	if err != nil {
		t.Fatalf("test-reports dir missing after clean: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("test-reports dir still holds %d entries after clean, want empty", len(entries))
	}
}

func writeVSCodeSettings(t *testing.T, projectDir string, settings map[string]any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(projectDir, ".vscode"), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, ".vscode", "settings.json"), data, 0644); err != nil {
		t.Fatal(err)
	}
}

func readRuntimes(t *testing.T, projectDir string) []any {
	t.Helper()
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	runtimes, _ := settings["java.configuration.runtimes"].([]any)
	return runtimes
}

func runtimeNames(t *testing.T, runtimes []any) []string {
	t.Helper()
	var names []string
	for _, e := range runtimes {
		entry, ok := e.(map[string]any)
		if !ok {
			t.Fatalf("runtime entry is not an object: %v", e)
		}
		name, _ := entry["name"].(string)
		names = append(names, name)
	}
	return names
}

// B-IMP-4: with no JDK configured, updateVSCodeSettings used to
// delete the whole java.configuration.runtimes list — including
// runtimes the user added by hand. Now only stale entries aixfy
// itself manages are dropped; the user's entries (live or stale,
// custom-named) and live aixfy-shaped entries all survive.
func TestUpdateVSCodeSettingsEmptyJDKKeepsUserRuntimes(t *testing.T) {
	projectDir := t.TempDir()
	liveJDK := filepath.Join(t.TempDir(), "jdk-17")
	if err := os.MkdirAll(liveJDK, 0755); err != nil {
		t.Fatal(err)
	}
	otherLive := filepath.Join(t.TempDir(), "my-jdk-21")
	if err := os.MkdirAll(otherLive, 0755); err != nil {
		t.Fatal(err)
	}
	writeVSCodeSettings(t, projectDir, map[string]any{
		"java.configuration.runtimes": []any{
			map[string]any{"name": "My JDK 21", "path": filepath.ToSlash(otherLive), "default": false},
			map[string]any{"name": "Old JDK", "path": "/nonexistent/old-jdk", "default": false},
			map[string]any{"name": "JavaSE-17", "path": "/nonexistent/jdk-17", "default": true},
			map[string]any{"name": "JavaSE-17", "path": filepath.ToSlash(liveJDK), "default": true},
		},
	})
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	runtimes := readRuntimes(t, projectDir)
	if len(runtimes) != 3 {
		t.Fatalf("runtimes = %v, want 3 entries (only the stale aixfy one dropped)", runtimeNames(t, runtimes))
	}
	names := runtimeNames(t, runtimes)
	for _, want := range []string{"My JDK 21", "Old JDK", "JavaSE-17"} {
		found := false
		for _, n := range names {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("runtime %q missing after empty-JDK merge: %v", want, names)
		}
	}
}

// B-IMP-4: with a JDK configured, the old code replaced the whole
// runtimes list with aixfy's single entry. Now the user's entries
// survive, the stale aixfy entry is dropped, and the entry for the
// configured JDK is refreshed in place (no duplicate).
func TestUpdateVSCodeSettingsJDKMergesRuntimes(t *testing.T) {
	projectDir := t.TempDir()
	jdkHome := filepath.Join(t.TempDir(), "jdk-17")
	if err := os.MkdirAll(jdkHome, 0755); err != nil {
		t.Fatal(err)
	}
	otherLive := filepath.Join(t.TempDir(), "my-jdk-21")
	if err := os.MkdirAll(otherLive, 0755); err != nil {
		t.Fatal(err)
	}
	writeVSCodeSettings(t, projectDir, map[string]any{
		"java.configuration.runtimes": []any{
			map[string]any{"name": "My JDK 21", "path": filepath.ToSlash(otherLive), "default": true},
			map[string]any{"name": "JavaSE-17", "path": "/nonexistent/jdk-17", "default": true},
			map[string]any{"name": "JavaSE-17", "path": filepath.ToSlash(jdkHome), "default": true},
		},
	})
	if err := updateVSCodeSettings(projectDir, nil, nil, jdkHome); err != nil {
		t.Fatal(err)
	}
	runtimes := readRuntimes(t, projectDir)
	if len(runtimes) != 2 {
		t.Fatalf("runtimes = %v, want 2 entries (user + fresh aixfy)", runtimeNames(t, runtimes))
	}
	var userKept, fresh int
	for _, e := range runtimes {
		entry := e.(map[string]any)
		if entry["name"] == "My JDK 21" {
			userKept++
			if entry["default"] != true {
				t.Fatalf("user runtime lost its default flag: %v", entry)
			}
		}
		if entry["path"] == filepath.ToSlash(jdkHome) {
			fresh++
			if entry["name"] != "JavaSE-17" || entry["default"] != true {
				t.Fatalf("fresh aixfy runtime = %v, want JavaSE-17/default", entry)
			}
		}
	}
	if userKept != 1 || fresh != 1 {
		t.Fatalf("userKept = %d, fresh = %d, want 1 each", userKept, fresh)
	}
}
