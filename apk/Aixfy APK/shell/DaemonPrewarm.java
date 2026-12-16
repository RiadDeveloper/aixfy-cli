package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.Application;
import android.content.ComponentCallbacks2;
import android.content.Context;
import android.content.SharedPreferences;
import android.os.Bundle;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Iterator;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;

/**
 * Warms the CLI's compiler daemons in the background so the first
 * build of a session does not pay cold JVM starts.
 *
 * <p>The CLI side already owns the daemons: {@code aixfy
 * <tool>-daemon start} is idempotent (already warm is a ~0.1s
 * no-op), a build serves through its daemons whenever they
 * are physically usable (warm, live-but-starting, queued
 * behind an in-flight warmup, or spawned bounded by the
 * phase itself) and compiles cold only when a daemon cannot
 * serve, with the reason in the build log. Every daemon
 * exits by itself after 1800s idle (50-compile / 2-hour caps
 * too). This class is only the app-side lifecycle wiring for
 * that contract: warming ahead of the build so the first
 * phase is warm instead of merely daemon-served. Which
 * daemons a project needs is decided by {@link PrewarmPlan}
 * (language-aware, mirroring the CLI).</p>
 *
 * <ul>
 *   <li>App launch / return to foreground: a minimal set warms
 *       in parallel — the last-used language daemon(s) (recorded
 *       on every project open, so the common case is warm before
 *       the user even picks the project), R8 and D8. The other
 *       language daemon stays cold until its project opens: one
 *       language JVM resident, not both. Only once the install
 *       tree is ready ({@link TermuxSetup#isReady}); on a first
 *       install MainActivity calls {@link #onSetupReady} when
 *       setup finishes instead.</li>
 *   <li>Project open (editor, or a terminal opened for it by
 *       hand): the project's needed set warms in parallel —
 *       Xtend project: xtend+javac+r8+d8; Kotlin:
 *       kotlin+javac+r8+d8; Java: javac+d8 (+r8 when
 *       configured); mixed: both language daemons. The javac
 *       daemon starts with the project folder as its working
 *       directory (its fingerprint carries the project env);
 *       opening a different project re-runs start there and the
 *       CLI replaces the previous project's daemon itself.
 *       Queued starts for a language the new project does not
 *       need are dropped, so a non-needed daemon never blocks
 *       or contends with the needed ones; one already running
 *       is left to finish (cancelling it safely is not
 *       possible — see below).</li>
 *   <li>Parallel starts: a bounded pool of normal-priority
 *       workers, spawns staggered {@link #STAGGER_MS} apart so
 *       five JVMs never fork in the same instant, but no start
 *       waits for another's warmup to finish. Normal priority
 *       matters: child JVMs inherit the forking thread's
 *       scheduling priority, and the old single MIN_PRIORITY
 *       worker starved every daemon it spawned.</li>
 *   <li>Build pause: while a build runs, no NEW prewarm start
 *       launches (it would contend with the build's phases,
 *       which spawn-and-serve through the daemons themselves);
 *       queued starts fire when the build ends. The pause is
 *       capped ({@link #BUILD_PAUSE_CAP_MS}) so a stuck build
 *       signal can never strand the queue for the session.
 *       Already-running warmups are never cancelled for a build
 *       — destroying the start CLI process does not reliably
 *       stop the daemon JVM behind it, and the CLI's own locks
 *       make the overlap safe, just contended. The build signal
 *       is the foreground build service (editor Build button)
 *       plus a terminal flag for typed {@code build}/{@code
 *       check} commands, which never start that service.</li>
 *   <li>App exit: all five stop, in parallel. Android has no
 *       app-exit callback, so exit is "the last started activity
 *       stopped while finishing" (the user backed out of the
 *       home screen). Backgrounding — Home, recents, a
 *       permission or folder-picker trip — stops nothing;
 *       returning to the foreground re-warms daemons whose
 *       last warm-up is older than {@link #REWARM_WINDOW_MS}
 *       — short, because a daemon can die while the app is
 *       away (idle exit, LMK/phantom kill) and the app cannot
 *       see that without asking; the start is idempotent, so
 *       re-asking costs a ~0.1s no-op when it is still warm.
 *       A swipe-away from recents or a process kill runs
 *       no callback at all: the detached daemon JVMs then live
 *       on until their 1800s idle exit, which is the backstop
 *       for exactly that case.
 *       {@link ComponentCallbacks2#TRIM_MEMORY_COMPLETE} (the
 *       system is about to kill background processes for RAM)
 *       also stops them; the next foreground re-warms.</li>
 * </ul>
 *
 * <p>Failure safety: every start/stop runs on a pool worker with
 * its output drained and a hard timeout, failures are logged and
 * forgotten — never a Toast, never a crash, never a blocked UI.
 * A build whose daemon is missing or cold still succeeds; it
 * just pays the cold start the daemon would have saved. Stops
 * are skipped while a build is running, so an exit or trim can
 * never kill a daemon out from under a build (the idle exit
 * collects them later instead).</p>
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
     * How long a completed warm-up counts as fresh. A trigger
     * inside this window spawns nothing for that daemon; past
     * it, start runs again. Deliberately short (15s; 90s and
     * 5m before): a warm no-op start costs ~0.1s, so a daemon
     * the system killed is caught almost at once instead of
     * being trusted for a minute and a half.
     * the window is only burst dedupe, not a liveness claim —
     * a daemon warmed 4 minutes ago may since have been
     * killed by the system (LMK/phantom) or idle-exited, and
     * trusting the timestamp skipped the restart that would
     * have made the next build warm. Re-asking is cheap: the
     * CLI start on a warm daemon is a ~0.1s no-op.
     */
    private static final long REWARM_WINDOW_MS = 15 * 1000L;

    /**
     * Hard cap on one {@code <tool>-daemon start} CLI run. The
     * CLI bounds itself at a 60s daemon-spawn wait plus a 5-minute
     * warmup-compile wait, so a legitimate start on a slow phone
     * can take minutes; this only kills a wedged CLI process.
     */
    private static final long START_TIMEOUT_MS = 7 * 60 * 1000L;

    /**
     * Hard cap on one {@code <tool>-daemon stop} CLI run. The CLI
     * bounds its own stop wait at 120s (daemonStopTimeout in
     * pkg/commands/compiler_daemon.go — keep the two in step):
     * the STOP request queues behind a running compile/warmup, so
     * a legitimate stop can take that long. This cap sits above
     * it (150s) so the app never kills a stop the CLI would have
     * completed, which used to leave the daemon running past
     * app exit.
     */
    private static final long STOP_TIMEOUT_MS = 150 * 1000L;

    /** Pool size: one worker per daemon, all five can start at once. */
    private static final int POOL_SIZE = 5;

    /**
     * Delay between spawns inside one batch. The batch order
     * is language-first (PrewarmPlan), and the stagger gives
     * that language warmup a real head start before the
     * javac/R8/D8 warmups start competing for the phone's
     * cores — at 400ms all four were effectively simultaneous
     * and the language daemon, the one the first phase waits
     * on, finished last. Still far too short to serialise
     * warmups (the slowest, Kotlin, takes ~14s in the sandbox,
     * far longer on the phone).
     */
    private static final long STAGGER_MS = 1200L;

    /**
     * How long the first daemon in a batch (the language
     * daemon, by PrewarmPlan order) warms ALONE before the
     * rest join. Parallel warmups starve each other: measured
     * Kotlin warmup 16s alone vs 44s with javac/R8/D8
     * competing, and the language daemon is the one the first
     * build phase waits on, so it finished last and a 1-file
     * Kotlin build sat at "Still working (30s elapsed)" on
     * the phone (2026-12-16). R8/D8 are needed late in build
     * order and javac overlaps the build itself; delaying
     * them costs nothing.
     */
    private static final long LANGUAGE_HEAD_START_MS = 20 * 1000L;

    /**
     * A project planned this recently is not re-scanned (editor
     * onCreate + onResume fire back to back). Past it, a resume
     * re-plans, so a first .kt/.xtend file added while editing
     * still warms its daemon.
     */
    private static final long PLAN_RECENT_MS = 15 * 1000L;

    /**
     * Build-pause safety cap: if the build signal stays on this
     * long (a stuck service, a killed terminal), queued starts
     * run anyway instead of starving for the whole session.
     */
    private static final long BUILD_PAUSE_CAP_MS = 5 * 60 * 1000L;

    /**
     * How long a typed terminal build holds the build flag
     * without an explicit clear (the clear normally lands on
     * command exit; this only bounds a lost clear).
     */
    private static final long TERMINAL_BUILD_FLAG_MS = 20 * 60 * 1000L;

    /**
     * A queued stop waits this long for running starts to die
     * before running anyway (the CLI's per-daemon locks make
     * the overlap safe; this just avoids the contention).
     */
    private static final long STOP_WAIT_STARTS_MS = 10 * 1000L;

    /** Last-used languages ("kotlin", "xtend", "java", comma-joined). */
    private static final String PREF_LAST_LANGUAGES = "prewarm_last_languages";

    /** One daemon the app can start/stop through the CLI. */
    private static final class Daemon {
        final String command; // e.g. "kotlin-daemon"
        final String envVar;  // e.g. "AIXFY_KOTLIN_DAEMON"

        Daemon(String command, String envVar) {
            this.command = command;
            this.envVar = envVar;
        }
    }

    private static final Map<String, Daemon> DAEMONS = new HashMap<>();

    static {
        DAEMONS.put(PrewarmPlan.KOTLIN,
                new Daemon(PrewarmPlan.KOTLIN, "AIXFY_KOTLIN_DAEMON"));
        DAEMONS.put(PrewarmPlan.XTEND,
                new Daemon(PrewarmPlan.XTEND, "AIXFY_XTEND_DAEMON"));
        DAEMONS.put(PrewarmPlan.JAVAC,
                new Daemon(PrewarmPlan.JAVAC, "AIXFY_JAVAC_DAEMON"));
        DAEMONS.put(PrewarmPlan.D8,
                new Daemon(PrewarmPlan.D8, "AIXFY_D8_DAEMON"));
        DAEMONS.put(PrewarmPlan.R8,
                new Daemon(PrewarmPlan.R8, "AIXFY_R8_DAEMON"));
    }

    /** Every daemon, for the exit/trim stop. */
    private static final Daemon[] ALL_DAEMONS = {
            DAEMONS.get(PrewarmPlan.KOTLIN), DAEMONS.get(PrewarmPlan.XTEND),
            DAEMONS.get(PrewarmPlan.JAVAC), DAEMONS.get(PrewarmPlan.D8),
            DAEMONS.get(PrewarmPlan.R8),
    };

    private enum Kind { PLAN_PROJECT, START, STOP_ALL }

    private static final class Task {
        final Kind kind;
        final Daemon daemon;      // START only
        final File workDir;       // project dir (PLAN, javac START)
        final int epoch;          // stale after a stop is queued
        final long notBeforeMs;   // stagger gate (START only)

        Task(Kind kind, Daemon daemon, File workDir, int epoch, long notBeforeMs) {
            this.kind = kind;
            this.daemon = daemon;
            this.workDir = workDir;
            this.epoch = epoch;
            this.notBeforeMs = notBeforeMs;
        }

        /** Dedupe key: per daemon, per project for javac. */
        String startKey() {
            if (daemon.command.equals(PrewarmPlan.JAVAC) && workDir != null) {
                return daemon.command + "@" + workDir.getAbsolutePath();
            }
            return daemon.command;
        }
    }

    private static final Object LOCK = new Object();
    private static final ArrayDeque<Task> QUEUE = new ArrayDeque<>();

    private static Context appContext;
    private static boolean poolStarted;
    private static int startedCount;
    private static boolean foreground;
    private static int epoch;

    /** Start keys queued or running (dedupe). */
    private static final Set<String> pendingStarts = new HashSet<>();
    /** Daemon command -> last successful warm-up (javac excluded). */
    private static final Map<String, Long> warmAtMs = new HashMap<>();
    /** Javac project last warmed, and when. */
    private static String javacWarmPath;
    private static long javacWarmAtMs;

    /** Project path with a plan queued/running, and recent plans. */
    private static String planPendingPath;
    private static final Map<String, Long> recentPlans = new HashMap<>();

    private enum StopState { NONE, QUEUED, RUNNING }

    private static StopState stopState = StopState.NONE;
    private static long stopQueuedAtMs;
    private static int runningStarts;
    /** When queued starts first paused for a running build. */
    private static long buildPauseSinceMs;
    /** Last START pickup, for the global stagger gate. */
    private static long lastStartPickMs;
    private static boolean buildPauseCapLogged;

    /** Start CLI processes currently running (destroyed on stop). */
    private static final Set<Process> runningStartProcesses = new HashSet<>();

    /** Typed terminal build flag expiry (0 = no typed build). */
    private static volatile long terminalBuildUntilMs;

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
     * by hand): plan its needed set on a pool worker (the source
     * scan never runs on the UI thread) and warm those daemons
     * in parallel. Re-opening inside the recent-plan window, or
     * while its plan is already queued/running, spawns nothing;
     * per-daemon re-warm windows dedupe the starts themselves.
     */
    static void warmForProject(Context context, File projectDir) {
        if (projectDir == null) {
            return;
        }
        synchronized (LOCK) {
            rememberContextLocked(context);
            String path = projectDir.getAbsolutePath();
            if (path.equals(planPendingPath)) {
                return;
            }
            Long plannedAt = recentPlans.get(path);
            if (plannedAt != null
                    && System.currentTimeMillis() - plannedAt < PLAN_RECENT_MS) {
                return;
            }
            planPendingPath = path;
            QUEUE.addLast(new Task(Kind.PLAN_PROJECT, null, projectDir, epoch, 0));
            ensurePoolLocked();
            LOCK.notifyAll();
        }
    }

    /**
     * The user picked a language in the create dialog: start
     * that language daemon warming NOW, while they still type
     * the name/package/author — the dialog time is the only
     * head start a brand-new project gets, and without it the
     * first build always paid the full cold compile
     * (2026-12-16). Java needs no language daemon (javac
     * warms with the project). Picking a language and then
     * cancelling leaves one idle JVM, which idle-exits.
     */
    static void warmForLanguage(Context context, String language) {
        if (language == null) {
            return;
        }
        String command = null;
        if (language.equalsIgnoreCase("kotlin")) {
            command = PrewarmPlan.KOTLIN;
        } else if (language.equalsIgnoreCase("xtend")) {
            command = PrewarmPlan.XTEND;
        }
        if (command == null) {
            return;
        }
        synchronized (LOCK) {
            rememberContextLocked(context);
            if (queueStartsLocked(
                    java.util.Collections.singletonList(command), null)) {
                Log.i(TAG, "Create-dialog prewarm: " + command);
            }
        }
    }

    /**
     * A typed terminal build/check started or ended. Typed
     * builds never start the foreground build service (only the
     * editor Build button does), so the terminal reports them
     * here: prewarm starts pause while one runs, and an exit /
     * trim stop leaves its daemons alone. The flag self-expires
     * so a lost clear cannot pause warming for the session.
     */
    static void setTerminalBuildRunning(boolean running) {
        terminalBuildUntilMs = running
                ? System.currentTimeMillis() + TERMINAL_BUILD_FLAG_MS : 0;
        synchronized (LOCK) {
            LOCK.notifyAll();
        }
    }

    /** True while any build signal is on (service or typed). */
    private static boolean buildRunning() {
        return AixfyBuildService.isRunning()
                || System.currentTimeMillis() < terminalBuildUntilMs;
    }

    private static void maybeQueueLaunchLocked() {
        if (appContext == null) {
            return;
        }
        List<String> commands =
                PrewarmPlan.launchDaemons(readLastLanguagesLocked());
        if (queueStartsLocked(commands, null)) {
            Log.i(TAG, "Launch prewarm: " + commands);
        }
    }

    /**
     * Queues one batch of starts with the stagger spread across
     * the starts actually queued (deduped / still-fresh daemons
     * consume no slot). {@code projectDir} is the javac working
     * directory, null at launch (no javac in the launch set).
     * Returns true when anything was queued.
     */
    private static boolean queueStartsLocked(List<String> commands, File projectDir) {
        long now = System.currentTimeMillis();
        int slot = 0;
        for (String command : commands) {
            Daemon daemon = DAEMONS.get(command);
            if (daemon == null) {
                continue;
            }
            File workDir = command.equals(PrewarmPlan.JAVAC) ? projectDir : null;
            long delayMs = slot == 0 ? 0
                    : LANGUAGE_HEAD_START_MS + (slot - 1) * STAGGER_MS;
            Task task = new Task(Kind.START, daemon, workDir, epoch,
                    now + delayMs);
            if (pendingStarts.contains(task.startKey())) {
                continue;
            }
            if (isFreshLocked(command, workDir, now)) {
                continue;
            }
            pendingStarts.add(task.startKey());
            QUEUE.addLast(task);
            slot++;
        }
        if (slot > 0) {
            ensurePoolLocked();
            LOCK.notifyAll();
        }
        return slot > 0;
    }

    /** True when this daemon warmed inside the re-warm window. */
    private static boolean isFreshLocked(String command, File workDir, long now) {
        if (command.equals(PrewarmPlan.JAVAC)) {
            return workDir != null
                    && workDir.getAbsolutePath().equals(javacWarmPath)
                    && now - javacWarmAtMs < REWARM_WINDOW_MS;
        }
        Long warmAt = warmAtMs.get(command);
        return warmAt != null && now - warmAt < REWARM_WINDOW_MS;
    }

    private static void queueStopAllLocked(String reason) {
        // Nothing queued may start after this stop, and starts
        // already running are cut short so the stops are not
        // stuck behind multi-minute warmups. Destroying a start
        // CLI process is safe either way: if its daemon JVM
        // already spawned, the stop below stops it; if not,
        // nothing runs. This clearing happens even when a stop
        // is already pending: starts queued behind that stop
        // (the user came back, then left again) must not survive
        // this exit.
        epoch++;
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            Task task = it.next();
            if (task.kind != Kind.STOP_ALL) {
                it.remove();
                if (task.kind == Kind.START) {
                    pendingStarts.remove(task.startKey());
                }
            }
        }
        planPendingPath = null;
        for (Process proc : runningStartProcesses) {
            proc.destroy();
        }
        if (stopState != StopState.NONE) {
            return;
        }
        stopState = StopState.QUEUED;
        stopQueuedAtMs = System.currentTimeMillis();
        QUEUE.addFirst(new Task(Kind.STOP_ALL, null, null, epoch, 0));
        Log.i(TAG, "Stopping compiler daemons (" + reason + ")");
        ensurePoolLocked();
        LOCK.notifyAll();
    }

    private static void cancelPendingStopLocked() {
        if (stopState != StopState.QUEUED) {
            return;
        }
        // Only a stop still sitting in the queue can be cancelled;
        // one already running finishes, and the starts queued
        // behind it simply run after it.
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            if (it.next().kind == Kind.STOP_ALL) {
                it.remove();
                stopState = StopState.NONE;
                break;
            }
        }
    }

    private static void rememberContextLocked(Context context) {
        if (appContext == null && context != null) {
            appContext = context.getApplicationContext();
        }
    }

    // ------------------------------------------------------------------
    // Last-used languages (launch set)
    // ------------------------------------------------------------------

    private static Set<String> readLastLanguagesLocked() {
        Set<String> out = new LinkedHashSet<>();
        if (appContext == null) {
            return out;
        }
        try {
            String saved = appContext
                    .getSharedPreferences(AppSettings.PREFS_NAME, Context.MODE_PRIVATE)
                    .getString(PREF_LAST_LANGUAGES, null);
            if (saved != null) {
                for (String part : saved.split(",")) {
                    String language = part.trim();
                    if (language.equals("kotlin") || language.equals("xtend")) {
                        out.add(language);
                    }
                }
            }
        } catch (Throwable t) {
            Log.w(TAG, "Could not read last-used languages", t);
        }
        return out;
    }

    private static void saveLastLanguages(Set<String> languages) {
        Context ctx;
        synchronized (LOCK) {
            ctx = appContext;
        }
        if (ctx == null) {
            return;
        }
        try {
            SharedPreferences.Editor editor = ctx
                    .getSharedPreferences(AppSettings.PREFS_NAME, Context.MODE_PRIVATE)
                    .edit();
            editor.putString(PREF_LAST_LANGUAGES, joinComma(languages));
            editor.apply();
        } catch (Throwable t) {
            Log.w(TAG, "Could not save last-used languages", t);
        }
    }

    // ------------------------------------------------------------------
    // Worker pool: parallel starts, gated pickup
    // ------------------------------------------------------------------

    private static void ensurePoolLocked() {
        if (poolStarted) {
            return;
        }
        poolStarted = true;
        for (int i = 0; i < POOL_SIZE; i++) {
            Thread worker = new Thread(DaemonPrewarm::workerLoop,
                    "aixfy-daemon-prewarm-" + i);
            worker.setDaemon(true);
            // Normal priority on purpose: the daemon JVMs forked
            // from these threads inherit their scheduling
            // priority, and MIN_PRIORITY starved them (the old
            // sequential worker's flaw). Not foreground priority
            // either — warming must never compete with the UI.
            worker.setPriority(Thread.NORM_PRIORITY);
            worker.start();
        }
    }

    private static void workerLoop() {
        try {
            // Fully qualified: android.os.Process would shadow
            // java.lang.Process, which this class uses heavily.
            android.os.Process.setThreadPriority(
                    android.os.Process.THREAD_PRIORITY_DEFAULT);
        } catch (Throwable ignored) {
            // Priority is a hint; never let it kill a worker.
        }
        while (true) {
            Task task;
            synchronized (LOCK) {
                task = pickRunnableLocked();
                while (task == null) {
                    try {
                        LOCK.wait(waitMsLocked());
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        return;
                    }
                    task = pickRunnableLocked();
                }
            }
            try {
                runTask(task);
            } catch (Throwable t) {
                // A worker must survive anything a task throws;
                // a dead worker would silently shrink the pool.
                Log.w(TAG, "Daemon task failed", t);
                finishTask(task, false);
            }
        }
    }

    /**
     * Removes and returns the next task allowed to run now, or
     * null when everything queued is gated: a stop queued or
     * running gates all starts (they re-warm after it), the
     * stagger gates early starts, and a running build pauses
     * new starts (plans still run — they only enqueue). Caller
     * holds LOCK.
     */
    private static Task pickRunnableLocked() {
        long now = System.currentTimeMillis();
        if (stopState == StopState.RUNNING) {
            return null;
        }
        if (stopState == StopState.QUEUED) {
            if (runningStarts > 0
                    && now - stopQueuedAtMs < STOP_WAIT_STARTS_MS) {
                return null; // let destroyed starts die first
            }
            Task stop = removeFirstOfKindLocked(Kind.STOP_ALL);
            if (stop != null) {
                stopState = StopState.RUNNING;
                return stop;
            }
            stopState = StopState.NONE; // queue lost it; move on
        }
        boolean build = buildRunning();
        if (!build) {
            buildPauseSinceMs = 0;
            buildPauseCapLogged = false;
        }
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            Task task = it.next();
            if (task.kind == Kind.PLAN_PROJECT) {
                it.remove();
                return task;
            }
            if (task.kind != Kind.START || task.notBeforeMs > now) {
                continue;
            }
            if (lastStartPickMs != 0 && now - lastStartPickMs < STAGGER_MS) {
                // Global stagger gate: batches queued during a
                // build pause (or launch + project batches
                // overlapping) must not all fork in the same
                // instant when the gate lifts.
                continue;
            }
            if (build) {
                if (buildPauseSinceMs == 0) {
                    buildPauseSinceMs = now;
                }
                if (now - buildPauseSinceMs < BUILD_PAUSE_CAP_MS) {
                    continue; // paused until the build ends
                }
                if (!buildPauseCapLogged) {
                    buildPauseCapLogged = true;
                    Log.w(TAG, "Build signal on for "
                            + (BUILD_PAUSE_CAP_MS / 60000)
                            + "m; resuming prewarm starts anyway");
                }
                // Stay past the cap until the build signal ends,
                // so the whole queue resumes, not one start.
                buildPauseSinceMs = now - BUILD_PAUSE_CAP_MS;
            }
            it.remove();
            runningStarts++;
            lastStartPickMs = now;
            return task;
        }
        return null;
    }

    private static Task removeFirstOfKindLocked(Kind kind) {
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            Task task = it.next();
            if (task.kind == kind) {
                it.remove();
                return task;
            }
        }
        return null;
    }

    /** How long a worker may sleep before re-checking gates. */
    private static long waitMsLocked() {
        if (QUEUE.isEmpty()) {
            return 0; // indefinite; every enqueue notifies
        }
        long now = System.currentTimeMillis();
        long wait = 1000; // poll the build signal / stop gates
        for (Task task : QUEUE) {
            if (task.kind == Kind.START && task.notBeforeMs > now) {
                wait = Math.min(wait, Math.max(50, task.notBeforeMs - now));
            }
        }
        if (lastStartPickMs != 0 && now - lastStartPickMs < STAGGER_MS) {
            wait = Math.min(wait,
                    Math.max(50, STAGGER_MS - (now - lastStartPickMs)));
        }
        return wait;
    }

    private static void runTask(Task task) {
        switch (task.kind) {
            case PLAN_PROJECT:
                finishTask(task, runPlan(task));
                break;
            case START:
                boolean ok;
                try {
                    ok = runStart(task);
                } finally {
                    synchronized (LOCK) {
                        runningStarts--;
                        LOCK.notifyAll();
                    }
                }
                finishTask(task, ok);
                break;
            case STOP_ALL:
                try {
                    runStopAll();
                } finally {
                    synchronized (LOCK) {
                        stopState = StopState.NONE;
                        LOCK.notifyAll();
                    }
                }
                break;
        }
    }

    /** Bookkeeping after a task, success or failure. */
    private static void finishTask(Task task, boolean ok) {
        synchronized (LOCK) {
            if (task.kind == Kind.START) {
                pendingStarts.remove(task.startKey());
                // Only a start from the current epoch marks warm:
                // one cut short by a stop must not suppress the
                // re-warm after that stop.
                if (ok && task.epoch == epoch) {
                    long now = System.currentTimeMillis();
                    if (task.daemon.command.equals(PrewarmPlan.JAVAC)
                            && task.workDir != null) {
                        javacWarmPath = task.workDir.getAbsolutePath();
                        javacWarmAtMs = now;
                    } else {
                        warmAtMs.put(task.daemon.command, now);
                    }
                }
            } else if (task.kind == Kind.PLAN_PROJECT) {
                String path = task.workDir.getAbsolutePath();
                if (path.equals(planPendingPath)) {
                    planPendingPath = null;
                }
                if (task.epoch == epoch) {
                    recentPlans.put(path, System.currentTimeMillis());
                }
            }
            LOCK.notifyAll();
        }
    }

    /**
     * Plans one project open: scan sources + config, record the
     * last-used languages, drop queued starts this project does
     * not need, queue the needed set. Runs on a pool worker.
     */
    private static boolean runPlan(Task task) {
        synchronized (LOCK) {
            if (task.epoch != epoch) {
                return false; // a stop superseded this plan
            }
        }
        File projectDir = task.workDir;
        if (!PrewarmPlan.isProjectDir(projectDir)) {
            // No aixfy.yml: not an extension project (a plain
            // folder in the editor, the terminal's default dir).
            // Warming anything for it would guess wrong; the
            // launch set already covers the common case.
            return true;
        }
        PrewarmPlan.Inputs inputs = PrewarmPlan.scanProject(projectDir);
        List<String> needed = PrewarmPlan.neededDaemons(inputs);
        saveLastLanguages(PrewarmPlan.languagesOf(inputs));
        synchronized (LOCK) {
            if (task.epoch != epoch) {
                return false;
            }
            pruneQueuedStartsLocked(needed, projectDir);
            queueStartsLocked(needed, projectDir);
        }
        Log.i(TAG, "Project prewarm " + projectDir.getName()
                + ": " + needed + " " + inputs);
        return true;
    }

    /**
     * Drops queued (not running) starts the opened project does
     * not need: the other language daemon, and a javac start for
     * a previous project. A start already running is left alone
     * — destroying its CLI process does not reliably stop the
     * daemon JVM behind it, and it finishes warm for its own
     * project. Caller holds LOCK.
     */
    private static void pruneQueuedStartsLocked(List<String> needed, File projectDir) {
        Iterator<Task> it = QUEUE.iterator();
        while (it.hasNext()) {
            Task task = it.next();
            if (task.kind != Kind.START) {
                continue;
            }
            boolean drop = false;
            if (task.daemon.command.equals(PrewarmPlan.JAVAC)) {
                drop = task.workDir == null
                        || !task.workDir.getAbsolutePath()
                                .equals(projectDir.getAbsolutePath());
            } else if (task.daemon.command.equals(PrewarmPlan.KOTLIN)
                    || task.daemon.command.equals(PrewarmPlan.XTEND)) {
                drop = !needed.contains(task.daemon.command);
            }
            if (drop) {
                it.remove();
                pendingStarts.remove(task.startKey());
            }
        }
    }

    /**
     * One {@code <tool>-daemon start}. The javac task carries
     * the project dir; the others run in the app files dir (any
     * directory works; it always exists).
     */
    private static boolean runStart(Task task) {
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
        File workDir = task.workDir;
        if (workDir != null && !PrewarmPlan.isProjectDir(workDir)) {
            // Project folder lost its config since planning.
            return true;
        }
        if (workDir == null) {
            workDir = ctx.getFilesDir();
        }
        return runCli(ctx, new String[]{task.daemon.command, "start"},
                workDir, START_TIMEOUT_MS, task);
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
        if (buildRunning()) {
            // A build is running: never stop its daemons under
            // it. They idle-exit on their own instead.
            Log.i(TAG, "Build running; leaving daemons to idle-exit");
            return;
        }
        // All five stops in parallel: each is an independent CLI
        // run against its own daemon lock, and the exit path
        // should not serialise five timeouts.
        List<Thread> stoppers = new ArrayList<>();
        for (Daemon daemon : ALL_DAEMONS) {
            Thread stopper = new Thread(
                    () -> runCli(ctx, new String[]{daemon.command, "stop"},
                            ctx.getFilesDir(), STOP_TIMEOUT_MS, null),
                    "aixfy-daemon-stop-" + daemon.command);
            stopper.setDaemon(true);
            stopper.setPriority(Thread.NORM_PRIORITY);
            stoppers.add(stopper);
            stopper.start();
        }
        for (Thread stopper : stoppers) {
            joinQuietly(stopper, STOP_TIMEOUT_MS + 5000);
        }
        synchronized (LOCK) {
            warmAtMs.clear();
            javacWarmPath = null;
            javacWarmAtMs = 0;
            recentPlans.clear();
        }
    }

    /**
     * Stops every daemon before setup replaces the extracted CLI
     * bundle (a replace release with changed content): the old
     * daemon JVMs hold the old jars, and lazy class loading from
     * a half-replaced tree would mix old and new code. Called by
     * TermuxSetup on its setup thread, BEFORE the tree is
     * deleted. Best-effort and bounded (all five stops in
     * parallel, {@link #BUNDLE_STOP_TIMEOUT_MS} each): a wedged
     * daemon never blocks setup forever, and a survivor is still
     * safe -- its fingerprint names the old jars, so no build
     * from the new tree will ever use it, and it idle-exits.
     *
     * <p>Deliberately NOT the queued stop path: that path checks
     * {@link TermuxSetup#isReady} (false exactly when the bundle
     * is stale) and runs the CLI through CliBridge, whose
     * ensureBundleReady would wait on the setup lock this call
     * already holds. The CLI binary itself lives in
     * nativeLibraryDir (always the new one); only the tool tree
     * is old, and {@code <tool>-daemon stop} needs just the
     * daemon state file under temp/.</p>
     *
     * <p>A running build keeps its daemons (never stop a daemon
     * out from under a compile); setup normally runs before any
     * build starts, so this is only a guard.</p>
     */
    static void stopAllForBundleReplacement(Context ctx) {
        synchronized (LOCK) {
            rememberContextLocked(ctx);
            // Queued starts/plans belong to the old tree: drop
            // them and cut running starts short, like a stop.
            epoch++;
            Iterator<Task> it = QUEUE.iterator();
            while (it.hasNext()) {
                Task task = it.next();
                if (task.kind != Kind.STOP_ALL) {
                    it.remove();
                    if (task.kind == Kind.START) {
                        pendingStarts.remove(task.startKey());
                    }
                }
            }
            planPendingPath = null;
            for (Process proc : runningStartProcesses) {
                proc.destroy();
            }
            warmAtMs.clear();
            javacWarmPath = null;
            javacWarmAtMs = 0;
            recentPlans.clear();
        }
        if (buildRunning()) {
            Log.i(TAG, "Build running; leaving daemons for bundle replacement");
            return;
        }
        Log.i(TAG, "Stopping compiler daemons for bundle replacement");
        List<Thread> stoppers = new ArrayList<>();
        for (Daemon daemon : ALL_DAEMONS) {
            Thread stopper = new Thread(
                    () -> runRawDaemonStop(ctx, daemon),
                    "aixfy-daemon-bundle-stop-" + daemon.command);
            stopper.setDaemon(true);
            stopper.setPriority(Thread.NORM_PRIORITY);
            stoppers.add(stopper);
            stopper.start();
        }
        for (Thread stopper : stoppers) {
            joinQuietly(stopper, BUNDLE_STOP_TIMEOUT_MS + 5000);
        }
    }

    /** Hard cap on one daemon stop before a bundle replacement. */
    private static final long BUNDLE_STOP_TIMEOUT_MS = 10 * 1000L;

    /** One raw {@code <tool>-daemon stop}; see stopAllForBundleReplacement. */
    private static void runRawDaemonStop(Context ctx, Daemon daemon) {
        Process proc = null;
        try {
            File binary = CliBridge.cliBinary(ctx);
            if (binary == null || !binary.canExecute()) {
                return;
            }
            ProcessBuilder pb = new ProcessBuilder(
                    binary.getAbsolutePath(), daemon.command, "stop");
            pb.directory(ctx.getFilesDir());
            pb.redirectErrorStream(true);
            Map<String, String> env = pb.environment();
            env.putAll(TermuxSetup.env(ctx));
            env.put("HOME", ctx.getFilesDir().getAbsolutePath());
            env.put("AIXFY_TERMUX_ENV", "1");
            proc = pb.start();
            try {
                proc.getOutputStream().close();
            } catch (Throwable ignored) {
            }
            List<String> lastLines = new ArrayList<>();
            Thread drain = drainThread(proc.getInputStream(), lastLines);
            drain.start();
            long deadline = System.currentTimeMillis() + BUNDLE_STOP_TIMEOUT_MS;
            while (true) {
                try {
                    int code = proc.exitValue();
                    Log.i(TAG, "aixfy " + daemon.command + " stop (bundle) "
                            + (code == 0 ? "done" : "exited " + code)
                            + lastLineSuffix(lastLines));
                    break;
                } catch (IllegalThreadStateException stillRunning) {
                    if (System.currentTimeMillis() >= deadline) {
                        Log.w(TAG, "aixfy " + daemon.command
                                + " stop (bundle) timed out; killing it");
                        proc.destroy();
                        break;
                    }
                    Thread.sleep(100);
                }
            }
            joinQuietly(drain, 2000);
        } catch (Throwable t) {
            Log.w(TAG, "Could not stop " + daemon.command
                    + " for bundle replacement", t);
            if (proc != null) {
                proc.destroy();
            }
        }
    }

    /**
     * Runs one CLI command to completion on a worker thread:
     * both output streams drained (a full pipe must never wedge
     * the CLI), a hard timeout, everything logged and swallowed.
     * {@code startTask} non-null marks a start: its process is
     * registered so a stop can destroy it, and re-checked
     * against the epoch after spawning. Returns true only on
     * exit code 0.
     */
    private static boolean runCli(Context ctx, String[] args, File workDir,
                                  long timeoutMs, Task startTask) {
        Process proc;
        try {
            proc = CliBridge.runCli(ctx, args, workDir,
                    (java.util.Map<String, String>) null);
        } catch (Throwable t) {
            Log.w(TAG, "Could not run aixfy " + args[0] + " " + args[1], t);
            return false;
        }
        if (startTask != null) {
            synchronized (LOCK) {
                runningStartProcesses.add(proc);
                if (startTask.epoch != epoch) {
                    proc.destroy(); // a stop landed while spawning
                }
            }
        }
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
            if (startTask != null) {
                synchronized (LOCK) {
                    runningStartProcesses.remove(proc);
                }
            }
            joinQuietly(outDrain, 2000);
            joinQuietly(errDrain, 2000);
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

    private static void joinQuietly(Thread thread, long timeoutMs) {
        try {
            thread.join(timeoutMs);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }

    // ------------------------------------------------------------------
    // Small helpers
    // ------------------------------------------------------------------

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

    /** Comma-joins (the String.join spelling needs API 26; minSdk is 24). */
    private static String joinComma(java.util.Collection<String> parts) {
        StringBuilder out = new StringBuilder();
        for (String part : parts) {
            if (out.length() > 0) {
                out.append(',');
            }
            out.append(part);
        }
        return out.toString();
    }

}
