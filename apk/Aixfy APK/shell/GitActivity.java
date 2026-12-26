package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.net.Uri;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.os.Bundle;
import android.text.InputType;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.BackgroundColorSpan;
import android.text.style.ForegroundColorSpan;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.HorizontalScrollView;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;

/**
 * Source control for one project, VS Code style: the app-level
 * GitHub account at the top, branch, changed files (tap for diff),
 * commit, push, pull, branches, history, clone from your repos.
 *
 * <p>All git work runs through the CLI's built-in go-git
 * ({@code aixfy git ...}) — no git binary needed on the phone.
 * The token comes from {@link GitHubAccount} (Keystore-encrypted)
 * and reaches the CLI only in the process environment.</p>
 */
public class GitActivity extends Activity {

    public static final String EXTRA_PROJECT_DIR = "com.riaddeveloper.aixfy.PROJECT_DIR";
    public static final String EXTRA_ACCOUNT_MODE = "com.riaddeveloper.aixfy.ACCOUNT_MODE";

    private File projectDir;
    /** Opened from Home: account + clone only. projectDir is the
     *  projects folder itself, so Init/Commit/Publish there would
     *  act on the whole projects root — they are hidden and
     *  refused, and clones land inside the projects folder. */
    private boolean accountMode;
    private LinearLayout commitRow;
    private LinearLayout actionsRow;
    private TextView logTitle;
    private int refreshGeneration;
    private boolean resumedOnce;
    private int stagedCount;
    private int changesCount;
    private boolean statusLoaded;
    private boolean hasCommits;
    private boolean commitsKnown;
    private String themeAtCreate;
    private TextView accountView;
    // Account screen card (account mode only).
    private TextView accountAvatar;
    private TextView accountName;
    private TextView accountStatus;
    private TextView accountHelp;
    private Button accountPrimary;
    private Button accountDisconnect;
    private TextView branchView;
    private TextView remoteView;
    private LinearLayout publishBox;
    private TextView stagedTitle;
    private LinearLayout stagedBox;
    private TextView changesTitle;
    private LinearLayout changesBox;
    private LinearLayout logBox;
    private TextView outputView;
    private EditText commitInput;
    private final List<Button> buttons = new ArrayList<>();
    private volatile boolean busy;

