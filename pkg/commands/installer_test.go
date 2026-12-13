package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Linux installer is tested end to end in a scratch HOME: fake
// dist/ -> install -> fresh shell finds `aixfy` from an unrelated
// directory. The Windows installer has no PowerShell on this machine,
// so it is review-only here plus a CI job on windows-latest
// (see .github/workflows/ci.yml).

// minimalZip is a valid, empty ZIP archive: just the
// end-of-central-directory record (22 bytes: "PK\x05\x06" + 18
// zero bytes). The --from-dir gate validity-checks jars now
// (C8R8-02), so fixture jars are built from this instead of the
// literal bytes "jar".
var minimalZip = []byte{'P', 'K', 5, 6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}

func fakeDist(t *testing.T) string {
	t.Helper()
	dist := filepath.Join(t.TempDir(), "dist")
	// A real dist/ tree carries all five tool dirs (install.sh's
	// --from-dir check and post-install verification both require
	// them), so the fake one does too — tools/ holds a dummy jar
	// plus the smoke-test jars (see below), the other dirs hold
	// their smoke-test jars.
	for _, dir := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.MkdirAll(filepath.Join(dist, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// A stand-in for the real binary: it only needs to run --help,
	// and to emulate `doctor`'s manifest lines well enough for the
	// R-22 gate in install.sh: a processor jar containing
	// "tampered" fails with a jar-security line, a signed manifest
	// reports valid, an unsigned one warns, and no manifest at all
	// prints no manifest line. The unsigned case also emits the
	// real resolver warn line (verifyOwnJar in
	// pkg/services/lib_service.go, via Logger.Warn): the gate must
	// see exactly what the real doctor prints, or a test can pass
	// while the real install refuses (C2-M1).
	fake := "#!/bin/sh\n" +
		"DIR=\"$(cd \"$(dirname \"$0\")\" && pwd)\"\n" +
		"if [ \"$1\" = \"--help\" ]; then echo \"aixfy test binary\"; exit 0; fi\n" +
		"if [ \"$1\" = \"doctor\" ]; then\n" +
		"  if grep -q tampered \"$DIR/tools/aixfy-processor.jar\" 2>/dev/null; then echo \"\u2717 Annotation processor jar \u2014 failed verification: jar security: tools manifest hash check failed\"; exit 1; fi\n" +
		// C8R9-01/02 + C8R11-01: the real doctor deep-checks
		// every runtime/ jar, bundled AAR and the category-check
		// jar (full zip validity incl. entry CRCs), so a corrupt
		// one is refused by the R-22 gate, not installed. Mirror that
		// here with python3's zipfile (unzip -t as fallback);
		// with neither tool available the check is skipped, so
		// a missing python3 fails the pin tests loudly instead
		// of silently passing a corrupt jar.
		"  valid_zip() { if command -v python3 >/dev/null 2>&1; then python3 -c 'import sys, zipfile; z = zipfile.ZipFile(sys.argv[1]); sys.exit(1 if z.testzip() else 0)' \"$1\" 2>/dev/null; elif command -v unzip >/dev/null 2>&1; then unzip -t -q \"$1\" >/dev/null 2>&1; else return 0; fi; }\n" +
		// C8R8-02: the category-check jar is the one jar doctor
		// validity-checks that the --from-dir gate does NOT list,
		// so it is the live pin for the R-22 gate's invalid-jar
		// filter: a corrupt one must be refused by the R-22 gate,
		// not by the --from-dir gate. The fake doctor reports it
		// the way the real doctor does ("is not a valid jar
		// file") when the file is empty or lacks the "PK" zip
		// signature, or fails its entry CRC check (C8R11-01).
		// C8R12-01: the real doctor checks the LFS pointer FIRST
		// (checkJarFile), before the zip check, and reports a
		// pointer as "is a Git LFS pointer, not the real jar" —
		// so the fake does the same, or a pointer fixture would
		// fall through to the invalid-jar line and the R-22
		// LFS-pointer filter would pass vacuously. The same
		// mirror for the two desugar jars (checkDesugarLibs
		// runs them through checkJarFile too).
		"  if [ -f \"$DIR/tools/aixfy-category-check.jar\" ]; then if head -c 64 \"$DIR/tools/aixfy-category-check.jar\" | grep -Fq \"version https://git-lfs.github.com/spec/v1\"; then echo \"\u2717 Category-check jar \u2014 aixfy-category-check.jar is a Git LFS pointer, not the real jar\"; exit 1; fi; fi\n" +
		"  if [ -f \"$DIR/tools/aixfy-category-check.jar\" ]; then if [ ! -s \"$DIR/tools/aixfy-category-check.jar\" ] || [ \"$(head -c 2 \"$DIR/tools/aixfy-category-check.jar\")\" != \"PK\" ] || ! valid_zip \"$DIR/tools/aixfy-category-check.jar\"; then echo \"\u2717 Category-check jar \u2014 aixfy-category-check.jar is not a valid jar file\"; exit 1; fi; fi\n" +
		"  if [ -f \"$DIR/tools/desugar_jdk_libs-2.1.5.jar\" ]; then if head -c 64 \"$DIR/tools/desugar_jdk_libs-2.1.5.jar\" | grep -Fq \"version https://git-lfs.github.com/spec/v1\"; then echo \"\u2717 Desugar JDK-libs jar \u2014 desugar_jdk_libs-2.1.5.jar is a Git LFS pointer, not the real jar\"; exit 1; fi; fi\n" +
		"  if [ -f \"$DIR/tools/desugar_jdk_libs_configuration-2.1.5.jar\" ]; then if head -c 64 \"$DIR/tools/desugar_jdk_libs_configuration-2.1.5.jar\" | grep -Fq \"version https://git-lfs.github.com/spec/v1\"; then echo \"\u2717 Desugar JDK-libs config \u2014 desugar_jdk_libs_configuration-2.1.5.jar is a Git LFS pointer, not the real jar\"; exit 1; fi; fi\n" +
		"  for j in \"$DIR/runtime/\"*.jar; do [ -f \"$j\" ] || continue; if ! valid_zip \"$j\"; then echo \"\u2717 Runtime jars \u2014 $(basename \"$j\") is not a valid jar file\"; exit 1; fi; done\n" +
		"  for j in \"$DIR/tools/apk-aars/\"*.aar; do [ -f \"$j\" ] || continue; if ! valid_zip \"$j\"; then echo \"\u2717 Bundled AARs \u2014 $(basename \"$j\") is not a valid jar file\"; exit 1; fi; done\n" +
		// C8R10-01: the real doctor deep-checks tools/asm-9.11.1.jar
		// and tools/rt.jar too (checkToolJars), so mirror that
		// here with the same check names and wording.
		"  if [ -f \"$DIR/tools/asm-9.11.1.jar\" ]; then if ! valid_zip \"$DIR/tools/asm-9.11.1.jar\"; then echo \"\u2717 ASM jar \u2014 asm-9.11.1.jar is not a valid jar file\"; exit 1; fi; fi\n" +
		"  if [ -f \"$DIR/tools/rt.jar\" ]; then if ! valid_zip \"$DIR/tools/rt.jar\"; then echo \"\u2717 rt.jar \u2014 rt.jar is not a valid jar file\"; exit 1; fi; fi\n" +
		// D8R11-02: the real doctor reports a tampered Gradle
		// launcher only as a warning (Maven covers sync without
		// Gradle), so a launcher whose jar contains "tampered"
		// prints the warn-mark jar-security line the C1-M1
		// filter refuses on — and nothing else: no exit 1, since
		// doctor returns 0 for a warn-only run.
		"  if grep -q tampered \"$DIR/tools/aixfy-gradle-9.9.3.jar\" 2>/dev/null; then echo \"\u26a0 Gradle launcher jar \u2014 failed the signed-manifest hash check: jar security: tools/aixfy-gradle-9.9.3.jar failed manifest hash check \u2014 the jar was tampered with or replaced\"; fi\n" +
		"  if [ -f \"$DIR/.aixfy-tools-manifest.json\" ]; then if [ -f \"$DIR/.aixfy-tools-manifest.json.sig\" ]; then echo \"\u2713 Signed tools manifest \u2014 signature valid, processor jar hash-checked\"; else echo \"\u26a0 Signed tools manifest \u2014 no signature: manifest is UNVERIFIED\"; echo \"\u26a0 warn  jar security: tools manifest has no signature file (hash checked against the unsigned manifest) \u2014 proceeding without full manifest verification for $DIR/tools/aixfy-processor.jar\"; fi; fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"echo \"aixfy test binary\"\n"
	if err := os.WriteFile(filepath.Join(dist, "aixfy"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "tools", "dummy.jar"), []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	// C8R6-01: a real dist/ tree carries the smoke-test jars
	// package.sh step 5 checks, and install.sh's --from-dir gate
	// now requires them — so the fake dist carries them too (as
	// minimal valid zips; the fake binary never reads them), or
	// every installer test using this fixture would trip the gate.
	// Tests that need a missing jar build their own dist or
	// delete the file after fakeDist returns.
	// C8R8-02: the jars must be real zips, not the old literal
	// "jar" bytes — the --from-dir gate now validity-checks every
	// smoke-test jar (non-empty, "PK" zip signature), so a
	// literal-text jar would trip the gate and every installer
	// test using this fixture would fail at the gate instead of
	// exercising its own case. minimalZip is a valid empty ZIP
	// archive: just the end-of-central-directory record.
	for _, jar := range []string{
		"tools/aixfy-processor.jar",
		"tools/aixfy-desugar.jar",
		// C8R13-01: a real dist/ tree carries the category-check
		// jar and the two desugar JDK-libs jars too (package.sh
		// step 5 requires them now), and install.sh's --from-dir
		// gate presence-checks them — so the fake dist carries
		// them as minimal valid zips, or every installer test
		// using this fixture would trip the gate. They are
		// presence-checked only: the fake doctor still checks
		// their content (pointer / validity) for the R-22 pins.
		"tools/aixfy-category-check.jar",
		"tools/desugar_jdk_libs-2.1.5.jar",
		"tools/desugar_jdk_libs_configuration-2.1.5.jar",
		"tools/aixfy-relocator.jar",
		"tools/aixfy-gradle-9.9.3.jar",
		"optimizers/r8/d8.jar",
		"tools/jetifier.jar",
		"tools/asm-9.11.1.jar",
		"optimizers/proguard/proguard-7.10.0.jar",
		"tools/rt.jar",
		"platform/android-36/android.jar",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar",
		"compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar",
		"runtime/AndroidRuntime.jar",
	} {
		p := filepath.Join(dist, filepath.FromSlash(jar))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, minimalZip, 0644); err != nil {
			t.Fatal(err)
		}
	}
	// C8R9-02: a real dist/ tree carries the bundled AARs under
	// tools/apk-aars/, and install.sh's --from-dir gate now
	// requires at least one valid AAR there — so the fake dist
	// carries one too (as a minimal valid zip), or every
	// installer test using this fixture would trip the gate.
	if err := os.MkdirAll(filepath.Join(dist, "tools", "apk-aars"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "tools", "apk-aars", "core-1.9.0.aar"), minimalZip, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "icon.png"), []byte("png"), 0644); err != nil {
		t.Fatal(err)
	}
	return dist
}

// distProcessorBytes builds the jar distProcessor writes for a
// marker: a minimal zip with the marker stored uncompressed under
// marker.txt, with a fixed 1980-01-01 timestamp so the bytes are
// deterministic — two dists built from the same marker are
// byte-identical, which the rollback tests assert when they check
// the good jar came back.
func distProcessorBytes(t *testing.T, marker string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: "marker.txt", Method: zip.Store}
	hdr.Modified = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)
	f, err := w.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// distProcessor writes tools/aixfy-processor.jar with the given
