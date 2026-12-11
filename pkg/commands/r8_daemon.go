// R8 daemon client — the warm-JVM R8 shrinker, on the generic
// compiler-daemon infrastructure (see compiler_daemon.go).
//
// A cold cache-miss build pays a fresh JVM plus R8 class loading
// and C1 compilation of R8's own code for every shrink. T1
// estimated the warm-JVM saving at ~0.25s (JVM+R8 load with zero
// program classes) and left a naive daemon unbuilt; the T7
// harness measured the real number on the captured XtendTest
// merged jar with the build's exact r8.args: 5.5-5.9s as a cold
// capped spawn, 2.1-2.9s as a repeat run inside one warm capped
// JVM. R8 re-parses android.jar and the classpath either way
// (no mode keeps the library model in memory) — the saving is
// R8's own code staying loaded and JIT-compiled, and it is
// ~3s sandbox on every edit-build. Output jar and mapping were
// byte-identical across cold, warm capped and warm full-tiered
// runs. The daemon (aixfy-daemon-tools/.../AixfyR8Daemon.java)
// keeps one JVM hot across builds, serving COMPILE requests
// over a loopback TCP socket and running each shrink in-process
// through the public R8 library API (R8Command.parse + R8.run)
// with the exact arguments the cold path passes — the r8.args
// file execR8 already writes.
//
// This file is only the R8 plug: the tool value, the enablement
// check, and the warmup shrink. The protocol, lifecycle,
// fingerprint, state file and fallback all live in
// compiler_daemon.go and are shared with the
// Kotlin/Xtend/javac/D8 daemons.
//
// Why a SEPARATE daemon process, not the D8 daemon's JVM (same
// d8.jar): the rule is one daemon per tool, and R8's heap and
// worker threads are sized for a shrink — sharing would make a
// dex run queue behind a shrink in the single-threaded handler
// and vice versa. A separate process keeps each tool's
// classpath exactly as its cold spawn (daemon-tools jar +
// d8.jar), so warm-vs-cold can only differ by JVM reuse — which
// the pin checks prove. R8 needs no per-request environment
// (the cold path passes env nil), so unlike the javac daemon
// this one serves any project with no restart rule beyond the
// jar fingerprint.
//
// Enablement: on by default on Android (GOOS=android), where
// shrink builds hurt most and rebuilds are frequent; off by
// default on desktop — the user declined warm daemons on
// desktop 2026-12-08. AIXFY_R8_DAEMON=1 forces it on anywhere.
// --no-daemon / AIXFY_NO_DAEMON=1 forces it off anywhere (the
// flag wins over the env opt-in).
package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// r8DaemonState is the R8 daemon's state file record — the
// generic state type, aliased so callers keep a per-tool name.
type r8DaemonState = compilerDaemonState

// r8DaemonClient is the R8 daemon's client — the generic
// client instantiated with the R8 tool value.
type r8DaemonClient = compilerDaemonClient

// r8DaemonTool is the R8 plug into the generic daemon client:
// its state dir, env var, token jar-id, daemon main class,
// spawn args and warmup shrink. The R8 daemon needs no
// --add-opens (the R8 library API is public): the cold spawn
// runs with fastJVMArgs (the capped JIT) only, and the daemon
// spawn carries the same JIT cap (daemonJITCapArgs — full-tiered
// warm runs measured barely better than cold).
var r8DaemonTool = compilerDaemonTool{
	Name:           "R8",
	DirName:        "r8-daemon",
	EnvVar:         "AIXFY_R8_DAEMON",
	TokenJarID:     jarsecurity.JarIDR8Daemon,
	MainClass:      "com.riaddeveloper.aixfy.daemon.AixfyR8Daemon",
	SpawnExtraArgs: daemonJITCapArgs,
	TempDir: func(fs *services.FileService) (string, error) {
		return r8TempDir(fs)
	},
	WarmupArgs: r8DaemonWarmupArgs,
}

func newR8DaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, daemonToolsJar string, r8Jar string) *r8DaemonClient {
	c := newCompilerDaemonClient(r8DaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, daemonToolsJar)
	c.extraClasspath = []string{r8Jar}
	return c
}

// r8DaemonEnabled reports whether R8 shrinks may use the warm
// daemon. noDaemon is the --no-daemon flag: it wins over
// everything.
func r8DaemonEnabled(noDaemon bool) bool {
	return compilerDaemonEnabled(r8DaemonTool, noDaemon)
}

// r8DaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func r8DaemonLogPath(fs *services.FileService) string {
	return compilerDaemonLogPath(r8DaemonTool, fs)
}

