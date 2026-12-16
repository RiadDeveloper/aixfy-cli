// Xtend daemon client — the warm-JVM Xtend compiler, on the
// generic compiler-daemon infrastructure (see
// compiler_daemon.go).
//
// A cold Xtend build pays a fresh JVM plus the Xtext/Xbase/EMF/
// Guice engine class loading on every build (~4.5s of the
// XtendTest build in the sandbox, 12.1s on the phone for one
// source file — almost all of it JVM start + compiler init, not
// compilation). The daemon (aixfy-xtend-compiler/.../
// AixfyXtendDaemon.kt) keeps one JVM hot across builds: it loads
// the engine once, then serves COMPILE requests over a loopback
// TCP socket, running each compile in-process through the exact
// same AixfyXtendDriver.run the cold path runs, with the exact
// same args file — so a daemon compile and a cold compile
// produce byte-identical output.
//
// This file is only the Xtend plug: the tool value, the
// enablement check, and the warmup compile. The protocol,
// lifecycle, fingerprint, state file and fallback all live in
// compiler_daemon.go and are shared with the Kotlin daemon (and
// later javac/D8).
//
// Why a SEPARATE daemon process, not one shared JVM with the
// Kotlin daemon: the two compiler classpaths bundle conflicting
// copies of the same classes — both carry kotlin-stdlib 2.4.21,
// and the Xtend engine adds its own Guava 33.4.0 / Guice 7.0.0 —
// so a shared classpath would resolve same-named classes
// first-wins across the jars. Unprovable, and a regression risk
// to the proven Kotlin daemon. A separate process keeps the
// Xtend daemon's classpath exactly as its cold spawn (driver +
// engine jar), so warm-vs-cold can only differ by JVM
// reuse — which the pin checks prove. The daemon serves any
// project: every compile input arrives in the args file, so the
// daemon JVM needs no per-project environment.
//
// Enablement: on by default everywhere (desktop and
// Android) since 2026-12-14. AIXFY_XTEND_DAEMON=0 turns
// just this daemon off per shell; --no-daemon /
// AIXFY_NO_DAEMON=1 / `aixfy daemon disable` turn every
// daemon off (see daemon_config.go for the precedence).
package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
)

// xtendDaemonState is the Xtend daemon's state file record — the
// generic state type, aliased so callers keep a per-tool name.
type xtendDaemonState = compilerDaemonState

// xtendDaemonClient is the Xtend daemon's client — the generic
// client instantiated with the Xtend tool value.
type xtendDaemonClient = compilerDaemonClient

// xtendDaemonTool is the Xtend plug into the generic daemon
// client: its state dir, env var, token jar-id, daemon main
// class, spawn args and warmup compile. The Xtend engine needs
// no --add-opens (unlike Kotlin's kapt): the cold spawn runs
// with fastJVMArgs + -Djava.io.tmpdir only, and the daemon spawn
// mirrors that exactly, JIT cap included (daemonJITCapArgs).
var xtendDaemonTool = compilerDaemonTool{
	Name:               "Xtend",
	WarmCompileTimeout: 3 * time.Minute,
	DirName:            "xtend-daemon",
	EnvVar:             "AIXFY_XTEND_DAEMON",
	TokenJarID:         jarsecurity.JarIDXtendDriver,
	MainClass:          "com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendDaemonKt",
	SpawnExtraArgs:     daemonJITCapArgs,
	TempDir: func(fs *services.FileService) (string, error) {
		return xtendTempDir(fs)
	},
	WarmupArgs:      xtendDaemonWarmupArgs,
	WarmupExtraArgs: xtendDaemonWarmupExtraArgs,
}

// newXtendDaemonClient takes the full AixfyXtend classpath
// (signed driver first, unsigned engine jar after —
// LibService.AixfyXtendClasspath): the driver is the daemon
// jar, the engine jar rides extraClasspath so the spawn -cp
// and the daemon fingerprint cover every jar the daemon runs.
// An empty classpath builds the stop/status client.
func newXtendDaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, classpath []string) *xtendDaemonClient {
	jar := ""
	if len(classpath) > 0 {
		jar = classpath[0]
	}
	c := newCompilerDaemonClient(xtendDaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, jar)
	if len(classpath) > 1 {
		c.extraClasspath = append([]string(nil), classpath[1:]...)
	}
	return c
}

