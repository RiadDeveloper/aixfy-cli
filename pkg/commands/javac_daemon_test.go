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

// Javac daemon tests (T4) — mirror the Xtend daemon tests
// (xtend_daemon_test.go): the client is the generic one
// (compiler_daemon.go) instantiated with the javac tool value,
// so these tests pin the javac plug (env var, jar, spawn env,
// warmup args) while the shared protocol/lifecycle behaviour is
// covered by both suites. fakeDaemon / hungDaemon live in
// kotlin_daemon_test.go and are shared.

func testJavacDaemonClient(t *testing.T) (*javacDaemonClient, string) {
	t.Helper()
	dir := t.TempDir()
	jar := filepath.Join(dir, "fake-daemon-tools.jar")
	if err := os.WriteFile(jar, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"AIXFY_PROJECT_ROOT=" + dir, "AIXFY_HOME=" + dir, "AIXFY_DEPENDENCY_CLASSPATH=/fake/cp.jar"}
	c := newJavacDaemonClient(fs, nil, nil, false, "java", 17, jar, env, javacDaemonEnvHash(env))
	c.dirOverride = filepath.Join(dir, "daemon")
	return c, dir
}

func TestJavacDaemonEnabled(t *testing.T) {
	// Default-on everywhere (desktop and Android): with no
	// config and no env, the daemon is on. Isolate the config
	// so a developer machine's `aixfy daemon disable` cannot
	// leak in.
	daemonConfigPathOverride = filepath.Join(t.TempDir(), "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	t.Setenv("AIXFY_JAVAC_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	os.Unsetenv("AIXFY_JAVAC_DAEMON")
	os.Unsetenv("AIXFY_NO_DAEMON")
	if !javacDaemonEnabled(false) {
		t.Error("daemon should be on by default")
	}
	t.Setenv("AIXFY_JAVAC_DAEMON", "0")
	if javacDaemonEnabled(false) {
		t.Error("AIXFY_JAVAC_DAEMON=0 should turn the daemon off")
	}
	t.Setenv("AIXFY_JAVAC_DAEMON", "1")
	if !javacDaemonEnabled(false) {
		t.Error("AIXFY_JAVAC_DAEMON=1 should force the daemon on")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if javacDaemonEnabled(false) {
		t.Error("AIXFY_NO_DAEMON=1 should win over everything")
	}
	t.Setenv("AIXFY_JAVAC_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if javacDaemonEnabled(true) {
		t.Error("--no-daemon should force the daemon off")
	}
	// The other tools' opt-ins must not enable the javac daemon:
	// one daemon per tool, each with its own env var.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	t.Setenv("AIXFY_XTEND_DAEMON", "1")
	t.Setenv("AIXFY_D8_DAEMON", "1")
	if javacDaemonEnabled(false) {
		t.Error("the Kotlin/Xtend/D8 opt-ins must not enable the javac daemon")
	}
}

func TestJavacDaemonFingerprintCached(t *testing.T) {
	c, dir := testJavacDaemonClient(t)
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
	jar := filepath.Join(dir, "fake-daemon-tools.jar")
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

func TestJavacDaemonFingerprintChangesWithJar(t *testing.T) {
	c, dir := testJavacDaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	jar2 := filepath.Join(dir, "fake-daemon-tools-2.jar")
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

// The fingerprint must change when the spawn env changes (a
// different project, or different dependencies), and stay put
// when the env is identical — otherwise a daemon spawned for
// project A would serve project B with A's processor env.
func TestJavacDaemonFingerprintChangesWithEnv(t *testing.T) {
	c, dir := testJavacDaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	env2 := []string{"AIXFY_PROJECT_ROOT=/other/project", "AIXFY_HOME=/other", "AIXFY_DEPENDENCY_CLASSPATH=/fake/cp.jar"}
	c.fingerprintExtra = javacDaemonEnvHash(env2)
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 == fp2 {
		t.Error("fingerprint must change when the spawn env changes")
	}
	// The same env again (same list, same order) is the same
	// fingerprint — a rebuild of the same project must not
	// restart the daemon.
	c.fingerprintExtra = javacDaemonEnvHash([]string{"AIXFY_PROJECT_ROOT=" + dir, "AIXFY_HOME=" + dir, "AIXFY_DEPENDENCY_CLASSPATH=/fake/cp.jar"})
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp1 != fp3 {
		t.Error("fingerprint must be stable for the same spawn env")
	}
}

// A javac client with no spawn-env hash cannot fingerprint:
// status must report the fingerprint as unknown, never claim
// a mismatch against a daemon spawned with a real env.
func TestJavacDaemonFingerprintRequiresEnv(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
	c.fingerprintExtra = ""
	if _, err := c.fingerprint(); err == nil {
		t.Error("fingerprint without a spawn-env hash must fail")
	}
}

// The env hash is deterministic and order-sensitive: the same
// list hashes the same, any change (value or order) hashes
// differently.
func TestJavacDaemonEnvHash(t *testing.T) {
	env := []string{"A=a", "B=b"}
	if got := javacDaemonEnvHash(env); got != javacDaemonEnvHash(env) {
		t.Error("env hash must be deterministic")
	}
	if javacDaemonEnvHash(env) == javacDaemonEnvHash([]string{"A=a", "B=c"}) {
		t.Error("env hash must change when a value changes")
	}
	if javacDaemonEnvHash(env) == javacDaemonEnvHash([]string{"B=b", "A=a"}) {
		t.Error("env hash must change when the order changes")
	}
	if len(javacDaemonEnvHash(env)) != 64 {
		t.Errorf("env hash = %q, want 64 hex chars (SHA-256)", javacDaemonEnvHash(env))
	}
}

// The daemon env is the cold passes' env: the processor env
// plus the dependency classpath, so an in-daemon processor
// pass reads the same values a cold one would.
func TestJavacDaemonEnv(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)
	env := javacDaemonEnv(bc, []string{"/fake/dep.jar", "/fake/cp2.jar"})
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"AIXFY_PROJECT_ROOT=" + dir,
		"AIXFY_HOME=",
		"AIXFY_DEPENDENCY_CLASSPATH=/fake/dep.jar:/fake/cp2.jar",
		"AIXFY_VERSION=",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("daemon env %q must contain %q", joined, want)
		}
	}
}

func TestJavacDaemonCompileViaFakeDaemon(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	c.logLine = func(line string) { got = append(got, line) }
	ln, lines := fakeDaemon(t, "javac compiled 1 file(s)\n", "")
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
	if len(got) != 1 || got[0] != "javac compiled 1 file(s)" {
		t.Errorf("log lines = %v, want the daemon output fed through logLine", got)
	}
	if len(*lines) < 5 || (*lines)[0] != "COMPILE" || !strings.HasPrefix((*lines)[1], "ARGS /tmp/fake.args") || !strings.HasPrefix((*lines)[2], "TOKEN v1.") || (*lines)[3] != "VERBOSE 0" || (*lines)[4] != "END" {
		t.Errorf("request lines = %v, want COMPILE/ARGS/TOKEN/VERBOSE/END", *lines)
	}
}

func TestJavacDaemonCompileErrorFallsBackToCold(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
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

func TestJavacDaemonCompileTimeoutKillsStaleDaemonAndFallsBack(t *testing.T) {
	oldWarm := javacDaemonTool.WarmCompileTimeout
	javacDaemonTool.WarmCompileTimeout = 300 * time.Millisecond
	t.Cleanup(func() { javacDaemonTool.WarmCompileTimeout = oldWarm })

	c, _ := testJavacDaemonClient(t)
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
	if !strings.Contains(timeoutErr.Error(), "javac daemon did not answer") {
		t.Errorf("timeout error = %v, want it to name the javac daemon", timeoutErr)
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

func TestJavacDaemonStopAndStatusWhenNotRunning(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
	if err := c.stop(); err != nil {
		t.Errorf("stop with no daemon must be a nil no-op, got %v", err)
	}
	if _, _, _, _, err := c.status(); err == nil {
		t.Error("status with no state file must report an error (not running)")
	}
}

func TestJavacDaemonStatusStaleState(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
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
		t.Errorf("fpKnown=%v fpMatches=%v, want both true (fingerprint matches this jar + env)", fpKnown, fpMatches)
	}
	if st.PID != 9999 {
		t.Errorf("PID = %d, want 9999", st.PID)
	}
}

// TestJavacDaemonStateRoundTripsNonce: the daemon writes the
// start nonce the client passed (--nonce) into daemon.json, and
// the client reads it back — spawnDaemon waits for a state file
// carrying ITS nonce, so a stale file from a crashed daemon
// (same fingerprint, dead port) is never mistaken for this
// start's readiness.
func TestJavacDaemonStateRoundTripsNonce(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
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
// no-op (no second COMPILE). The warmup args must be a javac
// pre-pass shape: javac.args, a Warmup.java source, -proc:none,
// -d under the warmup dir.
func TestJavacDaemonStartWarmsFakeDaemon(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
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
	if !strings.Contains(argsLine, "warmup") || !strings.HasSuffix(argsLine, "javac.args") {
		t.Errorf("warmup ARGS must point at the warmup args file, got %q", argsLine)
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.warmupDir(), "src", "Warmup.java")); err != nil {
		t.Fatalf("warmup source missing: %v", err)
	}
	// The warmup args file itself must be a real javac pre-pass
	// invocation: -proc:none, -d, and the warmup src file.
	raw, err := os.ReadFile(filepath.Join(c.warmupDir(), "javac.args"))
	if err != nil {
		t.Fatalf("warmup args file missing: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"-proc:none", "-d", "-source", "warmup/src/Warmup.java"} {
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
func TestJavacDaemonCompileMarksWarm(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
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
func TestJavacDaemonStartFailsWithNoDaemon(t *testing.T) {
	c, _ := testJavacDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz"
	_, _, err := c.start(nil, "")
	if err == nil {
		t.Fatal("start with no daemon and no JVM must fail, got nil")
	}
	if !strings.Contains(err.Error(), "cannot start the javac daemon JVM") {
		t.Errorf("start error = %v, want the JVM spawn failure", err)
	}
}
