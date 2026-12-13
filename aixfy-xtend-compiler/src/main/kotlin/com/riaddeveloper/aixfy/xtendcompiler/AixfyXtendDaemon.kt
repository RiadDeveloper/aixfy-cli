package com.riaddeveloper.aixfy.xtendcompiler

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.PrintStream
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.nio.charset.StandardCharsets
import kotlin.concurrent.thread
import kotlin.system.exitProcess

/**
 * AixfyXtendDaemon — the warm-JVM Xtend daemon.
 *
 * The cold path pays for a fresh JVM plus the Xtext/Xbase/EMF/
 * Guice engine class loading on every Xtend build (~4.5s of the
 * XtendTest build in the sandbox, 12.1s on the phone, for one
 * source file — almost all of it JVM start + compiler init, not
 * compilation). This daemon keeps one JVM hot across builds: it
 * loads the engine once, then serves compile requests over a
 * loopback TCP socket, running each compile in-process through
 * [AixfyXtendDriver.run] — the exact same code the cold path
 * runs, with the exact same args file, so a daemon compile and
 * a cold compile produce byte-identical output.
 *
 * Protocol (v1, one TCP connection per request, all lines LF,
 * no line ever contains a newline) — identical to the Kotlin
 * daemon's, so the Go client is shared (see
 * pkg/commands/compiler_daemon.go):
 *
 *   Client -> daemon:
 *     COMPILE
 *     ARGS <absolute path of the AixfyXtend args file>
 *     TOKEN <fresh per-request token, minted by the CLI>
 *     VERBOSE <0|1>
 *     END
 *   or:
 *     STOP
 *     TOKEN <fresh per-request token>
 *     END
 *
 *   Daemon -> client:
 *     STARTED\n   (COMPILE only, when the compile begins: the
 *                  client's compile deadline starts here, so
 *                  queueing behind another compile in the
 *                  single-threaded accept loop does not eat it)
 *     EXIT <code> <outputByteCount>[ retiring]\n<raw output bytes>
 *   "retiring" means this compile reached the compile/lifetime
 *   cap: the daemon deletes its state file before replying and
 *   exits after, and the client starts a replacement in the
 *   background so the next build is warm instead of paying the
 *   cap as a guaranteed cold build.
 *   where code is the compile exit code (0 = compiled, 1 =
 *   compiler error — the output holds the compiler's own
 *   messages, exactly as the cold path prints them), or:
 *     ERROR <message>\n
 *   when the daemon itself could not run the request at all
 *   (bad token, missing args file, unexpected exception). An
 *   ERROR is a transport failure: the client falls back to a
 *   cold compile. An EXIT 1 is a real compile failure and must
 *   NOT be retried cold — it would only print the same errors
 *   twice and waste a full cold compile.
 *
 * Why a fresh token per request: the driver validates the token
 * once per spawn on the cold path, but this JVM serves many
 * compiles, so each request carries its own token and the daemon
 * validates it with [TokenGate.isValidToken]. This jar has no
 * in-JVM token consumer (unlike the Kotlin daemon's kapt
 * processor), so the validated token is never put into the
 * `aixfy.token` system property — it is checked and forgotten.
 *
 * No per-build environment is needed: every compile input
 * arrives in the args file, so one daemon serves any project.
 *
 * Lifecycle (the stray-process rules — a daemon is a JVM
 * holding phone RAM/battery, so it must never outstay its
 * welcome), identical to the Kotlin daemon's:
 * - Idle timeout (default 600s / 10 min): no compile for that
 *   long and the daemon exits by itself. This is the main stray
 *   guard: it needs no help from the app or the CLI.
 * - Max compiles (default 25) and max lifetime (default 30
 *   min): bound the memory the compiler leaks across repeated
 *   in-process runs. After the cap the daemon finishes the
 *   current compile and exits; the next build restarts it.
 * - Explicit stop: `aixfy xtend-daemon stop`, or a STOP
 *   request. The app should call it when it exits.
 * - The state file (<daemon-dir>/daemon.json) holds the port,
 *   pid, fingerprint and start time, plus the random nonce the
 *   starting client passed: the client waits for a state file
 *   carrying its own nonce, so a stale file from a crashed
 *   daemon (same fingerprint, dead port) can never be mistaken
 *   for this start's readiness. The client restarts the
 *   daemon when the fingerprint (xtend jar hash + java
 *   version) no longer matches, so a stale daemon can never
 *   serve a build with mismatched compiler jars.
 *
 * The engine is reused in-process across compiles: the driver
 * creates a fresh CountingCompiler per run from the shared
 * Guice injector, exactly as a fresh JVM would, and the
 * generated Java is written fresh each time. The pin checks
 * (warm vs cold byte-identical on every Xtend fixture) are what
 * prove the reuse is clean — if a warm compile ever differs
 * from the cold one, the daemon is the suspect, not the build.
 */
