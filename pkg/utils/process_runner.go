package utils

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aixfy/pkg/jarsecurity"
)

// ProcessRunner handles executing external commands and forwarding stdout/stderr to a callback.
type ProcessRunner struct {
	// LogCallback receives the child's output lines (and the
	// SlowNote heartbeat). It is never called concurrently:
	// stdout and stderr drain on separate goroutines and the
	// heartbeat speaks from a third, so every invocation goes
	// through emit, which serialises them. A callback may
	// therefore keep plain state — append to a slice, fold
	// lines with flags — without its own locking, and lines
	// from the two streams can never interleave mid-callback.
	LogCallback func(string)
	// Timeout caps a single command. When unset, a generous default
	// (30 minutes) applies: a hung subprocess must fail the build,
	// not hang it forever. Set it lower only for commands known to be
	// quick; javac, R8 and the resolvers can legitimately take minutes.
	Timeout time.Duration
	// Dir, when set, is the child's working directory (cmd.Dir).
	// Unset means the parent's directory. Only the Gradle resolver
	// site needs a working directory (its generated build script
	// lives in a scratch dir); every other caller leaves it empty.
	Dir string
	// Argv0, when set, replaces the child's argv[0]. The bundled
	// on-device native tools ship as APK native libraries
	// (libaixfy_clang.so and friends — Android only execs from
	// nativeLibraryDir), but clang/lld/llvm-strip pick their
	// driver mode from argv[0]: a renamed lld refuses to guess
	// its flavor, and clang++ vs clang decides the language.
	// Callers that exec a renamed tool set the name it expects
	// ("clang++", "ld.lld", "llvm-strip"); everyone else leaves
	// it empty and argv[0] stays the executable path.
	Argv0 string
	// ExtraFiles, when set, are inherited by the child process
	// (ExtraFiles[0] becomes FD 3 there, and so on). Callers that
	// set this own the files: close the parent's copies after
	// Start — RunExecutableWithToken does this for the token pipe
	// via its cleanup. Plain RunExecutable callers pass nil, and
	// their behaviour is unchanged. The token methods refuse a
	// non-empty ExtraFiles outright (C1-L3): the token pipe must
	// be FD 3, and extra files would shift it.
	ExtraFiles []*os.File
	// SlowNote, when set, turns on the "still working" heartbeat
	// for this command: if it runs longer than SlowAfter (default
	// 15s) without producing output, a line naming the step and the
	// elapsed time goes to LogCallback, repeating every SlowAfter
	// until the command exits. The build's long JVM phases
	// (Xtend/kotlinc, javac, R8/ProGuard, D8) print nothing while
	// they work, so on a phone — where each takes minutes — the
	// terminal sits on a static line and reads as stuck; the
	// heartbeat only says the step is still running, never a fake
	// percent-complete. Unset (empty) disables it, so probes and
	// short commands stay byte-identical, and a nil LogCallback
	// never gets a line.
	SlowNote string
	// SlowAfter is the heartbeat interval for a SlowNote command;
	// 0 means the 30s default.
	SlowAfter time.Duration
	// lastOutputNano is when the child last produced a line:
	// the heartbeat only speaks after a full SlowAfter with no
	// child line and no other output anywhere (the shared
	// activity clock in activity.go — a download progress line
	// or a log line from a parallel phase counts too), so a
	// chatty child never gets a "still working" line stapled
	// onto its own output.
	lastOutputNano atomic.Int64
	// cbMu serialises LogCallback invocations (see the field
	// doc): the two stream drains and the heartbeat must never
	// be inside the callback at once.
	cbMu sync.Mutex
}

// emit delivers one line to LogCallback, serialised against
// every other line this runner delivers. A nil callback is a
// no-op, so call sites need no nil check of their own beyond
// the heartbeat gate (which also decides registration).
func (pr *ProcessRunner) emit(line string) {
	if pr.LogCallback == nil {
		return
	}
	pr.cbMu.Lock()
	defer pr.cbMu.Unlock()
	pr.LogCallback(line)
}