    public static void start(Context ctx, File projectDir) {
        Intent intent = new Intent(ctx, GitActivity.class);
        if (projectDir != null) {
            intent.putExtra(EXTRA_PROJECT_DIR, projectDir.getAbsolutePath());
        }
        if (!(ctx instanceof Activity)) {
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        ctx.startActivity(intent);
    }

    /** GitHub account screen from Home (projectsDir = clone target root). */
    public static void startAccount(Context ctx, File projectsDir) {
        Intent intent = new Intent(ctx, GitActivity.class);
        if (projectsDir != null) {
            intent.putExtra(EXTRA_PROJECT_DIR, projectsDir.getAbsolutePath());
        }
        intent.putExtra(EXTRA_ACCOUNT_MODE, true);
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
        String dir = getIntent().getStringExtra(EXTRA_PROJECT_DIR);
        projectDir = dir != null ? new File(dir) : getFilesDir();
        accountMode = getIntent().getBooleanExtra(EXTRA_ACCOUNT_MODE, false);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundColor(getColor(R.color.aixfy_surface));
        int pad = dp(16);
        root.setPadding(pad, pad, pad, pad);

        TextView eyebrow = text(getString(R.string.git_source_control), 11, true);
        eyebrow.setTextColor(getColor(R.color.aixfy_primary));
        eyebrow.setLetterSpacing(0.18f);
        root.addView(eyebrow);

        TextView title = text(accountMode
                ? getString(R.string.git_account_title)
                : getString(R.string.git_title, projectDir.getName()), 20, true);
        root.addView(title);

        if (accountMode) {
            root.addView(buildAccountCard());
        }

        accountView = text("", 14, false);
        accountView.setTextColor(getColor(R.color.aixfy_primary));
        accountView.setPadding(0, dp(6), 0, dp(2));
        accountView.setOnClickListener(v -> accountTapped());
        root.addView(accountView);

        branchView = text("", 14, false);
        branchView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        branchView.setOnClickListener(v -> showBranches());
        root.addView(branchView);

        remoteView = text("", 13, false);
        remoteView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        root.addView(remoteView);

        // Publish card: shown when the project has no GitHub
        // remote yet (VS Code's "Publish to GitHub").
        publishBox = new LinearLayout(this);
        publishBox.setOrientation(LinearLayout.VERTICAL);
        publishBox.setBackgroundResource(R.drawable.bg_card);
        publishBox.setPadding(dp(14), dp(12), dp(14), dp(12));
        LinearLayout.LayoutParams publishParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        publishParams.topMargin = dp(10);
        publishBox.setLayoutParams(publishParams);
        TextView publishHelp = text(getString(R.string.git_publish_help), 14, false);
        publishBox.addView(publishHelp);
        LinearLayout publishRow = row();
        addButton(publishRow, R.string.git_publish, v -> publishMenu());
        publishBox.addView(publishRow);
        publishBox.setVisibility(View.GONE);
        root.addView(publishBox);

        // The commit message lives on the screen itself, big
        // enough to write properly — not a one-line dialog.
        commitInput = new EditText(this);
        commitInput.setHint(R.string.git_commit_hint);
        commitInput.setInputType(InputType.TYPE_CLASS_TEXT
                | InputType.TYPE_TEXT_FLAG_MULTI_LINE
                | InputType.TYPE_TEXT_FLAG_CAP_SENTENCES);
        commitInput.setMinLines(2);
        commitInput.setMaxLines(4);
        commitInput.setGravity(Gravity.TOP | Gravity.START);
        commitInput.setBackgroundResource(R.drawable.bg_text_field);
        commitInput.setTextColor(getColor(R.color.aixfy_on_surface));
        commitInput.setHintTextColor(getColor(R.color.aixfy_outline));
        commitInput.setPadding(dp(12), dp(10), dp(12), dp(10));
        LinearLayout.LayoutParams commitParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        commitParams.topMargin = dp(10);
        commitInput.setLayoutParams(commitParams);
        root.addView(commitInput);

        commitRow = row();
        addButton(commitRow, R.string.git_commit, v -> doCommit());
        addButton(commitRow, R.string.git_push, v -> runGit(new String[]{"git", "push"}, true));
        addButton(commitRow, R.string.git_pull, v -> runGit(new String[]{"git", "pull"}, true));
        addButton(commitRow, R.string.git_sync, v -> runGit(
                new String[]{"git", "pull"}, false,
                () -> runGit(new String[]{"git", "push"}, true)));
        root.addView(commitRow);

        actionsRow = row();
        addButton(actionsRow, R.string.git_refresh, v -> refresh());
        addButton(actionsRow, R.string.git_clone, v -> cloneMenu());
        if (!accountMode) {
            addButton(actionsRow, R.string.git_init, v -> runGit(new String[]{"git", "init"}, true));
            addButton(actionsRow, R.string.git_branch_new, v -> askNewBranch());
        }
        root.addView(actionsRow);

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = new LinearLayout(this);
        body.setOrientation(LinearLayout.VERTICAL);

        stagedTitle = sectionTitle(R.string.git_staged_title);
        body.addView(stagedTitle);
        stagedBox = new LinearLayout(this);
        stagedBox.setOrientation(LinearLayout.VERTICAL);
        body.addView(stagedBox);

        changesTitle = sectionTitle(R.string.git_changes_title);
        body.addView(changesTitle);
        changesBox = new LinearLayout(this);
        changesBox.setOrientation(LinearLayout.VERTICAL);
        body.addView(changesBox);

        logTitle = sectionTitle(R.string.git_log_title);
        body.addView(logTitle);
        logBox = new LinearLayout(this);
        logBox.setOrientation(LinearLayout.VERTICAL);
        body.addView(logBox);

        outputView = text("", 12, false);
        outputView.setTypeface(Typeface.MONOSPACE);
        outputView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        outputView.setPadding(0, dp(12), 0, 0);
        body.addView(outputView);

        scroll.addView(body);
        root.addView(scroll);
        setContentView(root);
        if (accountMode) {
            // No repository actions on the projects root. The
            // account card carries the actions; the output area
            // below it is a message card, not a bare error line.
            publishBox.setVisibility(View.GONE);
            commitInput.setVisibility(View.GONE);
            commitRow.setVisibility(View.GONE);
            actionsRow.setVisibility(View.GONE);
            accountView.setVisibility(View.GONE);
            branchView.setVisibility(View.GONE);
            remoteView.setVisibility(View.GONE);
            stagedTitle.setVisibility(View.GONE);
            changesTitle.setVisibility(View.GONE);
            logTitle.setVisibility(View.GONE);
            outputView.setTypeface(null);
            outputView.setTextSize(13);
            outputView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
            outputView.setBackgroundResource(R.drawable.bg_card);
            outputView.setPadding(dp(14), dp(12), dp(14), dp(12));
            LinearLayout.LayoutParams outParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            outParams.topMargin = dp(14);
            outputView.setLayoutParams(outParams);
            outputView.setText(R.string.git_account_help);
        }
        refresh();
    }

    @Override
    protected void onResume() {
        super.onResume();
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
        updateAccountLine();
        // Coming back (from the editor, a browser sign-in, ...)
        // shows the current state, not the one from onCreate.
        // The first resume is skipped: onCreate just refreshed.
        if (resumedOnce) {
            refresh();
        }
        resumedOnce = true;
    }

    // ------------------------------------------------------------------
    // Account
    // ------------------------------------------------------------------

    private void updateAccountLine() {
        if (GitHubAccount.isConnected(this)) {
            accountView.setText(getString(R.string.git_connected_as,
                    GitHubAccount.displayName(this)));
        } else if (GitHubAccount.needsReconnect(this)) {
            accountView.setText(R.string.git_reconnect);
        } else {
            accountView.setText(R.string.git_connect);
        }
        if (accountMode && accountName != null) {
            updateAccountCard();
        }
    }

    /** The account card at the top of the GitHub account screen. */
    private View buildAccountCard() {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackgroundResource(R.drawable.bg_card);
        card.setPadding(dp(18), dp(18), dp(18), dp(18));
        LinearLayout.LayoutParams cardParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        cardParams.topMargin = dp(14);
        card.setLayoutParams(cardParams);

        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        accountAvatar = text("G", 22, true);
        accountAvatar.setGravity(Gravity.CENTER);
        accountAvatar.setTextColor(getColor(R.color.aixfy_on_primary));
        GradientDrawable avatarBg = new GradientDrawable();
        avatarBg.setShape(GradientDrawable.OVAL);
        avatarBg.setColor(getColor(R.color.aixfy_primary));
        accountAvatar.setBackground(avatarBg);
        accountAvatar.setLayoutParams(new LinearLayout.LayoutParams(dp(56), dp(56)));
        head.addView(accountAvatar);

        LinearLayout names = new LinearLayout(this);
        names.setOrientation(LinearLayout.VERTICAL);
        names.setPadding(dp(14), 0, 0, 0);
        names.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        accountName = text("", 18, true);
        names.addView(accountName);
        accountStatus = text("", 12, true);
        accountStatus.setPadding(dp(8), dp(3), dp(8), dp(3));
        LinearLayout.LayoutParams statusParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        statusParams.topMargin = dp(5);
        accountStatus.setLayoutParams(statusParams);
        names.addView(accountStatus);
        head.addView(names);
        card.addView(head);

        accountHelp = text("", 14, false);
        accountHelp.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        accountHelp.setPadding(0, dp(14), 0, 0);
        accountHelp.setLineSpacing(0, 1.15f);
        card.addView(accountHelp);

        accountPrimary = new Button(this);
        accountPrimary.setAllCaps(false);
        accountPrimary.setTextSize(15);
        accountPrimary.setBackgroundResource(R.drawable.bg_button_primary);
        accountPrimary.setTextColor(getColor(R.color.aixfy_on_primary));
        LinearLayout.LayoutParams primaryParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(50));
        primaryParams.topMargin = dp(16);
        accountPrimary.setLayoutParams(primaryParams);
        buttons.add(accountPrimary);
        card.addView(accountPrimary);

        Button cloneUrl = new Button(this);
        cloneUrl.setText(R.string.git_clone_url);
        cloneUrl.setAllCaps(false);
        cloneUrl.setTextSize(15);
        cloneUrl.setBackgroundResource(R.drawable.bg_button_tonal);
        cloneUrl.setTextColor(getColor(R.color.aixfy_on_surface));
        LinearLayout.LayoutParams cloneParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(50));
        cloneParams.topMargin = dp(10);
        cloneUrl.setLayoutParams(cloneParams);
        cloneUrl.setOnClickListener(v -> askCloneUrl());
        buttons.add(cloneUrl);
        card.addView(cloneUrl);

