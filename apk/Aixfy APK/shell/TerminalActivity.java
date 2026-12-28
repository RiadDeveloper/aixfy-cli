package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.os.Bundle;
import android.os.Environment;
import android.view.MenuItem;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.HorizontalScrollView;
import android.widget.PopupMenu;
import android.widget.ProgressBar;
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
 * a directory prompt, ANSI colours, history, Tab completion, a Stop
 * button that kills the running command, and a natural-language
 * preview (type what you want in plain words, see the matched
 * command, run it on confirm). Since the 2026-12-09 Stitch redesign
 * the screen is the Stitch Build Terminal: top bar (back + title +
 * copy log), a thin 2px progress bar, a status line (BUILD
 * SUCCESSFUL + timing), the terminal card, and an output card with
 * the built .aix. The bottom Build/Share bar and the extra-keys row
 * are gone — Build lives in the toolbar menu (and the editor's play
 * action), Share lives on the output card.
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
 *   <li>Typing the disabled command ({@code package-apk}) prints
 *       {@link CliBridge#disabledMessage(String)} and runs nothing.
 *       {@code upgrade} and {@code uninstall} run in the app: after
 *       the CLI exits, {@link CliBridge#consumeAppRequests} opens
 *       the Android installer / uninstall screen they asked for.</li>
 *   <li>The Build menu item runs {@code build} in the project directory.</li>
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
 *       action on the output card copies the newest built .aix to
 *       Downloads/Aixfy/ and shows the path — there is no
 *       FileProvider in the app, so there is no share sheet; the
 *       Downloads copy is the shareable file.</li>
 *   <li>Settings wired: terminal font size, haptics,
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

    // Stitch palette.

    private TerminalView terminalView;
    private TextView titleText;
    private Button stopButton;
    /** Stitch Build Terminal chrome: progress, status line, output card. */
    private ProgressBar progressBar;
    private ImageView statusIcon;
    private TextView statusText;
    private TextView timingText;
    private View outputCard;
    private TextView outputPathText;
    private TextView outputSizeText;
    private Button shareCardButton;
    /** The .aix from the last successful build in this session (or a
     *  previous one, restored from the recorded build status). */
    private volatile File lastBuiltAix;

    private File workDir;
    /** Directory before the last typed {@code cd} ({@code cd -}). */
    private File previousWorkDir;
    private String themeAtCreate;
    private boolean nightAtCreate;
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
        // Screenshots always work in this app.
        getWindow().clearFlags(
                android.view.WindowManager.LayoutParams.FLAG_SECURE);
        themeAtCreate = AppSettings.getTheme(this);
        nightAtCreate = AppSettings.isNight(this);

        String dir = getIntent().getStringExtra(EXTRA_WORK_DIR);
        workDir = dir != null ? new File(dir) : getFilesDir();
        final String[] initialArgs = getIntent().getStringArrayExtra(EXTRA_INITIAL_ARGS);
        final String prefill = getIntent().getStringExtra(EXTRA_PREFILL);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));
        root.setBackgroundColor(Palette.bg);

        // Tab bar (Stitch Terminal): active project tab with a teal
        // underline, + opens Commands, x closes the terminal.
        LinearLayout toolbar = new LinearLayout(this);
        toolbar.setOrientation(LinearLayout.HORIZONTAL);
        toolbar.setGravity(android.view.Gravity.CENTER_VERTICAL);
        toolbar.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        toolbar.setBackgroundColor(Palette.card);
        toolbar.setPadding(dp(12), dp(8), dp(8), 0);

        LinearLayout tab = new LinearLayout(this);
        tab.setOrientation(LinearLayout.VERTICAL);
        LinearLayout tabTop = new LinearLayout(this);
        tabTop.setOrientation(LinearLayout.HORIZONTAL);
        tabTop.setGravity(android.view.Gravity.CENTER_VERTICAL);
        tabTop.setPadding(dp(6), dp(6), dp(14), dp(10));
        ImageView tabIcon = new ImageView(this);
        tabIcon.setImageResource(R.drawable.ic_terminal);
        tabIcon.setColorFilter(Palette.primary);
        tabIcon.setLayoutParams(new LinearLayout.LayoutParams(dp(19), dp(19)));
        tabTop.addView(tabIcon);
        titleText = new TextView(this);
        LinearLayout.LayoutParams titleParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        titleParams.leftMargin = dp(8);
        titleText.setLayoutParams(titleParams);
        titleText.setText(workDir.getName());
        titleText.setTextSize(15);
        titleText.setTypeface(Typeface.MONOSPACE);
        titleText.setTextColor(Palette.primary);
        titleText.setSingleLine(true);
        titleText.setEllipsize(android.text.TextUtils.TruncateAt.END);
        titleText.setMaxWidth(dp(180));
        tabTop.addView(titleText);
        tab.addView(tabTop);
        View tabLine = new View(this);
        tabLine.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(2)));
        tabLine.setBackgroundColor(Palette.primary);
        tab.addView(tabLine);
        toolbar.addView(tab);

        View spacer = new View(this);
        spacer.setLayoutParams(new LinearLayout.LayoutParams(0, dp(1), 1f));
        toolbar.addView(spacer);

        ImageButton addButton = new ImageButton(this);
        addButton.setImageResource(R.drawable.ic_add);
        addButton.setContentDescription(getString(R.string.terminal_commands));
        addButton.setBackgroundColor(Color.TRANSPARENT);
        addButton.setColorFilter(Palette.muted);
        addButton.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        addButton.setOnClickListener(v -> openCommands());
        toolbar.addView(addButton);

        ImageButton closeButton = new ImageButton(this);
        closeButton.setImageResource(R.drawable.ic_close);
        closeButton.setContentDescription(getString(R.string.back));
        closeButton.setBackgroundColor(Color.TRANSPARENT);
        closeButton.setColorFilter(Palette.muted);
        closeButton.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        closeButton.setOnClickListener(v -> finish());
        toolbar.addView(closeButton);
        root.addView(toolbar);

        // Thin 2px progress bar (primary, 100% when done).
        progressBar = new ProgressBar(this, null,
                android.R.attr.progressBarStyleHorizontal);
        progressBar.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(2)));
        progressBar.setMax(100);
        progressBar.setProgress(0);
        int teal = Palette.primary;
        progressBar.setProgressTintList(ColorStateList.valueOf(teal));
        progressBar.setIndeterminateTintList(ColorStateList.valueOf(teal));
        root.addView(progressBar);

        // Status line: green check + BUILD SUCCESSFUL + mono timing.
        LinearLayout statusRow = new LinearLayout(this);
        statusRow.setOrientation(LinearLayout.HORIZONTAL);
        statusRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        statusRow.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        statusRow.setPadding(dp(16), dp(8), dp(16), dp(8));
        statusIcon = new ImageView(this);
        statusIcon.setImageResource(R.drawable.ic_check_circle);
        statusIcon.setColorFilter(Palette.success);
        statusIcon.setVisibility(View.GONE);
        statusRow.addView(statusIcon);
        statusText = new TextView(this);
        LinearLayout.LayoutParams statusParams = new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        statusParams.leftMargin = dp(8);
        statusText.setLayoutParams(statusParams);
        statusText.setText(R.string.terminal_status_idle);
        statusText.setTextSize(14);
        statusText.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        statusText.setTextColor(Palette.text);
        statusRow.addView(statusText);
        timingText = new TextView(this);
        timingText.setTypeface(Typeface.MONOSPACE);
        timingText.setTextSize(13);
        timingText.setTextColor(Palette.muted);
        statusRow.addView(timingText);

        ImageButton copyButton = new ImageButton(this);
        copyButton.setImageResource(R.drawable.ic_copy);
        copyButton.setBackgroundColor(Color.TRANSPARENT);
        copyButton.setColorFilter(Palette.muted);
        copyButton.setContentDescription(getString(R.string.terminal_copy_log));
        copyButton.setLayoutParams(new LinearLayout.LayoutParams(dp(40), dp(40)));
        copyButton.setOnClickListener(v -> {
            CliBridge.copyToClipboard(TerminalActivity.this, terminalView.getLogText());
            Toasts.show(TerminalActivity.this,
                    R.string.terminal_log_copied, Toast.LENGTH_SHORT);
        });
        statusRow.addView(copyButton);

        stopButton = new Button(this);
        stopButton.setText(R.string.terminal_stop);
        stopButton.setAllCaps(false);
        stopButton.setTextSize(13);
        stopButton.setTextColor(Palette.error);
        stopButton.setBackground(rounded(Palette.errorContainer, 999, Palette.error));
        stopButton.setMinWidth(0);
        stopButton.setMinimumWidth(0);
        stopButton.setPadding(dp(16), 0, dp(16), 0);
        stopButton.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, dp(36)));
        stopButton.setEnabled(false);
        stopButton.setOnClickListener(v -> stopCurrentCommand());
        statusRow.addView(stopButton);

        ImageButton menuButton = new ImageButton(this);
        menuButton.setImageResource(R.drawable.ic_more_vert);
        menuButton.setBackgroundColor(Color.TRANSPARENT);
        menuButton.setColorFilter(Palette.muted);
        menuButton.setLayoutParams(new LinearLayout.LayoutParams(dp(40), dp(40)));
        menuButton.setOnClickListener(v -> showTerminalMenu(v));
        statusRow.addView(menuButton);
        root.addView(statusRow);

        terminalView = new TerminalView(this);
        LinearLayout.LayoutParams termParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f);
        termParams.leftMargin = dp(16);
        termParams.rightMargin = dp(16);
        terminalView.setLayoutParams(termParams);
        terminalView.setTerminalFontSize(AppSettings.getTerminalFontSizeSp(this));
        terminalView.setWorkDir(workDir);
        root.addView(terminalView);

        // Output card (hidden until a build succeeds): "Output .aix" +
        // inventory icon + teal mono path + size + Share action.
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams cardParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        cardParams.leftMargin = dp(16);
        cardParams.rightMargin = dp(16);
        cardParams.topMargin = dp(12);
        cardParams.bottomMargin = dp(8);
        card.setLayoutParams(cardParams);
        card.setBackground(rounded(Palette.card, 18, Palette.border));
        card.setPadding(dp(16), dp(12), dp(16), dp(12));
        card.setVisibility(View.GONE);
        outputCard = card;
        LinearLayout cardRow = new LinearLayout(this);
        cardRow.setOrientation(LinearLayout.HORIZONTAL);
        cardRow.setGravity(android.view.Gravity.CENTER_VERTICAL);
        cardRow.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        ImageView outIcon = new ImageView(this);
        outIcon.setImageResource(R.drawable.ic_inventory);
        outIcon.setColorFilter(Palette.primary);
        cardRow.addView(outIcon);
        TextView outLabel = new TextView(this);
        LinearLayout.LayoutParams labelParams = new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        labelParams.leftMargin = dp(8);
        outLabel.setLayoutParams(labelParams);
        outLabel.setText(R.string.terminal_output_label);
        outLabel.setTextSize(14);
        outLabel.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        outLabel.setTextColor(Palette.text);
        cardRow.addView(outLabel);
        shareCardButton = new Button(this);
        shareCardButton.setText(R.string.terminal_share);
        shareCardButton.setAllCaps(false);
        shareCardButton.setMinWidth(0);
        shareCardButton.setMinimumWidth(0);
        shareCardButton.setBackground(rounded(Palette.primary, 999, Palette.primary));
        shareCardButton.setTextColor(Palette.onPrimary);
        shareCardButton.setPadding(dp(18), 0, dp(18), 0);
        shareCardButton.setOnClickListener(v -> shareBuiltAix());
        cardRow.addView(shareCardButton);
        card.addView(cardRow);
        outputPathText = new TextView(this);
        outputPathText.setTypeface(Typeface.MONOSPACE);
        outputPathText.setTextSize(13);
        outputPathText.setTextColor(Palette.primary);
        outputPathText.setSingleLine(true);
        outputPathText.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        LinearLayout.LayoutParams pathParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        pathParams.topMargin = dp(8);
        outputPathText.setLayoutParams(pathParams);
        card.addView(outputPathText);
        outputSizeText = new TextView(this);
        outputSizeText.setTypeface(Typeface.MONOSPACE);
        outputSizeText.setTextSize(12);
