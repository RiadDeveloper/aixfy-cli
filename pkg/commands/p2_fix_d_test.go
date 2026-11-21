package commands

import (
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// P2 T3 (migrate): getProvidedDeps silently skipped any provided
// artifact whose ClassesJar() failed — the editor files quietly
// omitted that library behind a "MIGRATED SUCCESSFULLY!" banner.
// A cached provided artifact with an unexpected packaging (e.g. a
// pom) must produce a warning naming the coordinate.
func TestP2_D_GetProvidedDepsWarnsOnClassesJarError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	cwd := t.TempDir()

	// Seed the provided-deps cache box BEFORE opening the
	// LibService (its box loads from disk at open time).
	cacheDir := filepath.Join(home, "cache")
	box, err := resolver.OpenCacheBox(cacheDir, utils.ProvidedDepsBoxName)
	if err != nil {
		t.Fatal(err)
	}
	bad := resolver.Artifact{
		Coordinate:   "com.example:weird:1.0",
		Scope:        resolver.ScopeProvided,
		ArtifactFile: filepath.Join(home, "weird.pom"),
		Packaging:    "pom",
	}
	if err := box.Put(bad.Coordinate, bad); err != nil {
		t.Fatal(err)
	}

	lgr := services.NewLogger()
	fs, err := services.NewFileService(cwd, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	m := &MigrateCommand{fs: fs, lgr: lgr, lib: lib}

	var jars, sources []string
	out := captureStdout(t, func() {
		jars, sources = m.getProvidedDeps()
	})
	if len(jars) != 0 || len(sources) != 0 {
		t.Fatalf("getProvidedDeps = (%v, %v), want no jars/sources for the unresolvable artifact", jars, sources)
	}
	if !strings.Contains(out, "com.example:weird:1.0") {
		t.Errorf("getProvidedDeps printed no warning naming the skipped artifact; output was:\n%s", out)
	}
}

// P2 T3 (migrate): the success banner computed the directory with
// `relDir, _ := filepath.Rel(...)` — cross-volume (different
// Windows drives) Rel fails and the banner printed an empty
// directory. relOrAbs falls back to the absolute path.
func TestP2_D_RelOrAbsFallsBackOnError(t *testing.T) {
	// On Linux filepath.Rel fails when one path is absolute and
	// the other is relative — the same error class as a
	// cross-volume Rel on Windows.
	if got := relOrAbs("/tmp/somewhere", "relative/path"); got != "relative/path" {
		t.Errorf("relOrAbs(abs, rel) = %q, want the path itself as fallback", got)
	}
	if got := relOrAbs("/tmp/a", "/tmp/a/b"); got != "b" {
		t.Errorf("relOrAbs = %q, want b", got)
	}
	if got := relOrAbs("/tmp/a", "/tmp/a"); got != "." {
		t.Errorf("relOrAbs = %q, want .", got)
	}
}
