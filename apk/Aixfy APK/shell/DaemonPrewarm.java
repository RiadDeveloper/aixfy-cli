package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.Application;
import android.content.ComponentCallbacks2;
import android.content.Context;
import android.os.Bundle;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Iterator;
import java.util.List;
import java.util.Locale;

/**
 * Warms the CLI's compiler daemons in the background so the first
 * build of a session does not pay five cold JVM starts.
 *
 * <p>The CLI side already owns the daemons: {@code aixfy
 * <tool>-daemon start} is idempotent (already warm is a ~0.1s
 * no-op), a daemon a build needs starts itself on first use, any
 * daemon failure falls back to a cold spawn, and every daemon
 * exits by itself after 600s idle (25-compile / 30-minute caps
 * too). This class is only the app-side lifecycle wiring for that
 * contract:</p>
 *
 * <ul>
 *   <li>App launch / return to foreground: Kotlin, Xtend, D8 and
 *       R8 start one by one on a single background worker — never
 *       all at once, so five JVMs never spike RAM/CPU together
 *       and the UI / project list never wait on them. Only once
 *       the install tree is ready ({@link TermuxSetup#isReady});
 *       on a first install MainActivity calls
 *       {@link #onSetupReady} when setup finishes instead.</li>
 *   <li>Project open: the javac daemon starts with the project
 *       folder as its working directory (its fingerprint carries
 *       the project env, so it cannot warm at app launch).
 *       Opening a different project re-runs start there; the CLI
 *       stops and replaces the previous project's daemon itself.
 *       A queued javac start jumps ahead of any launch starts
 *       still waiting — the project the user just opened is the
 *       one about to build.</li>
 *   <li>App exit: all five stop. Android has no app-exit
 *       callback, so exit is "the last started activity stopped
 *       while finishing" (the user backed out of the home
 *       screen). Backgrounding — Home, recents, a permission or
 *       folder-picker trip — stops nothing; returning to the
 *       foreground re-warms only when the last warm-up is older
 *       than {@link #REWARM_WINDOW_MS}, so brief trips away cost
 *       no CLI spawns and a long absence (past the daemons' idle
 *       exit) still comes back warm. A swipe-away from recents
 *       or a process kill runs no callback at all: the detached
 *       daemon JVMs then live on until their 600s idle exit,
 *       which is the backstop for exactly that case.
 *       {@link ComponentCallbacks2#TRIM_MEMORY_COMPLETE} (the
 *       system is about to kill background processes for RAM)
 *       also stops them; the next foreground re-warms.</li>
 * </ul>
 *
 * <p>Failure safety: every start/stop runs on the worker thread
 * with its output drained and a hard timeout, failures are logged
 * and forgotten — never a Toast, never a crash, never a blocked
 * UI. A build whose daemon is missing or cold still succeeds;
 * it just pays the cold start the daemon would have saved.
 * Stops are skipped while a build service is running, so an exit
 * or trim can never kill a daemon out from under a build (the
 * idle exit collects them later instead).</p>
 *
 * <p>{@code AIXFY_NO_DAEMON=1} (and a per-tool
 * {@code AIXFY_<TOOL>_DAEMON=0}) in the app process environment
 * suppresses the matching starts here: the CLI's build path
 * honours those variables itself, but an explicit
 * {@code <tool>-daemon start} does not check them, so the app
 * must not fire starts the user opted out of. Stops still run —
 * stopping a daemon nobody wanted is always safe.</p>
 */
final class DaemonPrewarm {

    private static final String TAG = "DaemonPrewarm";

    /**
     * How long a completed warm-up counts as fresh. Returning to
     * the foreground inside this window spawns nothing; past it,
     * start runs again (idempotent, and the daemons may have
     * idle-exited at 600s while the app was away).
     */
    private static final long REWARM_WINDOW_MS = 5 * 60 * 1000L;

    /**
     * Hard cap on one {@code <tool>-daemon start} CLI run. The
     * CLI bounds itself at a 60s daemon-spawn wait plus a 5-minute
     * warmup-compile wait, so a legitimate start on a slow phone
     * can take minutes; this only kills a wedged CLI process.
     */
    private static final long START_TIMEOUT_MS = 7 * 60 * 1000L;

    /** Hard cap on one {@code <tool>-daemon stop} CLI run. */
    private static final long STOP_TIMEOUT_MS = 30 * 1000L;

    /** One daemon the app can start/stop through the CLI. */
    private static final class Daemon {
        final String command; // e.g. "kotlin-daemon"
        final String envVar;  // e.g. "AIXFY_KOTLIN_DAEMON"

