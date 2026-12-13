package utils

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// shellCmd returns the platform shell for a one-liner plus its
// arguments: /bin/sh -c on Unix, cmd.exe /c on Windows. The two
// scripts are the same test in each shell's own syntax (cmd.exe
// has no sleep/echo-to-stderr/pwd — its equivalents are timeout,
// 1>&2 and cd). Tests that assert the error names the command
// must use shellName, not a hardcoded "/bin/sh".
func shellCmd(unix, windows string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd.exe", []string{"/c", windows}
	}
	return "/bin/sh", []string{"-c", unix}
}

// shellName is the shell binary shellCmd runs on this OS.
func shellName() string {
	if runtime.GOOS == "windows" {
		return "cmd.exe"
	}
	return "/bin/sh"
}

// sleepCmd is a command that runs for about the given whole
// seconds: sleep on Unix, timeout /nobreak on Windows (timeout
// counts in whole seconds and needs /nobreak so it never waits
// for a keypress on a headless runner).
func sleepCmd(seconds int) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd.exe", []string{"/c", "timeout /t " + strconv.Itoa(seconds) + " /nobreak >nul"}
	}
	return "/bin/sleep", []string{strconv.Itoa(seconds)}
}

// D-P2-5: a child that exits at once while a grandchild keeps
// stdout open must not defeat the timeout. `sh -c 'sleep 6 &'`
// exits immediately; the backgrounded sleep inherits the stdout
// pipe, so the drain goroutines see no EOF until it exits. The
// old code waited for them unboundedly (wg.Wait past the
// deadline, ~6 s for a 1 s timeout); the fix bounds the drain by
// the timeout, closes the pipes and returns a timeout error
// naming the command.
func TestRunExecutableGrandchildHoldingPipeTimesOut(t *testing.T) {
	pr := &ProcessRunner{Timeout: time.Second}
	start := time.Now()
	// Unix: `sleep 6 &` exits at once, the backgrounded sleep keeps
	// the pipe open. Windows: timeout.exe cannot hold a pipe —
	// it exits at once when stdin is redirected ("Input
	// redirection is not supported") — so the pipe holder is the
	// shared fake executable instead: it exits at once while its
	// grandchild holds the pipes for 6 s. The error must name the
	// command that was run, whatever it is.
	var cmd string
	var args []string
	wantName := shellName()
	if runtime.GOOS == "windows" {
		cmd = utilsFakeExe(t)
		wantName = filepath.Base(cmd)
	} else {
		cmd, args = shellCmd("sleep 6 &", "")
	}
	err := pr.RunExecutable(cmd, args, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("RunExecutable with a pipe-holding grandchild returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want a timeout error naming the command", err.Error())
	}
	if !strings.Contains(err.Error(), wantName) {
		t.Fatalf("error = %q, want it to name the command %q", err.Error(), wantName)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("RunExecutable took %s with a 1s timeout — the pipe drain outlived the deadline", elapsed)
	}
}

// The bounded drain must not truncate output when the child exits
// promptly: every line the child wrote still reaches LogCallback.
func TestRunExecutableDrainsOutputBeforeWait(t *testing.T) {
	var got []string
	pr := &ProcessRunner{Timeout: 10 * time.Second, LogCallback: func(line string) { got = append(got, line) }}
	// No space before &: cmd.exe's echo prints everything up to
	// the &, including a trailing space, so `echo first & ...`
	// streams "first " and the comparison fails.
	shell, args := shellCmd("echo first; echo second; echo third", "echo first&echo second&echo third")
	err := pr.RunExecutable(shell, args, nil)
	if err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	if len(got) != 3 || got[0] != "first" || got[1] != "second" || got[2] != "third" {
		t.Fatalf("streamed lines = %v, want [first second third]", got)
	}
}

// P2 T1 process_runner timeout: a command that exits on its own
// right at its deadline reports "timed out" with a nil process
// error — %w with a nil error formats as "%!w(<nil>)".
func TestTimeoutErrorNilWaitErrHasNoFormatVerb(t *testing.T) {
	err := timeoutError("aixfy-test", time.Second, nil)
	if err == nil {
		t.Fatal("timeoutError with nil waitErr returned nil")
	}
	if strings.Contains(err.Error(), "%!w(") {
		t.Fatalf("timeoutError with nil waitErr = %q (contains %%!w(<nil>))", err.Error())
	}
	if want := "aixfy-test timed out after 1s"; err.Error() != want {
		t.Fatalf("timeoutError with nil waitErr = %q, want %q", err.Error(), want)
	}
}

