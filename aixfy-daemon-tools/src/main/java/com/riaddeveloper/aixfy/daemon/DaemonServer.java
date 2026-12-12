// DaemonServer — the shared warm-JVM daemon skeleton for the
// javac and D8 daemons (T4/T5). The two tools differ only in
// what one COMPILE runs (see AixfyJavacDaemon / AixfyD8Daemon);
// the protocol, lifecycle and stray-process guards are identical
// to the Kotlin and Xtend daemons (see
// pkg/commands/compiler_daemon.go and
// aixfy-xtend-compiler/.../AixfyXtendDaemon.kt), so the Go client
// is shared.
//
// Protocol (v1, one TCP connection per request, all lines LF,
// no line ever contains a newline):
//
//   Client -> daemon:
//     COMPILE
//     ARGS <absolute path of the args file>
//     TOKEN <fresh per-request token, minted by the CLI>
//     VERBOSE <0|1>
//     END
//   or:
//     STOP
//     TOKEN <fresh per-request token>
//     END
//
//   Daemon -> client:
//     EXIT <code> <outputByteCount>\n<raw output bytes>
//   where code is the compile exit code (0 = compiled, 1 =
//   compiler error — the output holds the compiler's own
//   messages, exactly as the cold path prints them), or:
//     ERROR <message>\n
//   when the daemon itself could not run the request at all
//   (bad token, missing args file, unexpected exception). An
//   ERROR is a transport failure: the client falls back to a
//   cold compile. An EXIT 1 is a real compile failure and must
//   NOT be retried cold — it would only print the same errors
//   twice and waste a full cold compile.
//
// Lifecycle (the stray-process rules — a daemon is a JVM
// holding phone RAM/battery, so it must never outstay its
// welcome), identical to the Kotlin/Xtend daemons':
// - Idle timeout (default 600s / 10 min): no compile for that
//   long and the daemon exits by itself.
// - Max compiles (default 25) and max lifetime (default 30
//   min): bound the memory the compiler leaks across repeated
//   in-process runs. After the cap the daemon finishes the
//   current compile and exits; the next build restarts it.
// - Explicit stop: `aixfy javac-daemon stop` / `aixfy d8-daemon
//   stop`, or a STOP request. The app should call it when it
//   exits.
// - The state file (<daemon-dir>/daemon.json) holds the port,
//   pid, fingerprint and start time, plus the random nonce the
//   starting client passed: the client waits for a state file
//   carrying its own nonce, so a stale file from a crashed
//   daemon (same fingerprint, dead port) can never be mistaken
//   for this start's readiness. The client restarts the daemon
//   when the fingerprint no longer matches, so a stale daemon
//   can never serve a build with mismatched compiler jars.
//
// runCompile returns the compile exit code, or -1 for a
// transport failure (an unexpected exception inside the tool):
// the server answers ERROR for -1 so the client falls back to
// a cold compile instead of failing the build on it.
package com.riaddeveloper.aixfy.daemon;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.IOException;
import java.io.OutputStream;
import java.io.PrintStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;

abstract class DaemonServer {
    private final File stateFile;
    private final String fingerprint;
    private final String nonce;
    private final long idleSeconds;
    private final int maxCompiles;
    private final long maxLifetimeSeconds;

    private volatile long lastActivityMs = System.currentTimeMillis();
    private volatile int compileCount = 0;
    private volatile boolean shuttingDown = false;
    // compiling is true while a COMPILE request is running: the
    // watchdog must never kill the daemon mid-compile. It used to
    // judge idleness from lastActivityMs, which only moves at
    // COMPILE start and end — so a compile running longer than
    // idleSeconds was killed halfway through, and the client saw
    // an EOF, restarted the daemon and burned a second full
    // compile. A slow compile must never be killed for being
    // slow: the client's own 3/5-minute deadline is the bound
    // that applies to a running compile, and the idle/lifetime
    // caps only ever fire between compiles.
    private volatile boolean compiling = false;
    private final long startedMs = System.currentTimeMillis();

