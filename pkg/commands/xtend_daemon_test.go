package commands

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// Xtend daemon tests (T2) — mirror the Kotlin daemon tests
// (kotlin_daemon_test.go): the client is the generic one
// (compiler_daemon.go) instantiated with the Xtend tool value,
// so these tests pin the Xtend plug (env var, jar, warmup args)
// while the shared protocol/lifecycle behaviour is covered by
// both suites. fakeDaemon / hungDaemon live in
// kotlin_daemon_test.go and are shared.

func testXtendDaemonClient(t *testing.T) (*xtendDaemonClient, string) {
	t.Helper()
	dir := t.TempDir()
	jar := filepath.Join(dir, "fake-xtend.jar")
	if err := os.WriteFile(jar, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	c := newXtendDaemonClient(fs, nil, nil, false, "java", 17, []string{jar})
	c.dirOverride = filepath.Join(dir, "daemon")
	return c, dir
}

func TestXtendDaemonEnabled(t *testing.T) {
	// Default-on everywhere (desktop and Android): with no
	// config and no env, the daemon is on. Isolate the config
	// so a developer machine's `aixfy daemon disable` cannot
	// leak in.
	daemonConfigPathOverride = filepath.Join(t.TempDir(), "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	t.Setenv("AIXFY_XTEND_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	os.Unsetenv("AIXFY_XTEND_DAEMON")
	os.Unsetenv("AIXFY_NO_DAEMON")
	if !xtendDaemonEnabled(false) {
		t.Error("daemon should be on by default")
	}
	t.Setenv("AIXFY_XTEND_DAEMON", "0")
	if xtendDaemonEnabled(false) {
		t.Error("AIXFY_XTEND_DAEMON=0 should turn the daemon off")
	}
	t.Setenv("AIXFY_XTEND_DAEMON", "1")
	if !xtendDaemonEnabled(false) {
		t.Error("AIXFY_XTEND_DAEMON=1 should force the daemon on")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if xtendDaemonEnabled(false) {
		t.Error("AIXFY_NO_DAEMON=1 should win over everything")
	}
	t.Setenv("AIXFY_XTEND_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if xtendDaemonEnabled(true) {
		t.Error("--no-daemon should force the daemon off")
	}
	// The Kotlin env var must not enable the Xtend daemon: one
	// daemon per tool, each with its own env var.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	if xtendDaemonEnabled(false) {
		t.Error("AIXFY_KOTLIN_DAEMON=1 must not enable the Xtend daemon")
	}
}

func TestXtendDaemonFingerprintCached(t *testing.T) {
	c, dir := testXtendDaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// The cache file must exist after the first hash.
	if _, err := os.Stat(c.fingerprintCacheFile()); err != nil {
		t.Fatalf("fingerprint cache file not written: %v", err)
	}
	// A corrupt cache file must fall back to re-hashing, not fail.
	if err := os.WriteFile(c.fingerprintCacheFile(), []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 != fp2 {
		t.Error("corrupt cache must fall back to re-hashing the same jar")
	}
	// The second call must come from the cache: same-size
	// different bytes with the mtime restored return the cached
	// fingerprint — the documented hole (same as the
	// fingerprint/jar-scan caches): a jar whose content changes
	// with preserved size+mtime is missed.
	jar := filepath.Join(dir, "fake-xtend.jar")
	st, err := os.Stat(jar)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jar, []byte("FAKE jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(jar, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 != fp3 {
		t.Error("fingerprint must come from the cache when size+mtime are unchanged")
	}
}

func TestXtendDaemonFingerprintChangesWithJar(t *testing.T) {
	c, dir := testXtendDaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	jar2 := filepath.Join(dir, "fake-xtend-2.jar")
	if err := os.WriteFile(jar2, []byte("different fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	c.jarPath = jar2
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == fp2 {
		t.Error("fingerprint must change when the jar bytes change")
	}
	c.javaMajor = 21
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp2 == fp3 {
		t.Error("fingerprint must change when the Java major version changes")
	}
}

func TestXtendDaemonCompileViaFakeDaemon(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	c.logLine = func(line string) { got = append(got, line) }
	ln, lines := fakeDaemon(t, "info  Compiled 1 Xtend file(s)\n", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	// Cold-if-not-warm: only a warm daemon serves.
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	served, err := c.compile("/tmp/fake.args", nil)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !served {
		t.Fatal("fake daemon should have served the compile")
	}
	if len(got) != 1 || got[0] != "info  Compiled 1 Xtend file(s)" {
		t.Errorf("log lines = %v, want the daemon output fed through logLine", got)
	}
	if len(*lines) < 5 || (*lines)[0] != "COMPILE" || !strings.HasPrefix((*lines)[1], "ARGS /tmp/fake.args") || !strings.HasPrefix((*lines)[2], "TOKEN v1.") || (*lines)[3] != "VERBOSE 0" || (*lines)[4] != "END" {
		t.Errorf("request lines = %v, want COMPILE/ARGS/TOKEN/VERBOSE/END", *lines)
	}
}

func TestXtendDaemonCompileErrorFallsBackToCold(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// The fake daemon answers ERROR to every request. compile()
	// falls back to cold (served=false) instead of failing the
	// build, and invokes the background starter so the next
	// build finds a fresh daemon.
	ln, _ := fakeDaemon(t, "", "invalid token")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	// Cold-if-not-warm: only a warm daemon serves.
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	served, err := c.compile("/tmp/fake.args", nil)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if served {
		t.Error("an ERROR reply must fall back to cold (served=false), not fail the build")
	}
}

func TestXtendDaemonCompileTimeoutKillsStaleDaemonAndFallsBack(t *testing.T) {
	oldWarm := xtendDaemonTool.WarmCompileTimeout
	xtendDaemonTool.WarmCompileTimeout = 300 * time.Millisecond
	t.Cleanup(func() { xtendDaemonTool.WarmCompileTimeout = oldWarm })

	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, requests := hungDaemon(t)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	// PID 999999 does not exist: killStaleDaemon must treat the
	// kill as best-effort and still clear the state file.
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":999999,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	// Cold-if-not-warm: only a warm daemon serves.
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	served, err := c.compile("/tmp/fake.args", nil)
	elapsed := time.Since(t0)
	if served {
		t.Error("a daemon that never answers must fall back to cold (served=false)")
	}
	var timeoutErr *daemonCompileTimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("compile err = %v, want a daemonCompileTimeoutError", err)
	}
	if !strings.Contains(timeoutErr.Error(), "Xtend daemon did not answer") {
		t.Errorf("timeout error = %v, want it to name the Xtend daemon", timeoutErr)
	}
	if elapsed > 5*time.Second {
		t.Errorf("compile took %v, want well under the old 30-minute deadline (and no retry)", elapsed)
	}
	// The request reached the daemon (so the timeout was real,
	// not a dial failure) — and exactly once.
	deadline := time.Now().Add(2 * time.Second)
	for requests.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("daemon received %d COMPILE requests, want exactly 1 (no retry of a wedged daemon)", got)
	}
	if _, err := os.Stat(c.stateFile()); !os.IsNotExist(err) {
		t.Error("the stale daemon's state file must be removed, so the next build starts a fresh daemon")
	}
}

func TestXtendDaemonStopAndStatusWhenNotRunning(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	if err := c.stop(); err != nil {
		t.Errorf("stop with no daemon must be a nil no-op, got %v", err)
	}
	if _, _, _, _, err := c.status(); err == nil {
		t.Error("status with no state file must report an error (not running)")
	}
}

func TestXtendDaemonStatusStaleState(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	// Port 1 never listens: the state is stale.
	state := fmt.Sprintf(`{"version":1,"port":1,"pid":9999,"fingerprint":%q,"startedUnix":1700000000}`, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	st, listening, fpKnown, fpMatches, err := c.status()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if listening {
		t.Error("port 1 cannot be listening")
	}
	if !fpKnown || !fpMatches {
		t.Errorf("fpKnown=%v fpMatches=%v, want both true (fingerprint matches this jar)", fpKnown, fpMatches)
	}
	if st.PID != 9999 {
		t.Errorf("PID = %d, want 9999", st.PID)
	}
}

// TestXtendDaemonStateRoundTripsNonce: the daemon writes the
// start nonce the client passed (--nonce) into daemon.json, and
// the client reads it back — spawnDaemon waits for a state file
// carrying ITS nonce, so a stale file from a crashed daemon
// (same fingerprint, dead port) is never mistaken for this
// start's readiness.
func TestXtendDaemonStateRoundTripsNonce(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":12345,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"abc123"}`, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	st, err := c.readState()
	if err != nil {
		t.Fatal(err)
	}
	if st.Nonce != "abc123" {
		t.Fatalf("readState nonce = %q, want %q", st.Nonce, "abc123")
	}
	// A state file written before nonces existed (no nonce key)
	// still reads: the nonce is empty, never an error.
	legacy := fmt.Sprintf(`{"version":1,"port":12345,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, fp)
	if err := os.WriteFile(c.stateFile(), []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	st, err = c.readState()
	if err != nil {
		t.Fatal(err)
	}
	if st.Nonce != "" {
		t.Fatalf("legacy state nonce = %q, want empty", st.Nonce)
	}
}

// start() warms a running-but-cold fake daemon with one warmup
// COMPILE, records the warm marker, and a second start() is a
// no-op (no second COMPILE). The warmup args must be an Xtend
// compile: xtendc.args, a Warmup.xtend source, --out/--tempdir
// under the warmup dir, and the runtime libraries on --cp.
func TestXtendDaemonStartWarmsFakeDaemon(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, lines := fakeDaemon(t, "", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	countCompiles := func() int {
		n := 0
		for _, l := range *lines {
			if l == "COMPILE" {
				n++
			}
		}
		return n
	}
	started, warm, err := c.start([]string{"/fake/xbase.lib.jar", "/fake/xtend.lib.jar"}, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !warm {
		t.Fatal("start must warm a running-but-cold daemon")
	}
	if countCompiles() != 1 {
		t.Fatalf("start must send exactly one warmup COMPILE, got %d", countCompiles())
	}
	argsLine := ""
	for _, l := range *lines {
		if strings.HasPrefix(l, "ARGS ") {
			argsLine = l
		}
	}
	if !strings.Contains(argsLine, "warmup") || !strings.HasSuffix(argsLine, "xtendc.args") {
		t.Errorf("warmup ARGS must point at the warmup args file, got %q", argsLine)
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.warmupDir(), "src", "Warmup.xtend")); err != nil {
		t.Fatalf("warmup source missing: %v", err)
	}
	// The warmup args file itself must be a real Xtend driver
	// invocation: runtime libs on --cp, an --out dir, a
	// --tempdir, and the warmup src dir.
	raw, err := os.ReadFile(filepath.Join(c.warmupDir(), "xtendc.args"))
	if err != nil {
		t.Fatalf("warmup args file missing: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"--cp", "/fake/xbase.lib.jar", "--out", "--tempdir", "warmup/src"} {
		if !strings.Contains(content, want) {
			t.Errorf("warmup args file %q must contain %q", content, want)
		}
	}
	started, warm, err = c.start(nil, "")
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if started || !warm {
		t.Errorf("second start = started=%v warm=%v, want started=false warm=true", started, warm)
	}
	if countCompiles() != 1 {
		t.Fatalf("second start must not send another COMPILE, got %d total", countCompiles())
	}
}

// A real build compile marks the daemon warm, so a later
// start() finds it warm without a warmup COMPILE.
func TestXtendDaemonCompileMarksWarm(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, lines := fakeDaemon(t, "", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	// Cold-if-not-warm: only a warm daemon serves.
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	served, err := c.compile("/tmp/fake.args", nil)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !served {
		t.Fatal("fake daemon should have served the compile")
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after a served compile: %v", err)
	}
	started, warm, err := c.start(nil, "")
	if err != nil {
		t.Fatalf("start after a served compile: %v", err)
	}
	if started || !warm {
		t.Errorf("start after a served compile = started=%v warm=%v, want started=false warm=true", started, warm)
	}
	compiles := 0
	for _, l := range *lines {
		if l == "COMPILE" {
			compiles++
		}
	}
	if compiles != 1 {
		t.Fatalf("start must not send a warmup COMPILE after a served compile, got %d total", compiles)
	}
}

// start() with no daemon running and no JVM to spawn fails
// fast instead of hanging on the 60s start timeout.
func TestXtendDaemonStartFailsWithNoDaemon(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz"
	_, _, err := c.start(nil, "")
	if err == nil {
		t.Fatal("start with no daemon and no JVM must fail, got nil")
	}
	if !strings.Contains(err.Error(), "cannot start the Xtend daemon JVM") {
		t.Errorf("start error = %v, want the JVM spawn failure", err)
	}
}
