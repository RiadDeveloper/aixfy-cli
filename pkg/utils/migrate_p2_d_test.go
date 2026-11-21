package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2 T3 (migrate): ScaffoldConfigs writes an Eclipse .classpath
// whose output entry points at ".AIXFY/bin", but the build compiles
// classes to .AIXFY/build/classes (BuildClassesDir) — the same wrong
// path worker C fixed in create/ide (406c204). Editor-compiled
// classes went to a directory the build never reads.
func TestP2_D_MigrateClasspathOutputPath(t *testing.T) {
	projectDir := t.TempDir()
	if err := ScaffoldConfigs(projectDir, "MyExt", []string{"me"}, "1.0", 7, false,
		nil, nil, nil, nil, nil, nil, nil, nil, ""); err != nil {
		t.Fatalf("ScaffoldConfigs: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(projectDir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `<classpathentry kind="output" path=".AIXFY/build/classes"/>`) {
		t.Errorf(".classpath output entry is not .AIXFY/build/classes:\n%s", out)
	}
	if strings.Contains(string(out), `.AIXFY/bin`) {
		t.Errorf(".classpath still points at the stale .AIXFY/bin output path:\n%s", out)
	}
}
