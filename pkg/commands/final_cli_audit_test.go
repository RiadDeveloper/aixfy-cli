package commands

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Final CLI-surface audit (2026-11-23): every command, flag, help text
// and error message, probed live. These tests pin the five fixes;
// the rest of the audit (exit codes, conflict errors, version
// consistency, watch-mode Ctrl+C, doctor accuracy) was verified
// against the built binary and is recorded in
// ~/workspace/aixfy-cli-go-analysis/final-cli-audit-2026-11-23.md.

// executeRoot runs the real command tree with args and returns the
// error Execute reports (nil for --help and for commands that print
// help and exit 0). Output is discarded unless the caller passes a
// buffer to capture.
func executeRoot(t *testing.T, out io.Writer, args ...string) error {
	t.Helper()
	root := newRootCmd()
	root.SetOut(out)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	root.SetArgs(args)
	return root.Execute()
}

func TestSyncBuildHelpHasNoBacktickFlagNames(t *testing.T) {
	// pflag renders a backquoted span in a flag's usage string as
	// the flag's value name in --help, so the sync-build flags whose
	// usage said `aixfy sync --self` showed up as
	// "--self aixfy sync --self". No sync-build flag usage may
	// contain a backtick at all.
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"sync", "build"})
	if err != nil {
		t.Fatalf("Find(sync build): %v", err)
	}
	for _, name := range []string{"self", "del-remote", "del-local", "dev-deps", "project-deps"} {
		f := cmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("sync build has no --%s flag", name)
		}
		if strings.Contains(f.Usage, "`") {
			t.Fatalf("--%s usage still contains a backtick: %q", name, f.Usage)
		}
	}
	var buf bytes.Buffer
	if err := executeRoot(t, &buf, "sync", "build", "--help"); err != nil {
		t.Fatalf("sync build --help: %v", err)
	}
	for _, bad := range []string{"--del-local aixfy", "--del-remote aixfy", "--dev-deps aixfy", "--project-deps aixfy", "--self aixfy"} {
		if strings.Contains(buf.String(), bad) {
			t.Fatalf("sync build --help still shows a backtick placeholder %q", bad)
		}
	}
	if !strings.Contains(buf.String(), "--del-local") || !strings.Contains(buf.String(), "run plain aixfy sync --del-local instead") {
		t.Fatalf("sync build --help lost the --del-local guidance:\n%s", buf.String())
	}
}

func TestDepsUnknownSubcommandFails(t *testing.T) {
	// `aixfy deps bogus` used to print help and exit 0 (deps had no
	// Run, so cobra returned ErrHelp before validating args).
	if err := executeRoot(t, io.Discard, "deps", "bogus"); err == nil {
		t.Fatal("aixfy deps bogus: got no error, want a loud failure")
	} else if !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("aixfy deps bogus: error %q does not name the bad subcommand", err)
	}
	// Bare `aixfy deps` still shows help and succeeds.
	if err := executeRoot(t, io.Discard, "deps"); err != nil {
		t.Fatalf("aixfy deps: %v, want help with exit 0", err)
	}
}

func TestCompletionUnknownShellFails(t *testing.T) {
	// Cobra's default completion command has Args: NoArgs but no Run,
	// so it was not runnable and `aixfy completion bogus` printed
	// help and exited 0 (ErrHelp precedes arg validation).
	if err := executeRoot(t, io.Discard, "completion", "bogus"); err == nil {
		t.Fatal("aixfy completion bogus: got no error, want a loud failure")
	} else if !strings.Contains(err.Error(), `"bogus"`) {
		t.Fatalf("aixfy completion bogus: error %q does not name the bad shell", err)
	}
	// Bare `aixfy completion` still shows help and succeeds, and a
	// real shell still generates its script. (The script text is not
	// asserted here: cobra captures the root's output writer when
	// the completion command is created, so SetOut in the test does
	// not redirect it — generation itself is proven by the live
	// binary probe in the audit ledger.)
	if err := executeRoot(t, io.Discard, "completion"); err != nil {
		t.Fatalf("aixfy completion: %v, want help with exit 0", err)
	}
	if err := executeRoot(t, io.Discard, "completion", "bash"); err != nil {
		t.Fatalf("aixfy completion bash: %v", err)
	}
}

