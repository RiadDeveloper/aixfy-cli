package commands

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// D8 daemon tests (T5) — mirror the Xtend daemon tests
// (xtend_daemon_test.go): the client is the generic one
// (compiler_daemon.go) instantiated with the D8 tool value, so
// these tests pin the D8 plug (env var, jars, warmup args)
// while the shared protocol/lifecycle behaviour is covered by
// both suites. fakeDaemon / hungDaemon live in
// kotlin_daemon_test.go and are shared.

func testD8DaemonClient(t *testing.T) (*d8DaemonClient, string) {
	t.Helper()
	dir := t.TempDir()
	toolsJar := filepath.Join(dir, "fake-daemon-tools.jar")
	if err := os.WriteFile(toolsJar, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	d8Jar := filepath.Join(dir, "fake-d8.jar")
	if err := os.WriteFile(d8Jar, []byte("fake d8 jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	c := newD8DaemonClient(fs, nil, nil, false, "java", 17, toolsJar, d8Jar)
	c.dirOverride = filepath.Join(dir, "daemon")
	return c, dir
}

func TestD8DaemonEnabled(t *testing.T) {
	// Default-on everywhere (desktop and Android): with no
	// config and no env, the daemon is on. Isolate the config
	// so a developer machine's `aixfy daemon disable` cannot
	// leak in.
	daemonConfigPathOverride = filepath.Join(t.TempDir(), "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	t.Setenv("AIXFY_D8_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	os.Unsetenv("AIXFY_D8_DAEMON")
	os.Unsetenv("AIXFY_NO_DAEMON")
	if !d8DaemonEnabled(false) {
		t.Error("daemon should be on by default")
	}
	t.Setenv("AIXFY_D8_DAEMON", "0")
	if d8DaemonEnabled(false) {
		t.Error("AIXFY_D8_DAEMON=0 should turn the daemon off")
	}
	t.Setenv("AIXFY_D8_DAEMON", "1")
	if !d8DaemonEnabled(false) {
		t.Error("AIXFY_D8_DAEMON=1 should force the daemon on")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if d8DaemonEnabled(false) {
		t.Error("AIXFY_NO_DAEMON=1 should win over everything")
	}
	t.Setenv("AIXFY_D8_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if d8DaemonEnabled(true) {
		t.Error("--no-daemon should force the daemon off")
	}
	// The other tools' env vars must not enable the D8 daemon:
	// one daemon per tool, each with its own env var.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	t.Setenv("AIXFY_XTEND_DAEMON", "1")
	t.Setenv("AIXFY_JAVAC_DAEMON", "1")
	if d8DaemonEnabled(false) {
		t.Error("the Kotlin/Xtend/javac opt-ins must not enable the D8 daemon")
	}
}

func TestD8DaemonFingerprintCached(t *testing.T) {
	c, dir := testD8DaemonClient(t)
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
		t.Error("corrupt cache must fall back to re-hashing the same jars")
	}
	// The second call must come from the cache: same-size
	// different bytes with the mtime restored return the cached
	// fingerprint — the documented hole (same as the
	// fingerprint/jar-scan caches): a jar whose content changes
	// with preserved size+mtime is missed.
	jar := filepath.Join(dir, "fake-d8.jar")
	st, err := os.Stat(jar)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jar, []byte("FAKE d8 jar bytes"), 0644); err != nil {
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

// The fingerprint covers BOTH jars on the daemon classpath: a
// rebuilt d8.jar restarts the daemon even when the
// daemon-tools jar is untouched, and vice versa.
func TestD8DaemonFingerprintChangesWithEitherJar(t *testing.T) {
	c, dir := testD8DaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	d8Jar2 := filepath.Join(dir, "fake-d8-2.jar")
	if err := os.WriteFile(d8Jar2, []byte("different fake d8 jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	c.extraClasspath = []string{d8Jar2}
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == fp2 {
		t.Error("fingerprint must change when the d8 jar bytes change")
	}
	toolsJar2 := filepath.Join(dir, "fake-daemon-tools-2.jar")
	if err := os.WriteFile(toolsJar2, []byte("different fake tools jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	c.jarPath = toolsJar2
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp2 == fp3 {
		t.Error("fingerprint must change when the daemon-tools jar bytes change")
	}
	c.javaMajor = 21
	fp4, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp3 == fp4 {
		t.Error("fingerprint must change when the Java major version changes")
	}
}

func TestD8DaemonCompileViaFakeDaemon(t *testing.T) {
	c, _ := testD8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	c.logLine = func(line string) { got = append(got, line) }
	ln, lines := fakeDaemon(t, "D8 dexed 4 class(es)\n", "")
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
	if len(got) != 1 || got[0] != "D8 dexed 4 class(es)" {
		t.Errorf("log lines = %v, want the daemon output fed through logLine", got)
	}
	if len(*lines) < 5 || (*lines)[0] != "COMPILE" || !strings.HasPrefix((*lines)[1], "ARGS /tmp/fake.args") || !strings.HasPrefix((*lines)[2], "TOKEN v1.") || (*lines)[3] != "VERBOSE 0" || (*lines)[4] != "END" {
		t.Errorf("request lines = %v, want COMPILE/ARGS/TOKEN/VERBOSE/END", *lines)
	}
}

func TestD8DaemonCompileErrorFallsBackToCold(t *testing.T) {
	c, _ := testD8DaemonClient(t)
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

func TestD8DaemonCompileTimeoutKillsStaleDaemonAndFallsBack(t *testing.T) {
	oldWarm := d8DaemonTool.WarmCompileTimeout
	d8DaemonTool.WarmCompileTimeout = 300 * time.Millisecond
	t.Cleanup(func() { d8DaemonTool.WarmCompileTimeout = oldWarm })

	c, _ := testD8DaemonClient(t)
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
	if !strings.Contains(timeoutErr.Error(), "D8 daemon did not answer") {
		t.Errorf("timeout error = %v, want it to name the D8 daemon", timeoutErr)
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

func TestD8DaemonStopAndStatusWhenNotRunning(t *testing.T) {
	c, _ := testD8DaemonClient(t)
	if err := c.stop(); err != nil {
		t.Errorf("stop with no daemon must be a nil no-op, got %v", err)
	}
	if _, _, _, _, err := c.status(); err == nil {
		t.Error("status with no state file must report an error (not running)")
	}
}

func TestD8DaemonStatusStaleState(t *testing.T) {
	c, _ := testD8DaemonClient(t)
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
		t.Errorf("fpKnown=%v fpMatches=%v, want both true (fingerprint matches these jars)", fpKnown, fpMatches)
	}
	if st.PID != 9999 {
		t.Errorf("PID = %d, want 9999", st.PID)
	}
}

// start() warms a running-but-cold fake daemon with one warmup
// COMPILE, records the warm marker, and a second start() is a
// no-op (no second COMPILE). The warmup dexes a real one-class
// jar the warmup builds with a cold javac — so this test needs
// a JDK on PATH and skips without one. The warmup args must be
// a D8 invocation: d8.args, --min-api, --release, --output,
// and the warmup jar.
func TestD8DaemonStartWarmsFakeDaemon(t *testing.T) {
	if _, err := exec.LookPath("javac"); err != nil {
		t.Skip("no javac on PATH — the D8 warmup cold-compiles its one-class input jar")
	}
	c, _ := testD8DaemonClient(t)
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
	started, warm, err := c.start(nil, "")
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
	if !strings.Contains(argsLine, "warmup") || !strings.HasSuffix(argsLine, "d8.args") {
		t.Errorf("warmup ARGS must point at the warmup args file, got %q", argsLine)
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.warmupDir(), "src", "Warmup.java")); err != nil {
		t.Fatalf("warmup source missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.warmupDir(), "warmup.jar")); err != nil {
		t.Fatalf("warmup jar missing (the cold javac step must have produced it): %v", err)
	}
	// The warmup args file itself must be a real D8 invocation:
	// --min-api, --release, --output, and the warmup jar.
	raw, err := os.ReadFile(filepath.Join(c.warmupDir(), "d8.args"))
	if err != nil {
		t.Fatalf("warmup args file missing: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"--min-api", "--release", "--output", "warmup.jar"} {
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
func TestD8DaemonCompileMarksWarm(t *testing.T) {
	c, _ := testD8DaemonClient(t)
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
	// start() after a served compile must NOT run the warmup
	// (which would cold-compile): the daemon is already warm.
	// (The fake daemon answers the warmup COMPILE if asked, so
	// the compile count below proves start() did not ask.)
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
func TestD8DaemonStartFailsWithNoDaemon(t *testing.T) {
	c, _ := testD8DaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz"
	_, _, err := c.start(nil, "")
	if err == nil {
		t.Fatal("start with no daemon and no JVM must fail, got nil")
	}
	if !strings.Contains(err.Error(), "cannot start the D8 daemon JVM") {
		t.Errorf("start error = %v, want the JVM spawn failure", err)
	}
}
