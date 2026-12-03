package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// makeFakeJDKDir builds a fake JDK/JRE dir: bin/<exe> files with the
// names JavaHomeDir actually stats (java.exe/javac.exe on Windows).
func makeFakeJDKDir(t *testing.T, dir, name string, exes ...string) string {
	t.Helper()
	jdk := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, exe := range exes {
		if runtime.GOOS == "windows" {
			exe += ".exe"
		}
		if err := os.WriteFile(filepath.Join(jdk, "bin", exe), []byte(""), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return jdk
}

// create without a JDK (F7): on a machine with no JDK,
// updateKotlinWorkspace fails, but the project itself is fully
// scaffolded, so `aixfy create` must return 0 with the warnings
// banner — not exit 1. "No JDK" means nowhere: JAVA_HOME points
// at a directory that is not a JDK AND PATH carries no java —
// create now falls back to the JDK on PATH when JAVA_HOME is
// invalid, so an invalid JAVA_HOME alone no longer exercises
// the JDK-less path.
func TestCreateReturnsZeroWithoutJDK(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("JAVA_HOME", filepath.Join(dir, "no-jdk-here"))
	emptyBin := filepath.Join(dir, "empty-bin")
	if err := os.MkdirAll(emptyBin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", emptyBin)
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

// create with a JRE JAVA_HOME and a real JDK on PATH (scripted-pty
// warning, 2026-12-03): the old code warned "no JDK found" and
// skipped workspace.json even though a JDK was right there on
// PATH. Now create falls back to the PATH JDK: workspace.json is
// written and names it, with no misleading warning.
func TestCreateFallsBackToPATHJDKOnJREJavaHome(t *testing.T) {
	dir := t.TempDir()
	jre := makeFakeJDKDir(t, dir, "jre", "java")
	pathJDK := makeFakeJDKDir(t, dir, "path-jdk", "java", "javac")
	t.Setenv("JAVA_HOME", jre)
	t.Setenv("PATH", filepath.Join(pathJDK, "bin"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	if code := cc.Run("PathJdkExt", "com.example", "Test", "java", 4, false, false); code != 0 {
		t.Fatalf("create with a JRE JAVA_HOME and a JDK on PATH returned %d, want 0", code)
	}
	proj := filepath.Join(dir, "PathJdkExt")
	ws, err := os.ReadFile(filepath.Join(proj, "workspace.json"))
	if err != nil {
		t.Fatalf("workspace.json was not written even though a JDK is on PATH: %v", err)
	}
	// workspace.json names the JDK the way production resolved it:
	// jdkHomeFromPATH runs filepath.EvalSymlinks, which expands
	// 8.3 short names on Windows — so the file carries the long
	// form (C:\Users\runneradmin\...) while the test's path is the
	// short form (C:\Users\RUNNER~1\...) from t.TempDir(). Compare
	// folded (long-path expansion + case-fold, like
	// normalizePathForCompare) on both sides. (CI run 47005857142.)
	if !strings.Contains(strings.ToLower(string(ws)), filepath.ToSlash(normalizePathForCompare(pathJDK))) {
		t.Errorf("workspace.json does not name the PATH JDK %s:\n%s", pathJDK, ws)
	}
}
