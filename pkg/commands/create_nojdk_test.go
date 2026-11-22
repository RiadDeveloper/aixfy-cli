package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// create without a JDK (F7): on a machine with no JDK,
// updateKotlinWorkspace fails ("no JDK found — workspace.json
// needs a JDK"), but the project itself is fully scaffolded, so
// `aixfy create` must return 0 with the warnings banner — not
// exit 1. JAVA_HOME is pointed at a directory that is not a JDK,
// which makes JavaHomeDir fail before any PATH lookup, so the
// test is deterministic whatever JDK the test machine has.
func TestCreateReturnsZeroWithoutJDK(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAVA_HOME", filepath.Join(dir, "no-jdk-here"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	if code := cc.Run("NoJdkExt", "com.example", "Test", "java", 4, false, false); code != 0 {
		t.Fatalf("create without a JDK returned %d, want 0 (project files landed; only optional editor files failed)", code)
	}
	proj := filepath.Join(dir, "NoJdkExt")
	if _, err := os.Stat(filepath.Join(proj, "aixfy.yml")); err != nil {
		t.Fatalf("project aixfy.yml missing after create: %v", err)
	}
	if _, err := os.Stat(filepath.Join(proj, "src", "com", "example", "nojdkext", "NoJdkExt.java")); err != nil {
		t.Fatalf("project source missing after create: %v", err)
	}
	// Prove the JDK-less path was actually exercised: workspace.json
	// is the file that needs a JDK, so it must be absent.
	if _, err := os.Stat(filepath.Join(proj, "workspace.json")); err == nil {
		t.Fatalf("workspace.json was written even though no JDK exists — the JDK-less path was not exercised")
	}
}
