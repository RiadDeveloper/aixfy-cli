// AixfyD8Daemon — the warm-JVM D8 daemon (T5).
//
// A cold build pays a fresh JVM plus D8 class loading for every
// dex run (~1.0–1.3s in the sandbox, 4.8s on the phone — almost
// all of it JVM start + tool init, for a handful of classes).
// This daemon keeps one JVM hot across builds: it loads D8 once,
// then serves COMPILE requests over a loopback TCP socket,
// running each dex run in-process through the public D8 library
// API — D8Command.parse(args).build() + D8.run(command) — with
// the exact same arguments the cold path passes on its command
// line, so a daemon dex run and a cold dex run produce
// byte-identical output.
//
// The D8 API is the documented embedding API (D8.run throws
// CompilationFailedException instead of exiting, and D8.main
// itself never calls System.exit), so the daemon JVM stays
// alive across runs — verified in the sandbox: back-to-back
// runs are byte-identical, and a failed run followed by a good
// one succeeds. D8 needs no per-request environment (the cold
// path passes env nil), so unlike the javac daemon this one
// serves any project with no restart rule beyond the jar
// fingerprint.
//
// The daemon classpath is this jar plus d8.jar, exactly as the
// cold spawn's `-cp d8.jar` — a separate process, so D8's
// bundled classes (its own Guava and friends) never meet the
// Kotlin/Xtend fat jars' copies (see
// pkg/commands/compiler_daemon.go for the one-daemon-per-tool
// rule). The fingerprint covers both jars.
//
// Protocol, lifecycle and fallback are the shared ones — see
// DaemonServer and pkg/commands/compiler_daemon.go. The
// VERBOSE flag is accepted and ignored: D8's own verbosity
// comes from its arguments, exactly as on the cold path.
package com.riaddeveloper.aixfy.daemon;

import com.android.tools.r8.CompilationFailedException;
import com.android.tools.r8.D8;
import com.android.tools.r8.D8Command;
import com.android.tools.r8.origin.Origin;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.nio.charset.StandardCharsets;

public final class AixfyD8Daemon {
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
        D8Server server = new D8Server(
            new File(stateFileOut[0]), parsed[0], parsed[1],
            Long.parseLong(parsed[2]), Integer.parseInt(parsed[3]), Long.parseLong(parsed[4]));
        server.serve();
    }

    private static final class D8Server extends DaemonServer {
        D8Server(File stateFile, String fingerprint, String nonce,
                 long idleSeconds, int maxCompiles, long maxLifetimeSeconds) {
            super(stateFile, fingerprint, nonce, idleSeconds, maxCompiles, maxLifetimeSeconds);
        }

        @Override
        protected String toolName() { return "D8"; }

        /**
         * Runs one D8 dex run in-process. The args file holds the
         * exact D8 arguments the cold path passes on its command
         * line (--min-api, --lib, --release, --output, input),
         * parsed the same way the CLI writes them (see ArgsFile).
         * A CompilationFailedException is a real dex failure
         * (EXIT 1, diagnostics already captured); any other
         * exception is a daemon failure (-1, the caller falls
         * back to cold).
         */
        @Override
        protected int runCompile(String argsFile, boolean verbose, ByteArrayOutputStream captured) {
            final String[] d8Args;
            try {
                d8Args = ArgsFile.parse(new File(argsFile));
            } catch (Exception e) {
                byte[] msg = ("error D8 daemon: cannot read args file " + argsFile + ": " + e.getMessage() + "\n").getBytes(StandardCharsets.UTF_8);
                captured.write(msg, 0, msg.length);
                return -1;
            }
            return withCapturedOutput(captured, () -> {
                try {
                    // D8's default diagnostics handler writes to
                    // System.err, which withCapturedOutput has
                    // swapped to the capture — so a failed dex
                    // run's messages reach the client exactly as
                    // the cold path prints them.
                    D8Command command = D8Command.parse(d8Args, Origin.unknown()).build();
                    D8.run(command);
                    return 0;
                } catch (CompilationFailedException e) {
                    System.err.println("error D8 daemon: dex failed: " + e.getMessage());
                    return 1;
                } catch (Throwable t) {
                    // An unexpected exception inside D8 is a
                    // daemon failure, not a dex failure: report
                    // it as one (the caller falls back to cold)
                    // instead of an EXIT 1, which would fail
                    // the build.
                    System.err.println("error D8 daemon: unexpected failure: " + t);
                    return -1;
                }
            });
        }
    }
}
