package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.net.Uri;
import android.os.Build;
import android.provider.Settings;
import android.util.Log;

import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Collections;
import java.util.HashSet;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;

/**
 * Bridge between the in-app terminal and the Aixfy CLI binary.
 *
 * <p>The CLI ships inside the APK as a native library ({@code libaixfy.so} in
 * the app's native library directory). Every command the user types is
 * executed against that binary — never against a copy on external storage.
 *
 * <p>Command names are NEVER hardcoded here. They are discovered at runtime
 * from the binary itself (see {@link #getCommandNames}), so a new CLI
 * command shows up in suggestions automatically on the next app build,
 * with no app-side change.
 */
public final class CliBridge {

    private static final String TAG = "CliBridge";

    /** Name of the CLI binary inside the native library directory. */
    private static final String CLI_LIB_NAME = "libaixfy.so";

    /**
     * The one command that must never run inside the app:
     * {@code package-apk} rebuilds the app itself, which cannot
     * happen on-device. Everything else runs here — {@code ide}
     * writes editor files, {@code upgrade} downloads the new APK
     * for the Android installer, {@code uninstall} opens the
     * Android uninstall screen (both via the app request seam,
     * {@link #consumeAppRequests}). Matched against the command
     * word of the typed line (see {@link #commandWord(String[])}),
     * so a global flag in front — {@code -v package-apk} — cannot
     * slip past the way it slipped past a first-word check. The
     * CLI enforces the same refusal itself when
     * AIXFY_TERMUX_ENV=1; this is the friendly first line, not
     * the only one.
     */
    public static final String[] DISABLED_COMMANDS =
            {"package-apk"};

    private static final Set<String> DISABLED_SET =
            new HashSet<>(Arrays.asList(DISABLED_COMMANDS));

    /** Cached command names, discovered once per process from the binary. */
    private static volatile List<String> cachedCommandNames;

    /**
     * Path of the fallback file written by the last {@link #copyToClipboard}
     * call whose clipboard write failed, or null if the last copy succeeded
     * (or no copy has been attempted yet). TerminalActivity reads this to
     * tell the user where the output went instead.
     */
    public static volatile String lastCopyFallbackPath;

    private CliBridge() {
    }

    // ------------------------------------------------------------------
    // Disabled commands
    // ------------------------------------------------------------------

    /**
     * Returns true when the command word of the typed line (or of a
     * bare command name) is disabled inside the app. Matching is
     * exact and case-sensitive. Blank or null input is never
     * disabled.
     */
    public static boolean isDisabledInApp(String cmd) {
        String word = commandWord(splitArgs(cmd));
        return word != null && DISABLED_SET.contains(word);
    }

    /**
     * The command word of an argument list: the first non-flag
     * token, skipping the CLI's global flags wherever they sit
     * ({@code -v}, {@code --verbose}, {@code --color[=..]},
     * {@code --dir <path>} / {@code --dir=<path>},
     * {@code --format <fmt>} / {@code --format=<fmt>}, and a
     * leading {@code aixfy}). Unknown flag-looking tokens are
     * skipped too — Cobra would reject them anyway, and erring
     * towards "that is the command" keeps the disabled check
     * airtight. Returns null when there is no command word.
     */
    public static String commandWord(String[] args) {
        if (args == null) {
            return null;
        }
        for (int i = 0; i < args.length; i++) {
            String arg = args[i];
            if (arg == null || arg.isEmpty()) {
                continue;
            }
            if (i == 0 && arg.equals("aixfy")) {
                continue;
            }
            if (arg.equals("--")) {
                return i + 1 < args.length ? args[i + 1] : null;
            }
            if (arg.startsWith("-") && arg.length() > 1) {
                // Flags that take a separate value swallow the
                // next token, which must not be read as the
                // command ("--dir uninstall build" builds).
                if ((arg.equals("--dir") || arg.equals("--format"))
                        && i + 1 < args.length) {
                    i++;
                }
                continue;
            }
            return arg;
        }
        return null;
    }

    /**
     * One plain-English line explaining why a command cannot run in the app.
     * Exact texts (do not change without updating the terminal help text):
     * <ul>
     *   <li>package-apk — "package-apk is not available in the app — the app cannot rebuild itself on-device"</li>
     *   <li>anything else — "&lt;cmd&gt; is not available in the app"</li>
     * </ul>
     */
    public static String disabledMessage(String cmd) {
        String first = commandWord(splitArgs(cmd));
        if (first == null) {
            return "That command is not available in the app";
        }
        switch (first) {
            case "package-apk":
                return "package-apk is not available in the app — the app cannot rebuild itself on-device";
            default:
                return first + " is not available in the app";
        }
    }

