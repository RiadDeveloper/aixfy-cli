package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Review cycle 8, round 5, area C: installer / release scripts +
// jar security. Each test pins one C8R5 finding; see
// ~/workspace/aixfy-cli-go-analysis/review-loop-2026-12-03/findings-cycle-8-r5-c.md.
// The package.bat halves rest on text pins (no cmd.exe in this
// sandbox; the live check is the CI windows-latest job).

var c8r5QuotedString = regexp.MustCompile(`"([^"]+)"`)

// c8r5SmokeList extracts the quoted entries of a packager's
// smoke-test list: the `for %%j in (...)` list in package.bat,
// or the `for jar in ...` list in package.sh.
func c8r5SmokeList(t *testing.T, text, startMarker, endMarker string) []string {
	t.Helper()
	start := strings.Index(text, startMarker)
	if start < 0 {
		t.Fatalf("smoke-test list start %q not found", startMarker)
	}
	rest := text[start:]
	end := strings.Index(rest, endMarker)
	if end < 0 {
		t.Fatalf("smoke-test list end %q not found", endMarker)
	}
	var entries []string
	for _, m := range c8r5QuotedString.FindAllStringSubmatch(rest[:end], -1) {
		entries = append(entries, m[1])
	}
	if len(entries) == 0 {
		t.Fatalf("smoke-test list between %q and %q is empty", startMarker, endMarker)
	}
	return entries
}

