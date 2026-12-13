package commands

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// A failed tool's error repeats only the tail of its output:
// the whole output already streamed above, so echoing it whole
// printed every line twice.
func TestFailureTail(t *testing.T) {
	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	got := failureTail("Gradle output", strings.Join(lines, "\n"))
	if !strings.Contains(got, "last 40 of 100 lines") {
		t.Fatalf("tail header missing: %q", got)
	}
	if strings.Contains(got, "line 60\n") || !strings.Contains(got, "line 61") || !strings.Contains(got, "line 100") {
		t.Fatalf("tail is not the last 40 lines: %q", got)
	}
	if n := strings.Count(got, "\n"); n != 41 {
		t.Fatalf("tail has %d lines, want header + 40", n)
	}
	short := failureTail("compiler output", "one\ntwo")
	if !strings.Contains(short, "last 2 lines") || !strings.Contains(short, "one\ntwo") {
		t.Fatalf("short output mangled: %q", short)
	}
	if empty := failureTail("compiler output", ""); !strings.Contains(empty, "printed nothing") {
		t.Fatalf("empty output: %q", empty)
	}
}

// A typo'd command or flag is one error line plus a help hint,
// never the full usage flood; --help still prints full help.
func TestTypoOutputShape(t *testing.T) {
	run := func(args ...string) (int, string) {
		root := newRootCmd()
		root.SetArgs(args)
		var code int
		errOut := captureStderr(t, func() { code = runRootCmd(root) })
		return code, errOut
	}
	code, errOut := run("buidl")
	if code != 1 || !strings.Contains(errOut, `unknown command "buidl"`) || !strings.Contains(errOut, "build") {
		t.Fatalf("typo command: code %d, stderr %q", code, errOut)
	}
	if strings.Contains(errOut, "Usage:") || strings.Count(strings.TrimSpace(errOut), "\n") > 5 {
		t.Fatalf("typo command flooded usage: %q", errOut)
	}
	code, errOut = run("build", "--bogus")
	if code != 1 || !strings.Contains(errOut, "unknown flag: --bogus") {
		t.Fatalf("unknown flag: code %d, stderr %q", code, errOut)
	}
	if !strings.Contains(errOut, "Run 'aixfy build --help' for usage.") {
		t.Fatalf("unknown flag missing help hint: %q", errOut)
	}
	if strings.Contains(errOut, "Usage:") || strings.Contains(errOut, "--proguard") {
		t.Fatalf("unknown flag flooded usage: %q", errOut)
	}
	// Full help still works.
	root := newRootCmd()
	root.SetArgs([]string{"--help"})
	var helpCode int
	out := captureStdout(t, func() { helpCode = runRootCmd(root) })
	if helpCode != 0 || !strings.Contains(out, "Usage:") || !strings.Contains(out, "build") {
		t.Fatalf("--help: code %d, out %q", helpCode, out)
	}
}

// Daemon help names the opt-in rule and the env var; sync build
// carries --no-daemon like build does.
func TestDaemonHelpAndSyncBuildNoDaemon(t *testing.T) {
	root := newRootCmd()
	for _, name := range []string{"kotlin-daemon", "xtend-daemon", "javac-daemon", "d8-daemon", "r8-daemon"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd == nil {
			t.Fatalf("find %s: %v", name, err)
		}
		if !strings.Contains(cmd.Long, "opt-in") || !strings.Contains(cmd.Long, "AIXFY_") || !strings.Contains(cmd.Long, "AIXFY_NO_DAEMON") {
			t.Fatalf("%s help does not name opt-in/env: %q", name, cmd.Long)
		}
		if strings.Contains(cmd.Long, "starts itself on the first") {
			t.Fatalf("%s help still claims desktop auto-start: %q", name, cmd.Long)
		}
	}
	sb, _, err := root.Find([]string{"sync", "build"})
	if err != nil || sb.Flags().Lookup("no-daemon") == nil {
		t.Fatalf("sync build has no --no-daemon flag: %v", err)
	}
	for _, name := range []string{"apk", "add", "clean"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Flags().Lookup("yml") == nil {
			t.Fatalf("%s has no --yml flag: %v", name, err)
		}
	}
}

