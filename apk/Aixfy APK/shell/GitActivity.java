package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.util.List;

/**
 * Basic git view for one project: changed files, recent commits,
 * commit / push / pull / clone / init. Driven by the {@code git}
 * binary in the Termux environment through {@link GitBridge}.
 *
 * <p>Rules the view follows, none of them optional:
 * <ul>
 *   <li>git missing or the project not a repo is a clear message,
 *       never a crash — Init and Clone stay available then;</li>
 *   <li>no credentials are ever stored: push/pull run with
 *       {@code GIT_TERMINAL_PROMPT=0} (see GitBridge), and an auth
 *       failure shows the token-in-URL guidance instead of a raw
 *       git error;</li>
 *   <li>no diff viewer, no conflict resolution — a later round.</li>
 * </ul>
 */
public class GitActivity extends Activity {

    public static final String EXTRA_PROJECT_DIR = "com.riaddeveloper.aixfy.PROJECT_DIR";

    private File projectDir;
    private String themeAtCreate;
    private TextView headerView;
    private TextView statusView;
    private TextView logView;
    private TextView outputView;
    private Button refreshButton;
    private Button commitButton;
    private Button pushButton;
    private Button pullButton;
    private Button cloneButton;
    private Button initButton;
    /** True while a git command is running (buttons stay disabled). */
    private volatile boolean busy;

