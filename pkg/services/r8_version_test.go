package services

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestR8CoordMatchesBundledJar guards the two places the R8 version
// lives: the bundled optimizers/r8/d8.jar and the R8Coord fallback
// coordinate (used when the bundled jar is absent, e.g. a CLI
// installed without it). If they drift, a fallback install silently
// shrinks with a different R8 than a bundled install — different
// output, different bugs. The test runs `R8 --version` on the real
// bundled jar and compares it with R8Coord's version. It skips when
// the bundled jar is absent or no JDK is available to run it.
func TestR8CoordMatchesBundledJar(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	jar := filepath.Join(repoRoot, "optimizers", "r8", "d8.jar")
	if _, err := os.Stat(jar); err != nil {
		t.Skipf("bundled d8.jar not present at %s", jar)
	}

	java := testJavaExe(t)

	out, err := exec.Command(java, "-cp", jar, "com.android.tools.r8.R8", "--version").Output()
	if err != nil {
		t.Fatalf("R8 --version on the bundled jar failed: %v", err)
	}
	ver := strings.TrimSpace(string(out))
	if !strings.HasPrefix(ver, "R8 ") {
		t.Fatalf("unexpected R8 --version output: %q", ver)
	}
	bundled := strings.Fields(strings.TrimPrefix(ver, "R8 "))[0]

	parts := strings.Split(R8Coord, ":")
	if len(parts) != 3 {
		t.Fatalf("R8Coord = %q, want group:artifact:version", R8Coord)
	}
	if bundled != parts[2] {
		t.Errorf("bundled R8 is %s but R8Coord is %s — update one of them", bundled, R8Coord)
	}
}

// testJavaExe returns a java executable for tests that must run a jar:
// JAVA_HOME/bin/java first, then `java` on PATH. Skips the test when
// neither exists.
func testJavaExe(t *testing.T) string {
	t.Helper()
	if home := os.Getenv("JAVA_HOME"); home != "" {
		exe := filepath.Join(home, "bin", "java")
		if _, err := os.Stat(exe); err == nil {
			return exe
		}
	}
	if exe, err := exec.LookPath("java"); err == nil {
		return exe
	}
	t.Skip("no JDK available (JAVA_HOME unset and no java on PATH)")
	return ""
}
