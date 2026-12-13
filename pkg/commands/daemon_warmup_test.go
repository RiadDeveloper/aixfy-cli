package commands

import (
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

// fakeWarmupToolTree lays down the smallest tool tree the
// realistic warmup resolves against: platform/android-<level>/
// android.jar (two levels, the higher must win) and runtime/
// jars including a legacy android-<level>.jar that must be
// excluded. Returns the tree root.
func fakeWarmupToolTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, p := range []string{
		"platform/android-35/android.jar",
		"platform/android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"runtime/annotations.jar",
		"runtime/android-36.jar",
		"runtime/notajar.txt",
	} {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func warmupTestClient(t *testing.T, tool compilerDaemonTool, root string) *compilerDaemonClient {
	t.Helper()
	fs, err := services.NewFileService(root, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	c := newCompilerDaemonClient(tool, fs, nil, nil, false, "java", 17, filepath.Join(root, "fake.jar"))
	c.dirOverride = filepath.Join(root, "daemon-state")
	return c
}

// TestWarmupRuntimeClasspath pins the realistic warmup's
// classpath shape: given jars first, then the highest bundled
// android.jar, then runtime/*.jar sorted — legacy
// runtime/android-<level>.jar excluded, no duplicates.
func TestWarmupRuntimeClasspath(t *testing.T) {
	root := fakeWarmupToolTree(t)
	c := warmupTestClient(t, kotlinDaemonTool, root)
	stdlib := filepath.Join(root, "kotlin-stdlib.jar")
	if err := os.WriteFile(stdlib, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	cp := warmupRuntimeClasspath(c, []string{stdlib, stdlib})
	var bases []string
	for _, p := range cp {
		bases = append(bases, filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p))
	}
	want := []string{
		filepath.Base(root) + "/kotlin-stdlib.jar",
		"android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"runtime/annotations.jar",
	}
	if strings.Join(bases, ",") != strings.Join(want, ",") {
		t.Fatalf("warmupRuntimeClasspath = %v, want %v", bases, want)
	}
	if !warmupHasRuntime(cp) {
		t.Fatal("warmupHasRuntime must see AndroidRuntime.jar")
	}
	// No tool tree: only the given jars come back, and the
	// realistic extra is skipped by its callers.
	bare := warmupTestClient(t, kotlinDaemonTool, t.TempDir())
	if cp := warmupRuntimeClasspath(bare, []string{stdlib}); len(cp) != 1 || warmupHasRuntime(cp) {
		t.Fatalf("bare tree classpath = %v, want just the given jar, no runtime", cp)
	}
}

// TestDaemonWarmupExtraRealisticArgs: the Kotlin/Xtend realistic
// extras compile a component-shaped source against the runtime
// classpath in their own args file, and are skipped entirely
// when the runtime jars do not resolve.
func TestDaemonWarmupExtraRealisticArgs(t *testing.T) {
	root := fakeWarmupToolTree(t)

	kc := warmupTestClient(t, kotlinDaemonTool, root)
	files, err := kotlinDaemonWarmupExtraArgs(kc, nil, "/fake/processor.jar")
	if err != nil || len(files) != 1 {
		t.Fatalf("kotlin extra = %v, %v; want one args file", files, err)
	}
	if !strings.HasSuffix(files[0], "kotlinc-real.args") {
		t.Errorf("kotlin extra args file = %q, want kotlinc-real.args", files[0])
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AndroidRuntime.jar", "android.jar", "--kapt-cp"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("kotlin extra args %q must contain %q", raw, want)
		}
	}
	src, err := os.ReadFile(filepath.Join(kc.warmupDir(), "Warmup.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "AndroidNonvisibleComponent") {
		t.Errorf("kotlin extra source must be component-shaped, got %q", src)
	}

	xc := warmupTestClient(t, xtendDaemonTool, root)
	files, err = xtendDaemonWarmupExtraArgs(xc, []string{"/fake/xbase.lib.jar"}, "")
	if err != nil || len(files) != 1 {
		t.Fatalf("xtend extra = %v, %v; want one args file", files, err)
	}
	if !strings.HasSuffix(files[0], "xtendc-real.args") {
		t.Errorf("xtend extra args file = %q, want xtendc-real.args", files[0])
	}
	raw, err = os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AndroidRuntime.jar", "/fake/xbase.lib.jar"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("xtend extra args %q must contain %q", raw, want)
		}
	}

	bare := warmupTestClient(t, kotlinDaemonTool, t.TempDir())
	if files, err := kotlinDaemonWarmupExtraArgs(bare, nil, ""); err != nil || files != nil {
		t.Errorf("kotlin extra without runtime = %v, %v; want nil, nil", files, err)
	}
	if files, err := xtendDaemonWarmupExtraArgs(bare, nil, ""); err != nil || files != nil {
		t.Errorf("xtend extra without runtime = %v, %v; want nil, nil", files, err)
	}
}

// TestJavacDaemonWarmupExtraDeepGate: the javac realistic extra
// runs only on an explicit start (deepWarmup) — a build's
// in-process background starter must not pay it overlapped with
// the live build. When it runs it is still -proc:none (never a
// processor run into the real project).
func TestJavacDaemonWarmupExtraDeepGate(t *testing.T) {
	root := fakeWarmupToolTree(t)
	c := warmupTestClient(t, javacDaemonTool, root)
	if files, err := javacDaemonWarmupExtraArgs(c, nil, ""); err != nil || files != nil {
		t.Fatalf("javac extra without deepWarmup = %v, %v; want nil, nil", files, err)
	}
	c.deepWarmup = true
	files, err := javacDaemonWarmupExtraArgs(c, nil, "")
	if err != nil || len(files) != 1 {
		t.Fatalf("javac extra with deepWarmup = %v, %v; want one args file", files, err)
	}
	if !strings.HasSuffix(files[0], "javac-real.args") {
		t.Errorf("javac extra args file = %q, want javac-real.args", files[0])
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-proc:none", "-cp", "AndroidRuntime.jar", "aixfy/warmup/Warmup.java"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("javac extra args %q must contain %q", raw, want)
		}
	}
	if strings.Contains(string(raw), "-processor") {
		t.Errorf("javac extra must never run the processor, got %q", raw)
	}
}

