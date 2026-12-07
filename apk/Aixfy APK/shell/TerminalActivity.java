package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;

import java.io.BufferedReader;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * In-app terminal: type Aixfy CLI commands, see the output stream in.
 *
 * <p>Entry point (called by the project screen):
 * {@link #start(Context, File, String[])} — pass the project directory as
 * {@code workDir} and, optionally, the first command to run as
 * {@code initialArgs} (e.g. {@code new String[]{"build"}}). With no
 * initial args the terminal just opens ready for typing.
 *
 * <p>Behaviour:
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
 * </ul>
 * The keyboard stays usable: the manifest declares
 * {@code android:windowSoftInputMode="adjustResize"} for this activity.
 */
public class TerminalActivity extends Activity {

    public static final String EXTRA_WORK_DIR = "com.riaddeveloper.aixfy.WORK_DIR";
    public static final String EXTRA_INITIAL_ARGS = "com.riaddeveloper.aixfy.INITIAL_ARGS";

    private TerminalView terminalView;
    private HorizontalScrollView suggestionsRow;
    private LinearLayout suggestionsContainer;
    private Button buildButton;

    private File workDir;
    private final ExecutorService executor = Executors.newSingleThreadExecutor();
    private final ExecutorService suggestExecutor = Executors.newSingleThreadExecutor();
    private volatile Process currentProcess;
    private final AtomicBoolean running = new AtomicBoolean(false);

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

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        String dir = getIntent().getStringExtra(EXTRA_WORK_DIR);
        workDir = dir != null ? new File(dir) : getFilesDir();
        final String[] initialArgs = getIntent().getStringArrayExtra(EXTRA_INITIAL_ARGS);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));

        terminalView = new TerminalView(this);
        terminalView.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        root.addView(terminalView);

        suggestionsRow = new HorizontalScrollView(this);
        suggestionsRow.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        suggestionsRow.setHorizontalScrollBarEnabled(false);
        suggestionsContainer = new LinearLayout(this);
        suggestionsContainer.setOrientation(LinearLayout.HORIZONTAL);
        suggestionsRow.addView(suggestionsContainer);
        root.addView(suggestionsRow);

        buildButton = new Button(this);
        buildButton.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        buildButton.setText("Build");
        buildButton.setOnClickListener(new View.OnClickListener() {
            @Override
            public void onClick(View v) {
                runBuild();
            }
        });
        root.addView(buildButton);

        setContentView(root);

        terminalView.setOnCommandListener(new TerminalView.OnCommandListener() {
            @Override
            public void onCommand(String line) {
                handleTypedLine(line);
            }
        });

        terminalView.getInputField().addTextChangedListener(new TextWatcher() {
            @Override
            public void beforeTextChanged(CharSequence s, int start, int count, int after) {
            }

            @Override
            public void onTextChanged(CharSequence s, int start, int before, int count) {
            }

            @Override
            public void afterTextChanged(Editable s) {
                updateSuggestions(s.toString());
            }
        });

        terminalView.appendLine("$ cd " + workDir.getAbsolutePath());
        // One setup-status line when first-run never completed: the
        // user otherwise only learns about it when a build fails.
        // (No line when setup finished -- or while MainActivity's
        // background setup is still running, when there is no failure
        // recorded yet and the marker is simply not there yet.)
        if (!TermuxSetup.isFirstRunComplete(this)) {
            String reason = TermuxSetup.firstRunFailureReason(this);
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
        updateSuggestions("");
    }

    @Override
    protected void onDestroy() {
        Process proc = currentProcess;
        if (proc != null) {
            proc.destroy();
        }
        executor.shutdownNow();
        suggestExecutor.shutdownNow();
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
        terminalView.appendLine("$ " + trimmed);

        // Local commands — never reach the CLI.
        if (trimmed.equals("clear")) {
            terminalView.clear();
            return;
        }
        if (trimmed.equals("exit")) {
            finish();
            return;
        }

        if (CliBridge.isDisabledInApp(trimmed)) {
            terminalView.appendLine(CliBridge.disabledMessage(trimmed));
            return;
        }
        runArgs(CliBridge.splitArgs(trimmed));
    }

    /** The Build button: runs {@code build} in the project directory. */
    private void runBuild() {
        runArgs(new String[]{"build"});
    }

    /** Runs CLI args, streaming output line by line into the terminal. */
    private void runArgs(final String[] args) {
        if (args == null || args.length == 0) {
            return;
        }
        if (!running.compareAndSet(false, true)) {
            terminalView.appendLine("A command is already running — wait for it to finish.");
            return;
        }
        final boolean isCopy = args[0].equals("copy");
        terminalView.appendLine("$ aixfy " + joinArgs(args));
        executor.execute(new Runnable() {
            @Override
            public void run() {
                runCliStreaming(args, isCopy);
            }
        });
    }

    private void runCliStreaming(String[] args, boolean isCopy) {
        Process proc;
        try {
            proc = CliBridge.runCli(TerminalActivity.this, args, workDir,
                    (java.util.Map<String, String>) null);
        } catch (IOException e) {
            postLine("Error: could not start the Aixfy CLI — " + e.getMessage());
            running.set(false);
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
            running.set(false);
            stopBuildService();
            return;
        } finally {
            currentProcess = null;
        }

        if (isCopy && stdoutCapture != null) {
            final String message = CliBridge.copyWithMessage(
                    TerminalActivity.this, stdoutCapture.toString(), workDir);
            postLine(message);
        }
        postLine("Exit code: " + exitCode);
        running.set(false);
        stopBuildService();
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
    // Suggestions
    // ------------------------------------------------------------------

    /** Refreshes the suggestion chips for the word being typed. */
    private void updateSuggestions(final String typed) {
        suggestExecutor.execute(new Runnable() {
            @Override
            public void run() {
                final List<String> matches = CliBridge.suggest(TerminalActivity.this, typed);
                runOnUiThread(new Runnable() {
                    @Override
                    public void run() {
                        showSuggestions(typed, matches);
                    }
                });
            }
        });
    }

    private void showSuggestions(String typed, List<String> matches) {
        suggestionsContainer.removeAllViews();
        if (matches == null || matches.isEmpty()) {
            suggestionsRow.setVisibility(View.GONE);
            return;
        }
        suggestionsRow.setVisibility(View.VISIBLE);
        final String prefix = lastWord(typed);
        for (final String name : matches) {
            Button chip = new Button(this);
            chip.setText(name);
            chip.setAllCaps(false);
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            int margin = dp(4);
            params.setMargins(margin, margin, margin, margin);
            chip.setLayoutParams(params);
            chip.setOnClickListener(new View.OnClickListener() {
                @Override
                public void onClick(View v) {
                    completeWord(prefix, name);
                }
            });
            suggestionsContainer.addView(chip);
        }
    }

    /** Replaces the word being typed with the tapped suggestion. */
    private void completeWord(String prefix, String replacement) {
        Editable text = terminalView.getInputField().getText();
        if (text == null) {
            return;
        }
        String current = text.toString();
        String completed;
        if (prefix == null || prefix.isEmpty()) {
            completed = current.isEmpty() ? replacement : current + replacement;
        } else if (current.endsWith(prefix)) {
            completed = current.substring(0, current.length() - prefix.length()) + replacement;
        } else {
            completed = current + replacement;
        }
        terminalView.getInputField().setText(completed);
        terminalView.getInputField().setSelection(completed.length());
        terminalView.getInputField().requestFocus();
    }

    private static String lastWord(String typed) {
        if (typed == null) {
            return "";
        }
        String trimmed = typed.trim();
        if (trimmed.isEmpty()) {
            return "";
        }
        int space = trimmed.lastIndexOf(' ');
        return space < 0 ? trimmed : trimmed.substring(space + 1);
    }

    // ------------------------------------------------------------------
    // Helpers
    // ------------------------------------------------------------------

    private void postLine(final String line) {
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

    private int dp(int value) {
        float density = getResources().getDisplayMetrics().density;
        return Math.round(value * density);
    }
}