// noteChildOutput stamps the child's last-line time and the
// shared output clock: the child is alive and talking.
func (pr *ProcessRunner) noteChildOutput() {
	pr.lastOutputNano.Store(time.Now().UnixNano())
	MarkOutputActivity()
}

func (pr *ProcessRunner) lastChildOutput() time.Time {
	n := pr.lastOutputNano.Load()
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

// defaultSlowAfter is the heartbeat interval when SlowAfter is
// unset: short enough that a build never looks stuck (the user's
// 2026-12-09 complaint was minutes of silence after the Gradle
// sync with no status line) — a long phase reports within 15s of
// going quiet and repeats every 15s — and long enough that no
// ordinary phase spams: a chatty phase never fires it at all.
const defaultSlowAfter = 15 * time.Second

// slowAfter is the heartbeat interval for this runner: 0 when
// the heartbeat is off (no SlowNote, or a nil LogCallback is
// checked by the caller).
func (pr *ProcessRunner) slowAfter() time.Duration {
	if pr.SlowNote == "" {
		return 0
	}
	if pr.SlowAfter <= 0 {
		return defaultSlowAfter
	}
	return pr.SlowAfter
}

// slowMessage is one heartbeat line: the step name plus the
// elapsed time, rounded to whole seconds.
func (pr *ProcessRunner) slowMessage(exe string, elapsed time.Duration) string {
	what := pr.SlowNote
	if what == "" {
		what = "running " + filepath.Base(exe)
	}
	return fmt.Sprintf("Still working: %s (%s elapsed)", what, elapsed.Round(time.Second))
}

// waitWithHeartbeat waits for the drain goroutines (drained) or
// the context deadline, logging a "still working" line through
// LogCallback every slowAfter while a SlowNote command runs long
// and silent. It reports whether the drain finished (true) or
// the deadline fired first (false); the caller still owns
// closing the pipes and reaping the child on the false path,
// exactly as before.
func (pr *ProcessRunner) waitWithHeartbeat(drained chan struct{}, ctx context.Context, exe string, start time.Time) bool {
	after := pr.slowAfter()
	if after <= 0 || pr.LogCallback == nil {
		select {
		case <-drained:
			return true
		case <-ctx.Done():
			return false
		}
	}
	// This heartbeat is the single owner while it runs: the
	// logger's task heartbeat stands down (activity.go), so
	// the wait gets one "Still working" line naming this step,
	// not two competing ones. Poll more often than the
	// interval and speak only after a full interval of silence
	// from every output path — the heartbeat line itself goes
	// through LogCallback into the logger, which stamps the
	// shared clock, so an exactly-interval ticker would compare
	// against its own last beat on a razor's edge and randomly
	// skip beats.
	unregister := registerChildHeartbeat()
	defer unregister()
	poll := after / 4
	if poll > time.Second {
		poll = time.Second
	}
	if poll < 10*time.Millisecond {
		poll = 10 * time.Millisecond
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lastBeat := start
	for {
		select {
		case <-drained:
			return true
		case <-ctx.Done():
			return false
		case tick := <-ticker.C:
			if heartbeatDue(tick, start, pr.lastChildOutput(), LastOutputActivity(), lastBeat, after) {
				lastBeat = tick
				pr.emit(pr.slowMessage(exe, tick.Sub(start)))
			}
		}
	}
}

// defaultProcessTimeout is the cap applied when Timeout is unset.
const defaultProcessTimeout = 30 * time.Minute

// NEW-9: every child JVM runs UTF-8, whatever the user's locale
// is. The JVM derives its default charset from the locale (JDK 17
// and older; JDK 18+ defaults to UTF-8 anyway), and under a POSIX
// locale it is US-ASCII — javac then reads its @argfile, and
// kotlinc/R8/ProGuard theirs, in ASCII, so a UTF-8 non-ASCII
// source path (e.g. Café.java) fails with MalformedInputException
// while the same build succeeds under LC_ALL=C.UTF-8. The fix
// lives here, in the one place every JVM spawn funnels through,
// so no call site can forget it: a -Dfile.encoding=UTF-8 launcher
// flag on the argv (which also covers Windows, where locale
// variables mean nothing to the JVM) plus a UTF-8 locale in the
// child environment (which covers argfiles and drivers that read
// their own @files with the default charset). Both are no-ops
// when already in place, and both are skipped for non-JVM
// children (aidl, cmake, git, …) and on Android, where java/javac
// resolve to the jvm-runner binary — never java/javac — so the
// basename gate below is false there: the bridge takes
// java-launcher argv and a -J flag would reach javac's main as an
// unknown option, and Android's default charset is UTF-8 anyway.

// jvmExeBase is filepath.Base for JVM launcher paths on any OS:
// filepath.Base only splits on the host separator, so a Windows
// path (C:\jdk-17\bin\java.exe) needs the backslash split too.
func jvmExeBase(exe string) string {
	base := exe
	if i := strings.LastIndexAny(base, "/\\"); i >= 0 {
		base = base[i+1:]
	}
	return strings.TrimSuffix(base, ".exe")
}

// isJVMExe reports whether exe is a JVM launcher — java or javac,
// with or without a Windows .exe suffix — matched by basename:
// callers pass absolute JDK paths, bare names, or the tool's own
// javaExe()/javacExe() values, and all of those end in the
// launcher name.
func isJVMExe(exe string) bool {
	base := jvmExeBase(exe)
	return base == "java" || base == "javac"
}

// jvmUTF8Args prepends the launcher flag that pins a child JVM's
// default charset to UTF-8: -Dfile.encoding=UTF-8 for `java`,
// -J-Dfile.encoding=UTF-8 for javac (the -J form is how a launcher
// flag reaches javac's JVM). JVM options must precede the main
// class, and every `java` argv this tool builds starts with a dash
// flag (-cp, -jar, -D…, --add-opens, -version), so prepending is
// always in the right position. A flag already present is never
// duplicated, and a leading --javac marker (the Android bridge's
// javac shape) keeps first position — a -J flag after it would be
// handed to javac's main, which rejects it as unknown.
func jvmUTF8Args(exe string, args []string) []string {
	if !isJVMExe(exe) {
		return args
	}
	base := jvmExeBase(exe)
	if base == "javac" {
		if len(args) > 0 && args[0] == "--javac" {
			return args
		}
		for _, a := range args {
			if strings.HasPrefix(a, "-J-Dfile.encoding=") {
				return args
			}
		}
		return append([]string{"-J-Dfile.encoding=UTF-8"}, args...)
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-Dfile.encoding=") {
			return args
		}
	}
	return append([]string{"-Dfile.encoding=UTF-8"}, args...)
}

// jvmUTF8Env appends LC_ALL=C.UTF-8 to a child JVM's environment
// when the locale it would inherit is not UTF-8 already. LC_ALL
// wins over LANG/LC_*, and Go's exec keeps the last value for a
// duplicated key, so appending overrides an inherited POSIX
// locale. A locale that already names UTF-8 is left alone:
// forcing C.UTF-8 over e.g. en_US.UTF-8 would only change message
// language, not charset. Precedence is LC_ALL, then LC_CTYPE,
// then LANG; an empty value counts as unset.
func jvmUTF8Env(exe string, env []string) []string {
	if !isJVMExe(exe) {
		return env
	}
	locale := ""
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v, ok := lastEnvValue(env, key); ok && v != "" {
			locale = v
			break
		}
	}
	if isUTF8Locale(locale) {
		return env
	}
	return append(env, "LC_ALL=C.UTF-8")
}