// TestPackageBatC8R5ProguardVersion (C8R5-01): package.bat's
// smoke test demanded optimizers/proguard/proguard-7.9.1.jar, but
// the tree ships only proguard-7.10.0.jar (bumped in 259a143) —
// every Windows package run failed at the smoke test. The list
// must name only jars present in the repo tree, and the ProGuard
// entry must be the shipped 7.10.0. package.sh already had the
// right version; it is pinned here too so the .sh side cannot
// drift the same way.
func TestPackageBatC8R5ProguardVersion(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	bat, err := os.ReadFile(filepath.Join(repoRoot, "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	batText := string(bat)
	if strings.Contains(batText, "7.9.1") {
		t.Error("package.bat still mentions proguard 7.9.1 (C8R5-01)")
	}
	batEntries := c8r5SmokeList(t, batText, "for %%j in (", ") do (")
	for _, entry := range batEntries {
		if entry == "aixfy.exe" {
			continue // the built binary, not a shipped jar
		}
		rel := strings.ReplaceAll(entry, "\\", "/")
		if _, err := os.Stat(filepath.Join(repoRoot, rel)); err != nil {
			t.Errorf("package.bat smoke-test entry %q does not exist in the repo tree (C8R5-01): %v", entry, err)
		}
	}
	if !strings.Contains(batText, `proguard-7.10.0.jar`) {
		t.Error("package.bat smoke test does not demand the shipped proguard-7.10.0.jar (C8R5-01)")
	}

	sh, err := os.ReadFile(filepath.Join(repoRoot, "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	if strings.Contains(shText, "7.9.1") {
		t.Error("package.sh mentions proguard 7.9.1 (C8R5-01)")
	}
	shEntries := c8r5SmokeList(t, shText, "for jar in", "; do")
	for _, entry := range shEntries {
		if entry == "aixfy" {
			continue // the built binary, not a shipped jar
		}
		if _, err := os.Stat(filepath.Join(repoRoot, entry)); err != nil {
			t.Errorf("package.sh smoke-test entry %q does not exist in the repo tree (C8R5-01): %v", entry, err)
		}
	}
	if !strings.Contains(shText, "proguard-7.10.0.jar") {
		t.Error("package.sh smoke test does not demand the shipped proguard-7.10.0.jar (C8R5-01)")
	}
}

// TestPackageBatC8R5GradleFailureFailsClosed (C8R5-02): on a
// Gradle rebuild failure package.bat used to print [WARNING],
// keep the existing jar, copy it into dist/ and end with
// [SUCCESS] — the exact flaw package.sh fails closed on, and the
// regenerated manifest afterwards verified the stale jars
// against their own fresh hashes, so nothing downstream caught
// it. Every rebuild failure (and every missing wrapper, which
// means no rebuild at all) must now accumulate GRADLE_FAILED
// and abort before the tool tree is copied into dist/, exactly
// like package.sh. The AixfyC step already failed closed via its
// missing-jar check; its misleading warn-and-keep line is gone
// too. No live .bat run in this sandbox (no cmd.exe); the live
// check is the CI windows-latest job.
func TestPackageBatC8R5GradleFailureFailsClosed(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	bat, err := os.ReadFile(filepath.Join(repoRoot, "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	batText := string(bat)
	for _, gone := range []string{
		"keeping the existing",
		"using the existing",
		"if %GRADLE_ERR% neq 0",
	} {
		if strings.Contains(batText, gone) {
			t.Errorf("package.bat still contains %q (C8R5-02)", gone)
		}
	}

	// The failure check must use delayed expansion: %GRADLE_ERR%
	// inside the parenthesised rebuild block expands when the
	// block is parsed — the previous rebuild's result, or empty —
	// so the check could never fire on this rebuild's failure.
	// (The remaining %GRADLE_ERR% mention is the comment
	// explaining exactly that.)
	if n := strings.Count(batText, "if !GRADLE_ERR! neq 0"); n != 5 {
		t.Errorf("package.bat has %d delayed-expansion Gradle failure checks, want 5 (four rebuilds + AixfyC) (C8R5-02)", n)
	}

	// Every rebuild records its failure, for both the failed
	// rebuild and the missing-wrapper case.
	if n := strings.Count(batText, `set "GRADLE_FAILED=1"`); n < 8 {
		t.Errorf("package.bat records GRADLE_FAILED=%d times, want at least 8 (four rebuilds + four missing wrappers, plus AixfyC) (C8R5-02)", n)
	}
	for _, jar := range []string{
		`tools\aixfy-processor.jar`,
		`tools\aixfy-desugar.jar`,
		`tools\aixfy-relocator.jar`,
		`tools\aixfy-gradle-9.9.3.jar`,
		`compilers\kotlin-compiler\kotlin-compiler-*.jar`,
	} {
		if !strings.Contains(batText, "GRADLE_FAILED_LIST=!GRADLE_FAILED_LIST! "+jar) {
			t.Errorf("package.bat never records %s in GRADLE_FAILED_LIST (C8R5-02)", jar)
		}
	}

	// The gate aborts before the step-5 copy into dist/.
	gateIdx := strings.Index(batText, `if "%GRADLE_FAILED%"=="1"`)
	if gateIdx < 0 {
		t.Fatal("package.bat has no GRADLE_FAILED gate (C8R5-02)")
	}
	copyIdx := strings.Index(batText, "Bundling local compilers")
	if copyIdx < 0 {
		t.Fatal("package.bat step-5 copy not found")
	}
	if gateIdx > copyIdx {
		t.Error("package.bat GRADLE_FAILED gate sits after the dist/ copy — stale jars would already be packaged (C8R5-02)")
	}
	gate := batText[gateIdx:copyIdx]
	for _, want := range []string{
		"Packaging aborted: Gradle rebuild failed for:",
		"dist\\ was NOT packaged with fresh jars.",
		"exit /b 1",
	} {
		if !strings.Contains(gate, want) {
			t.Errorf("package.bat GRADLE_FAILED gate is missing %q (C8R5-02)", want)
		}
	}

	// package.sh's own fail-closed gate must still be there.
	sh, err := os.ReadFile(filepath.Join(repoRoot, "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	if !strings.Contains(shText, `if [ "$GRADLE_FAILED" -ne 0 ]`) {
		t.Error("package.sh lost its GRADLE_FAILED gate (C8R5-02 regression)")
	}
	shGateIdx := strings.Index(shText, `if [ "$GRADLE_FAILED" -ne 0 ]`)
	shCopyIdx := strings.Index(shText, "Bundling local compilers")
	if shGateIdx < 0 || shCopyIdx < 0 || shGateIdx > shCopyIdx {
		t.Error("package.sh GRADLE_FAILED gate is not before the dist/ copy (C8R5-02 regression)")
	}
}

// TestPackageScriptsC8R5BuildFromRepoRoot (C8R5-03, text pins):
// both packagers built in the caller's working directory (cwd
// relative `go build … main.go`, `DIST_DIR=dist`) even though
// both already compute the repo root — invoked from anywhere
// else the build failed at once with "go.mod file not found".
// Both scripts must cd to their own directory before the build,
// and the .bat's DIST_DIR must be absolute like the .sh's. The
// .sh half is pinned live by
// TestPackageShC8R5BuildsFromRepoRootLive; the .bat half has no
// cmd.exe in this sandbox (the live check is the CI
// windows-latest job).
func TestPackageScriptsC8R5BuildFromRepoRoot(t *testing.T) {
	repoRoot := c5RepoRoot(t)

	sh, err := os.ReadFile(filepath.Join(repoRoot, "package.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	cdIdx := strings.Index(shText, `cd "$AIXFY_HOME"`)
	buildIdx := strings.Index(shText, "CGO_ENABLED=0 go build")
	if cdIdx < 0 {
		t.Fatal(`package.sh has no cd "$AIXFY_HOME" (C8R5-03)`)
	}
	if buildIdx < 0 || cdIdx > buildIdx {
		t.Error(`package.sh does not cd to $AIXFY_HOME before the go build (C8R5-03)`)
	}
	if homeIdx := strings.Index(shText, `AIXFY_HOME="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"`); homeIdx < 0 || homeIdx > cdIdx {
		t.Error(`package.sh does not compute AIXFY_HOME before cd-ing to it (C8R5-03)`)
	}

	bat, err := os.ReadFile(filepath.Join(repoRoot, "package.bat"))
	if err != nil {
		t.Fatal(err)
	}
	batText := string(bat)
	batCdIdx := strings.Index(batText, `cd /d "%AIXFY_HOME%"`)
	batBuildIdx := strings.Index(batText, "go build -trimpath")
	if batCdIdx < 0 {
		t.Fatal(`package.bat has no cd /d "%AIXFY_HOME%" (C8R5-03)`)
	}
	if batBuildIdx < 0 || batCdIdx > batBuildIdx {
		t.Error(`package.bat does not cd to %AIXFY_HOME% before the go build (C8R5-03)`)
	}
	if homeIdx := strings.Index(batText, `set "AIXFY_HOME=%~dp0"`); homeIdx < 0 || homeIdx > batCdIdx {
		t.Error(`package.bat does not set AIXFY_HOME before cd-ing to it (C8R5-03)`)
	}
	if strings.Contains(batText, `set "DIST_DIR=dist"`) {
		t.Error(`package.bat DIST_DIR is still cwd-relative "dist" (C8R5-03)`)
	}
	if !strings.Contains(batText, `set "DIST_DIR=%AIXFY_HOME%dist"`) {
		t.Error("package.bat DIST_DIR is not built from AIXFY_HOME as an absolute path (C8R5-03)")
	}
}

// TestPackageShC8R5BuildsFromRepoRootLive (C8R5-03, live sh):
// run package.sh from a foreign directory with a stub `go` on
// PATH that records its working directory and fails, so the
// script aborts at step 1 (set -e) before writing anything. The
// stub must run with cwd == the repo root even though the script
// was invoked from elsewhere; before the fix it ran in the
// caller's directory (and the real go failed there with "go.mod
// file not found in current directory").
func TestPackageShC8R5BuildsFromRepoRootLive(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("package.sh runs on Linux and macOS only; the .bat half is pinned by TestPackageScriptsC8R5BuildFromRepoRoot (CI windows-latest job is the live check)")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	repoRoot := c5RepoRoot(t)
	script := filepath.Join(repoRoot, "package.sh")

	foreignDir := t.TempDir()
	stubDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(stubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "go-cwd.txt")
	stub := "#!/bin/sh\npwd > \"$GO_STUB_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(stubDir, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", script)
	cmd.Dir = foreignDir
	cmd.Env = append(os.Environ(),
		"PATH="+stubDir+":"+os.Getenv("PATH"),
		"GO_STUB_MARKER="+marker,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("package.sh from a foreign dir succeeded with a failing stub go, want abort at step 1:\n%s", out)
	}
	// It must have aborted at the go build, not at some later step.
	if !strings.Contains(string(out), "Compiling Go executable") {
		t.Fatalf("package.sh output never reached the go build:\n%s", out)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("stub go never ran (no marker file): %v\n%s", err, out)
	}
	got := strings.TrimSpace(string(raw))
	want, err := filepath.EvalSymlinks(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	gotResolved, err := filepath.EvalSymlinks(got)
	if err != nil {
		t.Fatal(err)
	}
	if gotResolved != want {
		t.Errorf("go build ran in %q, want the repo root %q (C8R5-03)", got, want)
	}
}
