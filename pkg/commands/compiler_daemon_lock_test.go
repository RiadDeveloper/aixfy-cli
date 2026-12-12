package commands

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Daemon start-lock / attach / stop-orphan tests (2026-12-13
// speed round, item A). The race these pin: the app's prewarm
// start and a build's auto-start both saw "no daemon", both
// spawned a JVM, the loser waited the full 60s start timeout for
// its nonce and fell back cold (the phone's 73.9s Xtend compile),
// and one JVM was orphaned. And stop() timed out at 10s when its
// STOP queued behind a warmup/compile, deleted the state file,
// and orphaned the live daemon.

func writeDaemonLockFile(t *testing.T, c *compilerDaemonClient, name string, owner daemonLockOwner, age time.Duration) string {
	t.Helper()
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(owner)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.dir(), name)
	if err := os.WriteFile(path, raw, 0644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

// A waiter whose poll reports the wanted thing already exists
// attaches without taking the lock; a waiter with no attach and
// a live holder times out bounded instead of hanging, and the
// holder's lock survives.
func TestDaemonLockContentionAttachAndTimeout(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	held, attached, err := c.acquireDaemonLock("start.lock", time.Second, time.Minute, "fp", nil)
	if err != nil || attached {
		t.Fatalf("first acquire: attached=%v err=%v", attached, err)
	}
	defer held.release()

	// Attach: poll true ends the wait at once, no lock taken.
	lock, attached, err := c.acquireDaemonLock("start.lock", 5*time.Second, time.Minute, "fp", func() bool { return true })
	if err != nil || !attached || lock != nil {
		t.Fatalf("attach acquire: lock=%v attached=%v err=%v, want attached with no lock", lock, attached, err)
	}

	// No attach: bounded timeout, holder undisturbed.
	t0 := time.Now()
	lock, attached, err = c.acquireDaemonLock("start.lock", 300*time.Millisecond, time.Minute, "fp", func() bool { return false })
	if err == nil || attached || lock != nil {
		t.Fatalf("contended acquire: lock=%v attached=%v err=%v, want a timeout error", lock, attached, err)
	}
	if elapsed := time.Since(t0); elapsed > 3*time.Second {
		t.Errorf("contended acquire took %v, want bounded near the 300ms wait", elapsed)
	}
	if _, err := os.Stat(filepath.Join(c.dir(), "start.lock")); err != nil {
		t.Errorf("the holder's lock must survive a waiter's timeout: %v", err)
	}
}

// A crashed holder's lock (dead pid) is broken without waiting
// for the stale bound; so is a lock far older than any legitimate
// hold, even with a live pid. Release is token-checked: the old
// owner's release must not delete the new owner's lock.
func TestDaemonLockStaleBreaking(t *testing.T) {
	c, _ := testXtendDaemonClient(t)

	// Dead owner pid (999999, as in the other daemon tests),
	// lock a few seconds old: broken at once.
	writeDaemonLockFile(t, c, "start.lock", daemonLockOwner{PID: 999999, Token: "dead-owner"}, 10*time.Second)
	lock, attached, err := c.acquireDaemonLock("start.lock", 5*time.Second, time.Hour, "fp", nil)
	if err != nil || attached {
		t.Fatalf("acquire over dead owner's lock: attached=%v err=%v", attached, err)
	}
	lock.release()

	// Live owner pid but older than the stale bound: broken.
	path := writeDaemonLockFile(t, c, "start.lock", daemonLockOwner{PID: os.Getpid(), Token: "old-owner"}, 10*time.Second)
	lock, attached, err = c.acquireDaemonLock("start.lock", 5*time.Second, time.Second, "fp", nil)
	if err != nil || attached {
		t.Fatalf("acquire over stale lock: attached=%v err=%v", attached, err)
	}
	// The displaced owner's release must not remove our lock.
	(&daemonFileLock{path: path, token: "old-owner"}).release()
	if _, err := os.Stat(path); err != nil {
		t.Errorf("old owner's release deleted the new owner's lock: %v", err)
	}
	lock.release()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("release must remove our own lock")
	}

	// Fresh lock with a live owner: never broken early.
	writeDaemonLockFile(t, c, "start.lock", daemonLockOwner{PID: os.Getpid(), Token: "live-owner"}, 0)
	if _, _, err := c.acquireDaemonLock("start.lock", 300*time.Millisecond, time.Hour, "fp", nil); err == nil {
		t.Fatal("a fresh lock with a live owner must not be broken")
	}
}

// ensureRunning attaches to a daemon another process spawns
// while it waits on the start lock — no second spawn (javaExe is
// bogus, so any spawn attempt would fail), no 60s nonce wait.
func TestDaemonEnsureRunningAttachesToConcurrentSpawn(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	c.javaExe = "nonexistent-java-binary-xyz"
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := fakeDaemon(t, "", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	// Another process holds the start lock and is mid-spawn.
	held, _, err := c.acquireDaemonLock("start.lock", time.Second, time.Minute, fp, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"other-process"}`, port, fp)
		_ = os.WriteFile(c.stateFile(), []byte(state), 0644)
		// The other process keeps holding the lock a while
		// longer: attach must not wait for its release.
		time.Sleep(2 * time.Second)
		held.release()
	}()

	t0 := time.Now()
	started, err := c.ensureRunning(fp)
	if err != nil {
		t.Fatalf("ensureRunning must attach to the concurrent spawn: %v", err)
	}
	if started {
		t.Error("ensureRunning must report started=false when it attached")
	}
	if elapsed := time.Since(t0); elapsed > 5*time.Second {
		t.Errorf("attach took %v, want well under the old 60s nonce wait", elapsed)
	}
}

// Two concurrent start() calls on a running-but-cold daemon run
// exactly one warmup compile between them: the second attaches
// to the first's warmup instead of queueing a duplicate.
func TestDaemonConcurrentStartWarmsOnce(t *testing.T) {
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
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"n1"}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	warms := make([]bool, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Separate client values, same daemon dir: two
			// processes, as far as the lockfiles can tell.
			cc := *c
			_, warms[i], errs[i] = cc.start([]string{"/fake/xbase.lib.jar"}, "")
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("concurrent start %d: %v", i, errs[i])
		}
		if !warms[i] {
			t.Errorf("concurrent start %d must report warm", i)
		}
	}
	compiles := 0
	for _, l := range *lines {
		if l == "COMPILE" {
			compiles++
		}
	}
	if compiles != 1 {
		t.Errorf("two concurrent starts sent %d warmup COMPILEs, want exactly 1", compiles)
	}
}

// stoppableDaemon is a fake daemon whose STOP reply is delayed
// (modelling a STOP queued behind a running compile/warmup in
// the single-threaded accept loop) and which then exits: the
// listener closes after answering STOP.
func stoppableDaemon(t *testing.T, stopDelay time.Duration) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 65536)
			n, _ := conn.Read(buf)
			if strings.Contains(string(buf[:n]), "STOP") {
				time.Sleep(stopDelay)
				fmt.Fprintf(conn, "EXIT 0 0\n")
				conn.Close()
				ln.Close()
				return
			}
			fmt.Fprintf(conn, "EXIT 0 0\n")
			conn.Close()
		}
	}()
	return ln
}

// stop() against a busy daemon: a too-short budget must NOT
// delete the state file (the old orphan bug) — it reports the
// failure and keeps the state, and a later stop with a real
// budget reaches the same daemon and stops it.
func TestDaemonStopBusyKeepsStateThenLaterStopWorks(t *testing.T) {
	oldStop := daemonStopTimeout
	t.Cleanup(func() { daemonStopTimeout = oldStop })

	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln := stoppableDaemon(t, 2*time.Second)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"n1"}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}

	daemonStopTimeout = 800 * time.Millisecond
	if err := c.stop(); err == nil {
		t.Fatal("stop with a budget shorter than the daemon's busy time must report failure")
	}
	if _, err := os.Stat(c.stateFile()); err != nil {
		t.Fatalf("state file must be kept when stop times out (else the daemon is orphaned): %v", err)
	}

	daemonStopTimeout = 10 * time.Second
	if err := c.stop(); err != nil {
		t.Fatalf("later stop must reach the kept daemon: %v", err)
	}
	if _, err := os.Stat(c.stateFile()); !os.IsNotExist(err) {
		t.Error("state file must be removed after a successful stop")
	}
}

// stop() with a stale state file (daemon dead) clears it and
// succeeds: already stopped is stopped.
func TestDaemonStopStaleStateClears(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := `{"version":1,"port":1,"pid":9999,"fingerprint":"fp","startedUnix":1700000000,"nonce":"n1"}`
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	if err := c.stop(); err != nil {
		t.Fatalf("stop of a dead daemon must succeed: %v", err)
	}
	if _, err := os.Stat(c.stateFile()); !os.IsNotExist(err) {
		t.Error("stale state file must be cleared")
	}
}

// stop() issued while another process is mid-spawn waits on the
// start lock, then stops the daemon that spawn produced —
// instead of seeing no state, reporting "stopped", and leaving
// the fresh daemon running.
func TestDaemonStopDuringSpawn(t *testing.T) {
	c, _ := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln := stoppableDaemon(t, 0)
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	held, _, err := c.acquireDaemonLock("start.lock", time.Second, time.Minute, fp, nil)
	if err != nil {
		t.Fatal(err)
	}
	stopErr := make(chan error, 1)
	go func() { stopErr <- c.stop() }()
	// The spawn finishes and releases the lock; stop must then
	// find the state and stop that daemon.
	time.Sleep(300 * time.Millisecond)
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000,"nonce":"n1"}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	held.release()

	select {
	case err := <-stopErr:
		if err != nil {
			t.Fatalf("stop during spawn: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stop during spawn hung")
	}
	if _, err := os.Stat(c.stateFile()); !os.IsNotExist(err) {
		t.Error("the daemon spawned during stop must be stopped and its state removed")
	}
}

// spawnDaemon attaches to a foreign live daemon that appears
// while it waits, and kills its own duplicate JVM — instead of
// waiting out the 60s start timeout for its own nonce.
func TestDaemonSpawnAttachesToForeignDaemon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake java is a shell script")
	}
	c, dir := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "fake-java.pid")
	script := filepath.Join(dir, "fake-java.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho $$ > "+pidFile+"\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c.javaExe = script
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	ln, _ := fakeDaemon(t, "", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		time.Sleep(300 * time.Millisecond)
		state := fmt.Sprintf(`{"version":1,"port":%d,"pid":4321,"fingerprint":%q,"startedUnix":1700000000,"nonce":"foreign"}`, port, fp)
		_ = os.WriteFile(c.stateFile(), []byte(state), 0644)
	}()

	t0 := time.Now()
	started, err := c.spawnDaemon(fp)
	if err != nil {
		t.Fatalf("spawnDaemon must attach to the foreign daemon: %v", err)
	}
	if started {
		t.Error("spawnDaemon must report started=false when it attached")
	}
	if elapsed := time.Since(t0); elapsed > 5*time.Second {
		t.Errorf("attach took %v, want well under the 60s start timeout", elapsed)
	}
	// Our duplicate JVM must be dead, not orphaned.
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for daemonProcessAlive(pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if daemonProcessAlive(pid) {
		t.Errorf("duplicate daemon JVM (pid %d) still alive after attach — orphaned", pid)
	}
}

// A daemon JVM that exits before listening fails the start fast
// instead of burning the whole 60s start timeout.
func TestDaemonSpawnEarlyExitFailsFast(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake java is a shell script")
	}
	c, dir := testXtendDaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "fake-java.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho boom >&2\nexit 3\n"), 0755); err != nil {
		t.Fatal(err)
	}
	c.javaExe = script
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	if _, err := c.spawnDaemon(fp); err == nil {
		t.Fatal("spawnDaemon with a JVM that exits at once must fail")
	} else if !strings.Contains(err.Error(), "exited before listening") {
		t.Errorf("spawn error = %v, want the early-exit diagnosis", err)
	}
	if elapsed := time.Since(t0); elapsed > 5*time.Second {
		t.Errorf("early-exit spawn took %v, want fast failure", elapsed)
	}
}