// tryR8DaemonCompile attempts one shrink through the warm
// daemon (see tryKotlinDaemonCompile for the return contract,
// which is the same here). argsFile is the r8.args file execR8
// wrote (the exact R8 arguments, one per line). A served shrink
// profiles as "r8 run (daemon)", so the "Where the time went"
// line shows which path served it; the cold caller skips its
// own profile step when the daemon served (see execR8).
func (bc *BuildCommand) tryR8DaemonCompile(daemonToolsJar string, r8Jar string, javaMajor int, argsFile string) (bool, error) {
	if !r8DaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	t0 := time.Now()
	client := newR8DaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, daemonToolsJar, r8Jar)
	// Announce a daemon start BEFORE the wait (see
	// daemonNeedsStart): the first build of the day starts the
	// daemon JVM and until now nothing said so — only the
	// generic 15s heartbeat. A warm daemon answers the dial, so
	// this stays silent on the fast path.
	announcedStart := client.daemonNeedsStart()
	if announcedStart {
		bc.lgr.Info("Starting the R8 compiler daemon — first shrink takes a while, later builds reuse it")
	}
	served, started, err := client.compile(argsFile)
	if !served {
		if err != nil {
			// The daemon timed out (wedged — its handler
			// never answered) and was killed; the cold
			// shrink below still runs, so this is a
			// warning, not a failure — but it must be loud.
			bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct R8 run", err))
		}
		return false, nil
	}
	if started && !announcedStart {
		// The daemon was (re)started after the pre-check — a
		// fingerprint change, or a daemon that died
		// mid-request — so the warm-up note still belongs here.
		bc.lgr.Info("R8 daemon started — warming up (first shrink is slower, later builds reuse it)")
	}
	bc.profile("r8 run (daemon)", t0)
	return true, err
}

// r8DaemonWarmupSource is the trivial file the start warmup
// shrinks: a bare class with one method, compiled at --release
// 8 so it carries no invokedynamic string concat (android.jar
// has no StringConcatFactory — R8 would fail the warmup on the
// missing class, verified in the harness).
const r8DaemonWarmupSource = `public class Warmup {
  public String greet(String name) {
    return "Hello " + name;
  }
}
`

// r8DaemonWarmupArgs builds the R8 warmup shrink: the trivial
// source, cold-compiled once with javac into a one-class jar
// (a ~1s one-time cost at start), shrunk against android.jar as
// the library so the warmup loads R8's hierarchy model and
// JIT-compiles the library-parsing code a real shrink spends
// its time in — a lib-less warmup would load almost nothing
// (and fail: java.lang.Object must resolve). classpath[0] is
// the android.jar path the start command resolved; without it
// the warmup cannot run and start reports the daemon running
// cold, exactly like a warmup failure anywhere else. The
// second argument is unused (only Kotlin has a kapt
// classpath).
func r8DaemonWarmupArgs(c *compilerDaemonClient, classpath []string, _ string) (string, error) {
	if len(classpath) == 0 || classpath[0] == "" {
		return "", fmt.Errorf("no android.jar known for the R8 warmup shrink")
	}
	androidJar := classpath[0]
	dir := c.warmupDir()
	srcDir := filepath.Join(dir, "src")
	classesDir := filepath.Join(dir, "classes")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(classesDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(srcDir, "Warmup.java")
	if err := os.WriteFile(srcPath, []byte(r8DaemonWarmupSource), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	// Cold javac, once, at --release 8 (see the source comment).
	// Through ProcessRunner, so on Android it takes the
	// jvm-runner javac path exactly like a cold build's javac.
	pr := &utils.ProcessRunner{LogCallback: c.logLine}
	if err := pr.RunExecutable(c.fs.JavacExe(), []string{"--release", "8", "-d", getShortPath(classesDir), getShortPath(srcPath)}, nil); err != nil {
		return "", fmt.Errorf("cannot compile the warmup source %s: %w", srcPath, err)
	}
	jarPath := filepath.Join(dir, "warmup.jar")
	if err := zipOneClass(jarPath, filepath.Join(classesDir, "Warmup.class"), "Warmup.class"); err != nil {
		return "", fmt.Errorf("cannot write the warmup jar %s: %w", jarPath, err)
	}
	rulesPath := filepath.Join(dir, "warmup.pro")
	if err := os.WriteFile(rulesPath, []byte("-keep class Warmup { *; }\n"), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup rules %s: %w", rulesPath, err)
	}
	argsFile := filepath.Join(dir, "r8.args")
	args := []string{
		"--classfile",
		"--lib", getShortPath(androidJar),
		"--release",
		"--output", getShortPath(filepath.Join(dir, "warmup-shrunk.jar")),
		"--pg-map-output", getShortPath(filepath.Join(dir, "warmup.mapping.txt")),
		"--pg-compat",
		"--pg-conf", getShortPath(rulesPath),
		getShortPath(jarPath),
	}
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}
