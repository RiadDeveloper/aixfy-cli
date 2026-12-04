package commands

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// Version-bump guard tests: the diff is exercised through
// versionGuardOutput (the pure decision — what the build prints),
// so every case asserts on the exact warning/note text, including
// the silent ones. The .aix reading and previous-.aix resolution
// are tested against fixtures built here in the test.

func guardTestComps(t *testing.T, doc string) []map[string]interface{} {
	t.Helper()
	comps, err := parseGuardComponents([]byte(doc), "components.json")
	if err != nil {
		t.Fatalf("parseGuardComponents(%s): %v", doc, err)
	}
	return comps
}

// one component with a version and a small block surface; the
// version is a JSON string, like the processor writes it
// ("version": "1").
const guardCompV1 = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
	"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

const guardCompV1Added = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
	"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"},
		{"name": "DoOtherThing", "params": [], "returnType": "void"}],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

const guardCompV1Removed = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
	"methods": [],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

const guardCompV1Changed = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
	"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}, {"name": "flag", "type": "boolean"}], "returnType": "text"}],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

const guardCompV2Added = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "2",
	"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"},
		{"name": "DoOtherThing", "params": [], "returnType": "void"}],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

const guardCompV2Same = `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "2",
	"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
	"events": [{"name": "Done", "params": []}],
	"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`

func TestVersionGuardBlockAddedWithoutBump(t *testing.T) {
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV1Added), "out/com.example.guard.aix")
	if !strings.Contains(warn, "VERSION BUMP NEEDED") {
		t.Fatalf("expected a loud version-bump warning, got warn=%q note=%q", warn, note)
	}
	for _, want := range []string{"Guard", "DoOtherThing", "still 1", "version = 2"} {
		if !strings.Contains(warn, want) {
			t.Errorf("warning should name %q, got:\n%s", want, warn)
		}
	}
}

func TestVersionGuardBlockRemovedWithoutBump(t *testing.T) {
	warn, _ := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV1Removed), "out/com.example.guard.aix")
	if !strings.Contains(warn, "VERSION BUMP NEEDED") {
		t.Fatalf("expected a loud version-bump warning, got %q", warn)
	}
	if !strings.Contains(warn, "DoThing") || !strings.Contains(warn, "removed") {
		t.Errorf("warning should name the removed block DoThing, got:\n%s", warn)
	}
}

func TestVersionGuardSignatureChangedWithoutBump(t *testing.T) {
	warn, _ := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV1Changed), "out/com.example.guard.aix")
	if !strings.Contains(warn, "VERSION BUMP NEEDED") {
		t.Fatalf("expected a loud version-bump warning, got %q", warn)
	}
	if !strings.Contains(warn, "DoThing") || !strings.Contains(warn, "changed") {
		t.Errorf("warning should name the changed block DoThing, got:\n%s", warn)
	}
	// The old and new signatures are both shown, so the developer
	// can see what changed.
	if !strings.Contains(warn, "text: text") || !strings.Contains(warn, "flag: boolean") {
		t.Errorf("warning should show both signatures, got:\n%s", warn)
	}
}

func TestVersionGuardEventAddedWithoutBump(t *testing.T) {
	newDoc := `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
		"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
		"events": [{"name": "Done", "params": []}, {"name": "Failed", "params": [{"name": "message", "type": "text"}]}],
		"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`
	warn, _ := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, newDoc), "out/com.example.guard.aix")
	if !strings.Contains(warn, "Failed") || !strings.Contains(warn, "event") {
		t.Errorf("warning should name the added event Failed, got:\n%s", warn)
	}
}

func TestVersionGuardPropertyChangedWithoutBump(t *testing.T) {
	newDoc := `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
		"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
		"events": [{"name": "Done", "params": []}],
		"blockProperties": [{"name": "Enabled", "type": "text", "rw": "read-write"}]}]`
	warn, _ := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, newDoc), "out/com.example.guard.aix")
	if !strings.Contains(warn, "Enabled") || !strings.Contains(warn, "property") {
		t.Errorf("warning should name the changed property Enabled, got:\n%s", warn)
	}
}

func TestVersionGuardBumpedWithChangesSilent(t *testing.T) {
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV2Added), "out/com.example.guard.aix")
	if warn != "" || note != "" {
		t.Errorf("version bumped with changes must stay silent, got warn=%q note=%q", warn, note)
	}
}

func TestVersionGuardBumpedNoChangesNote(t *testing.T) {
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV2Same), "out/com.example.guard.aix")
	if warn != "" {
		t.Errorf("version bumped with no block changes must not warn, got %q", warn)
	}
	if !strings.Contains(note, "bumped 1 -> 2") || !strings.Contains(note, "no block changes") {
		t.Errorf("expected a bumped-with-no-changes note, got %q", note)
	}
}

