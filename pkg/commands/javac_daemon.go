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
// enablement check, the per-request env sidecar, and the
// warmup compiles. The protocol, lifecycle, fingerprint, state file and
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
// The per-request env (the part that makes javac different
// from every other daemon): the processor pass needs
// per-project environment — AIXFY_PROJECT_ROOT, AIXFY_HOME,
// AIXFY_ANNOTATIONS_JAR, AIXFY_DEPENDENCY_CLASSPATH. A JVM's
// environment cannot change per request, so each COMPILE
// request carries its env in a sidecar file next to the args
// file (<args>.env, Java properties, UTF-8 — see
// writeJavacEnvSidecar); the daemon applies it as
// `aixfy.env.<NAME>` system properties for that pass only and
// the processor reads those first (util/Env.kt), falling back
// to the process environment when no property is set (cold
// spawn, one-shot). The daemon is therefore
// project-independent: one warm daemon serves every project,
// a project or dependency switch never restarts it, and the
// deep warmup can run the processor against a skeleton
// project (javacDaemonWarmupProcessorArgs) instead of writing
// into the real one. The processor's own per-run state is
// clean: javac loads the -processorpath jar through a fresh
// classloader per run (verified: a test processor's static
// init counter reads 1 on every run in one JVM), so no
// processor singleton or cache can leak across builds — the
// pin checks plus an enum edit rebuilt through the daemon are
// what prove it.
//
// Enablement: on by default everywhere (desktop and
// Android) since 2026-12-14. AIXFY_JAVAC_DAEMON=0 turns
// just this daemon off per shell; --no-daemon /
// AIXFY_NO_DAEMON=1 / `aixfy daemon disable` turn every
// daemon off (see daemon_config.go for the precedence).
package commands

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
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
// daemon spawn carries the same JIT cap (daemonJITCapArgs).
// No fingerprint extra: the per-request env sidecar makes the
// daemon project-independent (see the file comment), so the
// fingerprint is jars + Java only, like every other daemon.
var javacDaemonTool = compilerDaemonTool{
	Name:               "javac",
	WarmCompileTimeout: 3 * time.Minute,
	DirName:            "javac-daemon",
	EnvVar:             "AIXFY_JAVAC_DAEMON",
	TokenJarID:         jarsecurity.JarIDJavacDaemon,
	MainClass:          "com.riaddeveloper.aixfy.daemon.AixfyJavacDaemon",
	SpawnExtraArgs:     daemonJITCapArgs,
	TempDir: func(fs *services.FileService) (string, error) {
		return javacTempDir(fs)
	},
	WarmupArgs:      javacDaemonWarmupArgs,
	WarmupExtraArgs: javacDaemonWarmupExtraArgs,
	// The deep extras yield to a waiting real pass — see the
	// field comment in compiler_daemon.go.
	YieldWarmupExtrasToRealRequests: true,
}

func newJavacDaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, daemonToolsJar string) *javacDaemonClient {
	return newCompilerDaemonClient(javacDaemonTool, fs, logLine, dbg, debug, javaExe, javaMajor, daemonToolsJar)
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
// for the processor's helper classloader). It rides to the
// daemon in the request's env sidecar, so an in-daemon
// processor pass reads the same values a cold one would.
func javacDaemonEnv(bc *BuildCommand, classpath []string) []string {
	return append(bc.processorEnv(), "AIXFY_DEPENDENCY_CLASSPATH="+strings.Join(shortPaths(classpath), getCpSeparator()))
}

// javacEnvKeys is the fixed env key list a request may carry
// to the daemon — mirrored in AixfyJavacDaemon.ENV_KEYS. The
// daemon sets exactly these as aixfy.env.* properties (absent
// key = empty = explicitly unset), so a value from the
// daemon's spawn-time environment can never leak into a later
// project's processor run.
var javacEnvKeys = []string{
	"AIXFY_PROJECT_ROOT",
	"AIXFY_VERSION",
	"AIXFY_BUILT_WITH",
	"AIXFY_HOME",
	"AIXFY_ANNOTATIONS_JAR",
	"AIXFY_DEPENDENCY_CLASSPATH",
	"AIXFY_BUILD_RAW_DIR",
	"AIXFY_BUILD_CLASSES_DIR",
	"AIXFY_MIN_SDK_OVERRIDE",
	"SOURCE_DATE_EPOCH",
}

// writeJavacEnvSidecar writes env (KEY=VALUE lines) to
// <argsFile>.env in Java-properties format (UTF-8), the file
// the daemon reads before each pass (see AixfyJavacDaemon).
// Every known key is written — a key missing from env is
// written empty (explicitly unset), and SOURCE_DATE_EPOCH is
// taken from this process's environment when env does not
// carry it, matching what a cold spawn would inherit.
func writeJavacEnvSidecar(argsFile string, env []string) error {
	vals := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vals[k] = v
		}
	}
	if _, ok := vals["SOURCE_DATE_EPOCH"]; !ok {
		vals["SOURCE_DATE_EPOCH"] = os.Getenv("SOURCE_DATE_EPOCH")
	}
	var b strings.Builder
	for _, k := range javacEnvKeys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(escapeJavaPropertyValue(vals[k]))
		b.WriteByte('\n')
	}
	return os.WriteFile(argsFile+".env", []byte(b.String()), 0644)
}

