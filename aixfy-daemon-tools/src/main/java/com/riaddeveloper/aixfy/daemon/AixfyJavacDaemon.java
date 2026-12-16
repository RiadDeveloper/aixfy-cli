// AixfyJavacDaemon — the warm-JVM javac daemon (T4).
//
// A cold build pays a fresh JVM plus javac class loading TWICE
// per build (~1.4–1.6s for the pre-pass and ~1.4–2.0s for the
// processor pass in the sandbox, 3.9s + 5.9s on the phone for
// one source file — almost all of it JVM start + compiler init,
// not compilation). This daemon keeps one JVM hot across builds:
// it loads javac once, then serves COMPILE requests over a
// loopback TCP socket, running each compile in-process through
// the javax.tools.JavaCompiler API — the same compiler the cold
// `javac` binary runs, with the exact same args file — so a
// daemon compile and a cold compile produce byte-identical
// output. The two passes stay separate invocations (they are
// NOT merged): the pre-pass (-proc:none) and the processor pass
// (-proc:only) are two COMPILE requests to the same daemon, each
// with its own args file, exactly as the cold path runs them.
//
// Why this is safe to share across projects — the processor
// pass needs per-project environment (AIXFY_PROJECT_ROOT and
// friends). Environment cannot change per request inside a
// JVM, so the client writes the request's env to a sidecar
// file next to the args file (<args>.env, Java properties,
// UTF-8) and this daemon applies it as `aixfy.env.<NAME>`
// system properties for the duration of the pass, clearing
// them after; the processor reads those properties first and
// the process environment only when no property is set (see
// util/Env.kt in the processor). The daemon is therefore
// project-independent: one warm daemon serves every project,
// no restart on a project or dependency change, and a
// warmup processor run can point at a skeleton project
// instead of writing into the real one. A request without a
// sidecar (one-shot mode, whose process env is already the
// build's) clears the properties and reads the environment
// exactly as a cold spawn does. The processor's own per-run
// state is clean too:
// javac loads the -processorpath jar through a fresh
// classloader per run (verified: a test processor's static
// init counter reads 1 on every run in one JVM), so no
// processor singleton or cache can leak across builds — the
// pin checks (warm vs cold byte-identical, plus an enum edit
// rebuilt through the daemon) are what prove it. One token
// detail: the processor validates its own token on init, and
// the per-request token is bound to "javac-daemon", so each
// COMPILE mints a fresh "processor" token into the
// `aixfy.token` system property (the Kotlin daemon's handoff
// pattern) and clears it after.
//
// The daemon classpath is only this jar: javac lives in the
// JDK's jdk.compiler module, so there is no fat jar to
// conflict with anything — the javac daemon shares no classes
// with the Kotlin/Xtend/D8 daemons, and a separate process
// keeps it that way (see pkg/commands/compiler_daemon.go for
// the one-daemon-per-tool rule).
//
// Protocol, lifecycle and fallback are the shared ones — see
// DaemonServer and pkg/commands/compiler_daemon.go. The
// VERBOSE flag is accepted and ignored: javac's own verbosity
// comes from the args file (-nowarn and friends), exactly as
// on the cold path.
package com.riaddeveloper.aixfy.daemon;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.InputStreamReader;
import java.io.PrintStream;
import java.io.Reader;
import java.nio.charset.StandardCharsets;
import java.util.Properties;
import javax.tools.JavaCompiler;
import javax.tools.ToolProvider;