    // ------------------------------------------------------------------
    // Command discovery (runtime, never hardcoded)
    // ------------------------------------------------------------------

    /**
     * All command names the bundled CLI offers, discovered at runtime.
     *
     * <p>Primary source: {@code libaixfy.so __complete ""} — Cobra's hidden
     * completion command. Each output line is
     * {@code <name>\t<description>}, followed by a {@code :<n>} directive
     * line that is skipped. Fallback: parse the "Available Commands:"
     * section of {@code libaixfy.so --help}. Result is cached for the
     * lifetime of the process; the binary cannot change while the app runs.
     *
     * @return command names in the order the CLI reports them, never null.
     *         Empty when the binary is missing or both probes fail.
     */
    public static List<String> getCommandNames(Context ctx) {
        List<String> cached = cachedCommandNames;
        if (cached != null) {
            return cached;
        }
        synchronized (CliBridge.class) {
            if (cachedCommandNames != null) {
                return cachedCommandNames;
            }
            List<String> names = new ArrayList<>();
            File binary = cliBinary(ctx);
            if (binary != null && binary.canExecute()) {
                names.addAll(completeNames(binary));
                if (names.isEmpty()) {
                    names.addAll(helpNames(binary));
                }
            } else {
                Log.w(TAG, "CLI binary not found, no command names available");
            }
            cachedCommandNames = Collections.unmodifiableList(names);
            return cachedCommandNames;
        }
    }