// lastEnvValue returns the value for key in env, taking the last
// occurrence — the one Go's exec actually uses when a key is
// duplicated.
func lastEnvValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], prefix) {
			return env[i][len(prefix):], true
		}
	}
	return "", false
}

// isUTF8Locale reports whether a locale name selects UTF-8
// (utf-8 or utf8, any case). An empty locale — unset, or the
// bare "C"/"POSIX" default the JVM falls back to — is not UTF-8.
func isUTF8Locale(locale string) bool {
	upper := strings.ToUpper(locale)
	return strings.Contains(upper, "UTF-8") || strings.Contains(upper, "UTF8")
}

// RunExecutable starts the specified executable with arguments and extra environment variables.
func (pr *ProcessRunner) RunExecutable(exe string, args []string, extraEnv []string) error {
	return pr.runExecutable(exe, args, extraEnv, pr.ExtraFiles, nil)
}

// RunExecutableWithToken is RunExecutable for a child JVM that
// loads one of the tool's own jars (docs/jar-security.md §2): it
// mints a fresh one-time token for jarID, hands it to the child
// over FD 3 (Linux) or the AIXFY_TOKEN environment variable
// (Windows/macOS), and closes the parent's copy of the pipe after
// the child has started. A minting failure fails before anything
// is spawned. Callers that do not pass a token keep the old
// behaviour exactly — RunExecutable never mints one.
func (pr *ProcessRunner) RunExecutableWithToken(exe string, args []string, extraEnv []string, jarID string) error {
	// C1-L3: Go assigns child FDs from ExtraFiles starting at 3,
	// in order — so with a non-empty pr.ExtraFiles the token pipe
	// would land on FD 3+len(pr.ExtraFiles) while the jar is told
	// to read FD 3, and the build would fail with a confusing
	// token-gate error (or read the wrong file as a token). Fail
	// loudly here instead of handing the child a misaligned FD.
	if len(pr.ExtraFiles) > 0 {
		return fmt.Errorf("cannot run %s with a token: ProcessRunner.ExtraFiles is set (%d file(s)) — the token pipe must be FD 3, but extra files shift it to FD %d", exe, len(pr.ExtraFiles), 3+len(pr.ExtraFiles))
	}
	token, err := jarsecurity.MintToken(jarID)
	if err != nil {
		return err
	}
	extraFiles, tokenEnv, cleanup, err := jarsecurity.TokenChildSetup(token)
	if err != nil {
		return err
	}
	env := append(append([]string(nil), extraEnv...), tokenEnv...)
	files := append(append([]*os.File(nil), pr.ExtraFiles...), extraFiles...)
	// cleanup runs after Start (the child holds its own dup of
	// the read end by then) and on a Start failure; it must not
	// run before Start, or the child inherits a closed fd.
	return pr.runExecutable(exe, args, env, files, cleanup)
}

