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

// countingDaemon serves COMPILE requests with the given exit
// code (or an ERROR reply when errMsg is set) and counts them,
// so policy tests can prove a compile did — or did not — reach
// the daemon.
func countingDaemon(t *testing.T, exitCode int, errMsg string) (net.Listener, *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	compiles := &atomic.Int32{}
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
				if strings.Contains(string(buf[:n]), "COMPILE") {
					compiles.Add(1)
				}
				if errMsg != "" {
					fmt.Fprintf(conn, "ERROR %s\n", errMsg)
					return
				}
				fmt.Fprintf(conn, "EXIT %d 0\n", exitCode)
			}()
		}
	}()
	return ln, compiles
}

// writeDaemonState records a fake daemon in the client's state
// file, warm or not.
func writeDaemonState(t *testing.T, c *compilerDaemonClient, port int, fp string, warm bool) {
	t.Helper()
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"testnonce"}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	if warm {
		c.markWarm(&compilerDaemonState{Nonce: "testnonce", Fingerprint: fp})
	}
}

// Cold-if-not-warm, warm leg: a live warm daemon serves the
// compile and the background starter is never invoked.
func TestDaemonCompileWarmServes(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 0, "")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	starts := 0
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !served {
		t.Error("a warm daemon must serve the compile")
	}
	if starts != 0 {
		t.Errorf("background starter invoked %d times, want 0 for a warm daemon", starts)
	}
	if got := compiles.Load(); got != 1 {
		t.Errorf("daemon received %d COMPILE requests, want 1", got)
	}
}

// Cold-if-not-warm, not-running leg: no daemon at all means
// compile cold now and start one in the background — the
// compile never waits for a daemon spawn + first compile.
func TestDaemonCompileNotRunningGoesColdAndStartsBackground(t *testing.T) {
	c, _ := testDaemonClient(t)
	starts := 0
	t0 := time.Now()
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if served {
		t.Error("no daemon running must compile cold (served=false)")
	}
	if starts != 1 {
		t.Errorf("background starter invoked %d times, want 1", starts)
	}
	if elapsed := time.Since(t0); elapsed > 2*time.Second {
		t.Errorf("cold decision took %v, want immediate (no daemon wait)", elapsed)
	}
}

// Cold-if-not-warm, warmup-in-flight leg: a daemon that is up
// but not yet warm (another process's warmup compile is
// running in it — warmup.lock present, no warm marker) must
// not receive this compile: queueing behind that warmup in
// the single-threaded accept loop is exactly the phone stall
// this policy removes. Compile cold, start in background
// (the start attaches to the in-flight warmup).
func TestDaemonCompileWarmupInFlightGoesCold(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 0, "")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, false)
	if err := os.WriteFile(filepath.Join(c.dir(), "warmup.lock"), []byte("1234 token 1700000000\n"), 0644); err != nil {
		t.Fatal(err)
	}

	starts := 0
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if served {
		t.Error("a daemon still warming up must not serve this compile")
	}
	if starts != 1 {
		t.Errorf("background starter invoked %d times, want 1", starts)
	}
	if got := compiles.Load(); got != 0 {
		t.Errorf("daemon received %d COMPILE requests, want 0 (no queueing behind warmup)", got)
	}
}

// Cold-if-not-warm, stale legs: a fingerprint-mismatched
// daemon (jar/JDK/env changed) and a warm-but-dead daemon
// both compile cold now with a background restart, instead of
// the old restart-and-serve-first-compile inline.
func TestDaemonCompileStaleOrDeadGoesCold(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 0, "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	// Fingerprint mismatch (warm marker is for the old daemon).
	writeDaemonState(t, c, port, "stale-fingerprint", true)
	starts := 0
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil || served {
		t.Errorf("stale fingerprint compile = served=%v err=%v, want cold", served, err)
	}
	if starts != 1 {
		t.Errorf("background starter invoked %d times, want 1", starts)
	}

	// Warm marker matches but nothing answers on the port.
	writeDaemonState(t, c, 1, fp, true)
	starts = 0
	served, err = c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil || served {
		t.Errorf("dead daemon compile = served=%v err=%v, want cold", served, err)
	}
	if starts != 1 {
		t.Errorf("background starter invoked %d times, want 1", starts)
	}
	if got := compiles.Load(); got != 0 {
		t.Errorf("daemon received %d COMPILE requests, want 0", got)
	}
}

