package commands

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Warm strip service tests: the strip passes ride the live R8
// daemon (compileWarmOnly) — warm, or just spawned with no
// warmup in flight — never start it, never queue behind a
// warmup, and the daemon fingerprint covers the strip class
// directory.

func TestCompileWarmOnlyWarmServesWithCallerLog(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, lines := fakeDaemon(t, "Dropped kotlin.Metadata from 3 classes: 10 -> 9 bytes\n", "")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	var got []string
	served, err := c.compileWarmOnly("/tmp/strip.args", time.Minute, func(line string) { got = append(got, line) })
	if err != nil {
		t.Fatalf("compileWarmOnly: %v", err)
	}
	if !served {
		t.Fatal("a warm daemon must serve the strip")
	}
	if len(got) != 1 || !strings.Contains(got[0], "Dropped kotlin.Metadata") {
		t.Errorf("strip output must go to the caller's logFn, got %v", got)
	}
	found := false
	for _, l := range *lines {
		if l == "ARGS /tmp/strip.args" {
			found = true
		}
	}
	if !found {
		t.Errorf("daemon never saw the strip args file; lines: %v", *lines)
	}
}

func TestCompileWarmOnlyLiveNotWarmServes(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 0, "")
	defer ln.Close()
	// Running but NOT warm, no warmup in flight (this build's
	// prefetch just spawned it): the strip is its first
	// request instead of a cold JVM spawn, and the shrink
	// right after finds the JVM up.
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, false)

	served, err := c.compileWarmOnly("/tmp/strip.args", time.Minute, nil)
	if err != nil {
		t.Fatalf("compileWarmOnly: %v", err)
	}
	if !served {
		t.Error("a live not-warm daemon must serve the strip as its first request")
	}
	if got := compiles.Load(); got != 1 {
		t.Errorf("daemon saw %d requests, want exactly 1", got)
	}
}

func TestCompileWarmOnlyWarmupInFlightNeverQueues(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, compiles := countingDaemon(t, 0, "")
	defer ln.Close()
	// Not warm AND a warmup shrink is running in it: queueing
	// the strip behind that warmup loses to the cold spawn.
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, false)
	lock := fmt.Sprintf(`{"pid":%d,"token":"t","startedUnixNano":1}`, os.Getpid())
	if err := os.WriteFile(filepath.Join(c.dir(), "warmup.lock"), []byte(lock), 0644); err != nil {
		t.Fatal(err)
	}

	served, err := c.compileWarmOnly("/tmp/strip.args", time.Minute, nil)
	if err != nil {
		t.Fatalf("compileWarmOnly: %v", err)
	}
	if served {
		t.Error("a daemon busy warming up must not serve the strip")
	}
	if got := compiles.Load(); got != 0 {
		t.Errorf("strip queued %d requests behind warmup, want 0", got)
	}
}

func TestCompileWarmOnlyDaemonErrorFallsBackCold(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// The daemon reports a strip failure as ERROR (transport), so
	// the cold spawn reproduces it loudly.
	ln, compiles := countingDaemon(t, 0, "strip failed: boom")
	defer ln.Close()
	writeDaemonState(t, c, ln.Addr().(*net.TCPAddr).Port, fp, true)

	served, err := c.compileWarmOnly("/tmp/strip.args", time.Minute, nil)
	if err != nil {
		t.Fatalf("compileWarmOnly: %v", err)
	}
	if served {
		t.Error("an ERROR reply must fall back to the cold strip")
	}
	if got := compiles.Load(); got != 1 {
		t.Errorf("daemon saw %d requests, want exactly 1 (no retry)", got)
	}
}

// The R8 daemon fingerprint must cover the strip class directory
// (tools/strip-debug/ rides its classpath): replacing a class
// file inside it changes the fingerprint, so a stale daemon can
// never serve strips with old bytecode.
func TestDaemonFingerprintCoversClassDirectory(t *testing.T) {
	c, dir := testR8DaemonClient(t)
	classDir := filepath.Join(dir, "strip-debug")
	if err := os.MkdirAll(classDir, 0755); err != nil {
		t.Fatal(err)
	}
	classFile := filepath.Join(classDir, "StripDebug.class")
	if err := os.WriteFile(classFile, []byte("class bytes v1"), 0644); err != nil {
		t.Fatal(err)
	}
	c.extraClasspath = append(c.extraClasspath, classDir)

	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	// Same size, different bytes, newer mtime: the fingerprint
	// cache must not serve the old fingerprint.
	if err := os.WriteFile(classFile, []byte("class bytes v2"), 0644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(classFile, future, future); err != nil {
		t.Fatal(err)
	}
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp2 == fp1 {
		t.Error("fingerprint must change when a class file in the strip directory changes")
	}
	// A new file in the directory changes it too.
	if err := os.WriteFile(filepath.Join(classDir, "StripDebug$1.class"), []byte("inner"), 0644); err != nil {
		t.Fatal(err)
	}
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp3 == fp2 {
		t.Error("fingerprint must change when a class file is added to the strip directory")
	}
}