// escapeJavaPropertyValue escapes a value for a Java
// properties file read through a UTF-8 Reader: backslash and
// control characters get their escapes, and a leading space is
// escaped so the loader's leading-whitespace trim cannot eat
// it. Everything else (including '=', ':' and non-ASCII path
// characters) is literal — the first '=' on the line is the
// separator, and the Reader form needs no \uXXXX escaping.
func escapeJavaPropertyValue(v string) string {
	var b strings.Builder
	for i, r := range v {
		switch {
		case r == '\\':
			b.WriteString("\\\\")
		case r == '\n':
			b.WriteString("\\n")
		case r == '\r':
			b.WriteString("\\r")
		case r == '\t':
			b.WriteString("\\t")
		case r == ' ' && i == 0:
			b.WriteString("\\ ")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// tryJavacDaemonCompile attempts one javac pass (pre-pass or
// processor pass) through the daemon (see
// tryKotlinDaemonCompile for the return contract), under the
// serve-through-daemon policy: the prefetch warmup usually
// has it warm by the processor pass; when it does not, the
// pass queues behind that warmup or spawns-and-serves. The request's env rides in the
// args file's .env sidecar (writeJavacEnvSidecar), written
// before the request so the daemon can never read a stale
// one from a previous build. label is the phase name ("javac
// pre-pass" / "javac processor pass"): a served compile
// profiles as "<label> (daemon)", so the "Where the time
// went" line shows which path served the pass; the cold
// callers skip their own profile step when the daemon served
// (see compileJavaFiles / runProcessorPass).
func (bc *BuildCommand) tryJavacDaemonCompile(daemonToolsJar string, javaMajor int, classpath []string, argsFile string, label string) (bool, error) {
	if !javacDaemonEnabled(bc.noDaemon) {
		return false, nil
	}
	t0 := time.Now()
	if err := writeJavacEnvSidecar(argsFile, javacDaemonEnv(bc, classpath)); err != nil {
		// Without the sidecar the daemon would run the
		// processor against the wrong project's env — never
		// send the request; the cold pass sets the real env.
		bc.lgr.Dbg(fmt.Sprintf("javac daemon skipped: cannot write env sidecar: %v", err))
		return false, nil
	}
	client := newJavacDaemonClient(bc.fs, bc.logLine, bc.lgr.Dbg, bc.lgr.Debug, bc.javaExe(), javaMajor, daemonToolsJar)
	client.notice = bc.lgr.Info
	served, err := client.compile(argsFile, bc.daemonBackgroundStarter(daemonToolJavac, func() (*compilerDaemonClient, []string, string, bool) {
		return newJavacDaemonClient(bc.fs, nil, bc.lgr.Dbg, false, bc.javaExe(), javaMajor, daemonToolsJar), nil, "", true
	}))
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
	bc.profile(label+" (daemon)", t0)
	return true, err
}

// javacDaemonWarmupSource is the trivial file the start warmup
// compiles: a bare class with one method, so the compile loads
// javac's parser, attribution and code generator without doing
// real work. It needs no classpath and no annotation
// processing — the main warmup is a -proc:none pre-pass shape;
// the processor itself is warmed by the deep extra below,
// against a skeleton project, never the real one.
const javacDaemonWarmupSource = `public class Warmup {
  public String greet(String name) {
    return "Hello " + name;
  }
}
`

// javacDaemonWarmupRealSource is the realistic extra warmup's
// component-shaped source (see daemon_warmup.go). The deep
// extra compiles it -proc:none (pre-pass shape) and then runs
// the processor over it against a skeleton project
// (javacDaemonWarmupProcessorArgs), so both passes' classes
// are loaded before the first pressed Build. The @Options
// enum exercises the processor's helper-classloader path.
const javacDaemonWarmupRealSource = `package aixfy.warmup;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.Options;
import com.google.appinventor.components.annotations.DesignerProperty;
import com.google.appinventor.components.annotations.PropertyCategory;
import com.google.appinventor.components.annotations.SimpleEvent;
import com.google.appinventor.components.annotations.SimpleFunction;
import com.google.appinventor.components.annotations.SimpleProperty;
import com.google.appinventor.components.common.OptionList;
import com.google.appinventor.components.common.PropertyTypeConstants;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
import com.google.appinventor.components.runtime.EventDispatcher;
import com.google.appinventor.components.runtime.util.YailList;

@DesignerComponent(version = 1, description = "warmup", iconName = "icon.png")
public class Warmup extends AndroidNonvisibleComponent {
  private String text = "Hello";

  public Warmup(ComponentContainer container) {
    super(container.$form());
  }

  @SimpleProperty(category = PropertyCategory.BEHAVIOR, description = "warmup")
  public String Text() {
    return text;
  }

  @DesignerProperty(editorType = PropertyTypeConstants.PROPERTY_TYPE_TEXT, defaultValue = "42", alwaysSend = true)
  @SimpleProperty
  public void Text(String text) {
    this.text = text;
  }

  @SimpleEvent(description = "warmup")
  public void ResultReady(String message) {
    EventDispatcher.dispatchEvent(this, "ResultReady", message);
  }

  @SimpleFunction(description = "warmup")
  public int SumAll(YailList list) {
    return list.size();
  }

  public enum Mode implements OptionList<String> {
    FAST("fast"), SLOW("slow");

    private final String value;

    Mode(String value) {
      this.value = value;
    }

    @Override
    public String toUnderlyingValue() {
      return value;
    }
  }

  @SimpleProperty(description = "warmup")
  public void Mode(@Options(Mode.class) String mode) {
  }
}
`

// javacDaemonWarmupArgs builds the javac warmup compile: the
// trivial source plus the args file the daemon compiles, under
// the daemon's warmup dir. Both classpath arguments are unused
// (the warmup class has no dependencies; only Kotlin has a kapt
// classpath). A processor-only start (build-triggered, see
// processorOnlyWarmup) makes the processor skeleton pass the
// main warmup compile instead: spawn -> processor pass is the
// shortest path to a daemon whose processor classes are
// loaded, and running the trivial compile first left the
// processor extra still queued when a short language compile
// ended (it yielded every time in the sandbox, so the first
// processor pass paid the class load itself). The skeleton
// pass loads javac's attribution too, so nothing the trivial
// compile warmed is lost. Falls back to the trivial compile
// when the runtime or processor jar does not resolve.
func javacDaemonWarmupArgs(c *compilerDaemonClient, cp []string, kapt string) (string, error) {
	if c.processorOnlyWarmup && warmupHasRuntime(warmupRuntimeClasspath(c, nil)) {
		if pf, err := javacDaemonWarmupProcessorArgs(c); err == nil && pf != "" {
			return pf, nil
		}
	}
	return javacDaemonWarmupArgsShape(c, cp, kapt, false)
}

// javacDaemonWarmupExtraArgs builds the realistic extra warmup
// (see daemon_warmup.go) on a deep start (c.deepWarmup: an
// explicit `javac-daemon start` — the app's prewarm, a manual
// start, the detached warmer — and, since 2026-12-16, a
// build's in-process background starter). The deep extra runs
// the realistic pre-pass shape and then the annotation
// processor itself (javacDaemonWarmupProcessorArgs): measured
// 2026-12-14, the first processor pass in a daemon's life ran
// ~2x the steady pass on every fixture (474-1084ms vs
// 296-791ms sandbox) because the processor's classes had
// never loaded — the realistic pre-pass extra never touched
// them; on the phone the first 1-file processor pass took
// 2.256s. A build-triggered start overlaps the language
// compile, so the extras are usually done before the
// processor pass arrives; when a real pass arrives
// mid-warmup the remaining extras yield to it
// (YieldWarmupExtrasToRealRequests) instead of queueing ahead
// of it — the measured reason deep warmup used to be
// explicit-start-only (the realistic extra competing with a
// cold Java pre-pass made the first build slower, PropTest
// 4.9-5.0s -> 5.6-7.3s sandbox). The per-request env sidecar
// makes the processor warmup safe: it points
// AIXFY_PROJECT_ROOT at a skeleton project under the warmup
// dir, so nothing writes into the real project. Skipped
// (nil, nil) without deepWarmup or when the runtime jars do
// not resolve; the processor request alone is skipped when
// the processor jar does not resolve.
func javacDaemonWarmupExtraArgs(c *compilerDaemonClient, cp []string, kapt string) ([]string, error) {
	if (!c.deepWarmup && !c.processorOnlyWarmup) || !warmupHasRuntime(warmupRuntimeClasspath(c, nil)) {
		return nil, nil
	}
	if c.processorOnlyWarmup && !c.deepWarmup {
		// Build-triggered start: the processor skeleton pass
		// already ran as the main warmup compile (see
		// javacDaemonWarmupArgs); no extras queue behind it.
		return nil, nil
	}
	f, err := javacDaemonWarmupArgsShape(c, cp, kapt, true)
	if err != nil {
		return nil, err
	}
	out := []string{f}
	if pf, err := javacDaemonWarmupProcessorArgs(c); err == nil && pf != "" {
		out = append(out, pf)
	}
	return out, nil
}

// javacDaemonWarmupSkeletonDir is the skeleton project the
// processor warmup runs against, under the daemon's warmup
// dir. The realistic pre-pass extra compiles into its
// .AIXFY/build/classes (see javacDaemonWarmupArgsShape), so
// the processor's helper classloader finds the warmup enum
// exactly where a real build's classes would be.
func javacDaemonWarmupSkeletonDir(c *compilerDaemonClient) string {
	return filepath.Join(c.warmupDir(), "proc-project")
}

// javacDaemonWarmupProcessorArgs builds the processor warmup
// request: a -proc:only pass over the realistic warmup
// source with AixfyProcessor named explicitly (the real
// processor pass's shape), its env sidecar pointing at the
// skeleton project. Returns ("", nil) when the processor jar
// does not resolve — the pre-pass extra still ran.
func javacDaemonWarmupProcessorArgs(c *compilerDaemonClient) (string, error) {
	processorJar, err := c.fs.ResolveFilePath("tools", "aixfy-processor.jar")
	if err != nil {
		return "", nil
	}
	skeleton := javacDaemonWarmupSkeletonDir(c)
	classesDir := filepath.Join(skeleton, ".AIXFY", "build", "classes")
	procOnlyDir := filepath.Join(skeleton, ".AIXFY", "build", "files", "proc-only")
	for _, d := range []string{
		filepath.Join(skeleton, "src"),
		filepath.Join(skeleton, "assets"),
		classesDir,
		procOnlyDir,
	} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return "", fmt.Errorf("cannot create the warmup skeleton dir %s: %w", d, err)
		}
	}
	files := map[string]string{
		filepath.Join(skeleton, "aixfy.yml"): "author: 'warmup'\nversion: '1.0'\nmin_sdk: 7\n",
		filepath.Join(skeleton, "src", "AndroidManifest.xml"): `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="aixfy.warmup">
</manifest>
`,
		// The warmup component names icon.png; the processor
		// copies it into aiwebres. Content is never parsed.
		filepath.Join(skeleton, "assets", "icon.png"): "",
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			return "", fmt.Errorf("cannot write the warmup skeleton file %s: %w", path, err)
		}
	}
	// The realistic source and its precompiled classes: the
	// source is the -proc:only input, the classes are where
	// the processor's helper classloader finds the @Options
	// enum. Writing both here (instead of relying on the
	// realistic extra having compiled them) is what lets the
	// processor-only build-triggered warmup skip that extra.
	srcPath := filepath.Join(c.warmupDir(), "src", "aixfy", "warmup", "Warmup.java")
	if err := os.MkdirAll(filepath.Dir(srcPath), 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup source dir %s: %w", filepath.Dir(srcPath), err)
	}
	if err := os.WriteFile(srcPath, []byte(javacDaemonWarmupRealSource), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	classPkgDir := filepath.Join(classesDir, "aixfy", "warmup")
	if err := os.MkdirAll(classPkgDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup classes dir %s: %w", classPkgDir, err)
	}
	for name, encoded := range map[string]string{
		"Warmup.class":      javacWarmupClassBase64,
		"Warmup$Mode.class": javacWarmupModeClassBase64,
	} {
		raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(encoded, "\n", ""))
		if err != nil {
			return "", fmt.Errorf("decoding the embedded warmup class %s: %w", name, err)
		}
		if err := os.WriteFile(filepath.Join(classPkgDir, name), raw, 0644); err != nil {
			return "", fmt.Errorf("cannot write the warmup class %s: %w", name, err)
		}
	}
	runtimeCp := warmupRuntimeClasspath(c, nil)
	compileCp := append(append([]string(nil), runtimeCp...), classesDir)
	args := []string{
		"-source", "1.8",
		"-target", "1.8",
		"-Xlint:-options",
		"-encoding", "UTF8",
		"-proc:only",
		"-d", getShortPath(procOnlyDir),
		"-cp", strings.Join(shortPaths(compileCp), getCpSeparator()),
		"-processorpath", getShortPath(processorJar),
		"-processor", "com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor",
		getShortPath(srcPath),
	}
	argsFile := filepath.Join(c.warmupDir(), "javac-proc.args")
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup processor args file %s: %w", argsFile, err)
	}
	env := services.AppendAnnotationsJarEnv([]string{
		"AIXFY_PROJECT_ROOT=" + skeleton,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + c.fs.AIXFYHomeDir,
		"AIXFY_BUILD_RAW_DIR=" + filepath.Join(skeleton, ".AIXFY", "build", "raw"),
		"AIXFY_BUILD_CLASSES_DIR=" + classesDir,
	}, c.fs)
	env = append(env, "AIXFY_DEPENDENCY_CLASSPATH="+strings.Join(shortPaths(runtimeCp), getCpSeparator()))
	if err := writeJavacEnvSidecar(argsFile, env); err != nil {
		return "", fmt.Errorf("cannot write the warmup processor env sidecar: %w", err)
	}
	return argsFile, nil
}