    /** Runs {@code __complete ""} and parses Cobra's completion output. */
    private static List<String> completeNames(File binary) {
        List<String> names = new ArrayList<>();
        Process proc = null;
        try {
            proc = new ProcessBuilder(binary.getAbsolutePath(), "__complete", "")
                    .redirectErrorStream(false)
                    .start();
            try (BufferedReader in = new BufferedReader(
                    new InputStreamReader(proc.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                while ((line = in.readLine()) != null) {
                    line = line.trim();
                    if (line.isEmpty() || line.startsWith(":")) {
                        continue; // directive line, e.g. ":4"
                    }
                    int tab = line.indexOf('\t');
                    String name = (tab >= 0 ? line.substring(0, tab) : line).trim();
                    if (!name.isEmpty() && !name.startsWith("Completion")) {
                        names.add(name);
                    }
                }
            }
            proc.waitFor();
        } catch (IOException | InterruptedException e) {
            Log.w(TAG, "__complete probe failed", e);
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
        } finally {
            if (proc != null) {
                proc.destroy();
            }
        }
        return names;
    }

    /**
     * Parses command names out of {@code --help} output. The CLI groups its
     * help under headers ("Project:", "Build &amp; verify:", "System:", ...)
     * with each command on its own indented line
     * ({@code "  build       Builds ..."}); stock Cobra prints the same
     * shape under an "Available Commands:" header. Either way, collection
     * starts after the "Usage:" block (so the {@code aixfy [command]} lines
     * are not mistaken for commands) and stops at the "Flags:" section.
     */
    private static List<String> helpNames(File binary) {
        Set<String> names = new LinkedHashSet<>();
        Process proc = null;
        try {
            proc = new ProcessBuilder(binary.getAbsolutePath(), "--help")
                    .redirectErrorStream(false)
                    .start();
            try (BufferedReader in = new BufferedReader(
                    new InputStreamReader(proc.getInputStream(), StandardCharsets.UTF_8))) {
                String line;
                boolean seenUsage = false;
                boolean pastUsageBlock = false;
                while ((line = in.readLine()) != null) {
                    String trimmed = line.trim();
                    if (!seenUsage) {
                        if (trimmed.equals("Usage:")) {
                            seenUsage = true;
                        }
                        continue;
                    }
                    if (!pastUsageBlock) {
                        if (trimmed.isEmpty()) {
                            pastUsageBlock = true;
                        }
                        continue;
                    }
                    if (trimmed.equals("Flags:")) {
                        break;
                    }
                    if (trimmed.isEmpty() || !line.startsWith(" ")) {
                        continue; // group header ("Project:") or blank line
                    }
                    String[] parts = trimmed.split("\\s+", 2);
                    if (parts.length == 2 && parts[0].matches("[a-z][a-z0-9_-]*")) {
                        names.add(parts[0]);
                    }
                }
            }
            proc.waitFor();
        } catch (IOException | InterruptedException e) {
            Log.w(TAG, "--help probe failed", e);
            if (e instanceof InterruptedException) {
                Thread.currentThread().interrupt();
            }
        } finally {
            if (proc != null) {
                proc.destroy();
            }
        }
        return new ArrayList<>(names);
    }

    /**
     * Command-name suggestions for what the user is typing: every known
     * command whose name starts with {@code partial}, minus the disabled
     * ones. If {@code partial} contains spaces, only its last word is
     * completed. Empty partial returns all enabled commands.
     */
    public static List<String> suggest(Context ctx, String partial) {
        String word = lastWord(partial);
        List<String> out = new ArrayList<>();
        for (String name : getCommandNames(ctx)) {
            if (DISABLED_SET.contains(name)) {
                continue;
            }
            if (name.startsWith(word)) {
                out.add(name);
            }
        }
        return out;
    }

    // ------------------------------------------------------------------
    // Running the CLI
    // ------------------------------------------------------------------

    /**
     * The CLI binary shipped in the APK, or null when it is not present.
     * Public so the terminal can check up front and report a clear error
     * instead of failing mid-command.
     */
    public static File cliBinary(Context ctx) {
        String nativeDir = ctx.getApplicationInfo().nativeLibraryDir;
        if (nativeDir == null) {
            return null;
        }
        return new File(nativeDir, CLI_LIB_NAME);
    }

    /**
     * Starts the CLI with the given arguments in {@code workDir}.
     *
     * <p>Environment handed to the CLI:
     * <ul>
     *   <li>{@code AIXFY_HOME} — the extracted tool tree under the app files
     *       dir, taken from {@link TermuxSetup#env(Context)} (which sets it
     *       to the app files dir itself — the tree root; the bundle java
     *       under it is reached only through the jvm-runner, never via a
     *       PATH symlink). No {@code filesDir/aixfy} subdirectory is created by any worker,
     *       so this bridge does not invent one.</li>
     *   <li>{@code LD_LIBRARY_PATH} — the Termux prefix lib dir
     *       ({@code <filesDir>/usr/lib}), from {@link TermuxSetup#env(Context)}.
     *       The bundled JDK's {@code libandroid-spawn.so} (needed by
     *       {@code libjava.so}) links against {@code libc++_shared.so}, and
     *       {@code libzip.so}/{@code libjli.so} link against
     *       {@code libz.so.1} — neither lives in the JDK tree, only in the
     *       prefix lib dir. The JVM runner prepends the JDK lib dirs and
     *       keeps this value after them, so the JDK's own copies
     *       ({@code libiconv.so}, {@code libcharset.so} under
     *       {@code jdk/lib/termux}) still win. This bridge never overrides
     *       or removes it afterwards.</li>
     *   <li>{@code AIXFY_JVM_RUNNER} — the runner in the native
     *       library dir, from {@link TermuxSetup#env(Context)}
     *       (Android 10+ only lets an app exec from there)</li>
     *   <li>{@code HOME} — the app files dir</li>
     *   <li>{@code PREFIX}, {@code PATH} (Termux bin first), {@code TERMUX_VERSION},
     *       {@code HTTP_PROXY} / {@code HTTPS_PROXY} (loopback proxy) — from
     *       {@link TermuxSetup#env(Context)}</li>
     *   <li>{@code AIXFY_TERMUX_ENV=1} — marks the in-app Termux environment</li>
     *   <li>{@code extraEnv} entries, if any, on top of the Termux values</li>
     * </ul>
     * The caller's thread reads the returned process' stdout/stderr.
     * Stdout and stderr are kept separate so the terminal can stream both.
     *
     * @throws IOException when the binary is missing or cannot be started.
     */
    public static Process runCli(Context ctx, String[] args, File workDir,
                                 Map<String, String> extraEnv) throws IOException {
        return runCli(ctx, args, workDir, extraEnv, (TermuxSetup.ProgressListener) null);
    }

    /**
     * True when a command needs FULL setup (template + aapt2 libs
     * on top of the bundle): the apk command loads aapt2's library
     * closure from the prefix. Everything else -- create, build,
     * check, sync, daemon starts -- runs on the bundle tier and
     * must not wait for template/aapt2 setup.
     */
    static boolean needsFullSetup(String[] args) {
        String command = commandWord(args);
        return "apk".equals(command) || "package-apk".equals(command);
    }

    /**
     * As {@link #runCli(Context, String[], File, Map)}, with setup
     * progress reported to {@code setupProgress} while this call
     * waits for its readiness tier -- a first-run create/build
     * shows percent/MB lines instead of a blank wait.
     */
    public static Process runCli(Context ctx, String[] args, File workDir,
                                 Map<String, String> extraEnv,
                                 TermuxSetup.ProgressListener setupProgress)
            throws IOException {
        File binary = cliBinary(ctx);
        if (binary == null || !binary.canExecute()) {
            throw new IOException("Aixfy CLI binary not found in the app "
                    + "(expected libaixfy.so in the native library directory)");
        }

        // Self-heal before starting: a missing or half-extracted CLI
        // bundle used to fail every build with "no bundled OpenJDK
        // found" until the user reopened the app. Ensure this
        // command's readiness tier is in place first; when
        // MainActivity's background setup is still extracting, this
        // waits for that tier (progress lines to setupProgress)
        // instead of racing it or waiting for all of setup. Runs on
        // the caller's background thread -- never the UI thread:
        // the terminal uses an executor, and the listener form
        // below spawns its own thread.
        try {
            if (needsFullSetup(args)) {
                TermuxSetup.ensureFullReady(ctx, setupProgress);
            } else {
                TermuxSetup.ensureBundleReady(ctx, setupProgress);
            }
        } catch (IOException e) {
            throw new IOException("Aixfy setup has not finished: " + e.getMessage()
                    + " Wait for setup to finish, or free some storage and reopen the app.", e);
        }

        List<String> command = new ArrayList<>();
        command.add(binary.getAbsolutePath());
        if (args != null) {
            command.addAll(Arrays.asList(args));
        }

        ProcessBuilder pb = new ProcessBuilder(command);
        if (workDir != null) {
            pb.directory(workDir);
        }
        pb.redirectErrorStream(false);

        // Re-validate the loopback proxy before reading its URL
        // from the environment store: the published URL survives
        // process death in SharedPreferences, so a process
        // restored straight into the editor/terminal would
        // otherwise hand the CLI a dead port. This restarts and
        // republishes when the accept thread is gone; a live
        // proxy returns at once.
        LoopbackProxy.startAndPublish(ctx);

        Map<String, String> env = pb.environment();
        // Termux environment first (PREFIX, PATH, proxies, TERMUX_VERSION,
        // and AIXFY_HOME pointing at the extracted tool tree).
        Map<String, String> termuxEnv = TermuxSetup.env(ctx);
        if (termuxEnv != null) {
            env.putAll(termuxEnv);
        }
        // Caller extras override the Termux defaults.
        if (extraEnv != null) {
            env.putAll(extraEnv);
        }
        // Core paths, always ours — never overridable by extras. HOME is the
        // app files dir (not the Termux prefix home); AIXFY_HOME stays
        // whatever TermuxSetup.env() set (the tool-tree root), defaulting
        // to the files dir when env() did not provide one.
        File filesDir = ctx.getFilesDir();
        env.put("HOME", filesDir.getAbsolutePath());
        // TMPDIR is a core path too, never overridable by extras:
        // the bundled Termux JDK's compiled-in java.io.tmpdir
        // default is /data/data/com.termux/files/usr/tmp, which
        // does not exist in this app — embedded Gradle resolution
        // died on it (2026-12-17). Point TMPDIR at the app-owned
        // prefix tmp and CREATE it here, before any CLI/JVM
        // starts: setup only creates it in the full-setup tier,
        // so a bundle-tier build could inherit a TMPDIR whose
        // directory was never made.
        File tmpDir = new File(TermuxSetup.prefixDir(ctx), "tmp");
        //noinspection ResultOfMethodCallIgnored
        tmpDir.mkdirs();
        env.put("TMPDIR", tmpDir.getAbsolutePath());
        if (!env.containsKey("AIXFY_HOME") || env.get("AIXFY_HOME") == null
                || env.get("AIXFY_HOME").isEmpty()) {
            env.put("AIXFY_HOME", filesDir.getAbsolutePath());
        }
        env.put("AIXFY_TERMUX_ENV", "1");
        // The app request seam: `aixfy upgrade` / `aixfy
        // uninstall` leave one JSON request here for the shell to
        // act on after the CLI exits (consumeAppRequests). Clear
        // any stale request first, so a request can only ever
        // fire for the run that wrote it — a crashed run's
        // leftover must not pop the installer after some later,
        // unrelated command.
        File requestDir = new File(filesDir, ".aixfy-app-requests");
        env.put("AIXFY_APP_REQUEST_DIR", requestDir.getAbsolutePath());
        //noinspection ResultOfMethodCallIgnored
        new File(requestDir, "request.json").delete();
        // No sync-time upgrade check in the app: there is no
        // upgrade here the user could act on (the CLI also skips
        // it on AIXFY_TERMUX_ENV alone — belt and braces).
        env.put("AIXFY_NO_UPGRADE_CHECK", "1");

        Process proc = pb.start();

        // The app has no real terminal: nothing ever answers a prompt
        // the CLI prints (the terminal is a log view, not a PTY — see
        // DESIGN.md). Close the child's stdin at once, so a command
        // that reads stdin gets EOF instead of hanging forever:
        //   - `retrace` with no trace file spools stdin to a temp file;
        //   - `copy` without --component/--type asks "Choose a number:"
        //     and reports "Cancelled." on EOF;
        //   - bare `aixfy` (the interactive menu) prints
        //     "Input closed — exiting." and stops.
        // `create` never reads stdin here: off a TTY it fails loudly
        // asking for --package/--author instead. No in-app command
        // pipes anything into stdin (the terminal has no shell pipes),
        // so closing it loses nothing.
        try {
            proc.getOutputStream().close();
        } catch (IOException ignored) {
            // The process may already have exited; nothing to close.
        }

        return proc;
    }

    /**
     * Listener for the fire-and-forget form of {@link #runCli} below.
     * Callbacks arrive on a background thread; post to the main thread
     * before touching the UI.
     */
    public interface CliListener {
        /** One line of stdout/stderr, without the trailing newline. */
        void onOutput(String line);

        /** Process exit code; 0 means success. */
        void onExit(int code);
    }

    /**
     * Convenience form of {@link #runCli(Context, String[], File, Map)}
     * for callers that just want the output streamed to a listener
     * (e.g. MainActivity's create flow). Runs on its own background
     * thread and returns immediately; both stdout and stderr are
     * forwarded to {@link CliListener#onOutput} line by line, then
     * {@link CliListener#onExit} fires once with the exit code (1 when
     * the CLI could not even be started, after one error line).
     */
    public static void runCli(final Context ctx, final String[] args,
                              final File workDir, final CliListener listener) {
        runCli(ctx, args, workDir, null, listener);
    }

    /** As above, with extra environment (e.g. the GitHub token for
     *  one git run — env only, never written to disk). */
    public static void runCli(final Context ctx, final String[] args,
                              final File workDir,
                              final Map<String, String> extraEnv,
                              final CliListener listener) {
        new Thread(new Runnable() {
            @Override
            public void run() {
                Process proc;
                try {
                    proc = runCli(ctx, args, workDir, extraEnv,
                            new TermuxSetup.ProgressListener() {
                                @Override
                                public void onProgress(String line) {
                                    if (listener != null) {
                                        listener.onOutput(line);
                                    }
                                }
                            });
                } catch (IOException e) {
                    if (listener != null) {
                        listener.onOutput("Error: could not start the Aixfy CLI — "
                                + e.getMessage());
                        listener.onExit(1);
                    }
                    return;
                }
                // Both streams are pumped on their own threads: reading
                // one to EOF before touching the other can deadlock when
                // the CLI fills the unread pipe.
                Thread outThread = pumpThread(ctx, proc.getInputStream(), listener);
                Thread errThread = pumpThread(ctx, proc.getErrorStream(), listener);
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
                    for (String line : consumeAppRequests(ctx)) {
                        listener.onOutput(line);
                    }
                    listener.onExit(code);
                }
            }
        }).start();
    }

    /** A thread forwarding one process stream to a listener, line by line. */
    private static Thread pumpThread(final Context ctx,
                                     final InputStream stream,
                                     final CliListener listener) {
        return new Thread(new Runnable() {
            @Override
            public void run() {
                pumpToListener(ctx, stream, listener);
            }
        });
    }

    /**
     * Forwards one process stream to a listener, line by line.
     * TOKEN/REFRESH lines are the CLI handing back a rotated
     * GitHub sign-in after a refresh: they are stored encrypted
     * here and never forwarded, so a token cannot land on
     * screen or in the output view.
     */
    private static void pumpToListener(Context ctx, InputStream stream,
                                       final CliListener listener) {
        if (listener == null) {
            return;
        }
        String[] pendingToken = new String[1];
        try (BufferedReader reader = new BufferedReader(
                new InputStreamReader(stream, StandardCharsets.UTF_8))) {
            String line;
            while ((line = reader.readLine()) != null) {
                if (line.startsWith("TOKEN ")) {
                    pendingToken[0] = line.substring(6).trim();
                    continue;
                }
                if (line.startsWith("REFRESH ") && pendingToken[0] != null) {
                    String[] parts = line.substring(8).trim().split(" ");
                    long expiry = 0;
                    if (parts.length > 1) {
                        try {
                            expiry = Long.parseLong(parts[1]) * 1000;
                        } catch (NumberFormatException ignored) {
                        }
                    }
                    GitHubAccount.updateTokens(ctx, pendingToken[0],
                            parts[0], expiry);
                    pendingToken[0] = null;
                    continue;
                }
                listener.onOutput(line);
            }
        } catch (IOException e) {
            listener.onOutput("Error reading CLI output: " + e.getMessage());
        }
        if (pendingToken[0] != null) {
            GitHubAccount.updateTokens(ctx, pendingToken[0], null, 0);
        }
    }


    // ------------------------------------------------------------------
    // App requests (upgrade installer / uninstall screen)
    // ------------------------------------------------------------------

    /**
     * Acts on the request the just-finished CLI run left in
     * {@code <filesDir>/.aixfy-app-requests/request.json}, if any,
     * and returns the lines the terminal should print about it.
     * The CLI writes the request because it is a child process
     * with no Android APIs: {@code aixfy upgrade} downloads and
     * verifies the new APK, then asks for the installer;
     * {@code aixfy uninstall} asks for the system uninstall
     * screen. The request file is deleted before acting, so it
     * can never fire twice. Call this once per CLI run, after the
     * process exits (and not when the user cancelled the run).
     */
    public static List<String> consumeAppRequests(Context ctx) {
        List<String> lines = new ArrayList<>();
        File requestFile = new File(
                new File(ctx.getFilesDir(), ".aixfy-app-requests"),
                "request.json");
        if (!requestFile.isFile()) {
            return lines;
        }
        String text;
        try (java.io.FileInputStream in =
                     new java.io.FileInputStream(requestFile)) {
            // Manual read: java.nio.file.Files needs API 26,
            // minSdk is 24.
            java.io.ByteArrayOutputStream buf =
                    new java.io.ByteArrayOutputStream();
            byte[] chunk = new byte[4096];
            int n;
            while ((n = in.read(chunk)) > 0) {
                buf.write(chunk, 0, n);
            }
            text = new String(buf.toByteArray(), StandardCharsets.UTF_8);
        } catch (IOException e) {
            Log.w(TAG, "Could not read the app request", e);
            return lines;
        } finally {
            //noinspection ResultOfMethodCallIgnored
            requestFile.delete();
        }
        try {
            JSONObject req = new JSONObject(text);
            String action = req.optString("action", "");
            if ("install-apk".equals(action)) {
                lines.addAll(openInstaller(ctx,
                        req.optString("apk_path", ""),
                        req.optString("version", "")));
            } else if ("uninstall-app".equals(action)) {
                lines.addAll(openUninstallScreen(ctx));
            } else {
                Log.w(TAG, "Unknown app request action: " + action);
            }
        } catch (Exception e) {
            Log.w(TAG, "Bad app request: " + text, e);
            lines.add("Could not read the app request the CLI left — "
                    + "run the command again.");
        }
        return lines;
    }

    /**
     * Opens the Android installer for a downloaded update APK.
     * When Android has not yet allowed installs from Aixfy
     * (unknown sources, Android 8+), the allow screen opens
     * instead and the user re-runs {@code aixfy upgrade} after
     * granting it — the CLI keeps the verified APK, so the
     * re-run downloads nothing.
     */
    private static List<String> openInstaller(Context ctx, String apkPath,
                                              String version) {
        List<String> lines = new ArrayList<>();
        File apk = new File(apkPath);
        File updatesDir = new File(ctx.getFilesDir(), "updates");
        boolean insideUpdates;
        try {
            insideUpdates = updatesDir.getCanonicalFile().equals(
                    apk.getCanonicalFile().getParentFile());
        } catch (IOException e) {
            insideUpdates = false;
        }
        if (!insideUpdates || !apk.isFile()) {
            lines.add("The downloaded update was not found at " + apkPath
                    + " — run `aixfy upgrade` again.");
            return lines;
        }
        if (Build.VERSION.SDK_INT >= 26
                && !ctx.getPackageManager().canRequestPackageInstalls()) {
            try {
                Intent allow = new Intent(
                        Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES,
                        Uri.parse("package:" + ctx.getPackageName()));
                startFrom(ctx, allow);
                lines.add("Android needs your permission to install "
                        + "updates from Aixfy — allow it on the screen "
                        + "that just opened, then run `aixfy upgrade` "
                        + "again. The downloaded update is kept, so "
                        + "nothing downloads twice.");
            } catch (Exception e) {
                Log.w(TAG, "Could not open the install-permission screen", e);
                lines.add("Allow Aixfy to install apps in Android "
                        + "Settings (Apps > Aixfy > Install unknown "
                        + "apps), then run `aixfy upgrade` again. The "
                        + "downloaded update is kept at " + apkPath + ".");
            }
            return lines;
        }
        try {
            Intent install = new Intent(Intent.ACTION_VIEW);
            install.setDataAndType(ApkFileProvider.uriFor(apk),
                    ApkFileProvider.APK_MIME);
            install.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
            startFrom(ctx, install);
            lines.add("Android installer opened"
                    + (version.isEmpty() ? "" : " for AIXFY " + version)
                    + " — tap Install to finish.");
        } catch (Exception e) {
            Log.w(TAG, "Could not open the Android installer", e);
            lines.add("Could not open the Android installer (" 
                    + e.getMessage() + "). The downloaded update is "
                    + "at " + apkPath + " — install it from your file "
                    + "manager, or run `aixfy upgrade` again.");
        }
        return lines;
    }

    /** Opens the system uninstall screen for this app. */
    private static List<String> openUninstallScreen(Context ctx) {
        List<String> lines = new ArrayList<>();
        try {
            Intent uninstall = new Intent(Intent.ACTION_DELETE,
                    Uri.parse("package:" + ctx.getPackageName()));
            startFrom(ctx, uninstall);
            lines.add("Android uninstall screen opened — confirm "
                    + "there to remove Aixfy.");
        } catch (Exception e) {
            Log.w(TAG, "Could not open the uninstall screen", e);
            lines.add("Could not open the Android uninstall screen ("
                    + e.getMessage() + ") — remove Aixfy from "
                    + "Android Settings > Apps instead.");
        }
        return lines;
    }

    /** Starts an intent, adding NEW_TASK outside an Activity. */
    private static void startFrom(Context ctx, Intent intent) {
        if (!(ctx instanceof Activity)) {
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        ctx.startActivity(intent);
    }

    // ------------------------------------------------------------------
    // Clipboard (the `copy` command)
    // ------------------------------------------------------------------

    /**
     * Puts {@code text} (the CLI's stdout/XML from the {@code copy} command)
     * on the system clipboard. When the clipboard write fails, the text is
     * written to {@code aixfy-copy-<timestamp>.xml} in the app files dir
     * instead and the path is recorded in {@link #lastCopyFallbackPath}, so
     * the terminal can tell the user where the file went. Use
     * {@link #copyWithMessage} when the caller needs that message directly.
     */
    public static void copyToClipboard(Context ctx, String text) {
        lastCopyFallbackPath = null;
        if (text == null) {
            text = "";
        }
        try {
            ClipboardManager cm =
                    (ClipboardManager) ctx.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm == null) {
                throw new IllegalStateException("no ClipboardManager");
            }
            cm.setPrimaryClip(ClipData.newPlainText("Aixfy output", text));
        } catch (Exception e) {
            Log.w(TAG, "Clipboard write failed, saving to file instead", e);
            lastCopyFallbackPath = writeCopyFallback(ctx, null, text);
        }
    }

    /**
     * Like {@link #copyToClipboard}, but returns the one line the terminal
     * should print afterwards. When a project directory is given, a failed
     * clipboard write saves the XML there instead of the app files dir.
     *
     * @return "Copied to clipboard" on success, otherwise
     *         "Clipboard failed — saved to &lt;file name&gt; in the project".
     */
    public static String copyWithMessage(Context ctx, String text, File projectDir) {
        lastCopyFallbackPath = null;
        if (text == null) {
            text = "";
        }
        try {
            ClipboardManager cm =
                    (ClipboardManager) ctx.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm == null) {
                throw new IllegalStateException("no ClipboardManager");
            }
            cm.setPrimaryClip(ClipData.newPlainText("Aixfy output", text));
            return "Copied to clipboard";
        } catch (Exception e) {
            Log.w(TAG, "Clipboard write failed, saving to file instead", e);
            String path = writeCopyFallback(ctx, projectDir, text);
            lastCopyFallbackPath = path;
            String name = path != null ? new File(path).getName() : "aixfy-copy.xml";
            return "Clipboard failed — saved to " + name + " in the project";
        }
    }