// `apk <file> --build` is a loud error, not a silently ignored
// flag packaging the stale file.
func TestApkBuildWithExplicitFileRefused(t *testing.T) {
	var code int
	errOut := captureStderr(t, func() {
		code = runApkCommand(nil, services.NewLogger(), nil, []string{"out/x.aix"}, apkOptions{buildFirst: true})
	})
	if code != 1 || !strings.Contains(errOut, "--build cannot be combined") {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
}

// ci --dry-run: stdout is pure YAML even when a warning fires
// (JDK floor) and even in --format=json mode.
func TestCIDryRunStdoutPurity(t *testing.T) {
	dir := t.TempDir()
	yml := "name: T\npackage: com.example.t\nauthor: T\nversion: 1\nmin_sdk: 21\njava_home: /opt/jdk-8\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	for _, jsonMode := range []bool{false, true} {
		lgr := services.NewLogger()
		lgr.JSON = jsonMode
		fs, err := services.NewFileService(dir, lgr)
		if err != nil {
			t.Fatal(err)
		}
		ci := NewCICommand(fs, lgr)
		var code int
		out, errOut := captureStdoutStderr(t, func() { code = ci.RunCI(true, true) })
		if code != 0 {
			t.Fatalf("json=%v: code %d, stderr %q", jsonMode, code, errOut)
		}
		if !strings.HasPrefix(out, "# Generated by 'aixfy ci'") || strings.Contains(out, "warn") || strings.Contains(out, "{") && strings.Contains(out, "\"level\"") {
			t.Fatalf("json=%v: stdout is not pure YAML: %.200q", jsonMode, out)
		}
		if !strings.Contains(errOut, "below the minimum 17") {
			t.Fatalf("json=%v: floor warning missing from stderr: %q", jsonMode, errOut)
		}
	}
}

// copy --print: stdout is pure XML; the picker prompt and the
// choice list go to stderr.
func TestCopyPrintStdoutPurity(t *testing.T) {
	dir := t.TempDir()
	rawDir := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		t.Fatal(err)
	}
	comps := `[{"name":"Alpha","type":"com.example.Alpha","events":[{"name":"Clicked","description":"d","params":[]}]},{"name":"Beta","type":"com.example.Beta","events":[{"name":"Tapped","description":"d","params":[]}]}]`
	if err := os.WriteFile(filepath.Join(rawDir, "components.json"), []byte(comps), 0644); err != nil {
		t.Fatal(err)
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	// Feed the picker "1" through the shared stdin reader.
	oldReader := stdinReader
	defer func() { stdinReader = oldReader }()
	stdinReader = bufio.NewReader(strings.NewReader("1\n"))
	copyCmd := NewCopyCommand(fs, lgr)
	var code int
	out, errOut := captureStdoutStderr(t, func() { code = copyCmd.Run("", "event", true) })
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if !strings.HasPrefix(strings.TrimSpace(out), "<") || strings.Contains(out, "Choose") || strings.Contains(out, "Components:") {
		t.Fatalf("stdout is not pure XML: %q", out)
	}
	if !strings.Contains(errOut, "Components:") || !strings.Contains(errOut, "Choose a number:") {
		t.Fatalf("prompt missing from stderr: %q", errOut)
	}
}

// Every menu box line has the same visible width, colour and
// emoji included.
func TestMenuBoxWidth(t *testing.T) {
	lines := []string{
		menuBoxBorder("╭", "╮"),
		menuBoxLine("📂 Project Summary"),
		menuBoxLine("  • Directory: some-very-long-project-directory-name-here"),
		menuBoxLine("💡 Getting Started"),
		menuBoxLine(strings.Repeat("─", menuBoxInner-2)),
		menuBoxBorder("╰", "╯"),
	}
	want := visibleWidth(lines[0])
	for _, line := range lines {
		if got := visibleWidth(line); got != want {
			t.Fatalf("box line width %d, want %d: %q", got, want, line)
		}
	}
	if got := truncateVisible("abcdefghij", 5); got != "abcd…" {
		t.Fatalf("truncateVisible = %q", got)
	}
}

// Ctrl+C during a catch-up rebuild stops instead of rebuilding
// again.
func TestRebuildUntilStableHonoursStop(t *testing.T) {
	rebuilds := 0
	state := func(n int64) map[string]fileState {
		return map[string]fileState{"a.java": {size: n}}
	}
	got := rebuildUntilStableStop(state(1),
		func() int { rebuilds++; return 0 },
		func() map[string]fileState { return state(2) },
		services.NewLogger(),
		func() bool { return true })
	if rebuilds != 0 {
		t.Fatalf("rebuild ran %d times after stop", rebuilds)
	}
	if len(got) != 1 {
		t.Fatalf("snapshot = %v", got)
	}
}
