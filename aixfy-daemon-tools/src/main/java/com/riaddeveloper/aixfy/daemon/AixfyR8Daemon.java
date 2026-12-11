// AixfyR8Daemon — the warm-JVM R8 daemon (T7).
//
// A cold R8 run pays a fresh JVM plus R8 class loading and C1
// compilation of R8's own code on every cache-miss build. T1
// estimated that at ~0.25s (the JVM+R8 load with zero program
// classes); the T7 harness measured the real number: the same
// XtendTest shrink (captured merged jar + the build's exact
// r8.args) takes 5.5-5.9s as a cold capped spawn and 2.1-2.9s
// as a repeat run inside one warm capped JVM — R8 re-parses
// android.jar and the classpath either way (it has no mode to
// keep the library model in memory), but its own code stays
// loaded and JIT-compiled. That is ~3s sandbox on every
// edit-build, byte-identical jar and mapping across cold, warm
// capped and warm full-tiered runs.
//
// This daemon keeps one JVM hot across builds, serving COMPILE
// requests over a loopback TCP socket and running each shrink
// in-process through the public R8 library API —
// R8Command.parse(args).build() + R8.run(command) — with the
// exact same arguments the cold path passes on its command
// line (the r8.args file the build already writes). The spawn
// carries the TieredStopAtLevel=1 JIT cap like every other
// daemon: full-tiered warm runs measured 4.8-5.7s, barely
// better than cold (C2 threads steal cores from R8's workers).
//
// The daemon classpath is this jar plus d8.jar (which contains
// R8), exactly as the cold spawn's `-cp d8.jar` — a separate
// process, so R8's bundled classes never meet the Kotlin/Xtend
// fat jars' copies (see pkg/commands/compiler_daemon.go for the
// one-daemon-per-tool rule). The fingerprint covers both jars.
// R8 needs no per-request environment (the cold path passes env
// nil), so unlike the javac daemon this one serves any project
// with no restart rule beyond the jar fingerprint.
//
// Protocol, lifecycle and fallback are the shared ones — see
// DaemonServer and pkg/commands/compiler_daemon.go. The
// VERBOSE flag is accepted and ignored: R8's own verbosity
// comes from its arguments, exactly as on the cold path.
package com.riaddeveloper.aixfy.daemon;

import com.android.tools.r8.CompilationFailedException;
import com.android.tools.r8.R8;
import com.android.tools.r8.R8Command;
import com.android.tools.r8.origin.Origin;
import java.io.ByteArrayOutputStream;
import java.io.File;
import java.nio.charset.StandardCharsets;

public final class AixfyR8Daemon {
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
        R8Server server = new R8Server(
            new File(stateFileOut[0]), parsed[0], parsed[1],
            Long.parseLong(parsed[2]), Integer.parseInt(parsed[3]), Long.parseLong(parsed[4]));
        server.serve();
    }

    private static final class R8Server extends DaemonServer {
        R8Server(File stateFile, String fingerprint, String nonce,
                 long idleSeconds, int maxCompiles, long maxLifetimeSeconds) {
            super(stateFile, fingerprint, nonce, idleSeconds, maxCompiles, maxLifetimeSeconds);
        }

        @Override
        protected String toolName() { return "R8"; }

        /**
         * Runs one R8 shrink in-process. The args file holds the
         * exact R8 arguments the cold path passes on its command
         * line (--classfile, --lib, --classpath..., --output,
         * --pg-map-output, --pg-compat, --pg-conf, input),
         * parsed the same way the CLI writes them (see
         * ArgsFile). A CompilationFailedException is a real
         * shrink failure (EXIT 1, diagnostics already captured);
         * any other exception is a daemon failure (-1, the
         * caller falls back to cold).
         */
        @Override
        protected int runCompile(String argsFile, boolean verbose, ByteArrayOutputStream captured) {
            final String[] r8Args;
            try {
                r8Args = ArgsFile.parse(new File(argsFile));
            } catch (Exception e) {
                byte[] msg = ("error R8 daemon: cannot read args file " + argsFile + ": " + e.getMessage() + "\n").getBytes(StandardCharsets.UTF_8);
                captured.write(msg, 0, msg.length);
                return -1;
            }
            return withCapturedOutput(captured, () -> {
                try {
                    // R8's default diagnostics handler writes to
                    // System.err, which withCapturedOutput has
                    // swapped to the capture — so a failed
                    // shrink's messages (and the unmatched-rule
                    // notes the build counts) reach the client
                    // exactly as the cold path prints them.
                    R8Command command = R8Command.parse(r8Args, Origin.unknown()).build();
                    R8.run(command);
                    return 0;
                } catch (CompilationFailedException e) {
                    System.err.println("error R8 daemon: shrink failed: " + e.getMessage());
                    return 1;
                } catch (Throwable t) {
                    // An unexpected exception inside R8 is a
                    // daemon failure, not a shrink failure:
                    // report it as one (the caller falls back to
                    // cold) instead of an EXIT 1, which would
                    // fail the build.
                    System.err.println("error R8 daemon: unexpected failure: " + t);
                    return -1;
                }
            });
        }
    }
}
