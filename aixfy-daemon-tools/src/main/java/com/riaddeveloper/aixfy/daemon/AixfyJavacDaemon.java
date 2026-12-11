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
// friends: the annotation processor reads them from
// System.getenv and throws without them). Environment cannot
// change per request inside a JVM, so the daemon is spawned
// WITH a project's env and the Go client folds a hash of that
// env into the daemon fingerprint: any project or dependency
// change restarts the daemon with the new env (see
// pkg/commands/javac_daemon.go). Within one daemon lifetime
// the env is constant, so the processor always sees the right
// project. The processor's own per-run state is clean too:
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
import java.io.PrintStream;
import java.nio.charset.StandardCharsets;
import javax.tools.JavaCompiler;
import javax.tools.ToolProvider;

public final class AixfyJavacDaemon {
    public static void main(String[] args) {
        // Token gate FIRST: this jar only runs under the aixfy CLI.
        try {
            TokenGate.requireValidToken();
        } catch (IllegalStateException e) {
            System.err.println(e.getMessage());
            System.exit(1);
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
            final String[] javacArgs;
            try {
                javacArgs = ArgsFile.parse(new File(argsFile));
            } catch (Exception e) {
                byte[] msg = ("error javac daemon: cannot read args file " + argsFile + ": " + e.getMessage() + "\n").getBytes(StandardCharsets.UTF_8);
                captured.write(msg, 0, msg.length);
                return -1;
            }
            // The annotation processor runs in-process here
            // (processor pass), and it validates its own token
            // on init from the `aixfy.token` system property —
            // the same handoff the Kotlin daemon uses for its
            // in-JVM kapt processor. The per-request token is
            // bound to "javac-daemon", which the processor does
            // not accept, so the daemon mints a fresh
            // "processor" token per COMPILE (same format/HMAC
            // as the CLI minter; the daemon holds the same
            // secret TokenGate validates with) and clears it
            // after. The pre-pass never loads the processor, so
            // the token is set and cleared unconsumed there —
            // harmless. The token is never logged.
            String procToken = TokenGate.mintToken("processor");
            System.setProperty("aixfy.token", procToken);
            try {
                return withCapturedOutput(captured, () -> {
                    try {
                        JavaCompiler compiler = ToolProvider.getSystemJavaCompiler();
                        if (compiler == null) {
                            System.err.println("error javac daemon: no system Java compiler (not a JDK?)");
                            return -1;
                        }
                        PrintStream out = new PrintStream(captured, true, StandardCharsets.UTF_8);
                        // Both streams go to the same capture: javac
                        // writes diagnostics to the streams it is
                        // given, and the annotation processor may
                        // write to System.out/err directly (already
                        // swapped by withCapturedOutput).
                        return compiler.run(null, out, out, javacArgs);
                    } catch (Throwable t) {
                        // An unexpected exception inside javac is a
                        // daemon failure, not a compile failure:
                        // report it as one (the caller falls back to
                        // cold) instead of an EXIT 1, which would
                        // fail the build.
                        System.err.println("error javac daemon: unexpected compiler failure: " + t);
                        return -1;
                    }
                });
            } finally {
                try { System.clearProperty("aixfy.token"); } catch (Exception ignored) { }
            }
        }
    }
}
