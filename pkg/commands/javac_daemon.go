// Javac daemon client — the warm-JVM javac, on the generic
// compiler-daemon infrastructure (see compiler_daemon.go).
//
// A cold build pays a fresh JVM plus javac class loading TWICE
// per build (~1.4–1.6s for the pre-pass and ~1.4–2.0s for the
// processor pass in the sandbox, 3.9s + 5.9s on the phone for
// one source file — almost all of it JVM start + compiler init,
// not compilation). The daemon
// (aixfy-daemon-tools/.../AixfyJavacDaemon.java) keeps one JVM
// hot across builds: it loads javac once, then serves COMPILE
// requests over a loopback TCP socket, running each compile
// in-process through the javax.tools.JavaCompiler API — the same
// compiler the cold `javac` binary runs, with the exact same
// args file — so a daemon compile and a cold compile produce
// byte-identical output. The two passes stay separate COMPILE
// requests (they are NOT merged): the pre-pass (-proc:none) and
// the processor pass (-proc:only) each go to the same daemon
// with their own args file, exactly as the cold path runs them.
//
// This file is only the javac plug: the tool value, the
// enablement check, the per-project spawn env, and the warmup
// compile. The protocol, lifecycle, fingerprint, state file and
// fallback all live in compiler_daemon.go and are shared with
// the Kotlin/Xtend/D8 daemons.
//
// Why a SEPARATE daemon process, not one shared JVM with the
// other daemons: the rule is one daemon per tool, and javac is
// no exception — its classpath is only the daemon-tools jar
// (javac itself lives in the JDK's jdk.compiler module, so
// there is no fat jar to conflict with anything), and a
// separate process keeps it that way: warm-vs-cold can only
// differ by JVM reuse, which the pin checks prove. Sharing the
// JVM with the D8 daemon would put d8.jar on javac's
// classpath for no benefit.
//
// The spawn env (the part that makes javac different from
// every other daemon): the processor pass needs per-project
// environment — AIXFY_PROJECT_ROOT, AIXFY_HOME,
// AIXFY_ANNOTATIONS_JAR, AIXFY_DEPENDENCY_CLASSPATH (the
// annotation processor reads them from System.getenv and throws
// without AIXFY_PROJECT_ROOT). Environment cannot change per
// request inside a JVM (and the JDK 17 getenv() snapshot makes
// the ProcessEnvironment reflection hack a dead end —
// verified: mutating theEnvironment leaves getenv() returning
// the old value), so the daemon is spawned WITH a project's env
// and the Go client folds a hash of that env into the daemon
// fingerprint: any project or dependency change restarts the
// daemon with the new env (see javacDaemonEnvHash +
// FingerprintExtraRequired). Within one daemon lifetime the env
// is constant, so the processor always sees the right project.
// The pre-pass (-proc:none) needs no env at all, but it shares
// the daemon, so it restarts with the processor pass's env —
// correct, just a restart on project switch. The processor's
// own per-run state is clean: javac loads the -processorpath
// jar through a fresh classloader per run (verified: a test
// processor's static init counter reads 1 on every run in one
// JVM), so no processor singleton or cache can leak across
// builds — the pin checks plus an enum edit rebuilt through the
// daemon are what prove it.
//
// Enablement: on by default on Android (GOOS=android), where
// javac builds hurt most and rebuilds are frequent; off by
// default on desktop — the user declined warm daemons on
// desktop 2026-12-08. AIXFY_JAVAC_DAEMON=1 forces it on
// anywhere. --no-daemon / AIXFY_NO_DAEMON=1 forces it off
// anywhere (the flag wins over the env opt-in).
package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
)

// javacDaemonState is the javac daemon's state file record — the
// generic state type, aliased so callers keep a per-tool name.
type javacDaemonState = compilerDaemonState

// javacDaemonClient is the javac daemon's client — the generic
// client instantiated with the javac tool value.
type javacDaemonClient = compilerDaemonClient

// javacDaemonTool is the javac plug into the generic daemon
// client: its state dir, env var, token jar-id, daemon main
// class, spawn args and warmup compile. The javac daemon needs
// no --add-opens (javax.tools is public API): the cold spawn
// runs `javac` with -J flags for the capped JIT only, and the
// daemon spawn mirrors the Kotlin/Xtend rule of NOT capping the
// JIT — a warm JVM must not have TieredStopAtLevel=1. The
// fingerprint needs the spawn-env hash on top of the jars +
// Java (FingerprintExtraRequired): without it a daemon spawned
// for project A would serve project B with A's env.
var javacDaemonTool = compilerDaemonTool{
	Name:                     "javac",
	DirName:                  "javac-daemon",
	EnvVar:                   "AIXFY_JAVAC_DAEMON",
	TokenJarID:               jarsecurity.JarIDJavacDaemon,
	MainClass:                "com.riaddeveloper.aixfy.daemon.AixfyJavacDaemon",
	FingerprintExtraRequired: true,
	SpawnExtraArgs:           nil,
	TempDir: func(fs *services.FileService) (string, error) {
		return javacTempDir(fs)
	},
	WarmupArgs: javacDaemonWarmupArgs,
}

func newJavacDaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, daemonToolsJar string, spawnEnv []string, fingerprintExtra string) *javacDaemonClient {
	c := newCompilerDaemonClient(javacDaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, daemonToolsJar)
	c.spawnEnv = spawnEnv
	c.fingerprintExtra = fingerprintExtra
	return c
}

// javacDaemonEnabled reports whether javac builds may use the
// warm daemon. noDaemon is the --no-daemon flag: it wins over
// everything.
func javacDaemonEnabled(noDaemon bool) bool {
	return compilerDaemonEnabled(javacDaemonTool, noDaemon)
}

// javacDaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func javacDaemonLogPath(fs *services.FileService) string {
	return compilerDaemonLogPath(javacDaemonTool, fs)
}

// javacDaemonEnv builds the environment the annotation processor
// needs, for a build whose compile classpath is classpath: the
// same list the cold passes set (see compileJavaFiles and
// runProcessorPass — processorEnv plus the dependency classpath
// for the processor's helper classloader). The daemon is spawned
// with exactly this env, so an in-daemon processor pass reads
// the same values a cold one would.
func javacDaemonEnv(bc *BuildCommand, classpath []string) []string {
	return append(bc.processorEnv(), "AIXFY_DEPENDENCY_CLASSPATH="+strings.Join(shortPaths(classpath), getCpSeparator()))
}

// javacDaemonEnvHash is the fingerprint input for an env list:
// the SHA-256 of its lines joined with newlines. The hash —
// not the env itself — rides in the fingerprint, so the state
// file never carries project paths.
func javacDaemonEnvHash(env []string) string {
	h := sha256.Sum256([]byte(strings.Join(env, "\n")))
	return hex.EncodeToString(h[:])
}

// tryJavacDaemonCompile attempts one javac pass (pre-pass or
// processor pass) through the warm daemon (see
// tryKotlinDaemonCompile for the return contract, which is the
// same here). label is the phase name ("javac pre-pass" /
// "javac processor pass"): a served compile profiles as
// "<label> (daemon)", so the "Where the time went" line shows
// which path served the pass; the cold callers skip their own
// profile step when the daemon served (see compileJavaFiles /
// runProcessorPass).
func (bc *BuildCommand) tryJavacDaemonCompile(daemonToolsJar string, javaMajor int, classpath []string, argsFile string, label string) (bool, error) {
	if !javacDaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	t0 := time.Now()
	env := javacDaemonEnv(bc, classpath)
	client := newJavacDaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, daemonToolsJar, env, javacDaemonEnvHash(env))
	// Announce a daemon start BEFORE the wait (see
	// daemonNeedsStart): the first build of the day starts the
	// daemon JVM and until now nothing said so — only the
	// generic 15s heartbeat. A warm daemon answers the dial, so
	// this stays silent on the fast path.
	announcedStart := client.daemonNeedsStart()
	if announcedStart {
		bc.lgr.Info("Starting the javac compiler daemon — first compile takes a while, later builds reuse it")
	}
	served, started, err := client.compile(argsFile)
	if !served {
		if err != nil {
			// The daemon timed out (wedged — its handler
			// never answered) and was killed; the cold
			// compile below still runs, so this is a
			// warning, not a failure — but it must be loud.
			bc.lgr.Warn(fmt.Sprintf("%v — falling back to a direct compile", err))
		}
		return false, nil
	}
	if started && !announcedStart {
		// The daemon was (re)started after the pre-check — a
		// fingerprint change, or a daemon that died
		// mid-request — so the warm-up note still belongs here.
		bc.lgr.Info("javac daemon started — warming up (first compile is slower, later builds reuse it)")
	}
	bc.profile(label+" (daemon)", t0)
	return true, err
}

// javacDaemonEnvForStart resolves the javac daemon's spawn env
// for the project in the current directory, best-effort: the
// full env (with the dependency classpath) when the project
// config + classpath resolve, else the partial env (project
// root, home, annotations jar, version — no dependency
// classpath). The classpath is resolved with the raw
// compileClasspath, never the build's on-demand fetch: `start`
// must not do network. A partial env is still a valid spawn
// env: the first build whose full env differs restarts the
// daemon once, correctly, instead of failing — the warmup
// compile itself needs no env at all (-proc:none).
func javacDaemonEnvForStart(bc *BuildCommand) ([]string, string) {
	if cfg, err := config.LoadConfig(bc.fs.ConfigFile()); err == nil {
		if cp, err := compileClasspath(bc.lib, cfg, bc.warnOnce); err == nil {
			env := javacDaemonEnv(bc, cp)
			return env, javacDaemonEnvHash(env)
		}
	}
	env := bc.processorEnv()
	return env, javacDaemonEnvHash(env)
}

// javacDaemonWarmupSource is the trivial file the start warmup
// compiles: a bare class with one method, so the compile loads
// javac's parser, attribution and code generator without doing
// real work. It needs no classpath and no annotation
// processing — the warmup is a -proc:none pre-pass shape, never
// a processor run: a processor warmup would write
// components.json into the REAL project's build dir (the
// processor keys its output off AIXFY_PROJECT_ROOT, not -d),
// clobbering the last real build's files until the next build.
const javacDaemonWarmupSource = `public class Warmup {
  public String greet(String name) {
    return "Hello " + name;
  }
}
`

// javacDaemonWarmupArgs builds the javac warmup compile: the
// trivial source plus the args file the daemon compiles, under
// the daemon's warmup dir. Both classpath arguments are unused
// (the warmup class has no dependencies; only Kotlin has a kapt
// classpath).
func javacDaemonWarmupArgs(c *compilerDaemonClient, _ []string, _ string) (string, error) {
	dir := c.warmupDir()
	srcDir := filepath.Join(dir, "src")
	outDir := filepath.Join(dir, "classes")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(srcDir, "Warmup.java")
	if err := os.WriteFile(srcPath, []byte(javacDaemonWarmupSource), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	argsFile := filepath.Join(dir, "javac.args")
	// The default language level (java 1.8 flags — see
	// javaLangArgs): the warmup only loads javac, so the
	// project's own java_version does not matter here.
	args := []string{
		"-source", "1.8",
		"-target", "1.8",
		"-Xlint:-options",
		"-encoding", "UTF8",
		"-d", getShortPath(outDir),
		"-proc:none",
		"-nowarn",
		getShortPath(srcPath),
	}
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}
