// Kotlin daemon client — the warm-JVM Kotlin compiler, on the
// generic compiler-daemon infrastructure (see
// compiler_daemon.go).
//
// A cold Kotlin build pays a fresh JVM plus Kotlin compiler class
// loading on every build (~15s of the KtBasic build in the
// sandbox). The daemon (aixfy-kotlin-compiler/.../AixfyDaemon.kt)
// keeps one JVM hot across builds: it loads AixfyC once, then
// serves COMPILE requests over a loopback TCP socket, running
// each compile in-process through the exact same
// KotlinCompiler.compile the cold path runs, with the exact same
// args file — so a daemon compile and a cold compile produce
// byte-identical output.
//
// This file is only the Kotlin plug: the tool value, the
// enablement check, the --add-opens set, the UTF-8 env rule and
// the warmup compile. The protocol, lifecycle, fingerprint,
// state file and fallback all live in compiler_daemon.go and are
// shared with the Xtend daemon (and later javac/D8).
//
// Enablement: on by default everywhere (desktop and
// Android) since 2026-12-14. AIXFY_KOTLIN_DAEMON=0 turns
// just this daemon off per shell; --no-daemon /
// AIXFY_NO_DAEMON=1 / `aixfy daemon disable` turn every
// daemon off (see daemon_config.go for the precedence).
//
// The daemon serves any project: every compile input arrives in
// the args file, and kapt runs stubs-only (the annotation
// processor runs later, in the separate javac -proc:only pass),
// so the daemon JVM needs no per-project environment — it is
// spawned with the CLI's own environment plus the startup token
// only. A stale per-project value (AIXFY_PROJECT_ROOT,
// dependency classpath) must never leak in.
package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// kotlinColdCompileTimeout bounds the direct (non-daemon) Kotlin
// compile: the cold path used to run under ProcessRunner's
// 30-minute default, so a wedged cold compile plus a timed-out
// daemon meant up to 35 minutes of "Still working" with no loud
// error. A legitimate cold compile is ~20s in the sandbox and
// ~60–90s on the phone; 10 minutes is ~6x headroom, and the
// timeout error names the Kotlin phase instead of looking like
// a compiler failure. The daemon attempt (≤5 min) plus this
// cold cap is the whole Kotlin phase's budget: well under the
// old 30-minute default, and every trip fails loudly.
var kotlinColdCompileTimeout = 10 * time.Minute

// kotlinDaemonState is the Kotlin daemon's state file record —
// the generic state type, aliased so existing callers keep
// their name.
type kotlinDaemonState = compilerDaemonState

// kotlinDaemonClient is the Kotlin daemon's client — the generic
// client instantiated with the Kotlin tool value.
type kotlinDaemonClient = compilerDaemonClient

// kotlinDaemonTool is the Kotlin plug into the generic daemon
// client: its state dir, env var, token jar-id, daemon main
// class, spawn args and warmup compile.
var kotlinDaemonTool = compilerDaemonTool{
	Name: "Kotlin",
	// A big Kotlin compile on the phone legitimately runs
	// past the 3-minute default; queue wait is excluded.
	WarmCompileTimeout: 5 * time.Minute,
	DirName:            "kotlin-daemon",
	EnvVar:             "AIXFY_KOTLIN_DAEMON",
	TokenJarID:         jarsecurity.JarIDKotlinDriver,
	MainClass:          "com.riaddeveloper.aixfy.kotlincompiler.AixfyDaemonKt",
	SpawnExtraArgs: func(javaMajor int) []string {
		// TieredStopAtLevel=1 (fastJVMArgs), the same JIT cap
		// every cold compiler spawn gets: a warm daemon compile
		// is two short frontend+backend runs, and the C2
		// compiler threads steal cores from them — measured
		// (T3 harness, KtBasic, 12 rounds) the full-tiered
		// daemon JVM compiles ~1.5-2x slower per request than
		// the C1-capped one, with no crossover inside the
		// daemon's compile cap. Output bytes are identical
		// either way (the cold path has always run capped).
		return append(fastJVMArgs(), kotlinCompilerAddOpensArgs(javaMajor)...)
	},
	TempDir: func(fs *services.FileService) (string, error) {
		return kotlinTempDir(fs)
	},
	WarmupArgs:      kotlinDaemonWarmupArgs,
	WarmupExtraArgs: kotlinDaemonWarmupExtraArgs,
}

// newKotlinDaemonClient takes the full AixfyC classpath (signed
// driver first, unsigned engine jars after — LibService.
// AixfycClasspath): the driver is the daemon jar, the engine
// jars ride extraClasspath so the spawn -cp and the daemon
// fingerprint cover every jar the daemon runs. An empty
// classpath builds the stop/status client (no fingerprint).
func newKotlinDaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, classpath []string) *kotlinDaemonClient {
	jar := ""
	if len(classpath) > 0 {
		jar = classpath[0]
	}
	c := newCompilerDaemonClient(kotlinDaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, jar)
	if len(classpath) > 1 {
		c.extraClasspath = append([]string(nil), classpath[1:]...)
	}
	return c
}

// kotlinDaemonEnabled reports whether Kotlin builds may use the
// warm daemon. noDaemon is the --no-daemon flag: it wins over
// everything.
func kotlinDaemonEnabled(noDaemon bool) bool {
	return compilerDaemonEnabled(kotlinDaemonTool, noDaemon)
}

// kotlinDaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func kotlinDaemonLogPath(fs *services.FileService) string {
	return compilerDaemonLogPath(kotlinDaemonTool, fs)
}

// kotlinDaemonWarmupSource is the trivial class the start warmup
// compiles: it resolves kotlin.Any (so the stdlib must be on the
// warmup classpath) and nothing else, so the compile loads the
// compiler frontend + backend without doing real work.
const kotlinDaemonWarmupSource = "class Warmup\n"

// kotlinDaemonWarmupRealSource is the realistic extra warmup's
// component-shaped source (see daemon_warmup.go): the same shape
// a real Kotlin extension compiles — DesignerComponent, a
// SimpleFunction over YailList, a SimpleProperty — so kapt's
// stubs pass and the frontend load the MIT annotation/runtime
// hierarchy the trivial warmup never touches.
const kotlinDaemonWarmupRealSource = `package aixfy.warmup

import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.annotations.SimpleProperty
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer
import com.google.appinventor.components.runtime.util.YailList

@DesignerComponent(version = 1, description = "warmup", iconName = "icon.png")
class Warmup(container: ComponentContainer) : AndroidNonvisibleComponent(container.` + "`$form`" + `()) {
    @SimpleFunction(description = "warmup")
    fun SumAll(listOfInts: YailList): Int {
        return listOfInts.sumOf { it.toString().toIntOrNull() ?: 0 }
    }

    @SimpleProperty(description = "warmup")
    fun Greeting(): String = "Hello"
}
`

// kotlinDaemonWarmupArgs builds the Kotlin warmup compile: the
// trivial source plus the args file the daemon compiles, under
// the daemon's warmup dir. classpath is the warmup compile's
// classpath (the Kotlin stdlib) and kaptClasspath the processor
// jar — resolved by the caller, like the real build's.
func kotlinDaemonWarmupArgs(c *compilerDaemonClient, classpath []string, kaptClasspath string) (string, error) {
	return kotlinDaemonWarmupArgsShape(c, classpath, kaptClasspath, false)
}

// kotlinDaemonWarmupExtraArgs builds the realistic extra warmup
// (see daemon_warmup.go), sent after the warm marker lands.
// Skipped (nil, nil) when the runtime jars do not resolve — the
// daemon stays trivially warm and the first real compile pays
// the indexing, exactly as before this extra existed.
func kotlinDaemonWarmupExtraArgs(c *compilerDaemonClient, classpath []string, kaptClasspath string) ([]string, error) {
	if !warmupHasRuntime(warmupRuntimeClasspath(c, classpath)) {
		return nil, nil
	}
	f, err := kotlinDaemonWarmupArgsShape(c, classpath, kaptClasspath, true)
	if err != nil {
		return nil, err
	}
	return []string{f}, nil
}

func kotlinDaemonWarmupArgsShape(c *compilerDaemonClient, classpath []string, kaptClasspath string, real bool) (string, error) {
	dir := c.warmupDir()
	if err := os.MkdirAll(filepath.Join(dir, "classes"), 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "kapt"), 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(dir, "Warmup.kt")
	src := kotlinDaemonWarmupSource
	if real {
		classpath = warmupRuntimeClasspath(c, classpath)
		if warmupHasRuntime(classpath) {
			src = kotlinDaemonWarmupRealSource
		}
	}
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	// The realistic extra gets its own args file: it is built
	// while the trivial warmup's file may still be the one a
	// queued request names, and the two must never alias.
	argsName := "kotlinc.args"
	if real {
		argsName = "kotlinc-real.args"
	}
	argsFile := filepath.Join(dir, argsName)
	args := []string{
		"--out", getShortPath(filepath.Join(dir, "classes")),
		"--cp", strings.Join(shortPaths(classpath), getCpSeparator()),
		"--kapt-cp", getShortPath(kaptClasspath),
		"--kapt-out", getShortPath(filepath.Join(dir, "kapt")),
		"--jvm-target", "1.8",
		"--kotlin-ver", utils.DefaultKtVersion,
		"--src", getShortPath(srcPath),
	}
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}

// kotlinCompilerAddOpensArgs is the --add-opens set the Kotlin
// compiler needs on Java 9+ (kapt reaches into jdk.compiler).
// One copy, shared by the cold AixfyC spawn, the KaptCli fallback,
// the daemon spawn, and the test Kotlin compile (test.go) — a new
// open must be added here only. Java 8 and older need none.
func kotlinCompilerAddOpensArgs(javaMajor int) []string {
	if javaMajor < 9 {
		return nil
	}
	return []string{
		"--add-opens=jdk.compiler/com.sun.tools.javac.util=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.file=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.main=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.jvm=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.processing=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.comp=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.api=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.tree=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.parser=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.code=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.model=ALL-UNNAMED",
	}
}

// appendKotlinDaemonUTF8Env appends LC_ALL=C.UTF-8 when the
// inherited locale is not UTF-8 already — the same rule
// ProcessRunner applies to child JVMs (see
// pkg/utils/process_runner.go jvmUTF8Env). The daemon JVM must
// run UTF-8 like every other child JVM.
func appendKotlinDaemonUTF8Env(env []string) []string {
	return appendDaemonUTF8Env(env)
}