func javacDaemonWarmupArgsShape(c *compilerDaemonClient, _ []string, _ string, real bool) (string, error) {
	dir := c.warmupDir()
	srcDir := filepath.Join(dir, "src")
	outDir := filepath.Join(dir, "classes")
	if real {
		// Into the skeleton project's classes dir, where the
		// processor warmup's helper classloader looks (see
		// javacDaemonWarmupSkeletonDir).
		outDir = filepath.Join(javacDaemonWarmupSkeletonDir(c), ".AIXFY", "build", "classes")
	}
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(srcDir, "Warmup.java")
	src := javacDaemonWarmupSource
	var cp []string
	if real {
		cp = warmupRuntimeClasspath(c, nil)
		if warmupHasRuntime(cp) {
			src = javacDaemonWarmupRealSource
			// packaged class: source must sit in its package dir
			pkgDir := filepath.Join(srcDir, "aixfy", "warmup")
			if err := os.MkdirAll(pkgDir, 0755); err != nil {
				return "", fmt.Errorf("cannot create the warmup dir %s: %w", pkgDir, err)
			}
			srcPath = filepath.Join(pkgDir, "Warmup.java")
		} else {
			cp = nil
		}
	}
	if err := os.WriteFile(srcPath, []byte(src), 0644); err != nil {
		return "", fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	argsName := "javac.args"
	if real {
		argsName = "javac-real.args"
	}
	argsFile := filepath.Join(dir, argsName)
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
	}
	if len(cp) > 0 {
		args = append(args, "-cp", strings.Join(shortPaths(cp), getCpSeparator()))
	}
	args = append(args, getShortPath(srcPath))
	if err := writeArgsFile(argsFile, args); err != nil {
		return "", fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	return argsFile, nil
}
