package com.riaddeveloper.aixfy;

import android.content.Context;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Map;

/**
 * Basic git integration, driven by the {@code git} binary in the
 * Termux prefix ({@code <filesDir>/usr/bin/git}) -- which the phone
 * can never install: prefix exec is blocked on Android 10+, so
 * there is no apt and no git on the phone until a native-lib seam
 * ships one the way aapt2 got one (see TermuxSetup). Until then
 * {@link #gitBinary} returns null and the Git view says so. Same
 * shape as {@link CliBridge} when git IS there: the binary is
 * exec'd with the Termux env, stdin is closed at once (there is
 * no PTY, so nothing can answer a prompt), and output is streamed
 * line by line.
 *
 * <p>Credentials: the app NEVER stores any. Push/pull run with
 * {@code GIT_TERMINAL_PROMPT=0}, so git fails fast instead of
 * hanging on a password prompt it can never answer — the caller
 * (see {@link GitActivity}) then tells the user to put a personal
 * access token in the remote URL from the terminal. No credential
 * helper is configured, no token is ever written to disk by the app.
 *
 * <p>Scope, deliberately small: status, log, commit, push, pull,
 * clone, init. No diff viewer, no conflict resolution — that is a
 * later round.
 */
public final class GitBridge {

    private static final String TAG = "GitBridge";

    /** How many log entries the Git view shows. */
    public static final int LOG_LIMIT = 20;

    private GitBridge() {
    }

    // ------------------------------------------------------------------
    // Result + parsed models (pure Java, unit-tested by the harness)
    // ------------------------------------------------------------------

    /** One finished git invocation: exit code + combined output. */
    public static final class GitResult {
        public final int code;
        public final String output;

        GitResult(int code, String output) {
            this.code = code;
            this.output = output;
        }

        public boolean ok() {
            return code == 0;
        }
    }

    /** One changed file from {@code git status --porcelain}. */
    public static final class GitFile {
        /** Display code: M, A, D, R, or ? for untracked. */
        public final char code;
        public final String path;

        GitFile(char code, String path) {
            this.code = code;
            this.path = path;
        }
    }

    /** One commit from {@code git log --oneline}. */
    public static final class GitCommit {
        public final String hash;
        public final String subject;

        GitCommit(String hash, String subject) {
            this.hash = hash;
            this.subject = subject;
        }
    }

    /**
     * Parses {@code git status --porcelain} output. Each line is
     * {@code XY <path>} (XY = staged/working-tree codes, e.g.
     * {@code " M"}, {@code "A "}, {@code "??"}); renames look like
     * {@code R  old -> new} and keep the new path. The display code
     * is the staged code when set, else the working-tree code.
     */
    public static List<GitFile> parseStatus(String output) {
        List<GitFile> files = new ArrayList<>();
        if (output == null) {
            return files;
        }
        for (String line : output.split("\n")) {
            if (line.length() < 4) {
                continue;
            }
            char staged = line.charAt(0);
            char work = line.charAt(1);
            String path = line.substring(3);
            int arrow = path.indexOf(" -> ");
            if (arrow >= 0) {
                path = path.substring(arrow + 4);
            }
            char code = staged != ' ' ? staged : work;
            files.add(new GitFile(code, path));
        }
        return files;
    }

    /**
     * Parses {@code git log --oneline} output: one commit per line,
     * {@code <short-hash> <subject>}.
     */
    public static List<GitCommit> parseLog(String output) {
        List<GitCommit> commits = new ArrayList<>();
        if (output == null) {
            return commits;
        }
        for (String line : output.split("\n")) {
            line = line.trim();
            if (line.isEmpty()) {
                continue;
            }
            int space = line.indexOf(' ');
            if (space <= 0) {
                commits.add(new GitCommit(line, ""));
            } else {
                commits.add(new GitCommit(line.substring(0, space),
                        line.substring(space + 1)));
            }
        }
        return commits;
    }

    /**
     * True when git failed because it could not sign in (prompt
     * disabled, bad credentials, no key). The caller shows the
     * token-in-URL guidance instead of the raw git error.
     */
    public static boolean isAuthFailure(String output) {
        if (output == null) {
            return false;
        }
        String lower = output.toLowerCase(java.util.Locale.ROOT);
        return lower.contains("authentication failed")
                || lower.contains("could not read username")
                || lower.contains("terminal prompts disabled")
                || lower.contains("permission denied (publickey)")
                || lower.contains("could not read password")
                || lower.contains("invalid username or password");
    }

