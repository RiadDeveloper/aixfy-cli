package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 13, area C: installer / uninstall / upgrade
// / release scripts + jar security. Each test pins one C8R13
// finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r13-c.md.

// ---------------------------------------------------------------------------
// C8R13-01: a dist missing one of the three gate-unlisted jars
// (tools/aixfy-category-check.jar, tools/desugar_jdk_libs-2.1.5.jar,
// tools/desugar_jdk_libs_configuration-2.1.5.jar) installs with
// exit 0, and doctor afterwards fails it with "missing:", which
// matches no R-22 filter — not even under a signed manifest.
// ---------------------------------------------------------------------------

// c8r13MissingJarDist returns a fake dist with exactly one of the
// three C8R13-01 jars deleted. fakeDist carries all three as
// minimal valid zips (package.sh step 5 requires them now), so
// deleting one is the missing-jar shape, not an already-absent
// one.
func c8r13MissingJarDist(t *testing.T, jar string) string {
	t.Helper()
	dist := fakeDist(t)
	if err := os.Remove(filepath.Join(dist, filepath.FromSlash(jar))); err != nil {
		t.Fatal(err)
	}
	return dist
}

// c8r13AssertGateRefusal fails unless the install was refused by
// the --from-dir gate's presence check: exit 1, naming the
// missing jar, claiming no success, leaving nothing behind.
func c8r13AssertGateRefusal(t *testing.T, out string, err error, jar, installDir string) {
	t.Helper()
	if err == nil {
		t.Fatalf("install from a dist missing %s succeeded, want refusal:\n%s", jar, out)
	}
	if !strings.Contains(out, "missing tool jars") || !strings.Contains(out, jar) {
		t.Errorf("missing-%s refusal is not the --from-dir gate naming it:\n%s (C8R13-01)", jar, out)
	}
	if strings.Contains(out, "has tool jars that are not valid jar files") {
		t.Errorf("missing-%s refusal came from the gate's validity check, want the presence check:\n%s (C8R13-01)", jar, out)
	}
	if strings.Contains(out, "Verified:") {
		t.Errorf("missing-%s install still claims Verified:\n%s (C8R13-01)", jar, out)
	}
	assertInstallTreeGone(t, installDir)
}

// TestInstallShC8R13MissingCategoryCheckJarRefusedByGate
// (C8R13-01, live sh): a dist with tools/aixfy-category-check.jar
// deleted must be refused by the --from-dir gate, before any copy
// happens — not installed with exit 0.
func TestInstallShC8R13MissingCategoryCheckJarRefusedByGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := c8r13MissingJarDist(t, "tools/aixfy-category-check.jar")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	c8r13AssertGateRefusal(t, out, err, "tools/aixfy-category-check.jar", installDir)
}

// TestInstallShC8R13MissingDesugarLibsJarRefusedByGate
// (C8R13-01, live sh): the same shape for
// tools/desugar_jdk_libs-2.1.5.jar.
func TestInstallShC8R13MissingDesugarLibsJarRefusedByGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := c8r13MissingJarDist(t, "tools/desugar_jdk_libs-2.1.5.jar")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	c8r13AssertGateRefusal(t, out, err, "tools/desugar_jdk_libs-2.1.5.jar", installDir)
}

// TestInstallShC8R13MissingDesugarConfigJarRefusedByGate
// (C8R13-01, live sh): the same shape for
// tools/desugar_jdk_libs_configuration-2.1.5.jar.
func TestInstallShC8R13MissingDesugarConfigJarRefusedByGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := c8r13MissingJarDist(t, "tools/desugar_jdk_libs_configuration-2.1.5.jar")
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	c8r13AssertGateRefusal(t, out, err, "tools/desugar_jdk_libs_configuration-2.1.5.jar", installDir)
}