// marker content into dist. The fake binary's doctor fails the
// R-22 gate when the marker contains "tampered". The jar is a
// real (minimal) zip with the marker stored uncompressed, so the
// --from-dir gate's validity check passes and the fake doctor's
// grep still finds the marker (C8R8-02: a literal-text jar would
// now trip the gate before doctor ever runs).
func distProcessor(t *testing.T, dist, marker string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dist, "tools", "aixfy-processor.jar"), distProcessorBytes(t, marker), 0644); err != nil {
		t.Fatal(err)
	}
}

// distManifest writes a fake signed-manifest pair into dist: the
// manifest itself, plus its .sig when sig is true.
func distManifest(t *testing.T, dist, manifest string, sig bool) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dist, ".aixfy-tools-manifest.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	if sig {
		if err := os.WriteFile(filepath.Join(dist, ".aixfy-tools-manifest.json.sig"), []byte("sig"), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// fakeCurlDir returns a directory holding a fake `curl` that records
// every invocation (its args, one line each) in the file named by
// the FAKE_CURL_LOG env var and always fails with exit 22 (like a
// 404). Installer tests that must fail at the API lookup use it so
// they never touch the network: CI runners DO have network access,
// so a live --version 1.0.0 run really installs from the mirror
// release instead of failing at the lookup the way it does in this
// sandbox (CI run 47109600422 proved it).
func fakeCurlDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"echo \"$@\" >> \"$FAKE_CURL_LOG\"\n" +
		"exit 22\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runInstallShArgs(t *testing.T, home string, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	// The repo root is two levels up from pkg/commands.
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{filepath.Join(repoRoot, "install.sh")}, args...)...)
	// Run in the scratch home: a --install-dir the installer fails
	// to expand (a literal ~user) would land here, where the test
	// can see it, instead of under the repo checkout.
	cmd.Dir = home
	cmd.Env = append([]string{
		"HOME=" + home,
		"SHELL=/bin/bash",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"USER=tester",
	}, extraEnv...)
	// No TTY: without -y the installer must NOT edit rc files.
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func runInstallShDir(t *testing.T, home, dist, installDir string, args ...string) (string, error) {
	t.Helper()
	return runInstallShDirEnv(t, home, dist, installDir, nil, args...)
}

func runInstallShDirEnv(t *testing.T, home, dist, installDir string, extraEnv []string, args ...string) (string, error) {
	t.Helper()
	cmdArgs := append([]string{"--install-dir", installDir, "--from-dir", dist}, args...)
	return runInstallShArgs(t, home, extraEnv, cmdArgs...)
}

func runInstallSh(t *testing.T, home, dist string, args ...string) (string, error) {
	t.Helper()
	return runInstallShDir(t, home, dist, filepath.Join(home, ".aixfy"), args...)
}

func countPathBlocks(t *testing.T, rcFile string) int {
	t.Helper()
	data, err := os.ReadFile(rcFile)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return strings.Count(string(data), "Added by aixfy installer")
}

// installerRCFile mirrors the bash branch of install.sh's rc-file
// selection: macOS always uses ~/.bash_profile (login shells read
// it; .bashrc is not read the way it is on Linux), and so does any
// home that already has a .bash_profile — otherwise ~/.bashrc.
// It is a pure function of GOOS so the darwin branch is
// unit-testable on Linux: a GOOS=darwin test binary cannot execute
// here, so the CI macOS installer job is the live check for it.
// install.sh also has fish/zsh branches, but those are selected by
// $SHELL, not by OS, and the tests below always run bash
// (runInstallSh sets SHELL=/bin/bash), so they are out of scope
// here. install.sh has no Windows branch — Windows uses
// install.ps1 — so there is no windows case to cover.
func installerRCFile(goos, home string) string {
	if goos == "darwin" {
		return filepath.Join(home, ".bash_profile")
	}
	if info, err := os.Stat(filepath.Join(home, ".bash_profile")); err == nil && !info.IsDir() {
		return filepath.Join(home, ".bash_profile")
	}
	return filepath.Join(home, ".bashrc")
}

