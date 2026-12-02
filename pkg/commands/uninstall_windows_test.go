//go:build windows

package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	gradleStopRunner = func(ctx context.Context, s, gh string, env []string) ([]byte, error) {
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

	// The exact command line the real runner hands to cmd /C:
	// `call` keeps the batch file's exit code, and the args are
	// --gradle-user-home <home> --stop, quoted for cmd.exe.
	line, err := gradleStopCmdLine(script, gradleHome)
	if err != nil {
		t.Fatal(err)
	}
	want := `call "` + script + `" --gradle-user-home "` + gradleHome + `" --stop`
	if line != want {
		t.Errorf("gradleStopCmdLine = %q, want %q", line, want)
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
func TestSelfDeleteCmdIsVerbatim(t *testing.T) {
	exe := `C:\Users\R%26D\.aixfy\aixfy.exe`
	root := `C:\Users\R%26D\.aixfy`
	cmd, err := selfDeleteCmd(exe, root)
	if err != nil {
		t.Fatal(err)
	}
	line, err := selfDeleteCmdLine(exe, root, filepath.Join(root, selfDeleteLogName))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if cmd.SysProcAttr != nil {
		got = cmd.SysProcAttr.CmdLine
	}
	if got != "cmd /C "+line {
		t.Fatalf("self-delete CmdLine = %q, want %q", got, "cmd /C "+line)
	}
	if strings.Contains(got, `\"`) {
		t.Errorf("self-delete CmdLine %q contains a backslash-escaped quote — cmd.exe would mangle it", got)
	}
}

func TestGradleStopCmdIsVerbatim(t *testing.T) {
	script := `C:\Users\R%26D\.aixfy-gradle\gradle-9.9.3\bin\gradle.bat`
	home := `C:\Users\R%26D\.aixfy-gradle`
	cmd, err := gradleStopCmd(context.Background(), script, home, nil)
	if err != nil {
		t.Fatal(err)
	}
	line, err := gradleStopCmdLine(script, home)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if cmd.SysProcAttr != nil {
		got = cmd.SysProcAttr.CmdLine
	}
	if got != "cmd /C "+line {
		t.Fatalf("gradle-stop CmdLine = %q, want %q", got, "cmd /C "+line)
	}
	if strings.Contains(got, `\"`) {
		t.Errorf("gradle-stop CmdLine %q contains a backslash-escaped quote — cmd.exe would mangle it", got)
	}
}
