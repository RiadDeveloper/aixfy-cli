package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.os.Environment;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.text.DecimalFormat;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * In-app terminal: type Aixfy CLI commands, see the output stream in.
 * VS Code-like since the 2026-12-08 terminal round: dark surface with
 * a directory prompt, ANSI colours, history, Tab completion, an
 * extra-keys row, a Stop button / Ctrl+C that kills the running
 * command, and a natural-language preview (type what you want in
 * plain words, see the matched command, run it on confirm).
 *
 * <p>Entry point (called by the project screen):
 * {@link #start(Context, File, String[])} — pass the project directory as
 * {@code workDir} and, optionally, the first command to run as
 * {@code initialArgs} (e.g. {@code new String[]{"build"}}). With no
 * initial args the terminal just opens ready for typing.
 * {@link #startWithPrefill(Context, File, String)} opens it with the
 * input line pre-filled (used by the Commands page).</p>
 *
 * <p>Behaviour:</p>
 * <ul>
 *   <li>Typing a disabled command ({@code upgrade}, {@code uninstall},
 *       {@code ide}) prints {@link CliBridge#disabledMessage(String)} and
 *       runs nothing.</li>
 *   <li>The Build button runs {@code build} in the project directory.</li>
 *   <li>Both paths stream the CLI's stdout/stderr line by line into the
 *       {@link TerminalView} — the CLI runs on a background thread and
 *       every line is posted to the main thread, so the UI never freezes.</li>
 *   <li>{@code copy} runs the CLI, then puts its stdout on the system
 *       clipboard (see {@link CliBridge#copyWithMessage}); if the clipboard
 *       fails, the output is saved as a file in the project instead.</li>
 *   <li>{@code clear} clears the log and {@code exit} closes the terminal.
 *       Both are handled locally and never reach the CLI.</li>
 *   <li>When a {@code build} or {@code check} command exits, its full
 *       output is published to the editor's Problems panel via
 *       {@link ProblemStore} (see {@link ProblemStore}'s javadoc for
 *       the hook) — a clean run publishes an empty list, clearing it.</li>
 *   <li>When a build exits, its result is recorded per project in
 *       {@link BuildStatus} (success with the .aix name + size, or
 *       failure — a cancelled build records nothing), so the home
 *       list can show "Built 12:04 ✓" / "Build failed". The Share
 *       button copies the newest built .aix to Downloads/Aixfy/ and
 *       shows the path — there is no FileProvider in the app, so
 *       there is no share sheet; the Downloads copy is the
 *       shareable file.</li>
 *   <li>Settings wired: terminal font size, haptics (extra-keys row),
 *       build verbosity (verbose adds {@code -v}; quiet shows only
 *       error/warning lines live — the full output is still kept for
 *       the Problems panel), resolver (gradle adds {@code --gradle}
 *       to build/sync; maven adds nothing — it is the default),
 *       theme (the {@code attachBaseContext} override + recreate on
 *       change, like MainActivity). There is no {@code --quiet} CLI
 *       flag, so quiet is a display filter, not a CLI mode.</li>
 *   <li>The old bottom command-suggestion buttons are gone on purpose
 *       (redesign item 6): commands live on their own page,
 *       {@link CommandsActivity}, opened from the toolbar.</li>
 * </ul>
 * The keyboard stays usable: the manifest declares
 * {@code android:windowSoftInputMode="adjustResize"} for this activity.
 */
public class TerminalActivity extends Activity {

    public static final String EXTRA_WORK_DIR = "com.riaddeveloper.aixfy.WORK_DIR";
    public static final String EXTRA_INITIAL_ARGS = "com.riaddeveloper.aixfy.INITIAL_ARGS";
    public static final String EXTRA_PREFILL = "com.riaddeveloper.aixfy.PREFILL";

    private static final int REQUEST_COMMANDS = 1;

    private TerminalView terminalView;
    private Button stopButton;
    private Button buildButton;
    private Button shareButton;
    /** The .aix from the last successful build in this session (or a
     *  previous one, restored from the recorded build status). */
    private volatile File lastBuiltAix;

    private File workDir;
    private String themeAtCreate;
    private final ExecutorService executor = Executors.newSingleThreadExecutor();
    private volatile Process currentProcess;
    private final AtomicBoolean running = new AtomicBoolean(false);
    /** Set when the user stopped the command (skip the exit-code line). */
    private volatile boolean cancelled;
    /** Full output of the running command (for the Problems panel). */
    private final StringBuffer runOutput = new StringBuffer();
    private volatile long runStartedAtMs;

    /**
     * Opens the terminal for {@code workDir}, optionally running
     * {@code initialArgs} as the first command once the UI is ready.
     * Safe to call with an application context (adds NEW_TASK).
     */
    public static void start(Context ctx, File workDir, String[] initialArgs) {
        Intent intent = new Intent(ctx, TerminalActivity.class);
        if (workDir != null) {
            intent.putExtra(EXTRA_WORK_DIR, workDir.getAbsolutePath());
        }
        if (initialArgs != null && initialArgs.length > 0) {
            intent.putExtra(EXTRA_INITIAL_ARGS, initialArgs);
        }
        if (!(ctx instanceof Activity)) {
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        ctx.startActivity(intent);
    }

    /** Opens the terminal with {@code prefill} already in the input line. */
    public static void startWithPrefill(Context ctx, File workDir, String prefill) {
        Intent intent = new Intent(ctx, TerminalActivity.class);
        if (workDir != null) {
            intent.putExtra(EXTRA_WORK_DIR, workDir.getAbsolutePath());
        }
        if (prefill != null) {
            intent.putExtra(EXTRA_PREFILL, prefill);
        }
        if (!(ctx instanceof Activity)) {
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        ctx.startActivity(intent);
    }

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        themeAtCreate = AppSettings.getTheme(this);

        String dir = getIntent().getStringExtra(EXTRA_WORK_DIR);
        workDir = dir != null ? new File(dir) : getFilesDir();
        final String[] initialArgs = getIntent().getStringArrayExtra(EXTRA_INITIAL_ARGS);
        final String prefill = getIntent().getStringExtra(EXTRA_PREFILL);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));

        // Toolbar: project name + Commands / Clear / Stop.
        LinearLayout toolbar = new LinearLayout(this);
        toolbar.setOrientation(LinearLayout.HORIZONTAL);
        toolbar.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        int pad = dp(8);
        toolbar.setPadding(pad, pad, pad, pad);
        TextView title = new TextView(this);
        title.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        title.setText(workDir.getName());
        title.setTextSize(18);
        toolbar.addView(title);
        Button commandsButton = new Button(this);
        commandsButton.setText(R.string.terminal_commands);
        commandsButton.setAllCaps(false);
        commandsButton.setMinWidth(0);
        commandsButton.setMinimumWidth(0);
        commandsButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                Intent intent = new Intent(TerminalActivity.this,
                        CommandsActivity.class);
                intent.putExtra(CommandsActivity.EXTRA_WORK_DIR,
                        workDir.getAbsolutePath());
                intent.putExtra(CommandsActivity.EXTRA_RETURN_RESULT, true);
                startActivityForResult(intent, REQUEST_COMMANDS);
            }
        });
        toolbar.addView(commandsButton);
        Button clearButton = new Button(this);
        clearButton.setText(R.string.terminal_clear);
        clearButton.setAllCaps(false);
        clearButton.setMinWidth(0);
        clearButton.setMinimumWidth(0);
        clearButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                terminalView.clear();
            }
        });
        toolbar.addView(clearButton);
        stopButton = new Button(this);
        stopButton.setText(R.string.terminal_stop);
        stopButton.setAllCaps(false);
        stopButton.setMinWidth(0);
        stopButton.setMinimumWidth(0);
        stopButton.setEnabled(false);
        stopButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                stopCurrentCommand();
            }
        });
        toolbar.addView(stopButton);
        root.addView(toolbar);

        terminalView = new TerminalView(this);
        terminalView.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        terminalView.setTerminalFontSize(AppSettings.getTerminalFontSizeSp(this));
        terminalView.setWorkDir(workDir);
        root.addView(terminalView);

        // Bottom row: Build + Share .aix. Share is enabled only once
        // a built .aix exists — from this session, or from a previous
        // build recorded in the build status (see BuildStatus).
        LinearLayout bottomRow = new LinearLayout(this);
        bottomRow.setOrientation(LinearLayout.HORIZONTAL);
        bottomRow.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        buildButton = new Button(this);
        buildButton.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        buildButton.setText(R.string.editor_build);
        buildButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                runBuild();
            }
        });
        bottomRow.addView(buildButton);
        shareButton = new Button(this);
        shareButton.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        shareButton.setText(R.string.terminal_share);
        shareButton.setEnabled(false);
        shareButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                shareBuiltAix();
            }
        });
        bottomRow.addView(shareButton);
        root.addView(bottomRow);

        // A previous session's successful build still has a shareable
        // .aix, as long as the file is still in out/.
        BuildStatus.Status last = BuildStatus.get(this, workDir);
        if (last != null && last.ok && last.aixName != null) {
            File aix = new File(new File(workDir, "out"), last.aixName);
            if (aix.isFile()) {
                lastBuiltAix = aix;
                shareButton.setEnabled(true);
            }
        }

        setContentView(root);

        terminalView.setOnCommandListener(new TerminalView.OnCommandListener() {
            @Override
            public void onCommand(String line) {
                handleTypedLine(line);
            }
        });
        terminalView.setOnPreviewRunListener(new TerminalView.OnPreviewRunListener() {
            @Override
            public void onPreviewRun(String[] args) {
                runArgs(args);
            }
        });
        terminalView.setOnInterruptListener(new TerminalView.OnInterruptListener() {
            @Override
            public void onInterrupt() {
                stopCurrentCommand();
            }
        });

        terminalView.appendLine(terminalView.getPromptText() + "cd "
                + workDir.getAbsolutePath());
        // One setup-status line when setup never completed: the
        // user otherwise only learns about it when a build fails.
        // (No line when setup finished -- or while MainActivity's
        // background setup is still running, when there is no failure
        // recorded yet and the marker is simply not there yet.)
        // isReady, not isSetupComplete: the marker alone can lie --
        // a current marker with a missing bundle must warn too.
        if (!TermuxSetup.isReady(this)) {
            String reason = TermuxSetup.setupFailureReason(this);
            if (reason != null) {
                terminalView.appendLine("Setup not finished: " + reason
                        + " Reopen the app to retry; builds may fail until setup finishes.");
            } else {
                terminalView.appendLine("Setup not finished yet — if it keeps failing, "
                        + "reopen the app to retry; builds may fail until setup finishes.");
            }
        }
        if (initialArgs != null && initialArgs.length > 0) {
            runArgs(initialArgs);
        } else {
            terminalView.appendLine("Aixfy terminal — type a command, or tap Build.");
        }
        if (prefill != null && !prefill.isEmpty()) {
            terminalView.getInputField().setText(prefill);
            terminalView.getInputField().setSelection(prefill.length());
            terminalView.getInputField().requestFocus();
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQUEST_COMMANDS && resultCode == RESULT_OK
                && data != null) {
            String command = data.getStringExtra(CommandsActivity.EXTRA_COMMAND);
            if (command != null && !command.isEmpty()) {
                terminalView.hidePreview();
                terminalView.getInputField().setText(command);
                terminalView.getInputField().setSelection(command.length());
                terminalView.getInputField().requestFocus();
            }
        }
    }

    @Override
    protected void onDestroy() {
        Process proc = currentProcess;
        if (proc != null) {
            proc.destroy();
        }
        executor.shutdownNow();
        // Safety net: never leave the "Building …" notification up when
        // the terminal goes away (see stopBuildService).
        stopBuildService();
        super.onDestroy();
    }

    // ------------------------------------------------------------------
    // Typing
    // ------------------------------------------------------------------

    private void handleTypedLine(String line) {
        if (line == null) {
            return;
        }
        String trimmed = line.trim();
        if (trimmed.isEmpty()) {
            return;
        }

        // Natural language: plain prose (not already a command) gets a
        // preview first — it only runs on confirm (Run / Enter).
        NaturalLanguage.Match match = NaturalLanguage.match(trimmed,
                CliBridge.getCommandNames(this));
        if (match != null) {
            terminalView.appendLine(terminalView.getPromptText() + trimmed);
            terminalView.showPreview(match.display, match.args);
            return;
        }

        terminalView.appendLine(terminalView.getPromptText() + trimmed);

        // Local commands — never reach the CLI.
        if (trimmed.equals("clear")) {
            terminalView.clear();
            return;
        }
        if (trimmed.equals("exit")) {
            finish();
            return;
        }

        String[] args = CliBridge.splitArgs(trimmed);
        // "aixfy build" typed in full is the same as "build".
        if (args.length > 0 && args[0].equals("aixfy")) {
            String[] rest = new String[args.length - 1];
            System.arraycopy(args, 1, rest, 0, rest.length);
            args = rest;
            if (args.length == 0) {
                terminalView.appendLine("Usage: aixfy <command> — tap Commands for the list.");
                return;
            }
        }
        if (CliBridge.isDisabledInApp(args[0])) {
            terminalView.appendLine(CliBridge.disabledMessage(args[0]));
            return;
        }
        runArgs(args);
    }

    /** The Build button: runs {@code build} in the project directory. */
    private void runBuild() {
        runArgs(new String[]{"build"});
    }

    /** Stops the running command (Stop button / Ctrl+C extra key). */
    private void stopCurrentCommand() {
        Process proc = currentProcess;
        if (proc == null || !running.get()) {
            return;
        }
        cancelled = true;
        terminalView.appendLine("^C");
        proc.destroy();
    }

    /** Runs CLI args, streaming output line by line into the terminal. */
    private void runArgs(final String[] args) {
        if (args == null || args.length == 0) {
            return;
        }
        if (!running.compareAndSet(false, true)) {
            terminalView.appendLine("A command is already running — tap Stop to cancel it.");
            return;
        }
        if (CliBridge.isDisabledInApp(args[0])) {
            terminalView.appendLine(CliBridge.disabledMessage(args[0]));
            running.set(false);
            return;
        }
        final String[] effectiveArgs = applySettings(args);
        final boolean isCopy = args[0].equals("copy");
        cancelled = false;
        runOutput.setLength(0);
        runStartedAtMs = System.currentTimeMillis();
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                stopButton.setEnabled(true);
                buildButton.setEnabled(false);
            }
        });
        terminalView.appendLine(terminalView.getPromptText() + "aixfy "
                + joinArgs(args));
        executor.execute(new Runnable() {
            @Override
            public void run() {
                runCliStreaming(effectiveArgs, isCopy, args);
            }
        });
    }

    /**
     * Applies Settings to the args actually run: verbose adds
     * {@code -v}; the Gradle resolver adds {@code --gradle} to the
     * commands that take it (build, sync, jetify) — Maven adds
     * nothing, it is the default. Quiet is NOT an arg (no CLI flag):
     * it only filters what is shown live (see postLine).
     */
    private String[] applySettings(String[] args) {
        boolean verbose = AppSettings.VERBOSITY_VERBOSE.equals(
                AppSettings.getVerbosity(this));
        boolean gradle = AppSettings.RESOLVER_GRADLE.equals(
                AppSettings.getResolver(this));
        boolean takesResolver = args[0].equals("build") || args[0].equals("sync")
                || args[0].equals("jetify");
        int extra = (verbose ? 1 : 0) + (gradle && takesResolver ? 1 : 0);
        if (extra == 0) {
            return args;
        }
        String[] out = new String[args.length + extra];
        System.arraycopy(args, 0, out, 0, args.length);
        int i = args.length;
        if (verbose) {
            out[i++] = "-v";
        }
        if (gradle && takesResolver) {
            out[i] = "--gradle";
        }
        return out;
    }

    private void runCliStreaming(String[] args, boolean isCopy, String[] shownArgs) {
        // The CLI bridge ensures setup (and waits for it) before
        // starting; say so, or a first-run build looks stuck in
        // silence while a ~400 MB bundle extracts.
        if (!TermuxSetup.isReady(TerminalActivity.this)) {
            postLine("Aixfy setup is not finished yet — extracting the tools, please wait...");
        }
        Process proc;
        try {
            proc = CliBridge.runCli(TerminalActivity.this, args, workDir,
                    (java.util.Map<String, String>) null);
        } catch (IOException e) {
            postLine("Error: could not start the Aixfy CLI — " + e.getMessage());
            finishRun();
            stopBuildService();
            return;
        }
        currentProcess = proc;

        // Capture stdout for `copy`; both streams go to the terminal live.
        final StringBuilder stdoutCapture = isCopy ? new StringBuilder() : null;
        Thread outThread = streamToTerminal(proc.getInputStream(), stdoutCapture);
        Thread errThread = streamToTerminal(proc.getErrorStream(), null);
        outThread.start();
        errThread.start();

        int exitCode;
        try {
            exitCode = proc.waitFor();
            outThread.join();
            errThread.join();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            proc.destroy();
            postLine("Command interrupted.");
            finishRun();
            stopBuildService();
            return;
        } finally {
            currentProcess = null;
        }

        if (cancelled) {
            postLine("Command cancelled.");
            finishRun();
            stopBuildService();
            return;
        }
        if (isCopy && stdoutCapture != null) {
            final String message = CliBridge.copyWithMessage(
                    TerminalActivity.this, stdoutCapture.toString(), workDir);
            postLine(message);
        }
        double seconds = (System.currentTimeMillis() - runStartedAtMs) / 1000.0;
        postLine("Exit code: " + exitCode + " (" + formatSeconds(seconds) + ")");
        // Build/check results feed the editor's Problems panel (hook
        // documented in ProblemStore's javadoc): a clean run publishes
        // an empty list, clearing the panel.
        if (shownArgs[0].equals("build") || shownArgs[0].equals("check")) {
            final List<ProblemParser.Problem> problems =
                    ProblemParser.parse(runOutput.toString(), workDir);
            ProblemStore.publish(workDir, problems);
            if (shownArgs[0].equals("build")) {
                if (exitCode == 0) {
                    File built = postBuildResult();
                    if (built != null) {
                        BuildStatus.recordSuccess(TerminalActivity.this, workDir, built);
                        lastBuiltAix = built;
                        runOnUiThread(new Runnable() {
                            @Override
                            public void run() {
                                shareButton.setEnabled(true);
                            }
                        });
                    }
                } else {
                    // A failed build is recorded too, so the home list
                    // shows "Build failed" — a cancelled one is not:
                    // the cancelled path returns before reaching here.
                    BuildStatus.recordFailure(TerminalActivity.this, workDir);
                }
            }
        }
        finishRun();
        stopBuildService();
    }

    /**
     * After a successful build: the built .aix and its size (4 MB warning).
     * Returns the newest .aix, or null when there is none.
     */
    private File postBuildResult() {
        File newest = newestAix();
        if (newest == null) {
            return null;
        }
        long bytes = newest.length();
        String line = "Built out/" + newest.getName() + " — " + formatBytes(bytes);
        if (bytes > 4L * 1024 * 1024) {
            line += " — over the 4 MB Designer limit";
        }
        postLine(line);
        return newest;
    }

    /** The newest .aix in out/, or null when there is none. */
    private File newestAix() {
        File outDir = new File(workDir, "out");
        File[] files = outDir.listFiles();
        if (files == null) {
            return null;
        }
        File newest = null;
        for (File file : files) {
            if (file.getName().endsWith(".aix") && file.isFile()
                    && (newest == null || file.lastModified() > newest.lastModified())) {
                newest = file;
            }
        }
        return newest;
    }

    /**
     * Share action for the built .aix. There is no FileProvider in
     * this app (adding one would mean a new manifest provider), and
     * a raw file:// URI cannot be handed to another app on Android
     * 7+, so the share is a copy instead: the .aix goes to
     * Downloads/Aixfy/ — a public folder the user can open in any
     * Files app and share from there — and the dialog shows the path
     * with a copy-to-clipboard button. The project copy in out/ is
     * never moved or deleted.
     */
    private void shareBuiltAix() {
        File aix = lastBuiltAix;
        if (aix == null || !aix.isFile()) {
            // The recorded file is gone (cleaned, renamed) — re-find
            // the newest .aix rather than failing.
            aix = newestAix();
            if (aix == null) {
                postLine("Nothing to share — build the extension first.");
                return;
            }
            lastBuiltAix = aix;
        }
        final File source = aix;
        new Thread(() -> {
            File destDir = new File(
                    Environment.getExternalStoragePublicDirectory(
                            Environment.DIRECTORY_DOWNLOADS), "Aixfy");
            File dest = new File(destDir, source.getName());
            String error = null;
            try {
                if (!destDir.isDirectory() && !destDir.mkdirs()) {
                    throw new IOException("Could not create Downloads/Aixfy");
                }
                try (InputStream in = new FileInputStream(source);
                     OutputStream out = new FileOutputStream(dest)) {
                    byte[] buf = new byte[8192];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        out.write(buf, 0, n);
                    }
                }
            } catch (IOException e) {
                error = e.getMessage();
            }
            final File saved = dest;
            final String failure = error;
            runOnUiThread(() -> {
                if (failure != null) {
                    Toast.makeText(TerminalActivity.this,
                            R.string.share_failed, Toast.LENGTH_LONG).show();
                    postLine("Share failed: " + failure);
                    return;
                }
                postLine("Shared copy: " + saved.getAbsolutePath());
                new AlertDialog.Builder(TerminalActivity.this)
                        .setTitle(R.string.share_title)
                        .setMessage(getString(R.string.share_body, source.getName()))
                        .setPositiveButton(android.R.string.ok, null)
                        .setNeutralButton(R.string.share_copy_path, (dialog, which) -> {
                            CliBridge.copyToClipboard(TerminalActivity.this,
                                    saved.getAbsolutePath());
                            Toast.makeText(TerminalActivity.this,
                                    R.string.share_path_copied,
                                    Toast.LENGTH_SHORT).show();
                        })
                        .show();
            });
        }, "aixfy-share").start();
    }

    private void finishRun() {
        running.set(false);
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                stopButton.setEnabled(false);
                buildButton.setEnabled(true);
            }
        });
    }

    /**
     * Stops the foreground build service (worker A), clearing its
     * "Building …" notification. EditorActivity starts the service before
     * launching this terminal for a build, and nothing else ever stops
     * it — so the terminal owns the stop: on every CLI exit (including a
     * start failure or an interruption) and in onDestroy as a safety net.
     * Safe to call when the service was never started (a no-op then) and
     * for non-build commands, which never start it.
     */
    private void stopBuildService() {
        try {
            AixfyBuildService.stop(TerminalActivity.this);
        } catch (Exception e) {
            // Stopping the notification must never mask the exit path.
            android.util.Log.w("TerminalActivity", "Could not stop build service", e);
        }
    }

    /** Streams one process stream into the terminal, line by line. */
    private Thread streamToTerminal(final InputStream stream, final StringBuilder capture) {
        return new Thread(new Runnable() {
            @Override
            public void run() {
                try (BufferedReader reader = new BufferedReader(
                        new InputStreamReader(stream, StandardCharsets.UTF_8))) {
                    String line;
                    while ((line = reader.readLine()) != null) {
                        runOutput.append(line).append('\n');
                        if (capture != null) {
                            capture.append(line).append('\n');
                        }
                        postLine(line);
                    }
                } catch (IOException e) {
                    postLine("Error reading CLI output: " + e.getMessage());
                }
            }
        });
    }

    // ------------------------------------------------------------------
    // Helpers
    // ------------------------------------------------------------------

    /**
     * Posts one output line to the terminal. With quiet verbosity only
     * error/warning lines are shown live — the full output is still in
     * {@link #runOutput} for the Problems panel.
     */
    private void postLine(final String line) {
        if (AppSettings.VERBOSITY_QUIET.equals(AppSettings.getVerbosity(this))) {
            String lower = line.toLowerCase(java.util.Locale.ROOT);
            boolean keep = lower.contains("error") || lower.contains("failed")
                    || lower.contains("warning") || lower.contains("exit code")
                    || line.startsWith(terminalView.getPromptText());
            if (!keep && running.get()) {
                return;
            }
        }
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                terminalView.appendLine(line);
            }
        });
    }

    private static String joinArgs(String[] args) {
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < args.length; i++) {
            if (i > 0) {
                out.append(' ');
            }
            out.append(args[i]);
        }
        return out.toString();
    }

    private static String formatSeconds(double seconds) {
        return new DecimalFormat("0.0").format(seconds) + "s";
    }

    private static String formatBytes(long bytes) {
        if (bytes < 1024) {
            return bytes + " B";
        }
        if (bytes < 1024 * 1024) {
            return new DecimalFormat("0.0").format(bytes / 1024.0) + " KB";
        }
        return new DecimalFormat("0.00").format(bytes / (1024.0 * 1024.0)) + " MB";
    }

    private int dp(int value) {
        float density = getResources().getDisplayMetrics().density;
        return Math.round(value * density);
    }
}
