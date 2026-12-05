package utils

import (
	"archive/zip"
	"bytes"
	"fmt"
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

// P2 T3 (migrate): backupIfExists silently ignored a failed backup
// write (and a failed read) and the caller overwrote the original
// anyway — the backup that was supposed to protect a hand-written
// README.md/.gitignore/editor file never existed. A backup failure
// is an error now, and the original is left untouched.
func TestP2_D_BackupFailureFailsLoudly(t *testing.T) {
	projectDir := t.TempDir()
	readme := filepath.Join(projectDir, "README.md")
	original := []byte("# my hand-written readme\n")
	if err := os.WriteFile(readme, original, 0644); err != nil {
		t.Fatal(err)
	}
	// Make the backup unwritable: a directory already sits where
	// the .pre-aixfy.bak file should go.
	if err := os.MkdirAll(readme+".pre-aixfy.bak", 0755); err != nil {
		t.Fatal(err)
	}
	err := ScaffoldConfigs(projectDir, "MyExt", []string{"me"}, "1.0", 7, false,
		nil, nil, nil, nil, nil, nil, nil, nil, "")
	if err == nil {
		t.Fatal("ScaffoldConfigs succeeded with an unwritable backup path — the original was overwritten without a backup")
	}
	kept, err := os.ReadFile(readme)
	if err != nil {
		t.Fatal(err)
	}
	if string(kept) != string(original) {
		t.Errorf("original README.md was overwritten despite the failed backup: %q", kept)
	}
}

// Direct check: backupIfExists reports a read failure instead of
// silently skipping the backup.
func TestP2_D_BackupIfExistsReportsErrors(t *testing.T) {
	dir := t.TempDir()
	// A directory as the "file" fails the read.
	if err := backupIfExists(filepath.Join(dir, "somedir")); err != nil {
		t.Fatalf("backup of a missing file should be a no-op, got: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "somedir"), 0755); err != nil {
		t.Fatal(err)
	}
	// os.Stat succeeds on a directory; ReadFile on a directory
	// fails, so the backup must fail loudly.
	if err := backupIfExists(filepath.Join(dir, "somedir")); err == nil {
		t.Error("backupIfExists succeeded reading a directory — expected a loud error")
	}
}

// fastFixture builds a minimal FAST project for in-place migration.
func fastFixture(t *testing.T) (tmpDir, projectDir, fastYmlPath string) {
	t.Helper()
	tmpDir = t.TempDir()
	projectDir = filepath.Join(tmpDir, "MyFastExtension")
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	fastYmlPath = filepath.Join(projectDir, "fast.yml")
	if err := os.WriteFile(fastYmlPath, []byte("author: Me\nmin_sdk: 19\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return tmpDir, projectDir, fastYmlPath
}

// P2 T3 (migrate): MigrateFast's in-place backup of fast.yml
// silently ignored a CopyFile failure (`if err == nil { Remove }`)
// and the migration reported success — with the original fast.yml
// left behind in the migrated project and no backup of it.
func TestP2_D_FastBackupFailureFailsLoudly(t *testing.T) {
	tmpDir, projectDir, fastYmlPath := fastFixture(t)
	// Block the backup: a directory already sits where the backup
	// fast.yml should go, so the backup dir is non-empty and the
	// stale-backup guard refuses the run before anything is copied
	// (D-P2-25/D-P2-36 — before the guard, the subdirs were already
	// moved when the yml copy failed, leaving the project
	// half-moved).
	if err := os.MkdirAll(filepath.Join(projectDir, "Fast-LegacySource", "fast.yml"), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateFast succeeded with a blocked backup — expected a loud error naming the backup")
	}
	if !strings.Contains(err.Error(), "Fast-LegacySource") {
		t.Errorf("error does not name the backup dir: %v", err)
	}
	// Nothing was moved: the originals are all still there.
	if _, err := os.Stat(fastYmlPath); err != nil {
		t.Errorf("original fast.yml is gone after a failed backup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "src")); err != nil {
		t.Errorf("original src is gone after a failed backup: %v", err)
	}
}

// P2 T3 (migrate): MigrateFast ignored MkdirAll errors when
// creating the assets/deps directories — a project whose "assets"
// entry is a file (not a directory) migrated "successfully" with no
// assets directory at all.
func TestP2_D_FastMkdirFailureFailsLoudly(t *testing.T) {
	tmpDir, projectDir, fastYmlPath := fastFixture(t)
	// "assets" is a file, not a directory: the in-place backup
	// loop skips non-directories, and the else-branch MkdirAll
	// then fails.
	if err := os.WriteFile(filepath.Join(projectDir, "assets"), []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateFast succeeded when the assets directory could not be created — expected a loud error")
	}
	if !strings.Contains(err.Error(), "assets") {
		t.Errorf("error does not name assets: %v", err)
	}
}

// P2 T3 (migrate): the local-deps walk swallowed WalkDir errors —
// an unreadable entry in deps/ silently never reached the migrated
// project. collectLocalDeps reports the walk error instead.
func TestP2_D_CollectLocalDepsReportsWalkError(t *testing.T) {
	if _, err := collectLocalDeps(filepath.Join(t.TempDir(), "no-such-deps")); err == nil {
		t.Error("collectLocalDeps on a missing directory returned no error — walk errors are swallowed")
	}
}

func TestP2_D_CollectLocalDepsFindsNestedJars(t *testing.T) {
	dir := t.TempDir()
	deps := filepath.Join(dir, "deps")
	for _, p := range []string{"a.jar", "sub/b.aar", "sub/A.JAR", "c.txt", "sub/d.jar"} {
		if err := os.MkdirAll(filepath.Join(deps, filepath.Dir(p)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(deps, p), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := collectLocalDeps(deps)
	if err != nil {
		t.Fatal(err)
	}
	// a.jar, sub/b.aar, sub/A.JAR, sub/d.jar — c.txt is not a dep.
	if len(got) != 4 {
		t.Fatalf("collectLocalDeps = %v, want 4 entries", got)
	}
	for _, want := range []string{"a.jar", "sub/b.aar", "sub/A.JAR", "sub/d.jar"} {
		found := false
		for _, g := range got {
			if g == want {
				found = true
			}
		}
		if !found {
			t.Errorf("collectLocalDeps = %v, missing %q", got, want)
		}
	}
}

// P2 T3 (migrate): a malformed remote dependency in fast.yml (no
// ":", not a .jar/.aar) was silently dropped — the migrated project
// built without a library the author declared.
func TestP2_D_FastMalformedDepFailsLoudly(t *testing.T) {
	tmpDir := t.TempDir()
	projectDir := filepath.Join(tmpDir, "MyFastExtension")
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	fastYmlPath := filepath.Join(projectDir, "fast.yml")
	if err := os.WriteFile(fastYmlPath, []byte("author: Me\nmin_sdk: 19\ndependencies:\n  - com.example:good:1.0.0\n  - garbage-no-colon\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateFast succeeded with a malformed dependency entry — expected a loud error naming it")
	}
	if !strings.Contains(err.Error(), "garbage-no-colon") {
		t.Errorf("error does not name the malformed entry: %v", err)
	}
}

// rushFixture builds a minimal Rush project for in-place migration:
// rush.yml + manifest + a main component source file.
func rushFixture(t *testing.T) (tmpDir, projectDir, rushYmlPath string) {
	return rushFixtureWithYml(t, "name: MyRushExt\nmin_sdk: 19\nversion:\n  number: 1\n  name: \"1.0.0\"\n")
}

func rushFixtureWithYml(t *testing.T, yml string) (tmpDir, projectDir, rushYmlPath string) {
	mainSrc := "package com.example.myrush;\n\n" +
		"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n" +
		"import com.google.appinventor.components.runtime.ComponentContainer;\n\n" +
		"public class MyRushExt extends AndroidNonvisibleComponent {\n" +
		"  public MyRushExt(ComponentContainer container) { super(container); }\n" +
		"}\n"
	return rushFixtureWithSrc(t, yml, mainSrc)
}

// rushFixtureWithSrc is rushFixtureWithYml with a custom main source
// file (for comment/annotation placement tests).
func rushFixtureWithSrc(t *testing.T, yml, mainSrc string) (tmpDir, projectDir, rushYmlPath string) {
	t.Helper()
	tmpDir = t.TempDir()
	projectDir = filepath.Join(tmpDir, "MyRushExt")
	srcPkg := filepath.Join(projectDir, "src", "com", "example", "myrush")
	if err := os.MkdirAll(srcPkg, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "src", "AndroidManifest.xml"),
		[]byte("<manifest package=\"com.example.myrush\"></manifest>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcPkg, "MyRushExt.java"), []byte(mainSrc), 0644); err != nil {
		t.Fatal(err)
	}
	rushYmlPath = filepath.Join(projectDir, "rush.yml")
	if err := os.WriteFile(rushYmlPath, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	return tmpDir, projectDir, rushYmlPath
}

const rushYmlV1 = "name: MyRushExt\nmin_sdk: 19\nversion:\n  number: 1\n  name: \"1.0.0\"\n"

func rushMigratedMain(t *testing.T, projectDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(projectDir, "src", "com", "example", "myrush", "MyRushExt.java"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// P2 T3 (migrate): MigrateRush's in-place backup of rush.yml
// silently ignored a CopyFile failure and reported success — with
// the original rush.yml left behind and no backup of it. (Same
// defect as Fast, fixed there in the previous commit.)
func TestP2_D_RushBackupFailureFailsLoudly(t *testing.T) {
	tmpDir, projectDir, rushYmlPath := rushFixture(t)
	// Block the backup: a directory already sits where the backup
	// rush.yml should go, so the backup dir is non-empty and the
	// stale-backup guard refuses the run before anything is copied
	// (D-P2-25/D-P2-36 — before the guard, the subdirs were already
	// moved when the yml copy failed, leaving the project
	// half-moved).
	if err := os.MkdirAll(filepath.Join(projectDir, "Rush-LegacySource", "rush.yml"), 0755); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateRush succeeded with a blocked backup — expected a loud error naming the backup")
	}
	if !strings.Contains(err.Error(), "Rush-LegacySource") {
		t.Errorf("error does not name the backup dir: %v", err)
	}
	if _, err := os.Stat(rushYmlPath); err != nil {
		t.Errorf("original rush.yml is gone after a failed backup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "src")); err != nil {
		t.Errorf("original src is gone after a failed backup: %v", err)
	}
}

// D-P2-26: a Rush project's icon usually sits at the project
// root (`rush create` puts icon.png there, and rush.yml's
// assets.icon names it root-relative) — but the migration only
// copied the src/assets/deps/out dirs, so the root icon never
// reached the migrated project's assets/ and the built extension
// shipped without the icon the annotation names. It is copied
// into the destination's assets/ now.
func TestP2_D_RushRootIconCopied(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t, yml)
	if err := os.WriteFile(filepath.Join(projectDir, "icon.png"), []byte("root-icon-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(projectDir, "assets", "icon.png"))
	if err != nil {
		t.Fatalf("root icon was not copied into the migrated assets/: %v", err)
	}
	if string(got) != "root-icon-bytes" {
		t.Errorf("migrated assets/icon.png = %q, want the root icon's bytes", got)
	}
	// Copy, not move: the original stays at the project root.
	if _, err := os.Stat(filepath.Join(projectDir, "icon.png")); err != nil {
		t.Errorf("migration moved the root icon instead of copying it: %v", err)
	}
	if !strings.Contains(rushMigratedMain(t, projectDir), `iconName = "icon.png"`) {
		t.Errorf("migrated main source does not name the icon:\n%s", rushMigratedMain(t, projectDir))
	}
}

// D-P2-26: an icon already inside assets/ comes along with the
// assets-dir copy — the fix must not break that path, and must not
// duplicate it elsewhere.
func TestP2_D_RushAssetsIconAlreadyStaged(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t, yml)
	if err := os.MkdirAll(filepath.Join(projectDir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "assets", "icon.png"), []byte("assets-icon-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(projectDir, "assets", "icon.png"))
	if err != nil {
		t.Fatalf("assets/icon.png missing after migration: %v", err)
	}
	if string(got) != "assets-icon-bytes" {
		t.Errorf("migrated assets/icon.png = %q, want the original bytes", got)
	}
}

// D-P2-26: a root icon in a subdirectory keeps its relative path
// under the destination's assets/ (the annotation names the same
// relative path), and the out-of-place mode copies it the same way.
func TestP2_D_RushRootIconSubdirOutOfPlace(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: images/myicon.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t, yml)
	if err := os.MkdirAll(filepath.Join(projectDir, "images"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "images", "myicon.png"), []byte("subdir-icon-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateRush(rushYmlPath, false, 0, filepath.Join(tmpDir, "out"), nil, nil)
	if err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "assets", "images", "myicon.png"))
	if err != nil {
		t.Fatalf("root subdir icon was not copied into the migrated assets/: %v", err)
	}
	if string(got) != "subdir-icon-bytes" {
		t.Errorf("migrated assets/images/myicon.png = %q, want the root icon's bytes", got)
	}
}

// D-P2-26: an icon path escaping the project must fail loudly
// instead of copying a file in from outside the project.
func TestP2_D_RushIconTraversalRejected(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: ../secret.png\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t, yml)
	if err := os.WriteFile(filepath.Join(tmpDir, "secret.png"), []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err == nil {
		t.Fatalf("MigrateRush succeeded with an icon path escaping the project — expected a loud error")
	} else if !strings.Contains(err.Error(), "secret.png") {
		t.Errorf("error does not name the escaping icon path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "assets", "secret.png")); !os.IsNotExist(err) {
		t.Errorf("escaping icon was copied into the migrated assets/")
	}
}

// D-P2-26: a declared icon that is nowhere on disk warns but does
// not fail the migration (same tone as the template migration's
// missing-icon warning) — the build will fail loudly later if the
// icon turns out to matter.
func TestP2_D_RushMissingIconWarnsOnly(t *testing.T) {
	yml := rushYmlV1 + "assets:\n  icon: icon.png\n"
	tmpDir, _, rushYmlPath := rushFixtureWithYml(t, yml)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush failed on a missing icon — expected a warning, not a failure: %v", err)
	}
}

// D-P2-27: the same literal-blind class search lives inline in
// MigrateRush (it matches `class MyRushExt` against
// comment-stripped source): a string literal in a helper class
// declared above the component used to steal the annotation.
func TestP2_D_RushStringLiteralStealsAnnotation(t *testing.T) {
	mainSrc := "package com.example.myrush;\n\n" +
		"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n" +
		"import com.google.appinventor.components.runtime.ComponentContainer;\n\n" +
		"public class Helper {\n" +
		"  public static final String NOTE = \"class MyRushExt\";\n" +
		"}\n\n" +
		"public class MyRushExt extends AndroidNonvisibleComponent {\n" +
		"  public MyRushExt(ComponentContainer container) { super(container); }\n" +
		"}\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, rushYmlV1, mainSrc)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	content := rushMigratedMain(t, projectDir)
	lines := strings.Split(content, "\n")
	noteIdx, classIdx, annIdx := -1, -1, -1
	for i, l := range lines {
		switch {
		case strings.Contains(l, `"class MyRushExt"`):
			noteIdx = i
		case strings.Contains(l, "public class MyRushExt"):
			classIdx = i
		case strings.HasPrefix(strings.TrimSpace(l), "@DesignerComponent"):
			annIdx = i
		}
	}
	if noteIdx == -1 || classIdx == -1 || annIdx == -1 {
		t.Fatalf("lines lost after migration (note=%d class=%d ann=%d):\n%s", noteIdx, classIdx, annIdx, content)
	}
	// The Rush annotation is a multi-line block, so the check is
	// that it STARTS after the string literal and CLOSES directly
	// above the real class — not that it is one line above it.
	if annIdx < noteIdx {
		t.Errorf("annotation starts at line %d, before the string literal at line %d — inside the helper class", annIdx, noteIdx)
	}
	if strings.TrimSpace(lines[classIdx-1]) != ")" {
		t.Errorf("annotation block does not close directly above the real class at line %d (line above is %q, annotation starts at line %d)", classIdx, lines[classIdx-1], annIdx)
	}
}

// P2 T3 (migrate): MigrateRush ignored MkdirAll errors when
// creating the assets/deps directories — a project whose "assets"
// entry is a file migrated "successfully" with no assets directory.
func TestP2_D_RushMkdirFailureFailsLoudly(t *testing.T) {
	tmpDir, projectDir, rushYmlPath := rushFixture(t)
	if err := os.WriteFile(filepath.Join(projectDir, "assets"), []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateRush succeeded when the assets directory could not be created — expected a loud error")
	}
	if !strings.Contains(err.Error(), "assets") {
		t.Errorf("error does not name assets: %v", err)
	}
}

// P2 T3 (migrate): a fractional version number in rush.yml
// (2.5) was silently truncated to 2 — and an unparsable string
// version ("2.5") silently fell back to 1. Both are errors now.
func TestP2_D_RushFractionalVersionFailsLoudly(t *testing.T) {
	for _, tc := range []struct {
		name string
		yml  string
		want string
	}{
		{"float", "name: MyRushExt\nmin_sdk: 19\nversion:\n  number: 2.5\n  name: \"1.0.0\"\n", "2.5"},
		{"string", "name: MyRushExt\nmin_sdk: 19\nversion:\n  number: \"2.5\"\n  name: \"1.0.0\"\n", "2.5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir, _, rushYmlPath := rushFixtureWithYml(t, tc.yml)
			_, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil)
			if err == nil {
				t.Fatalf("MigrateRush succeeded with version number %s — expected a loud error", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error does not name the bad version %s: %v", tc.want, err)
			}
		})
	}
}

// Whole-number versions still migrate: 2.0 (YAML float) lands as
// version = 2 in the injected @DesignerComponent.
func TestP2_D_RushWholeFloatVersionMigrates(t *testing.T) {
	tmpDir, projectDir, rushYmlPath := rushFixtureWithYml(t,
		"name: MyRushExt\nmin_sdk: 19\nversion:\n  number: 2.0\n  name: \"1.0.0\"\n")
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush with version 2.0: %v", err)
	}
	mainSrc := rushMigratedMain(t, projectDir)
	if !strings.Contains(mainSrc, "version = 2,") {
		t.Errorf("migrated source has no 'version = 2':\n%s", mainSrc)
	}
}

// P2 T3 (migrate): the @DesignerComponent/import presence checks
// were whole-file substring searches, so a comment mentioning either
// one skipped the injection — the migrated extension then had no
// @DesignerComponent at all and failed to compile.
func TestP2_D_RushCommentMentionDoesNotSkipInjection(t *testing.T) {
	mainSrc := "// See @DesignerComponent docs; the import is\n" +
		"// com.google.appinventor.components.annotations.DesignerComponent\n" +
		"package com.example.myrush;\n\n" +
		"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n" +
		"import com.google.appinventor.components.runtime.ComponentContainer;\n\n" +
		"public class MyRushExt extends AndroidNonvisibleComponent {\n" +
		"  public MyRushExt(ComponentContainer container) { super(container); }\n" +
		"}\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, rushYmlV1, mainSrc)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got := rushMigratedMain(t, projectDir)
	if !strings.Contains(got, "@DesignerComponent(") {
		t.Errorf("comment mention skipped the @DesignerComponent injection:\n%s", got)
	}
	if !strings.Contains(got, "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("comment mention skipped the DesignerComponent import:\n%s", got)
	}
}

// P2 T3 (migrate): the annotation was inserted before the FIRST
// class-like line, so a helper class declared above the component
// got @DesignerComponent and the component itself got none.
func TestP2_D_RushAnnotationLandsOnNamedClass(t *testing.T) {
	mainSrc := "package com.example.myrush;\n\n" +
		"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;\n" +
		"import com.google.appinventor.components.runtime.ComponentContainer;\n\n" +
		"public class Helper {\n" +
		"  public void help() {}\n" +
		"}\n\n" +
		"public class MyRushExt extends AndroidNonvisibleComponent {\n" +
		"  public MyRushExt(ComponentContainer container) { super(container); }\n" +
		"}\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, rushYmlV1, mainSrc)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got := rushMigratedMain(t, projectDir)
	annot := strings.Index(got, "@DesignerComponent(")
	helper := strings.Index(got, "class Helper")
	comp := strings.Index(got, "class MyRushExt")
	if annot == -1 {
		t.Fatalf("no @DesignerComponent injected:\n%s", got)
	}
	if !(helper < annot && annot < comp) {
		t.Errorf("@DesignerComponent landed at %d, want between Helper (%d) and MyRushExt (%d):\n%s", annot, helper, comp, got)
	}
}

// P2 T3 (migrate): when the main file had no package line and no
// com.google.appinventor import at all, the import fallback
// silently added nothing — the injected annotation then failed to
// compile for a missing import.
func TestP2_D_RushImportAddedWithoutPackageLine(t *testing.T) {
	mainSrc := "import java.util.List;\n\n" +
		"public class MyRushExt {\n" +
		"  public List<String> items;\n" +
		"}\n"
	tmpDir, projectDir, rushYmlPath := rushFixtureWithSrc(t, rushYmlV1, mainSrc)
	if _, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil); err != nil {
		t.Fatalf("MigrateRush: %v", err)
	}
	got := rushMigratedMain(t, projectDir)
	if !strings.Contains(got, "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("no DesignerComponent import in a package-less file:\n%s", got)
	}
}

// P2 T3 (migrate): a main file with no class declaration at all
// used to migrate 'successfully' with no @DesignerComponent — the
// build then failed much later. It is an error now.
func TestP2_D_RushNoClassDeclarationFailsLoudly(t *testing.T) {
	mainSrc := "package com.example.myrush;\n\n// nothing here but a comment\n"
	tmpDir, _, rushYmlPath := rushFixtureWithSrc(t, rushYmlV1, mainSrc)
	_, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateRush succeeded on a main file with no class declaration — expected a loud error")
	}
}

// stripJavaComments keeps string literals (a URL is not a comment),
// blanks line/block comments, and preserves line breaks.
func TestP2_D_StripJavaComments(t *testing.T) {
	src := "package p; // trailing @DesignerComponent\n" +
		"String url = \"https://example.com/a//b\"; /* block\n" +
		"  @DesignerComponent inside */\n" +
		"String s = \"escaped \\\" // not a comment\";\n" +
		"// @DesignerComponent\n" +
		"class Foo {}\n"
	got := stripJavaComments(src)
	if strings.Contains(got, "@DesignerComponent") {
		t.Errorf("comment mentions survived stripping:\n%s", got)
	}
	if !strings.Contains(got, `"https://example.com/a//b"`) {
		t.Errorf("URL inside a string was treated as a comment:\n%s", got)
	}
	if !strings.Contains(got, `"escaped \" // not a comment"`) {
		t.Errorf("escaped quote broke string handling:\n%s", got)
	}
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Errorf("line count changed: got %d newlines, want %d", strings.Count(got, "\n"), strings.Count(src, "\n"))
	}
	if !strings.Contains(got, "class Foo {}") {
		t.Errorf("code line lost:\n%s", got)
	}
}

// P2 T3 (migrate): a malformed dependency in rush.yml (no ":", not
// a .jar/.aar) was silently dropped — same defect as Fast. The
// migrated project built without a library the author declared.
func TestP2_D_RushMalformedDepFailsLoudly(t *testing.T) {
	yml := "name: MyRushExt\nmin_sdk: 19\nversion:\n  number: 1\n  name: \"1.0.0\"\ndeps:\n  - com.example:good:1.0.0\n  - garbage-no-colon\n"
	tmpDir, _, rushYmlPath := rushFixtureWithYml(t, yml)
	_, err := MigrateRush(rushYmlPath, true, 0, tmpDir, nil, nil)
	if err == nil {
		t.Fatal("MigrateRush succeeded with a malformed dependency entry — expected a loud error naming it")
	}
	if !strings.Contains(err.Error(), "garbage-no-colon") {
		t.Errorf("error does not name the malformed entry: %v", err)
	}
}

// P2 T3 (migrate): EscapeJavaString left \b, \f and other control
// characters raw, so they broke out of the generated Java string
// literal (a raw backspace/control byte in source) and broke
// compilation of the migrated component.
func TestP2_D_EscapeJavaStringControlChars(t *testing.T) {
	cases := map[string]string{
		"a\bb":   `a\bb`,
		"a\fb":   `a\fb`,
		"a\x01b": `a\u0001b`,
		"a\x00b": `a\u0000b`,
		"a\x1fb": `a\u001fb`,
		"a\nb":   `a\nb`,
		"a\tb":   `a\tb`,
		"a\rb":   `a\rb`,
		`a\b`:    `a\\b`,
		`a"b`:    `a\"b`,
		"plain":  "plain",
		// D-P2-28: `$` starts a Kotlin string template, so a
		// description like "Costs $5" breaks a Kotlin source
		// file. It is escaped as \u0024 — NOT as `\$`, which is
		// an illegal escape in Java, and this function feeds
		// both languages. U+2028/U+2029 are Unicode line
		// separators, escaped so no line-splitting reader ever
		// sees the literal end mid-line (the runtime value is
		// identical either way).
		"Costs $5": `Costs \u00245`,
		"${name}":  `\u0024{name}`,
		"$price":   `\u0024price`,
		"a\u2028b": `a\u2028b`,
		"a\u2029b": `a\u2029b`,
	}
	for in, want := range cases {
		if got := EscapeJavaString(in); got != want {
			t.Errorf("EscapeJavaString(%q) = %q, want %q", in, got, want)
		}
	}
}

// P2 T3 (migrate): parenDelta treated a quote after an escaped
// backslash (\\") as an escaped quote, so the string state flipped
// and the paren depth of a multi-line legacy annotation came out
// wrong — StripLegacyAnnotations then deleted the lines after the
// annotation (a real @SimpleFunction and its method) instead of
// stopping at the annotation's closing paren.
func TestP2_D_ParenDeltaEscapedBackslash(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n" +
		"@UsesLibraries(libraries = \"a\\\\\" , \"b (c\")\n" +
		"@SimpleFunction\n" +
		"public void foo() {}\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "@SimpleFunction") {
		t.Errorf("StripLegacyAnnotations deleted @SimpleFunction after a \\\\\" annotation:\n%s", got)
	}
	if !strings.Contains(string(got), "public void foo() {}") {
		t.Errorf("StripLegacyAnnotations deleted the method after a \\\\\" annotation:\n%s", got)
	}
	if strings.Contains(string(got), "@UsesLibraries") {
		t.Errorf("legacy annotation was not stripped:\n%s", got)
	}
	if !strings.Contains(string(got), "public class Foo {") {
		t.Errorf("class line lost:\n%s", got)
	}
}

// D-P2-29: StripLegacyAnnotations counts parens inside comments
// and char literals. A `(` in a comment inside the skipped region
// pushes the depth up, so the skip runs past the annotation's real
// closing paren and deletes the code after it.
func TestP2_D_StripLegacyCommentOpenParen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n" +
		"@UsesLibraries(libraries = \"x\",\n" +
		"    // note (see below\n" +
		"    \"y\")\n" +
		"@SimpleFunction\n" +
		"public void foo() {}\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "@UsesLibraries") {
		t.Errorf("legacy annotation was not stripped:\n%s", got)
	}
	if !strings.Contains(string(got), "@SimpleFunction") {
		t.Errorf("comment paren made the skip delete @SimpleFunction:\n%s", got)
	}
	if !strings.Contains(string(got), "public void foo() {}") {
		t.Errorf("comment paren made the skip delete the method:\n%s", got)
	}
}

// D-P2-29: the other direction — a `)` in a comment ends the skip
// early, so the rest of the annotation is left behind as broken
// code.
func TestP2_D_StripLegacyCommentCloseParen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n" +
		"@UsesLibraries(libraries = \"x\",\n" +
		"    // ) end of note\n" +
		"    \"y\")\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), `"y")`) {
		t.Errorf("comment paren ended the skip early — annotation tail left behind:\n%s", got)
	}
	if strings.Contains(string(got), "@UsesLibraries") {
		t.Errorf("legacy annotation was not stripped:\n%s", got)
	}
	if !strings.Contains(string(got), "public class Foo {") {
		t.Errorf("class line lost:\n%s", got)
	}
}

// D-P2-29: a `(` inside a char literal is not a paren either —
// it pushed the depth up and the skip ran on past the annotation.
func TestP2_D_StripLegacyCharLiteralParen(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n" +
		"@UsesLibraries(libraries = \"x\", marker = '(')\n" +
		"@SimpleFunction\n" +
		"public void foo() {}\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "@UsesLibraries") {
		t.Errorf("legacy annotation was not stripped:\n%s", got)
	}
	if !strings.Contains(string(got), "@SimpleFunction") {
		t.Errorf("char-literal paren made the skip delete @SimpleFunction:\n%s", got)
	}
	if !strings.Contains(string(got), "public void foo() {}") {
		t.Errorf("char-literal paren made the skip delete the method:\n%s", got)
	}
}

// P2 T3 (migrate) — ledger item NOT REPRODUCIBLE, pinned here:
// the audit claimed the four Contains-based isLegacyAnnotation
// checks delete comment lines mentioning a legacy annotation. They
// cannot: the whole expression is guarded by
// strings.HasPrefix(trimmed, "@"), so a `//` or `/*` comment line
// never matches. Verified against current HEAD — all four comment
// lines survive, and a real @UsesFeatures annotation is still
// stripped. (Adjacent edge cases observed, not changed: a legacy
// annotation sharing a line with another annotation, e.g.
// `@SimpleFunction @UsesLibraries(...)`, is NOT stripped — the
// HasPrefix checks miss it — and a longer annotation name merely
// containing a legacy name, e.g. `@UsesFeaturesExtra`, IS deleted.
// Both need a word-boundary annotation parser, not a HasPrefix
// swap — swapping in HasPrefix would regress the shared-line case
// from 'line deleted' to 'legacy annotation left in the file'.)
func TestP2_D_LegacyAnnotationCheckKeepsComments(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n" +
		"// see @UsesFeatures for the feature list\n" +
		"// @UsesInfoMetaData is documented in the wiki\n" +
		"/* @UsesCoreLibraryDesugaring needs desugar */\n" +
		"// @UsesApplicationAttributes go in the manifest\n" +
		"@UsesFeatures(@UsesFeature(name = \"x\"))\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"// see @UsesFeatures for the feature list",
		"// @UsesInfoMetaData is documented in the wiki",
		"/* @UsesCoreLibraryDesugaring needs desugar */",
		"// @UsesApplicationAttributes go in the manifest",
		"public class Foo {",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("comment/code line was deleted:\n%s", got)
			break
		}
	}
	if strings.Contains(string(got), "@UsesFeatures(@UsesFeature") {
		t.Errorf("real @UsesFeatures annotation was not stripped:\n%s", got)
	}
}