func TestVersionGuardNoPreviousSilent(t *testing.T) {
	warn, note := versionGuardOutput(nil, guardTestComps(t, guardCompV1), "")
	if warn != "" || note != "" {
		t.Errorf("no previous .aix must stay silent, got warn=%q note=%q", warn, note)
	}
}

func TestVersionGuardIdenticalSilent(t *testing.T) {
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, guardCompV1), "out/com.example.guard.aix")
	if warn != "" || note != "" {
		t.Errorf("identical blocks must stay silent, got warn=%q note=%q", warn, note)
	}
}

func TestVersionGuardDescriptionOnlySilent(t *testing.T) {
	// A description edit is not a block change: old projects see
	// the same blocks either way, so no bump is needed.
	newDoc := `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
		"methods": [{"name": "DoThing", "description": "A much better description now.", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
		"events": [{"name": "Done", "params": []}],
		"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]}]`
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, newDoc), "out/com.example.guard.aix")
	if warn != "" || note != "" {
		t.Errorf("description-only change must stay silent, got warn=%q note=%q", warn, note)
	}
}

func TestVersionGuardNewComponentIsNoteNotWarning(t *testing.T) {
	newDoc := `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
		"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
		"events": [{"name": "Done", "params": []}],
		"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]},
		{"type": "com.example.guard.Other", "name": "Other", "version": "1",
		"methods": [{"name": "Hello", "params": [], "returnType": "void"}],
		"events": [], "blockProperties": []}]`
	warn, note := versionGuardOutput(guardTestComps(t, guardCompV1), guardTestComps(t, newDoc), "out/com.example.guard.aix")
	if warn != "" {
		t.Errorf("a brand-new component must not warn (nothing to bump), got %q", warn)
	}
	if !strings.Contains(note, "New component Other") {
		t.Errorf("expected a new-component note, got %q", note)
	}
}

func TestVersionGuardRemovedComponentWarns(t *testing.T) {
	oldDoc := `[{"type": "com.example.guard.Guard", "name": "Guard", "version": "1",
		"methods": [{"name": "DoThing", "params": [{"name": "text", "type": "text"}], "returnType": "text"}],
		"events": [{"name": "Done", "params": []}],
		"blockProperties": [{"name": "Enabled", "type": "boolean", "rw": "read-write"}]},
		{"type": "com.example.guard.Gone", "name": "Gone", "version": "3",
		"methods": [{"name": "Vanished", "params": [], "returnType": "void"}],
		"events": [], "blockProperties": []}]`
	warn, _ := versionGuardOutput(guardTestComps(t, oldDoc), guardTestComps(t, guardCompV1), "out/com.example.guard.aix")
	if !strings.Contains(warn, "COMPONENT REMOVED") || !strings.Contains(warn, "Gone") {
		t.Errorf("warning should name the removed component Gone, got:\n%s", warn)
	}
	if !strings.Contains(warn, "Vanished") {
		t.Errorf("warning should name the removed component's blocks, got:\n%s", warn)
	}
}

func TestVersionGuardPerComponent(t *testing.T) {
	// Two components: one bumped with changes (silent), one
	// unbumped with changes (warns, and only about itself).
	oldDoc := `[{"type": "com.example.guard.A", "name": "A", "version": "1",
		"methods": [{"name": "One", "params": [], "returnType": "void"}], "events": [], "blockProperties": []},
		{"type": "com.example.guard.B", "name": "B", "version": "1",
		"methods": [{"name": "Two", "params": [], "returnType": "void"}], "events": [], "blockProperties": []}]`
	newDoc := `[{"type": "com.example.guard.A", "name": "A", "version": "2",
		"methods": [{"name": "One", "params": [], "returnType": "void"}, {"name": "OneMore", "params": [], "returnType": "void"}], "events": [], "blockProperties": []},
		{"type": "com.example.guard.B", "name": "B", "version": "1",
		"methods": [{"name": "Two", "params": [], "returnType": "void"}, {"name": "TwoMore", "params": [], "returnType": "void"}], "events": [], "blockProperties": []}]`
	warn, _ := versionGuardOutput(guardTestComps(t, oldDoc), guardTestComps(t, newDoc), "out/com.example.guard.aix")
	if !strings.Contains(warn, "TwoMore") {
		t.Errorf("warning should name B's added block TwoMore, got:\n%s", warn)
	}
	if strings.Contains(warn, "OneMore") {
		t.Errorf("warning must not name A's added block OneMore (A bumped its version), got:\n%s", warn)
	}
}

func TestCompareGuardVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1", "2", -1}, {"2", "1", 1}, {"1", "1", 0},
		{"1.9", "1.10", -1}, {"1.10", "1.9", 1},
		{"1", "1.0", 0}, {"1.0.0", "1.0.1", -1},
		{"", "1", -1}, {"", "", 0},
	}
	for _, c := range cases {
		if got := compareGuardVersions(c.a, c.b); got != c.want {
			t.Errorf("compareGuardVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParseGuardComponentsStringAndNumberVersions(t *testing.T) {
	// Real builds write the version as a string ("1"); a
	// hand-written file may use a number. Both must parse, and a
	// dotted number must keep its literal (no float64 collapse).
	doc := `[{"type": "com.example.guard.A", "name": "A", "version": "1", "methods": []},
		{"type": "com.example.guard.B", "name": "B", "version": 3, "methods": []},
		{"type": "com.example.guard.C", "name": "C", "version": 1.10, "methods": []}]`
	comps, err := parseGuardComponents([]byte(doc), "components.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := guardVersionString(comps[0]["version"]); got != "1" {
		t.Errorf("string version: got %q, want %q", got, "1")
	}
	if got := guardVersionString(comps[1]["version"]); got != "3" {
		t.Errorf("number version: got %q, want %q", got, "3")
	}
	if got := guardVersionString(comps[2]["version"]); got != "1.10" {
		t.Errorf("dotted number version: got %q, want %q (must not collapse to 1.1)", got, "1.10")
	}
	// A single object (not an array) parses too, like MIT allows.
	single, err := parseGuardComponents([]byte(`{"type": "com.example.guard.A", "name": "A", "version": "1", "methods": []}`), "components.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(single) != 1 {
		t.Errorf("single object: got %d components, want 1", len(single))
	}
}

func writeGuardFixtureAix(t *testing.T, path, descriptor string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("com.example.guard/components.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(descriptor)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadGuardComponentsFromAix(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "prev.aix")
	writeGuardFixtureAix(t, aix, guardCompV1)
	comps, err := readGuardComponentsFromAix(aix)
	if err != nil {
		t.Fatal(err)
	}
	if len(comps) != 1 {
		t.Fatalf("got %d components, want 1", len(comps))
	}
	if got := guardVersionString(comps[0]["version"]); got != "1" {
		t.Errorf("version: got %q, want %q", got, "1")
	}
	sigs := guardBlockSignatures(comps[0])
	if sigs["method:DoThing"] != "DoThing(text: text): text" {
		t.Errorf("method signature: got %q", sigs["method:DoThing"])
	}
	if sigs["property:Enabled"] != "Enabled: boolean (read-write)" {
		t.Errorf("property signature: got %q", sigs["property:Enabled"])
	}

	// No components.json at all is an error, not an empty diff.
	empty := filepath.Join(dir, "empty.aix")
	f, err := os.Create(empty)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	if _, err := zw.Create("com.example.guard/readme.txt"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readGuardComponentsFromAix(empty); err == nil {
		t.Error("expected an error for an .aix with no components.json")
	}
}

func TestResolvePreviousAix(t *testing.T) {
	dir := t.TempDir()
	lgr := services.NewDiscardingLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, lgr, nil)

	// Nothing anywhere: no previous .aix.
	if got, err := bc.resolvePreviousAix(); err != nil || got != "" {
		t.Errorf("no .aix anywhere: got %q, err %v", got, err)
	}

	// Two .aix files in out/: the newest by mtime wins.
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	oldAix := filepath.Join(outDir, "com.example.guard-v1.0.aix")
	newAix := filepath.Join(outDir, "com.example.guard-v2.0.aix")
	writeGuardFixtureAix(t, oldAix, guardCompV1)
	writeGuardFixtureAix(t, newAix, guardCompV1)
	now := time.Now()
	if err := os.Chtimes(oldAix, now.Add(-time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := bc.resolvePreviousAix(); err != nil || got != newAix {
		t.Errorf("newest out/ .aix: got %q, err %v", got, err)
	}

	// The last-build record wins over out/ — even when it points
	// at an older file elsewhere.
	recorded := filepath.Join(dir, "recorded.aix")
	writeGuardFixtureAix(t, recorded, guardCompV1)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{Version: "1.0", AixFile: recorded}); err != nil {
		t.Fatal(err)
	}
	if got, err := bc.resolvePreviousAix(); err != nil || got != recorded {
		t.Errorf("last-build record: got %q, err %v", got, err)
	}

	// A missing recorded file falls back to out/.
	if err := os.Remove(recorded); err != nil {
		t.Fatal(err)
	}
	if got, err := bc.resolvePreviousAix(); err != nil || got != newAix {
		t.Errorf("missing record falls back to out/: got %q, err %v", got, err)
	}

	// --against wins over everything, and must be a real .aix.
	bc.againstAix = oldAix
	if got, err := bc.resolvePreviousAix(); err != nil || got != oldAix {
		t.Errorf("--against: got %q, err %v", got, err)
	}
	bc.againstAix = filepath.Join(dir, "does-not-exist.aix")
	if _, err := bc.resolvePreviousAix(); err == nil {
		t.Error("--against a missing file must fail")
	}
	bc.againstAix = "not-an-aix.txt"
	if _, err := bc.resolvePreviousAix(); err == nil {
		t.Error("--against a non-.aix path must fail")
	}
}

// TestResolvePreviousAixIgnoresForeignRecord (A8R8-03): a
// last-build record pointing at another project's .aix (the
// copied-project case) must not be trusted by the version guard —
// it falls back to this project's own out/ instead of comparing
// against foreign blocks.
func TestResolvePreviousAixIgnoresForeignRecord(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	lgr := services.NewDiscardingLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, lgr, nil)

	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	ownAix := filepath.Join(outDir, "com.example.guard-v1.0.aix")
	writeGuardFixtureAix(t, ownAix, guardCompV1)
	foreign := filepath.Join(other, "foreign.aix")
	writeGuardFixtureAix(t, foreign, guardCompV1)
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{Version: "1.0", AixFile: foreign}); err != nil {
		t.Fatal(err)
	}
	if got, err := bc.resolvePreviousAix(); err != nil || got != ownAix {
		t.Errorf("foreign record must fall back to own out/: got %q, err %v", got, err)
	}
}

func TestRunVersionGuardSilentNoPrevious(t *testing.T) {
	// No previous .aix: the guard returns before touching the
	// logger or the disk. A discarding logger would hide output,
	// so this only proves it does not panic or fail — the
	// silence itself is asserted on versionGuardOutput above.
	dir := t.TempDir()
	lgr := services.NewDiscardingLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, lgr, nil)
	bc.runVersionGuard(nil, "", nil)
}

// TestAgainstLateSnapshotFailurePrintsBanner (A8R4-02) proves the
// --against late-snapshot failure prints the BUILD FAILED banner
// like every other build failure: build PropTest once, then rebuild
// with --against a copy of its own .aix while deleting that copy
// mid-build — after the up-front validation has passed (the
// "Compiling sources" marker) but before the late snapshot, which
// runs after DEX generation. Before the fix the build exited 1
// with the error line and no banner; after it, the banner is
// printed. Gated on AIXFY_TEST_FULL=1: two full builds, ~3 minutes.
func TestAgainstLateSnapshotFailurePrintsBanner(t *testing.T) {
	if os.Getenv("AIXFY_TEST_FULL") == "" {
		t.Skip("set AIXFY_TEST_FULL=1 to run the --against banner build (two ~90s builds)")
	}
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "PropTest")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("PropTest fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	prevAix := buildKtDepsCopy(t, bin, fixture, tmp, "PropTest", nil)
	proj := filepath.Join(tmp, "PropTest")
	againstPath := filepath.Join(tmp, "against.aix")
	data, err := os.ReadFile(prevAix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(againstPath, data, 0644); err != nil {
		t.Fatal(err)
	}

	logPath := filepath.Join(tmp, "against-build.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "build", "--force", "--maven", "--against", againstPath)
	cmd.Dir = proj
	cmd.Env = javaEnv(t)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatal(err)
	}
	// Delete the --against file as soon as compilation starts:
	// validation has passed by then, the snapshot is still a full
	// compile + merge + DEX away.
	deleted := false
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		logData, _ := os.ReadFile(logPath)
		if strings.Contains(string(logData), "Compiling sources") {
			if err := os.Remove(againstPath); err != nil {
				logFile.Close()
				t.Fatalf("removing --against file mid-build: %v", err)
			}
			deleted = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !deleted {
		logFile.Close()
		t.Fatal("build never reached Compiling sources within 3 minutes; --against file left in place")
	}
	waitErr := cmd.Wait()
	logFile.Close()
	if waitErr == nil {
		t.Fatal("build succeeded with the --against file deleted mid-build; want exit 1 at the late snapshot")
	}
	logData, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(logData)
	if !strings.Contains(log, "version-bump guard failed") {
		t.Fatalf("log must name the version-bump guard failure, got:\n%s", log)
	}
	if !strings.Contains(log, "BUILD FAILED") {
		t.Fatalf("late-snapshot failure printed no BUILD FAILED banner, got:\n%s", log)
	}
}