func TestInstallerRCFile(t *testing.T) {
	home := t.TempDir()

	// Linux home with no .bash_profile: .bashrc.
	if got := installerRCFile("linux", home); got != filepath.Join(home, ".bashrc") {
		t.Errorf("linux without .bash_profile: got %q, want .bashrc", got)
	}
	// Linux home that already has a .bash_profile: install.sh's
	// `-f ~/.bash_profile` check picks it instead.
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("# existing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := installerRCFile("linux", home); got != filepath.Join(home, ".bash_profile") {
		t.Errorf("linux with .bash_profile: got %q, want .bash_profile", got)
	}

	// macOS always uses .bash_profile, with or without one present.
	macHome := t.TempDir()
	if got := installerRCFile("darwin", macHome); got != filepath.Join(macHome, ".bash_profile") {
		t.Errorf("darwin without .bash_profile: got %q, want .bash_profile", got)
	}
	if err := os.WriteFile(filepath.Join(macHome, ".bash_profile"), []byte("# existing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := installerRCFile("darwin", macHome); got != filepath.Join(macHome, ".bash_profile") {
		t.Errorf("darwin with .bash_profile: got %q, want .bash_profile", got)
	}
}

func TestInstallShFromDistIdempotent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)

	out, err := runInstallSh(t, home, dist, "-y")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	installDir := filepath.Join(home, ".aixfy")
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "tools", "dummy.jar")); err != nil {
		t.Errorf("installed tools/ missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(installDir, "icon.png")); err != nil {
		t.Errorf("installed icon.png missing: %v", err)
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after first install, want 1", rcFile, n)
	}
	if !strings.Contains(out, "Verified") {
		t.Errorf("installer output has no verification line:\n%s", out)
	}

	// Second run: same result, still exactly one PATH block.
	out, err = runInstallSh(t, home, dist, "-y")
	if err != nil {
		t.Fatalf("second install.sh failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after second install, want 1", rcFile, n)
	}
}

func TestInstallShNoModifyPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)

	out, err := runInstallSh(t, home, dist, "--no-modify-path")
	if err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, out)
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 0 {
		t.Errorf("%s has %d aixfy PATH blocks with --no-modify-path, want 0", rcFile, n)
	}
	if !strings.Contains(out, "Skipped PATH setup") {
		t.Errorf("installer output does not say PATH setup was skipped:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); err != nil {
		t.Errorf("binary was not installed with --no-modify-path: %v", err)
	}
}

func TestInstallShFreshShellFindsAixfy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	if _, err := runInstallSh(t, home, dist, "-y"); err != nil {
		t.Fatal(err)
	}
	// A fresh shell in an unrelated directory, with the scratch
	// HOME: `aixfy` must resolve through the edited rc file.
	// .bash_profile is read by login shells, .bashrc by interactive
	// ones — use the kind that reads the file install.sh edited
	// (bash -l on macOS, matching the CI job; bash -i on Linux).
	unrelated := t.TempDir()
	shellArgs := []string{"-i", "-c", "command -v aixfy && aixfy --help"}
	if runtime.GOOS == "darwin" {
		shellArgs = []string{"-l", "-c", "command -v aixfy && aixfy --help"}
	}
	cmd := exec.Command("bash", shellArgs...)
	cmd.Dir = unrelated
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/local/bin:/usr/bin:/bin", "USER=tester"}
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh shell could not run aixfy: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), filepath.Join(home, ".aixfy", "aixfy")) {
		t.Errorf("fresh shell resolved aixfy to %q, want the installed path", string(out))
	}
}

// TestInstallShTamperedJarRollsBack (M-3): a --from-dir install
// whose processor jar does not match the installed manifest is
// refused by the R-22 doctor gate — and the refusal must leave the
// previous install intact, not a tampered tool tree under the old
// manifest. Reproduces the review's live scenario: a good signed
// install, then an install from a dist with a tampered processor
// jar and no manifest.
func TestInstallShTamperedJarRollsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// Good signed install first.
	good := fakeDist(t)
	distProcessor(t, good, "good-processor-jar")
	distManifest(t, good, `{"version":"good"}`, true)
	if out, err := runInstallSh(t, home, good, "--no-modify-path"); err != nil {
		t.Fatalf("good install failed: %v\n%s", err, out)
	}

	// Tampered reinstall: tampered processor jar, NO manifest.
	bad := fakeDist(t)
	distProcessor(t, bad, "tampered-processor-jar")
	out, err := runInstallSh(t, home, bad, "--no-modify-path")
	if err == nil {
		t.Fatalf("tampered install succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "Refusing to install") {
		t.Errorf("refused install does not say so:\n%s", out)
	}

	// The old tool tree is intact: the good processor jar is back,
	// the old manifest + sig are back, and no rollback backup is
	// left behind.
	if got, _ := os.ReadFile(filepath.Join(installDir, "tools", "aixfy-processor.jar")); string(got) != string(distProcessorBytes(t, "good-processor-jar")) {
		t.Errorf("processor jar after refused install is %q, want the good jar back", got)
	}
	if got, _ := os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json")); string(got) != `{"version":"good"}` {
		t.Errorf("manifest after refused install is %q, want the good manifest back", got)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); err != nil {
		t.Errorf("manifest .sig missing after refused install: %v", err)
	}
	for _, name := range []string{"platform.old", "runtime.old", "compilers.old", "optimizers.old", "tools.old", "aixfy.old", ".aixfy-tools-manifest.json.bak", ".aixfy-tools-manifest.json.sig.bak"} {
		if _, err := os.Stat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
			t.Errorf("rollback backup %s left behind after refused install", name)
		}
	}
	// And the restored install still verifies: doctor passes and
	// reports the manifest check.
	doctorOut, err := exec.Command(filepath.Join(installDir, "aixfy"), "doctor").CombinedOutput()
	if err != nil {
		t.Errorf("doctor on the restored install failed: %v\n%s", err, doctorOut)
	}
	if !strings.Contains(string(doctorOut), "Signed tools manifest") {
		t.Errorf("doctor on the restored install reports no manifest check:\n%s", doctorOut)
	}
}

// TestInstallShManifestWithoutSigRemovesStaleSig (D-04): a staged
// manifest that ships no .sig must not leave the old manifest's
// .sig in place — it would fail verification against the new
// manifest on every later build.
func TestInstallShManifestWithoutSigRemovesStaleSig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")

	// Signed install first: manifest + .sig.
	signed := fakeDist(t)
	distProcessor(t, signed, "good-processor-jar")
	distManifest(t, signed, `{"version":"v1"}`, true)
	if out, err := runInstallSh(t, home, signed, "--no-modify-path"); err != nil {
		t.Fatalf("signed install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); err != nil {
		t.Fatalf("signed install left no .sig: %v", err)
	}

	// Reinstall with a new manifest but NO .sig: the install
	// succeeds (an unsigned manifest only warns) and the stale
	// .sig must be gone.
	unsigned := fakeDist(t)
	distProcessor(t, unsigned, "good-processor-jar")
	distManifest(t, unsigned, `{"version":"v2"}`, false)
	out, err := runInstallSh(t, home, unsigned, "--no-modify-path")
	if err != nil {
		t.Fatalf("unsigned-manifest install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.sig")); !os.IsNotExist(err) {
		t.Errorf("stale manifest .sig still installed after a manifest without one")
	}
	if got, _ := os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json")); string(got) != `{"version":"v2"}` {
		t.Errorf("manifest after reinstall is %q, want v2", got)
	}
}

// TestInstallShTrailingSlashInstallDir (C2-L2): --install-dir with a
// trailing slash must install exactly like the slash-free spelling.
// Before the fix the stage landed at <dir>/.tmp instead of the
// sibling <dir>.tmp, the PATH line carried the slash so uninstall
// never matched it, and a reinstall after uninstall duplicated the
// PATH block.
func TestInstallShTrailingSlashInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")

	out, err := runInstallShDir(t, home, dist, installDir+"/", "-y")
	if err != nil {
		t.Fatalf("install.sh with trailing-slash --install-dir failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing: %v", err)
	}
	// No hidden stage dir inside the install root.
	if _, err := os.Stat(filepath.Join(installDir, ".tmp")); !os.IsNotExist(err) {
		t.Errorf("install left a .tmp dir inside the install root")
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after first install, want 1", rcFile, n)
	}
	rcData, err := os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rcData), ".aixfy/:") {
		t.Errorf("PATH line carries the trailing slash:\n%s", rcData)
	}

	// Reinstall with the same trailing slash: still exactly one
	// block (a slashed spelling that the idempotency grep missed
	// would append a duplicate).
	if out, err := runInstallShDir(t, home, dist, installDir+"/", "-y"); err != nil {
		t.Fatalf("second install.sh failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after second install, want 1", rcFile, n)
	}

	// And uninstall must match the line the installer wrote: the
	// slash-free spelling is what stripInstallerPathLines is
	// handed, so a slashed line would survive uninstall. The
	// installer wrote the $HOME form against the scratch HOME, so
	// the test process must resolve $HOME the same way.
	setTestHome(t, home)
	if err := stripInstallerPathLines(rcFile, installDir); err != nil {
		t.Fatalf("stripInstallerPathLines: %v", err)
	}
	rcData, err = os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rcData), "export PATH=") {
		t.Errorf("installer PATH line survived uninstall:\n%s", rcData)
	}
}

