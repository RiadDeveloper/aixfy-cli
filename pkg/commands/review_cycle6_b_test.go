package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 6, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

// B6-M1 + B6-L3: gradleExcludeRules silently dropped the version /
// classifier / packaging segment of an excludes entry (rendering a
// bare group+module rule that excludes every version), and dropped
// empty segments the same way (widening a Maven no-op into a
// whole-group/module exclusion). Both now fail loudly, naming the
// entry and pointing at `resolver: maven`.
func TestCycle6B_GradleExcludeRulesVersionedAndEmpty(t *testing.T) {
	// B6-M1: the versioned form — including the create template's
	// own example — plus classifier and packaging forms.
	for _, bad := range []string{
		"com.example:foo:1.0",
		"com.example:foo:sources",
		"com.example:foo:sources:1.0",
		"com.example:foo:jar:1.0",
		"com.example:foo:jar:sources:1.0",
		"com.example:foo:*:1.0",
	} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (Gradle cannot express a version/classifier segment)", bad)
		} else if !strings.Contains(err.Error(), bad) || !strings.Contains(strings.ToLower(err.Error()), "maven") {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry and the Maven-only behaviour", bad, err)
		}
	}

	// B6-L3: empty-segment entries — Maven matches nothing with
	// these, Gradle would exclude a whole group or module.
	for _, bad := range []string{
		"com.example:foo:",
		"com.example::1.0",
		":foo:1.0",
		"com.example:",
		"",
		"  ",
		":",
	} {
		if _, err := gradleExcludeRules([]string{bad}); err == nil {
			t.Fatalf("gradleExcludeRules(%q) succeeded, want a loud error (an empty segment matches nothing under Maven)", bad)
		} else if !strings.Contains(err.Error(), bad) {
			t.Fatalf("gradleExcludeRules(%q) error = %v, want it to name the entry", bad, err)
		}
	}

	// `*:*:1.0` gets the wildcard+version message, not "excludes
	// every dependency" (under Maven it excludes every dependency
	// at version 1.0 only).
	if _, err := gradleExcludeRules([]string{"*:*:1.0"}); err == nil {
		t.Fatal("gradleExcludeRules(*:*:1.0) succeeded, want a loud error")
	} else if strings.Contains(err.Error(), "excludes every dependency") {
		t.Fatalf("gradleExcludeRules(*:*:1.0) error = %v, must not claim it excludes every dependency", err)
	}

	// Controls: the forms that still render.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"com.example:foo", `exclude group: "com.example", module: "foo"`},
		{"com.example", `exclude group: "com.example"`},
		{"com.example:foo:*", `exclude group: "com.example", module: "foo"`},
		{"com.example:*:*", `exclude group: "com.example"`},
		{"*:foo:*", `exclude module: "foo"`},
	} {
		rules, err := gradleExcludeRules([]string{tc.in})
		if err != nil {
			t.Fatalf("gradleExcludeRules(%q) = error %v, want it to render", tc.in, err)
		}
		if !strings.Contains(rules, tc.want) {
			t.Fatalf("gradleExcludeRules(%q) = %q, want it to contain %q", tc.in, rules, tc.want)
		}
	}
}

