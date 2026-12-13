package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 7, area B (sync / deps / jetify /
// kotlin): one targeted test per finding, each failing before its
// fix and passing after.

// B7-L4: `aixfy jetify` refused while a build ran even when there
// was nothing to jetify — the file gather happened after both
// locks were taken. The gather now runs first and an empty result
// returns lock-free (the B6-L2 shape, jetify side).
func TestCycle7B_JetifyNoDepsIgnoresBuildLock(t *testing.T) {
	dir, _, fs := cycle4BProjectFS(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: JetTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	j := NewJetifyCommand(fs, services.NewLogger(), lib)

	// A build holds the project lock for the whole test.
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	defer unlock()

	// No dependencies anywhere: the no-op must succeed under the
	// held lock, lock-free.
	var code int
	out, _ := captureStdoutStderr(t, func() { code = j.Run(false, false) })
	if code != 0 {
		t.Fatalf("jetify with no dependencies returned %d while a build held the lock, want 0 (nothing to jetify, no lock needed); output: %s", code, out)
	}
	if !strings.Contains(out, "No dependencies found to jetify.") {
		t.Fatalf("empty jetify output = %q, want it to say no dependencies were found", out)
	}

	// Control: with a jar in deps/ the same held lock must still
	// refuse — the fix skips the locks only for the no-op.
	depsDir := filepath.Join(dir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "x.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	_, errOut := captureStdoutStderr(t, func() { code = j.Run(false, false) })
	if code == 0 {
		t.Fatal("jetify with a jar in deps/ succeeded while a build held the lock, want a loud refusal")
	}
	if !strings.Contains(errOut, "another aixfy build") {
		t.Fatalf("jetify-with-deps refusal stderr = %q, want it to name the running build", errOut)
	}
}

// B7-L5: `deps outdated --update` rewrote only the first
// occurrence of a duplicated coordinate in a section, leaving the
// second at the old version (so the next run re-reported it as
// outdated). Every occurrence in the section is rewritten now.
func TestCycle7B_UpdateCoordLineRewritesAllOccurrences(t *testing.T) {
	lines := []string{"dependencies:", "  - 'com.example:foo:1.0'", "  - 'com.example:foo:1.0'"}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0", "com.example:foo:2.0") {
		t.Fatal("updateCoordLine returned false, want true")
	}
	for i, want := range []string{"dependencies:", "  - 'com.example:foo:2.0'", "  - 'com.example:foo:2.0'"} {
		if lines[i] != want {
			t.Fatalf("line %d = %q, want %q (second occurrence left at the old version)", i, lines[i], want)
		}
	}

	// Duplicates in a flow list on one line are rewritten too,
	// and a duplicate in another section is never touched.
	lines = []string{"dependencies: ['com.example:foo:1.0', 'com.example:foo:1.0']", "compile_time:", "  - 'com.example:foo:1.0'"}
	if !updateCoordLine(lines, "dependencies", "com.example:foo:1.0", "com.example:foo:2.0") {
		t.Fatal("updateCoordLine (flow list) returned false, want true")
	}
	if lines[0] != "dependencies: ['com.example:foo:2.0', 'com.example:foo:2.0']" {
		t.Fatalf("flow line = %q, want both occurrences rewritten", lines[0])
	}
	if lines[2] != "  - 'com.example:foo:1.0'" {
		t.Fatalf("other-section line = %q, must stay untouched", lines[2])
	}

	// No occurrence at all still returns false.
	lines = []string{"dependencies:", "  - 'com.example:bar:1.0'"}
	if updateCoordLine(lines, "dependencies", "com.example:foo:1.0", "com.example:foo:2.0") {
		t.Fatal("updateCoordLine returned true with no occurrence, want false")
	}
}