    /** Opens the Git view for {@code projectDir}. */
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
        root.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));
        int pad = dp(16);
        root.setPadding(pad, pad, pad, pad);

        TextView title = new TextView(this);
        title.setText(getString(R.string.git_title, projectDir.getName()));
        title.setTextSize(20);
        root.addView(title);

        headerView = new TextView(this);
        headerView.setPadding(0, dp(8), 0, dp(4));
        root.addView(headerView);

        // Action rows: Refresh / Commit / Push / Pull, then Clone / Init.
        LinearLayout row1 = new LinearLayout(this);
        row1.setOrientation(LinearLayout.HORIZONTAL);
        refreshButton = addButton(row1, R.string.git_refresh, v -> refresh());
        commitButton = addButton(row1, R.string.git_commit, v -> askCommitMessage());
        pushButton = addButton(row1, R.string.git_push, v -> runPushPull(true));
        pullButton = addButton(row1, R.string.git_pull, v -> runPushPull(false));
        root.addView(row1);

        LinearLayout row2 = new LinearLayout(this);
        row2.setOrientation(LinearLayout.HORIZONTAL);
        cloneButton = addButton(row2, R.string.git_clone, v -> askCloneUrl());
        initButton = addButton(row2, R.string.git_init, v -> runInit());
        root.addView(row2);

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = new LinearLayout(this);
        body.setOrientation(LinearLayout.VERTICAL);

        TextView statusTitle = new TextView(this);
        statusTitle.setText(R.string.git_status_title);
        statusTitle.setTextSize(16);
        statusTitle.setPadding(0, dp(12), 0, dp(4));
        body.addView(statusTitle);
        statusView = new TextView(this);
        body.addView(statusView);

        TextView logTitle = new TextView(this);
        logTitle.setText(R.string.git_log_title);
        logTitle.setTextSize(16);
        logTitle.setPadding(0, dp(12), 0, dp(4));
        body.addView(logTitle);
        logView = new TextView(this);
        body.addView(logView);

        outputView = new TextView(this);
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
    }

    // ------------------------------------------------------------------
    // Refresh — status + log
    // ------------------------------------------------------------------

    /** Re-reads the repo state and redraws the view. */
    private void refresh() {
        if (!GitBridge.isGitAvailable(this)) {
            setHeader(getString(R.string.git_no_git));
            setStatus("");
            setLog("");
            setOutput("");
            setRepoButtonsEnabled(false);
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            setHeader(getString(R.string.git_not_repo));
            setStatus("");
            setLog("");
            setOutput("");
            setRepoButtonsEnabled(false);
            initButton.setEnabled(true);
            return;
        }
        setRepoButtonsEnabled(true);
        setHeader("");
        setStatus(getString(R.string.git_loading));
        setLog("");
        setOutput("");
        runInBackground(() -> {
            GitBridge.GitResult branch =
                    GitBridge.runGitSync(this, new String[]{"branch", "--show-current"}, projectDir);
            GitBridge.GitResult status =
                    GitBridge.runGitSync(this, new String[]{"status", "--porcelain"}, projectDir);
            GitBridge.GitResult log = GitBridge.runGitSync(this,
                    new String[]{"log", "--oneline", "-" + GitBridge.LOG_LIMIT}, projectDir);
            final String branchName = branch.ok() ? branch.output.trim() : "";
            final List<GitBridge.GitFile> files = GitBridge.parseStatus(status.output);
            final List<GitBridge.GitCommit> commits = GitBridge.parseLog(log.output);
            runOnUiThread(() -> {
                setHeader(branchName.isEmpty()
                        ? ""
                        : getString(R.string.git_branch, branchName));
                if (files.isEmpty()) {
                    setStatus(getString(R.string.git_clean));
                } else {
                    StringBuilder sb = new StringBuilder();
                    for (GitBridge.GitFile file : files) {
                        if (sb.length() > 0) {
                            sb.append('\n');
                        }
                        sb.append(file.code).append(' ').append(file.path);
                    }
                    setStatus(sb.toString());
                }
                if (commits.isEmpty()) {
                    setLog(getString(R.string.git_no_commits));
                } else {
                    StringBuilder sb = new StringBuilder();
                    for (GitBridge.GitCommit commit : commits) {
                        if (sb.length() > 0) {
                            sb.append('\n');
                        }
                        sb.append(commit.hash).append(' ').append(commit.subject);
                    }
                    setLog(sb.toString());
                }
            });
        });
    }

    // ------------------------------------------------------------------
    // Actions
    // ------------------------------------------------------------------

    /** Asks for the commit message, then stages everything and commits. */
    private void askCommitMessage() {
        Dialogs.showTextInput(this, R.string.git_commit_title, R.string.git_commit_hint,
                null,
                text -> text.isEmpty() ? getString(R.string.git_commit_empty) : null,
                message -> runInBackground(() -> {
                    GitBridge.GitResult add = GitBridge.runGitSync(
                            this, new String[]{"add", "-A"}, projectDir);
                    if (!add.ok()) {
                        showResult(add);
                        return;
                    }
                    GitBridge.GitResult commit = GitBridge.runGitSync(
                            this, new String[]{"commit", "-m", message}, projectDir);
                    showResult(commit);
                    if (commit.ok()) {
                        runOnUiThread(this::refresh);
                    }
                }));
    }

    /** Push or pull; an auth failure shows the token guidance. */
    private void runPushPull(final boolean push) {
        runInBackground(() -> {
            GitBridge.GitResult result = GitBridge.runGitSync(
                    this, new String[]{push ? "push" : "pull"}, projectDir);
            if (!result.ok() && GitBridge.isAuthFailure(result.output)) {
                runOnUiThread(() -> new AlertDialog.Builder(GitActivity.this)
                        .setTitle(R.string.git_auth_title)
                        .setMessage(R.string.git_auth_help)
                        .setPositiveButton(android.R.string.ok, null)
                        .show());
                return;
            }
            showResult(result);
            if (result.ok()) {
                runOnUiThread(this::refresh);
            }
        });
    }

    /** Turns the project into a repo, then refreshes. */
    private void runInit() {
        runInBackground(() -> {
            GitBridge.GitResult result = GitBridge.runGitSync(
                    this, new String[]{"init"}, projectDir);
            showResult(result);
            if (result.ok()) {
                runOnUiThread(this::refresh);
            }
        });
    }

    /** Asks for the remote URL, then clones it next to this project. */
    private void askCloneUrl() {
        Dialogs.showTextInput(this, R.string.git_clone_title, R.string.git_clone_hint,
                null,
                text -> {
                    if (text.contains("://") || text.startsWith("git@")) {
                        return null;
                    }
                    return getString(R.string.git_clone_invalid);
                },
                url -> runInBackground(() -> {
                    String name = GitBridge.deriveCloneName(url);
                    if (name == null) {
                        showToastOnUi(getString(R.string.git_clone_invalid));
                        return;
                    }
                    File parent = projectDir.getParentFile();
                    if (parent == null) {
                        showToastOnUi(getString(R.string.git_clone_invalid));
                        return;
                    }
                    File target = new File(parent, name);
                    if (target.exists()) {
                        showToastOnUi(getString(R.string.git_clone_exists));
                        return;
                    }
                    GitBridge.GitResult result = GitBridge.runGitSync(
                            this, new String[]{"clone", url, target.getAbsolutePath()}, parent);
                    showResult(result);
                    if (result.ok()) {
                        showToastOnUi(getString(R.string.git_clone_done, name));
                        runOnUiThread(this::finish);
                    }
                }));
    }

    // ------------------------------------------------------------------
    // Helpers
    // ------------------------------------------------------------------

    /** Runs work on a background thread while the buttons stay disabled. */
    private void runInBackground(final Runnable work) {
        if (busy) {
            Toast.makeText(this, R.string.git_running, Toast.LENGTH_SHORT).show();
            return;
        }
        busy = true;
        setAllButtonsEnabled(false);
        new Thread(() -> {
            try {
                work.run();
            } finally {
                busy = false;
                runOnUiThread(() -> setAllButtonsEnabled(true));
            }
        }, "aixfy-git").start();
    }

    /** Shows a finished command's output (or its error) in the output area. */
    private void showResult(final GitBridge.GitResult result) {
        runOnUiThread(() -> {
            String text = result.output.trim();
            if (text.isEmpty()) {
                text = result.ok() ? getString(R.string.git_done)
                        : getString(R.string.git_failed, result.code);
            }
            setOutput(text);
            if (!result.ok()) {
                Toast.makeText(GitActivity.this,
                        getString(R.string.git_failed, result.code),
                        Toast.LENGTH_LONG).show();
            }
        });
    }

    private void showToastOnUi(final String message) {
        runOnUiThread(() -> Toast.makeText(GitActivity.this,
                message, Toast.LENGTH_LONG).show());
    }

    private void setHeader(String text) {
        headerView.setText(text);
    }

    private void setStatus(String text) {
        statusView.setText(text);
    }

    private void setLog(String text) {
        logView.setText(text);
    }

    private void setOutput(String text) {
        outputView.setText(text);
    }

    /** Repo actions (refresh/commit/push/pull) need a repo; clone works anywhere. */
    private void setRepoButtonsEnabled(boolean enabled) {
        refreshButton.setEnabled(enabled);
        commitButton.setEnabled(enabled);
        pushButton.setEnabled(enabled);
        pullButton.setEnabled(enabled);
        initButton.setEnabled(!enabled);
        cloneButton.setEnabled(true);
    }

    private void setAllButtonsEnabled(boolean enabled) {
        refreshButton.setEnabled(enabled);
        commitButton.setEnabled(enabled);
        pushButton.setEnabled(enabled);
        pullButton.setEnabled(enabled);
        cloneButton.setEnabled(enabled);
        initButton.setEnabled(enabled);
        if (enabled) {
            // Re-apply the repo/not-a-repo state after the run.
            boolean repo = GitBridge.isGitAvailable(GitActivity.this)
                    && GitBridge.isRepo(projectDir);
            refreshButton.setEnabled(repo);
            commitButton.setEnabled(repo);
            pushButton.setEnabled(repo);
            pullButton.setEnabled(repo);
            initButton.setEnabled(!repo);
        }
    }

    private Button addButton(LinearLayout row, int textRes, View.OnClickListener onClick) {
        Button button = new Button(this);
        button.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        button.setText(textRes);
        button.setAllCaps(false);
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        button.setOnClickListener(onClick);
        row.addView(button);
        return button;
    }

    private int dp(int value) {
        float density = getResources().getDisplayMetrics().density;
        return Math.round(value * density);
    }
}