// A real compile failure from a warm daemon is served=true
// with the error, exactly one request, and no background
// start: it must never be retried cold.
func TestDaemonCompileFailureNeverRetriesCold(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 1, "")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	starts := 0
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if !served {
		t.Error("a daemon compile failure must report served=true (no cold retry)")
	}
	if err == nil {
		t.Error("a daemon compile failure must return the compile error")
	}
	if starts != 0 {
		t.Errorf("background starter invoked %d times, want 0 on a real compile failure", starts)
	}
	if got := compiles.Load(); got != 1 {
		t.Errorf("daemon received %d COMPILE requests, want exactly 1", got)
	}
}

// An ERROR reply from a warm daemon is daemon trouble, not a
// compile failure: fall back to cold and restart it in the
// background.
func TestDaemonCompileErrorReplyGoesColdAndRestarts(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := countingDaemon(t, 0, "invalid token")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	starts := 0
	served, err := c.compile("/tmp/fake.args", func(bool) { starts++ })
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if served {
		t.Error("an ERROR reply must fall back to cold (served=false)")
	}
	if starts != 1 {
		t.Errorf("background starter invoked %d times, want 1", starts)
	}
}

// Prefetch tool selection: language daemon(s) only when the
// sources need them, javac+D8 always, R8 only when the
// shrinker runs, disabled tools never.
func TestSelectDaemonPrefetchTools(t *testing.T) {
	all := func(string) bool { return true }
	none := func(string) bool { return false }
	cases := []struct {
		name                string
		hasXtend, hasKotlin bool
		runR8               bool
		enabled             func(string) bool
		want                []string
	}{
		{"java only, no shrink", false, false, false, all, []string{"javac", "d8"}},
		{"xtend with r8", true, false, true, all, []string{"xtend", "javac", "d8", "r8"}},
		{"kotlin with r8", false, true, true, all, []string{"kotlin", "javac", "d8", "r8"}},
		{"mixed xtend+kotlin", true, true, true, all, []string{"xtend", "kotlin", "javac", "d8", "r8"}},
		{"proguard shrinker: no r8 daemon", false, true, false, all, []string{"kotlin", "javac", "d8"}},
		{"all disabled", true, true, true, none, nil},
		{"only d8 enabled", true, false, true, func(tool string) bool { return tool == "d8" }, []string{"d8"}},
	}
	for _, tc := range cases {
		got := selectDaemonPrefetchTools(tc.hasXtend, tc.hasKotlin, tc.runR8, tc.enabled)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: selectDaemonPrefetchTools = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Enablement gates prefetch exactly as it gates compiles:
// default-on everywhere, and every opt-out (--no-daemon,
// AIXFY_NO_DAEMON, per-tool env off, `aixfy daemon disable`)
// stops the prefetch for the tools it covers.
func TestDaemonPrefetchEnablement(t *testing.T) {
	for _, env := range []string{"AIXFY_XTEND_DAEMON", "AIXFY_KOTLIN_DAEMON", "AIXFY_JAVAC_DAEMON", "AIXFY_D8_DAEMON", "AIXFY_R8_DAEMON", "AIXFY_NO_DAEMON"} {
		t.Setenv(env, "")
		os.Unsetenv(env)
	}
	daemonConfigPathOverride = filepath.Join(t.TempDir(), "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)

	// Default (no config, no env): every needed tool prefetches.
	if got := selectDaemonPrefetchTools(true, true, true, bc.daemonToolEnabled); strings.Join(got, ",") != "xtend,kotlin,javac,d8,r8" {
		t.Errorf("default prefetch = %v, want all five", got)
	}
	// Per-tool env off: only that tool drops out.
	t.Setenv("AIXFY_XTEND_DAEMON", "0")
	if got := selectDaemonPrefetchTools(true, true, true, bc.daemonToolEnabled); strings.Join(got, ",") != "kotlin,javac,d8,r8" {
		t.Errorf("xtend env-off prefetch = %v, want the other four", got)
	}
	os.Unsetenv("AIXFY_XTEND_DAEMON")
	// Persistent disable: nothing prefetches.
	if _, err := saveDaemonConfig(false); err != nil {
		t.Fatal(err)
	}
	if got := selectDaemonPrefetchTools(true, true, true, bc.daemonToolEnabled); len(got) != 0 {
		t.Errorf("disabled prefetch = %v, want none", got)
	}
	if _, err := saveDaemonConfig(true); err != nil {
		t.Fatal(err)
	}
	// --no-daemon wins over the default.
	bc.noDaemon = true
	if got := selectDaemonPrefetchTools(true, true, true, bc.daemonToolEnabled); len(got) != 0 {
		t.Errorf("--no-daemon prefetch = %v, want none", got)
	}
	bc.noDaemon = false
	// AIXFY_NO_DAEMON wins too.
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if got := selectDaemonPrefetchTools(true, true, true, bc.daemonToolEnabled); len(got) != 0 {
		t.Errorf("AIXFY_NO_DAEMON prefetch = %v, want none", got)
	}
}

// One background start per tool per build: prefetch and a
// compile's cold-if-not-warm starter for the same tool dedup
// instead of racing two starts from this process, across both
// mechanisms (in-process queue and detached warmer).
func TestStartDaemonInBackgroundDedupsPerTool(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)
	c, _ := testDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz" // background start fails fast, debug only
	spawned := []string{}
	bc.daemonWarmerSpawner = func(tool string) error {
		spawned = append(spawned, tool)
		return nil
	}

	bc.startDaemonInBackground(daemonToolJavac, c, nil, "", false)
	bc.startDaemonInBackground(daemonToolJavac, c, nil, "", false)
	bc.startDetachedDaemonWarmer(daemonToolKotlin, false)
	bc.startDetachedDaemonWarmer(daemonToolKotlin, false)
	// The other mechanism for an already-claimed tool dedups too.
	bc.startDaemonInBackground(daemonToolKotlin, c, nil, "", false)

	if strings.Join(spawned, ",") != "kotlin" {
		t.Errorf("detached warmers spawned = %v, want exactly [kotlin]", spawned)
	}
	// Let the background goroutine finish before the temp
	// dirs are removed.
	bc.daemonStartsWG.Wait()
	bc.daemonStartsMu.Lock()
	defer bc.daemonStartsMu.Unlock()
	if len(bc.daemonStarts) != 2 || !bc.daemonStarts[daemonToolJavac] || !bc.daemonStarts[daemonToolKotlin] {
		t.Errorf("daemonStarts = %v, want exactly {javac, kotlin}", bc.daemonStarts)
	}
}

// The serial background queue runs starts one at a time, in
// enqueue order — warmups never pile onto the build all at
// once.
func TestDaemonStartQueueIsSerial(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, services.NewDiscardingLogger(), nil)
	var running, maxRunning atomic.Int32
	done := make(chan string, 3)
	for _, name := range []string{"a", "b", "c"} {
		name := name
		bc.enqueueDaemonStart(func() {
			cur := running.Add(1)
			for {
				old := maxRunning.Load()
				if cur <= old || maxRunning.CompareAndSwap(old, cur) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			running.Add(-1)
			done <- name
		})
	}
	var order []string
	for range 3 {
		order = append(order, <-done)
	}
	if strings.Join(order, ",") != "a,b,c" {
		t.Errorf("queue order = %v, want [a b c]", order)
	}
	if got := maxRunning.Load(); got != 1 {
		t.Errorf("max concurrent background starts = %d, want 1", got)
	}
}

// The detached warmer child is this binary's daemon start
// command, in the project dir, told to wait for the build
// lock, output discarded.
func TestDetachedWarmerCommand(t *testing.T) {
	cmd := detachedWarmerCommand("kotlin", "/path/to/aixfy", "/proj/.AIXFY/build.lock", "epoch123", "/proj", []string{"PATH=/bin"})
	if strings.Join(cmd.Args, " ") != "/path/to/aixfy kotlin-daemon start" {
		t.Errorf("warmer args = %v, want [/path/to/aixfy kotlin-daemon start]", cmd.Args)
	}
	if cmd.Dir != "/proj" {
		t.Errorf("warmer dir = %q, want /proj", cmd.Dir)
	}
	foundLock, foundEpoch := false, false
	for _, e := range cmd.Env {
		if e == daemonStartAfterBuildLockEnv+"=/proj/.AIXFY/build.lock" {
			foundLock = true
		}
		if e == daemonStartEpochEnv+"=epoch123" {
			foundEpoch = true
		}
	}
	if !foundLock {
		t.Errorf("warmer env = %v, want %s set", cmd.Env, daemonStartAfterBuildLockEnv)
	}
	if !foundEpoch {
		t.Errorf("warmer env = %v, want %s=epoch123 (the spawn-time stop-epoch snapshot)", cmd.Env, daemonStartEpochEnv)
	}
	// An empty epoch is still passed (present-but-empty is the
	// snapshot "no stop recorded yet", distinct from absent =
	// explicit start).
	cmd = detachedWarmerCommand("d8", "/path/to/aixfy", "/proj/.AIXFY/build.lock", "", "/proj", nil)
	foundEpoch = false
	for _, e := range cmd.Env {
		if e == daemonStartEpochEnv+"=" {
			foundEpoch = true
		}
	}
	if !foundEpoch {
		t.Errorf("warmer env = %v, want %s present-but-empty", cmd.Env, daemonStartEpochEnv)
	}
	if cmd.Stdout != nil || cmd.Stderr != nil {
		t.Error("warmer output must be discarded (nil stdout/stderr)")
	}
}

// waitForBuildLockRelease: no env means no wait; a released
// lock (file gone) or a dead owner means proceed; a live
// owner blocks until the file disappears.
func TestWaitForBuildLockRelease(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "build.lock")

	t.Setenv(daemonStartAfterBuildLockEnv, "")
	waitForBuildLockRelease() // must return at once

	t.Setenv(daemonStartAfterBuildLockEnv, lock)
	waitForBuildLockRelease() // no file: released

	if err := os.WriteFile(lock, []byte("999999\n2026-12-13T00:00:00Z\n"), 0644); err != nil {
		t.Fatal(err)
	}
	waitForBuildLockRelease() // dead owner: proceed

	if err := os.WriteFile(lock, []byte(fmt.Sprintf("%d\n2026-12-13T00:00:00Z\n", os.Getpid())), 0644); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = os.Remove(lock)
	}()
	t0 := time.Now()
	waitForBuildLockRelease()
	if elapsed := time.Since(t0); elapsed < 250*time.Millisecond {
		t.Errorf("wait returned after %v while the lock was still held", elapsed)
	}
}

