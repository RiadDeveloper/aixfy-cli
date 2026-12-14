package commands

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// R8 daemon tests (T7) — mirror the D8 daemon tests
// (d8_daemon_test.go): the client is the generic one
// (compiler_daemon.go) instantiated with the R8 tool value, so
// these tests pin the R8 plug (env var, jars, warmup args)
// while the shared protocol/lifecycle behaviour is covered by
// the other suites. fakeDaemon / hungDaemon live in
// kotlin_daemon_test.go and are shared.

func testR8DaemonClient(t *testing.T) (*r8DaemonClient, string) {
	t.Helper()
	dir := t.TempDir()
	toolsJar := filepath.Join(dir, "fake-daemon-tools.jar")
	if err := os.WriteFile(toolsJar, []byte("fake jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	r8Jar := filepath.Join(dir, "fake-d8.jar")
	if err := os.WriteFile(r8Jar, []byte("fake r8 jar bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	c := newR8DaemonClient(fs, nil, nil, false, "java", 17, toolsJar, r8Jar)
	c.dirOverride = filepath.Join(dir, "daemon")
	return c, dir
}

func TestR8DaemonEnabled(t *testing.T) {
	// Default-on everywhere (desktop and Android): with no
	// config and no env, the daemon is on. Isolate the config
	// so a developer machine's `aixfy daemon disable` cannot
	// leak in.
	daemonConfigPathOverride = filepath.Join(t.TempDir(), "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	t.Setenv("AIXFY_R8_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	os.Unsetenv("AIXFY_R8_DAEMON")
	os.Unsetenv("AIXFY_NO_DAEMON")
	if !r8DaemonEnabled(false) {
		t.Error("daemon should be on by default")
	}
	t.Setenv("AIXFY_R8_DAEMON", "0")
	if r8DaemonEnabled(false) {
		t.Error("AIXFY_R8_DAEMON=0 should turn the daemon off")
	}
	t.Setenv("AIXFY_R8_DAEMON", "1")
	if !r8DaemonEnabled(false) {
		t.Error("AIXFY_R8_DAEMON=1 should force the daemon on")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if r8DaemonEnabled(false) {
		t.Error("AIXFY_NO_DAEMON=1 should win over everything")
	}
	t.Setenv("AIXFY_R8_DAEMON", "")
	t.Setenv("AIXFY_NO_DAEMON", "")
	if r8DaemonEnabled(true) {
		t.Error("--no-daemon should force the daemon off")
	}
	// The other tools' env vars must not enable the R8 daemon:
	// one daemon per tool, each with its own env var. The D8
	// env var especially must not: same jar, different daemon.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	t.Setenv("AIXFY_XTEND_DAEMON", "1")
	t.Setenv("AIXFY_JAVAC_DAEMON", "1")
	t.Setenv("AIXFY_D8_DAEMON", "1")
	if r8DaemonEnabled(false) {
		t.Error("the Kotlin/Xtend/javac/D8 opt-ins must not enable the R8 daemon")
	}
}

func TestR8DaemonFingerprintChangesWithEitherJar(t *testing.T) {
	c, dir := testR8DaemonClient(t)
	fp1, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fp1, "+") {
		t.Fatalf("fingerprint %q must cover both jars (tools + d8.jar)", fp1)
	}
	// Changing the d8.jar (the R8 engine) must change it.
	if err := os.WriteFile(filepath.Join(dir, "fake-d8.jar"), []byte("fake r8 jar bytes v2, longer"), 0644); err != nil {
		t.Fatal(err)
	}
	fp2, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp2 == fp1 {
		t.Fatal("fingerprint must change when d8.jar changes")
	}
	// Changing the daemon-tools jar (the server) must too.
	if err := os.WriteFile(filepath.Join(dir, "fake-daemon-tools.jar"), []byte("fake jar bytes v2, longer"), 0644); err != nil {
		t.Fatal(err)
	}
	fp3, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if fp3 == fp2 {
		t.Fatal("fingerprint must change when the daemon-tools jar changes")
	}
}

func TestR8DaemonCompileViaFakeDaemon(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, lines := fakeDaemon(t, "Info: unmatched rule\n", "")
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
	served, err := c.compile("/tmp/fake-r8.args", nil)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if !served {
		t.Fatal("warm fake daemon should have served the compile")
	}
	joined := strings.Join(*lines, "\n")
	if !strings.Contains(joined, "COMPILE") || !strings.Contains(joined, "ARGS /tmp/fake-r8.args") {
		t.Errorf("daemon request lines = %q", joined)
	}
}

func TestR8DaemonCompileErrorFallsBackToCold(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := fakeDaemon(t, "", "bad token")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	// The ERROR reply makes compile restart the daemon once; the
	// restart spawns "java" with fake jars and cannot serve, so
	// the result is served=false (fall back to cold), never a
	// build failure. Point javaExe at a missing binary so the
	// spawn fails fast instead of booting a JVM on fake jars.
	c.javaExe = filepath.Join(t.TempDir(), "no-such-java")
	// Cold-if-not-warm: only a warm daemon serves.
	c.markWarm(&compilerDaemonState{Fingerprint: fp})
	served, err := c.compile("/tmp/fake-r8.args", nil)
	if served {
		t.Fatal("an ERROR reply must not count as served")
	}
	if err != nil {
		t.Fatalf("compile error path must fall back, not fail: %v", err)
	}
}

func TestR8DaemonStopAndStatusWhenNotRunning(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	if err := c.stop(); err != nil {
		t.Fatalf("stop with no daemon must be a no-op: %v", err)
	}
	if _, _, _, _, err := c.status(); err == nil {
		t.Fatal("status with no daemon must error (not running)")
	}
}

func TestR8DaemonStartWarmsFakeDaemon(t *testing.T) {
	if _, err := exec.LookPath("javac"); err != nil {
		t.Skip("no javac on PATH — the R8 warmup cold-compiles its one-class input jar")
	}
	c, dir := testR8DaemonClient(t)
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
	androidJar := filepath.Join(dir, "android.jar")
	if err := os.WriteFile(androidJar, []byte("fake android.jar"), 0644); err != nil {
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
	started, warm, err := c.start([]string{androidJar}, "")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !warm {
		t.Fatal("start must warm a running-but-cold daemon")
	}
	// One warmup shrink + two strip-service preload passes
	// (WarmupExtraArgs: ASM loads on the first, runs warm on the
	// second — see r8DaemonWarmupStripArgs).
	if countCompiles() != 3 {
		t.Fatalf("start must send one warmup shrink + two strip preloads, got %d COMPILEs", countCompiles())
	}
	argsLine := ""
	stripArgs := 0
	for _, l := range *lines {
		if strings.HasPrefix(l, "ARGS ") {
			if strings.HasSuffix(l, "strip-warmup.args") {
				stripArgs++
			} else if argsLine == "" {
				argsLine = l
			}
		}
	}
	if stripArgs != 2 {
		t.Errorf("start must send exactly two strip preload requests, got %d", stripArgs)
	}
	if !strings.Contains(argsLine, "warmup") || !strings.HasSuffix(argsLine, "r8.args") {
		t.Errorf("warmup ARGS must point at the warmup args file, got %q", argsLine)
	}
	if _, err := os.Stat(c.warmFile()); err != nil {
		t.Fatalf("warm marker missing after start: %v", err)
	}
	// The warmup args file itself must be a real R8 invocation:
	// --classfile, --lib android.jar, --pg-conf, --output, and
	// the warmup jar.
	raw, err := os.ReadFile(filepath.Join(c.warmupDir(), "r8.args"))
	if err != nil {
		t.Fatalf("warmup args file missing: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"--classfile", "--lib", "android.jar", "--pg-compat", "--pg-conf", "--pg-map-output", "--output", "warmup.jar"} {
		if !strings.Contains(content, want) {
			t.Errorf("warmup args file %q must contain %q", content, want)
		}
	}
	started, warm, err = c.start([]string{androidJar}, "")
	if err != nil {
		t.Fatalf("second start: %v", err)
	}
	if started || !warm {
		t.Errorf("second start = started=%v warm=%v, want started=false warm=true", started, warm)
	}
	if countCompiles() != 3 {
		t.Fatalf("second start must not send another COMPILE, got %d total", countCompiles())
	}
}

// The warmup shrink needs android.jar as its library (a lib-less
// shrink fails on the missing java.lang.Object): no classpath
// means a loud warmup error, not a silently cold daemon.
func TestR8DaemonWarmupNeedsAndroidJar(t *testing.T) {
	c, _ := testR8DaemonClient(t)
	if _, err := r8DaemonWarmupArgs(c, nil, ""); err == nil {
		t.Fatal("warmup without android.jar must error")
	}
}