public final class AixfyJavacDaemon {
    // One-shot mode marker: `AixfyJavacDaemon --one-shot <args-file>...`
    // runs each args file as a separate javac invocation in THIS
    // JVM, sequentially, then exits — the desktop cold path's two
    // passes (pre-pass + processor pass) in one spawn instead of
    // two, when no warm daemon may serve them (desktop default:
    // the user declined warm daemons there 2026-12-08). The passes
    // stay separate logical invocations with their own args files,
    // exactly as the daemon serves them as separate COMPILE
    // requests; only the JVM (and javac's class loading) is
    // shared, which is the ~0.9–1.8s the second cold spawn used
    // to repay. Must stay identical to javacOneShotMarker in
    // pkg/commands/javac_oneshot.go.
    static final String ONE_SHOT_MARKER = "--one-shot";
    // Printed after each one-shot pass, with the pass index and
    // its exit code, so the Go client can profile the two passes
    // separately and tell which one failed. The client intercepts
    // and suppresses these lines; they never reach the build log.
    // Must stay identical to javacPassDonePrefix in
    // pkg/commands/javac_oneshot.go.
    static final String PASS_DONE_PREFIX = "AIXFY-JAVAC-PASS-DONE ";
    // Exit code for a one-shot helper failure (unreadable args
    // file, no system compiler, unexpected exception) — distinct
    // from any javac compile failure (1), so the client can fall
    // back to the two cold spawns instead of failing the build
    // for a helper problem. A compile failure is never retried.
    static final int ONE_SHOT_HELPER_ERROR = 70;

    public static void main(String[] args) {
        // Token gate FIRST: this jar only runs under the aixfy CLI.
        try {
            TokenGate.requireValidToken();
        } catch (IllegalStateException e) {
            System.err.println(e.getMessage());
            System.exit(1);
        }
        if (args.length > 0 && ONE_SHOT_MARKER.equals(args[0])) {
            System.exit(runOneShot(args));
        }
        String[] stateFileOut = new String[1];
        String[] parsed = DaemonServer.parseDaemonArgs(args, stateFileOut);
        if (stateFileOut[0] == null || stateFileOut[0].isBlank()) {
            System.err.println("error missing required argument: --state-file <path>");
            System.exit(1);
        }
        JavacServer server = new JavacServer(
            new File(stateFileOut[0]), parsed[0], parsed[1],
            Long.parseLong(parsed[2]), Integer.parseInt(parsed[3]), Long.parseLong(parsed[4]));
        server.serve();
    }

    /**
     * One-shot mode: run each args file after the marker as its
     * own javac invocation, in order, in this JVM. Stops at the
     * first failing pass and exits with that pass's code, exactly
     * as the two cold spawns would (the processor pass never runs
     * after a failed pre-pass). A helper failure exits
     * ONE_SHOT_HELPER_ERROR so the client can fall back cold.
     * Diagnostics go to stdout unbuffered, line by line, through
     * the same stream the daemon captures — the client's log
     * pipeline treats both streams alike.
     */
    private static int runOneShot(String[] args) {
        if (args.length < 2) {
            System.err.println("error javac one-shot: no args file given");
            return ONE_SHOT_HELPER_ERROR;
        }
        PrintStream out = new PrintStream(System.out, true, StandardCharsets.UTF_8);
        for (int i = 1; i < args.length; i++) {
            int rc = runJavacPass(args[i], out);
            if (rc < 0) {
                return ONE_SHOT_HELPER_ERROR;
            }
            out.println(PASS_DONE_PREFIX + (i - 1) + " " + rc);
            out.flush();
            if (rc != 0) {
                return rc;
            }
        }
        return 0;
    }