// TestInstallShC8R13MissingCategoryCheckJarWithSignedManifestRefusedByGate
// (C8R13-01, live sh): the signed-manifest variant — a dist with
// the category-check jar deleted AND a signed manifest pair still
// in place must be refused by the --from-dir gate. The manifest
// check only hash-checks the processor jar, so without the gate
// this dist installed with exit 0 ("Verified: signed tools
// manifest matches") while doctor failed it afterwards.
func TestInstallShC8R13MissingCategoryCheckJarWithSignedManifestRefusedByGate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	dist := c8r13MissingJarDist(t, "tools/aixfy-category-check.jar")
	distManifest(t, dist, `{"version":"good"}`, true)
	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	c8r13AssertGateRefusal(t, out, err, "tools/aixfy-category-check.jar", installDir)
	if strings.Contains(out, "signed tools manifest matches") {
		t.Errorf("missing-jar install with a signed manifest still claims the manifest matches:\n%s (C8R13-01)", out)
	}
}

// TestInstallShC8R13GateListsThreeJarsPresenceOnly (C8R13-01,
// text pin): install.sh's --from-dir gate must list the three
// jars for presence, and must NOT validity-check them there — a
// present-but-pointer / CRC-corrupt / garbage jar must still
// reach the R-22 gate (TestInstallShC8R8InvalidCategoryCheckJar-
// RefusedByR22Gate, TestInstallShC8R11CrcCorruptCategoryCheck-
// RefusedByR22Gate, TestInstallShC8R12LfsPointer*).
func TestInstallShC8R13GateListsThreeJarsPresenceOnly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// The C8R13-01 presence-only block lists exactly the three
	// jars and appends a missing one to missing_jars.
	blockIdx := strings.Index(text, "# C8R13-01: the category-check jar and the two desugar JDK-libs")
	if blockIdx < 0 {
		t.Fatal("install.sh has no C8R13-01 gate block")
	}
	blockEnd := strings.Index(text[blockIdx:], "  done\n")
	if blockEnd < 0 {
		t.Fatal("install.sh C8R13-01 gate block has no closing done")
	}
	block := text[blockIdx : blockIdx+blockEnd]
	for _, want := range []string{
		`"tools/aixfy-category-check.jar"`,
		`"tools/desugar_jdk_libs-2.1.5.jar"`,
		`"tools/desugar_jdk_libs_configuration-2.1.5.jar"`,
		`missing_jars="$missing_jars $jar"`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("install.sh C8R13-01 gate block is missing %q", want)
		}
	}
	// No validity check in that block: neither the 2-byte check
	// nor the deep check may see these jars at the gate.
	for _, forbidden := range []string{"is_valid_jar_file", "is_deep_valid_jar_file", "invalid_jars"} {
		if strings.Contains(block, forbidden) {
			t.Errorf("install.sh C8R13-01 gate block must be presence-only, but it mentions %q", forbidden)
		}
	}
	// Each of the three paths occurs exactly once in install.sh:
	// in the C8R13-01 block, not in the fixed validity list.
	for _, jar := range []string{
		`"tools/aixfy-category-check.jar"`,
		`"tools/desugar_jdk_libs-2.1.5.jar"`,
		`"tools/desugar_jdk_libs_configuration-2.1.5.jar"`,
	} {
		if n := strings.Count(text, jar); n != 1 {
			t.Errorf("install.sh lists %s %d times, want exactly once (C8R13-01 presence-only block)", jar, n)
		}
	}
}