// TestWarmMarkerLandsBeforeExtras: the warm marker is recorded
// after the main warmup compile, BEFORE the extra preloads run
// — a build arriving during an extra queues behind that one
// compile and then compiles warm, instead of cold-if-not-warm
// sending it to a cold spawn. The extra hook observes the
// marker from inside start().
func TestWarmMarkerLandsBeforeExtras(t *testing.T) {
	c, _ := testDaemonClient(t)
	sawWarm := false
	extraRan := false
	c.tool.WarmupExtraArgs = func(c *compilerDaemonClient, classpath []string, kaptClasspath string) ([]string, error) {
		extraRan = true
		if st, err := c.readState(); err == nil {
			sawWarm = c.isWarm(st)
		}
		return nil, nil
	}
	fp, err := c.fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	ln, _ := fakeDaemon(t, "", "")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"port":%d,"pid":1234,"fingerprint":%q,"startedUnix":1700000000}`, port, fp)
	if err := os.WriteFile(c.stateFile(), []byte(state), 0644); err != nil {
		t.Fatal(err)
	}
	_, warm, err := c.start(nil, "")
	if err != nil || !warm {
		t.Fatalf("start = warm %v, err %v", warm, err)
	}
	if !extraRan {
		t.Fatal("extra warmup hook did not run")
	}
	if !sawWarm {
		t.Fatal("warm marker must land before the extra preloads run")
	}
}

// ensureDaemonWarmupJar reuses an existing warmup.jar beside
// an unchanged source (no cold javac spawn on every daemon
// restart), and rebuilds when the source changed or the jar
// is not a usable zip. The reuse leg needs no javac at all —
// the jar's bytes and mtime must be untouched; the rebuild
// legs skip without javac on PATH, like the other warmup
// tests.
func TestEnsureDaemonWarmupJarReuseAndRebuild(t *testing.T) {
	root := t.TempDir()
	c := warmupTestClient(t, d8DaemonTool, root)
	dir := filepath.Join(root, "warmup")
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Warmup.java"), []byte(d8DaemonWarmupSource), 0644); err != nil {
		t.Fatal(err)
	}
	classPath := filepath.Join(dir, "Warmup.class")
	if err := os.WriteFile(classPath, []byte("fake class bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	jarPath := filepath.Join(dir, "warmup.jar")
	if err := zipOneClass(jarPath, classPath, "Warmup.class"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(jarPath, old, old); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}

	got, err := ensureDaemonWarmupJar(c, dir, d8DaemonWarmupSource, nil)
	if err != nil {
		t.Fatalf("reuse: %v", err)
	}
	if got != jarPath {
		t.Errorf("reuse jar = %q, want %q", got, jarPath)
	}
	after, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("reuse rewrote warmup.jar — the cold javac spawn was not skipped")
	}
	if info, err := os.Stat(jarPath); err != nil || !info.ModTime().Equal(old) {
		t.Errorf("reuse touched warmup.jar mtime (err=%v) — the cold javac spawn was not skipped", err)
	}

	// Rebuild legs need a real javac.
	if _, err := exec.LookPath("javac"); err != nil {
		t.Skip("no javac on PATH — rebuild legs need the cold javac step")
	}
	// Truncated jar beside an unchanged source: rebuilds
	// instead of failing every later warmup.
	if err := os.WriteFile(jarPath, []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureDaemonWarmupJar(c, dir, d8DaemonWarmupSource, nil); err != nil {
		t.Fatalf("rebuild truncated jar: %v", err)
	}
	if !warmupJarUsable(jarPath) {
		t.Error("truncated warmup.jar was not rebuilt into a usable jar")
	}
	// Changed source (a new binary's warmup source): rebuilds
	// and rewrites the source file.
	newSource := strings.Replace(d8DaemonWarmupSource, "Hello ", "Hi ", 1)
	if _, err := ensureDaemonWarmupJar(c, dir, newSource, nil); err != nil {
		t.Fatalf("rebuild changed source: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(srcDir, "Warmup.java"))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != newSource {
		t.Error("changed warmup source was not rewritten")
	}
	if !warmupJarUsable(jarPath) {
		t.Error("warmup.jar not usable after source-change rebuild")
	}
}