    /** Writes the copy fallback file; returns its path, or null on failure. */
    private static String writeCopyFallback(Context ctx, File projectDir, String text) {
        File dir = projectDir != null ? projectDir : ctx.getFilesDir();
        File out = new File(dir, "aixfy-copy-" + System.currentTimeMillis() + ".xml");
        try (FileOutputStream fos = new FileOutputStream(out)) {
            fos.write(text.getBytes(StandardCharsets.UTF_8));
            return out.getAbsolutePath();
        } catch (IOException e) {
            Log.e(TAG, "Could not write copy fallback file", e);
            return null;
        }
    }

    // ------------------------------------------------------------------
    // Small helpers
    // ------------------------------------------------------------------

    /** Last whitespace-separated word, or "" for blank input. */
    private static String lastWord(String partial) {
        if (partial == null) {
            return "";
        }
        String trimmed = partial.trim();
        if (trimmed.isEmpty()) {
            return "";
        }
        int space = trimmed.lastIndexOf(' ');
        return space < 0 ? trimmed : trimmed.substring(space + 1);
    }

    /**
     * Splits a typed line the way a shell would, so paths with
     * spaces work: single quotes are literal, double quotes keep
     * spaces and let backslash escape {@code " \ $ `}, and a
     * backslash outside quotes escapes the next character. An
     * unterminated quote simply runs to the end of the line.
     * Empty quotes ({@code ''}) produce an empty argument.
     */
    static String[] splitArgs(String line) {
        List<String> out = new ArrayList<>();
        if (line == null) {
            return new String[0];
        }
        StringBuilder cur = new StringBuilder();
        boolean inArg = false;
        int i = 0;
        while (i < line.length()) {
            char c = line.charAt(i);
            if (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
                if (inArg) {
                    out.add(cur.toString());
                    cur.setLength(0);
                    inArg = false;
                }
                i++;
            } else if (c == '\'') {
                inArg = true;
                i++;
                while (i < line.length() && line.charAt(i) != '\'') {
                    cur.append(line.charAt(i));
                    i++;
                }
                if (i < line.length()) {
                    i++; // closing quote
                }
            } else if (c == '"') {
                inArg = true;
                i++;
                while (i < line.length() && line.charAt(i) != '"') {
                    char d = line.charAt(i);
                    if (d == '\\' && i + 1 < line.length()
                            && "\"\\$`".indexOf(line.charAt(i + 1)) >= 0) {
                        cur.append(line.charAt(i + 1));
                        i += 2;
                    } else {
                        cur.append(d);
                        i++;
                    }
                }
                if (i < line.length()) {
                    i++; // closing quote
                }
            } else if (c == '\\' && i + 1 < line.length()) {
                inArg = true;
                cur.append(line.charAt(i + 1));
                i += 2;
            } else {
                inArg = true;
                cur.append(c);
                i++;
            }
        }
        if (inArg) {
            out.add(cur.toString());
        }
        return out.toArray(new String[0]);
    }

    /** All known command names, minus the disabled ones, in CLI order. */
    static List<String> enabledCommandNames(Context ctx) {
        List<String> out = new ArrayList<>();
        for (String name : getCommandNames(ctx)) {
            if (!DISABLED_SET.contains(name)) {
                out.add(name);
            }
        }
        return out;
    }
}