// SlowNote heartbeat (Item 14): a command that runs longer than
// SlowAfter logs a "still working" line through LogCallback,
// repeating every SlowAfter until it exits; a fast command logs
// nothing extra, and without SlowNote a slow command logs nothing
// either — probes and short commands stay byte-identical.
func TestRunExecutableSlowNoteHeartbeat(t *testing.T) {
	var mu sync.Mutex
	var got []string
	pr := &ProcessRunner{
		Timeout:   30 * time.Second,
		SlowNote:  "Compiling Xtend sources",
		SlowAfter: 200 * time.Millisecond,
		LogCallback: func(line string) {
			mu.Lock()
			got = append(got, line)
			mu.Unlock()
		},
	}
	shell, args := sleepCmd(1)
	if err := pr.RunExecutable(shell, args, nil); err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 2 {
		t.Fatalf("heartbeat lines = %v, want at least 2 over a 1s run with a 200ms interval", got)
	}
	for _, line := range got {
		if !strings.Contains(line, "Still working: Compiling Xtend sources") || !strings.Contains(line, "elapsed") {
			t.Fatalf("heartbeat line = %q, want the step name and elapsed time", line)
		}
	}
}

func TestRunExecutableSlowNoteSilentWhenFast(t *testing.T) {
	var got []string
	pr := &ProcessRunner{
		Timeout:     10 * time.Second,
		SlowNote:    "Compiling Xtend sources",
		SlowAfter:   200 * time.Millisecond,
		LogCallback: func(line string) { got = append(got, line) },
	}
	shell, args := shellCmd("echo done", "echo done")
	if err := pr.RunExecutable(shell, args, nil); err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	for _, line := range got {
		if strings.Contains(line, "Still working") {
			t.Fatalf("fast command logged a heartbeat: %v", got)
		}
	}
}

func TestRunExecutableNoSlowNoteNoHeartbeat(t *testing.T) {
	var got []string
	pr := &ProcessRunner{
		Timeout:     30 * time.Second,
		LogCallback: func(line string) { got = append(got, line) },
	}
	shell, args := sleepCmd(1)
	if err := pr.RunExecutable(shell, args, nil); err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("lines without SlowNote = %v, want none", got)
	}
}

// The default heartbeat is 15s: a long phase reports within 15s
// of going quiet (the 2026-12-09 demand), not 30s. An explicit
// SlowAfter still wins; SlowNote without one uses this.
func TestDefaultSlowAfterIs15s(t *testing.T) {
	pr := &ProcessRunner{SlowNote: "Compiling Xtend sources"}
	if got := pr.slowAfter(); got != 15*time.Second {
		t.Fatalf("slowAfter() = %v, want 15s", got)
	}
	pr.SlowAfter = 200 * time.Millisecond
	if got := pr.slowAfter(); got != 200*time.Millisecond {
		t.Fatalf("slowAfter() with explicit SlowAfter = %v, want 200ms", got)
	}
	pr.SlowNote = ""
	if got := pr.slowAfter(); got != 0 {
		t.Fatalf("slowAfter() without SlowNote = %v, want 0 (off)", got)
	}
}

// The non-nil case still wraps the process error.
func TestTimeoutErrorWrapsWaitErr(t *testing.T) {
	cause := errors.New("signal: killed")
	err := timeoutError("aixfy-test", time.Second, cause)
	if !errors.Is(err, cause) {
		t.Fatalf("timeoutError did not wrap the process error: %v", err)
	}
	if want := "aixfy-test timed out after 1s: signal: killed"; err.Error() != want {
		t.Fatalf("timeoutError = %q, want %q", err.Error(), want)
	}
}

// IsTimeoutError distinguishes a deadline kill from a real
// failure: callers (the Kotlin cold compile) name the phase in
// the timeout case instead of reporting a compiler error.
func TestIsTimeoutError(t *testing.T) {
	if IsTimeoutError(nil) {
		t.Fatal("nil is not a timeout")
	}
	if IsTimeoutError(errors.New("exit status 1")) {
		t.Fatal("a plain failure is not a timeout")
	}
	if !IsTimeoutError(timeoutError("sleep", time.Second, nil)) {
		t.Fatal("timeoutError must be a timeout")
	}
	wrapped := fmt.Errorf("Kotlin compile failed: %w", timeoutError("java", time.Minute, nil))
	if !IsTimeoutError(wrapped) {
		t.Fatal("a wrapped timeoutError must still be a timeout")
	}
}