// currentTestUser returns the username and home directory of the
// user running the test. user.Current needs cgo; without it (this
// sandbox) /etc/passwd by uid is the fallback.
func currentTestUser(t *testing.T) (username, homedir string) {
	t.Helper()
	if me, err := user.Current(); err == nil && me.Username != "" && me.HomeDir != "" {
		return me.Username, me.HomeDir
	}
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		t.Skip("cannot determine the current user (no cgo user.Current, no /etc/passwd)")
	}
	wantUID := strconv.Itoa(os.Getuid())
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Split(line, ":")
		if len(fields) >= 6 && fields[2] == wantUID {
			return fields[0], fields[5]
		}
	}
	t.Skip("current uid not found in /etc/passwd")
	return "", ""
}

// TestInstallShTildeUserInstallDir (C2-L3): --install-dir ~user/
// must expand to that user's home, like the Go side's ExpandHome
// — not create a directory literally named ~user under the
// working directory. An unresolvable user must fail loudly.
// The target is PID-suffixed: the installer locks the target dir,
// so a fixed name under the real home would make two concurrent
// suite runs collide on the lock (D8R4-04).
func TestInstallShTildeUserInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	username, userHome := currentTestUser(t)
	home := t.TempDir()
	dist := fakeDist(t)

	// PID-suffixed so two concurrent runs never share one lock (see above).
	suffix := strconv.Itoa(os.Getpid())
	target := filepath.Join(userHome, ".aixfy-c2-l3-test-"+suffix)
	t.Cleanup(func() { os.RemoveAll(target) })
	// runInstallShDir runs the installer in the scratch home, so a
	// literal ~user dir would appear here.
	literal := filepath.Join(home, "~"+username)
	t.Cleanup(func() { os.RemoveAll(literal) })

	out, err := runInstallShDir(t, home, dist, "~"+username+"/.aixfy-c2-l3-test-"+suffix, "--no-modify-path")
	if err != nil {
		t.Fatalf("~user install failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(target, "aixfy")); err != nil {
		t.Errorf("binary not installed under the expanded ~user dir %s: %v", target, err)
	}
	if _, err := os.Stat(literal); !os.IsNotExist(err) {
		t.Errorf("installer created a literal %q directory instead of expanding ~%s", literal, username)
	}

	out, err = runInstallShDir(t, home, dist, "~no-such-user-c2-l3/.aixfy", "--no-modify-path")
	if err == nil {
		t.Fatalf("install for a nonexistent user succeeded, want a loud refusal:\n%s", out)
	}
	if !strings.Contains(out, "no such user") {
		t.Errorf("refusal does not name the missing user:\n%s", out)
	}
}

// TestInstallShRefusesUnsafeInstallDir (C3-M1): the installer must
// refuse an install dir `aixfy uninstall` can never remove — $HOME
// itself (including the `--install-dir ~` spelling), the filesystem
// root, any ancestor of home, a relative path — and the shared temp
// dirs, which pass the uninstall guard but would be wiped wholesale
// by a later uninstall. The refusal must come before anything is
// staged or installed.
func TestInstallShRefusesUnsafeInstallDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	parent := filepath.Dir(home)

	// D8-01: /tmp/aixfy is a shared global path — a sibling
	// agent's test binary (or any stray file of that name) may
	// already be there, and this test must neither fail for it
	// nor delete it. Snapshot it before the cases; when it is
	// absent, plant a dummy of our own so the "untouched
	// afterwards" check also covers the foreign-file-present
	// shape, and remove only our own dummy afterwards.
	const globalBin = "/tmp/aixfy"
	before, beforeErr := os.Stat(globalBin)
	if os.IsNotExist(beforeErr) {
		if err := os.WriteFile(globalBin, []byte("aixfy test dummy — not a real binary\n"), 0644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(globalBin) })
		before, beforeErr = os.Stat(globalBin)
	}
	if beforeErr != nil {
		t.Fatal(beforeErr)
	}

	cases := map[string]string{
		"home itself":         home,
		"tilde":               "~",
		"filesystem root":     "/",
		"ancestor of home":    parent,
		"shared temp dir":     "/tmp",
		"relative path":       "rel-aixfy",
		"home with slash":     home + "/",
		"temp dir with slash": "/tmp/",
		// C4-M1: `..` / `/.` spellings of the same refusals --
		// the guard used to compare the dir literally, so these
		// passed and scattered the tool tree into an ancestor of
		// home, home itself, and the filesystem root.
		"parent via dotdot": home + "/..",
		"home via dot":      home + "/.",
		// $HOME/x/../.. resolves to an ancestor of home; enough
		// ".." segments reach the filesystem root itself.
		"ancestor via dotdot": home + "/x/../..",
		"root via dotdot":     home + strings.Repeat("/..", 20),
		// C4-L3: the shared-temp list used to be only the three
		// literals -- /dev/shm (a shared tmpfs) was accepted.
		"dev shm": "/dev/shm",
	}
	for name, dir := range cases {
		out, err := runInstallShDir(t, home, dist, dir, "--no-modify-path")
		if err == nil {
			t.Errorf("%s (%q): install succeeded, want a loud refusal:\n%s", name, dir, out)
			continue
		}
		if !strings.Contains(out, "refusing to install into") {
			t.Errorf("%s (%q): refusal does not say so:\n%s", name, dir, out)
		}
		// The installer strips a trailing slash before refusing, so
		// the message names the stripped dir for the "/tmp/" and
		// "<home>/" spellings.
		if !strings.Contains(out, dir) && dir != "~" && !strings.Contains(out, strings.TrimSuffix(dir, "/")) {
			t.Errorf("%s (%q): refusal does not name the dir:\n%s", name, dir, out)
		}
	}
	// C4-L3: a $TMPDIR-shaped dir is refused too -- the shared
	// list used to be only the three literals, so installing into
	// $TMPDIR was accepted.
	tmpdir := filepath.Join(home, "mytmp")
	if err := os.MkdirAll(tmpdir, 0755); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDirEnv(t, home, dist, tmpdir, []string{"TMPDIR=" + tmpdir}, "--no-modify-path")
	if err == nil {
		t.Errorf("$TMPDIR dir (%q): install succeeded, want a loud refusal:\n%s", tmpdir, out)
	} else if !strings.Contains(out, "refusing to install into") {
		t.Errorf("$TMPDIR dir (%q): refusal does not say so:\n%s", tmpdir, out)
	}
	// Nothing was installed anywhere: no binary under home, under
	// the parent, or in /tmp, and no stage dir left behind.
	if _, err := os.Stat(filepath.Join(home, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("refused install left a binary in the scratch home")
	}
	if _, err := os.Stat(filepath.Join(parent, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("refused install left a binary under the parent of home")
	}
	// The refused installs must not have touched /tmp/aixfy: a
	// pre-existing foreign file is still there unchanged, and
	// our own planted dummy is intact. (The old check failed
	// whenever any stray file of that name existed, even though
	// no case under test could have written it.)
	after, afterErr := os.Stat(globalBin)
	switch {
	case os.IsNotExist(afterErr):
		t.Errorf("refused install removed /tmp/aixfy")
	case afterErr != nil:
		t.Errorf("refused install left /tmp/aixfy unreadable: %v", afterErr)
	case after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()):
		t.Errorf("refused install modified /tmp/aixfy (size %d -> %d)", before.Size(), after.Size())
	}
	if _, err := os.Stat(home + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("refused install left a stage dir behind")
	}

	// The same refusal via the environment default: AIXFY_INSTALL
	// pointing at home must refuse even with no --install-dir flag.
	out, err = runInstallShArgs(t, home, []string{"AIXFY_INSTALL=" + home}, "--from-dir", dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("AIXFY_INSTALL=$HOME install succeeded, want a loud refusal:\n%s", out)
	}
	if !strings.Contains(out, "refusing to install into") {
		t.Errorf("AIXFY_INSTALL=$HOME refusal does not say so:\n%s", out)
	}
}