    DaemonServer(File stateFile, String fingerprint, String nonce,
                 long idleSeconds, int maxCompiles, long maxLifetimeSeconds) {
        this.stateFile = stateFile;
        this.fingerprint = fingerprint;
        this.nonce = nonce;
        this.idleSeconds = idleSeconds;
        this.maxCompiles = maxCompiles;
        this.maxLifetimeSeconds = maxLifetimeSeconds;
    }

    /** The tool's display name, for log lines ("javac", "D8"). */
    protected abstract String toolName();

    /**
     * Runs one compile in-process and captures everything it
     * prints. Returns the compile exit code, or -1 for a
     * transport failure (unexpected exception inside the tool).
     * Implementations must swap System.out/err for the duration
     * of the call (see AixfyJavacDaemon / AixfyD8Daemon) — a
     * single-threaded accept loop means no other compile can
     * interleave, and nothing else in this JVM writes to
     * stdout/stderr.
     */
    protected abstract int runCompile(String argsFile, boolean verbose, ByteArrayOutputStream captured);

    /**
     * Whether one served request counts toward the max-compiles
     * cap. The cap bounds the memory the tool leaks across
     * repeated in-process runs; a request kind that does not run
     * the tool itself (the R8 daemon's ASM strip service) opts
     * out by overriding this. Idle/lifetime caps still apply.
     */
    protected boolean countAsCompile(String argsFile) { return true; }

    void serve() {
        final ServerSocket server;
        try {
            server = new ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"));
        } catch (Exception e) {
            System.err.println("error Aixfy " + toolName() + " daemon could not listen on 127.0.0.1: " + e.getMessage());
            System.exit(1);
            return;
        }
        long pid = ProcessHandle.current().pid();
        writeState(server.getLocalPort(), pid);

        // Shutdown hook: a daemon killed from outside (or exiting
        // on its idle timer) must not leave a state file pointing
        // at a dead port — the client treats a state file whose
        // port refuses connections as stale and restarts, but a
        // prompt delete is cheaper than a refused connection. The
        // delete is nonce-checked: if a newer daemon has since
        // overwritten the state file (a fingerprint-change
        // replacement spawned while this daemon was still busy,
        // or a duplicate from a start race), deleting blindly
        // would orphan that live daemon — running, but nothing
        // points at it, so the next start spawns another.
        Runtime.getRuntime().addShutdownHook(new Thread(() -> {
            try {
                String current = java.nio.file.Files.readString(stateFile.toPath(), StandardCharsets.UTF_8);
                if (current.contains("\"nonce\":\"" + nonce + "\"")) {
                    stateFile.delete();
                }
            } catch (Exception ignored) { }
        }));

        System.out.println("Aixfy " + toolName() + " daemon listening on 127.0.0.1:" + server.getLocalPort() + " (pid " + pid + ")");
        System.out.flush();

        // Watchdog: idle timeout, compile cap and lifetime cap.
        // It only ever exits the process; the accept loop below
        // never touches these counters except through the
        // volatile fields. None of the three caps fires while a
        // compile is running (see compiling): the caps bound how
        // long the daemon sits around BETWEEN compiles, and a
        // compile in flight always runs to its answer — the
        // client, not the watchdog, bounds a running compile.
        Thread watchdog = new Thread(() -> {
            while (!shuttingDown) {
                try {
                    Thread.sleep(5000);
                } catch (InterruptedException e) {
                    break;
                }
                if (compiling) continue;
                long now = System.currentTimeMillis();
                long idleMs = now - lastActivityMs;
                if (idleMs > idleSeconds * 1000) {
                    System.out.println("Aixfy " + toolName() + " daemon stopping: idle " + (idleMs / 1000) + "s (limit " + idleSeconds + "s)");
                    System.out.flush();
                    System.exit(0);
                }
                if (compileCount >= maxCompiles) {
                    System.out.println("Aixfy " + toolName() + " daemon stopping: reached " + maxCompiles + " compiles");
                    System.out.flush();
                    System.exit(0);
                }
                if (now - startedMs > maxLifetimeSeconds * 1000) {
                    System.out.println("Aixfy " + toolName() + " daemon stopping: lifetime " + maxLifetimeSeconds + "s reached");
                    System.out.flush();
                    System.exit(0);
                }
            }
        }, "aixfy-daemon-watchdog");
        watchdog.setDaemon(true);
        watchdog.start();

        while (!shuttingDown) {
            final Socket socket;
            try {
                socket = server.accept();
            } catch (Exception e) {
                break;
            }
            try {
                handle(socket);
            } catch (Exception e) {
                // One bad connection must never kill the daemon:
                // the client sees the closed socket and falls back
                // to a cold compile.
            } finally {
                try { socket.close(); } catch (Exception ignored) { }
            }
        }
        try { server.close(); } catch (Exception ignored) { }
        System.exit(0);
    }

