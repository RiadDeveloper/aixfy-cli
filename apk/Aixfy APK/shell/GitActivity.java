package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.net.Uri;
import android.graphics.Typeface;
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

    private File projectDir;
    private String themeAtCreate;
    private TextView accountView;
    private TextView branchView;
    private LinearLayout filesBox;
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

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundColor(getColor(R.color.aixfy_surface));
        int pad = dp(16);
        root.setPadding(pad, pad, pad, pad);

        TextView title = text(getString(R.string.git_title, projectDir.getName()), 20, true);
        root.addView(title);

        accountView = text("", 14, false);
        accountView.setTextColor(getColor(R.color.aixfy_primary));
        accountView.setPadding(0, dp(6), 0, dp(2));
        accountView.setOnClickListener(v -> accountTapped());
        root.addView(accountView);

        branchView = text("", 14, false);
        branchView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        branchView.setOnClickListener(v -> showBranches());
        root.addView(branchView);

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

        LinearLayout row1 = row();
        addButton(row1, R.string.git_commit, v -> doCommit());
        addButton(row1, R.string.git_push, v -> runGit(new String[]{"git", "push"}, true));
        addButton(row1, R.string.git_pull, v -> runGit(new String[]{"git", "pull"}, true));
        root.addView(row1);

        LinearLayout row2 = row();
        addButton(row2, R.string.git_refresh, v -> refresh());
        addButton(row2, R.string.git_clone, v -> cloneMenu());
        addButton(row2, R.string.git_init, v -> runGit(new String[]{"git", "init"}, true));
        addButton(row2, R.string.git_branch_new, v -> askNewBranch());
        root.addView(row2);

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = new LinearLayout(this);
        body.setOrientation(LinearLayout.VERTICAL);

        body.addView(sectionTitle(R.string.git_status_title));
        filesBox = new LinearLayout(this);
        filesBox.setOrientation(LinearLayout.VERTICAL);
        body.addView(filesBox);

        body.addView(sectionTitle(R.string.git_log_title));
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
        refresh();
    }

    @Override
    protected void onResume() {
        super.onResume();
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
        updateAccountLine();
    }

    // ------------------------------------------------------------------
    // Account
    // ------------------------------------------------------------------

    private void updateAccountLine() {
        if (GitHubAccount.isConnected(this)) {
            accountView.setText(getString(R.string.git_connected_as,
                    GitHubAccount.displayName(this)));
        } else {
            accountView.setText(R.string.git_connect);
        }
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
        runGitCapture(new String[]{"git", "repos"}, lines -> {
            List<String> names = new ArrayList<>();
            List<String> urls = new ArrayList<>();
            for (String line : lines) {
                if (line.startsWith("REPO ")) {
                    String[] parts = line.split(" ");
                    if (parts.length >= 3) {
                        names.add(parts[1] + ("private".equals(parts[3]) ? "  (private)" : ""));
                        urls.add(parts[2]);
                    }
                }
            }
            if (names.isEmpty()) {
                Toast.makeText(this, R.string.git_no_repos, Toast.LENGTH_LONG).show();
                return;
            }
            new AlertDialog.Builder(this)
                    .setTitle(R.string.git_my_repos)
                    .setItems(names.toArray(new CharSequence[0]),
                            (d, which) -> cloneUrl(urls.get(which)))
                    .show();
        });
    }

    // ------------------------------------------------------------------
    // Refresh / actions
    // ------------------------------------------------------------------

    private void refresh() {
        updateAccountLine();
        if (!GitBridge.isRepo(projectDir)) {
            branchView.setText(R.string.git_not_repo);
            filesBox.removeAllViews();
            logBox.removeAllViews();
            return;
        }
        runGitCapture(new String[]{"git", "status"}, lines -> {
            filesBox.removeAllViews();
            boolean clean = false;
            for (String line : lines) {
                if (line.startsWith("BRANCH ")) {
                    branchView.setText(getString(R.string.git_branch,
                            line.substring(7).trim()) + "  ▾");
                } else if (line.startsWith("FILE ")) {
                    String rest = line.substring(5);
                    char code = rest.length() > 0 ? rest.charAt(0) : '?';
                    String path = rest.length() > 2 ? rest.substring(2) : rest;
                    filesBox.addView(fileRow(code, path));
                } else if (line.equals("CLEAN")) {
                    clean = true;
                }
            }
            if (clean || filesBox.getChildCount() == 0) {
                filesBox.addView(text(getString(R.string.git_clean), 14, false));
            }
        });
        runGitCapture(new String[]{"git", "log"}, lines -> {
            logBox.removeAllViews();
            for (String line : lines) {
                if (line.startsWith("COMMIT ")) {
                    TextView row = text(line.substring(7), 13, false);
                    row.setTypeface(Typeface.MONOSPACE);
                    row.setPadding(0, dp(3), 0, dp(3));
                    logBox.addView(row);
                } else if (line.equals("NOCOMMITS")) {
                    logBox.addView(text(getString(R.string.git_no_commits), 14, false));
                }
            }
        });
    }

    private View fileRow(char code, final String path) {
        LinearLayout row = row();
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(0, dp(6), 0, dp(6));
        TextView badge = text(String.valueOf(code), 13, true);
        badge.setTextColor(getColor(code == 'D' ? R.color.aixfy_error
                : code == '?' ? R.color.aixfy_on_surface_variant
                : R.color.aixfy_success));
        badge.setPadding(0, 0, dp(10), 0);
        row.addView(badge);
        TextView name = text(path, 14, false);
        name.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        row.addView(name);
        row.setOnClickListener(v -> showDiff(path));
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
        if (!GitBridge.isRepo(projectDir)) {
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
                text -> text.isEmpty() || text.contains(" ")
                        ? getString(R.string.git_branch_invalid) : null,
                name -> runGit(new String[]{"git", "branch-create", name}, true));
    }

    private void doCommit() {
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
                text -> text.contains("://") || text.startsWith("git@")
                        ? null : getString(R.string.git_clone_invalid),
                this::cloneUrl);
    }

    private void cloneUrl(String url) {
        String name = GitBridge.deriveCloneName(url);
        File parent = projectDir.getParentFile();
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

    private void runGitCapture(String[] args, LinesCallback callback) {
        CliBridge.runCli(this, args, projectDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final List<String> lines = new ArrayList<>();

                    @Override public void onOutput(String line) {
                        lines.add(line);
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> callback.onLines(lines));
                    }
                });
    }

    private void runGit(String[] args, boolean refreshAfter) {
        runGit(args, refreshAfter, null);
    }

    private void runGit(String[] args, boolean refreshAfter, Runnable onSuccess) {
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
                        runOnUiThread(() -> outputView.setText(snapshot));
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            setBusy(false);
                            if (code != 0) {
                                Toast.makeText(GitActivity.this,
                                        R.string.git_failed_short,
                                        Toast.LENGTH_LONG).show();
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