        Daemon(String command, String envVar) {
            this.command = command;
            this.envVar = envVar;
        }
    }

    /** Warmed at app launch, in this order, one at a time. */
    private static final Daemon[] LAUNCH_DAEMONS = {
            new Daemon("kotlin-daemon", "AIXFY_KOTLIN_DAEMON"),
            new Daemon("xtend-daemon", "AIXFY_XTEND_DAEMON"),
            new Daemon("d8-daemon", "AIXFY_D8_DAEMON"),
            new Daemon("r8-daemon", "AIXFY_R8_DAEMON"),
    };

    private static final Daemon JAVAC_DAEMON =
            new Daemon("javac-daemon", "AIXFY_JAVAC_DAEMON");

    /** Every daemon, for the exit/trim stop. */
    private static final Daemon[] ALL_DAEMONS = {
            LAUNCH_DAEMONS[0], LAUNCH_DAEMONS[1], JAVAC_DAEMON,
            LAUNCH_DAEMONS[2], LAUNCH_DAEMONS[3],
    };

    /** Config file names the CLI recognises, in its own order. */
    private static final String[] CONFIG_NAMES = {
            "aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml",
    };

    private enum Kind { START_LAUNCH, START_JAVAC, STOP_ALL }

    private static final class Task {
        final Kind kind;
        final Daemon daemon;      // null for STOP_ALL
        final File workDir;       // project dir for START_JAVAC
        final int epoch;          // stale after a stop is queued

        Task(Kind kind, Daemon daemon, File workDir, int epoch) {
            this.kind = kind;
            this.daemon = daemon;
            this.workDir = workDir;
            this.epoch = epoch;
        }
    }

    private static final Object LOCK = new Object();
    private static final ArrayDeque<Task> QUEUE = new ArrayDeque<>();

    private static Context appContext;
    private static Thread worker;
    private static int startedCount;
    private static boolean foreground;
    private static int epoch;

    /** Launch starts queued or running (dedupe + warm marking). */
    private static int pendingLaunch;
    private static boolean launchFailed;
    private static long launchWarmAtMs;

    /** Javac project queued/running, and the last warm one. */
    private static String javacPendingPath;
    private static String javacWarmPath;
    private static long javacWarmAtMs;

    private static boolean stopPending;

    /** The CLI process the worker is waiting on, if any. */
    private static volatile Process currentProcess;
    private static volatile boolean currentIsStart;

    private DaemonPrewarm() {
    }

    // ------------------------------------------------------------------
    // Lifecycle wiring (called from AixfyApplication)
    // ------------------------------------------------------------------

    /** Registers the activity tracking. Called once per process. */
    static void install(Application app) {
        synchronized (LOCK) {
            appContext = app.getApplicationContext();
        }
        app.registerActivityLifecycleCallbacks(
                new Application.ActivityLifecycleCallbacks() {
                    @Override
                    public void onActivityCreated(Activity activity, Bundle state) {
                    }

                    @Override
                    public void onActivityStarted(Activity activity) {
                        onActivityStartedCount();
                    }

                    @Override
                    public void onActivityResumed(Activity activity) {
                    }

                    @Override
                    public void onActivityPaused(Activity activity) {
                    }

                    @Override
                    public void onActivityStopped(Activity activity) {
                        onActivityStoppedCount(activity.isFinishing());
                    }

                    @Override
                    public void onActivitySaveInstanceState(Activity activity, Bundle state) {
                    }

                    @Override
                    public void onActivityDestroyed(Activity activity) {
                    }
                });
    }

    private static void onActivityStartedCount() {
        synchronized (LOCK) {
            startedCount++;
            if (startedCount == 1) {
                // App launch, or back from the background. A stop
                // queued by an exit/trim that never got to run is
                // moot now — the app did not exit after all.
                foreground = true;
                cancelPendingStopLocked();
                maybeQueueLaunchLocked();
            }
        }
    }

    private static void onActivityStoppedCount(boolean finishing) {
        synchronized (LOCK) {
            if (startedCount > 0) {
                startedCount--;
            }
            if (startedCount != 0) {
                return; // navigating between activities
            }
            foreground = false;
            if (finishing) {
                // The last activity is finishing: the user backed
                // out of the app. Not finishing means backgrounded
                // (Home / recents / system screen) — keep the
                // daemons warm for the return.
                queueStopAllLocked("app exit");
            }
        }
    }

