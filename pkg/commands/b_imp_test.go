package commands

import (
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