    private void writeState(int port, long pid) {
        String json = "{\"version\":1,\"port\":" + port + ",\"pid\":" + pid
            + ",\"fingerprint\":\"" + fingerprint + "\",\"nonce\":\"" + nonce
            + "\",\"startedUnix\":" + (startedMs / 1000) + "}";
        try {
            File parent = stateFile.getParentFile();
            if (parent != null) parent.mkdirs();
            // Write-then-rename: a client reading the state file
            // mid-write must never see a half-written port.
            File tmp = new File(parent, stateFile.getName() + ".tmp-" + ProcessHandle.current().pid());
            java.nio.file.Files.writeString(tmp.toPath(), json, StandardCharsets.UTF_8);
            if (!tmp.renameTo(stateFile)) {
                java.nio.file.Files.copy(tmp.toPath(), stateFile.toPath(), java.nio.file.StandardCopyOption.REPLACE_EXISTING);
                tmp.delete();
            }
        } catch (Exception e) {
            System.err.println("error Aixfy " + toolName() + " daemon could not write state file " + stateFile.getAbsolutePath() + ": " + e.getMessage());
            System.exit(1);
        }
    }

    private void handle(Socket socket) throws IOException {
        socket.setSoTimeout(30 * 60 * 1000); // a compile may legitimately take minutes
        java.io.BufferedReader reader = new java.io.BufferedReader(
            new java.io.InputStreamReader(socket.getInputStream(), StandardCharsets.UTF_8));
        OutputStream out = socket.getOutputStream();

        String command = readLine(reader);
        if (command == null) return;
        switch (command) {
            case "STOP": {
                String token = readToken(reader.readLine());
                if (token == null || !TokenGate.isValidToken(token)) {
                    writeError(out, "invalid token");
                    return;
                }
                readLine(reader); // END
                writeExit(out, 0, new byte[0]);
                out.flush();
                System.out.println("Aixfy " + toolName() + " daemon stopping: asked to stop");
                System.out.flush();
                shuttingDown = true;
                break;
            }
            case "COMPILE": {
                String argsFile = null;
                String token = null;
                boolean verbose = false;
                while (true) {
                    String line = readLine(reader);
                    if (line == null) return;
                    if (line.equals("END")) break;
                    if (line.startsWith("ARGS ")) argsFile = line.substring(5);
                    else if (line.startsWith("TOKEN ")) token = line.substring(6);
                    else if (line.startsWith("VERBOSE ")) verbose = line.substring(8).equals("1");
                    else {
                        writeError(out, "unknown request line");
                        return;
                    }
                }
                if (argsFile == null || argsFile.isBlank()) {
                    writeError(out, "missing ARGS");
                    return;
                }
                if (token == null || token.isBlank() || !TokenGate.isValidToken(token)) {
                    writeError(out, "invalid token");
                    return;
                }
                if (!new File(argsFile).isFile()) {
                    writeError(out, "args file not found: " + argsFile);
                    return;
                }
                lastActivityMs = System.currentTimeMillis();
                compiling = true;
                ByteArrayOutputStream captured = new ByteArrayOutputStream();
                int code;
                try {
                    code = runCompile(argsFile, verbose, captured);
                } finally {
                    compiling = false;
                }
                if (countAsCompile(argsFile)) compileCount++;
                lastActivityMs = System.currentTimeMillis();
                if (code == -1) {
                    // runCompile's -1 is a transport failure
                    // (unexpected exception inside the tool),
                    // not a compile failure: answer ERROR so the
                    // client falls back to a cold compile instead
                    // of failing the build on it.
                    String detail = captured.toString(StandardCharsets.UTF_8).lines().findFirst().orElse("unexpected compiler failure");
                    writeError(out, detail);
                    return;
                }
                writeExit(out, code, captured.toByteArray());
                out.flush();
                break;
            }
            default:
                writeError(out, "unknown command");
                break;
        }
    }