// xtendDaemonEnabled reports whether Xtend builds may use the
// warm daemon. noDaemon is the --no-daemon flag: it wins over
// everything.
func xtendDaemonEnabled(noDaemon bool) bool {
	return compilerDaemonEnabled(xtendDaemonTool, noDaemon)
}

// xtendDaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func xtendDaemonLogPath(fs *services.FileService) string {
	return compilerDaemonLogPath(xtendDaemonTool, fs)
}

// xtendDaemonWarmupSource is the trivial file the start warmup
// compiles: a bare class with one string-template method, so the
// compile loads the Xtext parser, the linker, the template
// compiler and the Java code generator without doing real work.
// The warmup classpath must carry the two Xtend runtime
// libraries (xbase.lib + xtend.lib) — without them the engine
// fails every file with "Couldn't find the mandatory library
// 'org.eclipse.xtext.xbase.lib'".
const xtendDaemonWarmupSource = `class Warmup {
  def String greet(String name) {
    '''Hello «name»'''
  }
}
`

// xtendDaemonWarmupArgs builds the Xtend warmup compile: the
// trivial source plus the args file the daemon compiles, under
// the daemon's warmup dir. classpath is the warmup compile's
// classpath (the two Xtend runtime libraries, resolved by the
// caller — LibService.XtendRuntimeJars for `xtend-daemon start`);
// the second argument is unused (only Kotlin has a kapt
// classpath).
// xtendDaemonWarmupRealSource is the realistic extra warmup's
// component-shaped source (see daemon_warmup.go): a
// DesignerComponent extending AndroidNonvisibleComponent with
// SimpleFunctions and an Xtend list literal, so the engine loads
// the MIT hierarchy and the xbase runtime the trivial warmup
// only grazes.
const xtendDaemonWarmupRealSource = `package aixfy.warmup

import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer

@DesignerComponent(version=1, description="warmup", iconName="icon.png")
class Warmup extends AndroidNonvisibleComponent {
  new(ComponentContainer container) {
    super(container.$form())
  }

  @SimpleFunction(description="warmup")
  def String greet(String name) {
    val items = #["one", "two", "three"]
    return "Hello, " + name + items.size
  }

  @SimpleFunction(description="warmup")
  def int add(int a, int b) {
    return a + b
  }
}
`

func xtendDaemonWarmupArgs(c *compilerDaemonClient, classpath []string, kapt string) (string, error) {
	return xtendDaemonWarmupArgsShape(c, classpath, kapt, false)
}

// xtendDaemonWarmupExtraArgs builds the realistic extra warmup
// (see daemon_warmup.go), sent after the warm marker lands.
// Skipped (nil, nil) when the runtime jars do not resolve.
func xtendDaemonWarmupExtraArgs(c *compilerDaemonClient, classpath []string, kapt string) ([]string, error) {
	if !warmupHasRuntime(warmupRuntimeClasspath(c, classpath)) {
		return nil, nil
	}
	f, err := xtendDaemonWarmupArgsShape(c, classpath, kapt, true)
	if err != nil {
		return nil, err
	}
	return []string{f}, nil
}

func xtendDaemonWarmupArgsShape(c *compilerDaemonClient, classpath []string, _ string, real bool) (string, error) {
	dir := c.warmupDir()
	srcDir := filepath.Join(dir, "src")
	outDir := filepath.Join(dir, "classes")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(srcDir, "Warmup.xtend")
	src := xtendDaemonWarmupSource
	if real {
		classpath = warmupRuntimeClasspath(c, classpath)
		if warmupHasRuntime(classpath) {
			src = xtendDaemonWarmupRealSource
		}
	}
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	argsName := "xtendc.args"
	if real {
		argsName = "xtendc-real.args"
	}
	argsFile := filepath.Join(dir, argsName)
	args := []string{
		"--cp", strings.Join(shortPaths(classpath), getCpSeparator()),
		"--encoding", "UTF-8",
		"--out", getShortPath(outDir),
		"--tempdir", getShortPath(dir),
		getShortPath(srcDir),
	}
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}