fun main(args: Array<String>) {
    // Token gate FIRST, exactly like AixfyXtendCompilerKt: this jar
    // only runs under the aixfy CLI.
    try {
        TokenGate.requireValidToken()
    } catch (e: IllegalStateException) {
        System.err.println(e.message)
        exitProcess(1)
    }

    var stateFile: String? = null
    var fingerprint = ""
    var nonce = ""
    var idleSeconds = 600L
    var maxCompiles = 25
    var maxLifetimeSeconds = 1800L
    var i = 0
    while (i < args.size) {
        when (args[i]) {
            "--state-file" -> { stateFile = args.getOrNull(++i) }
            "--fingerprint" -> { fingerprint = args.getOrNull(++i) ?: "" }
            // A random nonce per start, written into the state
            // file: the client waits for a state file carrying
            // ITS nonce, so a stale state file from a crashed
            // daemon (same fingerprint, dead port) is never
            // mistaken for this start's readiness.
            "--nonce" -> { nonce = args.getOrNull(++i) ?: "" }
            "--idle-seconds" -> { idleSeconds = args.getOrNull(++i)?.toLongOrNull() ?: 600L }
            "--max-compiles" -> { maxCompiles = args.getOrNull(++i)?.toIntOrNull() ?: 25 }
            "--max-lifetime-seconds" -> { maxLifetimeSeconds = args.getOrNull(++i)?.toLongOrNull() ?: 1800L }
            else -> System.err.println("warning: unknown option '${args[i]}' ignored")
        }
        i++
    }
    if (stateFile.isNullOrBlank()) {
        System.err.println("error missing required argument: --state-file <path>")
        exitProcess(1)
    }

    val daemon = AixfyXtendDaemon(
        stateFile = File(stateFile),
        fingerprint = fingerprint,
        nonce = nonce,
        idleSeconds = idleSeconds,
        maxCompiles = maxCompiles,
        maxLifetimeSeconds = maxLifetimeSeconds,
    )
    daemon.serve()
}

