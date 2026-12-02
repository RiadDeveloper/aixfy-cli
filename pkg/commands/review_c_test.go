package commands

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Review round 2026-11-30, batch F3 (domain C): CLI UX, flags,
// help text, README/docs accuracy.

const reviewCComponentSrc = `package com.example.props.proptest;

@DesignerComponent(version = 1, description = "test component", category = ComponentCategory.EXTENSION)
public class PropTest {
}
`

func reviewCWriteComponent(t *testing.T, dir string) {
	t.Helper()
	srcDir := filepath.Join(dir, "src", "com", "example", "props", "proptest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "PropTest.java"), []byte(reviewCComponentSrc), 0644); err != nil {
		t.Fatal(err)
	}
}

func reviewCTestCommand(t *testing.T, dir string) *TestCommand {
	t.Helper()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return NewTestCommand(fs, services.NewLogger(), nil)
}

// C-R1: `test --init` in a project whose tests already exist flat
// (test/<Class>Test.java) must NOT write a second copy under the
// package-namespaced path, and must say so.
func TestReviewC1InitSkipsExistingFlatTest(t *testing.T) {
	dir := t.TempDir()
	reviewCWriteComponent(t, dir)
	flatTest := filepath.Join(dir, "test", "PropTestTest.java")
	if err := os.MkdirAll(filepath.Join(dir, "test"), 0755); err != nil {
		t.Fatal(err)
	}
	original := "package com.example.props.proptest;\n\npublic class PropTestTest {\n}\n"
	if err := os.WriteFile(flatTest, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	tc := reviewCTestCommand(t, dir)
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit with an existing flat test: exit code %d, want 0 (skip, not fail)", code)
	}
	if got, err := os.ReadFile(flatTest); err != nil || string(got) != original {
		t.Fatalf("runInit touched the existing flat test (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "test", "com", "example", "props", "proptest", "PropTestTest.java")); !os.IsNotExist(err) {
		t.Fatalf("runInit wrote a second copy of the test under the package path")
	}
}

// C-R1: with no test yet, --init still scaffolds the namespaced file.
func TestReviewC1InitCreatesWhenMissing(t *testing.T) {
	dir := t.TempDir()
	reviewCWriteComponent(t, dir)
	tc := reviewCTestCommand(t, dir)
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit with no existing test: exit code %d, want 0", code)
	}
	created := filepath.Join(dir, "test", "com", "example", "props", "proptest", "PropTestTest.java")
	if _, err := os.Stat(created); err != nil {
		t.Fatalf("runInit created no test at %s: %v", created, err)
	}
	// And a second run is idempotent: the file just created is
	// skipped at its own path, no duplicate appears.
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("second runInit: exit code %d, want 0", code)
	}
	count := 0
	_ = filepath.WalkDir(filepath.Join(dir, "test"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "PropTestTest.java" {
			count++
		}
		return nil
	})
	if count != 1 {
		t.Fatalf("two runInit runs left %d PropTestTest.java files, want 1", count)
	}
}

// C-R1: the --init help text must say "every component", not "the
// project's first component".
func TestReviewC1InitHelpText(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"test"})
	if err != nil {
		t.Fatalf("Find(test): %v", err)
	}
	f := cmd.Flags().Lookup("init")
	if f == nil {
		t.Fatal("test has no --init flag")
	}
	if strings.Contains(f.Usage, "first component") {
		t.Fatalf("--init help still says %q", f.Usage)
	}
	if !strings.Contains(f.Usage, "every component") {
		t.Fatalf("--init help does not say every component: %q", f.Usage)
	}
}

// C-R2: `aixfy sync build` must carry --against, like the other
// build flags (the README says it takes the build command's flags
// except --watch).
func TestReviewC2SyncBuildHasAgainstFlag(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"sync", "build"})
	if err != nil {
		t.Fatalf("Find(sync build): %v", err)
	}
	f := cmd.Flags().Lookup("against")
	if f == nil {
		t.Fatal("aixfy sync build has no --against flag")
	}
	if f.Value.Type() != "string" {
		t.Fatalf("aixfy sync build --against is %q, want a string flag", f.Value.Type())
	}
}