// The wiring: no RunExecutable error may ever contain a formatting
// verb, whatever the timing. A sleep that ends right at its timeout
// exercises the deadline branch from the real path.
func TestRunExecutableTimeoutNeverMalformed(t *testing.T) {
	for i := 0; i < 10; i++ {
		pr := &ProcessRunner{Timeout: 20 * time.Millisecond}
		// A command that outlives the 20 ms deadline, so the timeout
		// branch runs for real (on Windows /bin/sleep does not exist
		// and the test used to pass vacuously on a not-found error).
		shell, args := sleepCmd(1)
		err := pr.RunExecutable(shell, args, nil)
		if err != nil && strings.Contains(err.Error(), "%!w(") {
			t.Fatalf("RunExecutable timeout error malformed: %q", err.Error())
		}
	}
}

// RunOutput captures combined stdout+stderr (the probe form:
// `java -version` writes to stderr, and the parser reads the
// combined text). A failing command returns its output alongside
// the error, like CombinedOutput.
func TestRunOutputStreamsLinesLive(t *testing.T) {
	// Live streaming (UX round item 4): runCombined must forward
	// each output line to LogCallback as it arrives — not dump the
	// buffer at the end — while still returning the whole output.
	// The Gradle resolver site relies on it for visible download
	// progress. The sleep between the two lines proves liveness:
	// the first callback must fire well before the process exits.
	var mu sync.Mutex
	var got []string
	var firstAt time.Time
	pr := &ProcessRunner{LogCallback: func(line string) {
		mu.Lock()
		defer mu.Unlock()
		if len(got) == 0 {
			firstAt = time.Now()
		}
		got = append(got, line)
	}}
	shell, args := shellCmd("echo first; sleep 3; echo second", "")
	var cmd string
	if runtime.GOOS == "windows" {
		// No shell one-liner here: cmd.exe's `timeout` resolves
		// to Git for Windows' GNU timeout on the runner, which
		// rejects `/t` — the sleep must come from the compiled
		// fake executable, not a shell timeout.
		cmd = utilsFakeExeWith(t, "stdout_before=first\nsleep_ms=3000\nstdout=second\n")
		args = nil
	} else {
		cmd = shell
	}
	// Start the clock only now: on Windows the fake executable is
	// built by utilsFakeExeWith above, and a cold `go build` on the
	// runner takes ~2s — counting it would make the first line look
	// late even though it streams immediately once the process runs.
	start := time.Now()
	out, err := pr.RunOutput(cmd, args, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	if out != "first\nsecond\n" {
		t.Fatalf("RunOutput = %q, want %q", out, "first\nsecond\n")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("streamed lines = %q, want [first second] in order", got)
	}
	if firstAt.Sub(start) > 2*time.Second {
		t.Fatalf("first line streamed after %v, want it live (process runs ~3s)", firstAt.Sub(start))
	}
}

// A final line without a trailing newline must still be streamed
// and kept in the returned output — a dropped tail would lose
// e.g. Gradle's last line.
func TestRunOutputStreamsUnterminatedFinalLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("printf one-liner is Unix-only")
	}
	var got []string
	pr := &ProcessRunner{LogCallback: func(line string) { got = append(got, line) }}
	shell, args := shellCmd("printf 'first\\nsecond'", "")
	out, err := pr.RunOutput(shell, args, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	if out != "first\nsecond" {
		t.Fatalf("RunOutput = %q, want %q", out, "first\nsecond")
	}
	if len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("streamed lines = %q, want [first second]", got)
	}
}