outputSizeText.setTextColor(Palette.muted);
        card.addView(outputSizeText);
        root.addView(card);

        root.addView(quickChips());

        // A previous session's successful build still has a shareable
        // .aix, as long as the file is still in out/.
        BuildStatus.Status last = BuildStatus.get(this, workDir);
        if (last != null && last.ok && last.aixName != null) {
            File aix = new File(new File(workDir, "out"), last.aixName);
            if (aix.isFile()) {
                lastBuiltAix = aix;
                showOutputCard(aix);
            }
        }

        setContentView(root);

        // A terminal opened for a project is a project open
        // that can build: warm its needed daemons in parallel
        // (language-aware, background, deduped — see
        // DaemonPrewarm / PrewarmPlan). This includes the
        // editor Build button path (initialArgs = build): the
        // build flag goes on FIRST so queued prewarm starts
        // pause while this build runs and fire when it ends,
        // warming whatever the build itself did not already
        // leave warm for the next build — instead of this path
        // never asking for a warm-up at all (2026-12-15 phone
        // report: every build cold).
        String initialCommand = initialArgs == null ? null
                : CliBridge.commandWord(initialArgs);
        if ("build".equals(initialCommand) || "check".equals(initialCommand)) {
            DaemonPrewarm.setTerminalBuildRunning(true);
        }
        DaemonPrewarm.warmForProject(this, workDir);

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
        terminalView.appendLine(terminalView.getPromptText() + "cd "
                + workDir.getAbsolutePath());
        // One setup-status line when setup never completed: the
        // user otherwise only learns about it when a build fails.
        // (No line when setup finished -- or while MainActivity's
        // background setup is still running, when there is no failure
        // recorded yet and the marker is simply not there yet.)
        // isBundleReady, not isSetupComplete: the marker alone can
        // lie -- a current marker with a missing bundle must warn
        // too. Bundle tier is what builds need; template/aapt2
        // setup still running behind it is not a warning.
        if (!TermuxSetup.isBundleReady(this)) {
            String reason = TermuxSetup.setupFailureReason(this);
            if (reason != null) {
                terminalView.appendLine("Setup not finished: " + reason
                        + " Reopen the app to retry; builds may fail until setup finishes.");
            } else {
                // No failure recorded: setup is simply still
                // running (first install/update bundle extract).
                // Say that plainly — the old "if it keeps
                // failing, reopen the app" scared users while
                // setup was progressing normally and finished
                // in the same session (phone log 2026-12-21).
                terminalView.appendLine("Setup is still running — it finishes by itself; "
                        + "the first build waits for it and shows the progress.");
            }
        }
        if (initialArgs != null && initialArgs.length > 0) {
            runArgs(initialArgs);
        } else {
            terminalView.appendLine("Aixfy terminal — type a command, or pick Build from the menu.");
        }
        if (prefill != null && !prefill.isEmpty()) {
            terminalView.getInputField().setText(prefill);
            terminalView.getInputField().setSelection(prefill.length());
            terminalView.getInputField().requestFocus();
        }
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        // System dark/light toggled while running: uiMode is in
        // configChanges, so Android hands it here instead of
        // destroying the screen under the user.
        AppSettings.onUiModeChanged(this, nightAtCreate, newConfig);
    }

    @Override
    protected void onResume() {
        super.onResume();
        // Back in the terminal after a long absence the
        // daemons may have idle-exited or been killed while
        // the app was away; re-warm this project's needed set
        // (deduped inside DaemonPrewarm), like the editor.
        if (workDir != null) {
            DaemonPrewarm.warmForProject(this, workDir);
        }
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
        // cd is local, like clear/exit: it moves this terminal's
        // working directory (the CLI has no cd command; before
        // this it fell through to the CLI and errored). Moving
        // into a project warms its daemons at once, so a build
        // typed right after cd compiles warm.
        if (args.length > 0 && args[0].equals("cd")) {
            handleCd(args);
            return;
        }
        if (CliBridge.isDisabledInApp(trimmed)) {
            terminalView.appendLine(CliBridge.disabledMessage(trimmed));
            return;
        }
        runArgs(args);
    }

    /**
     * Typed {@code cd [dir]}: no argument or {@code ~} goes to
     * the app files dir, {@code -} back to the previous
     * directory, a relative path resolves against the current
     * one. On success the prompt, title and command history
     * follow (TerminalView.setWorkDir) and the new directory's
     * needed daemons start warming (a no-op for a non-project
     * folder — DaemonPrewarm plans only aixfy.yml folders).
     */
    private void handleCd(String[] args) {
        if (args.length > 2) {
            terminalView.appendLine("cd: too many arguments");
            return;
        }
        if (running.get()) {
            terminalView.appendLine(
                    "cd: a command is running — wait for it or tap Stop first.");
            return;
        }
        String target = args.length == 2 ? args[1] : "~";
        File dir;
        if (target.equals("~")) {
            dir = getFilesDir();
        } else if (target.startsWith("~/")) {
            dir = new File(getFilesDir(), target.substring(2));
        } else if (target.equals("-")) {
            if (previousWorkDir == null) {
                terminalView.appendLine("cd: no previous directory");
                return;
            }
            dir = previousWorkDir;
        } else if (new File(target).isAbsolute()) {
            dir = new File(target);
        } else {
            dir = new File(workDir, target);
        }
        try {
            dir = dir.getCanonicalFile();
        } catch (java.io.IOException ignored) {
            dir = dir.getAbsoluteFile();
        }
        if (!dir.isDirectory()) {
            terminalView.appendLine("cd: no such directory: " + target);
            return;
        }
        previousWorkDir = workDir;
        workDir = dir;
        terminalView.setWorkDir(workDir);
        if (titleText != null) {
            titleText.setText(workDir.getName());
        }
        DaemonPrewarm.warmForProject(this, workDir);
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
        // The command word, not args[0]: a global flag typed in
        // front ("-v uninstall --force") must not bypass the
        // disabled check or the copy/build handling below.
        final String command = CliBridge.commandWord(args);
        if (command != null && CliBridge.isDisabledInApp(command)) {
            terminalView.appendLine(CliBridge.disabledMessage(command));
            running.set(false);
            return;
        }
        final String[] effectiveArgs = applySettings(args);
        final boolean isCopy = "copy".equals(command);
        if ("build".equals(command) || "check".equals(command)) {
            // Typed builds never start the foreground build
            // service; tell DaemonPrewarm directly so no new
            // prewarm start launches against this build.
            // stopBuildService clears it on every exit path.
            DaemonPrewarm.setTerminalBuildRunning(true);
        }
        cancelled = false;
        runOutput.setLength(0);
        runStartedAtMs = System.currentTimeMillis();
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                stopButton.setEnabled(true);
                progressBar.setIndeterminate(true);
                progressBar.setProgress(0);
                statusIcon.setVisibility(View.GONE);
                // Status names the command actually running:
                // only a build says "Building…".
                if ("build".equals(command)) {
                    statusText.setText(R.string.terminal_status_running);
                } else if ("check".equals(command)) {
                    statusText.setText(R.string.terminal_status_checking);
                } else if (command != null) {
                    statusText.setText(getString(
                            R.string.terminal_status_running_command, command));
                } else {
                    statusText.setText(getString(
                            R.string.terminal_status_running_command, "aixfy"));
                }
                statusText.setTextColor(
                        Palette.text);
                timingText.setText("");
                outputCard.setVisibility(View.GONE);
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
     * {@code -v}; the resolver adds {@code --maven} or
     * {@code --gradle} to the commands that take it (build,
     * sync, jetify), unless the user typed a resolver flag
     * themselves. Quiet is NOT an arg (no CLI flag):
     * it only filters what is shown live (see postLine).
     */
    private String[] applySettings(String[] args) {
        boolean verbose = AppSettings.VERBOSITY_VERBOSE.equals(
                AppSettings.getVerbosity(this));
        String command = CliBridge.commandWord(args);
        boolean takesResolver = "build".equals(command) || "sync".equals(command)
                || "jetify".equals(command);
        // The resolver setting is real in both directions:
        // Maven adds --maven, Gradle adds --gradle. A resolver
        // flag the user typed themselves always wins.
        String resolverFlag = null;
        if (takesResolver) {
            boolean userChose = false;
            for (String arg : args) {
                if ("--maven".equals(arg) || "--gradle".equals(arg)
                        || arg.startsWith("--maven=")
                        || arg.startsWith("--gradle=")) {
                    userChose = true;
                    break;
                }
            }
            if (!userChose) {
                resolverFlag = AppSettings.RESOLVER_GRADLE.equals(
                        AppSettings.getResolver(this))
                        ? "--gradle" : "--maven";
            }
        }
        int extra = (verbose ? 1 : 0) + (resolverFlag != null ? 1 : 0);
        if (extra == 0) {
            return args;
        }
        String[] out = new String[args.length + extra];
        System.arraycopy(args, 0, out, 0, args.length);
        int i = args.length;
        if (verbose) {
            out[i++] = "-v";
        }
        if (resolverFlag != null) {
            out[i] = resolverFlag;
        }
        return out;
    }

    private void runCliStreaming(String[] args, boolean isCopy, String[] shownArgs) {
        // The CLI bridge ensures this command's setup tier (and
        // waits for it) before starting; setup progress lines
        // stream here, so a first-run build shows percent/MB
        // instead of looking stuck in silence.
        if (!TermuxSetup.isBundleReady(TerminalActivity.this)) {
            postLine("Aixfy setup is still running — progress below, "
                    + "the command starts as soon as the tools are ready.");
        }
        Process proc;
        try {
            // A git command typed in the build box uses the same
            // connected GitHub account as the Git page and the
            // terminal panel; other commands get no token.
            // commandWord, not args[0]: a global flag in front
            // ("-v git push") still gets the sign-in, and only
            // git commands ever do.
            java.util.Map<String, String> gitEnv =
                    "git".equals(CliBridge.commandWord(shownArgs))
                            ? GitHubAccount.env(TerminalActivity.this)
                            : null;
            if (gitEnv != null) {
                // Output goes straight to the screen here, so
                // no token capture lines may be printed.
                gitEnv.remove("AIXFY_GIT_TOKEN_CAPTURE");
            }
            proc = CliBridge.runCli(TerminalActivity.this, args, workDir,
                    gitEnv,
                    new TermuxSetup.ProgressListener() {
                        @Override
                        public void onProgress(String line) {
                            postLine(line);
                        }
                    });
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
            runOnUiThread(new Runnable() {
                @Override
                public void run() {
                    progressBar.setIndeterminate(false);
                    progressBar.setProgress(0);
                    statusIcon.setVisibility(View.GONE);
                    statusText.setText("build".equals(
                            CliBridge.commandWord(shownArgs))
                            ? R.string.terminal_status_cancelled
                            : R.string.terminal_status_cancelled_command);
                    statusText.setTextColor(Palette.muted);
                    timingText.setText("");
                }
            });
            finishRun();
            stopBuildService();
            return;
        }
        if (isCopy && stdoutCapture != null) {
            if (exitCode == 0) {
                final String message = CliBridge.copyWithMessage(
                        TerminalActivity.this, stdoutCapture.toString(), workDir);
                postLine(message);
            } else {
                // A failed copy must not put its partial stdout on
                // the clipboard and call it copied.
                postLine("Copy failed — nothing copied (exit code "
                        + exitCode + ").");
            }
        }
        // upgrade/uninstall leave an app request for the shell
        // (installer / uninstall screen); act on it now that the
        // CLI has exited. A cancelled run never reaches here.
        for (String line : CliBridge.consumeAppRequests(
                TerminalActivity.this)) {
            postLine(line);
        }
        double seconds = (System.currentTimeMillis() - runStartedAtMs) / 1000.0;
        postLine("Exit code: " + exitCode + " (" + formatSeconds(seconds) + ")");
        // Build/check results feed the editor's Problems panel (hook
        // documented in ProblemStore's javadoc): a clean run publishes
        // an empty list, clearing the panel.
        String shownCommand = CliBridge.commandWord(shownArgs);
        if ("build".equals(shownCommand) || "check".equals(shownCommand)) {
            final List<ProblemParser.Problem> problems =
                    ProblemParser.parse(runOutput.toString(), workDir);
            ProblemStore.publish(workDir, problems);
            if ("build".equals(shownCommand)) {
                if (exitCode == 0) {
                    File built = postBuildResult();
                    if (built != null) {
                        BuildStatus.recordSuccess(TerminalActivity.this, workDir, built);
                        lastBuiltAix = built;
                        final File shown = built;
                        runOnUiThread(new Runnable() {
                            @Override
                            public void run() {
                                showOutputCard(shown);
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
        final boolean wasBuild = "build".equals(shownCommand);
        final int finalExit = exitCode;
        final double finalSeconds = seconds;
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                updateBuildStatus(wasBuild, finalExit, finalSeconds);
            }
        });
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
                    Toasts.show(TerminalActivity.this,
                            R.string.share_failed, Toast.LENGTH_LONG);
                    postLine("Share failed: " + failure);
                    return;
                }
                postLine("Shared copy: " + saved.getAbsolutePath());
                Dialogs.showChoice(TerminalActivity.this,
                        getString(R.string.share_title),
                        getString(R.string.share_body, source.getName()),
                        getString(R.string.share_copy_path),
                        getString(android.R.string.ok),
                        () -> {
                            CliBridge.copyToClipboard(TerminalActivity.this,
                                    saved.getAbsolutePath());
                            Toasts.show(TerminalActivity.this,
                                    R.string.share_path_copied,
                                    Toast.LENGTH_SHORT);
                        }, null);
            });
        }, "aixfy-share").start();
    }

    private void finishRun() {
        running.set(false);
        runOnUiThread(new Runnable() {
            @Override
            public void run() {
                stopButton.setEnabled(false);
            }
        });
    }

    /** Quick-command chips: tap puts the command in the input line. */
    private View quickChips() {
        HorizontalScrollView scroll = new HorizontalScrollView(this);
        scroll.setHorizontalScrollBarEnabled(false);
        scroll.setBackgroundColor(Palette.card);
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setPadding(dp(12), dp(8), dp(12), dp(10));
        String[] commands = {"aixfy build", "aixfy check", "aixfy sync", "clear"};
        for (String command : commands) {
            Button chip = new Button(this);
            chip.setText(command);
            chip.setAllCaps(false);
            chip.setTextSize(13);
            chip.setTypeface(Typeface.MONOSPACE);
            chip.setTextColor(Palette.primary);
            chip.setBackground(rounded(Palette.elevated, 999, Palette.border));
            chip.setMinWidth(0);
            chip.setMinimumWidth(0);
            chip.setPadding(dp(16), 0, dp(16), 0);
            LinearLayout.LayoutParams chipParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.WRAP_CONTENT, dp(38));
            chipParams.rightMargin = dp(8);
            chip.setLayoutParams(chipParams);
            chip.setOnClickListener(v -> {
                terminalView.getInputField().setText(command);
                terminalView.getInputField().setSelection(command.length());
                terminalView.getInputField().requestFocus();
            });
            row.addView(chip);
        }
        scroll.addView(row);
        return scroll;
    }

    private GradientDrawable rounded(int color, int radiusDp, int strokeColor) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        bg.setStroke(dp(1), strokeColor);
        return bg;
    }

    private void openCommands() {
        Intent intent = new Intent(this, CommandsActivity.class);
        intent.putExtra(CommandsActivity.EXTRA_WORK_DIR,
                workDir.getAbsolutePath());
        intent.putExtra(CommandsActivity.EXTRA_RETURN_RESULT, true);
        startActivityForResult(intent, REQUEST_COMMANDS);
    }

    /** Toolbar overflow menu: Commands / Clear / Build / Share .aix. */
    private void showTerminalMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.terminal_commands);
        menu.getMenu().add(R.string.terminal_clear);
        menu.getMenu().add(R.string.terminal_build_menu);
        menu.getMenu().add(R.string.terminal_share);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
            if (item.getTitle().equals(getString(R.string.terminal_commands))) {
                openCommands();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.terminal_clear))) {
                terminalView.clear();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.terminal_build_menu))) {
                runBuild();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.terminal_share))) {
                shareBuiltAix();
                return true;
            }
            return false;
        });
        menu.show();
    }

    /** Shows the output card for a built .aix (path + size + Share). */
    private void showOutputCard(File aix) {
        outputPathText.setText("out/" + aix.getName());
        outputSizeText.setText(formatBytes(aix.length()));
        outputCard.setVisibility(View.VISIBLE);
    }

    /** Status line + progress bar for a finished run. */
    private void updateBuildStatus(boolean isBuild, int exitCode, double seconds) {
        if (AppSettings.getHaptics(this)) {
            statusText.performHapticFeedback(exitCode == 0
                    ? android.view.HapticFeedbackConstants.VIRTUAL_KEY
                    : android.view.HapticFeedbackConstants.LONG_PRESS);
        }
        progressBar.setIndeterminate(false);
        progressBar.setProgress(100);
        timingText.setText(formatSeconds(seconds));
        if (isBuild) {
            boolean ok = exitCode == 0;
            statusIcon.setVisibility(View.VISIBLE);
            statusIcon.setImageResource(R.drawable.ic_check_circle);
            statusIcon.setColorFilter(ok ? Palette.success : Palette.error);
            statusText.setText(ok ? R.string.terminal_status_success
                    : R.string.terminal_status_failed);
            statusText.setTextColor(ok ? Palette.success : Palette.error);
        } else {
            statusIcon.setVisibility(View.GONE);
            statusText.setText("Exit code: " + exitCode);
            statusText.setTextColor(
                    Palette.text);
        }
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
        DaemonPrewarm.setTerminalBuildRunning(false);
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
        return new DecimalFormat("0.00").format(seconds) + "s";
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