// TestInstallShVersionNormalised (C3-L1): --version must accept
// 1.0.0 and v1.0.0 alike (the way `aixfy upgrade --to` does) and
// reject a bare "v" / doubled "v" / non-version locally, before any
// network call. The live half runs install.sh against a fake `curl`
// (PATH, first entry) that records its args and always fails like a
// 404, so the run fails at the API lookup on every machine — the
// test must never touch the network (CI run 47109600422: the
// runners DO have network access, so a live --version 1.0.0 run
// really installed from the mirror release). The assertions are
// the normalised tag in the "Installing ..." line the installer
// prints before its first API call AND in the API URL the fake
// curl actually received; the invalid shapes must fail with the
// local "invalid version" refusal instead.
func TestInstallShVersionNormalised(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	installDir := filepath.Join(home, ".aixfy")
	curlLog := filepath.Join(home, "curl.log")
	curlDir := fakeCurlDir(t)
	// The fake curl dir goes FIRST on PATH so install.sh's curl
	// calls hit the fake; the rest is the same minimal PATH
	// runInstallShArgs uses. Go's exec keeps the LAST value for a
	// duplicated env key, so this PATH wins over the helper's.
	env := []string{
		"PATH=" + curlDir + ":/usr/local/bin:/usr/bin:/bin",
		"FAKE_CURL_LOG=" + curlLog,
	}

	for _, version := range []string{"1.0.0", "v1.0.0", "V1.0.0", "1.0.0-rc.1", " 1.0.0 ", "1.0.0+build"} {
		before, _ := os.ReadFile(curlLog)
		out, err := runInstallShArgs(t, home, env, "--install-dir", installDir, "--version", version)
		if err == nil {
			t.Fatalf("--version %s unexpectedly succeeded (the fake curl must fail every API call):\n%s", version, out)
		}
		// C4-L2: a whitespace-padded version normalises like the
		// bare one -- normalizeReleaseTag trims it, and so does
		// install.ps1. The tag is the trimmed, v-stripped form.
		clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version), "v"), "V"))
		want := "Installing v" + clean
		if !strings.Contains(out, want) {
			t.Errorf("--version %s: installer did not normalise to the v-tag (want %q):\n%s", version, want, out)
		}
		if strings.Contains(out, "invalid version") {
			t.Errorf("--version %s: installer rejected a valid version:\n%s", version, out)
		}
		// The API URL the fake curl received must carry the
		// normalised tag — the bare form 404s on GitHub, which is
		// the bug C3-L1 fixed. Only this run's calls count: the
		// log accumulates across versions.
		after, _ := os.ReadFile(curlLog)
		added := string(after[len(before):])
		tag := "v" + clean
		if !strings.Contains(added, "/releases/tags/"+tag) {
			t.Errorf("--version %s: no API call used the normalised tag %q (curl saw):\n%s", version, tag, added)
		}
		if strings.Contains(added, "/releases/tags/"+strings.TrimPrefix(tag, "v")) {
			t.Errorf("--version %s: an API call used the bare tag (want only %q):\n%s", version, tag, added)
		}
	}
	// The --version= form normalises the same way (C4-L2 coverage
	// gap 2 in the cycle-4 register).
	before, _ := os.ReadFile(curlLog)
	out, err := runInstallShArgs(t, home, env, "--install-dir", installDir, "--version=1.0.0")
	if err == nil {
		t.Fatalf("--version=1.0.0 unexpectedly succeeded (the fake curl must fail every API call):\n%s", out)
	}
	if !strings.Contains(out, "Installing v1.0.0") {
		t.Errorf("--version=1.0.0: installer did not normalise to the v-tag:\n%s", out)
	}
	after, _ := os.ReadFile(curlLog)
	if added := string(after[len(before):]); !strings.Contains(added, "/releases/tags/v1.0.0") {
		t.Errorf("--version=1.0.0: no API call used the normalised tag (curl saw):\n%s", added)
	}
	for _, version := range []string{"v", "vv1.0.0", "abc", "1.0.0/x", "", " ", "v "} {
		if version == "" {
			continue // empty means "latest release", not a version
		}
		out, err := runInstallShArgs(t, home, env, "--install-dir", installDir, "--version", version)
		if err == nil {
			t.Fatalf("--version %s succeeded, want a local refusal:\n%s", version, out)
		}
		if !strings.Contains(out, "invalid version") {
			t.Errorf("--version %s: refusal does not name the invalid version:\n%s", version, out)
		}
	}
}

// TestInstallShInstallerTimeouts (C3-L2, sh half): the installer
// must bound its network calls — 30s for the small GitHub API
// calls (like upgrade's httpClient), 30 minutes for the archive
// downloads (like httpDownloadClient). C4-L4: the small downloads
// (.sha256, manifest, .sig) share the API's 30s bound, not the
// archives' 1800s. C4-L5: every download is size-capped, and both
// archives are refused before extraction when their uncompressed
// size exceeds the 1 GiB utils.Unzip cap. The calls themselves need
// the network, so this guards the script text.
func TestInstallShInstallerTimeouts(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// 30s bound: one curl_github call each in github_api and
	// github_small (the token rides the -K config, so the old
	// token/no-token call pairs collapsed into one call each).
	if strings.Count(text, "--connect-timeout 30 --max-time 30") < 2 {
		t.Error("install.sh github_api and github_small must bound their calls with --connect-timeout 30 --max-time 30 (like upgrade's 30s httpClient)")
	}
	if strings.Count(text, "--connect-timeout 30 --max-time 1800") < 1 {
		t.Error("install.sh github_asset must bound its call with --connect-timeout 30 --max-time 1800 (like upgrade's 30-minute httpDownloadClient)")
	}
	// C4-L4: the small downloads go through github_small, not the
	// archive helper.
	for _, want := range []string{
		`github_small "$BIN_SUM_URL"`,
		`github_small "$TOOLS_SUM_URL"`,
		`github_small "$MANIFEST_URL"`,
		`github_small "$MANIFEST_SIG_URL"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.sh small download must use github_small (30s bound): missing %q", want)
		}
	}
	// C4-L5: the archives are capped at 2 GiB (upgrade's
	// maxArchiveDownloadBytes), the small downloads at 10 MiB.
	if !strings.Contains(text, "--max-filesize 2147483648") {
		t.Error("install.sh github_asset must cap archive downloads with --max-filesize 2147483648 (2 GiB, like upgrade)")
	}
	if !strings.Contains(text, "--max-filesize 10485760") {
		t.Error("install.sh github_small must cap small downloads with --max-filesize 10485760 (10 MiB)")
	}
	// C4-L5: both archives are size-checked before extraction.
	for _, want := range []string{
		`check_zip_size "$STAGE/$ARCHIVE"`,
		`check_zip_size "$STAGE/$TOOLS_ARCHIVE"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.sh must check the uncompressed size before extracting: missing %q", want)
		}
	}
	binCheck := strings.Index(text, `check_zip_size "$STAGE/$ARCHIVE"`)
	binUnzip := strings.Index(text, `unzip -q -o "$STAGE/$ARCHIVE"`)
	toolsCheck := strings.Index(text, `check_zip_size "$STAGE/$TOOLS_ARCHIVE"`)
	toolsUnzip := strings.Index(text, `unzip -q -o "$STAGE/$TOOLS_ARCHIVE"`)
	if binCheck < 0 || binUnzip < 0 || binCheck > binUnzip {
		t.Error("install.sh must call check_zip_size on the binary archive before unzipping it")
	}
	if toolsCheck < 0 || toolsUnzip < 0 || toolsCheck > toolsUnzip {
		t.Error("install.sh must call check_zip_size on the tools archive before unzipping it")
	}
}