    /**
     * Runs one javac invocation from an args file, in-process,
     * with a fresh processor token minted for the pass (the
     * processor validates its own token on init; the per-spawn /
     * per-request token is bound to "javac-daemon", which the
     * processor does not accept — see the class comment). The
     * pre-pass never loads the processor, so its token is set and
     * cleared unconsumed — harmless. The token is never logged.
     * Returns javac's exit code, or -1 for a helper failure
     * (unreadable args file, no system compiler, unexpected
     * exception): the daemon reports that as a transport error
     * and the one-shot as ONE_SHOT_HELPER_ERROR, so in both cases
     * the caller falls back to a cold spawn instead of failing
     * the build for a helper problem. A real compile failure is
     * a non-zero return, never -1, and is never retried.
     */
    static int runJavacPass(String argsFile, PrintStream out) {
        final String[] javacArgs;
        try {
            javacArgs = ArgsFile.parse(new File(argsFile));
        } catch (Exception e) {
            out.println("error javac: cannot read args file " + argsFile + ": " + e.getMessage());
            return -1;
        }
        // Per-request env (see the class comment): apply the
        // sidecar's values as aixfy.env.* properties for this
        // pass only. A missing sidecar clears them, so the
        // processor reads the process environment (one-shot).
        // An unreadable sidecar is a helper failure (-1): the
        // caller falls back to a cold spawn with the real env
        // instead of running the processor against a stale one.
        try {
            applyEnvSidecar(argsFile);
        } catch (Exception e) {
            out.println("error javac: cannot read env sidecar for " + argsFile + ": " + e.getMessage());
            return -1;
        }
        String procToken = TokenGate.mintToken("processor");
        System.setProperty("aixfy.token", procToken);
        try {
            JavaCompiler compiler = ToolProvider.getSystemJavaCompiler();
            if (compiler == null) {
                out.println("error javac: no system Java compiler (not a JDK?)");
                return -1;
            }
            // Both streams go to the same sink: javac writes
            // diagnostics to the streams it is given, and the
            // annotation processor may write to System.out/err
            // directly (the daemon swaps those into its capture;
            // the one-shot inherits the build's pipes).
            return compiler.run(null, out, out, javacArgs);
        } catch (Throwable t) {
            out.println("error javac: unexpected compiler failure: " + t);
            return -1;
        } finally {
            try { System.clearProperty("aixfy.token"); } catch (Exception ignored) { }
            clearEnvProperties();
        }
    }

    // The env keys a request may carry (the Go client's
    // javacDaemonEnv list plus SOURCE_DATE_EPOCH, which the
    // processor also reads). Fixed list, never sidecar-driven:
    // a sidecar can only set these, nothing else.
    private static final String[] ENV_KEYS = {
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
    };

    private static void clearEnvProperties() {
        for (String key : ENV_KEYS) {
            try { System.clearProperty("aixfy.env." + key); } catch (Exception ignored) { }
        }
    }

    /**
     * Applies <argsFile>.env (Java properties, UTF-8) as
     * aixfy.env.* system properties. Every known key is set
     * from the file — a key absent from the file is set empty,
     * which the processor reads as explicitly unset, so a
     * value from the daemon's spawn-time environment (another
     * project) can never leak into this request. No sidecar
     * file at all clears the properties instead (one-shot:
     * the process env is the build's env).
     */
    private static void applyEnvSidecar(String argsFile) throws Exception {
        File sidecar = new File(argsFile + ".env");
        if (!sidecar.isFile()) {
            clearEnvProperties();
            return;
        }
        Properties props = new Properties();
        try (Reader r = new InputStreamReader(new FileInputStream(sidecar), StandardCharsets.UTF_8)) {
            props.load(r);
        }
        for (String key : ENV_KEYS) {
            System.setProperty("aixfy.env." + key, props.getProperty(key, ""));
        }
    }

    private static final class JavacServer extends DaemonServer {
        JavacServer(File stateFile, String fingerprint, String nonce,
                    long idleSeconds, int maxCompiles, long maxLifetimeSeconds) {
            super(stateFile, fingerprint, nonce, idleSeconds, maxCompiles, maxLifetimeSeconds);
        }

        @Override
        protected String toolName() { return "javac"; }

        /**
         * Runs one javac compile in-process. The args file is
         * parsed exactly as the cold path parses it (javac's own
         * @argfile expansion of the same file), and the compile
         * runs through ToolProvider.getSystemJavaCompiler() — the
         * same compiler the `javac` binary invokes — so the
         * output is identical. A non-zero return is a real
         * compile failure (EXIT); an unexpected exception is a
         * daemon failure (-1, the caller falls back to cold).
         */
        @Override
        protected int runCompile(String argsFile, boolean verbose, ByteArrayOutputStream captured) {
            // withCapturedOutput swaps System.out/err into the
            // capture, so the processor's direct writes land there
            // too; runJavacPass writes javac's diagnostics to the
            // same capture and mints the per-pass processor token.
            return withCapturedOutput(captured, () -> {
                PrintStream out = new PrintStream(captured, true, StandardCharsets.UTF_8);
                return runJavacPass(argsFile, out);
            });
        }
    }
}