    // One line per field; a line longer than the cap is a
    // garbage or hostile client, not a request.
    private static String readLine(java.io.BufferedReader reader) throws IOException {
        String line = reader.readLine();
        if (line != null && line.length() > 65536) return null;
        return line;
    }

    private static String readToken(String line) {
        if (line == null || !line.startsWith("TOKEN ")) return null;
        return line.substring(6);
    }

    private static void writeError(OutputStream out, String message) throws IOException {
        // The message goes on one line: strip newlines so a
        // hostile message cannot forge an EXIT header.
        String clean = message.replace('\n', ' ').replace('\r', ' ');
        out.write(("ERROR " + clean + "\n").getBytes(StandardCharsets.UTF_8));
        out.flush();
    }

    private static void writeExit(OutputStream out, int code, byte[] output) throws IOException {
        String header = "EXIT " + code + " " + output.length + "\n";
        out.write(header.getBytes(StandardCharsets.UTF_8));
        out.write(output);
        out.flush();
    }

    /** Runs {@code body} with System.out/err captured into {@code captured}, restoring them after. Returns the body's value. */
    static int withCapturedOutput(ByteArrayOutputStream captured, IntRun body) {
        PrintStream savedOut = System.out;
        PrintStream savedErr = System.err;
        PrintStream captureStream = new PrintStream(captured, true, StandardCharsets.UTF_8);
        try {
            System.setOut(captureStream);
            System.setErr(captureStream);
            return body.run();
        } finally {
            System.setOut(savedOut);
            System.setErr(savedErr);
            try { captureStream.close(); } catch (Exception ignored) { }
        }
    }

    /** A body returning an int, for withCapturedOutput. */
    interface IntRun { int run(); }

    /** Parses the daemon's own argv (shared by both mains). */
    static String[] parseDaemonArgs(String[] args, String[] stateFileOut) {
        // Returns {fingerprint, nonce, idleSeconds, maxCompiles, maxLifetimeSeconds}
        // and writes the state-file path into stateFileOut[0].
        String fingerprint = "";
        String nonce = "";
        long idleSeconds = 600L;
        int maxCompiles = 25;
        long maxLifetimeSeconds = 1800L;
        for (int i = 0; i < args.length; i++) {
            switch (args[i]) {
                case "--state-file":
                    if (i + 1 < args.length) stateFileOut[0] = args[++i];
                    break;
                case "--fingerprint":
                    if (i + 1 < args.length) fingerprint = args[++i];
                    break;
                case "--nonce":
                    if (i + 1 < args.length) nonce = args[++i];
                    break;
                case "--idle-seconds":
                    if (i + 1 < args.length) {
                        try { idleSeconds = Long.parseLong(args[++i]); } catch (NumberFormatException ignored) { }
                    }
                    break;
                case "--max-compiles":
                    if (i + 1 < args.length) {
                        try { maxCompiles = Integer.parseInt(args[++i]); } catch (NumberFormatException ignored) { }
                    }
                    break;
                case "--max-lifetime-seconds":
                    if (i + 1 < args.length) {
                        try { maxLifetimeSeconds = Long.parseLong(args[++i]); } catch (NumberFormatException ignored) { }
                    }
                    break;
                default:
                    System.err.println("warning: unknown option '" + args[i] + "' ignored");
                    break;
            }
        }
        return new String[]{fingerprint, nonce, Long.toString(idleSeconds), Integer.toString(maxCompiles), Long.toString(maxLifetimeSeconds)};
    }
}
