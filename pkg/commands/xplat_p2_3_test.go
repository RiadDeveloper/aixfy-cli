package commands

import (
	"strings"
	"testing"
)

// P2-3 (audit 2026-11-23 cross-platform): the generated CI
// workflow is Linux-only (runs-on: ubuntu-latest). That matches
// MIT's Linux build server and is deliberate, not an oversight —
// so per the audit the fix is documentation, not a behaviour
// change: no matrix job, no new flag. This test pins both the
// runner and the reasoning in the generated file, so neither
// silently disappears.
func TestGenerateWorkflowYAMLDocumentsLinuxOnlyRunner(t *testing.T) {
	out := GenerateWorkflowYAML(21, false)
	if !strings.Contains(out, "runs-on: ubuntu-latest") {
		t.Fatal("generated workflow must still run on ubuntu-latest")
	}
	// No Windows/macOS runner is used — the header documents
	// those names in prose, so match the runs-on lines, not the
	// bare strings.
	if strings.Contains(out, "runs-on: windows-latest") || strings.Contains(out, "runs-on: macos-latest") {
		t.Fatal("generated workflow must not emit a Windows/macOS matrix job")
	}
	for _, want := range []string{
		"MIT's build server is",
		"Linux",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("generated workflow must document why it is Linux-only (missing %q):\n%s", want, out)
		}
	}
}