func (pr *ProcessRunner) runExecutable(exe string, args []string, extraEnv []string, extraFiles []*os.File, afterStart func()) error {
	timeout := pr.Timeout
	if timeout <= 0 {
		timeout = defaultProcessTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// On Android the JVM bridge needs the explicit --javac marker
	// for javac invocations (see process_runner_android.go); off
	// Android this is a no-op.
	args = androidTranslateArgs(exe, args)
	// NEW-9: a child JVM always runs UTF-8, whatever the locale.
	args = jvmUTF8Args(exe, args)
	// A bad inherited TMPDIR (the nonexistent Termux path on the
	// phone) is never passed through, and a child JVM that cannot
	// trust the env chain gets an explicit tmpdir pin (tmpdir.go).
	env, tmpDir, tmpReplaced := sanitizeTmpEnv(append(os.Environ(), extraEnv...))
	args = jvmTmpdirArgs(exe, args, env, tmpDir, tmpReplaced)
	// App-env JVMs get the shipped SSL trust store pinned:
	// the bundled JDK's cacerts was a dangling Termux symlink
	// and every HTTPS fetch died trustAnchors-empty (truststore.go).
	args = jvmTrustStoreArgs(exe, args, env)
	cmd := exec.CommandContext(ctx, exe, args...)
	if pr.Argv0 != "" {
		cmd.Args[0] = pr.Argv0
	}
	if pr.Dir != "" {
		cmd.Dir = pr.Dir
	}

	// Configure environment variables
	cmd.Env = jvmUTF8Env(exe, env)
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}

	// Pipe output
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		if afterStart != nil {
			afterStart()
		}
		return err
	}
	if afterStart != nil {
		afterStart()
	}
	start := time.Now()

	// Read output concurrently, and drain the readers BEFORE
	// cmd.Wait(). Go's Wait closes the parent's pipe ends when it
	// sees the child exit, so calling Wait first races the readers
	// and loses the tail of the output (the last lines — often the
	// actual error). The readers reach EOF when the child exits
	// (its pipe write ends close), so waiting for them first does
	// not deadlock; only then is the child reaped with Wait.
	//
	// D-P2-5: that wait is bounded by the same timeout budget. A
	// grandchild that inherits the pipe keeps it open after the
	// child itself exits (or is killed at the deadline), so an
	// unbounded wg.Wait() would hang past the timeout — the
	// deadline killed the child but nobody reaped the drain. When
	// the deadline fires first, close the pipes to unblock the
	// scanners (streamOutput treats a closed pipe as benign) and
	// then reap the child below; the timeout error names the
	// command.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		pr.streamOutput(stdoutPipe)
	}()
	go func() {
		defer wg.Done()
		pr.streamOutput(stderrPipe)
	}()

	drained := make(chan struct{})
	go func() {
		wg.Wait()
		close(drained)
	}()
	if !pr.waitWithHeartbeat(drained, ctx, exe, start) {
		_ = stdoutPipe.Close()
		_ = stderrPipe.Close()
		<-drained
	}
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return timeoutError(exe, timeout, waitErr)
	}
	return waitErr
}

