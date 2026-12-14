package com.riaddeveloper.aixfy;

import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;

import java.io.File;
import java.util.List;

/**
 * Background build on save (M2, speed-mechanism round 2026-12-14):
 * while the author edits, the project builds ahead in the
 * background, so tapping Build is the CLI's fingerprint skip
 * (~instant) whenever the pause since the last save covered the
 * rebuild. This is the only mechanism that hides a heavy
 * project's shrink/dex floor — that work cannot be made
 * incremental, but it can be moved into the edit pause.
 *
 * <p>Guards, all deliberate (battery/thermal on a phone is real,
 * and the user asked for no-waiting builds with several things
 * at once — so the default is ON, behind a Settings toggle):</p>
 * <ul>
 *   <li>Debounced {@link #DEBOUNCE_MS} after the last save
 *       (auto-save itself waits ~1s after the last keystroke),
 *       so a typing burst is one build, not one per save.</li>
 *   <li>Editor foreground only: leaving the editor cancels a
 *       pending build. A build already running finishes — its
 *       result is the valid .aix either way.</li>
 *   <li>Never two at once: saves during a build coalesce into
 *       exactly one follow-up build. The CLI's cross-process
 *       build lock also serialises against a terminal build.</li>
 *   <li>Pauses while an explicit build runs (the foreground
 *       build service signal): the pending build retries after
 *       it ends, and then usually fingerprint-skips.</li>
 *   <li>Warm daemons (default-on + prewarmed in the app) and the
 *       CLI's content caches do the speed work; a save that
 *       reverts to earlier content is a cache-hit build.</li>
 * </ul>
 *
 * <p>Results are surfaced, never swallowed: problems publish to
 * {@link ProblemStore} exactly like a terminal build, the home
 * list's {@link BuildStatus} is recorded, and the editor's
 * status line shows running / ready / failed via
 * {@link Listener}.</p>
 */
public final class BackgroundBuild {

    private static final String TAG = "BackgroundBuild";

    /** Quiet time after the last save before building. */
    static final long DEBOUNCE_MS = 3000;
    /** Retry delay while an explicit build is running. */
    private static final long EXPLICIT_BUILD_RETRY_MS = 2000;
    /** Collected output cap (problems parse from the tail). */
    private static final int MAX_OUTPUT_CHARS = 256 * 1024;

    public enum State { IDLE, WAITING, RUNNING, READY, FAILED }

    /** Editor status callbacks. Arrive on arbitrary threads. */
    public interface Listener {
        void onBackgroundBuildState(File projectDir, State state, long tookMs);
    }

    private static final Handler HANDLER = new Handler(Looper.getMainLooper());
    private static final Object LOCK = new Object();

    private static Context appContext;
    private static File pendingProject;
    private static File runningProject;
    private static boolean dirtyAgain;
    private static boolean foreground;
    private static Listener listener;
    private static State lastState = State.IDLE;
    private static long lastTookMs;

    private BackgroundBuild() {}

    private static final Runnable START = BackgroundBuild::startPending;

    /**
     * The editor saved a file in {@code projectDir}. Schedules a
     * debounced background build when the setting is on and the
     * editor is in the foreground.
     */
    public static void onSaved(Context context, File projectDir) {
        if (context == null || projectDir == null) {
            return;
        }
        if (!AppSettings.getBackgroundBuild(context)) {
            return;
        }
        synchronized (LOCK) {
            if (!foreground) {
                return;
            }
            appContext = context.getApplicationContext();
            if (runningProject != null && runningProject.equals(projectDir)) {
                // Coalesce: one follow-up build after this one,
                // however many saves land meanwhile.
                dirtyAgain = true;
                return;
            }
            pendingProject = projectDir;
            lastState = State.WAITING;
        }
        HANDLER.removeCallbacks(START);
        HANDLER.postDelayed(START, DEBOUNCE_MS);
        notifyListener(projectDir, State.WAITING, 0);
    }

    /** Editor resumed/paused. Pausing cancels a pending build. */
    public static void setForeground(boolean fg) {
        synchronized (LOCK) {
            foreground = fg;
            if (!fg) {
                pendingProject = null;
                dirtyAgain = false;
            }
        }
        if (!fg) {
            HANDLER.removeCallbacks(START);
        }
    }

