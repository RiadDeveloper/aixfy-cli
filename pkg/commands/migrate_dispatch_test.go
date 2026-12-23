package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B-P2-20: the migrate banner must not print a pointless
// "cd into ." step for an in-place migration (relDir "."), and
// the build step must be numbered 1 then — not a dangling "2.".
// With a real directory the cd step stays, as step 1.
func TestPrintMigrateBannerSkipsCdForCurrentDir(t *testing.T) {
	stripANSI := func(s string) string {
		var b strings.Builder
		for i := 0; i < len(s); i++ {
			if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
				for i < len(s) && s[i] != 'm' {
					i++
				}
				continue
			}
			b.WriteByte(s[i])
		}
		return b.String()
	}

	out := stripANSI(captureStdout(t, func() {
		printMigrateBanner("X MIGRATED SUCCESSFULLY!", ".")
	}))
	if strings.Contains(out, "cd into") {
		t.Errorf("in-place banner still has a cd step:\n%s", out)
	}
	if !strings.Contains(out, "1. Run aixfy build") {
		t.Errorf("in-place banner should number the build step 1:\n%s", out)
	}

	out = stripANSI(captureStdout(t, func() {
		printMigrateBanner("X MIGRATED SUCCESSFULLY!", "myext")
	}))
	if !strings.Contains(out, "1. cd into myext") {
		t.Errorf("banner with a real dir lost the cd step:\n%s", out)
	}
	if !strings.Contains(out, "2. Run aixfy build") {
		t.Errorf("banner with a real dir should number the build step 2:\n%s", out)
	}
}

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

// TestPickMigrateTargetLooseSuffix (A-P2-12): a file merely ENDING
// in rush.yml/fast.yml ("myrush.yml") is not a rush/fast config —
// only a file actually named rush.yml/fast.yml matches.
func TestPickMigrateTargetLooseSuffix(t *testing.T) {
	cwd := t.TempDir()
	for _, name := range []string{"myrush.yml", "myfast.yml", "notfast.yml", "xrush.yml"} {
		if got := pickMigrateTarget(cwd, []string{filepath.Join(cwd, name)}); got.kind != "" {
			t.Fatalf("pickMigrateTarget([%s]) = %+v, want empty (loose suffix match)", name, got)
		}
	}
	// Positive controls: the bare name and a name in a subdir still
	// match, case-insensitively.
	if got := pickMigrateTarget(cwd, []string{filepath.Join(cwd, "sub", "rush.yml")}); got.kind != "rush" {
		t.Fatalf("pickMigrateTarget([sub/rush.yml]) = %+v, want rush", got)
	}
	if got := pickMigrateTarget(cwd, []string{filepath.Join(cwd, "RUSH.YML")}); got.kind != "rush" {
		t.Fatalf("pickMigrateTarget([RUSH.YML]) = %+v, want rush", got)
	}
}

// TestPickMigrateTargetBuildXmlNeedsAix (A-P2-12): the build.xml
// pair form needs a real .aix second argument — anything else is
// no target at all, not a migration with a bogus .aix path.
func TestPickMigrateTargetBuildXmlNeedsAix(t *testing.T) {
	cwd := t.TempDir()
	legacy := filepath.Join(cwd, "legacy")
	if err := os.MkdirAll(filepath.Join(legacy, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	buildXml := filepath.Join(legacy, "build.xml")
	writeTestFile(t, legacy, "build.xml", "<project/>\n")
	for _, second := range []string{"ext.txt", "ext.zip", "build.xml", "extaix", "ext.AIX.bak"} {
		if got := pickMigrateTarget(cwd, []string{buildXml, filepath.Join(legacy, second)}); got.kind != "" {
			t.Fatalf("pickMigrateTarget([build.xml, %s]) = %+v, want empty (second arg is not an .aix)", second, got)
		}
	}
	// One argument only is no pair either.
	if got := pickMigrateTarget(cwd, []string{buildXml}); got.kind != "" {
		t.Fatalf("pickMigrateTarget([build.xml]) = %+v, want empty (no .aix arg)", got)
	}
	// Positive control: .AIX in caps still matches.
	if got := pickMigrateTarget(cwd, []string{buildXml, filepath.Join(legacy, "ext.AIX")}); got.kind != "template" {
		t.Fatalf("pickMigrateTarget([build.xml, ext.AIX]) = %+v, want template", got)
	}
}

// rush.yaml / fast.yaml are accepted like the .yml spelling, a
// directory holding both is ambiguous, and myrush.yml is not a
// config.
func TestFindMigrateYML(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, dir, "rush.yaml", "name: X\n")
	got, err := findMigrateYML(dir, "rush")
	if err != nil || filepath.Base(got) != "rush.yaml" {
		t.Fatalf("findMigrateYML(dir with rush.yaml) = %q, %v", got, err)
	}
	got, err = findMigrateYML(filepath.Join(dir, "rush.yaml"), "rush")
	if err != nil || filepath.Base(got) != "rush.yaml" {
		t.Fatalf("findMigrateYML(rush.yaml path) = %q, %v", got, err)
	}
	writeTestFile(t, dir, "rush.yml", "name: X\n")
	if _, err := findMigrateYML(dir, "rush"); err == nil {
		t.Fatal("both rush.yml and rush.yaml: want loud ambiguity error")
	}
	dir2 := t.TempDir()
	writeTestFile(t, dir2, "myrush.yml", "name: X\n")
	if _, err := findMigrateYML(dir2, "rush"); err == nil {
		t.Fatal("myrush.yml accepted as a rush config")
	}
	writeTestFile(t, dir2, "FAST.YAML", "author: X\n")
	got, err = findMigrateYML(dir2, "fast")
	if err != nil || filepath.Base(got) != "FAST.YAML" {
		t.Fatalf("findMigrateYML(FAST.YAML) = %q, %v", got, err)
	}
}
