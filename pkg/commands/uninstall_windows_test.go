//go:build windows

package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"aixfy/pkg/services"
)

// R-05: on Windows the daemon-stop runs gradle.bat through cmd.exe,
// whose quoting and exit-code behaviour differ from a direct exec —
// so the exact invocation (script, args, JAVA_HOME env) is pinned
// here through the injectable gradleStopRunner, plus the exact
// command line the real runner hands to cmd.exe.
func TestUninstallStopGradleDaemonsWindowsInvocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	fakeJDK := filepath.Join(home, "jdk-17")
	if err := os.MkdirAll(filepath.Join(fakeJDK, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", fakeJDK)
	gradleHome := filepath.Join(home, ".aixfy-gradle")
	script := filepath.Join(gradleHome, "gradle-"+services.GradleVersion, "bin", "gradle.bat")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("@echo off\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var gotScript, gotHome string
	var gotEnv []string
	old := gradleStopRunner
	gradleStopRunner = func(ctx context.Context, s, gh string, env []string, lgr *services.Logger) ([]byte, error) {
		gotScript, gotHome, gotEnv = s, gh, env
		return []byte("stopped"), nil
	}
	t.Cleanup(func() { gradleStopRunner = old })

	u := newUninstallTestCommand(t, t.TempDir(), filepath.Join(home, ".config", "aixfy"))
	u.stopGradleDaemons(gradleHome)

	if gotScript != script {
		t.Errorf("stop invoked with script %q, want the gradle.bat %q", gotScript, script)
	}
	if gotHome != gradleHome {
		t.Errorf("stop invoked with Gradle home %q, want %q", gotHome, gradleHome)
	}
	found := false
	for _, e := range gotEnv {
		if e == "JAVA_HOME="+fakeJDK {
			found = true
		}
	}
	if !found {
		t.Errorf("stop env %v has no JAVA_HOME=%s", gotEnv, fakeJDK)
	}

	// The exact command line the real runner hands to cmd /C: the
	// script and Gradle home reach cmd through environment
	// variables (%AIXFY_STOP_SCRIPT% / %AIXFY_STOP_HOME%), never
	// as literals on the line — a % or parens in either path can
	// then never pair up or close a block (M-2). The line is
	// wrapped in an extra pair of quotes because cmd /C strips
	// the first and last quote of a /C string that starts with
	// one. No `call`: it would re-parse the line and re-pair the
	// %s the expansion just inserted.
	line := gradleStopCmdLine()
	want := `""%AIXFY_STOP_SCRIPT%" --gradle-user-home "%AIXFY_STOP_HOME%" --stop"`
	if line != want {
		t.Errorf("gradleStopCmdLine = %q, want %q", line, want)
	}
	cmd, err := gradleStopCmd(context.Background(), script, gradleHome, nil)
	if err != nil {
		t.Fatal(err)
	}
	foundScript, foundHome := false, false
	for _, e := range cmd.Env {
		if e == gradleStopEnvScript+"="+script {
			foundScript = true
		}
		if e == gradleStopEnvHome+"="+gradleHome {
			foundHome = true
		}
	}
	if !foundScript || !foundHome {
		t.Errorf("gradleStopCmd env %v has no %s=%s / %s=%s", cmd.Env, gradleStopEnvScript, script, gradleStopEnvHome, gradleHome)
	}
}

// R-19: a PATH entry recorded in 8.3 short form must still match
// the long install root once expanded with GetLongPathName.
func TestFilterPathSegmentsExpandsShortNames(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aixfy-install-long-directory-name")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	short := getShortPath(dir)
	if short == dir {
		t.Skip("8.3 short names are disabled on this volume, so no short form exists to expand")
	}
	// Compare against the fully expanded dir, not dir itself:
	// GetLongPathName expands EVERY short component, and the
	// TempDir parent may already be short (C:\Users\RUNNER~1
	// on the CI runner), so dir still carries a short segment
	// the expansion removes.
	if got, want := getLongPath(short), getLongPath(dir); !strings.EqualFold(got, want) {
		t.Fatalf("getLongPath(%q) = %q, want %q", short, got, want)
	}
	path := short + `;C:\Windows\System32`
	if got := filterPathSegments(path, dir); got != `C:\Windows\System32` {
		t.Errorf("filterPathSegments(%q, %q) = %q, want %q", path, dir, got, `C:\Windows\System32`)
	}
}

// The self-delete and gradle-stop commands must reach cmd.exe
// verbatim through SysProcAttr.CmdLine: exec.Command("cmd",
// "/C", cmdLine) re-quotes the argument with EscapeArg, turning
// each inner " into \" — cmd.exe has no backslash escape, so it
// reads the backslash as a literal and the quote as a toggle,
// mangling every quoted path. That was the run 46821197289
// failure: the helper ran with mangled paths, `if not exist` on
// them was trivially true, and it exited 0 on the first attempt
// having deleted nothing — while the install root survived the
// 30 s wait. The same broken pattern meant the a0f37c9
// daemon-stop likely did nothing on Windows either.
//
// C1-L8: the self-delete script's own path reaches cmd through
// the %AIXFY_SELF_DELETE_SCRIPT% environment variable (the
// gradleStopCmdLine pattern), never as a literal on the /C line:
// when 8.3 names are disabled the long %TEMP% path — including
// any %NAME% pair in it — would expand on the line. C1-M2: the
// helper log sits in %TEMP% next to the script, not inside the
// install root, so it survives the root's removal.
func TestSelfDeleteCmdIsVerbatim(t *testing.T) {
	exe := `C:\Users\R%26D\.aixfy\aixfy.exe`
	root := `C:\Users\R%26D\.aixfy`
	cmd, scriptPath, err := selfDeleteCmd(exe, root)
	if err != nil {
		t.Fatal(err)
	}
	// The helper deletes its own script when it runs; in this
	// test it never runs, so remove the temp file afterwards.
	t.Cleanup(func() { os.Remove(scriptPath) })
	if !strings.HasSuffix(scriptPath, ".bat") {
		t.Errorf("self-delete script path %q does not end in .bat", scriptPath)
	}
	var got string
	if cmd.SysProcAttr != nil {
		got = cmd.SysProcAttr.CmdLine
	}
	if got != "cmd /C "+selfDeleteCmdLine() {
		t.Fatalf("self-delete CmdLine = %q, want %q", got, "cmd /C "+selfDeleteCmdLine())
	}
	if strings.Contains(got, `\"`) {
		t.Errorf("self-delete CmdLine %q contains a backslash-escaped quote — cmd.exe would mangle it", got)
	}
	// No literal path on the line at all: the script path arrives
	// through the environment, so a % or parens in %TEMP% can
	// never pair up or close a block there.
	if strings.Contains(got, scriptPath) {
		t.Errorf("self-delete CmdLine %q carries the literal script path %q — it must arrive through %%%s%%", got, scriptPath, selfDeleteEnvScript)
	}
	foundScript := false
	for _, e := range cmd.Env {
		if e == selfDeleteEnvScript+"="+scriptPath {
			foundScript = true
		}
	}
	if !foundScript {
		t.Errorf("self-delete cmd env %v has no %s=%s", cmd.Env, selfDeleteEnvScript, scriptPath)
	}
	// The script the command launches is exactly the generated
	// helper (M-2/B-F2): the % in the path doubled to %% for the
	// batch parser, no for-loop block anywhere — and the log
	// path is the %TEMP% log, not one inside the root.
	wantScript, err := selfDeleteScript(exe, root, selfDeleteLogPath(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != wantScript {
		t.Errorf("self-delete script file %q differs from selfDeleteScript output", scriptPath)
	}
	// The helper must run fully hidden: DETACHED_PROCESS alone
	// only detaches it from the parent console — under Windows
	// Terminal as the default terminal app a detached cmd.exe
	// can still flash a console window on every spawn — so
	// CREATE_NO_WINDOW must be in the flags too.
	var flags uint32
	if cmd.SysProcAttr != nil {
		flags = cmd.SysProcAttr.CreationFlags
	}
	if flags&createNoWindow == 0 {
		t.Errorf("self-delete CreationFlags %#x has no CREATE_NO_WINDOW — the helper would flash a console window", flags)
	}
	if flags&detachedProcess == 0 {
		t.Errorf("self-delete CreationFlags %#x has no DETACHED_PROCESS", flags)
	}
}

func TestGradleStopCmdIsVerbatim(t *testing.T) {
	script := `C:\Users\R%26D\.aixfy-gradle\gradle-9.9.3\bin\gradle.bat`
	home := `C:\Users\R%26D\.aixfy-gradle`
	cmd, err := gradleStopCmd(context.Background(), script, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if cmd.SysProcAttr != nil {
		got = cmd.SysProcAttr.CmdLine
	}
	if got != "cmd /C "+gradleStopCmdLine() {
		t.Fatalf("gradle-stop CmdLine = %q, want %q", got, "cmd /C "+gradleStopCmdLine())
	}
	if strings.Contains(got, `\"`) {
		t.Errorf("gradle-stop CmdLine %q contains a backslash-escaped quote — cmd.exe would mangle it", got)
	}
	foundScript, foundHome := false, false
	for _, e := range cmd.Env {
		if e == gradleStopEnvScript+"="+script {
			foundScript = true
		}
		if e == gradleStopEnvHome+"="+home {
			foundHome = true
		}
	}
	if !foundScript || !foundHome {
		t.Errorf("gradle-stop cmd env %v has no %s / %s for the %% paths", cmd.Env, gradleStopEnvScript, gradleStopEnvHome)
	}
}

// The kill-on-close job (B-F4) must be creatable: without it a
// timed-out --stop kills only cmd.exe and leaves the Gradle JVM
// holding its locks.
func TestKillOnCloseJobCreates(t *testing.T) {
	job, err := newKillOnCloseJob()
	if err != nil {
		t.Fatalf("newKillOnCloseJob: %v", err)
	}
	if job == 0 {
		t.Fatal("newKillOnCloseJob returned a zero handle")
	}
	defer closeJobHandle(job)
	if got := unsafe.Sizeof(jobObjectBasicLimitInformation{}); got != 64 {
		t.Errorf("jobObjectBasicLimitInformation size = %d, want 64 (the Win32 struct)", got)
	}
	if got := unsafe.Sizeof(jobObjectExtendedLimitInformation{}); got != 144 {
		t.Errorf("jobObjectExtendedLimitInformation size = %d, want 144 (the Win32 struct)", got)
	}
}

// A failed job creation must warn loudly instead of silently
// proceeding without the tree-kill: the stop still runs, but the
// user must know a timed-out --stop may leave the Gradle JVM
// behind. The job creation is forced to fail through the
// newKillOnCloseJobFunc seam; the stop itself runs against a
// fake gradle.bat that exits 0.
func TestRunGradleStopWarnsWhenJobCreationFails(t *testing.T) {
	old := newKillOnCloseJobFunc
	newKillOnCloseJobFunc = func() (syscall.Handle, error) {
		return 0, errors.New("fake job failure")
	}
	t.Cleanup(func() { newKillOnCloseJobFunc = old })

	gradleHome := t.TempDir()
	script := filepath.Join(gradleHome, "gradle-9.9.3", "bin", "gradle.bat")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("@echo off\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, errOut := captureStdoutStderr(t, func() {
		if _, err := runGradleStop(ctx, script, gradleHome, os.Environ(), services.NewLogger()); err != nil {
			t.Errorf("runGradleStop with a failing job creation: %v (want nil — the stop itself ran)", err)
		}
	})
	if !strings.Contains(out+errOut, "kill-on-close") || !strings.Contains(out+errOut, "fake job failure") {
		t.Errorf("runGradleStop with a failing job creation warned %q, want it to name the kill-on-close job and the failure", out+errOut)
	}
}