// TimeoutError reports that a child process hit its ProcessRunner
// deadline: the command was killed at Timeout, so the error names
// the command and the budget instead of a bare exit failure. A
// typed error (not a plain fmt.Errorf) so callers can tell a
// timeout from a real failure — e.g. the Kotlin cold compile,
// whose timeout must say loudly that the Kotlin phase itself
// tripped its budget instead of looking like a compiler error.
type TimeoutError struct {
	Exe     string
	Timeout time.Duration
	Cause   error
}

func (e *TimeoutError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s timed out after %s: %v", e.Exe, e.Timeout, e.Cause)
	}
	return fmt.Sprintf("%s timed out after %s", e.Exe, e.Timeout)
}

func (e *TimeoutError) Unwrap() error { return e.Cause }

// IsTimeoutError reports whether err is (or wraps) a ProcessRunner
// deadline: the child was killed for exceeding its budget.
func IsTimeoutError(err error) bool {
	var te *TimeoutError
	return errors.As(err, &te)
}

// timeoutError builds the error for a command that hit its deadline.
// waitErr is the process's own exit error, which is nil when the
// process exited on its own right at the deadline — %w with a nil
// error prints "%!w(<nil>)", so it is only wrapped when non-nil.
func timeoutError(exe string, timeout time.Duration, waitErr error) error {
	return &TimeoutError{Exe: exe, Timeout: timeout, Cause: waitErr}
}

// RunOutput runs exe and returns its combined stdout+stderr output.
// It is the capture form of RunExecutable, for the small probes
// (`java -version`, `R8 --version`) that need to parse a child's
// output instead of streaming it to the log. The timeout, working
// directory and Android JVM-bridge translation apply exactly as in
// runExecutable; no token is minted (probes never load an own jar).
func (pr *ProcessRunner) RunOutput(exe string, args []string, extraEnv []string) (string, error) {
	return pr.runCombined(exe, args, extraEnv, nil, nil)
}