func TestRunOutputCapturesCombined(t *testing.T) {
	pr := &ProcessRunner{}
	shell, args := shellCmd("echo out; echo err >&2", "echo out & echo err 1>&2")
	out, err := pr.RunOutput(shell, args, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	if !strings.Contains(out, "out") || !strings.Contains(out, "err") {
		t.Fatalf("RunOutput = %q, want both stdout and stderr", out)
	}
}

func TestRunOutputFailureReturnsOutputAndError(t *testing.T) {
	pr := &ProcessRunner{}
	shell, args := shellCmd("echo before-fail; exit 3", "echo before-fail & exit 3")
	out, err := pr.RunOutput(shell, args, nil)
	if err == nil {
		t.Fatal("RunOutput with exit 3 returned nil error")
	}
	if !strings.Contains(out, "before-fail") {
		t.Fatalf("RunOutput error case = %q, want the output kept", out)
	}
}

// NEW-17: a child that exits at once while a grandchild keeps the
// pipes open must not defeat the timeout. `sh -c 'sleep 6 &'`
// exits immediately; the backgrounded sleep inherits both pipes,
// so CombinedOutput's drain saw no EOF until it exited and the
// call hung ~6 s past a 1 s timeout. The hand-built drain is
// bounded by the same budget: the pipes close at the deadline
// and RunOutput returns a timeout error naming the command.
func TestRunOutputGrandchildHoldingPipeTimesOut(t *testing.T) {
	pr := &ProcessRunner{Timeout: time.Second}
	start := time.Now()
	// Same shape as the RunExecutable test above: `sleep 6 &` on
	// Unix, the shared fake executable on Windows (timeout.exe
	// cannot hold a redirected pipe).
	var cmd string
	var args []string
	wantName := shellName()
	if runtime.GOOS == "windows" {
		cmd = utilsFakeExe(t)
		wantName = filepath.Base(cmd)
	} else {
		cmd, args = shellCmd("sleep 6 &", "")
	}
	_, err := pr.RunOutput(cmd, args, nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("RunOutput with a pipe-holding grandchild returned nil error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %q, want a timeout error naming the command", err.Error())
	}
	if !strings.Contains(err.Error(), wantName) {
		t.Fatalf("error = %q, want it to name the command %q", err.Error(), wantName)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("RunOutput took %s with a 1s timeout — the pipe drain outlived the deadline", elapsed)
	}
}

// RunOutput honours Dir: the Gradle site runs in its scratch dir.
func TestRunOutputRespectsDir(t *testing.T) {
	dir := t.TempDir()
	pr := &ProcessRunner{Dir: dir}
	// pwd on Unix, cd on Windows (both print the working directory).
	shell, args := shellCmd("pwd", "cd")
	out, err := pr.RunOutput(shell, args, nil)
	if err != nil {
		t.Fatalf("RunOutput: %v", err)
	}
	got := strings.TrimSpace(out)
	if runtime.GOOS == "windows" {
		// Windows paths are case-insensitive; cmd's cd may report
		// the same directory in a different case than t.TempDir().
		if !strings.EqualFold(got, dir) {
			t.Fatalf("RunOutput cd = %q, want %q", got, dir)
		}
		return
	}
	// On macOS the temp dir lives under /var/folders/..., and
	// /var is a symlink to /private/var — the child shell
	// reports the resolved (physical) working directory, so
	// compare against the resolved dir. (On Linux the resolved
	// dir is the same path, so this is a no-op there.)
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("RunOutput pwd = %q, want %q", got, want)
	}
}

// androidTranslateArgs is a no-op off Android (the Android file
// is the one that rewrites javac calls for the JVM bridge); a
// javac-shaped call must reach the runner untouched here.
func TestAndroidTranslateArgsNoopOffAndroid(t *testing.T) {
	args := []string{"@some/javac.args"}
	got := androidTranslateArgs("aixfy-jvm-runner", args)
	if len(got) != 1 || got[0] != "@some/javac.args" {
		t.Fatalf("androidTranslateArgs = %v, want the args unchanged off Android", got)
	}
}

// TestRunExecutableWithTokenDeliversOnFD3
// (process_runner_fd3_test.go, Unix-only) covers the token
// channel; the capture twin must mint exactly one token and hand
// it to the child the same way. The child here is `true` — it
// cannot read a token — so this only proves the mint path does
// not error when the jar id is known.
func TestRunExecutableWithTokenOutputUnknownJarIDFails(t *testing.T) {
	pr := &ProcessRunner{}
	if _, err := pr.RunExecutableWithTokenOutput("/usr/bin/true", nil, nil, "no-such-jar"); err == nil {
		t.Fatal("RunExecutableWithTokenOutput with an unknown jar id returned nil error")
	}
}

// The LogCallback contract: never called concurrently, even
// though stdout and stderr drain on separate goroutines. The
// callback below keeps deliberately unsynchronised state (a
// plain slice append and counter — the exact shape of the
// Xtend/Jetifier failureTail collectors); under -race any
// concurrent invocation is a data race, and lost appends show
// up as a short count.
func TestRunExecutableSerialisesLogCallback(t *testing.T) {
	var lines []string
	count := 0
	pr := &ProcessRunner{LogCallback: func(line string) {
		lines = append(lines, line)
		count++
	}}
	cmd, args := shellCmd(
		"i=1; while [ $i -le 200 ]; do echo out$i; echo err$i >&2; i=$((i+1)); done",
		"for /L %i in (1,1,200) do (echo out%i&echo err%i 1>&2)",
	)
	if err := pr.RunExecutable(cmd, args, nil); err != nil {
		t.Fatalf("RunExecutable: %v", err)
	}
	if count != 400 || len(lines) != 400 {
		t.Fatalf("callback saw %d lines (slice %d), want 400 (200 stdout + 200 stderr)", count, len(lines))
	}
	seen := map[string]bool{}
	for _, l := range lines {
		seen[strings.TrimSpace(l)] = true
	}
	for _, want := range []string{"out1", "out200", "err1", "err200"} {
		if !seen[want] {
			t.Errorf("missing %q in collected lines", want)
		}
	}
}