// C-R3: the JSON forms of check/size/diff/version must be real,
// parseable JSON carrying the report's data.
func TestReviewC3JSONForms(t *testing.T) {
	check := checkResultJSON(&checkResult{
		path: "out/x.aix", size: 1234,
		components: []checkComponent{{name: "Foo", typ: "com.x.Foo", version: "1"}},
		warnings:   []string{"a warning"},
	})
	b, err := json.Marshal(check)
	if err != nil {
		t.Fatalf("check JSON does not marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("check JSON does not parse: %v", err)
	}
	if m["pass"] != true || m["path"] != "out/x.aix" || m["size_bytes"] != float64(1234) {
		t.Fatalf("check JSON is missing the report data: %s", b)
	}
	if strings.Contains(string(b), "PASS:") {
		t.Fatalf("check JSON carries human text: %s", b)
	}

	failed := checkResultJSON(&checkResult{
		path: "out/x.aix", errors: []string{"no components.json"},
	})
	if failed.Pass {
		t.Fatal("check JSON reports pass with errors present")
	}

	size := sizeResultJSON(&sizeResult{
		path: "out/x.aix", fileSize: 100, uncompressedTotal: 200,
		groups: []sizeGroup{{name: "classes.jar", size: 200, entries: 2}},
	})
	b, err = json.Marshal(size)
	if err != nil {
		t.Fatalf("size JSON does not marshal: %v", err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("size JSON does not parse: %v", err)
	}
	if m["file_size_bytes"] != float64(100) || m["designer_limit_bytes"] != float64(MaxAixSizeBytes) {
		t.Fatalf("size JSON is missing the report data: %s", b)
	}

	diff := diffResultJSON(&diffResult{
		oldPath: "old.aix", newPath: "new.aix", oldSize: 10, newSize: 20,
		groups: []diffGroupDelta{{Name: "classes.jar", Old: 5, New: 8}},
	})
	b, err = json.Marshal(diff)
	if err != nil {
		t.Fatalf("diff JSON does not marshal: %v", err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("diff JSON does not parse: %v", err)
	}
	if m["identical"] != false || m["old_size_bytes"] != float64(10) {
		t.Fatalf("diff JSON is missing the report data: %s", b)
	}

	if v := versionJSON()["version"]; v != utils.PackageVersion {
		t.Fatalf("version JSON reports %v, want %s", v, utils.PackageVersion)
	}
}

// C-R8: a hash-mismatched jar is "failed verification", not "missing".
func TestReviewC8JarResolveDetail(t *testing.T) {
	hashErr := errors.New("jar security: /x/tools/aixfy-category-check.jar failed manifest hash check: manifest wants 7d8c, file is dbe5 — the jar was tampered with or replaced; refusing to run it")
	if got := jarResolveDetail(hashErr); !strings.HasPrefix(got, "failed verification: ") {
		t.Fatalf("hash-mismatch detail = %q, want a 'failed verification' label", got)
	} else if strings.Contains(got, "missing") {
		t.Fatalf("hash-mismatch detail still says missing: %q", got)
	}
	missingErr := errors.New("tools/aixfy-processor.jar not found under the install root")
	if got := jarResolveDetail(missingErr); !strings.HasPrefix(got, "missing: ") {
		t.Fatalf("not-found detail = %q, want a 'missing' label", got)
	}
	// D-05: a bad manifest signature is tampering, not a missing
	// file — the old hash-check-only special case labelled it
	// "missing: ... signature is INVALID".
	sigErr := errors.New("jar security: tools manifest signature is INVALID — the manifest was tampered with or signed with another key")
	if got := jarResolveDetail(sigErr); !strings.HasPrefix(got, "failed verification: ") {
		t.Fatalf("bad-signature detail = %q, want a 'failed verification' label", got)
	} else if strings.Contains(got, "missing") {
		t.Fatalf("bad-signature detail still says missing: %q", got)
	}
	keyErr := errors.New("jar security: manifest key_id \"k9\" is not known to this binary")
	if got := jarResolveDetail(keyErr); !strings.HasPrefix(got, "failed verification: ") {
		t.Fatalf("unknown-key detail = %q, want a 'failed verification' label", got)
	}
	unlistedErr := errors.New("jar security: jar is not listed in the signed tools manifest: /x/optimizers/proguard/planted.jar")
	if got := jarResolveDetail(unlistedErr); !strings.HasPrefix(got, "failed verification: ") {
		t.Fatalf("unlisted-jar detail = %q, want a 'failed verification' label", got)
	}
}

// C-R9: in a project with no editor files, doctor must warn (the
// check examined nothing) instead of passing vacuously; outside a
// project it stays ok but must say nothing was checked.
func TestReviewC9EditorFilesNoFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: 1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status != "warn" {
		t.Fatalf("no editor files in a project: status = %q, want warn: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "nothing was checked") {
		t.Fatalf("in-project warning does not say nothing was checked: %+v", check)
	}
	if check.fix == "" {
		t.Fatalf("in-project warning names no fix: %+v", check)
	}

	outside := t.TempDir()
	d2 := testDoctorCommand(t, outside)
	check2 := d2.checkEditorFiles()
	if check2.status != "ok" {
		t.Fatalf("no editor files outside a project: status = %q, want ok: %+v", check2.status, check2)
	}
	if !strings.Contains(check2.detail, "nothing to check") {
		t.Fatalf("outside-project ok does not say nothing was checked: %+v", check2)
	}
}

// C-R11: with both inputs missing, retrace must name the trace file
// the user actually typed — not the mapping it never got to.
func TestReviewC11RetraceTraceErrorFirst(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// Capture stderr: runRetraceCommand writes its error there.
	oldStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	code := runRetraceCommand(fs, lib, []string{filepath.Join(dir, "nope-trace.txt")}, "", strings.NewReader(""), false)
	w.Close()
	os.Stderr = oldStderr
	out, _ := io.ReadAll(r)
	if code != 1 {
		t.Fatalf("retrace with missing trace and missing mapping: exit code %d, want 1", code)
	}
	if !strings.Contains(string(out), "nope-trace.txt") {
		t.Fatalf("retrace error does not name the trace file: %s", out)
	}
	if strings.Contains(string(out), "no mapping file") {
		t.Fatalf("retrace still reports the mapping first: %s", out)
	}
}