// Stop-epoch negation (item G): a stop issued after a warmer
// was queued cancels its start — even when no daemon was
// running at stop time (the app-exit case: daemon stopped,
// warmer still waiting on the build lock, warmer must not
// resurrect it). The snapshot is taken at queue/spawn time,
// so this models spawn -> stop -> warmer runs.
func TestDaemonStopCancelsQueuedWarmerStart(t *testing.T) {
	c, _ := testDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz" // a spawn attempt would fail differently

	// Warmer queued: snapshot the epoch (none recorded yet).
	snapshot := c.readStopEpoch()
	if snapshot != "" {
		t.Fatalf("fresh daemon dir epoch = %q, want empty", snapshot)
	}
	// Stop with nothing running: succeeds and records the stop.
	if err := c.stop(); err != nil {
		t.Fatalf("stop with no daemon running: %v", err)
	}
	if got := c.readStopEpoch(); got == "" || got == snapshot {
		t.Fatalf("epoch after stop = %q, want a fresh token", got)
	}
	// The queued warmer now runs: cancelled, spawns nothing.
	warmer, _ := testDaemonClient(t)
	warmer.dirOverride = c.dirOverride
	warmer.javaExe = "nonexistent-java-binary-xyz"
	warmer.startEpoch, warmer.startEpochSet = snapshot, true
	started, warm, err := warmer.start(nil, "")
	if !errors.Is(err, errDaemonStartStopped) {
		t.Fatalf("queued warmer start after stop: err = %v, want errDaemonStartStopped", err)
	}
	if started || warm {
		t.Errorf("cancelled warmer started=%v warm=%v, want false/false", started, warm)
	}
	if _, statErr := os.Stat(c.stateFile()); !os.IsNotExist(statErr) {
		t.Error("cancelled warmer must not leave a daemon state file")
	}
	// The in-lock re-check (ensureRunning directly, bypassing
	// start's entry check) cancels too — that is the check
	// that closes the window between the entry check and the
	// spawn.
	fp, err := warmer.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := warmer.ensureRunning(fp); !errors.Is(err, errDaemonStartStopped) {
		t.Errorf("ensureRunning after stop: err = %v, want errDaemonStartStopped", err)
	}
}