// B6-L1: B5-L4 closed only one direction (a build already running
// when jetify starts is seen by the marker scan). A build that
// STARTS while jetify is running registers its marker and probes
// the store-clean lock — so jetify must hold that lock for the
// whole run, exactly mirroring RunDepsClean. The run is stretched
// by a wide deps/ tree (the file scan happens after the lock is
// taken and before the missing-Java failure), and a second project
// sharing the same AIXFY home plays the build starting mid-jetify.
func TestCycle6B_JetifyHoldsStoreCleanLockAgainstMidRunBuild(t *testing.T) {
	dir, home, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: JetTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Fake tool tree in the project dir so JetifierJar() resolves:
	// with no manifest at the root, verifyOwnJar only warns and
	// proceeds. Without it jetify fails before ever scanning.
	toolsDir := filepath.Join(dir, "tools")
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"aixfy-processor.jar", "jetifier.jar"} {
		if err := os.WriteFile(filepath.Join(toolsDir, name), []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// A wide deps/ tree: the file scan after the lock is taken
	// runs long enough to probe a build mid-run.
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	const files = 20000
	for i := 0; i < files; i++ {
		if err := os.WriteFile(filepath.Join(depsDir, fmt.Sprintf("f%05d.jar", i)), []byte{}, 0644); err != nil {
			t.Fatal(err)
		}
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	j := NewJetifyCommand(fs, services.NewLogger(), lib)

	done := make(chan int, 1)
	go func() { done <- j.Run(false, false) }()

	// Wait for jetify to take the store-clean lock (it is taken
	// before the marker scan, so it appears almost immediately
	// and stays held for the whole run).
	lockPath := filepath.Join(home, storeCleanLockFileName)
	deadline := time.Now().Add(30 * time.Second)
	seen := false
	for time.Now().Before(deadline) {
		if _, err := os.Stat(lockPath); err == nil {
			seen = true
			break
		}
		select {
		case code := <-done:
			t.Fatalf("jetify finished (code %d) before the store-clean lock was ever observed — the lock is not held during the run", code)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if !seen {
		t.Fatal("jetify never took the store-clean lock while running (no lock file appeared within 30s)")
	}

	// A build in a second project sharing this home, starting now,
	// must refuse on the held store-clean lock.
	dir2 := t.TempDir()
	fs2, err := services.NewFileService(dir2, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (second project): %v", err)
	}
	if _, err := acquireBuildLock(fs2); err == nil {
		t.Fatal("a build starting mid-jetify acquired the build lock, want a loud refusal on the store-clean lock jetify holds")
	} else if !strings.Contains(err.Error(), "deps clean") {
		t.Fatalf("mid-jetify build refusal = %v, want it to name the deps clean lock", err)
	}

	// Once jetify is done, the same build proceeds: the refusal
	// was the held lock, not something else.
	<-done
	release, err := acquireBuildLock(fs2)
	if err != nil {
		t.Fatalf("build after jetify finished still refused: %v", err)
	}
	release()
}

// B6-L2: a real `deps clean` on an existing-but-empty store still
// took the build lock and refused while a build ran — the B5-L3
// "empty-store" early return only fired when the store directory
// was missing. An existing-but-empty store is a no-op clean and
// must take no lock at all.
func TestCycle6B_DepsCleanEmptyExistingStoreIgnoresBuildLock(t *testing.T) {
	dc, fs := cycle5BDepsCleanProject(t)
	// cycle5BDepsCleanProject mkdirs the store, and it holds no
	// files — the exact case B5-L3 missed.
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	defer unlock()
	var code int
	out := captureStdout(t, func() { code = dc.RunDepsClean(false) })
	if code != 0 {
		t.Fatalf("real deps clean on an empty existing store returned %d while a build held the lock, want 0 (nothing to delete, no lock needed)", code)
	}
	if !strings.Contains(out, "empty") {
		t.Fatalf("empty-store clean output = %q, want it to say the store is empty", out)
	}
}

// B6-M1 (template half): the create template documented `excludes:`
// with a versioned coordinate as its example — the exact form the
// Gradle resolver (the default) now rejects loudly. The template
// must show the unversioned form and say version-scoped excludes
// need `resolver: maven`.
func TestCycle6B_CreateTemplateExcludesExampleIsUnversioned(t *testing.T) {
	yml := configYml(true, false, "com.example.test", "Test")
	// Scope the check to the excludes block: the same
	// `com.example:foo-bar:1.2.3` coordinate legitimately appears
	// under `compile_time:` and `provided_dependencies:` above it
	// (full coordinates are correct there), so a whole-template
	// substring check would false-positive on those.
	idx := strings.Index(yml, "# Dependencies to skip during resolve")
	if idx < 0 {
		t.Fatal("create template has no excludes block")
	}
	rest := yml[idx:]
	if end := strings.Index(rest, "# ---"); end >= 0 {
		rest = rest[:end]
	}
	if strings.Contains(rest, "com.example:foo-bar:1.2.3") {
		t.Fatal("create template still documents the versioned excludes example (com.example:foo-bar:1.2.3), which the Gradle resolver rejects")
	}
	if !strings.Contains(rest, "'com.example:foo-bar'") {
		t.Fatalf("create template excludes example is not the unversioned form, got:\n%s", rest)
	}
	if !strings.Contains(rest, "resolver: maven") {
		t.Fatal("create template excludes comment does not point version-scoped excludes at resolver: maven")
	}
}