// RunExecutableWithTokenOutput is RunOutput for a child JVM that
// loads one of the tool's own jars: it mints the one-time token
// first (same rules as RunExecutableWithToken) and returns the
// child's combined output. The Gradle resolver site is the only
// caller — it needs CombinedOutput plus a working directory.
func (pr *ProcessRunner) RunExecutableWithTokenOutput(exe string, args []string, extraEnv []string, jarID string) (string, error) {
	// C1-L3: same FD-3 rule as RunExecutableWithToken — see there.
	if len(pr.ExtraFiles) > 0 {
		return "", fmt.Errorf("cannot run %s with a token: ProcessRunner.ExtraFiles is set (%d file(s)) — the token pipe must be FD 3, but extra files shift it to FD %d", exe, len(pr.ExtraFiles), 3+len(pr.ExtraFiles))
	}
	token, err := jarsecurity.MintToken(jarID)
	if err != nil {
		return "", err
	}
	extraFiles, tokenEnv, cleanup, err := jarsecurity.TokenChildSetup(token)
	if err != nil {
		return "", err
	}
	env := append(append([]string(nil), extraEnv...), tokenEnv...)
	files := append(append([]*os.File(nil), pr.ExtraFiles...), extraFiles...)
	return pr.runCombined(exe, args, env, files, cleanup)
}

// runCombined is the CombinedOutput twin of runExecutable: same
// timeout, env, ExtraFiles and Dir handling, but the child's
// stdout+stderr are captured into one string instead of only being
// streamed line-by-line to LogCallback. When LogCallback is set the
// lines are ALSO forwarded live as they arrive (captureOutput) —
// the Gradle resolver site relies on that for visible progress —
// while the returned string still holds the whole output for the
// failure path.
//
// NEW-17: this used to be one call to cmd.CombinedOutput(), whose
// drain is unbounded — the same shape D-P2-5 fixed in
// runExecutable. CombinedOutput drains the pipes in goroutines
// and Wait does not return until that drain finishes, so a
// grandchild holding a pipe open keeps the call blocked past the
// context deadline (the deadline kills the child, but nobody
// reaps the drain). The capture is therefore built by hand
// below: one pipe for both streams (so stdout+stderr interleave
// exactly as CombinedOutput produced them), a single drain
// goroutine into a buffer, bounded by the same timeout budget;
// on expiry the read end is closed to unblock the drain and the
// child is reaped below, returning a timeout error naming the
// command.
func (pr *ProcessRunner) runCombined(exe string, args []string, extraEnv []string, extraFiles []*os.File, afterStart func()) (string, error) {
	timeout := pr.Timeout
	if timeout <= 0 {
		timeout = defaultProcessTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	args = androidTranslateArgs(exe, args)
	// NEW-9: a child JVM always runs UTF-8, whatever the locale.
	args = jvmUTF8Args(exe, args)
	env, tmpDir, tmpReplaced := sanitizeTmpEnv(append(os.Environ(), extraEnv...))
	args = jvmTmpdirArgs(exe, args, env, tmpDir, tmpReplaced)
	// App-env JVMs get the shipped SSL trust store pinned:
	// the bundled JDK's cacerts was a dangling Termux symlink
	// and every HTTPS fetch died trustAnchors-empty (truststore.go).
	args = jvmTrustStoreArgs(exe, args, env)
	cmd := exec.CommandContext(ctx, exe, args...)
	if pr.Argv0 != "" {
		cmd.Args[0] = pr.Argv0
	}
	if pr.Dir != "" {
		cmd.Dir = pr.Dir
	}
	cmd.Env = jvmUTF8Env(exe, env)
	if len(extraFiles) > 0 {
		cmd.ExtraFiles = extraFiles
	}
	// Both streams share one pipe, so their bytes interleave in
	// write order — the same combined output CombinedOutput
	// returned. When Stdout/Stderr are plain files (not
	// StdoutPipe), exec spawns no copy goroutines of its own,
	// so Wait below only waits for the process itself; the
	// drain here is ours to bound.
	pipeR, pipeW, err := os.Pipe()
	if err != nil {
		return "", err
	}
	cmd.Stdout = pipeW
	cmd.Stderr = pipeW
	if err := cmd.Start(); err != nil {
		_ = pipeR.Close()
		_ = pipeW.Close()
		if afterStart != nil {
			afterStart()
		}
		return "", err
	}
	if afterStart != nil {
		afterStart()
	}
	start := time.Now()
	// The child holds its own dup of the write end now; close
	// the parent's copy so the drain sees EOF when the child —
	// and any grandchild it spawned — has closed the pipe.
	_ = pipeW.Close()
	var buf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pr.captureOutput(pipeR, &buf)
	}()
	drained := make(chan struct{})
	go func() {
		wg.Wait()
		close(drained)
	}()
	if !pr.waitWithHeartbeat(drained, ctx, exe, start) {
		_ = pipeR.Close()
		<-drained
	}
	waitErr := cmd.Wait()
	if ctx.Err() == context.DeadlineExceeded {
		return buf.String(), timeoutError(exe, timeout, waitErr)
	}
	return buf.String(), waitErr
}