        accountDisconnect = new Button(this);
        accountDisconnect.setText(R.string.git_disconnect);
        accountDisconnect.setAllCaps(false);
        accountDisconnect.setBackgroundColor(0);
        accountDisconnect.setTextColor(getColor(R.color.aixfy_error));
        accountDisconnect.setOnClickListener(v -> {
            GitHubAccount.disconnect(this);
            updateAccountLine();
            Toast.makeText(this, R.string.git_disconnected,
                    Toast.LENGTH_SHORT).show();
        });
        buttons.add(accountDisconnect);
        card.addView(accountDisconnect);
        return card;
    }

    private void updateAccountCard() {
        boolean connected = GitHubAccount.isConnected(this);
        boolean reconnect = !connected && GitHubAccount.needsReconnect(this);
        String name = connected ? GitHubAccount.displayName(this) : "";
        accountName.setText(connected ? name
                : getString(R.string.git_account_title));
        accountAvatar.setText(connected && !name.isEmpty()
                ? name.substring(0, 1).toUpperCase(java.util.Locale.ROOT)
                : "G");
        accountStatus.setText(connected ? R.string.git_status_connected
                : reconnect ? R.string.git_status_reconnect
                : R.string.git_status_not_connected);
        GradientDrawable pill = new GradientDrawable();
        pill.setShape(GradientDrawable.RECTANGLE);
        pill.setCornerRadius(dp(20));
        pill.setColor(getColor(connected
                ? R.color.aixfy_success_container
                : R.color.aixfy_error_container));
        accountStatus.setBackground(pill);
        accountStatus.setTextColor(getColor(connected
                ? R.color.aixfy_success : R.color.aixfy_error));
        accountHelp.setText(connected
                ? R.string.git_account_connected_help
                : R.string.git_account_not_connected_help);
        accountPrimary.setText(connected
                ? R.string.git_my_repos : R.string.git_connect);
        accountPrimary.setOnClickListener(v -> {
            if (GitHubAccount.isConnected(this)) {
                showMyRepos();
            } else {
                askConnect();
            }
        });
        accountDisconnect.setVisibility(connected ? View.VISIBLE : View.GONE);
    }

    private void accountTapped() {
        if (GitHubAccount.isConnected(this)) {
            new AlertDialog.Builder(this)
                    .setTitle(GitHubAccount.displayName(this))
                    .setItems(new CharSequence[]{
                            getString(R.string.git_my_repos),
                            getString(R.string.git_disconnect)}, (d, which) -> {
                        if (which == 0) {
                            showMyRepos();
                        } else {
                            GitHubAccount.disconnect(this);
                            updateAccountLine();
                            Toast.makeText(this, R.string.git_disconnected,
                                    Toast.LENGTH_SHORT).show();
                        }
                    })
                    .show();
        } else {
            askConnect();
        }
    }

    /**
     * Connect: device sign-in is the main path (short code, approve
     * in the browser, no token to copy). Pasting a personal access
     * token stays as a quiet fallback.
     */
    private void askConnect() {
        LinearLayout box = new LinearLayout(this);
        box.setOrientation(LinearLayout.VERTICAL);
        int pad = dp(20);
        box.setPadding(pad, dp(8), pad, 0);
        TextView help = text(getString(R.string.git_signin_help), 14, false);
        help.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        box.addView(help);
        Button signIn = new Button(this);
        signIn.setText(R.string.git_signin);
        signIn.setAllCaps(false);
        LinearLayout.LayoutParams signInParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        signInParams.topMargin = dp(16);
        signIn.setLayoutParams(signInParams);
        box.addView(signIn);
        Button useToken = new Button(this);
        useToken.setText(R.string.git_use_token);
        useToken.setAllCaps(false);
        useToken.setBackgroundColor(0);
        useToken.setTextColor(getColor(R.color.aixfy_primary));
        box.addView(useToken);

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(R.string.git_connect_title)
                .setView(box)
                .setNegativeButton(R.string.cancel, null)
                .create();
        signIn.setOnClickListener(v -> {
            dialog.dismiss();
            startDeviceLogin();
        });
        useToken.setOnClickListener(v -> {
            dialog.dismiss();
            askTokenConnect();
        });
        dialog.show();
    }

    /**
     * OAuth device flow through the CLI ({@code aixfy git login}):
     * the CLI prints a DEVICE line with the short code, this screen
     * shows it big with a button to open GitHub, and the CLI polls
     * until approval. The token comes back on a TOKEN line of the
     * process output only — it is captured here, never shown, never
     * logged — and then verified and stored exactly like a pasted
     * token. Cancel destroys the polling process.
     */
    private void startDeviceLogin() {
        if (busy) {
            Toast.makeText(this, R.string.git_running, Toast.LENGTH_SHORT).show();
            return;
        }
        setBusy(true);

        LinearLayout box = new LinearLayout(this);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setGravity(Gravity.CENTER_HORIZONTAL);
        int pad = dp(20);
        box.setPadding(pad, dp(8), pad, 0);
        TextView codeView = text(getString(R.string.git_signin_getting_code), 16, false);
        codeView.setGravity(Gravity.CENTER);
        box.addView(codeView);
        Button copyCode = new Button(this);
        copyCode.setText(R.string.git_signin_copy_code);
        copyCode.setAllCaps(false);
        copyCode.setBackgroundColor(0);
        copyCode.setTextColor(getColor(R.color.aixfy_primary));
        copyCode.setEnabled(false);
        box.addView(copyCode);
        TextView help = text(getString(R.string.git_signin_code_help), 14, false);
        help.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        help.setGravity(Gravity.CENTER);
        help.setPadding(0, dp(10), 0, 0);
        box.addView(help);
        TextView waiting = text("", 13, false);
        waiting.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        waiting.setGravity(Gravity.CENTER);
        waiting.setPadding(0, dp(8), 0, 0);
        box.addView(waiting);

        final String[] verifyUrl = {null};
        final Process[] process = {null};
        final boolean[] cancelled = {false};

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(R.string.git_signin)
                .setView(box)
                .setPositiveButton(R.string.git_signin_open, null)
                .setNegativeButton(R.string.cancel, (d, which) -> {
                    cancelled[0] = true;
                    if (process[0] != null) {
                        process[0].destroy();
                    }
                    setBusy(false);
                })
                .setCancelable(false)
                .create();
        dialog.setOnShowListener(d -> {
            Button open = dialog.getButton(AlertDialog.BUTTON_POSITIVE);
            open.setEnabled(false);
            open.setOnClickListener(v -> {
                if (verifyUrl[0] != null) {
                    try {
                        startActivity(new Intent(Intent.ACTION_VIEW,
                                Uri.parse(verifyUrl[0])));
                    } catch (Exception e) {
                        Toast.makeText(this, verifyUrl[0],
                                Toast.LENGTH_LONG).show();
                    }
                }
            });
        });
        dialog.show();

        new Thread(() -> {
            String token = null;
            StringBuilder errors = new StringBuilder();
            int exit = 1;
            try {
                Process proc = CliBridge.runCli(this,
                        new String[]{"git", "login"}, projectDir,
                        (java.util.Map<String, String>) null);
                process[0] = proc;
                if (cancelled[0]) {
                    proc.destroy();
                }
                Thread errThread = new Thread(() -> {
                    try (BufferedReader reader = new BufferedReader(
                            new InputStreamReader(proc.getErrorStream(),
                                    StandardCharsets.UTF_8))) {
                        String line;
                        while ((line = reader.readLine()) != null) {
                            synchronized (errors) {
                                errors.append(line).append('\n');
                            }
                        }
                    } catch (Exception ignored) {
                        // Process destroyed on cancel: nothing to report.
                    }
                });
                errThread.start();
                try (BufferedReader reader = new BufferedReader(
                        new InputStreamReader(proc.getInputStream(),
                                StandardCharsets.UTF_8))) {
                    String line;
                    while ((line = reader.readLine()) != null) {
                        if (line.startsWith("DEVICE ")) {
                            String[] parts = line.split(" ");
                            if (parts.length >= 3) {
                                final String userCode = parts[1];
                                verifyUrl[0] = parts[2];
                                runOnUiThread(() -> {
                                    codeView.setText(userCode);
                                    // Tap the code, or the button under
                                    // it, to copy it.
                                    View.OnClickListener copy = v -> {
                                        ClipboardManager clipboard =
                                                (ClipboardManager) getSystemService(
                                                        Context.CLIPBOARD_SERVICE);
                                        if (clipboard != null) {
                                            clipboard.setPrimaryClip(ClipData
                                                    .newPlainText("GitHub code", userCode));
                                            Toast.makeText(GitActivity.this,
                                                    R.string.git_signin_code_copied,
                                                    Toast.LENGTH_SHORT).show();
                                        }
                                    };
                                    codeView.setOnClickListener(copy);
                                    copyCode.setOnClickListener(copy);
                                    copyCode.setEnabled(true);
                                    codeView.setTextSize(36);
                                    codeView.setTypeface(Typeface.MONOSPACE,
                                            Typeface.BOLD);
                                    codeView.setLetterSpacing(0.15f);
                                    codeView.setTextColor(
                                            getColor(R.color.aixfy_primary));
                                    waiting.setText(R.string.git_signin_waiting);
                                    Button open = dialog.getButton(
                                            AlertDialog.BUTTON_POSITIVE);
                                    if (open != null) {
                                        open.setEnabled(true);
                                    }
                                });
                            }
                        } else if (line.startsWith("TOKEN ")) {
                            // Captured only — never shown or logged.
                            token = line.substring(6).trim();
                        }
                    }
                }
                exit = proc.waitFor();
                errThread.join(2000);
            } catch (Exception e) {
                synchronized (errors) {
                    errors.append(e.getMessage());
                }
            }
            final String finalToken = token;
            final int finalExit = exit;
            final String errorText;
            synchronized (errors) {
                errorText = errors.toString().trim();
            }
            runOnUiThread(() -> {
                if (cancelled[0] || isFinishing() || isDestroyed()) {
                    return;
                }
                dialog.dismiss();
                setBusy(false);
                if (finalExit == 0 && finalToken != null && !finalToken.isEmpty()) {
                    verifyAndConnect(finalToken);
                } else {
                    outputView.setText(errorText.isEmpty()
                            ? getString(R.string.git_connect_failed) : errorText);
                    Toast.makeText(this, R.string.git_connect_failed,
                            Toast.LENGTH_LONG).show();
                }
            });
        }, "aixfy-git-login").start();
    }

    /** Token entry (fallback), verified against GitHub before it is saved. */
    private void askTokenConnect() {
        EditText input = new EditText(this);
        input.setHint(R.string.git_token_hint);
        input.setInputType(InputType.TYPE_CLASS_TEXT
                | InputType.TYPE_TEXT_VARIATION_PASSWORD);
        int pad = dp(16);
        input.setPadding(pad, pad, pad, pad);
        new AlertDialog.Builder(this)
                .setTitle(R.string.git_connect_title)
                .setMessage(R.string.git_connect_help)
                .setView(input)
                .setPositiveButton(R.string.git_connect, (d, which) -> {
                    String token = input.getText().toString().trim();
                    if (!token.isEmpty()) {
                        verifyAndConnect(token);
                    }
                })
                .setNegativeButton(R.string.cancel, null)
                .show();
    }

    private void verifyAndConnect(final String token) {
        setBusy(true);
        outputView.setText(R.string.git_loading);
        java.util.Map<String, String> env = new java.util.HashMap<>();
        env.put("AIXFY_GIT_TOKEN", token);
        CliBridge.runCli(this, new String[]{"git", "whoami"}, projectDir, env,
                new CliBridge.CliListener() {
                    private final StringBuilder out = new StringBuilder();

                    @Override public void onOutput(String line) {
                        out.append(line).append('\n');
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            setBusy(false);
                            String user = null;
                            String name = null;
                            for (String line : out.toString().split("\n")) {
                                if (line.startsWith("USER ")) {
                                    String rest = line.substring(5).trim();
                                    int sp = rest.indexOf(' ');
                                    user = sp > 0 ? rest.substring(0, sp) : rest;
                                    name = sp > 0 ? rest.substring(sp + 1).trim() : null;
                                }
                            }
                            if (code == 0 && user != null && !user.isEmpty()) {
                                if (GitHubAccount.connect(GitActivity.this,
                                        user, name, null, token)) {
                                    updateAccountLine();
                                    Toast.makeText(GitActivity.this,
                                            getString(R.string.git_connected_as, "@" + user),
                                            Toast.LENGTH_SHORT).show();
                                    refresh();
                                } else {
                                    outputView.setText(R.string.git_connect_failed);
                                }
                            } else {
                                outputView.setText(out.toString().trim());
                                Toast.makeText(GitActivity.this,
                                        R.string.git_connect_failed,
                                        Toast.LENGTH_LONG).show();
                            }
                        });
                    }
                });
    }

    private void showMyRepos() {
        GitBridge.showRepoPicker(this, projectDir, this::cloneUrl);
    }

    // ------------------------------------------------------------------
    // Refresh / actions
    // ------------------------------------------------------------------

    private void refresh() {
        updateAccountLine();
        // Every refresh supersedes the previous one: a slow
        // status/log answer from an older refresh must never
        // overwrite a newer screen state.
        final int generation = ++refreshGeneration;
        if (accountMode) {
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            branchView.setText(R.string.git_not_repo);
            remoteView.setText("");
            publishBox.setVisibility(View.VISIBLE);
            stagedBox.removeAllViews();
            changesBox.removeAllViews();
            stagedTitle.setText(R.string.git_staged_title);
            changesTitle.setText(R.string.git_changes_title);
            logBox.removeAllViews();
            stagedCount = 0;
            changesCount = 0;
            statusLoaded = false;
            hasCommits = false;
            commitsKnown = true;
            updateCommitHint();
            return;
        }
        runGitCapture(new String[]{"git", "status"}, (lines, code) -> {
            if (generation != refreshGeneration) {
                return;
            }
            stagedBox.removeAllViews();
            changesBox.removeAllViews();
            if (code != 0) {
                // A failed status is an error state with Retry,
                // never "Working tree clean".
                statusLoaded = false;
                stagedTitle.setText(R.string.git_staged_title);
                changesTitle.setText(R.string.git_changes_title);
                TextView error = text(getString(R.string.git_status_failed),
                        14, false);
                error.setTextColor(getColor(R.color.aixfy_error));
                changesBox.addView(error);
                changesBox.addView(sectionAction(R.string.git_retry,
                        v -> refresh()));
                StringBuilder out = new StringBuilder();
                for (String line : lines) {
                    out.append(line).append('\n');
                }
                outputView.setText(out.toString().trim());
                return;
            }
            int staged = 0;
            int changes = 0;
            boolean clean = false;
            for (String line : lines) {
                if (line.startsWith("BRANCH ")) {
                    branchView.setText(getString(R.string.git_branch,
                            line.substring(7).trim()) + "  \u25be");
                } else if (line.startsWith("REMOTE ")) {
                    remoteView.setText(getString(R.string.git_remote_connected,
                            line.substring(7).trim()));
                    publishBox.setVisibility(View.GONE);
                } else if (line.equals("NOREMOTE")) {
                    remoteView.setText("");
                    publishBox.setVisibility(View.VISIBLE);
                } else if (line.startsWith("FILE ") && line.length() > 8) {
                    char stagedCode = line.charAt(5);
                    char work = line.charAt(6);
                    String path = line.substring(8);
                    if (stagedCode != '.' && stagedCode != '?') {
                        stagedBox.addView(fileRow(stagedCode, path, true));
                        staged++;
                    }
                    if (work != '.') {
                        changesBox.addView(fileRow(work, path, false));
                        changes++;
                    }
                } else if (line.equals("CLEAN")) {
                    clean = true;
                }
            }
            stagedCount = staged;
            changesCount = changes;
            statusLoaded = true;
            stagedTitle.setText(getString(R.string.git_staged_title)
                    + (staged > 0 ? "  " + staged : ""));
            changesTitle.setText(getString(R.string.git_changes_title)
                    + (changes > 0 ? "  " + changes : ""));
            if (staged > 0) {
                stagedBox.addView(sectionAction(R.string.git_unstage_all,
                        v -> runGit(new String[]{"git", "unstage"}, true)));
            }
            if (changes > 0) {
                changesBox.addView(sectionAction(R.string.git_stage_all,
                        v -> runGit(new String[]{"git", "add"}, true)));
            }
            if (clean || (staged == 0 && changes == 0)) {
                changesBox.addView(text(getString(R.string.git_clean), 14, false));
            }
            updateCommitHint();
            applyBusyToRows();
        });
        runGitCapture(new String[]{"git", "log"}, (lines, code) -> {
            if (generation != refreshGeneration) {
                return;
            }
            logBox.removeAllViews();
            if (code != 0) {
                commitsKnown = false;
                TextView error = text(getString(R.string.git_status_failed),
                        14, false);
                error.setTextColor(getColor(R.color.aixfy_error));
                logBox.addView(error);
                logBox.addView(sectionAction(R.string.git_retry,
                        v -> refresh()));
                return;
            }
            boolean any = false;
            for (String line : lines) {
                if (line.startsWith("COMMIT ")) {
                    any = true;
                    TextView row = text(line.substring(7), 13, false);
                    row.setTypeface(Typeface.MONOSPACE);
                    row.setPadding(0, dp(3), 0, dp(3));
                    logBox.addView(row);
                } else if (line.equals("NOCOMMITS")) {
                    logBox.addView(text(getString(R.string.git_no_commits), 14, false));
                }
            }
            hasCommits = any;
            commitsKnown = true;
        });
    }

    /** Commit hint says when a commit would take every change. */
    private void updateCommitHint() {
        if (commitInput == null) {
            return;
        }
        commitInput.setHint(statusLoaded && stagedCount == 0 && changesCount > 0
                ? R.string.git_commit_all_hint
                : R.string.git_commit_hint);
    }

    /** Row actions follow the busy state, like the buttons do. */
    private void applyBusyToRows() {
        if (stagedBox == null || changesBox == null) {
            return;
        }
        setEnabledRecursive(stagedBox, !busy);
        setEnabledRecursive(changesBox, !busy);
        float alpha = busy ? 0.45f : 1f;
        stagedBox.setAlpha(alpha);
        changesBox.setAlpha(alpha);
    }

    private static void setEnabledRecursive(View view, boolean enabled) {
        if (view == null) {
            return;
        }
        view.setEnabled(enabled);
        if (view instanceof ViewGroup) {
            ViewGroup group = (ViewGroup) view;
            for (int i = 0; i < group.getChildCount(); i++) {
                setEnabledRecursive(group.getChildAt(i), enabled);
            }
        }
    }

    private TextView sectionAction(int textRes, View.OnClickListener onClick) {
        TextView action = text(getString(textRes), 13, true);
        action.setTextColor(getColor(R.color.aixfy_primary));
        action.setPadding(0, dp(6), 0, dp(6));
        action.setOnClickListener(v -> {
            if (busy && !getString(R.string.git_retry).equals(
                    action.getText().toString())) {
                Toast.makeText(this, R.string.git_running,
                        Toast.LENGTH_SHORT).show();
                return;
            }
            onClick.onClick(v);
        });
        return action;
    }

    private View fileRow(char code, final String path, final boolean staged) {
        LinearLayout row = row();
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(8), dp(7), dp(8), dp(7));
        row.setBackgroundResource(R.drawable.bg_card);
        LinearLayout.LayoutParams rowParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        rowParams.bottomMargin = dp(6);
        row.setLayoutParams(rowParams);
        TextView badge = text(String.valueOf(code), 13, true);
        badge.setTextColor(getColor(code == 'D' ? R.color.aixfy_error
                : code == '?' ? R.color.aixfy_on_surface_variant
                : staged ? R.color.aixfy_success
                : R.color.aixfy_primary));
        badge.setPadding(0, 0, dp(10), 0);
        row.addView(badge);
        TextView name = text(path, 14, false);
        name.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        row.addView(name);
        TextView action = text(getString(staged
                ? R.string.git_unstage : R.string.git_stage), 13, true);
        action.setTextColor(getColor(R.color.aixfy_primary));
        action.setPadding(dp(8), dp(4), dp(4), dp(4));
        action.setOnClickListener(v -> {
            if (busy) {
                Toast.makeText(this, R.string.git_running,
                        Toast.LENGTH_SHORT).show();
                return;
            }
            runGit(staged
                    ? new String[]{"git", "unstage", path}
                    : new String[]{"git", "add", path}, true);
        });
        row.addView(action);
        if (!staged) {
            TextView discard = text(getString(R.string.git_discard), 13, true);
            discard.setTextColor(getColor(R.color.aixfy_error));
            discard.setPadding(dp(8), dp(4), dp(4), dp(4));
            discard.setOnClickListener(v -> {
                if (busy) {
                    Toast.makeText(this, R.string.git_running,
                            Toast.LENGTH_SHORT).show();
                    return;
                }
                new AlertDialog.Builder(this)
                    .setMessage(getString(R.string.git_discard_confirm, path))
                    .setPositiveButton(R.string.git_discard,
                            (d, which) -> runGit(
                                    new String[]{"git", "discard", path}, true))
                    .setNegativeButton(R.string.cancel, null)
                    .show();
            });
            row.addView(discard);
        }
        row.setOnClickListener(v -> {
            if (!busy) {
                showDiff(path);
            }
        });
        return row;
    }

    /**
     * The diff, VS Code style: added lines green, removed red,
     * old/new line numbers in a muted gutter, hunk headers
     * muted. The CLI sends the structured protocol (see
     * git_diff.go); this only paints it.
     */
    private void showDiff(final String path) {
        runGitCapture(new String[]{"git", "diff", path}, lines -> {
            SpannableStringBuilder sb = new SpannableStringBuilder();
            boolean any = false;
            for (String line : lines) {
                if (line.startsWith("DIFFFILE") || line.equals("NODIFF")) {
                    continue;
                }
                any = true;
                int start = sb.length();
                if (line.equals("BINARY")) {
                    sb.append(getString(R.string.git_binary_diff));
                } else if (line.startsWith("@@")) {
                    sb.append(line);
                    sb.setSpan(new ForegroundColorSpan(
                                    getColor(R.color.aixfy_on_surface_variant)),
                            start, sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                } else if (line.startsWith("...")) {
                    sb.append(line);
                    sb.setSpan(new ForegroundColorSpan(
                                    getColor(R.color.aixfy_on_surface_variant)),
                            start, sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                } else if (line.length() > 2
                        && (line.charAt(0) == '+' || line.charAt(0) == '-'
                        || line.charAt(0) == ' ')) {
                    char kind = line.charAt(0);
                    String[] parts = line.substring(2).split(" ", kind == ' ' ? 3 : 2);
                    String gutter;
                    String text;
                    if (kind == ' ' && parts.length >= 2) {
                        gutter = String.format(java.util.Locale.ROOT,
                                "%4s %4s  ", parts[0], parts[1]);
                        text = parts.length == 3 ? parts[2] : "";
                    } else if (kind != ' ' && parts.length >= 1) {
                        gutter = kind == '+'
                                ? String.format(java.util.Locale.ROOT,
                                        "%4s %4s+ ", "", parts[0])
                                : String.format(java.util.Locale.ROOT,
                                        "%4s %4s- ", parts[0], "");
                        text = parts.length == 2 ? parts[1] : "";
                    } else {
                        gutter = "";
                        text = line;
                    }
                    sb.append(gutter);
                    sb.setSpan(new ForegroundColorSpan(
                                    getColor(R.color.aixfy_on_surface_variant)),
                            start, start + gutter.length(),
                            Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                    sb.append(text);
                    if (kind == '+' || kind == '-') {
                        sb.setSpan(new BackgroundColorSpan(getColor(kind == '+'
                                        ? R.color.aixfy_success_container
                                        : R.color.aixfy_error_container)),
                                start, sb.length(),
                                Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                } else {
                    sb.append(line);
                }
                sb.append('\n');
            }
            TextView view = new TextView(this);
            view.setText(any ? sb : getString(R.string.git_no_diff));
            view.setTextSize(12);
            view.setTypeface(Typeface.MONOSPACE);
            view.setTextColor(getColor(R.color.aixfy_on_surface));
            view.setTextIsSelectable(true);
            int pad = dp(12);
            view.setPadding(pad, pad, pad, pad);
            HorizontalScrollView hScroll = new HorizontalScrollView(this);
            hScroll.addView(view);
            ScrollView scroll = new ScrollView(this);
            scroll.addView(hScroll);
            new AlertDialog.Builder(this)
                    .setTitle(path)
                    .setView(scroll)
                    .setPositiveButton(android.R.string.ok, null)
                    .show();
        });
    }

    private void showBranches() {
        if (accountMode || busy || !GitBridge.isRepo(projectDir)) {
            return;
        }
        runGitCapture(new String[]{"git", "branch"}, lines -> {
            List<String> names = new ArrayList<>();
            for (String line : lines) {
                if (line.startsWith("BRANCHLINE ")) {
                    names.add(line.substring(11).trim());
                }
            }
            if (names.isEmpty()) {
                return;
            }
            new AlertDialog.Builder(this)
                    .setTitle(R.string.git_branches)
                    .setItems(names.toArray(new CharSequence[0]), (d, which) -> {
                        String name = names.get(which).replace("* ", "").trim();
                        runGit(new String[]{"git", "checkout", name}, true);
                    })
                    .show();
        });
    }

    private void askNewBranch() {
        Dialogs.showTextInput(this, R.string.git_branch_new, R.string.git_branch_hint,
                null,
                text -> GitBridge.isValidBranchName(text)
                        ? null : getString(R.string.git_branch_invalid),
                name -> runGit(new String[]{"git", "branch-create", name.trim()}, true));
    }

    private void doCommit() {
        if (accountMode) {
            return;
        }
        if (statusLoaded && stagedCount == 0 && changesCount == 0) {
            Toast.makeText(this, R.string.git_clean,
                    Toast.LENGTH_SHORT).show();
            return;
        }
        String message = commitInput.getText().toString().trim();
        if (message.isEmpty()) {
            commitInput.setError(getString(R.string.git_commit_empty));
            commitInput.requestFocus();
            return;
        }
        commitInput.setError(null);
        runGit(new String[]{"git", "commit", "-m", message}, true,
                () -> commitInput.setText(""));
    }

    /** Publish to GitHub: new repository, or connect an existing one. */
    private void publishMenu() {
        if (accountMode) {
            return;
        }
        if (!GitHubAccount.isConnected(this)) {
            askConnect();
            return;
        }
        new AlertDialog.Builder(this)
                .setTitle(R.string.git_publish)
                .setItems(new CharSequence[]{
                        getString(R.string.git_publish_new),
                        getString(R.string.git_publish_existing)}, (d, which) -> {
                    if (which == 0) {
                        askPublishName();
                    } else {
                        connectExistingMenu();
                    }
                })
                .show();
    }

    private void askPublishName() {
        if (!commitsKnown) {
            refresh();
            Toast.makeText(this, R.string.git_loading,
                    Toast.LENGTH_SHORT).show();
            return;
        }
        if (!hasCommits) {
            // Nothing to push yet: publishing an empty history
            // would only fail at the push step.
            new AlertDialog.Builder(this)
                    .setTitle(R.string.git_publish_no_commit_title)
                    .setMessage(R.string.git_publish_no_commit)
                    .setPositiveButton(R.string.git_commit, (d, which) -> {
                        commitInput.requestFocus();
                    })
                    .setNegativeButton(R.string.cancel, null)
                    .show();
            return;
        }
        Dialogs.showTextInput(this, R.string.git_publish_new,
                R.string.git_repo_name_hint, projectDir.getName(),
                text -> GitBridge.isValidRepoName(text)
                        ? null : getString(R.string.git_repo_name_invalid),
                name -> new AlertDialog.Builder(this)
                        .setTitle(name)
                        .setItems(new CharSequence[]{
                                getString(R.string.git_repo_private),
                                getString(R.string.git_repo_public)}, (d, which) -> {
                            if (!GitBridge.isRepo(projectDir)) {
                                runGit(new String[]{"git", "init"}, false,
                                        () -> publish(name, which == 0));
                            } else {
                                publish(name, which == 0);
                            }
                        })
                        .show());
    }

    private void publish(String name, boolean priv) {
        runGit(new String[]{"git", "publish", "--name", name,
                "--private=" + priv}, true);
    }

    private void connectExistingMenu() {
        new AlertDialog.Builder(this)
                .setTitle(R.string.git_publish_existing)
                .setItems(new CharSequence[]{
                        getString(R.string.git_my_repos),
                        getString(R.string.git_connect_existing_url)}, (d, which) -> {
                    if (which == 0) {
                        showMyReposForConnect();
                    } else {
                        Dialogs.showTextInput(this,
                                R.string.git_connect_existing_url,
                                R.string.git_clone_hint, null,
                                text -> GitBridge.hasEmbeddedCredentials(text)
                                        ? getString(R.string.git_url_credentials)
                                        : GitBridge.isCloneInput(text)
                                        ? null
                                        : getString(R.string.git_clone_invalid),
                                this::connectRemote);
                    }
                })
                .show();
    }

    private void showMyReposForConnect() {
        GitBridge.showRepoPicker(this, projectDir, this::connectRemote);
    }

    private void connectRemote(String url) {
        if (accountMode) {
            return;
        }
        // Save the normalised https URL, never the shorthand or
        // SSH form as typed, and never a credential URL.
        String normalized = GitBridge.normalizeRemoteUrl(url);
        if (normalized == null) {
            Toast.makeText(this, GitBridge.hasEmbeddedCredentials(url)
                    ? R.string.git_url_credentials
                    : R.string.git_clone_invalid, Toast.LENGTH_LONG).show();
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            runGit(new String[]{"git", "init"}, false,
                    () -> runGit(new String[]{"git", "remote", normalized}, true));
        } else {
            runGit(new String[]{"git", "remote", normalized}, true);
        }
    }

    private void cloneMenu() {
        if (GitHubAccount.isConnected(this)) {
            new AlertDialog.Builder(this)
                    .setTitle(R.string.git_clone)
                    .setItems(new CharSequence[]{
                            getString(R.string.git_my_repos),
                            getString(R.string.git_clone_url)}, (d, which) -> {
                        if (which == 0) {
                            showMyRepos();
                        } else {
                            askCloneUrl();
                        }
                    })
                    .show();
        } else {
            askCloneUrl();
        }
    }

    private void askCloneUrl() {
        Dialogs.showTextInput(this, R.string.git_clone_title, R.string.git_clone_hint,
                null,
                text -> GitBridge.hasEmbeddedCredentials(text)
                        ? getString(R.string.git_url_credentials)
                        : GitBridge.isCloneInput(text)
                        ? null : getString(R.string.git_clone_invalid),
                this::cloneUrl);
    }

    private void cloneUrl(String url) {
        if (GitBridge.hasEmbeddedCredentials(url)) {
            Toast.makeText(this, R.string.git_url_credentials,
                    Toast.LENGTH_LONG).show();
            return;
        }
        String name = GitBridge.deriveCloneName(url);
        // Account mode: projectDir IS the projects folder, so the
        // clone goes inside it. Project mode: beside the project,
        // in the same projects folder.
        File parent = accountMode ? projectDir : projectDir.getParentFile();
        if (name == null || parent == null) {
            Toast.makeText(this, R.string.git_clone_invalid, Toast.LENGTH_LONG).show();
            return;
        }
        File target = new File(parent, name);
        if (target.exists()) {
            Toast.makeText(this, R.string.git_clone_exists, Toast.LENGTH_LONG).show();
            return;
        }
        runGit(new String[]{"git", "clone", url, target.getAbsolutePath()}, false);
    }

    // ------------------------------------------------------------------
    // CLI plumbing
    // ------------------------------------------------------------------

    private interface LinesCallback {
        void onLines(List<String> lines);
    }

    private interface ResultCallback {
        void onResult(List<String> lines, int code);
    }

    private void runGitCapture(String[] args, LinesCallback callback) {
        runGitCapture(args, (lines, code) -> callback.onLines(lines));
    }

    private void runGitCapture(String[] args, ResultCallback callback) {
        CliBridge.runCli(this, args, projectDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final List<String> lines = new ArrayList<>();

                    @Override public void onOutput(String line) {
                        lines.add(line);
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            callback.onResult(lines, code);
                        });
                    }
                });
    }

    private void runGit(String[] args, boolean refreshAfter) {
        runGit(args, refreshAfter, null);
    }

    private void runGit(String[] args, boolean refreshAfter, Runnable onSuccess) {
        if (accountMode && args.length > 1
                && ("init".equals(args[1]) || "commit".equals(args[1])
                || "publish".equals(args[1]) || "remote".equals(args[1])
                || "push".equals(args[1]) || "pull".equals(args[1]))) {
            return;
        }
        if (busy) {
            Toast.makeText(this, R.string.git_running, Toast.LENGTH_SHORT).show();
            return;
        }
        setBusy(true);
        outputView.setText(R.string.git_loading);
        CliBridge.runCli(this, args, projectDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final StringBuilder out = new StringBuilder();

                    @Override public void onOutput(String line) {
                        out.append(line).append('\n');
                        final String snapshot = out.toString();
                        runOnUiThread(() -> {
                            if (!isFinishing() && !isDestroyed()) {
                                outputView.setText(snapshot);
                            }
                        });
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            setBusy(false);
                            if (code != 0) {
                                GitBridge.showGitError(GitActivity.this,
                                        out.toString());
                            } else if (onSuccess != null) {
                                onSuccess.run();
                            }
                            if (refreshAfter) {
                                refresh();
                            }
                        });
                    }
                });
    }

    private void setBusy(boolean value) {
        busy = value;
        for (Button button : buttons) {
            button.setEnabled(!value);
        }
        applyBusyToRows();
    }

    // ------------------------------------------------------------------
    // Small view helpers
    // ------------------------------------------------------------------

    private LinearLayout row() {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        return row;
    }

    private TextView text(String value, int sp, boolean bold) {
        TextView view = new TextView(this);
        view.setText(value);
        view.setTextSize(sp);
        view.setTextColor(getColor(R.color.aixfy_on_surface));
        if (bold) {
            view.setTypeface(null, Typeface.BOLD);
        }
        return view;
    }

    private TextView sectionTitle(int res) {
        TextView view = text(getString(res), 16, true);
        view.setPadding(0, dp(14), 0, dp(4));
        return view;
    }

    private void addButton(LinearLayout row, int textRes, View.OnClickListener onClick) {
        Button button = new Button(this);
        button.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        button.setText(textRes);
        button.setAllCaps(false);
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        button.setOnClickListener(onClick);
        buttons.add(button);
        row.addView(button);
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }
}