    /**
     * The author tapped Build: drop any pending background build
     * (the explicit build is about to do the work, or fingerprint
     * -skip behind a running background build via the build lock).
     */
    public static void cancelPending() {
        synchronized (LOCK) {
            pendingProject = null;
            dirtyAgain = false;
        }
        HANDLER.removeCallbacks(START);
    }

    public static void setListener(Listener l) {
        synchronized (LOCK) {
            listener = l;
        }
    }

    public static State lastState() {
        synchronized (LOCK) {
            return lastState;
        }
    }

    public static long lastTookMs() {
        synchronized (LOCK) {
            return lastTookMs;
        }
    }

    private static void startPending() {
        final Context ctx;
        final File projectDir;
        synchronized (LOCK) {
            if (!foreground || pendingProject == null || runningProject != null) {
                return;
            }
            if (AixfyBuildService.isRunning()) {
                // Explicit build in flight: wait for it, then
                // this build fingerprint-skips if nothing changed.
                HANDLER.postDelayed(START, EXPLICIT_BUILD_RETRY_MS);
                return;
            }
            ctx = appContext;
            projectDir = pendingProject;
            pendingProject = null;
            runningProject = projectDir;
            dirtyAgain = false;
            lastState = State.RUNNING;
        }
        if (ctx == null) {
            synchronized (LOCK) {
                runningProject = null;
                lastState = State.IDLE;
            }
            return;
        }
        notifyListener(projectDir, State.RUNNING, 0);
        Log.i(TAG, "Background build starting for " + projectDir.getName());
        final long t0 = System.currentTimeMillis();
        final StringBuilder output = new StringBuilder();
        CliBridge.runCli(ctx, new String[]{"build"}, projectDir,
                new CliBridge.CliListener() {
                    @Override
                    public void onOutput(String line) {
                        synchronized (output) {
                            output.append(line).append('\n');
                            if (output.length() > MAX_OUTPUT_CHARS) {
                                output.delete(0, output.length() - MAX_OUTPUT_CHARS);
                            }
                        }
                    }

                    @Override
                    public void onExit(int code) {
                        finish(ctx, projectDir, code,
                                System.currentTimeMillis() - t0, output.toString());
                    }
                });
    }

    private static void finish(Context ctx, File projectDir, int code,
                               long tookMs, String output) {
        // Surface exactly like a terminal build: problems panel
        // + home-list status. Errors are never swallowed.
        List<ProblemParser.Problem> problems =
                ProblemParser.parse(output, projectDir);
        ProblemStore.publish(projectDir, problems);
        if (code == 0) {
            File aix = newestAix(projectDir);
            if (aix != null) {
                BuildStatus.recordSuccess(ctx, projectDir, aix);
            }
        } else {
            BuildStatus.recordFailure(ctx, projectDir);
        }
        boolean again;
        synchronized (LOCK) {
            runningProject = null;
            lastState = code == 0 ? State.READY : State.FAILED;
            lastTookMs = tookMs;
            again = dirtyAgain && foreground;
            dirtyAgain = false;
            if (again) {
                pendingProject = projectDir;
            }
        }
        Log.i(TAG, "Background build " + (code == 0 ? "ready" : "failed")
                + " for " + projectDir.getName() + " in " + tookMs + "ms");
        notifyListener(projectDir, code == 0 ? State.READY : State.FAILED, tookMs);
        if (again) {
            HANDLER.removeCallbacks(START);
            HANDLER.postDelayed(START, DEBOUNCE_MS);
        }
    }

    private static void notifyListener(File projectDir, State state, long tookMs) {
        Listener l;
        synchronized (LOCK) {
            l = listener;
        }
        if (l != null) {
            l.onBackgroundBuildState(projectDir, state, tookMs);
        }
    }

    /** Newest .aix in out/, mirroring TerminalActivity's lookup. */
    private static File newestAix(File projectDir) {
        File[] files = new File(projectDir, "out").listFiles(
                (dir, name) -> name.endsWith(".aix"));
        if (files == null || files.length == 0) {
            return null;
        }
        File newest = files[0];
        for (File f : files) {
            if (f.lastModified() > newest.lastModified()) {
                newest = f;
            }
        }
        return newest;
    }
}
