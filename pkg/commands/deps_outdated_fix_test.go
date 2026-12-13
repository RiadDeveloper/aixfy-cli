package commands

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Repro (D3): "g:a:jar:tests:1.0" updated to 2.0 must stay
// "g:a:jar:tests:2.0" — dropping the "jar" packaging segment turns it
// into "g:a:tests:2.0", which re-parses with "tests" as the packaging
// instead of the classifier.
func TestAuditDepsOutdatedKeepsJarPackagingWithClassifier(t *testing.T) {
	parsed, err := resolver.ParseArtifactCoordinate("com.example:demo:jar:tests:1.0")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	got := updatedCoordinate(parsed, "2.0")
	if got != "com.example:demo:jar:tests:2.0" {
		t.Fatalf("BUG: updated coordinate = %q, want %q", got, "com.example:demo:jar:tests:2.0")
	}
	reparsed, err := resolver.ParseArtifactCoordinate(got)
	if err != nil {
		t.Fatalf("re-parse of %q: %v", got, err)
	}
	if reparsed.Packaging != "jar" || reparsed.Classifier != "tests" || reparsed.Version != "2.0" {
		t.Fatalf("BUG: re-parsed %q as packaging=%q classifier=%q version=%q", got, reparsed.Packaging, reparsed.Classifier, reparsed.Version)
	}
}