// captureOutput drains r into buf, forwarding each complete line to
// LogCallback as it arrives when one is set — the same live stream
// runExecutable gives its children, but with the full output still
// captured for the caller. The Gradle resolver site needs both: live
// progress while it runs, and the whole log when it fails (the error
// still carries it). With no callback the drain is a plain copy and
// the returned string is byte-identical to before, so the small
// probes (java -version, R8 --version) that never set a callback are
// unaffected. A final line without a trailing newline is forwarded
// too, like the scanner in streamOutput delivers it.
func (pr *ProcessRunner) captureOutput(r io.Reader, buf *bytes.Buffer) {
	if pr.LogCallback == nil {
		_, _ = io.Copy(buf, r)
		return
	}
	reader := bufio.NewReader(r)
	for {
		chunk, err := reader.ReadString('\n')
		if len(chunk) > 0 {
			buf.WriteString(chunk)
			pr.noteChildOutput()
			pr.emit(strings.TrimRight(chunk, "\r\n"))
		}
		if err != nil {
			return
		}
	}
}

func (pr *ProcessRunner) streamOutput(r io.Reader) {
	scanner := bufio.NewScanner(r)
	// Compiler output lines can be very long (e.g. a full javac command);
	// the default 64 KB scanner limit would truncate them and log a stream
	// error instead. Allow lines up to 10 MB.
	scanner.Buffer(make([]byte, 1024*1024), 10*1024*1024)
	for scanner.Scan() {
		pr.noteChildOutput()
		if pr.LogCallback != nil {
			pr.emit(scanner.Text())
		}
	}
	err := scanner.Err()
	if err == nil {
		return
	}
	// A line longer than the cap stops the scanner — but the child may
	// still be writing. Drain the rest so it never blocks on a full
	// pipe (which would deadlock cmd.Wait), and say so once instead
	// of losing the tail silently.
	if errors.Is(err, bufio.ErrTooLong) {
		_, _ = io.Copy(io.Discard, r)
		if pr.LogCallback != nil {
			pr.emit("Warning: an output line exceeded the 10 MB limit and was truncated.")
		}
		return
	}
	// A pipe closed by the child exiting (or by the timeout killing
	// it) is benign, not an error worth logging as one: it used to
	// print "Error reading stream: read |0: file already closed" in
	// otherwise successful builds.
	if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
		return
	}
	if pr.LogCallback != nil {
		pr.emit("Error reading stream: " + err.Error())
	}
}