    /**
     * System RAM pressure. Only the last-resort level stops the
     * daemons: UI-hidden is ordinary backgrounding, and the
     * running levels fire while the user is still in the app.
     */
    static void onTrimMemory(int level) {
        if (level >= ComponentCallbacks2.TRIM_MEMORY_COMPLETE) {
            synchronized (LOCK) {
                queueStopAllLocked("memory trim");
            }
        }
    }

    // ------------------------------------------------------------------
    // Warm-up triggers
    // ------------------------------------------------------------------

    /**
     * MainActivity's setup thread finished: the install tree is
     * ready now (first install / app update). On a normal launch
     * the foreground trigger already queued the warm-up and this
     * dedupes to nothing.
     */
    static void onSetupReady(Context context) {
        synchronized (LOCK) {
            rememberContextLocked(context);
            if (foreground) {
                maybeQueueLaunchLocked();
            }
        }
    }

    /**
     * A project was opened (editor, or a terminal opened for it
     * by hand): warm the javac daemon inside that project.
     * Re-opening the same project inside the re-warm window, or
     * while its start is already queued/running, spawns nothing.
     */
    static void warmJavac(Context context, File projectDir) {
        if (projectDir == null) {
            return;
        }
        synchronized (LOCK) {
            rememberContextLocked(context);
            String path = projectDir.getAbsolutePath();
            long now = System.currentTimeMillis();
            if (path.equals(javacPendingPath)) {
                return;
            }
            if (path.equals(javacWarmPath)
                    && now - javacWarmAtMs < REWARM_WINDOW_MS) {
                return;
            }
            // A different project supersedes a queued (not yet
            // running) javac start for the previous one.
            removeQueuedLocked(Kind.START_JAVAC);
            javacPendingPath = path;
            // Front of the queue: ahead of launch starts still
            // waiting, behind whatever is already running.
            QUEUE.addFirst(new Task(Kind.START_JAVAC, JAVAC_DAEMON,
                    projectDir, epoch));
            ensureWorkerLocked();
            LOCK.notifyAll();
        }
    }

    private static void maybeQueueLaunchLocked() {
        if (appContext == null || pendingLaunch > 0) {
            return;
        }
        long now = System.currentTimeMillis();
        if (launchWarmAtMs != 0 && now - launchWarmAtMs < REWARM_WINDOW_MS) {
            return;
        }
        launchFailed = false;
        for (Daemon daemon : LAUNCH_DAEMONS) {
            QUEUE.addLast(new Task(Kind.START_LAUNCH, daemon, null, epoch));
            pendingLaunch++;
        }
        ensureWorkerLocked();
        LOCK.notifyAll();
    }

    private static void queueStopAllLocked(String reason) {
        // Nothing queued may start after this stop, and a start
        // already running is cut short so the stops are not stuck
        // behind a multi-minute warmup. Destroying the start CLI
        // process is safe either way: if its daemon JVM already
        // spawned, the stop below stops it; if not, nothing runs.
        // This clearing happens even when a stop is already
        // pending: starts queued behind that stop (the user came
        // back, then left again) must not survive this exit.
        epoch++;
        removeQueuedLocked(Kind.START_LAUNCH);
        removeQueuedLocked(Kind.START_JAVAC);
        pendingLaunch = 0;
        javacPendingPath = null;
        if (stopPending) {
            return;
        }
        stopPending = true;
        QUEUE.addFirst(new Task(Kind.STOP_ALL, null, null, epoch));
        Process proc = currentProcess;
        if (proc != null && currentIsStart) {
            proc.destroy();
        }
        Log.i(TAG, "Stopping compiler daemons (" + reason + ")");
        ensureWorkerLocked();
        LOCK.notifyAll();
    }

    private static void cancelPendingStopLocked() {
        if (!stopPending) {
            return;
        }
        // Only a stop still sitting in the queue can be cancelled;
        // one already running finishes, and the starts queued
        // behind it simply run after it.
        if (removeQueuedLocked(Kind.STOP_ALL)) {
            stopPending = false;
        }
    }

