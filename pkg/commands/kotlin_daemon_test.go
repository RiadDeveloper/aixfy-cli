package commands

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// fakeDaemon serves daemon requests on a loopback listener and
// records the request lines. It replies EXIT 0 with the given
// output (or ERROR when errMsg is set). It keeps accepting, so a
// client that retries after an ERROR talks to the same fake.
func fakeDaemon(t *testing.T, output string, errMsg string) (net.Listener, *[]string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	lines := &[]string{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				buf := make([]byte, 65536)
				n, _ := conn.Read(buf)
				for _, l := range strings.Split(string(buf[:n]), "\n") {
					if l != "" {
						*lines = append(*lines, l)
					}
				}
				if errMsg != "" {
					fmt.Fprintf(conn, "ERROR %s\n", errMsg)
					return
				}
				fmt.Fprintf(conn, "EXIT 0 %d\n%s", len(output), output)
			}()
		}
	}()
	return ln, lines
}

func testDaemonClient(t *testing.T) (*kotlinDaemonClient, string) {
	t.Helper()
	dir := t.TempDir()
	jar := filepath.Join(dir, "fake-aixfyc.jar")
	if err := os.WriteFile(jar, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	c := newKotlinDaemonClient(fs, nil, nil, false, "java", 17, jar)
	c.dirOverride = filepath.Join(dir, "daemon")
	return c, dir
}

// hungDaemon serves daemon requests on a loopback listener but
// never replies: it accepts, reads a whole COMPILE request
// (counting it), then waits forever until the client closes. It
// models the wedged daemon from the Ghhfed phone screenshot —
// listening socket open, handler never answers.
func hungDaemon(t *testing.T) (net.Listener, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	requests := &atomic.Int32{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var buf strings.Builder
				chunk := make([]byte, 4096)
				for {
					n, err := conn.Read(chunk)
					if n > 0 {
						buf.Write(chunk[:n])
						if strings.Contains(buf.String(), "\nEND\n") {
							requests.Add(1)
							buf.Reset()
						}
					}
					if err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return ln, requests
}

// TestKotlinDaemonCompileTimeoutKillsStaleDaemonAndFallsBack is
// the Ghhfed phone stall: a daemon whose listening socket is
// open but whose handler never answers used to hang the build
// for the 30-minute request deadline, then "restart" it with a
// bare TCP dial that succeeded against the same wedged daemon,
// and hang for a second 30 minutes. Now the compile request has
// a short deadline: on a timeout the client kills the stale
// daemon, clears its state file, and falls back to cold —
// quickly, loudly (the error), and with exactly one request
// (no retry of the same daemon).
func TestKotlinDaemonCompileTimeoutKillsStaleDaemonAndFallsBack(t *testing.T) {
	oldWarm := daemonCompileTimeoutWarm
	daemonCompileTimeoutWarm = 300 * time.Millisecond
	t.Cleanup(func() { daemonCompileTimeoutWarm = oldWarm })

	c, _ := testDaemonClient(t)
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
	served, _, err := c.compile("/tmp/fake.args")
	elapsed := time.Since(t0)
	if served {
		t.Error("a daemon that never answers must fall back to cold (served=false)")
	}
	var timeoutErr *daemonCompileTimeoutError
	if !errors.As(err, &timeoutErr) {
		t.Fatalf("compile err = %v, want a daemonCompileTimeoutError", err)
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

func TestKotlinDaemonEnabled(t *testing.T) {
	// Sandbox GOOS is linux: default off (desktop daemon declined).
	t.Setenv("AIXFY_KOTLIN_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if kotlinDaemonEnabled(false) {
		t.Error("daemon should be off by default on desktop Linux")
	}
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	if !kotlinDaemonEnabled(false) {
		t.Error("AIXFY_KOTLIN_DAEMON=1 should force the daemon on")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if kotlinDaemonEnabled(false) {
		t.Error("AIXFY_NO_DAEMON=1 should win over the opt-in")
	}
	t.Setenv("AIXFY_KOTLIN_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if kotlinDaemonEnabled(true) {
		t.Error("--no-daemon should force the daemon off")
	}
}

func TestKotlinDaemonFingerprintCached(t *testing.T) {
	c, dir := testDaemonClient(t)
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
	jar := filepath.Join(dir, "fake-aixfyc.jar")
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

func TestKotlinDaemonFingerprintChangesWithJar(t *testing.T) {
	c, dir := testDaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	jar2 := filepath.Join(dir, "fake-aixfyc-2.jar")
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

func TestKotlinDaemonCompileViaFakeDaemon(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	c.logLine = func(line string) { got = append(got, line) }
	ln, lines := fakeDaemon(t, "info  Picked 1 source file(s)\n", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	served, started, err := c.compile("/tmp/fake.args")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !served {
		t.Fatal("fake daemon should have served the compile")
	}
	if started {
		t.Error("compile must not report a start when the daemon was already running")
	}
	if len(got) != 1 || got[0] != "info  Picked 1 source file(s)" {
		t.Errorf("log lines = %v, want the daemon output fed through logLine", got)
	}
	if len(*lines) < 5 || (*lines)[0] != "COMPILE" || !strings.HasPrefix((*lines)[1], "ARGS /tmp/fake.args") || !strings.HasPrefix((*lines)[2], "TOKEN v1.") || (*lines)[3] != "VERBOSE 0" || (*lines)[4] != "END" {
		t.Errorf("request lines = %v, want COMPILE/ARGS/TOKEN/VERBOSE/END", *lines)
	}
}

func TestKotlinDaemonCompileErrorFallsBackToCold(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// The fake daemon answers ERROR to every request. compile()
	// retries once after a restart check — the fake is still
	// listening, so no spawn is attempted — and then falls back
	// to cold (served=false) instead of failing the build.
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
	served, _, err := c.compile("/tmp/fake.args")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if served {
		t.Error("an ERROR reply must fall back to cold (served=false), not fail the build")
	}
}

func TestKotlinDaemonStopAndStatusWhenNotRunning(t *testing.T) {
	c, _ := testDaemonClient(t)
	if err := c.stop(); err != nil {
		t.Errorf("stop with no daemon must be a nil no-op, got %v", err)
	}
	if _, _, _, _, err := c.status(); err == nil {
		t.Error("status with no state file must report an error (not running)")
	}
}

func TestKotlinDaemonStatusStaleState(t *testing.T) {
	c, _ := testDaemonClient(t)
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

// TestKotlinDaemonStateRoundTripsNonce: the daemon writes the
// start nonce the client passed (--nonce) into daemon.json, and
// the client reads it back — spawnDaemon waits for a state file
// carrying ITS nonce, so a stale file from a crashed daemon
// (same fingerprint, dead port) is never mistaken for this
// start's readiness.
func TestKotlinDaemonStateRoundTripsNonce(t *testing.T) {
	c, _ := testDaemonClient(t)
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

func TestKotlinDaemonAddOpensArgs(t *testing.T) {
	if got := kotlinCompilerAddOpensArgs(8); got != nil {
		t.Errorf("Java 8 must need no --add-opens, got %v", got)
	}
	args := kotlinCompilerAddOpensArgs(17)
	if len(args) != 11 {
		t.Fatalf("Java 17 must get 11 --add-opens, got %d: %v", len(args), args)
	}
	for _, a := range args {
		if !strings.HasPrefix(a, "--add-opens=jdk.compiler/com.sun.tools.javac.") || !strings.HasSuffix(a, "=ALL-UNNAMED") {
			t.Errorf("unexpected add-opens arg: %q", a)
		}
	}
}

// TestKotlinDaemonSpawnArgsTieredCap pins the T3 JIT cap: the
// daemon spawn carries -XX:TieredStopAtLevel=1 (measured faster
// per warm compile than full tiered — the C2 threads steal cores
// from the short compile runs) plus the --add-opens set.
func TestKotlinDaemonSpawnArgsTieredCap(t *testing.T) {
	args := kotlinDaemonTool.SpawnExtraArgs(17)
	if len(args) == 0 || args[0] != "-XX:TieredStopAtLevel=1" {
		t.Fatalf("daemon spawn args must start with the TieredStopAtLevel=1 cap, got %v", args)
	}
	opens := 0
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "--add-opens=") {
			opens++
		}
	}
	if opens != 11 {
		t.Fatalf("daemon spawn args must carry the 11 --add-opens after the cap, got %d: %v", opens, args)
	}
}

// TestDaemonSpawnArgsTieredCapAllTools (T7): every compiler
// daemon spawns with the TieredStopAtLevel=1 JIT cap — T3
// measured it for Kotlin, the T7 A/B for Xtend/javac/D8 — and
// the spawn args ride in the fingerprint, so a binary that
// changes them restarts the previous binary's daemon instead of
// reusing it with stale JVM flags.
func TestDaemonSpawnArgsTieredCapAllTools(t *testing.T) {
	for _, tool := range []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, d8DaemonTool} {
		if tool.SpawnExtraArgs == nil {
			t.Fatalf("%s daemon has no spawn args, want the JIT cap", tool.Name)
		}
		found := false
		for _, a := range tool.SpawnExtraArgs(17) {
			if a == "-XX:TieredStopAtLevel=1" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s daemon spawn args %v lack -XX:TieredStopAtLevel=1", tool.Name, tool.SpawnExtraArgs(17))
		}
	}
	c, _ := testDaemonClient(t)
	fpCapped, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fpCapped, "/spawn:") {
		t.Fatalf("fingerprint %q does not carry the spawn-args key", fpCapped)
	}
	uncapped := *c
	uncapped.tool.SpawnExtraArgs = nil
	fpUncapped, err := uncapped.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fpCapped == fpUncapped {
		t.Fatal("fingerprint must change when the spawn args change")
	}
	// The disk fingerprint cache must not serve the capped
	// fingerprint to the uncapped client (or vice versa).
	again, err := uncapped.fingerprint()
	if err != nil || again != fpUncapped {
		t.Fatalf("uncapped fingerprint via cache = %q, %v; want %q", again, err, fpUncapped)
	}
	again, err = c.fingerprint()
	if err != nil || again != fpCapped {
		t.Fatalf("capped fingerprint via cache = %q, %v; want %q", again, err, fpCapped)
	}
}

// daemonNeedsStart is the pre-announcement for a daemon start:
// no daemon at all, or a recorded one that does not answer, means
// a start is coming — the build says so BEFORE the ~20s wait
// instead of after it. A live daemon means silence on the fast path.
func TestKotlinDaemonNeedsStart(t *testing.T) {
	c, _ := testDaemonClient(t)
	if !c.daemonNeedsStart() {
		t.Error("no state file must mean a start is needed")
	}

	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := fakeDaemon(t, "info  Picked 1 source file(s)\n", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	if c.daemonNeedsStart() {
		t.Error("a listening daemon must mean no start is needed")
	}

	// Same state, dead port: the daemon is gone, a start is coming.
	dead := fmt.Sprintf(`{"version":1,"port":1,"pid":9999,"fingerprint":%q,"startedUnix":1700000000}`, fp)
	if err := os.WriteFile(c.stateFile(), []byte(dead), 0644); err != nil {
		t.Fatal(err)
	}
	if !c.daemonNeedsStart() {
		t.Error("a recorded daemon that does not answer must mean a start is needed")
	}
}

// S2: start() warms a running-but-cold fake daemon with one warmup
// COMPILE, records the warm marker, and a second start() is a
// no-op (no second COMPILE).
func TestKotlinDaemonStartWarmsFakeDaemon(t *testing.T) {
	c, _ := testDaemonClient(t)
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
	if started {
		t.Error("start must not report a JVM start when the daemon was already running")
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
	if !strings.Contains(argsLine, "warmup") || !strings.HasSuffix(argsLine, "kotlinc.args") {
		t.Errorf("warmup ARGS must point at the warmup args file, got %q", argsLine)
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after start: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.warmupDir(), "Warmup.kt")); err != nil {
		t.Fatalf("warmup source missing: %v", err)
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

// TestDaemonEnsureRunningStopsStaleDaemon (T7 audit): start()
// reached ensureRunning without stopping a live daemon whose
// fingerprint no longer matched (a project switch for the javac
// daemon's env fingerprint), orphaning it until its idle timeout
// — one extra JVM per switch. ensureRunning must STOP the stale
// daemon before spawning its replacement. The replacement spawn
// is made to fail fast (no such java) so the test only proves
// the STOP went out first.
func TestDaemonEnsureRunningStopsStaleDaemon(t *testing.T) {
	c, _ := testDaemonClient(t)
	c.javaExe = filepath.Join(t.TempDir(), "no-such-java")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 65536)
			n, _ := conn.Read(buf)
			if strings.Contains(string(buf[:n]), "STOP") {
				fmt.Fprintf(conn, "EXIT 0 0\n")
				conn.Close()
				ln.Close()
				stopped <- struct{}{}
				return
			}
			fmt.Fprintf(conn, "EXIT 0 0\n")
			conn.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":"stale-fingerprint","startedUnix":1700000000}`, port)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ensureRunning("current-fingerprint"); err == nil {
		t.Fatal("ensureRunning with no java to spawn: want an error")
	}
	select {
	case <-stopped:
	default:
		t.Fatal("ensureRunning did not STOP the stale daemon before spawning")
	}
}

// S2: a real build compile marks the daemon warm, so a later
// start() finds it warm without a warmup COMPILE.
func TestKotlinDaemonCompileMarksWarm(t *testing.T) {
	c, _ := testDaemonClient(t)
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
	served, _, err := c.compile("/tmp/fake.args")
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

// S2: start() with no daemon running and no JVM to spawn fails
// fast instead of hanging on the 60s start timeout.
func TestKotlinDaemonStartFailsWithNoDaemon(t *testing.T) {
	c, _ := testDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz"
	_, _, err := c.start(nil, "")
	if err == nil {
		t.Fatal("start with no daemon and no JVM must fail, got nil")
	}
	if !strings.Contains(err.Error(), "cannot start the Kotlin daemon JVM") {
		t.Errorf("start error = %v, want the JVM spawn failure", err)
	}
}