// The normal warmer is unbroken: no stop after queueing means
// the start proceeds (here: finds the daemon already warm),
// and a warmer queued AFTER a stop carries the new epoch and
// proceeds too. An explicit start (no snapshot) is never
// cancelled by any stop.
func TestDaemonWarmerWithoutStopProceeds(t *testing.T) {
	c, _ := testDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := countingDaemon(t, 0, "")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	// Queued before any stop, no stop since: proceeds.
	c.startEpoch, c.startEpochSet = c.readStopEpoch(), true
	if _, warm, err := c.start(nil, ""); err != nil || !warm {
		t.Errorf("warmer with no intervening stop: warm=%v err=%v, want warm", warm, err)
	}

	// A stop bumps the epoch (bumpStopEpoch is stop's first
	// step; stop itself is covered above and in the lock
	// tests); a warmer queued after it snapshots the new
	// epoch and proceeds.
	if err := c.bumpStopEpoch(); err != nil {
		t.Fatal(err)
	}
	c.startEpoch, c.startEpochSet = c.readStopEpoch(), true
	if c.stopEpochChanged() {
		t.Error("warmer queued after the stop must not see a changed epoch")
	}
	if _, warm, err := c.start(nil, ""); err != nil || !warm {
		t.Errorf("warmer queued after stop: warm=%v err=%v, want warm", warm, err)
	}

	// Explicit start: no snapshot, never cancelled.
	c.startEpoch, c.startEpochSet = "", false
	if err := c.bumpStopEpoch(); err != nil {
		t.Fatal(err)
	}
	if c.stopEpochChanged() {
		t.Error("explicit start (no snapshot) must never be cancelled")
	}
	if _, warm, err := c.start(nil, ""); err != nil || !warm {
		t.Errorf("explicit start after stop: warm=%v err=%v, want warm", warm, err)
	}
}