// The non-jar packaging and plain cases must keep working.
func TestAuditDepsOutdatedUpdatedCoordinateShapes(t *testing.T) {
	cases := []struct{ in, latest, want string }{
		{"com.example:demo:1.0", "2.0", "com.example:demo:2.0"},
		{"com.example:demo:aar:1.0", "2.0", "com.example:demo:aar:2.0"},
		{"com.example:demo:aar:tests:1.0", "2.0", "com.example:demo:aar:tests:2.0"},
		{"com.example:demo:jar:1.0", "2.0", "com.example:demo:2.0"},
	}
	for _, c := range cases {
		parsed, err := resolver.ParseArtifactCoordinate(c.in)
		if err != nil {
			t.Fatalf("parse %q: %v", c.in, err)
		}
		if got := updatedCoordinate(parsed, c.latest); got != c.want {
			t.Errorf("updatedCoordinate(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// P2 T1 11a: "cr"/"cr1" are pre-release markers, not stable versions.
func TestAuditDepsOutdatedCrIsUnstable(t *testing.T) {
	for _, v := range []string{"1.0-cr1", "1.0cr1", "1.0-CR1", "1.0-cr"} {
		if isStableVersion(v) {
			t.Errorf("isStableVersion(%q) = true, want false", v)
		}
	}
}

// P2 T1 11b: a pre-release marker glued to the version without a
// separator ("1.0alpha1") is still a pre-release.
func TestAuditDepsOutdatedSeparatorlessPrereleaseIsUnstable(t *testing.T) {
	for _, v := range []string{"1.0alpha1", "1.0beta2", "1.0rc1", "1.0RC1", "1.0preview1", "1.0m1", "1.0dev1", "1.0-SNAPSHOT", "1.0.SNAPSHOT"} {
		if isStableVersion(v) {
			t.Errorf("isStableVersion(%q) = true, want false", v)
		}
	}
	// ...but a marker as a substring of a longer word is not one:
	// "devtools" is a name, not a pre-release.
	for _, v := range []string{"1.0", "2.0", "1.0-devtools", "1.0.20240101", "1.0-final"} {
		if !isStableVersion(v) {
			t.Errorf("isStableVersion(%q) = false, want true", v)
		}
	}
}

// P2 T1 11c: snapshots come in both spellings.
func TestAuditDepsOutdatedSnapshotSpellings(t *testing.T) {
	for _, v := range []string{"1.0-SNAPSHOT", "1.0-snapshot", "1.0.SNAPSHOT", "1.0.snapshot"} {
		if !isSnapshotVersion(v) {
			t.Errorf("isSnapshotVersion(%q) = false, want true", v)
		}
	}
	for _, v := range []string{"1.0", "1.0-alpha1", "1.0-snapshots"} {
		if isSnapshotVersion(v) {
			t.Errorf("isSnapshotVersion(%q) = true, want false", v)
		}
	}
}

// P2 T1 11d: a missing artifact is not a network failure — the
// note must say so.
func TestAuditDepsOutdatedVersionsNote(t *testing.T) {
	if got := versionsNote(nil, nil); got != "not found in the repository — not checked" {
		t.Errorf("versionsNote(nil, nil) = %q", got)
	}
	if got := versionsNote(nil, errors.New("unreachable")); got != "could not reach the repository — not checked" {
		t.Errorf("versionsNote(nil, err) = %q", got)
	}
	if got := versionsNote([]resolver.MavenVersion{{Original: "1.0"}}, nil); got != "" {
		t.Errorf("versionsNote(versions, nil) = %q, want empty", got)
	}
}

// B-P2-16: `aixfy deps outdated` never looked at the `override:`
// section, so an override pinning an old version was never
// reported. An override entry must show up under its own heading
// like every other section — a local-file entry proves the
// section is checked without needing any network.
// FIMP-8: --update must not leave aixfy.yml listing versions the
// sync never fetched. The repo publishes demo 2.0 (so the yml is
// rewritten to 2.0) but 404s the 2.0 POM, so the sync fails — the
// yml must come back to 1.0. The tool tree is symlinked in so the
// dev-deps stage passes locally and the failure is the project
// sync itself.
func TestRunOutdatedUpdateRestoresYmlWhenSyncFails(t *testing.T) {
	const metadata = `<metadata><groupId>com.example</groupId><artifactId>demo</artifactId>` +
		`<versioning><versions><version>1.0</version><version>2.0</version></versions></versioning></metadata>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/com/example/demo/maven-metadata.xml" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(metadata))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	symlinkRepoToolTree(t, ideRepoRoot(t), dir)
	// resolver: maven — the default (Gradle) resolver cannot reach
	// the network in this sandbox and hangs for minutes; Maven fails
	// fast on the 404, which is the failure this test needs.
	yml := "author: Test\nversion: '1.0'\nresolver: maven\nrepositories:\n  - '" + srv.URL + "'\ndependencies:\n  - 'com.example:demo:1.0'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	code := 0
	captureStdout(t, func() {
		code = dc.RunOutdated(true)
	})
	if code == 0 {
		t.Fatalf("RunOutdated(true) = 0, want non-zero (the demo:2.0 POM is a 404, so the sync must fail)")
	}
	after, err := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(after), "2.0") || !strings.Contains(string(after), "com.example:demo:1.0") {
		t.Fatalf("aixfy.yml was not restored after the failed sync:\n%s", after)
	}
}

func TestRunOutdatedChecksOverrideSection(t *testing.T) {
	dir := t.TempDir()
	yml := "author: Test\nversion: '1.0'\noverride:\n  - 'my-fixed-lib.jar'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), nil)
	out := captureStdout(t, func() {
		if code := dc.RunOutdated(false); code != 0 {
			t.Errorf("RunOutdated = %d, want 0", code)
		}
	})
	if !strings.Contains(out, "override") {
		t.Fatalf("RunOutdated output %q has no override section", out)
	}
	if !strings.Contains(out, "my-fixed-lib.jar") || !strings.Contains(out, "local file") {
		t.Fatalf("RunOutdated output %q does not list the override entry", out)
	}
}

// P2 T1 11e: a broken aixfy.yml must name the problem, not just say
// the load failed.
func TestAuditDepsOutdatedLoadConfigErrorHasDetail(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("dependencies: [unclosed\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), nil)
	_, errOut := captureStdoutStderr(t, func() {
		if code := dc.RunOutdated(false); code != 1 {
			t.Errorf("RunOutdated(broken config) = %d, want 1", code)
		}
	})
	if !strings.Contains(errOut, "Failed to load the config file aixfy.yml:") {
		t.Errorf("RunOutdated(broken config) did not include the load error detail: %q", errOut)
	}
}

// P2 T1 11g: flow-style lists must update in place, not warn-skipped.
func TestAuditDepsOutdatedFlowStyleUpdate(t *testing.T) {
	cases := []struct {
		name     string
		lines    []string
		section  string
		old, new string
		want     []string
	}{
		{
			"single-line flow",
			[]string{"dependencies: [com.example:foo:1.0, com.example:bar:1.0]", "version: '1.0'"},
			"dependencies", "com.example:foo:1.0", "com.example:foo:2.0",
			[]string{"dependencies: [com.example:foo:2.0, com.example:bar:1.0]", "version: '1.0'"},
		},
		{
			"quoted single-line flow",
			[]string{"dependencies: ['com.example:foo:1.0']"},
			"dependencies", "com.example:foo:1.0", "com.example:foo:2.0",
			[]string{"dependencies: ['com.example:foo:2.0']"},
		},
		{
			"multi-line flow",
			[]string{"dependencies: [", "  'com.example:foo:1.0',", "  'com.example:bar:1.0',", "]"},
			"dependencies", "com.example:foo:1.0", "com.example:foo:2.0",
			[]string{"dependencies: [", "  'com.example:foo:2.0',", "  'com.example:bar:1.0',", "]"},
		},
		{
			"block list still works",
			[]string{"dependencies:", "  - 'com.example:foo:1.0'", "  - 'com.example:bar:1.0'"},
			"dependencies", "com.example:foo:1.0", "com.example:foo:2.0",
			[]string{"dependencies:", "  - 'com.example:foo:2.0'", "  - 'com.example:bar:1.0'"},
		},
	}
	for _, c := range cases {
		lines := append([]string{}, c.lines...)
		if !updateCoordLine(lines, c.section, c.old, c.new) {
			t.Errorf("%s: updateCoordLine returned false, want true", c.name)
			continue
		}
		for i := range c.want {
			if lines[i] != c.want[i] {
				t.Errorf("%s: line %d = %q, want %q", c.name, i, lines[i], c.want[i])
			}
		}
	}
	// A flow list under another section is never touched.
	lines := []string{"compile_time: [com.example:foo:1.0]"}
	if updateCoordLine(lines, "dependencies", "com.example:foo:1.0", "com.example:foo:2.0") {
		t.Errorf("flow list under compile_time was updated for section dependencies: %v", lines)
	}
}

// Final round (2026-11-23): single-letter "a1"/"b1" are Maven
// pre-releases (a/b followed by a digit expands to alpha/beta),
// so "1.0-a1" must not be reported as the latest stable version.
// A bare "a"/"b" with no digit is an unknown qualifier that Maven
// sorts after a release, so it stays stable.
func TestFinalResolverOutdatedSingleLetterPrerelease(t *testing.T) {
	for _, v := range []string{"1.0-a1", "1.0a1", "1.0-b2", "1.0b1", "1.0.0a1"} {
		if isStableVersion(v) {
			t.Errorf("isStableVersion(%q) = true, want false", v)
		}
	}
	for _, v := range []string{"1.0-a", "1.0-b", "1.0", "2.0"} {
		if !isStableVersion(v) {
			t.Errorf("isStableVersion(%q) = false, want true", v)
		}
	}
}

// Final round (2026-11-23): a flow list whose "[" opens on its own
// line under the section header must update in place.
func TestFinalResolverOutdatedFlowBracketOwnLine(t *testing.T) {
	lines := []string{"dependencies:", "  [com.example:foo:1.0,", "   com.example:bar:1.0]"}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0", "com.example:foo:2.0") {
		t.Fatalf("updateCoordLine returned false, want true (lines: %q)", lines)
	}
	if lines[1] != "  [com.example:foo:2.0," {
		t.Errorf("line 1 = %q, want the updated coordinate", lines[1])
	}
	if lines[2] != "   com.example:bar:1.0]" {
		t.Errorf("line 2 = %q, want untouched", lines[2])
	}
}