    /** Removes queued tasks of one kind; true when any went. */
    private static boolean removeQueuedLocked(Kind kind) {
        boolean removed = false;
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            if (it.next().kind == kind) {
                it.remove();
                removed = true;
            }
        }
        return removed;
    }

    private static void rememberContextLocked(Context context) {
        if (appContext == null && context != null) {
            appContext = context.getApplicationContext();
        }
    }

    // ------------------------------------------------------------------
    // Worker: one CLI command at a time, ever
    // ------------------------------------------------------------------

    private static void ensureWorkerLocked() {
        if (worker != null) {
            return;
        }
        worker = new Thread(DaemonPrewarm::workerLoop, "aixfy-daemon-prewarm");
        worker.setDaemon(true);
        worker.setPriority(Thread.MIN_PRIORITY);
        worker.start();
    }

    private static void workerLoop() {
        while (true) {
            Task task;
            synchronized (LOCK) {
                while (QUEUE.isEmpty()) {
                    try {
                        LOCK.wait();
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        return;
                    }
                }
                task = QUEUE.removeFirst();
            }
            try {
                runTask(task);
            } catch (Throwable t) {
                // The worker must survive anything a task throws;
                // a dead worker would silently end all warming.
                Log.w(TAG, "Daemon task failed", t);
                finishTask(task, false);
            }
        }
    }

    private static void runTask(Task task) {
        switch (task.kind) {
            case START_LAUNCH:
                finishTask(task, runStart(task, null));
                break;
            case START_JAVAC:
                finishTask(task, runStart(task, task.workDir));
                break;
            case STOP_ALL:
                try {
                    runStopAll();
                } finally {
                    synchronized (LOCK) {
                        stopPending = false;
                    }
                }
                break;
        }
    }

    /** Bookkeeping after a start task, success or failure. */
    private static void finishTask(Task task, boolean ok) {
        synchronized (LOCK) {
            if (task.kind == Kind.START_LAUNCH) {
                if (pendingLaunch > 0) {
                    pendingLaunch--;
                }
                if (!ok) {
                    launchFailed = true;
                }
                if (pendingLaunch == 0 && !launchFailed
                        && task.epoch == epoch) {
                    launchWarmAtMs = System.currentTimeMillis();
                }
            } else if (task.kind == Kind.START_JAVAC) {
                String path = task.workDir.getAbsolutePath();
                if (path.equals(javacPendingPath)) {
                    javacPendingPath = null;
                }
                if (ok && task.epoch == epoch) {
                    javacWarmPath = path;
                    javacWarmAtMs = System.currentTimeMillis();
                }
            }
        }
    }

    /**
     * One {@code <tool>-daemon start}. {@code projectDir} is the
     * javac working directory, null for the launch daemons (any
     * directory works; the app files dir always exists).
     */
    private static boolean runStart(Task task, File projectDir) {
        Context ctx;
        synchronized (LOCK) {
            if (task.epoch != epoch) {
                return false; // a stop superseded this start
            }
            ctx = appContext;
        }
        if (ctx == null || daemonOptedOut(task.daemon)) {
            // Opted out counts as done: the user does not want
            // this daemon, so the warm-up is not "failed" and the
            // re-warm window still applies.
            return true;
        }
        if (!TermuxSetup.isReady(ctx)) {
            // Install tree not ready yet (first install still
            // extracting, or setup failed). MainActivity re-triggers
            // on setup success; a build before that self-heals the
            // bundle through CliBridge and cold-starts its daemon.
            Log.i(TAG, "Skipping " + task.daemon.command
                    + " start: setup not ready");
            return false;
        }
        File workDir = projectDir;
        if (workDir != null && !isProjectDir(workDir)) {
            // No aixfy.yml: not an extension project (a plain
            // folder in the editor, the terminal's default dir).
            // Warming javac there would fingerprint the wrong env
            // and the first real build would restart it anyway.
            return true;
        }
        if (workDir == null) {
            workDir = ctx.getFilesDir();
        }
        return runCli(ctx, new String[]{task.daemon.command, "start"},
                workDir, START_TIMEOUT_MS, true);
    }

    private static void runStopAll() {
        Context ctx;
        synchronized (LOCK) {
            ctx = appContext;
        }
        if (ctx == null) {
            return;
        }
        if (!TermuxSetup.isReady(ctx)) {
            // No ready install tree means no daemon was ever
            // started from it — and running the CLI now would make
            // CliBridge extract the whole bundle on the exit path
            // just to stop nothing. Any daemon left over from
            // before an app update idle-exits instead.
            return;
        }
        if (AixfyBuildService.isRunning()) {
            // A build is running: never stop its daemons under
            // it. They idle-exit on their own instead.
            Log.i(TAG, "Build running; leaving daemons to idle-exit");
            return;
        }
        for (Daemon daemon : ALL_DAEMONS) {
            runCli(ctx, new String[]{daemon.command, "stop"},
                    ctx.getFilesDir(), STOP_TIMEOUT_MS, false);
        }
        synchronized (LOCK) {
            launchWarmAtMs = 0;
            javacWarmPath = null;
            javacWarmAtMs = 0;
        }
    }

    /**
     * Runs one CLI command to completion on the worker thread:
     * both output streams drained (a full pipe must never wedge
     * the CLI), a hard timeout, everything logged and swallowed.
     * Returns true only on exit code 0.
     */
    private static boolean runCli(Context ctx, String[] args, File workDir,
                                  long timeoutMs, boolean isStart) {
        Process proc;
        try {
            proc = CliBridge.runCli(ctx, args, workDir,
                    (java.util.Map<String, String>) null);
        } catch (Throwable t) {
            Log.w(TAG, "Could not run aixfy " + args[0] + " " + args[1], t);
            return false;
        }
        currentProcess = proc;
        currentIsStart = isStart;
        List<String> lastLines = new ArrayList<>();
        Thread outDrain = drainThread(proc.getInputStream(), lastLines);
        Thread errDrain = drainThread(proc.getErrorStream(), lastLines);
        outDrain.start();
        errDrain.start();
        try {
            long deadline = System.currentTimeMillis() + timeoutMs;
            while (true) {
                try {
                    int code = proc.exitValue();
                    if (code != 0) {
                        Log.w(TAG, "aixfy " + args[0] + " " + args[1]
                                + " exited " + code + lastLineSuffix(lastLines));
                    } else {
                        Log.i(TAG, "aixfy " + args[0] + " " + args[1]
                                + " done" + lastLineSuffix(lastLines));
                    }
                    return code == 0;
                } catch (IllegalThreadStateException stillRunning) {
                    if (System.currentTimeMillis() >= deadline) {
                        Log.w(TAG, "aixfy " + args[0] + " " + args[1]
                                + " timed out after " + timeoutMs + "ms; killing it");
                        proc.destroy();
                        return false;
                    }
                    Thread.sleep(100);
                }
            }
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            proc.destroy();
            return false;
        } finally {
            currentProcess = null;
            currentIsStart = false;
            joinQuietly(outDrain);
            joinQuietly(errDrain);
        }
    }

    /** Drains one process stream, keeping only its last line. */
    private static Thread drainThread(final InputStream stream,
                                      final List<String> lastLines) {
        Thread thread = new Thread(() -> {
            try (BufferedReader reader = new BufferedReader(
                    new InputStreamReader(stream, StandardCharsets.UTF_8))) {
                String line;
                while ((line = reader.readLine()) != null) {
                    synchronized (lastLines) {
                        lastLines.clear();
                        lastLines.add(line);
                    }
                }
            } catch (Throwable ignored) {
                // A broken pipe on a killed CLI is expected noise.
            }
        }, "aixfy-daemon-drain");
        thread.setDaemon(true);
        return thread;
    }

    private static String lastLineSuffix(List<String> lastLines) {
        synchronized (lastLines) {
            return lastLines.isEmpty() ? "" : ": " + lastLines.get(0);
        }
    }

    private static void joinQuietly(Thread thread) {
        try {
            thread.join(2000);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    // ------------------------------------------------------------------
    // Small helpers
    // ------------------------------------------------------------------

    private static boolean isProjectDir(File dir) {
        if (dir == null || !dir.isDirectory()) {
            return false;
        }
        for (String name : CONFIG_NAMES) {
            if (new File(dir, name).isFile()) {
                return true;
            }
        }
        return false;
    }

    /**
     * True when the environment opts this daemon out, mirroring
     * the CLI's own enablement rules: {@code AIXFY_NO_DAEMON}
     * truthy disables every daemon and wins over everything; a
     * per-tool variable set to a falsy value disables that tool.
     */
    private static boolean daemonOptedOut(Daemon daemon) {
        if (isTruthy(System.getenv("AIXFY_NO_DAEMON"))) {
            return true;
        }
        String value = System.getenv(daemon.envVar);
        if (value == null) {
            return false;
        }
        switch (value.trim().toLowerCase(Locale.ROOT)) {
            case "0":
            case "false":
            case "no":
            case "off":
            case "":
                return true;
            default:
                return false;
        }
    }

    private static boolean isTruthy(String value) {
        if (value == null) {
            return false;
        }
        switch (value.trim().toLowerCase(Locale.ROOT)) {
            case "1":
            case "true":
            case "yes":
            case "on":
                return true;
            default:
                return false;
        }
    }
}
