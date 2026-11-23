package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2 T1 1c: an explicit migrate target always wins over a
// fast.yml/rush.yml sitting in the current directory.
func TestPickMigrateTargetExplicitArgBeatsCwd(t *testing.T) {
	cwd := t.TempDir()
	writeTestFile(t, cwd, "fast.yml", "name: cwdproj\n")
	argDir := filepath.Join(cwd, "argdir")
	if err := os.MkdirAll(argDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, argDir, "rush.yml", "name: argproj\n")

	got := pickMigrateTarget(cwd, []string{argDir})
	if got.kind != "rush" || got.path != argDir {
		t.Fatalf("pickMigrateTarget(cwd with fast.yml, [argdir with rush.yml]) = %+v, want rush/argdir", got)
	}
}

// The file form: an explicit fast.yml/rush.yml path wins over cwd too.
func TestPickMigrateTargetFileFormBeatsCwd(t *testing.T) {
	cwd := t.TempDir()
	writeTestFile(t, cwd, "rush.yml", "name: cwdproj\n")
	other := t.TempDir()
	writeTestFile(t, other, "fast.yml", "name: otherproj\n")

	got := pickMigrateTarget(cwd, []string{filepath.Join(other, "fast.yml")})
	if got.kind != "fast" || got.path != filepath.Join(other, "fast.yml") {
		t.Fatalf("pickMigrateTarget = %+v, want fast/<other>/fast.yml", got)
	}
}

// No args: the cwd auto-detection still works, fast.yml first.
func TestPickMigrateTargetCwdAutoDetect(t *testing.T) {
	cwd := t.TempDir()
	writeTestFile(t, cwd, "fast.yml", "name: cwdproj\n")
	got := pickMigrateTarget(cwd, nil)
	if got.kind != "fast" || got.path != cwd {
		t.Fatalf("pickMigrateTarget(cwd with fast.yml, no args) = %+v, want fast/cwd", got)
	}

	cwd2 := t.TempDir()
	writeTestFile(t, cwd2, "rush.yml", "name: cwdproj\n")
	got = pickMigrateTarget(cwd2, nil)
	if got.kind != "rush" || got.path != cwd2 {
		t.Fatalf("pickMigrateTarget(cwd with rush.yml, no args) = %+v, want rush/cwd", got)
	}
}

// No match anywhere: empty target, so the caller prints help.
func TestPickMigrateTargetNoMatch(t *testing.T) {
	cwd := t.TempDir()
	if got := pickMigrateTarget(cwd, nil); got.kind != "" {
		t.Fatalf("pickMigrateTarget(empty cwd, no args) = %+v, want empty", got)
	}
	if got := pickMigrateTarget(cwd, []string{"nothere"}); got.kind != "" {
		t.Fatalf("pickMigrateTarget(nonexistent arg) = %+v, want empty", got)
	}
}

// P2-03 (audit 2026-11-23 CLI): `aixfy migrate` with no args or
// an unrecognised arg used to print help and exit 0. The
// dispatcher now errors loudly; this pins the message for both
// shapes (no args, unrecognised arg).
func TestMigrateNoTargetError(t *testing.T) {
	if got := migrateNoTargetError(nil); !strings.Contains(got, "no migration target found") {
		t.Fatalf("migrateNoTargetError(nil) = %q, want it to say no target was found", got)
	}
	if got := migrateNoTargetError([]string{"foo"}); !strings.Contains(got, `"foo" is not a migration target`) {
		t.Fatalf("migrateNoTargetError([foo]) = %q, want it to name the argument", got)
	}
	for _, args := range [][]string{nil, {"foo"}} {
		if got := migrateNoTargetError(args); !strings.Contains(got, "fast.yml/rush.yml") || !strings.Contains(got, "build.xml") {
			t.Fatalf("migrateNoTargetError(%v) = %q, want it to name the accepted forms", args, got)
		}
	}
}

// build.xml + .aix: template when the legacy layout is present,
// AI2 otherwise.
func TestPickMigrateTargetBuildXml(t *testing.T) {
	cwd := t.TempDir()
	legacy := filepath.Join(cwd, "legacy")
	if err := os.MkdirAll(filepath.Join(legacy, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, legacy, "build.xml", "<project/>\n")
	got := pickMigrateTarget(cwd, []string{filepath.Join(legacy, "build.xml"), filepath.Join(legacy, "ext.aix")})
	if got.kind != "template" || got.aix != filepath.Join(legacy, "ext.aix") {
		t.Fatalf("pickMigrateTarget(legacy build.xml) = %+v, want template", got)
	}

	ai2 := filepath.Join(cwd, "ai2")
	if err := os.MkdirAll(filepath.Join(ai2, "components"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, ai2, "components/build.xml", "<project/>\n")
	writeTestFile(t, ai2, "build.xml", "<project/>\n")
	got = pickMigrateTarget(cwd, []string{filepath.Join(ai2, "build.xml"), filepath.Join(ai2, "ext.aix")})
	if got.kind != "ai2" {
		t.Fatalf("pickMigrateTarget(AI2 build.xml) = %+v, want ai2", got)
	}
}
