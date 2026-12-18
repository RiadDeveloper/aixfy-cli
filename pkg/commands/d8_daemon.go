// D8 daemon client — the warm-JVM D8 dexer, on the generic
// compiler-daemon infrastructure (see compiler_daemon.go).
//
// A cold build pays a fresh JVM plus D8 class loading for every
// dex run (~1.0–1.3s in the sandbox, 4.8s on the phone — almost
// all of it JVM start + tool init, for a handful of classes).
// The daemon (aixfy-daemon-tools/.../AixfyD8Daemon.java) keeps
// one JVM hot across builds: it loads D8 once, then serves
// COMPILE requests over a loopback TCP socket, running each dex
// run in-process through the public D8 library API
// (D8Command.parse + D8.run) — with the exact same arguments
// the cold path passes on its command line, so a daemon dex run
// and a cold dex run produce byte-identical output.
//
// This file is only the D8 plug: the tool value, the enablement
// check, and the warmup compile. The protocol, lifecycle,
// fingerprint, state file and fallback all live in
// compiler_daemon.go and are shared with the Kotlin/Xtend/javac
// daemons.
//
// Why a SEPARATE daemon process, not one shared JVM with the
// javac daemon: the rule is one daemon per tool, and D8 is the
// reason for it — d8.jar is a fat jar bundling its own Guava
// and friends, and the cold spawn's classpath is exactly
// `-cp d8.jar`. A shared JVM would put d8.jar on javac's
// classpath (and the daemon-tools jar on D8's) for no benefit,
// and the D8 API's in-process behaviour is proven only on its
// own classpath. A separate process keeps each tool's
// classpath exactly as its cold spawn, so warm-vs-cold can only
// differ by JVM reuse — which the pin checks prove. D8 needs no
// per-request environment (the cold path passes env nil), so
// unlike the javac daemon this one serves any project with no
// restart rule beyond the jar fingerprint.
//
// Enablement: on by default everywhere (desktop and
// Android) since 2026-12-14. AIXFY_D8_DAEMON=0 turns
// just this daemon off per shell; --no-daemon /
// AIXFY_NO_DAEMON=1 / `aixfy daemon disable` turn every
// daemon off (see daemon_config.go for the precedence).
package commands

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// d8DaemonState is the D8 daemon's state file record — the
// generic state type, aliased so callers keep a per-tool name.
type d8DaemonState = compilerDaemonState

// d8DaemonClient is the D8 daemon's client — the generic client
// instantiated with the D8 tool value.
type d8DaemonClient = compilerDaemonClient

// d8DaemonTool is the D8 plug into the generic daemon client:
// its state dir, env var, token jar-id, daemon main class,
// spawn args and warmup compile. The D8 daemon needs no
// --add-opens (the D8 library API is public): the cold spawn
// runs with fastJVMArgs (the capped JIT) only, and the daemon
// spawn carries the same JIT cap (daemonJITCapArgs).
var d8DaemonTool = compilerDaemonTool{
	Name: "D8",
	// Dexing a big project on the phone legitimately runs
	// past the 3-minute default; queue wait is excluded.
	WarmCompileTimeout: 5 * time.Minute,
	DirName:            "d8-daemon",
	EnvVar:             "AIXFY_D8_DAEMON",
	TokenJarID:         jarsecurity.JarIDD8Daemon,
	MainClass:          "com.riaddeveloper.aixfy.daemon.AixfyD8Daemon",
	SpawnExtraArgs:     daemonJITCapArgs,
	TempDir: func(fs *services.FileService) (string, error) {
		return d8TempDir(fs)
	},
	WarmupArgs: d8DaemonWarmupArgs,
}

func newD8DaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, daemonToolsJar string, d8Jar string) *d8DaemonClient {
	c := newCompilerDaemonClient(d8DaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, daemonToolsJar)
	c.extraClasspath = []string{d8Jar}
	return c
}

// d8DaemonEnabled reports whether dex runs may use the warm
// daemon. noDaemon is the --no-daemon flag: it wins over
// everything.
func d8DaemonEnabled(noDaemon bool) bool {
	return compilerDaemonEnabled(d8DaemonTool, noDaemon)
}

// d8DaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func d8DaemonLogPath(fs *services.FileService) string {
	return compilerDaemonLogPath(d8DaemonTool, fs)
}

// tryD8DaemonCompile attempts one dex run through the daemon
// (see tryKotlinDaemonCompile for the return contract, which
// is the same here), under the serve-through-daemon policy. argsFile is the d8.args file the caller
// wrote (the exact D8 arguments, one per line). A served dex
// run profiles as "dex d8 run (daemon)", so the "Where the
// time went" line shows which path served it; the cold caller
// skips its own profile step when the daemon served (see
// execD8).
func (bc *BuildCommand) tryD8DaemonCompile(daemonToolsJar string, d8Jar string, javaMajor int, argsFile string, logFn func(string)) (bool, error) {
	if !d8DaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	t0 := time.Now()
	client := newD8DaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, daemonToolsJar, d8Jar)
	client.notice = bc.lgr.Info
	served, err := client.compileWithLog(argsFile, bc.detachedDaemonStarter(daemonToolD8), logFn)
	if !served {
		if err != nil {
			// The daemon timed out (wedged — its handler
			// never answered) and was killed; the cold
			// dex run below still runs, so this is a
			// warning, not a failure — but it must be loud.
			bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct dex run", err))
		}
		return false, nil
	}
	bc.profile("dex d8 run (daemon)", t0)
	return true, err
}