// TestInstallPs1C8R13GateListsThreeJarsPresenceOnly (C8R13-01,
// text pins): no PowerShell in this sandbox, so these guard the
// script text (the live check is the CI windows-latest installer
// job) — the same pattern as
// TestInstallPs1C8R12LfsPointerFilterAndSwapRollbackPhrase. The
// ps1 --from-dir gate must list the three jars for presence, and
// must NOT validity-check them there, or a pointer jar would be
// refused by the gate instead of reaching the R-22 filter.
func TestInstallPs1C8R13GateListsThreeJarsPresenceOnly(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	blockIdx := strings.Index(text, "# C8R13-01: the category-check jar and the two desugar JDK-libs")
	if blockIdx < 0 {
		t.Fatal("install.ps1 has no C8R13-01 gate block")
	}
	blockEnd := strings.Index(text[blockIdx:], "\n    }\n")
	if blockEnd < 0 {
		t.Fatal("install.ps1 C8R13-01 gate block has no closing brace")
	}
	block := text[blockIdx : blockIdx+blockEnd]
	for _, want := range []string{
		`"tools/aixfy-category-check.jar"`,
		`"tools/desugar_jdk_libs-2.1.5.jar"`,
		`"tools/desugar_jdk_libs_configuration-2.1.5.jar"`,
		`if (-not (Test-Path -LiteralPath $full)) { $missingJars += $jar }`,
	} {
		if !strings.Contains(block, want) {
			t.Errorf("install.ps1 C8R13-01 gate block is missing %q", want)
		}
	}
	for _, forbidden := range []string{"Test-ValidJarFile", "Test-DeepValidJarFile", "$invalidJars"} {
		if strings.Contains(block, forbidden) {
			t.Errorf("install.ps1 C8R13-01 gate block must be presence-only, but it mentions %q", forbidden)
		}
	}
	// Each of the three paths occurs exactly once in install.ps1:
	// in the C8R13-01 block, not in the fixed validity list.
	for _, jar := range []string{
		`"tools/aixfy-category-check.jar"`,
		`"tools/desugar_jdk_libs-2.1.5.jar"`,
		`"tools/desugar_jdk_libs_configuration-2.1.5.jar"`,
	} {
		if n := strings.Count(text, jar); n != 1 {
			t.Errorf("install.ps1 lists %s %d times, want exactly once (C8R13-01 presence-only block)", jar, n)
		}
	}
	// The presence-only block sits before the copy, inside the
	// -FromDir block, so the refusal happens before anything is
	// installed.
	fromDirIdx := strings.Index(text, "if ($FromDir) {")
	copyIdx := strings.Index(text, "Copy-Item -LiteralPath $exe")
	if fromDirIdx < 0 || copyIdx < 0 || !(fromDirIdx < blockIdx && blockIdx < copyIdx) {
		t.Error("install.ps1 C8R13-01 gate block must sit inside the -FromDir block, before the copy")
	}
}

// TestPackageShC8R13RequiresThreeJars (C8R13-01, text pin):
// package.sh step 5 must require the three jars, so the official
// packaging path cannot produce a dist missing one.
func TestPackageShC8R13RequiresThreeJars(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	stepIdx := strings.Index(text, "# 5. Smoke test:")
	if stepIdx < 0 {
		t.Fatal("package.sh has no step 5 smoke test")
	}
	stepEnd := strings.Index(text[stepIdx:], "# 6. Regenerate")
	if stepEnd < 0 {
		t.Fatal("package.sh step 5 has no following step 6")
	}
	step := text[stepIdx : stepIdx+stepEnd]
	for _, jar := range []string{
		`"tools/aixfy-category-check.jar"`,
		`"tools/desugar_jdk_libs-2.1.5.jar"`,
		`"tools/desugar_jdk_libs_configuration-2.1.5.jar"`,
	} {
		if !strings.Contains(step, jar) {
			t.Errorf("package.sh step 5 does not require %s (C8R13-01)", jar)
		}
	}
}

// TestPackageBatC8R13RequiresThreeJars (C8R13-01, text pin):
// package.bat step 6 must require the three jars too (the .bat
// half of the official packaging path).
func TestPackageBatC8R13RequiresThreeJars(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(c5RepoRoot(t), "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	stepIdx := strings.Index(text, ":: 6. Smoke test:")
	if stepIdx < 0 {
		t.Fatal("package.bat has no step 6 smoke test")
	}
	stepEnd := strings.Index(text[stepIdx:], ":: 7. Regenerate")
	if stepEnd < 0 {
		t.Fatal("package.bat step 6 has no following step 7")
	}
	step := text[stepIdx : stepIdx+stepEnd]
	for _, jar := range []string{
		`"tools\aixfy-category-check.jar"`,
		`"tools\desugar_jdk_libs-2.1.5.jar"`,
		`"tools\desugar_jdk_libs_configuration-2.1.5.jar"`,
	} {
		if !strings.Contains(step, jar) {
			t.Errorf("package.bat step 6 does not require %s (C8R13-01)", jar)
		}
	}
}