// P2 T3 (migrate): BuildDesignerComponentString used ReplaceAll
// to strip "aiwebres/", so an icon named "myaiwebres/icon.png"
// became "myicon.png" and a doubled prefix lost both. Only a
// leading prefix is a directory marker. B8R6-03: the builder now
// takes the extracted-assets dir and omits iconName when the named
// icon is not among them — it never invents "icon.png" from an
// empty IconName, and a named-but-absent icon is omitted too (the
// Rush rule, M8R4-02, for template/AI2).
func TestP2_D_BuildDesignerComponentIconPrefix(t *testing.T) {
	assets := t.TempDir()
	for _, name := range []string{"icon.png", "myaiwebres/icon.png"} {
		p := filepath.Join(assets, name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake png"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	meta := ComponentMetadata{Version: 1, VersionName: "1.0.0", HelpString: "d", IconName: "myaiwebres/icon.png"}
	if got := BuildDesignerComponentString(meta, assets); !strings.Contains(got, `iconName = "myaiwebres/icon.png"`) {
		t.Errorf("mid-name aiwebres/ was cut:\n%s", got)
	}
	meta.IconName = "aiwebres/icon.png"
	if got := BuildDesignerComponentString(meta, assets); !strings.Contains(got, `iconName = "icon.png"`) {
		t.Errorf("leading aiwebres/ was not stripped:\n%s", got)
	}
	meta.IconName = "aiwebres/aiwebres/icon.png"
	if got := BuildDesignerComponentString(meta, assets); !strings.Contains(got, `iconName = "aiwebres/icon.png"`) {
		t.Errorf("only one leading prefix should be stripped:\n%s", got)
	}
	// Empty icon: no iconName is invented.
	meta.IconName = ""
	if got := BuildDesignerComponentString(meta, assets); strings.Contains(got, "iconName") {
		t.Errorf("empty icon invented an iconName:\n%s", got)
	}
	// Named icon, absent from the extracted assets: omitted.
	meta.IconName = "missing.png"
	if got := BuildDesignerComponentString(meta, assets); strings.Contains(got, "iconName") {
		t.Errorf("absent icon kept its iconName:\n%s", got)
	}
	// No asset information at all: omitted too — declaring an
	// icon that may not exist is the bug.
	meta.IconName = "icon.png"
	if got := BuildDesignerComponentString(meta, ""); strings.Contains(got, "iconName") {
		t.Errorf("iconName emitted with no asset information:\n%s", got)
	}
}

// P2 T3 (migrate): InjectDesignerComponent put the annotation on
// the FIRST class line, so a helper class above the component got
// it; and when the file had no package line it returned success
// with no import at all, so the injected annotation failed to
// compile. It now targets the class named after the file (the
// component), falls back to the first class line, and prepends the
// import at the top when there is no package line. A comment
// mentioning the import no longer counts as the import.
func TestP2_D_InjectDesignerComponentNamedClass(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n\n" +
		"public class Helper {\n" +
		"}\n\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(p, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	annot := strings.Index(string(got), "@DesignerComponent(version = 1)")
	helper := strings.Index(string(got), "class Helper")
	comp := strings.Index(string(got), "class Foo")
	if annot == -1 {
		t.Fatalf("no annotation injected:\n%s", got)
	}
	if !(helper < annot && annot < comp) {
		t.Errorf("annotation landed at %d, want between Helper (%d) and Foo (%d):\n%s", annot, helper, comp, got)
	}
}

func TestP2_D_InjectDesignerComponentNoPackage(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(p, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("no DesignerComponent import in a package-less file:\n%s", got)
	}
	if !strings.Contains(string(got), "@DesignerComponent(version = 1)") {
		t.Errorf("no annotation injected:\n%s", got)
	}
}

func TestP2_D_InjectDesignerComponentCommentImport(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Foo.java")
	src := "package com.example;\n\n" +
		"// see com.google.appinventor.components.annotations.DesignerComponent\n" +
		"public class Foo {\n" +
		"}\n"
	if err := os.WriteFile(p, []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(p, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("comment mention skipped the DesignerComponent import:\n%s", got)
	}
}

// P2 T3 (migrate): ExtractAixAssets wrote straight to the
// destination file, so a failed copy (e.g. a CRC error mid-entry)
// left a truncated/corrupt asset behind and the migration carried
// on with it. The copy is atomic now: a failure leaves no file.
func TestP2_D_ExtractAixAssetsAtomic(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "test.aix")
	if err := writeTestAixWithBadAsset(t, aixPath); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "assets")
	err := ExtractAixAssets(aixPath, dest)
	if err == nil {
		t.Fatal("ExtractAixAssets succeeded on a CRC-corrupt entry — expected an error")
	}
	good, err := os.ReadFile(filepath.Join(dest, "good.png"))
	if err != nil || string(good) != "GOOD-CONTENT" {
		t.Errorf("good asset missing or wrong after extraction: %q, %v", good, err)
	}
	if _, err := os.Stat(filepath.Join(dest, "bad.png")); !os.IsNotExist(err) {
		t.Errorf("corrupt asset left a partial file behind (or the stat failed oddly): %v", err)
	}
	// No temp files left behind either.
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".aixfy-copy-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// writeTestAixWithBadAsset builds a minimal .aix with one good
// asset and one asset whose data byte is flipped, so reading it
// fails its stored CRC.
func writeTestAixWithBadAsset(t *testing.T, aixPath string) error {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, f := range []struct {
		name, content string
	}{
		{"TestExt/assets/good.png", "GOOD-CONTENT"},
		{"TestExt/assets/bad.png", "BAD-CONTENT-1234"},
	} {
		fw, err := w.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err := fw.Write([]byte(f.content)); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	data := buf.Bytes()
	// Flip one byte of the bad asset's stored content.
	at := bytes.Index(data, []byte("BAD-CONTENT-1234"))
	if at < 0 {
		return fmt.Errorf("bad asset content not found in zip bytes")
	}
	data[at] ^= 0xff
	return os.WriteFile(aixPath, data, 0644)
}

// P2 T3 (migrate): ReadAixMetadata took the root directory from
// the FIRST zip entry, and its len(firstParts)==0 guard can never
// trigger (strings.Split always returns at least one element). A
// .aix whose first entry is a stray file looked up metadata under
// a bogus root and reported "no components found" although the
// metadata was right there. The root is now the directory holding
// components.json. ExtractAixAssets had the same first-entry
// assumption and silently extracted nothing in that case.
func TestP2_D_ReadAixMetadataStrayFirstEntry(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "test.aix")
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, e := range []struct{ name, data string }{
		{"README.txt", "stray first entry"},
		{"TestExt/components.json", `[{"name":"TestExt","version":1,"versionName":"1.0"}]`},
		{"TestExt/files/component_build_infos.json", `[{"type":"com.example.TestExt"}]`},
		{"TestExt/assets/icon.png", "ICON"},
	} {
		cw, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()

	comps, infos, err := ReadAixMetadata(aixPath)
	if err != nil {
		t.Fatalf("ReadAixMetadata with a stray first entry: %v", err)
	}
	if len(comps) != 1 || comps[0].Name != "TestExt" {
		t.Errorf("components = %+v, want one TestExt", comps)
	}
	if len(infos) != 1 || infos[0].Type != "com.example.TestExt" {
		t.Errorf("buildInfos = %+v, want one com.example.TestExt", infos)
	}

	dest := filepath.Join(dir, "assets")
	if err := ExtractAixAssets(aixPath, dest); err != nil {
		t.Fatalf("ExtractAixAssets: %v", err)
	}
	icon, err := os.ReadFile(filepath.Join(dest, "icon.png"))
	if err != nil || string(icon) != "ICON" {
		t.Errorf("icon.png missing or wrong after extraction: %q, %v", icon, err)
	}
}

// A .aix with no components.json at all is a clear error, not a
// confusing "no components found" downstream.
func TestP2_D_ReadAixMetadataNoComponentsJson(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "nometa.aix")
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	cw, err := w.Create("TestExt/assets/icon.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cw.Write([]byte("ICON")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, err := ReadAixMetadata(aixPath); err == nil {
		t.Error("ReadAixMetadata on a .aix with no components.json returned no error")
	} else if !strings.Contains(err.Error(), "components.json") {
		t.Errorf("error does not name components.json: %v", err)
	}
}

// ai2Fixture builds a minimal AI2 template project: a component
// with @UsesLibraries(libraries = "dup.jar"), a build.xml with the
// given CopyComponentLibraries entries, and the given lib files.
func ai2Fixture(t *testing.T, copies, libs map[string]string) (buildXmlPath, aixPath, cwd string) {
	t.Helper()
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	comp := strings.Replace(auditTestExtJava,
		"@DesignerComponent(version = 1, description = \"Test\")",
		"@DesignerComponent(version = 1, description = \"Test\")\n@UsesLibraries(libraries = \"dup.jar\")", 1)
	comp = strings.Replace(comp,
		"import com.google.appinventor.components.annotations.DesignerComponent;",
		"import com.google.appinventor.components.annotations.DesignerComponent;\nimport com.google.appinventor.components.annotations.UsesLibraries;", 1)
	compDir := filepath.Join(tmpl, "components", "src", "com", "example")
	if err := os.MkdirAll(compDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "TestExt.java"), []byte(comp), 0644); err != nil {
		t.Fatal(err)
	}
	var copyLines []string
	for file, tofile := range copies {
		copyLines = append(copyLines, "    <copy file=\""+file+"\" tofile=\""+tofile+"\"/>")
	}
	buildXml := "<project name=\"TestExt\" default=\"all\">\n  <target name=\"CopyComponentLibraries\">\n" +
		strings.Join(copyLines, "\n") + "\n  </target>\n</project>"
	buildXmlPath = filepath.Join(tmpl, "build.xml")
	if err := os.WriteFile(buildXmlPath, []byte(buildXml), 0644); err != nil {
		t.Fatal(err)
	}
	for name, content := range libs {
		p := filepath.Join(tmpl, "lib", name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	aixPath = filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	cwd = filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	return buildXmlPath, aixPath, cwd
}

// P2 T3 (migrate): two CopyComponentLibraries entries mapping
// different sources to the same toFile (case-insensitively) were
// silently collapsed — the last one won and the first library never
// reached the migrated project.
func TestP2_D_AI2DuplicateTofileFailsLoudly(t *testing.T) {
	buildXmlPath, aixPath, cwd := ai2Fixture(t,
		map[string]string{
			"${lib.dir}/foo.jar": "dup.jar",
			"${lib.dir}/bar.jar": "DUP.jar",
		},
		map[string]string{"foo.jar": "foo-bytes", "bar.jar": "bar-bytes"},
	)
	_, err := MigrateTemplateAI2(buildXmlPath, aixPath, false, 0, cwd, nil, nil)
	if err == nil {
		t.Fatal("AI2 migration succeeded with two sources mapped to the same toFile — expected a loud error naming the duplicate")
	}
	if !strings.Contains(err.Error(), "dup.jar") && !strings.Contains(err.Error(), "DUP.jar") {
		t.Errorf("error does not name the duplicated toFile: %v", err)
	}
}

// P2 T3 (migrate): a copy entry using an unknown ${...} property
// passed through ReplaceAll untouched and failed later as a
// misleading 'library absent at <path with ${...} in it>' error.
// Unknown properties are rejected up front now.
func TestP2_D_AI2UnknownPropertyFailsLoudly(t *testing.T) {
	buildXmlPath, aixPath, cwd := ai2Fixture(t,
		map[string]string{"${unknown.dir}/dup.jar": "dup.jar"},
		map[string]string{"dup.jar": "dup-bytes"},
	)
	_, err := MigrateTemplateAI2(buildXmlPath, aixPath, false, 0, cwd, nil, nil)
	if err == nil {
		t.Fatal("AI2 migration succeeded with an unknown ${...} property in build.xml — expected a loud error")
	}
	if !strings.Contains(err.Error(), "unknown property") || !strings.Contains(err.Error(), "${unknown.dir}") {
		t.Errorf("error does not name the unknown property: %v", err)
	}
}

// The other known prefix still resolves: ${public.deps.dir} maps
// into the template's lib dir like ${lib.dir} does.
func TestP2_D_AI2PublicDepsDirResolves(t *testing.T) {
	buildXmlPath, aixPath, cwd := ai2Fixture(t,
		map[string]string{"${public.deps.dir}/dup.jar": "dup.jar"},
		map[string]string{"dup.jar": "dup-bytes"},
	)
	dest, err := MigrateTemplateAI2(buildXmlPath, aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration with ${public.deps.dir} failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "deps", "dup.jar")); err != nil {
		t.Fatalf("dup.jar was not copied to deps/: %v", err)
	}
}

// D-P2-37: a build.xml copy entry with a `..` segment used to read
// any file the builder could reach into deps/ as the library —
// `${lib.dir}/../secret.jar` copied the template's secret.jar, not
// a library. The copy must stay inside the lib dir.
func TestP2_D_AI2CopyTraversalFailsLoudly(t *testing.T) {
	buildXmlPath, aixPath, cwd := ai2Fixture(t,
		map[string]string{"${lib.dir}/../secret.jar": "dup.jar"},
		map[string]string{"dup.jar": "dup-bytes"},
	)
	// The file just outside the lib dir: pre-fix the migration
	// copied it into deps/ as dup.jar.
	if err := os.WriteFile(filepath.Join(filepath.Dir(buildXmlPath), "secret.jar"), []byte("secret-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := MigrateTemplateAI2(buildXmlPath, aixPath, false, 0, cwd, nil, nil)
	if err == nil {
		t.Fatal("AI2 migration succeeded with a build.xml copy escaping the lib dir — expected a loud error")
	}
	if !strings.Contains(err.Error(), "escapes") || !strings.Contains(err.Error(), "..") {
		t.Errorf("error does not name the traversal: %v", err)
	}
}

// D-P2-37: a `..` segment is a traversal attempt even when Clean
// collapses it back inside the lib dir — `${lib.dir}/sub/../dup.jar`
// resolves to a real library, and is still rejected.
func TestP2_D_AI2CopyDotDotInsideFailsLoudly(t *testing.T) {
	buildXmlPath, aixPath, cwd := ai2Fixture(t,
		map[string]string{"${lib.dir}/sub/../dup.jar": "dup.jar"},
		map[string]string{"dup.jar": "dup-bytes"},
	)
	_, err := MigrateTemplateAI2(buildXmlPath, aixPath, false, 0, cwd, nil, nil)
	if err == nil {
		t.Fatal("AI2 migration succeeded with a `..` segment in the build.xml copy — expected a loud error")
	}
	if !strings.Contains(err.Error(), "..") {
		t.Errorf("error does not name the `..` segment: %v", err)
	}
}

// P2 T3 (migrate) — F-12 VERIFIED FIXED by the D11 batch, pinned
// here: Legacy kept a missing lib in aixfy.yml (loud fail at build)
// while AI2 silently dropped it from depsList. After D11 the AI2
// path fails loudly at migrate time for an unmapped/absent lib
// (TestAuditD11AI2LibraryCopyFailureFails, unmapped-lib error), so
// no lib can reach depsList construction un-copied; the Legacy path
// still keeps the missing lib in the yml, which fails loudly at
// build time. Both sides are loud now — nothing is dropped silently.
func TestP2_D_LegacyKeepsMissingLibInYml(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	comp := strings.Replace(auditTestExtJava,
		"@DesignerComponent(version = 1, description = \"Test\")",
		"@DesignerComponent(version = 1, description = \"Test\")\n@UsesLibraries(libraries = \"missing.jar\")", 1)
	comp = strings.Replace(comp,
		"import com.google.appinventor.components.annotations.DesignerComponent;",
		"import com.google.appinventor.components.annotations.DesignerComponent;\nimport com.google.appinventor.components.annotations.UsesLibraries;", 1)
	compDir := filepath.Join(tmpl, "src", "com", "example")
	if err := os.MkdirAll(compDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "TestExt.java"), []byte(comp), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	// No lib/deps directory at all: the lib is missing.
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("legacy migration failed: %v", err)
	}
	yml, err := os.ReadFile(filepath.Join(dest, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(yml), "missing.jar") {
		t.Errorf("legacy aixfy.yml dropped the missing lib instead of keeping it for a loud build failure:\n%s", yml)
	}
}

// P2 T3 (migrate): the template migrator floored min_sdk at 14
// while Rush/Fast clamp to 7, `aixfy create` writes 7 and the
// processor coerces to 7 — the same extension migrated via
// template vs Rush got a different min_sdk, and an extension whose
// .aix declared 7 was silently raised to 14.
func TestP2_D_TemplateMinSdkFloorIsSeven(t *testing.T) {
	tmpDir := t.TempDir()
	tmpl := filepath.Join(tmpDir, "tmpl")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	cwd := filepath.Join(tmpDir, "out")
	if err := os.MkdirAll(cwd, 0755); err != nil {
		t.Fatal(err)
	}
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, cwd, nil, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}
	yml, err := os.ReadFile(filepath.Join(dest, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(yml), "min_sdk: 7") {
		t.Errorf("template migration floored min_sdk above 7:\n%s", yml)
	}
	if strings.Contains(string(yml), "min_sdk: 14") {
		t.Errorf("template migration still floors min_sdk at 14:\n%s", yml)
	}
}

// P2 T3 (migrate) — NEW live finding, not in the ledger: template
// migration fails on every real .aix. The aixfy processor writes
// components.json with "version" and "androidMinSdk" as STRINGS
// ("1", "7" — MetadataGenerator.kt puts version.toString()), but
// ComponentMetadata declared both as int, so ReadAixMetadata
// failed with "cannot unmarshal string into Go struct field
// .0.version of type int" on PropTest's own freshly built .aix.
// Both fields now accept a JSON number or a numeric string.
func TestP2_D_ReadAixMetadataStringNumbers(t *testing.T) {
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "test.aix")
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, e := range []struct{ name, data string }{
		{"TestExt/components.json", `[{"name":"TestExt","version":"3","versionName":"1.0","androidMinSdk":"21"}]`},
		{"TestExt/files/component_build_infos.json", `[{"type":"com.example.TestExt"}]`},
	} {
		cw, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	comps, _, err := ReadAixMetadata(aixPath)
	if err != nil {
		t.Fatalf("ReadAixMetadata on a real-world .aix (string version/minSdk): %v", err)
	}
	if len(comps) != 1 || comps[0].Version != 3 {
		t.Errorf("Version = %+v, want 3", comps)
	}
	if comps[0].AndroidMinSdk != 21 {
		t.Errorf("AndroidMinSdk = %d, want 21", comps[0].AndroidMinSdk)
	}
}

// FV2-01: out-of-place migration run from the source's parent
// directory used to fail for both Rush and Fast: the destination
// is named after the project, and from the parent that name
// points at the source directory itself — which always exists
// and is never empty — so the run died with "destination
// directory ... already exists and is not empty" before doing
// anything. The destination now gets an "-aixfy" suffix in
// that case and the migration succeeds, leaving the source
// untouched.
func TestFV2_01_MigrateRushOutOfPlaceFromParent(t *testing.T) {
	tmpDir, projectDir, rushYmlPath := rushFixture(t)
	// rushFixture names both the directory and the rush.yml
	// project "MyRushExt", so cwd=tmpDir collides exactly.
	dest, err := MigrateRush(rushYmlPath, false, 0, tmpDir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateRush out of place from the parent: %v", err)
	}
	want := filepath.Join(tmpDir, "MyRushExt-aixfy")
	if dest != want {
		t.Errorf("dest = %s, want %s", dest, want)
	}
	if _, err := os.Stat(filepath.Join(want, "aixfy.yml")); err != nil {
		t.Errorf("migrated aixfy.yml missing in %s: %v", want, err)
	}
	if _, err := os.Stat(rushYmlPath); err != nil {
		t.Errorf("source rush.yml is gone after out-of-place migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "src", "com", "example", "myrush", "MyRushExt.java")); err != nil {
		t.Errorf("source tree was modified by out-of-place migration: %v", err)
	}
}

func TestFV2_01_MigrateFastOutOfPlaceFromParent(t *testing.T) {
	tmpDir := t.TempDir()
	projectDir := filepath.Join(tmpDir, "MyFastExtension")
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "src", "Main.java"), []byte("package com.example;\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fastYmlPath := filepath.Join(projectDir, "fast.yml")
	if err := os.WriteFile(fastYmlPath, []byte("author: Test\nmin_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// The destination is named after the source directory, so
	// cwd=tmpDir collides exactly.
	dest, err := MigrateFast(fastYmlPath, false, 0, tmpDir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateFast out of place from the parent: %v", err)
	}
	want := filepath.Join(tmpDir, "MyFastExtension-aixfy")
	if dest != want {
		t.Errorf("dest = %s, want %s", dest, want)
	}
	if _, err := os.Stat(filepath.Join(want, "aixfy.yml")); err != nil {
		t.Errorf("migrated aixfy.yml missing in %s: %v", want, err)
	}
	if _, err := os.Stat(fastYmlPath); err != nil {
		t.Errorf("source fast.yml is gone after out-of-place migration: %v", err)
	}
}

// FV2-01 follow-up: the template migrators had the same
// dest-collision shape as migrate rush/fast — the destination
// is named after the first component, so running an out-of-place
// template migration from the template dir's parent pointed the
// destination at the source dir itself and failed with
// "destination directory ... already exists and is not empty".
// The destination now gets an "-aixfy" suffix in that case.
func TestFV2_01_MigrateTemplateOutOfPlaceFromParent(t *testing.T) {
	tmpDir := t.TempDir()
	// The fixture .aix names its component "TestExt", so the
	// template dir must carry that name for the collision.
	tmpl := filepath.Join(tmpDir, "TestExt")
	writeAuditTemplateSources(t, filepath.Join(tmpl, "src"))
	if err := os.WriteFile(filepath.Join(tmpl, "build.xml"), []byte(`<project name="TestExt"/>`), 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(tmpDir, "TestExt.aix")
	writeAuditAix(t, aixPath, nil)
	// cwd is the template dir's parent: the plain destination
	// name collides with the source dir.
	dest, err := MigrateTemplateLegacy(filepath.Join(tmpl, "build.xml"), aixPath, false, 0, tmpDir, nil, nil)
	if err != nil {
		t.Fatalf("MigrateTemplateLegacy out of place from the parent: %v", err)
	}
	want := filepath.Join(tmpDir, "TestExt-aixfy")
	if dest != want {
		t.Errorf("dest = %s, want %s", dest, want)
	}
	if _, err := os.Stat(filepath.Join(want, "aixfy.yml")); err != nil {
		t.Errorf("migrated aixfy.yml missing in %s: %v", want, err)
	}
	if _, err := os.Stat(filepath.Join(tmpl, "build.xml")); err != nil {
		t.Errorf("source build.xml is gone after out-of-place migration: %v", err)
	}
}