// TestInstallShLegacySlashedPathLine (C3-L3): a PATH block written
// by the pre-C2-L2 installer carries a trailing slash
// (export PATH="$HOME/.aixfy/:$PATH") and must still be recognised
// on reinstall — both by the rc-file check and by already_on_path
// against a live $PATH entry carrying the slash — or the reinstall
// appends a duplicate block.
func TestInstallShLegacySlashedPathLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")
	rcFile := installerRCFile(runtime.GOOS, home)

	if out, err := runInstallShDir(t, home, dist, installDir, "-y"); err != nil {
		t.Fatalf("first install failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Fatalf("%s has %d aixfy PATH blocks after first install, want 1", rcFile, n)
	}
	// Rewrite the installed line in its legacy slashed spelling.
	rcData, err := os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	slashed := strings.ReplaceAll(string(rcData), `export PATH="$HOME"'/.aixfy':"$PATH"`, `export PATH="$HOME/.aixfy/:$PATH"`)
	if slashed == string(rcData) {
		t.Fatalf("rc file has no $HOME-form PATH line to slash:\n%s", rcData)
	}
	if err := os.WriteFile(rcFile, []byte(slashed), 0644); err != nil {
		t.Fatal(err)
	}

	// Reinstall with a plain PATH: the rc-file check must see the
	// slashed line and not append a second block.
	if out, err := runInstallShDir(t, home, dist, installDir, "-y"); err != nil {
		t.Fatalf("reinstall failed: %v\n%s", err, out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after reinstall over a legacy slashed line, want 1", rcFile, n)
	}

	// Reinstall with the slashed dir already on the live PATH:
	// already_on_path must match it and skip the rc edit entirely.
	out, err := runInstallShDirEnv(t, home, dist, installDir, []string{"PATH=/usr/local/bin:/usr/bin:/bin:" + installDir + "/"}, "-y")
	if err != nil {
		t.Fatalf("reinstall with slashed PATH entry failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "aixfy is already on PATH.") {
		t.Errorf("installer did not recognise the slashed PATH entry as already on PATH:\n%s", out)
	}
	if n := countPathBlocks(t, rcFile); n != 1 {
		t.Errorf("%s has %d aixfy PATH blocks after reinstall with a slashed PATH entry, want 1", rcFile, n)
	}
}

// installShGuardFunc extracts a top-level shell function definition
// from install.sh by name, so a guard that only runs inside the
// installer can be exercised directly in a test.
func installShGuardFunc(t *testing.T, name string) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// A Windows checkout (core.autocrlf=true) stores the script
	// with CRLF line endings, so the closing-brace scan below
	// must not depend on bare "\n" — normalize first (cycle-5
	// CI run 47193584222: TestInstallShC5L6ReleaseJsonCapped
	// failed on Windows with "no closing brace").
	text = strings.ReplaceAll(text, "\r\n", "\n")
	start := strings.Index(text, name+"() {")
	if start < 0 {
		t.Fatalf("install.sh has no function %s", name)
	}
	rest := text[start:]
	end := strings.Index(rest, "\n}\n")
	if end < 0 {
		t.Fatalf("install.sh function %s has no closing brace", name)
	}
	return rest[:end+3]
}

// TestInstallShStageSymlinksRefused (C3-L5): after extraction the
// installer must refuse a stage holding any symlink, mirroring the
// FIMP-18 check in release.sh. Proven two ways: the guard function
// itself against a planted symlink, and end to end at the unzip
// step — a zip holding a symlink entry extracts (plain `unzip -q
// -o` restores it) and the guard must then refuse it. No crafted
// zip-slip payloads are used: one plain symlink entry, nothing
// else.
func TestInstallShStageSymlinksRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	fn := installShGuardFunc(t, "check_stage_symlinks")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// The guard must be called on the download path, after both
	// unzips and before anything is copied into place.
	sh, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	unzipIdx := strings.Index(shText, `unzip -q -o "$STAGE/$TOOLS_ARCHIVE"`)
	// The download-path call is the one after the tools unzip
	// (the --from-dir call sits earlier in the file, before it).
	callIdx := -1
	if unzipIdx >= 0 {
		if rel := strings.Index(shText[unzipIdx:], "check_stage_symlinks\n"); rel >= 0 {
			callIdx = unzipIdx + rel
		}
	}
	if unzipIdx < 0 || callIdx < 0 || callIdx < unzipIdx {
		t.Error("install.sh must call check_stage_symlinks after extracting the tools archive")
	}
	// C4-L1: the --from-dir path needs the same call -- cp -R
	// preserves symlinks, so a symlinked tool file in a local
	// dist tree would otherwise land in the install verbatim.
	// Two call sites: the download path and the --from-dir path.
	if strings.Count(shText, "check_stage_symlinks\n") != 2 {
		t.Errorf("install.sh must call check_stage_symlinks on both the download path and the --from-dir path (C4-L1), found %d call sites", strings.Count(shText, "check_stage_symlinks\n"))
	}

	runGuard := func(stage string) (string, error) {
		script := fn + "\nSTAGE=" + strconv.Quote(stage) + "\ncheck_stage_symlinks\n"
		cmd := exec.Command("bash", "-c", script)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// Clean stage: the guard passes.
	clean := filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(filepath.Join(clean, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	if out, err := runGuard(clean); err != nil {
		t.Fatalf("guard refused a clean stage: %v\n%s", err, out)
	}
	// Planted symlink: the guard refuses loudly, naming the link.
	if err := os.Symlink("../victim.txt", filepath.Join(clean, "tools", "link")); err != nil {
		t.Fatal(err)
	}
	out, err := runGuard(clean)
	if err == nil {
		t.Fatalf("guard passed a stage holding a symlink, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "symlinks") {
		t.Errorf("guard refusal does not name symlinks:\n%s", out)
	}

	// Live zip half: a zip holding one symlink entry extracts with
	// plain unzip into a real symlink, and the guard refuses it.
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip is not installed; the guard-function half above already covers C3-L5")
	}
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip is not installed; the guard-function half above already covers C3-L5")
	}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "victim.txt"), []byte("victim"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(work, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../victim.txt", filepath.Join(work, "tools", "link")); err != nil {
		t.Fatal(err)
	}
	zipCmd := exec.Command("zip", "--symlinks", "-qr", "evil.zip", "tools", "victim.txt")
	zipCmd.Dir = work
	if out, err := zipCmd.CombinedOutput(); err != nil {
		t.Fatalf("zip --symlinks failed: %v\n%s", err, out)
	}
	stage := filepath.Join(t.TempDir(), "stage")
	if err := os.MkdirAll(stage, 0755); err != nil {
		t.Fatal(err)
	}
	unzipCmd := exec.Command("unzip", "-q", "-o", filepath.Join(work, "evil.zip"), "-d", stage)
	if out, err := unzipCmd.CombinedOutput(); err != nil {
		t.Fatalf("unzip failed: %v\n%s", err, out)
	}
	if info, err := os.Lstat(filepath.Join(stage, "tools", "link")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("unzipped stage holds no symlink at tools/link (the premise of C3-L5): %v", err)
	}
	out, err = runGuard(stage)
	if err == nil {
		t.Fatalf("guard passed a stage extracted from a zip holding a symlink entry, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "symlinks") {
		t.Errorf("guard refusal does not name symlinks:\n%s", out)
	}

	// Live --from-dir half (C4-L1): a dist tree carrying a
	// symlinked tool file must be refused end to end, and nothing
	// installed.
	home := t.TempDir()
	dist := fakeDist(t)
	if err := os.Symlink("/etc/passwd", filepath.Join(dist, "tools", "link")); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallSh(t, home, dist, "--no-modify-path")
	if err == nil {
		t.Fatalf("--from-dir install with a symlinked tool file succeeded, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "symlinks") {
		t.Errorf("--from-dir refusal does not name symlinks:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy", "aixfy")); !os.IsNotExist(err) {
		t.Errorf("--from-dir install with a symlink left a binary behind")
	}
	if _, err := os.Lstat(filepath.Join(home, ".aixfy", "tools", "link")); !os.IsNotExist(err) {
		t.Errorf("--from-dir install with a symlink left the link behind in the install")
	}
}

// TestInstallShZipSizeCap (C4-L5, sh half): check_zip_size must
// refuse an archive whose total uncompressed size exceeds the
// cap, and pass one under it. The cap is the MAX_UNZIP_BYTES
// variable (default 1 GiB, like utils.Unzip), so the test pins
// the refusal with a small cap instead of a gigabyte of fixture.
func TestInstallShZipSizeCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	if _, err := exec.LookPath("zip"); err != nil {
		t.Skip("zip is not installed; the text half of TestInstallShInstallerTimeouts already covers C4-L5")
	}
	fn := installShGuardFunc(t, "check_zip_size")
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("hello world, this is more than ten bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	zipCmd := exec.Command("zip", "-qr", "small.zip", "a.txt")
	zipCmd.Dir = work
	if out, err := zipCmd.CombinedOutput(); err != nil {
		t.Fatalf("zip failed: %v\n%s", err, out)
	}
	zipPath := filepath.Join(work, "small.zip")

	runCheck := func(cap string) (string, error) {
		script := fn + "\nMAX_UNZIP_BYTES=" + cap + "\ncheck_zip_size " + strconv.Quote(zipPath) + " small.zip\n"
		cmd := exec.Command("bash", "-c", script)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	// Under a generous cap the check passes.
	if out, err := runCheck("1073741824"); err != nil {
		t.Fatalf("check_zip_size refused a small archive under the 1 GiB cap: %v\n%s", err, out)
	}
	// Under a 10-byte cap the same archive is refused loudly.
	out, err := runCheck("10")
	if err == nil {
		t.Fatalf("check_zip_size passed an archive over the 10-byte cap, want refusal:\n%s", out)
	}
	if !strings.Contains(out, "exceeds") {
		t.Errorf("check_zip_size refusal does not name the limit:\n%s", out)
	}
}

// TestInstallShConcurrentInstallRefused (C4-L6, sh half): two
// installs into the same dir must not share one stage -- the
// second one's startup `rm -rf` used to wipe the first one's
// in-progress download/copy, and the first one's exit trap
// deleted the stage out from under the second. The lock dir
// next to the install root serialises them: a live owner refuses
// loudly, a stale lock (dead owner pid) is stolen and the
// install proceeds.
func TestInstallShConcurrentInstallRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")
	lockDir := installDir + ".lock"

	// Live owner: a sleeping process whose pid sits in the lock.
	sleepCmd := exec.Command("sleep", "120")
	if err := sleepCmd.Start(); err != nil {
		t.Fatalf("starting sleep: %v", err)
	}
	defer func() { _ = sleepCmd.Process.Kill() }()
	if err := os.MkdirAll(lockDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte(strconv.Itoa(sleepCmd.Process.Pid)), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err == nil {
		t.Fatalf("install into a locked dir succeeded, want a loud refusal:\n%s", out)
	}
	if !strings.Contains(out, "already running") {
		t.Errorf("locked-dir refusal does not say another install is already running:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); !os.IsNotExist(err) {
		t.Errorf("locked-dir install left a binary behind")
	}
	// The live owner's lock is untouched: the refusing run must
	// not delete a lock it does not own.
	if _, err := os.Stat(filepath.Join(lockDir, "pid")); err != nil {
		t.Errorf("refusing run removed a lock it does not own: %v", err)
	}

	// Stale owner: the lock's pid is dead, so the install steals
	// the lock and proceeds -- and leaves no lock behind.
	if err := sleepCmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = sleepCmd.Wait()
	if err := os.WriteFile(filepath.Join(lockDir, "pid"), []byte("999999999"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err = runInstallShDir(t, home, dist, installDir, "--no-modify-path")
	if err != nil {
		t.Fatalf("install with a stale lock failed, want it to steal the lock and proceed: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(installDir, "aixfy")); err != nil {
		t.Errorf("installed binary missing after stale-lock install: %v", err)
	}
	if _, err := os.Stat(lockDir); !os.IsNotExist(err) {
		t.Errorf("install left its lock dir behind")
	}
}

// TestInstallPs1Cycle3Guards (C3-M1, C3-L1, C3-L2, C3-L4): the
// Windows installer has no PowerShell in this sandbox, so these
// guard the script text (the live check is the CI windows-latest
// installer job) — the same pattern as TestInstallPs1GateIsAscii.
func TestInstallPs1Cycle3Guards(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C3-L4: a drive root must keep its slash — the TrimEnd must be
	// conditional on the dir not being a drive root or bare root,
	// and a bare drive letter must fail loudly.
	if !strings.Contains(text, `'^[A-Za-z]:[\\/]$'`) {
		t.Error("install.ps1 must guard drive roots (C:\\) before trimming trailing slashes (C3-L4)")
	}
	if !strings.Contains(text, "not a bare drive letter") {
		t.Error("install.ps1 must refuse a bare drive letter like C: (C3-L4)")
	}
	if !strings.Contains(text, "$InstallDir = $InstallDir.TrimEnd('\\', '/')") {
		t.Error("install.ps1 must still trim trailing slashes for ordinary install dirs (C3-L4)")
	}
	// C3-M1: refuse home, the filesystem root, ancestors of home,
	// and the shared temp dirs, before anything is staged.
	for _, want := range []string{
		"[IO.Path]::IsPathRooted($InstallDir)",
		"[IO.Path]::GetPathRoot($fullInstallDir)",
		"Resolve-LinkPath $env:USERPROFILE",
		"Refusing to install into",
		`@("C:\Temp")`,
		"$env:TEMP",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 unsafe-dir guard (C3-M1) is missing %q", want)
		}
	}
	// C3-L1: normalise -Version the way `aixfy upgrade --to` does.
	for _, want := range []string{
		`$v = $Version.Trim()`,
		`$Version = "v$v"`,
		"Invalid version",
		`^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 version normalisation (C3-L1) is missing %q", want)
		}
	}
	// C3-L2: every network call bounded — 30s for the API lookup,
	// 30 minutes for the archive downloads. C4-L4: the four small
	// downloads (.sha256 x2, manifest, .sig) carry -TimeoutSec 30
	// instead, so only the two archives keep 1800. C5-L6: the
	// release-JSON fetch goes to a file and is size-checked, so
	// it is an Invoke-WebRequest, not an Invoke-RestMethod.
	if strings.Count(text, "Invoke-WebRequest -Uri $uri -Headers (Get-ApiHeaders) -UseBasicParsing -TimeoutSec 30 -OutFile $releaseFile") != 1 {
		t.Error("install.ps1 Get-Release must bound its API call with -TimeoutSec 30 and fetch to a file (C3-L2, C5-L6)")
	}
	if strings.Count(text, "-TimeoutSec 1800") != 2 {
		t.Errorf("install.ps1 must bound only the 2 archive downloads with -TimeoutSec 1800 (C3-L2, C4-L4), found %d", strings.Count(text, "-TimeoutSec 1800"))
	}
	if strings.Count(text, "-TimeoutSec 30") != 5 {
		t.Errorf("install.ps1 must bound the API call and the 4 small downloads with -TimeoutSec 30 (C4-L4), found %d", strings.Count(text, "-TimeoutSec 30"))
	}
	// C3-L3 (ps1 half): the registry PATH checks already normalise
	// trailing slashes on both sides, so a legacy slashed entry
	// matches — guard against a regression here.
	if !strings.Contains(text, "$normEntries = @($entries | ForEach-Object { $_.TrimEnd('\\', '/') })") {
		t.Error("install.ps1 registry PATH check must keep its trailing-slash normalisation (C3-L3)")
	}
	if !strings.Contains(text, "$sessionEntries = ($env:Path -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\\', '/') })") {
		t.Error("install.ps1 session PATH check must keep its trailing-slash normalisation (C3-L3)")
	}
}

// TestInstallPs1Cycle4Guards (C4-L4, C4-L5, C4-L6, C4-L7): the
// Windows installer has no PowerShell in this sandbox, so these
// guard the script text (the live check is the CI windows-latest
// installer job) -- the same pattern as TestInstallPs1Cycle3Guards.
func TestInstallPs1Cycle4Guards(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	// C4-L7: the shared-temp comparison must normalise the
	// shared-dir side the same way as the install-dir side --
	// GetFullPath preserves a trailing separator, so a $env:TEMP
	// spelled "C:\Temp\" never matched the TrimEnd'd install dir.
	// (C6-L3: the shared dir is 8.3-expanded first, like the
	// install dir, so the TrimEnd now applies to the expanded
	// form.)
	if !strings.Contains(text, "(Expand-ShortPath (Resolve-LinkPath $shared)).TrimEnd('\\', '/')") {
		t.Error("install.ps1 shared-temp comparison must TrimEnd the Resolve-LinkPath($shared) side (C4-L7, C5-M2)")
	}
	// C4-L4: the four small downloads carry -TimeoutSec 30 (the
	// count is pinned in TestInstallPs1Cycle3Guards); the
	// .sha256/manifest/.sig lines must be the ones carrying it.
	for _, want := range []string{
		`Invoke-WebRequest -Uri $binSumAsset.url -Headers (Get-AssetHeaders) -UseBasicParsing -TimeoutSec 30`,
		`Invoke-WebRequest -Uri $toolsSumAsset.url -Headers (Get-AssetHeaders) -UseBasicParsing -TimeoutSec 30`,
		`Invoke-WebRequest -Uri $manifestAsset.url -Headers (Get-AssetHeaders) -UseBasicParsing -TimeoutSec 30`,
		`Invoke-WebRequest -Uri $manifestSigAsset.url -Headers (Get-AssetHeaders) -UseBasicParsing -TimeoutSec 30`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 small download must carry -TimeoutSec 30 (C4-L4): missing %q", want)
		}
	}
	// C4-L5: the archives are capped at 2 GiB (upgrade's
	// maxArchiveDownloadBytes), the small downloads at 10 MiB,
	// and both archives are size-checked before extraction
	// (Test-ZipSize sums the entries' uncompressed lengths, like
	// utils.Unzip's 1 GiB cap on the upgrade path).
	if strings.Count(text, "Test-DownloadSize -File (Join-Path $Stage $archive) -MaxBytes 2147483648") != 1 {
		t.Error("install.ps1 must cap the binary archive download at 2 GiB (C4-L5)")
	}
	if strings.Count(text, "Test-DownloadSize -File (Join-Path $Stage $toolsArchive) -MaxBytes 2147483648") != 1 {
		t.Error("install.ps1 must cap the tools archive download at 2 GiB (C4-L5)")
	}
	if strings.Count(text, "-MaxBytes 10485760") != 5 {
		t.Errorf("install.ps1 must cap all 4 small downloads plus the release JSON at 10 MiB (C4-L5, C5-L6), found %d", strings.Count(text, "-MaxBytes 10485760"))
	}
	if !strings.Contains(text, "if ($total -gt 1073741824)") {
		t.Error("install.ps1 Test-ZipSize must refuse an archive over the 1 GiB uncompressed limit (C4-L5)")
	}
	for _, want := range []string{
		`Test-ZipSize -ZipPath (Join-Path $Stage $archive) -Label $archive`,
		`Test-ZipSize -ZipPath (Join-Path $Stage $toolsArchive) -Label $toolsArchive`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 must check the uncompressed size before extracting: missing %q", want)
		}
	}
	binCheck := strings.Index(text, "Test-ZipSize -ZipPath (Join-Path $Stage $archive)")
	binExpand := strings.Index(text, `Expand-Archive -LiteralPath (Join-Path $Stage $archive)`)
	toolsCheck := strings.Index(text, "Test-ZipSize -ZipPath (Join-Path $Stage $toolsArchive)")
	toolsExpand := strings.Index(text, `Expand-Archive -LiteralPath (Join-Path $Stage $toolsArchive)`)
	if binCheck < 0 || binExpand < 0 || binCheck > binExpand {
		t.Error("install.ps1 must call Test-ZipSize on the binary archive before expanding it")
	}
	if toolsCheck < 0 || toolsExpand < 0 || toolsCheck > toolsExpand {
		t.Error("install.ps1 must call Test-ZipSize on the tools archive before expanding it")
	}
	// C4-L6: an install lock next to the install root -- a live
	// owner refuses loudly, a stale lock is stolen, the trap
	// releases the lock on error and the success path releases it
	// at the end.
	for _, want := range []string{
		`$InstallLockDir = "$InstallDir.lock"`,
		"already running",
		"function Release-InstallLock",
		"Release-InstallLock",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("install.ps1 install lock (C4-L6) is missing %q", want)
		}
	}
	trapIdx := strings.Index(text, "trap {")
	releaseIdx := strings.LastIndex(text, "Release-InstallLock")
	if trapIdx < 0 || releaseIdx < 0 || releaseIdx < trapIdx {
		t.Error("install.ps1 must release the install lock from its trap and at the end of a successful install (C4-L6)")
	}
	if strings.Count(text, "Release-InstallLock") < 3 {
		t.Errorf("install.ps1 must call Release-InstallLock in the trap, in the function definition, and at the end (C4-L6), found %d mentions", strings.Count(text, "Release-InstallLock"))
	}
}

// pure ASCII with no BOM, because Windows PowerShell 5.1 decodes a
// BOM-less script as ANSI — a literal fail/warn mark in the file
// becomes mojibake and the R-22 gate can never match. The gate
// must therefore use [char] code-point escapes, and doctor's
// output must be decoded as UTF-8 before matching. There is no
// PowerShell in this sandbox, so this test guards the script text
// (the live check is the CI windows-latest installer job).
func TestInstallPs1GateIsAscii(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"install.ps1", "install.bat"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}) {
			t.Errorf("%s must not have a UTF-8 BOM (it breaks irm | iex on PS 5.1)", name)
		}
		for i, b := range data {
			if b >= 0x80 {
				t.Errorf("%s: non-ASCII byte 0x%02x at offset %d — the file must stay pure ASCII for PS 5.1", name, b, i)
				break
			}
		}
	}
	script, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(script)
	if strings.Contains(text, "✗") || strings.Contains(text, "⚠") {
		t.Error("install.ps1 must not contain a literal fail/warn mark — PS 5.1 reads the file as ANSI and the gate patterns become mojibake; use [char] escapes")
	}
	if !strings.Contains(text, "[char]0x2717") || !strings.Contains(text, "[char]0x26A0") {
		t.Error("install.ps1 gate must build its fail/warn marks from [char] code-point escapes")
	}
	if !strings.Contains(text, "$failedManifest = ($doctorOut -split \"`n\") | Where-Object { ($_ -match $failMark)") {
		t.Error("install.ps1 fail gate must match on $failMark")
	}
	if !strings.Contains(text, "($_ -match $warnMark)") {
		t.Error("install.ps1 warn gate must match on $warnMark")
	}
	if !strings.Contains(text, "[Console]::OutputEncoding = [System.Text.Encoding]::UTF8") {
		t.Error("install.ps1 must decode doctor's output as UTF-8 before the gate reads it (stock PS 5.1 consoles are OEM-encoded)")
	}
	// C2-M1: the unsigned-manifest exclusion must be present here too.
	if !strings.Contains(text, "has no signature file") {
		t.Error("install.ps1 warn gate must exclude the unsigned-manifest resolver line ('has no signature file')")
	}
}

// TestInstallersPreferGhToken (C2-L1): both installers must honour
// GH_TOKEN first, then GITHUB_TOKEN — the same order as
// `aixfy upgrade` (resolveGitHubToken) — and name both variables
// in their error hints. The download path needs the network, so
// this guards the script text; the shell idiom itself is verified
// by direct simulation (see the cycle-2 area-C fix report).
func TestInstallersPreferGhToken(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	if !strings.Contains(shText, `GITHUB_TOKEN="${GH_TOKEN:-${GITHUB_TOKEN:-}}"`) {
		t.Error("install.sh must fold GH_TOKEN over GITHUB_TOKEN (GH_TOKEN wins, like `aixfy upgrade`)")
	}
	if !strings.Contains(shText, "set GH_TOKEN or GITHUB_TOKEN") {
		t.Error("install.sh error hints must name both GH_TOKEN and GITHUB_TOKEN")
	}
	ps, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatal(err)
	}
	psText := string(ps)
	if !strings.Contains(psText, "function Get-GitHubToken") {
		t.Error("install.ps1 must resolve its token through a Get-GitHubToken helper")
	}
	gh := strings.Index(psText, "if ($env:GH_TOKEN) { return $env:GH_TOKEN }")
	ghub := strings.Index(psText, "return $env:GITHUB_TOKEN")
	if gh < 0 || ghub < 0 || gh > ghub {
		t.Error("install.ps1 Get-GitHubToken must try GH_TOKEN before GITHUB_TOKEN")
	}
	if !strings.Contains(psText, "set `$env:GH_TOKEN or `$env:GITHUB_TOKEN") {
		t.Error("install.ps1 error hints must name both GH_TOKEN and GITHUB_TOKEN")
	}
}