/** The daemon server. Kept in an object-free class so tests can drive it in-process. */
class AixfyXtendDaemon(
    private val stateFile: File,
    private val fingerprint: String,
    private val nonce: String,
    private val idleSeconds: Long,
    private val maxCompiles: Int,
    private val maxLifetimeSeconds: Long,
) {
    @Volatile private var lastActivityMs = System.currentTimeMillis()
    @Volatile private var compileCount = 0
    @Volatile private var shuttingDown = false
    // handling is true from accept() until the reply is fully
    // written: the watchdog must never kill the daemon
    // mid-request. It used to judge idleness from
    // lastActivityMs, which only moves at COMPILE start and
    // end — so a compile running longer than idleSeconds was
    // killed halfway through, and the client saw an EOF,
    // restarted the daemon and burned a second full compile.
    // Covering the reply write matters too: a watchdog firing
    // between compile end and reply flush exited mid-reply.
    // A slow compile must never be killed for being slow: the
    // client's own per-tool deadline is the bound that applies
    // to a running compile, and the idle/lifetime caps only
    // ever fire between requests. lifecycleLock makes the
    // watchdog's cap decision and the accept loop's
    // handling=true atomic against each other: without it the
    // watchdog could read handling=false, a compile could be
    // accepted, and the watchdog would still exit on the
    // stale idle reading — killing a just-arrived compile at
    // the idle boundary.
    private val lifecycleLock = Any()
    private var handling = false // guarded by lifecycleLock
    private val startedMs = System.currentTimeMillis()

    fun serve() {
        val server = try {
            ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"))
        } catch (e: Exception) {
            System.err.println("error Aixfy Xtend daemon could not listen on 127.0.0.1: ${e.message}")
            exitProcess(1)
        }
        val pid = ProcessHandle.current().pid()
        writeState(server.localPort, pid)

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
        Runtime.getRuntime().addShutdownHook(thread(start = false) { deleteStateIfMine() })

        println("Aixfy Xtend daemon listening on 127.0.0.1:${server.localPort} (pid $pid)")
        System.out.flush()

        // Watchdog: idle timeout, compile cap and lifetime cap.
        // It only ever exits the process; the accept loop below
        // never touches these counters except through the
        // volatile fields. None of the three caps fires while a
        // request is being handled (see handling): the caps bound how
        // long the daemon sits around BETWEEN compiles, and a
        // compile in flight always runs to its answer — the
        // client, not the watchdog, bounds a running compile.
        thread(name = "aixfy-daemon-watchdog", isDaemon = true) {
            while (!shuttingDown) {
                try {
                    Thread.sleep(5000)
                } catch (_: InterruptedException) {
                    break
                }
                var reason: String? = null
                synchronized(lifecycleLock) {
                    if (!handling && !shuttingDown) {
                        val now = System.currentTimeMillis()
                        val idleMs = now - lastActivityMs
                        reason = when {
                            idleMs > idleSeconds * 1000 ->
                                "idle ${idleMs / 1000}s (limit ${idleSeconds}s)"
                            compileCount >= maxCompiles ->
                                "reached $maxCompiles compiles"
                            now - startedMs > maxLifetimeSeconds * 1000 ->
                                "lifetime ${maxLifetimeSeconds}s reached"
                            else -> null
                        }
                        if (reason != null) shuttingDown = true
                    }
                }
                if (reason != null) {
                    println("Aixfy Xtend daemon stopping: $reason")
                    System.out.flush()
                    exitProcess(0)
                }
            }
        }

        while (!shuttingDown) {
            val socket = try {
                server.accept()
            } catch (_: Exception) {
                break
            }
            val refuse = synchronized(lifecycleLock) {
                if (shuttingDown) {
                    // The watchdog (or a retiring compile) decided
                    // to exit while this connection queued: refuse
                    // it — the client falls back to cold and its
                    // starter spawns the replacement.
                    true
                } else {
                    handling = true
                    false
                }
            }
            if (refuse) {
                try { socket.close() } catch (_: Exception) { }
                break
            }
            try {
                handle(socket)
            } catch (_: Exception) {
                // One bad connection must never kill the daemon:
                // the client sees the closed socket and falls back
                // to a cold compile.
            } finally {
                synchronized(lifecycleLock) { handling = false }
                try { socket.close() } catch (_: Exception) { }
            }
        }
        try { server.close() } catch (_: Exception) { }
        exitProcess(0)
    }

    private fun writeState(port: Int, pid: Long) {
        val json = """{"version":1,"port":$port,"pid":$pid,"fingerprint":"$fingerprint","nonce":"$nonce","startedUnix":${startedMs / 1000}}"""
        try {
            stateFile.parentFile?.mkdirs()
            // Write-then-rename: a client reading the state file
            // mid-write must never see a half-written port.
            val tmp = File(stateFile.parentFile, stateFile.name + ".tmp-${ProcessHandle.current().pid()}")
            tmp.writeText(json, Charsets.UTF_8)
            if (!tmp.renameTo(stateFile)) {
                tmp.copyTo(stateFile, overwrite = true)
                tmp.delete()
            }
        } catch (e: Exception) {
            System.err.println("error Aixfy Xtend daemon could not write state file ${stateFile.absolutePath}: ${e.message}")
            exitProcess(1)
        }
    }

    // The request-read phase budget: a client that connects and
    // then stalls (or drip-feeds) must not wedge the
    // single-threaded accept loop. The old 30-minute soTimeout
    // with an unbounded readLine() let one stuck or garbage
    // client hold the daemon — and allocate without bound — for
    // half an hour. 30s total for the whole request (a queued
    // request's bytes are already in the socket buffer when
    // handle() runs, so queueing never eats this), each line
    // capped at 64 KiB while reading, not after.
    private fun handle(socket: Socket) {
        val reader = BoundedLineReader(socket)
        val out = socket.getOutputStream()

        val command = reader.readLine() ?: return
        when (command) {
            "STOP" -> {
                val token = readToken(reader.readLine())
                if (token == null || !TokenGate.isValidToken(token)) {
                    writeError(out, "invalid token")
                    return
                }
                reader.readLine() // END
                writeExit(out, 0, ByteArray(0), false)
                out.flush()
                println("Aixfy Xtend daemon stopping: asked to stop")
                System.out.flush()
                shuttingDown = true
            }
            "COMPILE" -> {
                var argsFile: String? = null
                var token: String? = null
                var verbose = false
                var lines = 0
                while (true) {
                    if (++lines > REQUEST_MAX_LINES) {
                        writeError(out, "too many request lines")
                        return
                    }
                    val line = reader.readLine() ?: return
                    if (line == "END") break
                    when {
                        line.startsWith("ARGS ") -> argsFile = line.removePrefix("ARGS ")
                        line.startsWith("TOKEN ") -> token = line.removePrefix("TOKEN ")
                        line.startsWith("VERBOSE ") -> verbose = line.removePrefix("VERBOSE ") == "1"
                        else -> {
                            writeError(out, "unknown request line")
                            return
                        }
                    }
                }
                if (argsFile.isNullOrBlank()) {
                    writeError(out, "missing ARGS")
                    return
                }
                if (token.isNullOrBlank() || !TokenGate.isValidToken(token)) {
                    writeError(out, "invalid token")
                    return
                }
                if (!File(argsFile).isFile) {
                    writeError(out, "args file not found: $argsFile")
                    return
                }
                // The compile begins now: tell the client, so its
                // deadline measures the compile, not the queue
                // wait behind the previous request.
                out.write("STARTED\n".toByteArray(StandardCharsets.UTF_8))
                out.flush()
                lastActivityMs = System.currentTimeMillis()
                val (code, output) = runCompile(argsFile, verbose)
                compileCount++
                lastActivityMs = System.currentTimeMillis()
                val retiring = compileCount >= maxCompiles ||
                    System.currentTimeMillis() - startedMs > maxLifetimeSeconds * 1000
                if (retiring) {
                    // Delete the state file BEFORE replying and
                    // exit after: the client's background starter
                    // (invoked on the retiring flag) then spawns
                    // the replacement against a clean state
                    // instead of attaching to this dying daemon
                    // and no-oping. The shutdown hook's delete is
                    // nonce-checked, so it cannot remove the
                    // replacement's state file.
                    deleteStateIfMine()
                    shuttingDown = true
                    println("Aixfy Xtend daemon retiring after $compileCount compiles; the client starts a replacement")
                    System.out.flush()
                }
                if (code == -1) {
                    // runCompile's -1 is a transport failure
                    // (unexpected exception inside the compiler),
                    // not a compile failure: answer ERROR so the
                    // client falls back to a cold compile instead
                    // of failing the build on it.
                    val detail = output.toString(StandardCharsets.UTF_8).lineSequence().firstOrNull()
                        ?: "unexpected compiler failure"
                    writeError(out, detail)
                    return
                }
                writeExit(out, code, output, retiring)
                out.flush()
            }
            else -> writeError(out, "unknown command")
        }
    }

    /** Deletes the state file only while it still records this daemon (nonce match). */
    private fun deleteStateIfMine() {
        try {
            if (stateFile.readText().contains("\"nonce\":\"$nonce\"")) {
                stateFile.delete()
            }
        } catch (_: Exception) { }
    }

    /**
     * One bounded line at a time from the request socket: at
     * most [REQUEST_LINE_CAP] bytes per line (enforced while
     * reading — a newline-free garbage stream cannot allocate
     * past the cap), and the whole request read phase bounded
     * by [REQUEST_READ_BUDGET_MS] (the socket timeout is
     * re-armed to the remaining budget before every read, so
     * drip-feeding cannot stretch it). Returns null on a clean
     * EOF before any byte of a line.
     */
    private class BoundedLineReader(private val socket: Socket) {
        private val input = socket.getInputStream()
        private val deadlineMs = System.currentTimeMillis() + REQUEST_READ_BUDGET_MS

        fun readLine(): String? {
            val buf = ByteArrayOutputStream()
            while (true) {
                val remaining = deadlineMs - System.currentTimeMillis()
                if (remaining <= 0) throw java.io.IOException("request read budget exceeded")
                socket.soTimeout = remaining.coerceAtLeast(1).toInt()
                val b = input.read()
                if (b < 0) {
                    return if (buf.size() == 0) null else buf.toString(StandardCharsets.UTF_8)
                }
                if (b == '\n'.code) {
                    val line = buf.toString(StandardCharsets.UTF_8)
                    return line.removeSuffix("\r")
                }
                buf.write(b)
                if (buf.size() > REQUEST_LINE_CAP) {
                    throw java.io.IOException("request line over the $REQUEST_LINE_CAP-byte cap")
                }
            }
        }
    }

    private companion object {
        const val REQUEST_READ_BUDGET_MS = 30_000L
        const val REQUEST_LINE_CAP = 65536
        const val REQUEST_MAX_LINES = 8
    }

    private fun readToken(line: String?): String? {
        if (line == null || !line.startsWith("TOKEN ")) return null
        return line.removePrefix("TOKEN ")
    }

    private fun writeError(out: java.io.OutputStream, message: String) {
        // The message goes on one line: strip newlines so a
        // hostile message cannot forge an EXIT header.
        val clean = message.replace('\n', ' ').replace('\r', ' ')
        out.write("ERROR $clean\n".toByteArray(StandardCharsets.UTF_8))
        out.flush()
    }

    private fun writeExit(out: java.io.OutputStream, code: Int, output: ByteArray, retiring: Boolean) {
        val header = "EXIT $code ${output.size}${if (retiring) " retiring" else ""}\n".toByteArray(StandardCharsets.UTF_8)
        out.write(header)
        out.write(output)
        out.flush()
    }

    /**
     * Runs one compile in-process and captures everything it
     * prints. The engine writes through AixfyXtendLogger (println
     * / System.err) and the Xtext engine's own stdout writes, so
     * both streams are swapped for the duration of the call and
     * restored in the finally — a single-threaded accept loop
     * means no other compile can interleave, and nothing else in
     * this JVM writes to stdout/stderr.
     *
     * The args file is parsed exactly as the cold path parses it
     * (XtendCompilerArgs.parse expands @arg-files itself), and
     * the compile runs through AixfyXtendDriver.run — the same
     * function the cold main calls — so the output is identical.
     */
    private fun runCompile(argsFile: String, verbose: Boolean): Pair<Int, ByteArray> {
        val savedOut = System.out
        val savedErr = System.err
        val captured = ByteArrayOutputStream()
        val captureStream = PrintStream(captured, true, StandardCharsets.UTF_8)
        return try {
            AixfyXtendLogger.verbose = verbose
            System.setOut(captureStream)
            System.setErr(captureStream)
            val parsed = try {
                XtendCompilerArgs.parse(arrayOf("@$argsFile"))
            } catch (e: IllegalArgumentException) {
                captureStream.println("error ${e.message}")
                return Pair(1, captured.toByteArray())
            }
            if (parsed.outputDir.isBlank()) {
                captureStream.println("error Missing required argument: --out <output-directory>")
                return Pair(1, captured.toByteArray())
            }
            if (parsed.sources.isEmpty()) {
                captureStream.println("error No source files or directories specified (use --src <path> or positional args)")
                return Pair(1, captured.toByteArray())
            }
            val code = try {
                AixfyXtendDriver.run(parsed)
            } catch (t: Throwable) {
                // An unexpected exception inside the compiler is a
                // daemon failure, not a compile failure: report it
                // as one (the caller falls back to cold) instead
                // of an EXIT 1, which would fail the build.
                captureStream.println("error Xtend daemon: unexpected compiler failure: ${t.message}")
                return Pair(-1, captured.toByteArray())
            }
            Pair(code, captured.toByteArray())
        } finally {
            System.setOut(savedOut)
            System.setErr(savedErr)
            try { captureStream.close() } catch (_: Exception) { }
        }
    }
}