    /**
     * Folder name a clone of {@code url} would create: the last path
     * segment, minus a trailing {@code .git}. Returns null when no
     * usable name can be derived.
     */
    public static String deriveCloneName(String url) {
        if (url == null) {
            return null;
        }
        String trimmed = url.trim();
        while (trimmed.endsWith("/")) {
            trimmed = trimmed.substring(0, trimmed.length() - 1);
        }
        if (trimmed.isEmpty()) {
            return null;
        }
        int slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf(':'));
        String name = slash >= 0 ? trimmed.substring(slash + 1) : trimmed;
        if (name.endsWith(".git")) {
            name = name.substring(0, name.length() - 4);
        }
        if (name.isEmpty() || name.contains("..") || name.contains("/")) {
            return null;
        }
        return name;
    }

    // ------------------------------------------------------------------
    // Locating git / repos
    // ------------------------------------------------------------------

    /**
     * The git binary in the Termux prefix ({@code <filesDir>/usr/bin/git}),
     * or null when it is not there / not executable. There is no apt
     * on the phone (prefix exec is blocked), so git is never
     * installed -- this returns null until a native-lib seam ships
     * one. Never falls back to a system git: the app's PATH has no
     * usable one, and a stray binary would run outside the Termux env.
     */
    public static File gitBinary(Context ctx) {
        File git = new File(TermuxSetup.prefixDir(ctx), "bin/git");
        return git.canExecute() ? git : null;
    }

    /** True when the git binary is present and executable. */
    public static boolean isGitAvailable(Context ctx) {
        return gitBinary(ctx) != null;
    }

    /** True when {@code dir} is (or is inside) a git working tree. */
    public static boolean isRepo(File dir) {
        if (dir == null || !dir.isDirectory()) {
            return false;
        }
        File current = dir;
        while (current != null) {
            if (new File(current, ".git").exists()) {
                return true;
            }
            current = current.getParentFile();
        }
        return false;
    }

    // ------------------------------------------------------------------
    // Running git
    // ------------------------------------------------------------------

    /**
     * Listener for the fire-and-forget form of {@link #runGit} below.
     * Callbacks arrive on a background thread; post to the main
     * thread before touching the UI.
     */
    public interface GitListener {
        /** One line of stdout/stderr, without the trailing newline. */
        void onOutput(String line);

        /** Process exit code; 0 means success. */
        void onExit(int code);
    }

    /**
     * Runs git with the given arguments in {@code workDir} and blocks
     * until it exits. Call only from a background thread. Returns the
     * exit code plus the combined stdout/stderr (stderr first would
     * lose ordering, so both streams are pumped on their own threads
     * and appended as they arrive — exact interleaving is not kept,
     * which is fine for status/log/commit output).
     */
    public static GitResult runGitSync(Context ctx, String[] args, File workDir) {
        final StringBuilder output = new StringBuilder();
        final Object lock = new Object();
        final int[] exitCode = {-1};
        runGit(ctx, args, workDir, new GitListener() {
            @Override
            public void onOutput(String line) {
                synchronized (output) {
                    output.append(line).append('\n');
                }
            }

            @Override
            public void onExit(int code) {
                synchronized (lock) {
                    exitCode[0] = code;
                    lock.notifyAll();
                }
            }
        });
        // Wait for onExit: the listener form runs on its own thread
        // and returns at once, so without this the result would be
        // read before git even started.
        synchronized (lock) {
            while (exitCode[0] < 0) {
                try {
                    lock.wait();
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return new GitResult(1, output.toString());
                }
            }
        }
        return new GitResult(exitCode[0], output.toString());
    }

    /**
     * Fire-and-forget form: runs git on its own background thread,
     * streams both stdout and stderr to the listener line by line,
     * then fires {@link GitListener#onExit} once. When git cannot be
     * started at all, one error line is delivered and onExit fires
     * with 1. Returns immediately; onExit is guaranteed to fire
     * exactly once.
     */
    public static void runGit(final Context ctx, final String[] args,
                              final File workDir, final GitListener listener) {
        new Thread(new Runnable() {
            @Override
            public void run() {
                Process proc;
                try {
                    proc = startGit(ctx, args, workDir);
                } catch (IOException e) {
                    if (listener != null) {
                        listener.onOutput("Error: could not start git — " + e.getMessage());
                        listener.onExit(1);
                    }
                    return;
                }
                Thread outThread = pumpThread(proc.getInputStream(), listener);
                Thread errThread = pumpThread(proc.getErrorStream(), listener);
                outThread.start();
                errThread.start();
                int code;
                try {
                    code = proc.waitFor();
                    outThread.join();
                    errThread.join();
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    proc.destroy();
                    code = 1;
                }
                if (listener != null) {
                    listener.onExit(code);
                }
            }
        }).start();
    }

    /** Starts the git process. Throws when the binary is missing. */
    private static Process startGit(Context ctx, String[] args, File workDir)
            throws IOException {
        File git = gitBinary(ctx);
        if (git == null) {
            throw new IOException("git is not installed — the phone cannot "
                    + "install it (no apt: prefix exec is blocked), so the "
                    + "Git view is unavailable until a later release ships it");
        }
        List<String> command = new ArrayList<>();
        command.add(git.getAbsolutePath());
        if (args != null) {
            for (String arg : args) {
                command.add(arg);
            }
        }
        ProcessBuilder pb = new ProcessBuilder(command);
        if (workDir != null) {
            pb.directory(workDir);
        }
        pb.redirectErrorStream(false);
        Map<String, String> env = pb.environment();
        Map<String, String> termuxEnv = TermuxSetup.env(ctx);
        if (termuxEnv != null) {
            env.putAll(termuxEnv);
        }
        // Git must never stop for a password it can never be given:
        // there is no PTY in the app, and stdin is closed below.
        // Failing fast lets the caller show the token-in-URL guidance.
        env.put("GIT_TERMINAL_PROMPT", "0");
        // Keep the user's own git config (name/email/remote) — only
        // the prompt is disabled, nothing else is overridden.
        Process proc = pb.start();
        try {
            proc.getOutputStream().close();
        } catch (IOException ignored) {
            // The process may already have exited; nothing to close.
        }
        return proc;
    }

    /** A thread forwarding one process stream to a listener, line by line. */
    private static Thread pumpThread(final InputStream stream, final GitListener listener) {
        return new Thread(new Runnable() {
            @Override
            public void run() {
                if (listener == null) {
                    return;
                }
                try (BufferedReader reader = new BufferedReader(
                        new InputStreamReader(stream, StandardCharsets.UTF_8))) {
                    String line;
                    while ((line = reader.readLine()) != null) {
                        listener.onOutput(line);
                    }
                } catch (IOException e) {
                    Log.w(TAG, "Error reading git output", e);
                }
            }
        });
    }
}