// TestNormalizeArgsSingleDashNoDescriptions pins the companion half
// of the completion fix: cobra's shell subcommands define
// --no-descriptions, so its single-dash form must rewrite like every
// other long flag (the knownLongFlags backstop test fails otherwise).
func TestNormalizeArgsSingleDashNoDescriptions(t *testing.T) {
	got := normalizeArgs([]string{"aixfy", "completion", "bash", "-no-descriptions"})
	want := []string{"aixfy", "completion", "bash", "--no-descriptions"}
	if len(got) != len(want) {
		t.Fatalf("normalizeArgs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("normalizeArgs = %v, want %v", got, want)
		}
	}
}

func TestDepsTreeMissingConfigNamesReason(t *testing.T) {
	// RunTree used to report "Failed to load the config file
	// aixfy.yml" with no reason, while RunOutdated named the
	// underlying error. A missing file must say so.
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	// The error line lands on stderr.
	_, out := captureStdoutStderr(t, func() { code = dc.RunTree() })
	if code == 0 {
		t.Fatalf("RunTree() = 0 in a dir with no aixfy.yml, want 1 (output %q)", out)
	}
	// The missing-file wording is OS-specific: "no such file or
	// directory" on Unix, "The system cannot find the file
	// specified." on Windows.
	if !strings.Contains(out, "no such file") && !strings.Contains(out, "cannot find the file") {
		t.Fatalf("RunTree() output %q does not name the missing file", out)
	}
}

// sandboxJDK finds a real JDK for the JAVA_HOME tests: the test
// process's own JAVA_HOME first, then the sandbox toolchain dir.
// It skips the test when neither exists (a bare checkout has no JDK
// to point at).
func sandboxJDK(t *testing.T) string {
	t.Helper()
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		if _, err := os.Stat(filepath.Join(jh, "bin", "javac")); err == nil {
			return jh
		}
	}
	home, err := os.UserHomeDir()
	if err == nil {
		jh := filepath.Join(home, "workspace", "tools", "jdk-17")
		if _, err := os.Stat(filepath.Join(jh, "bin", "javac")); err == nil {
			return jh
		}
	}
	t.Skip("no JDK found (JAVA_HOME unset and no sandbox jdk-17)")
	return ""
}

func TestDoctorCheckJavaUsesJavaHomeEnv(t *testing.T) {
	// checkJava used to consult only aixfy.yml java_home and PATH,
	// while the build (JavacExe) prefers JAVA_HOME over PATH: with
	// JAVA_HOME set to a valid JDK and javac off PATH, doctor failed
	// "not found on PATH" while builds worked fine.
	if runtime.GOOS == "windows" {
		t.Skip("PATH-without-javac setup is Unix-specific")
	}
	jdk := sandboxJDK(t)
	dir := t.TempDir()
	noJavacPath := t.TempDir() // an empty dir: no javac on PATH

	t.Setenv("JAVA_HOME", jdk)
	t.Setenv("PATH", noJavacPath)
	d := testDoctorCommand(t, dir)
	check := d.checkJava()
	if check.status != "ok" {
		t.Fatalf("checkJava with valid JAVA_HOME off PATH: %+v, want ok", check)
	}
	if check.name != "JDK (JAVA_HOME)" {
		t.Fatalf("checkJava name = %q, want %q", check.name, "JDK (JAVA_HOME)")
	}
	if !strings.Contains(check.detail, "javac 17") {
		t.Fatalf("checkJava detail = %q, want javac 17", check.detail)
	}
}

func TestDoctorCheckJavaBadJavaHomeEnv(t *testing.T) {
	// A stale JAVA_HOME must fail naming JAVA_HOME, not blame PATH.
	if runtime.GOOS == "windows" {
		t.Skip("PATH-without-javac setup is Unix-specific")
	}
	dir := t.TempDir()
	t.Setenv("JAVA_HOME", filepath.Join(dir, "no-such-jdk"))
	t.Setenv("PATH", t.TempDir())
	d := testDoctorCommand(t, dir)
	check := d.checkJava()
	if check.status != "fail" {
		t.Fatalf("checkJava with bogus JAVA_HOME: %+v, want fail", check)
	}
	if !strings.Contains(check.detail, "JAVA_HOME") {
		t.Fatalf("checkJava detail = %q, want it to name JAVA_HOME", check.detail)
	}
	if !strings.Contains(check.fix, "JAVA_HOME") {
		t.Fatalf("checkJava fix = %q, want it to name JAVA_HOME", check.fix)
	}
}