// Every stop records a fresh epoch, including back-to-back
// stops with nothing running, so no older snapshot can ever
// match again.
func TestDaemonStopEpochFreshEachStop(t *testing.T) {
	c, _ := testDaemonClient(t)
	seen := map[string]bool{c.readStopEpoch(): true}
	for i := 0; i < 3; i++ {
		if err := c.stop(); err != nil {
			t.Fatalf("stop %d: %v", i, err)
		}
		epoch := c.readStopEpoch()
		if epoch == "" || seen[epoch] {
			t.Fatalf("stop %d epoch = %q, want a fresh token", i, epoch)
		}
		seen[epoch] = true
	}
}

// The prefetch warm-check must fingerprint the SAME client the
// build's compile path constructs, or it can never see the
// daemon as warm: the R8 check used to hand-build
// extraClasspath=[r8Jar] while newR8DaemonClient also appends
// tools/asm-9.11.1.jar + tools/strip-debug/, so every R8 build
// spawned a detached warmer and overwrote fingerprint.json
// with the wrong jar list (forcing a 21 MB re-hash in the
// strip decide). Prefetch fingerprint == build fingerprint,
// for R8 and D8, against a fake install tree carrying the
// strip tools.
func TestPrefetchFingerprintMatchesBuildFingerprint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	write := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("platform/android-36/android.jar", "fake android.jar")
	write("tools/aixfy-daemon-tools.jar", "fake daemon tools")
	write("tools/asm-9.11.1.jar", "fake asm")
	write("tools/strip-debug/StripDebug.class", "fake strip class")
	write("optimizers/r8/d8.jar", "fake d8/r8")

	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := NewBuildCommand(fs, services.NewDiscardingLogger(), lib)

	toolsJar, err := lib.DaemonToolsJar()
	if err != nil {
		t.Fatal(err)
	}
	r8Jar, err := lib.R8Jar()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		tool  string
		build *compilerDaemonClient
	}{
		{daemonToolR8, newR8DaemonClient(fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), 17, toolsJar, r8Jar)},
		{daemonToolD8, newD8DaemonClient(fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), 17, toolsJar, r8Jar)},
	}
	for _, tc := range cases {
		prefetch, ok := bc.prefetchDaemonClient(tc.tool, 17)
		if !ok {
			t.Fatalf("%s: prefetchDaemonClient not ok", tc.tool)
		}
		if prefetch.logLine != nil {
			t.Errorf("%s: prefetch client must carry a nil logLine (background-safe)", tc.tool)
		}
		if strings.Join(prefetch.fingerprintJars(), ",") != strings.Join(tc.build.fingerprintJars(), ",") {
			t.Errorf("%s: prefetch jars %v != build jars %v", tc.tool, prefetch.fingerprintJars(), tc.build.fingerprintJars())
		}
		// Same daemon dir for both, like a real build: the
		// fingerprint.json one writes is the one the other
		// reads.
		stateDir := filepath.Join(dir, tc.tool+"-daemon-state")
		prefetch.dirOverride = stateDir
		tc.build.dirOverride = stateDir
		prefetchFP, err := prefetch.fingerprint()
		if err != nil {
			t.Fatalf("%s prefetch fingerprint: %v", tc.tool, err)
		}
		buildFP, err := tc.build.fingerprint()
		if err != nil {
			t.Fatalf("%s build fingerprint: %v", tc.tool, err)
		}
		if prefetchFP != buildFP {
			t.Errorf("%s: prefetch fingerprint %q != build fingerprint %q — the warm check can never match", tc.tool, prefetchFP, buildFP)
		}
	}
	// The R8 fingerprint really covers the strip tools (the
	// entries the old hand-built client dropped): 4 jars =
	// daemon-tools + d8.jar + asm + strip-debug dir.
	r8Prefetch, ok := bc.prefetchDaemonClient(daemonToolR8, 17)
	if !ok {
		t.Fatal("r8 prefetch client not ok")
	}
	if got := len(r8Prefetch.fingerprintJars()); got != 4 {
		t.Errorf("r8 prefetch fingerprint jars = %v, want 4 entries incl. asm + strip-debug", r8Prefetch.fingerprintJars())
	}
}

func TestCreateDaemonPrewarmTools(t *testing.T) {
	all := func(string) bool { return true }
	none := func(string) bool { return false }
	for lang, want := range map[string]string{
		"java":   "javac,d8",
		"kotlin": "kotlin,javac,d8,r8",
		"xtend":  "xtend,javac,d8,r8",
	} {
		if got := strings.Join(createDaemonPrewarmTools(lang, all), ","); got != want {
			t.Errorf("createDaemonPrewarmTools(%q) = %q, want %q", lang, got, want)
		}
		if got := createDaemonPrewarmTools(lang, none); len(got) != 0 {
			t.Errorf("createDaemonPrewarmTools(%q, none enabled) = %v, want empty", lang, got)
		}
	}
}