// d8DaemonWarmupSource is the trivial file the start warmup
// dexes: a bare class with one method, so the dex run loads
// D8's reader, desugar checks and dex writer without doing
// real work. It references only java.lang, so the warmup dex
// run needs no --lib at all (verified: D8 dexes it fine with
// no library jar) — and therefore the warmup needs no project
// config and no android.jar resolution.
const d8DaemonWarmupSource = `public class Warmup {
  public String greet(String name) {
    return "Hello " + name;
  }
}
`

// ensureDaemonWarmupJar returns the warmup input jar under
// dir, cold-compiling the trivial source with javac only when
// needed: an existing warmup.jar beside an unchanged source
// file is reused as-is. The class is a fixed trivial input
// (java.lang only), so bytes compiled by an older JDK stay a
// valid D8/R8 warmup input — re-spawning javac (~1s) on every
// daemon (re)start bought nothing. A missing/changed source
// (a new binary with a new warmup source) or a jar that is
// not a readable zip holding Warmup.class (a crash mid-write
// left it truncated) rebuilds, exactly like the old
// always-rebuild path. javacExtraArgs carries the tool's
// javac flags (R8: --release 8; D8: none).
func ensureDaemonWarmupJar(c *compilerDaemonClient, dir, source string, javacExtraArgs []string) (string, error) {
	srcDir := filepath.Join(dir, "src")
	srcPath := filepath.Join(srcDir, "Warmup.java")
	jarPath := filepath.Join(dir, "warmup.jar")
	if existing, err := os.ReadFile(srcPath); err == nil && string(existing) == source && warmupJarUsable(jarPath) {
		return jarPath, nil
	}
	classesDir := filepath.Join(dir, "classes")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(classesDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.WriteFile(srcPath, []byte(source), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	// Cold javac: the warmup input jar needs a real class file,
	// and there is no cheaper source for one. Through
	// ProcessRunner with an @argfile, exactly like a cold
	// build's javac: on Android JavacExe is the jvm-runner and
	// ProcessRunner marks the call --javac only from the @file
	// shape (process_runner_android.go). Passing "-d ..." as
	// bare argv made the runner read it as a java invocation,
	// reject -d and exit 1 — the phone's D8/R8 warmup failure
	// (2026-12-17), which then backed the daemon off.
	javacArgs := append(append([]string(nil), javacExtraArgs...), "-d", getShortPath(classesDir), getShortPath(srcPath))
	argsFile := filepath.Join(dir, "javac.args")
	if err := writeArgsFile(argsFile, javacArgs); err != nil {
		return "", fmt.Errorf("cannot write the warmup javac args file %s: %w", argsFile, err)
	}
	pr := &utils.ProcessRunner{LogCallback: c.logLine}
	if err := pr.RunExecutable(c.fs.JavacExe(), []string{"@" + getShortPath(argsFile)}, nil); err != nil {
		return "", fmt.Errorf("cannot compile the warmup source %s: %w", srcPath, err)
	}
	if err := zipOneClass(jarPath, filepath.Join(classesDir, "Warmup.class"), "Warmup.class"); err != nil {
		return "", fmt.Errorf("cannot write the warmup jar %s: %w", jarPath, err)
	}
	return jarPath, nil
}

// warmupJarUsable reports whether jarPath is a readable zip
// holding a non-empty Warmup.class — the reuse gate for
// ensureDaemonWarmupJar, so a truncated jar from a crashed
// start rebuilds instead of failing every later warmup.
func warmupJarUsable(jarPath string) bool {
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == "Warmup.class" && f.UncompressedSize64 > 0 {
			return true
		}
	}
	return false
}

// d8DaemonWarmupArgs builds the D8 warmup dex run: the trivial
// source compiled into a one-class jar (ensureDaemonWarmupJar
// — reused across daemon restarts, cold javac only when it is
// missing or the source changed; the warmup must dex a real
// class, and an empty input would load almost nothing), plus
// the args file the daemon dexes, under the daemon's warmup
// dir. Both classpath arguments are unused (only Kotlin has a
// kapt classpath, and the warmup class has no dependencies).
func d8DaemonWarmupArgs(c *compilerDaemonClient, classpath []string, _ string) (string, error) {
	dir := c.warmupDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	jarPath, err := ensureDaemonWarmupJar(c, dir, d8DaemonWarmupSource, nil)
	if err != nil {
		return "", err
	}
	argsFile := filepath.Join(dir, "d8.args")
	args := []string{
		"--min-api", "21",
	}
	// Warm against android.jar like a real dex run (and like
	// the R8 warmup): a lib-less warmup left the first real
	// dex paying the library hierarchy load inside itself.
	if len(classpath) > 0 && classpath[0] != "" {
		args = append(args, "--lib", getShortPath(classpath[0]))
	}
	args = append(args,
		"--release",
		"--output", getShortPath(filepath.Join(dir, "classes.jar")),
		getShortPath(jarPath),
	)
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}

// zipOneClass writes a jar with a single class entry (1980
// timestamps, like every other deterministic jar the build
// writes — the warmup jar is scratch, but determinism costs
// nothing here).
func zipOneClass(jarPath, classPath, entryName string) error {
	classBytes, err := os.ReadFile(classPath)
	if err != nil {
		return err
	}
	f, err := os.Create(jarPath)
	if err != nil {
		return err
	}
	w := zip.NewWriter(f)
	hdr := &zip.FileHeader{Name: entryName, Method: zip.Deflate}
	hdr.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
	entry, err := w.CreateHeader(hdr)
	if err != nil {
		_ = f.Close()
		return err
	}
	if _, err := entry.Write(classBytes); err != nil {
		_ = f.Close()
		return err
	}
	// Close explicitly, in order, surfacing errors: the warmup
	// jar is reused across daemon restarts now
	// (ensureDaemonWarmupJar), so a silently truncated write
	// must fail here, not at the next warmup.
	if err := w.Close(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
