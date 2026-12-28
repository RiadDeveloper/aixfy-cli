package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.BitmapShader;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Shader;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Bundle;
import android.text.Editable;
import android.text.InputType;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.TextWatcher;
import android.text.style.ForegroundColorSpan;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;
import android.widget.PopupMenu;
import android.widget.ScrollView;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.EOFException;
import java.io.File;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.InterruptedIOException;
import java.io.OutputStream;
import java.net.ConnectException;
import java.net.HttpURLConnection;
import java.net.SocketException;
import java.net.SocketTimeoutException;
import java.net.URL;
import java.net.UnknownHostException;
import java.nio.charset.StandardCharsets;
import java.text.SimpleDateFormat;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * Source control for one project: the GitHub account card,
 * branch, changed files (tap for diff), commit, push, publish,
 * branches and My Repositories.
 *
 * <p>Git work runs through the CLI's built-in go-git
 * ({@code aixfy git ...}). Repository details the CLI does not
 * print (description, language, stars, forks, updated time) and
 * the account stats come from the GitHub API with the connected
 * account's token, sent only to api.github.com in the
 * Authorization header and never logged. The token itself lives
 * in {@link GitHubAccount} (Keystore-encrypted).</p>
 */
public class GitActivity extends Activity {

    public static final String EXTRA_PROJECT_DIR = "com.riaddeveloper.aixfy.PROJECT_DIR";
    public static final String EXTRA_ACCOUNT_MODE = "com.riaddeveloper.aixfy.ACCOUNT_MODE";

    // Stitch palette, drawn in code so this screen matches the
    // design in both themes.

    private enum Screen { MAIN, REPOS, DIFF, COMMIT, PUBLISH, BRANCHES }

    private File projectDir;
    /** Opened from Home: account + clone only. projectDir is the
     *  projects folder itself, so Init/Commit/Publish there would
     *  act on the whole projects root — they are hidden and
     *  refused, and clones land inside the projects folder. */
    private boolean accountMode;
    private Screen screen = Screen.MAIN;
    private String themeAtCreate;
    private boolean nightAtCreate;
    private int refreshGeneration;
    private boolean resumedOnce;
    private volatile boolean busy;
    private final List<Button> buttons = new ArrayList<>();

    // Status data (from `aixfy git status` / `git log`).
    private static final class ChangedFile {
        final String path;
        final char stagedCode;
        final char workCode;

        ChangedFile(String path, char stagedCode, char workCode) {
            this.path = path;
            this.stagedCode = stagedCode;
            this.workCode = workCode;
        }

        boolean staged() {
            return stagedCode != '.' && stagedCode != '?';
        }

        boolean unstaged() {
            return workCode != '.';
        }

        char badge() {
            char code = unstaged() ? workCode : stagedCode;
            return code == '?' ? 'U' : code;
        }
    }

    private final List<ChangedFile> changedFiles = new ArrayList<>();
    private final List<String> logLines = new ArrayList<>();
    private String branchName = "";
    private String remoteUrl = "";
    private boolean isRepo;
    private boolean statusLoaded;
    private boolean statusFailed;
    private boolean hasCommits;
    private boolean commitsKnown;
    private int stagedCount;
    private int changesCount;

    // Account data (from the GitHub API, real numbers only).
    private static final class RepoInfo {
        String name;
        String fullName;
        String owner;
        String description;
        String language;
        String cloneUrl;
        String updatedAt;
        int stars;
        int forks;
        boolean priv;
        boolean fork;
    }

    private final List<RepoInfo> repos = new ArrayList<>();
    private boolean reposLoaded;
    private boolean reposLoading;
    private String reposError;
    private String accountLogin;
    private String accountName;
    private String accountPlan;
    private Bitmap avatarBitmap;
    private int statRepos = -1;
    private int statStars = -1;
    private int statCommits = -1;
    private long accountFetchedAt;

    // Drafts kept while moving between screens.
    private String commitDraft = "";
    private String commitSummaryDraft;
    private String commitDescDraft = "";

    // Main screen views that refresh() updates in place.
    private AvatarView avatarView;
    private TextView accountNameView;
    private TextView accountSubView;
    private TextView connectedPill;
    private LinearLayout statsRow;
    private TextView statReposView;
    private TextView statStarsView;
    private TextView statCommitsView;
    private LinearLayout accountActions;
    private TextView branchNameView;
    private TextView repoNameView;
    private TextView repoStatusView;
    private TextView pushTargetView;
    private TextView remoteView;
    private LinearLayout publishCard;
    private TextView publishTitleView;
    private TextView publishHelpView;
    private Button initButton;
    private LinearLayout repoSection;
    private TextView changedCountView;
    private LinearLayout stageActionsRow;
    private LinearLayout changedBox;
    private EditText commitInput;
    private TextView outputView;

    // Repositories screen state.
    private boolean repoPickForConnect;
    private String repoFilter = "All";
    private String repoQuery = "";
    private LinearLayout repoListBox;
    private TextView repoTotalView;
    private LinearLayout repoChipsRow;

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
        nightAtCreate = AppSettings.isNight(this);
        String dir = getIntent().getStringExtra(EXTRA_PROJECT_DIR);
        projectDir = dir != null ? new File(dir) : getFilesDir();
        accountMode = getIntent().getBooleanExtra(EXTRA_ACCOUNT_MODE, false);
        showMain();
        refresh();
        if (accountMode) {
            fetchAccount(false);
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
        if (AppSettings.recreateIfThemeChanged(this, themeAtCreate)) {
            return;
        }
        updateAccountCard();
        // Coming back (from the editor, a browser sign-in, ...)
        // shows the current state, not the one from onCreate.
        // The first resume is skipped: onCreate just refreshed.
        if (resumedOnce) {
            refresh();
            if (accountMode) {
                fetchAccount(false);
            }
        }
        resumedOnce = true;
    }

    @Override
    public void onBackPressed() {
        if (screen == Screen.REPOS && repoPickForConnect) {
            showPublishScreen();
            return;
        }
        if (screen != Screen.MAIN) {
            showMain();
            refresh();
            return;
        }
        super.onBackPressed();
    }

    // ------------------------------------------------------------------
    // Source Control screen
    // ------------------------------------------------------------------

    private void showMain() {
        screen = Screen.MAIN;
        buttons.clear();
        LinearLayout root = column();
        root.setBackgroundColor(Palette.bg);

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = column();
        body.setPadding(dp(16), dp(18), dp(16), dp(20));
        scroll.addView(body);
        root.addView(scroll);

        // Title row: back, project name, refresh and overflow.
        LinearLayout titleRow = row();
        titleRow.setGravity(Gravity.CENTER_VERTICAL);
        titleRow.addView(iconButton(IconView.ARROW_BACK, Palette.text,
                v -> onBackPressed()));
        LinearLayout titles = column();
        titles.setLayoutParams(weight());
        titles.setPadding(dp(6), 0, 0, 0);
        TextView title = text(accountMode ? "GitHub"
                : projectDir.getName(), 24, true);
        title.setSingleLine(true);
        title.setEllipsize(android.text.TextUtils.TruncateAt.END);
        titles.addView(title);
        TextView subtitle = text(accountMode ? "Account"
                : "Source Control", 13, false);
        subtitle.setTextColor(Palette.muted);
        titles.addView(subtitle);
        titleRow.addView(titles);
        titleRow.addView(iconButton(IconView.REFRESH, Palette.text, v -> {
            refresh();
            if (accountMode) {
                fetchAccount(true);
            }
        }));
        View menu = iconButton(IconView.MORE, Palette.text, this::showOverflowMenu);
        LinearLayout.LayoutParams menuParams = new LinearLayout.LayoutParams(
                dp(44), dp(44));
        menuParams.leftMargin = dp(8);
        menu.setLayoutParams(menuParams);
        titleRow.addView(menu);
        body.addView(titleRow);

        if (accountMode) {
            body.addView(buildAccountCard());
        }

        if (!accountMode) {
            body.addView(buildRepoCard());
            body.addView(buildBranchCard());
            remoteView = text("", 11, false);
            remoteView.setTypeface(Typeface.MONOSPACE);
            remoteView.setTextColor(Palette.muted);
            remoteView.setPadding(dp(4), dp(6), dp(4), 0);
            remoteView.setSingleLine(true);
            remoteView.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
            remoteView.setOnClickListener(v -> copyText(remoteUrl));
            body.addView(remoteView);

            publishCard = buildPublishCard();
            body.addView(publishCard);

            // Branches, changes and commit only exist inside a
            // repository. A project without git gets the card
            // above instead of empty sections and raw errors.
            repoSection = column();
            body.addView(repoSection);

            LinearLayout changedHead = row();
            changedHead.setGravity(Gravity.CENTER_VERTICAL);
            changedHead.setPadding(0, dp(22), 0, dp(10));
            TextView changedTitle = text("Changed Files", 17, true);
            changedTitle.setLayoutParams(weight());
            changedHead.addView(changedTitle);
            changedCountView = text("", 13, false);
            changedCountView.setTextColor(Palette.muted);
            changedHead.addView(changedCountView);
            repoSection.addView(changedHead);

            stageActionsRow = row();
            stageActionsRow.setGravity(Gravity.END);
            repoSection.addView(stageActionsRow);

            changedBox = column();
            repoSection.addView(changedBox);

            TextView commitLabel = text("Commit Message", 14, false);
            commitLabel.setTextColor(Palette.muted);
            commitLabel.setPadding(0, dp(20), 0, dp(8));
            repoSection.addView(commitLabel);

            commitInput = field("Commit message — what changed?", true);
            commitInput.setMinHeight(dp(68));
            commitInput.setGravity(Gravity.TOP | Gravity.START);
            commitInput.setText(commitDraft);
            commitInput.addTextChangedListener(new TextWatcher() {
                @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) { }
                @Override public void onTextChanged(CharSequence s, int a, int b, int c) { }
                @Override public void afterTextChanged(Editable s) {
                    commitDraft = s.toString();
                }
            });
            repoSection.addView(commitInput);

            LinearLayout commitRow = row();
            LinearLayout.LayoutParams commitRowParams = matchWrap();
            commitRowParams.topMargin = dp(14);
            commitRow.setLayoutParams(commitRowParams);
            Button commit = tealButton("Commit", IconView.CHECK, v -> openCommitScreen());
            commit.setLayoutParams(new LinearLayout.LayoutParams(0, dp(52), 1f));
            commitRow.addView(commit);
            Button push = tealButton("Push", IconView.UPLOAD,
                    v -> runGit(new String[]{"git", "push"}, true));
            LinearLayout.LayoutParams pushParams =
                    new LinearLayout.LayoutParams(0, dp(52), 1f);
            pushParams.leftMargin = dp(10);
            push.setLayoutParams(pushParams);
            commitRow.addView(push);
            Button pull = darkButtonWithIcon("Pull", IconView.DOWNLOAD,
                    v -> runGit(new String[]{"git", "pull"}, true));
            LinearLayout.LayoutParams pullParams =
                    new LinearLayout.LayoutParams(0, dp(52), 1f);
            pullParams.leftMargin = dp(10);
            pull.setLayoutParams(pullParams);
            commitRow.addView(pull);
            repoSection.addView(commitRow);
            Button sync = darkButtonWithIcon("Sync (Pull + Push)",
                    IconView.REFRESH,
                    v -> runGit(new String[]{"git", "pull"}, false,
                            () -> runGit(new String[]{"git", "push"}, true)));
            LinearLayout.LayoutParams syncParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(48));
            syncParams.topMargin = dp(10);
            sync.setLayoutParams(syncParams);
            repoSection.addView(sync);
        }

        outputView = text("", 12, false);
        outputView.setTypeface(Typeface.MONOSPACE);
        outputView.setTextColor(Palette.muted);
        outputView.setPadding(dp(4), dp(14), dp(4), 0);
        outputView.setVisibility(View.GONE);
        body.addView(outputView);

        if (accountMode) {
            root.addView(bottomNav("GitHub"));
        }
        setContentView(root);
        Anim.in(root);
        updateAccountCard();
        renderStatus();
        setBusy(busy);
    }

    private LinearLayout buildAccountCard() {
        LinearLayout card = column();
        card.setBackground(cardBg(18, Palette.card, Palette.border));
        card.setPadding(dp(18), dp(18), dp(18), dp(18));
        LinearLayout.LayoutParams params = matchWrap();
        params.topMargin = dp(16);
        card.setLayoutParams(params);
        card.setOnClickListener(v -> accountTapped());

        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        avatarView = new AvatarView(this);
        avatarView.setLayoutParams(new LinearLayout.LayoutParams(dp(56), dp(56)));
        head.addView(avatarView);

        LinearLayout names = column();
        names.setPadding(dp(14), 0, 0, 0);
        names.setLayoutParams(weight());
        LinearLayout nameRow = row();
        nameRow.setGravity(Gravity.CENTER_VERTICAL);
        accountNameView = text("", 17, true);
        accountNameView.setSingleLine(true);
        accountNameView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        nameRow.addView(accountNameView);
        connectedPill = pill("", Palette.success, Palette.successContainer);
        LinearLayout.LayoutParams pillParams = wrapWrap();
        pillParams.leftMargin = dp(8);
        connectedPill.setLayoutParams(pillParams);
        nameRow.addView(connectedPill);
        names.addView(nameRow);
        accountSubView = text("", 13, false);
        accountSubView.setTextColor(Palette.muted);
        accountSubView.setPadding(0, dp(3), 0, 0);
        accountSubView.setSingleLine(true);
        accountSubView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        names.addView(accountSubView);
        head.addView(names);
        card.addView(head);

        // Stats appear only with real numbers from GitHub.
        statsRow = row();
        LinearLayout.LayoutParams statsParams = matchWrap();
        statsParams.topMargin = dp(16);
        statsRow.setLayoutParams(statsParams);
        statsRow.setPadding(0, dp(14), 0, dp(2));
        statReposView = statColumn(statsRow, "Repos", Palette.text);
        statStarsView = statColumn(statsRow, "Stars", Palette.text);
        statCommitsView = statColumn(statsRow, "Commits", Palette.primary);
        statsRow.setVisibility(View.GONE);
        card.addView(divider());
        card.addView(statsRow);

        accountActions = column();
        card.addView(accountActions);
        return card;
    }

    private TextView statColumn(LinearLayout parent, String label, int valueColor) {
        LinearLayout col = column();
        col.setGravity(Gravity.CENTER_HORIZONTAL);
        col.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView value = text("", 17, true);
        value.setTextColor(valueColor);
        value.setGravity(Gravity.CENTER);
        col.addView(value);
        TextView name = text(label, 13, false);
        name.setTextColor(Palette.muted);
        name.setGravity(Gravity.CENTER);
        name.setPadding(0, dp(2), 0, 0);
        col.addView(name);
        parent.addView(col);
        return value;
    }

/**
     * The repository this project is connected to: name, connection
     * state and where Push goes. No profile load here, the project
     * talks straight to its own repository.
     */
    private View buildRepoCard() {
        LinearLayout card = column();
        card.setBackground(cardBg(18, Palette.card, Palette.border));
        card.setPadding(dp(18), dp(16), dp(18), dp(16));
        LinearLayout.LayoutParams params = matchWrap();
        params.topMargin = dp(16);
        card.setLayoutParams(params);

        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        head.addView(new IconView(this, IconView.BRANCH,
                Palette.primary, dp(22)));
        repoNameView = text(projectDir.getName(), 17, true);
        repoNameView.setSingleLine(true);
        repoNameView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        LinearLayout.LayoutParams nameParams = weight();
        nameParams.leftMargin = dp(12);
        repoNameView.setLayoutParams(nameParams);
        head.addView(repoNameView);
        repoStatusView = pill("", Palette.muted, Palette.elevated);
        head.addView(repoStatusView);
        card.addView(head);

        pushTargetView = text("", 13, false);
        pushTargetView.setTextColor(Palette.muted);
        pushTargetView.setPadding(0, dp(10), 0, 0);
        card.addView(pushTargetView);

        Button newBranch = darkButtonWithIcon("New branch",
                IconView.BRANCH, v -> {
                    if (isRepo) {
                        askNewBranch();
                    } else {
                        showNotRepoDialog();
                    }
                });
        LinearLayout.LayoutParams branchParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(48));
        branchParams.topMargin = dp(14);
        newBranch.setLayoutParams(branchParams);
        card.addView(newBranch);
        return card;
    }

    /** owner/name from a remote URL, or the project folder name. */
    private String repoDisplayName() {
        String url = remoteUrl == null ? "" : remoteUrl.trim();
        if (!url.isEmpty()) {
            String path = url;
            int scheme = path.indexOf("://");
            if (scheme >= 0) {
                path = path.substring(scheme + 3);
                int slash = path.indexOf('/');
                path = slash >= 0 ? path.substring(slash + 1) : "";
            } else if (path.contains(":")) {
                path = path.substring(path.indexOf(':') + 1);
            }
            if (path.endsWith(".git")) {
                path = path.substring(0, path.length() - 4);
            }
            if (!path.isEmpty()) {
                return path;
            }
        }
        return projectDir.getName();
    }

    private View buildBranchCard() {
        LinearLayout card = row();
        card.setGravity(Gravity.CENTER_VERTICAL);
        card.setBackground(cardBg(14, Palette.card, Palette.border));
        card.setPadding(dp(16), dp(15), dp(16), dp(15));
        LinearLayout.LayoutParams params = matchWrap();
        params.topMargin = dp(14);
        card.setLayoutParams(params);
        card.addView(new IconView(this, IconView.BRANCH, Palette.primary, dp(20)));
        branchNameView = text("", 15, false);
        branchNameView.setTypeface(Typeface.MONOSPACE);
        branchNameView.setSingleLine(true);
        branchNameView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        LinearLayout.LayoutParams nameParams = weight();
        nameParams.leftMargin = dp(12);
        branchNameView.setLayoutParams(nameParams);
        card.addView(branchNameView);
        card.addView(new IconView(this, IconView.CHEVRON_DOWN, Palette.muted, dp(20)));
        card.setOnClickListener(v -> showBranches());
        return card;
    }

    private LinearLayout buildPublishCard() {
        LinearLayout card = column();
        card.setBackground(cardBg(18, Palette.card, Palette.border));
        card.setPadding(dp(18), dp(16), dp(18), dp(16));
        LinearLayout.LayoutParams params = matchWrap();
        params.topMargin = dp(14);
        card.setLayoutParams(params);
        publishTitleView = text(getString(R.string.git_not_repo_title), 17, true);
        publishTitleView.setPadding(0, 0, 0, dp(6));
        card.addView(publishTitleView);
        publishHelpView = text(getString(R.string.git_publish_help), 14, false);
        publishHelpView.setTextColor(Palette.muted);
        publishHelpView.setLineSpacing(0, 1.15f);
        card.addView(publishHelpView);
        Button publish = tealButton(getString(R.string.git_publish),
                IconView.UPLOAD, v -> openPublishScreen());
        LinearLayout.LayoutParams publishParams =
                new LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
        publishParams.topMargin = dp(12);
        publish.setLayoutParams(publishParams);
        card.addView(publish);
        initButton = darkButton(getString(R.string.git_init_here),
                v -> runGit(new String[]{"git", "init"}, true));
        LinearLayout.LayoutParams initParams =
                new LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
        initParams.topMargin = dp(10);
        initButton.setLayoutParams(initParams);
        card.addView(initButton);
        card.setVisibility(View.GONE);
        return card;
    }

    private void showOverflowMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        if (!accountMode && isRepo) {
            menu.getMenu().add(0, 1, 0, R.string.git_pull);
            menu.getMenu().add(0, 2, 0, R.string.git_sync);
            menu.getMenu().add(0, 3, 0, R.string.git_branch_new);
            menu.getMenu().add(0, 4, 0, R.string.git_log_title);
        }
        if (!accountMode && !isRepo) {
            menu.getMenu().add(0, 9, 0, R.string.git_publish);
            menu.getMenu().add(0, 5, 0, R.string.git_init_here);
        }
        menu.getMenu().add(0, 6, 0, R.string.git_my_repos);
        menu.getMenu().add(0, 7, 0, R.string.git_clone_url);
        menu.getMenu().add(0, 8, 0, GitHubAccount.isConnected(this)
                ? R.string.git_disconnect : R.string.git_connect);
        menu.setOnMenuItemClickListener(item -> {
            switch (item.getItemId()) {
                case 1:
                    runGit(new String[]{"git", "pull"}, true);
                    return true;
                case 2:
                    runGit(new String[]{"git", "pull"}, false,
                            () -> runGit(new String[]{"git", "push"}, true));
                    return true;
                case 3:
                    askNewBranch();
                    return true;
                case 4:
                    showLog();
                    return true;
                case 5:
                    runGit(new String[]{"git", "init"}, true);
                    return true;
                case 9:
                    openPublishScreen();
                    return true;
                case 6:
                    if (GitHubAccount.isConnected(this)) {
                        showRepos(false);
                    } else {
                        askConnect();
                    }
                    return true;
                case 7:
                    askCloneUrl();
                    return true;
                case 8:
                    if (GitHubAccount.isConnected(this)) {
                        disconnectAccount();
                    } else {
                        askConnect();
                    }
                    return true;
                default:
                    return false;
            }
        });
        menu.show();
    }

    private void showLog() {
        if (!accountMode && !GitBridge.isRepo(projectDir)) {
            showNotRepoDialog();
            return;
        }
        Dialogs.showGitLog(this, getString(R.string.git_log_title),
                logLines, getString(R.string.git_no_commits));
    }

    // Bottom navigation: Home and Settings. Git is per project.
    private View bottomNav(String active) {
        LinearLayout nav = row();
        nav.setBackgroundColor(Palette.card);
        nav.setPadding(dp(6), dp(8), dp(6), dp(10));
        nav.addView(navItem(IconView.HOME, "Home", active, v -> {
            Intent intent = new Intent(this, MainActivity.class);
            intent.addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP
                    | Intent.FLAG_ACTIVITY_SINGLE_TOP);
            startActivity(intent);
            finish();
        }));
        nav.addView(navItem(IconView.GEAR, "Settings", active,
                v -> SettingsActivity.start(this)));
        return nav;
    }

    private View navItem(int icon, String label, String active,
                         View.OnClickListener onClick) {
        boolean selected = label.equals(active);
        LinearLayout item = column();
        item.setGravity(Gravity.CENTER_HORIZONTAL);
        item.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        item.setPadding(0, dp(2), 0, dp(2));
        item.addView(new IconView(this, icon, selected ? Palette.primary : Palette.muted, dp(24)));
        TextView text = text(label, 12, selected);
        text.setTextColor(selected ? Palette.primary : Palette.muted);
        text.setGravity(Gravity.CENTER);
        text.setPadding(0, dp(3), 0, 0);
        item.addView(text);
        item.setOnClickListener(onClick);
        return item;
    }

    // ------------------------------------------------------------------
    // Account card + GitHub API
    // ------------------------------------------------------------------

    private void updateAccountCard() {
        if (accountNameView == null || screen != Screen.MAIN) {
            return;
        }
        boolean connected = GitHubAccount.isConnected(this);
        boolean reconnect = !connected && GitHubAccount.needsReconnect(this);
        String login = GitHubAccount.user(this);
        String display = GitHubAccount.displayName(this);
        // displayName is "Name (@login)" or "@login".
        String name = accountName != null ? accountName
                : display != null ? display.replaceAll(" \\(@.*\\)$", "")
                : getString(R.string.git_account_title);
        if (name.startsWith("@")) {
            name = name.substring(1);
        }
        accountNameView.setText(connected ? name
                : getString(R.string.git_account_title));
        avatarView.setAvatar(avatarBitmap,
                connected && !name.isEmpty() ? name.substring(0, 1) : "G");
        connectedPill.setText(connected ? R.string.git_status_connected
                : reconnect ? R.string.git_status_reconnect
                : R.string.git_status_not_connected);
        connectedPill.setTextColor(connected ? Palette.success : Palette.error);
        connectedPill.setBackground(cardBg(20, connected ? Palette.successContainer : Palette.errorContainer, 0));
        String sub = connected && login != null ? "@" + login
                + (accountPlan != null ? "  ·  GitHub " + accountPlan : "")
                : getString(R.string.git_account_not_connected_help);
        accountSubView.setText(sub);

        boolean showStats = connected && statRepos >= 0;
        statsRow.setVisibility(showStats ? View.VISIBLE : View.GONE);
        if (showStats) {
            statReposView.setText(formatCount(statRepos));
            statStarsView.setText(statStars >= 0 ? formatCount(statStars) : "—");
            statCommitsView.setText(statCommits >= 0
                    ? formatCount(statCommits) : "—");
        }

        for (int i = buttons.size() - 1; i >= 0; i--) {
            if (buttons.get(i).getParent() == accountActions) {
                buttons.remove(i);
            }
        }
        accountActions.removeAllViews();
        if (!connected) {
            Button connect = tealButton(getString(R.string.git_connect), 0,
                    v -> askConnect());
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
            params.topMargin = dp(16);
            connect.setLayoutParams(params);
            accountActions.addView(connect);
        }
        if (connected) {
            Button myRepos = tealButton(getString(R.string.git_my_repos), 0,
                    v -> showRepos(false));
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
            params.topMargin = dp(16);
            myRepos.setLayoutParams(params);
            accountActions.addView(myRepos);
        }
        if (accountMode) {
            Button cloneUrl = darkButton(getString(R.string.git_clone_url),
                    v -> askCloneUrl());
            LinearLayout.LayoutParams cloneParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
            cloneParams.topMargin = dp(10);
            cloneUrl.setLayoutParams(cloneParams);
            accountActions.addView(cloneUrl);
            TextView help = text(getString(R.string.git_account_help), 13, false);
            help.setTextColor(Palette.muted);
            help.setLineSpacing(0, 1.15f);
            help.setPadding(0, dp(14), 0, 0);
            accountActions.addView(help);
        }
        setBusy(busy);
    }

    private void accountTapped() {
        if (GitHubAccount.isConnected(this)) {
            PopupMenu menu = new PopupMenu(this, accountNameView);
            menu.getMenu().add(0, 1, 0, R.string.git_my_repos);
            menu.getMenu().add(0, 2, 0, R.string.git_disconnect);
            menu.setOnMenuItemClickListener(item -> {
                if (item.getItemId() == 1) {
                    showRepos(false);
                } else {
                    disconnectAccount();
                }
                return true;
            });
            menu.show();
        } else {
            askConnect();
        }
    }

    private void disconnectAccount() {
        GitHubAccount.disconnect(this);
        repos.clear();
        reposLoaded = false;
        accountLogin = null;
        accountName = null;
        accountPlan = null;
        avatarBitmap = null;
        statRepos = statStars = statCommits = -1;
        accountFetchedAt = 0;
        updateAccountCard();
        Toasts.show(this, R.string.git_disconnected,
                Toast.LENGTH_SHORT);
    }

    /**
     * Real account numbers and the repository list from the
     * GitHub API. Runs in the background; the screen keeps
     * working with what it has while this loads.
     */
    private void fetchAccount(boolean force) {
        if (!GitHubAccount.isConnected(this) || reposLoading) {
            return;
        }
        if (!force && reposLoaded
                && System.currentTimeMillis() - accountFetchedAt < 5 * 60_000) {
            return;
        }
        final String token = GitHubAccount.token(this);
        if (token == null) {
            return;
        }
        reposLoading = true;
        new Thread(() -> {
            String error = null;
            try {
                JSONObject user = new JSONObject(apiGet(token,
                        "https://api.github.com/user"));
                String login = user.optString("login", null);
                String name = user.optString("name", null);
                String avatarUrl = user.optString("avatar_url", null);
                int repoCount = user.optInt("public_repos", 0)
                        + user.optInt("total_private_repos", 0);
                String plan = null;
                JSONObject planObj = user.optJSONObject("plan");
                if (planObj != null) {
                    String planName = planObj.optString("name", "");
                    if (!planName.isEmpty() && !"free".equalsIgnoreCase(planName)) {
                        plan = planName.substring(0, 1).toUpperCase(Locale.ROOT)
                                + planName.substring(1);
                    }
                }

                List<RepoInfo> loaded = new ArrayList<>();
                String next = "https://api.github.com/user/repos"
                        + "?per_page=100&sort=updated"
                        + "&affiliation=owner,collaborator,organization_member";
                for (int page = 0; page < 5 && next != null; page++) {
                    ApiResult result = apiGetWithLinks(token, next);
                    JSONArray array = new JSONArray(result.body);
                    for (int i = 0; i < array.length(); i++) {
                        JSONObject obj = array.getJSONObject(i);
                        RepoInfo repo = new RepoInfo();
                        repo.name = obj.optString("name", "");
                        repo.fullName = obj.optString("full_name", repo.name);
                        JSONObject owner = obj.optJSONObject("owner");
                        repo.owner = owner != null
                                ? owner.optString("login", "") : "";
                        repo.description = obj.isNull("description") ? null
                                : obj.optString("description", null);
                        repo.language = obj.isNull("language") ? null
                                : obj.optString("language", null);
                        repo.cloneUrl = obj.optString("clone_url", "");
                        repo.updatedAt = obj.optString("updated_at", null);
                        repo.stars = obj.optInt("stargazers_count", 0);
                        repo.forks = obj.optInt("forks_count", 0);
                        repo.priv = obj.optBoolean("private", false);
                        repo.fork = obj.optBoolean("fork", false);
                        loaded.add(repo);
                    }
                    next = result.nextUrl;
                }
                int stars = 0;
                for (RepoInfo repo : loaded) {
                    if (login != null && login.equalsIgnoreCase(repo.owner)) {
                        stars += repo.stars;
                    }
                }

                int commits = -1;
                if (login != null) {
                    try {
                        JSONObject search = new JSONObject(apiGet(token,
                                "https://api.github.com/search/commits?q=author:"
                                        + Uri.encode(login)));
                        commits = search.optInt("total_count", -1);
                    } catch (Exception ignored) {
                        // Commit count is a bonus stat; the rest stands.
                    }
                }

                Bitmap avatar = null;
                if (avatarUrl != null && !avatarUrl.isEmpty()) {
                    try {
                        avatar = downloadBitmap(avatarUrl);
                    } catch (Exception ignored) {
                        // Initial letter stays.
                    }
                }

                final String fLogin = login;
                final String fName = name;
                final String fPlan = plan;
                final int fRepos = repoCount;
                final int fStars = stars;
                final int fCommits = commits;
                final Bitmap fAvatar = avatar;
                runOnUiThread(() -> {
                    reposLoading = false;
                    if (isFinishing() || isDestroyed()
                            || !GitHubAccount.isConnected(GitActivity.this)) {
                        return;
                    }
                    accountLogin = fLogin;
                    accountName = fName;
                    accountPlan = fPlan;
                    statRepos = fRepos;
                    statStars = fStars;
                    statCommits = fCommits;
                    if (fAvatar != null) {
                        avatarBitmap = fAvatar;
                    }
                    repos.clear();
                    repos.addAll(loaded);
                    reposLoaded = true;
                    reposError = null;
                    accountFetchedAt = System.currentTimeMillis();
                    updateAccountCard();
                    if (screen == Screen.REPOS) {
                        renderRepos();
                    }
                });
                return;
            } catch (Exception e) {
                // apiGet already turns transport and HTTP
                // failures into clean sentences. Anything else
                // here is an answer we could not read — say so
                // plainly instead of showing the parser's words.
                error = e instanceof org.json.JSONException
                        ? "GitHub sent an unexpected reply. Tap Retry to try again."
                        : e.getMessage();
                if (error == null || error.trim().isEmpty()) {
                    error = "Could not load your repositories. "
                            + "Check the internet connection, then tap Retry.";
                }
            }
            final String fError = error;
            runOnUiThread(() -> {
                reposLoading = false;
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                reposError = fError;
                if (screen == Screen.REPOS) {
                    renderRepos();
                }
            });
        }, "aixfy-github-api").start();
    }

    private static final class ApiResult {
        String body;
        String nextUrl;
    }

    private String apiGet(String token, String url) throws Exception {
        return apiGetWithLinks(token, url).body;
    }

    // One retry policy for the app's GitHub API calls, the same
    // as the CLI's: three tries in all, a short wait between
    // them, only for failures that go away on their own — a
    // dropped or reset connection, a timeout, a DNS hiccup, or
    // a temporary GitHub 5xx. Auth and other final answers are
    // asked once. Whatever still fails becomes one clean
    // sentence; the raw transport error never reaches the user.
    private static final int API_ATTEMPTS = 3;
    private static final long[] API_RETRY_WAITS_MS = {500, 1500};

    private static boolean retryableApiStatus(int code) {
        return code == 500 || code == 502 || code == 503 || code == 504;
    }

    private static boolean transientApiError(IOException e) {
        if (e instanceof EOFException
                || e instanceof SocketTimeoutException
                || e instanceof InterruptedIOException
                || e instanceof ConnectException
                || e instanceof UnknownHostException) {
            return true;
        }
        String message = e.getMessage() == null ? ""
                : e.getMessage().toLowerCase(Locale.ROOT);
        if (e instanceof SocketException) {
            return message.contains("reset") || message.contains("aborted")
                    || message.contains("broken pipe")
                    || message.contains("timed out")
                    || message.contains("unreachable");
        }
        return message.contains("unexpected end of stream")
                || message.contains("connection reset")
                || message.contains("broken pipe")
                || message.contains("timed out")
                || message.contains("timeout");
    }

    private static void waitBeforeApiRetry(int attempt,
            HttpURLConnection conn) throws Exception {
        long wait = API_RETRY_WAITS_MS[
                Math.min(attempt, API_RETRY_WAITS_MS.length - 1)];
        if (conn != null) {
            // A short Retry-After from GitHub wins; a long one
            // is not slept through.
            try {
                int secs = Integer.parseInt(
                        conn.getHeaderField("Retry-After").trim());
                if (secs > 0 && secs <= 5) {
                    wait = secs * 1000L;
                }
            } catch (Exception ignored) {
                // Keep the default wait.
            }
        }
        Thread.sleep(wait);
    }

    private static Exception cleanApiError(int code, String body) {
        if (code == 401) {
            return new Exception("Your GitHub sign-in has expired. "
                    + "Sign in again, then try again.");
        }
        if (retryableApiStatus(code)) {
            return new Exception("GitHub is having trouble right now. "
                    + "Wait a moment, then tap Retry.");
        }
        String message = null;
        try {
            message = new JSONObject(body).optString("message", null);
        } catch (Exception ignored) {
            // Not JSON; the generic line below covers it.
        }
        if (code == 403 && message != null
                && message.toLowerCase(Locale.ROOT).contains("rate limit")) {
            return new Exception("GitHub rate limit reached. "
                    + "Wait a few minutes, then try again.");
        }
        if (message != null && !message.trim().isEmpty()
                && message.length() <= 120 && !message.contains("<")) {
            return new Exception("GitHub: " + message.trim()
                    + " (" + code + ")");
        }
        return new Exception("GitHub request failed (HTTP " + code
                + "). Try again in a moment.");
    }

    private static Exception apiUnreachable() {
        return new Exception("Could not reach GitHub. "
                + "Check the internet connection, then tap Retry.");
    }

    private ApiResult apiGetWithLinks(String token, String url) throws Exception {
        for (int attempt = 0; ; attempt++) {
            HttpURLConnection conn = null;
            try {
                conn = (HttpURLConnection) new URL(url).openConnection();
                conn.setConnectTimeout(15000);
                conn.setReadTimeout(20000);
                conn.setRequestProperty("Accept",
                        "application/vnd.github+json");
                conn.setRequestProperty("Authorization", "Bearer " + token);
                conn.setRequestProperty("User-Agent", "Aixfy");
                int code = conn.getResponseCode();
                InputStream stream = code >= 200 && code < 300
                        ? conn.getInputStream() : conn.getErrorStream();
                String body = readAll(stream);
                if (code < 200 || code >= 300) {
                    if (attempt + 1 < API_ATTEMPTS
                            && retryableApiStatus(code)) {
                        waitBeforeApiRetry(attempt, conn);
                        continue;
                    }
                    throw cleanApiError(code, body);
                }
                ApiResult result = new ApiResult();
                result.body = body;
                String link = conn.getHeaderField("Link");
                if (link != null) {
                    for (String part : link.split(",")) {
                        if (part.contains("rel=\"next\"")) {
                            int start = part.indexOf('<');
                            int end = part.indexOf('>');
                            if (start >= 0 && end > start) {
                                result.nextUrl = part.substring(
                                        start + 1, end);
                            }
                        }
                    }
                }
                return result;
            } catch (IOException e) {
                if (attempt + 1 < API_ATTEMPTS && transientApiError(e)) {
                    waitBeforeApiRetry(attempt, null);
                    continue;
                }
                throw apiUnreachable();
            } finally {
                if (conn != null) {
                    conn.disconnect();
                }
            }
        }
    }

    private static String readAll(InputStream stream) throws Exception {
        if (stream == null) {
            return "";
        }
        StringBuilder sb = new StringBuilder();
        try (BufferedReader reader = new BufferedReader(
                new InputStreamReader(stream, StandardCharsets.UTF_8))) {
            String line;
            while ((line = reader.readLine()) != null) {
                sb.append(line).append('\n');
            }
        }
        return sb.toString();
    }

    private Bitmap downloadBitmap(String url) throws Exception {
        HttpURLConnection conn = (HttpURLConnection) new URL(url).openConnection();
        conn.setConnectTimeout(15000);
        conn.setReadTimeout(20000);
        conn.setRequestProperty("User-Agent", "Aixfy");
        try (InputStream stream = conn.getInputStream()) {
            return BitmapFactory.decodeStream(stream);
        }
    }

    /** After publish, set the description the user typed. */
    private void patchRepoDescription(String name, String description) {
        String token = GitHubAccount.token(this);
        String login = GitHubAccount.user(this);
        if (token == null || login == null || description == null
                || description.trim().isEmpty()) {
            return;
        }
        new Thread(() -> {
            try {
                // Setting the same description again is safe, so
                // this PATCH gets the same retry policy as the
                // reads; the body is written whole every try.
                JSONObject body = new JSONObject();
                body.put("description", description.trim());
                byte[] payload = body.toString()
                        .getBytes(StandardCharsets.UTF_8);
                for (int attempt = 0; ; attempt++) {
                    HttpURLConnection conn = null;
                    try {
                        conn = (HttpURLConnection) new URL(
                                "https://api.github.com/repos/" + login
                                        + "/" + name)
                                .openConnection();
                        conn.setRequestMethod("PATCH");
                        conn.setConnectTimeout(15000);
                        conn.setReadTimeout(20000);
                        conn.setDoOutput(true);
                        conn.setRequestProperty("Accept",
                                "application/vnd.github+json");
                        conn.setRequestProperty("Authorization",
                                "Bearer " + token);
                        conn.setRequestProperty("User-Agent", "Aixfy");
                        try (OutputStream out = conn.getOutputStream()) {
                            out.write(payload);
                        }
                        int code = conn.getResponseCode();
                        if (code >= 200 && code < 300) {
                            break;
                        }
                        if (attempt + 1 < API_ATTEMPTS
                                && retryableApiStatus(code)) {
                            waitBeforeApiRetry(attempt, conn);
                            continue;
                        }
                        throw cleanApiError(code, readAll(
                                conn.getErrorStream()));
                    } catch (IOException e) {
                        if (attempt + 1 < API_ATTEMPTS
                                && transientApiError(e)) {
                            waitBeforeApiRetry(attempt, null);
                            continue;
                        }
                        throw apiUnreachable();
                    } finally {
                        if (conn != null) {
                            conn.disconnect();
                        }
                    }
                }
                fetchAccount(true);
            } catch (Exception e) {
                runOnUiThread(() -> {
                    if (!isFinishing() && !isDestroyed()) {
                        Toasts.show(this,
                                "Published, but the description could not be saved",
                                Toast.LENGTH_LONG);
                    }
                });
            }
        }, "aixfy-github-publish").start();
    }

    // ------------------------------------------------------------------
    // Refresh / status
    // ------------------------------------------------------------------

    private void refresh() {
        updateAccountCard();
        if (accountMode) {
            return;
        }
        // Every refresh supersedes the previous one: a slow
        // status/log answer from an older refresh must never
        // overwrite a newer screen state.
        final int generation = ++refreshGeneration;
        isRepo = GitBridge.isRepo(projectDir);
        if (!isRepo) {
            branchName = "";
            remoteUrl = "";
            changedFiles.clear();
            logLines.clear();
            stagedCount = 0;
            changesCount = 0;
            statusLoaded = false;
            statusFailed = false;
            hasCommits = false;
            commitsKnown = true;
            renderStatus();
            return;
        }
        loadStatus(generation, null);
        runGitCapture(new String[]{"git", "log"}, (lines, code) -> {
            if (generation != refreshGeneration) {
                return;
            }
            logLines.clear();
            if (code != 0) {
                commitsKnown = false;
                return;
            }
            boolean any = false;
            for (String line : lines) {
                if (line.startsWith("COMMIT ")) {
                    any = true;
                    logLines.add(line.substring(7));
                }
            }
            hasCommits = any;
            commitsKnown = true;
        });
    }

    /** Reads `git status` into the fields, then renders / calls back. */
    private void loadStatus(int generation, Runnable after) {
        runGitCapture(new String[]{"git", "status"}, (lines, code) -> {
            if (generation != refreshGeneration) {
                return;
            }
            changedFiles.clear();
            if (code != 0) {
                for (String line : lines) {
                    if (line.contains("not a git repository")) {
                        // The .git folder went away under us.
                        // Show the not-a-repository card, never
                        // the raw CLI error.
                        isRepo = false;
                        statusLoaded = false;
                        statusFailed = false;
                        branchName = "";
                        remoteUrl = "";
                        setOutput("");
                        renderStatus();
                        if (after != null) {
                            after.run();
                        }
                        return;
                    }
                }
                // A failed status is an error state with Retry,
                // never "Working tree clean".
                statusLoaded = false;
                statusFailed = true;
                stagedCount = 0;
                changesCount = 0;
                StringBuilder out = new StringBuilder();
                for (String line : lines) {
                    out.append(line).append('\n');
                }
                setOutput(out.toString().trim());
                renderStatus();
                if (after != null) {
                    after.run();
                }
                return;
            }
            statusFailed = false;
            int staged = 0;
            int changes = 0;
            for (String line : lines) {
                if (line.startsWith("BRANCH ")) {
                    branchName = line.substring(7).trim();
                } else if (line.startsWith("REMOTE ")) {
                    remoteUrl = line.substring(7).trim();
                } else if (line.equals("NOREMOTE")) {
                    remoteUrl = "";
                } else if (line.startsWith("FILE ") && line.length() > 8) {
                    ChangedFile file = new ChangedFile(line.substring(8),
                            line.charAt(5), line.charAt(6));
                    changedFiles.add(file);
                    if (file.staged()) {
                        staged++;
                    }
                    if (file.unstaged()) {
                        changes++;
                    }
                }
            }
            stagedCount = staged;
            changesCount = changes;
            statusLoaded = true;
            renderStatus();
            if (after != null) {
                after.run();
            }
        });
    }

    /** Paints branch, publish card and the changed-files list. */
    private void renderStatus() {
        if (screen != Screen.MAIN || accountMode || changedBox == null) {
            return;
        }
        branchNameView.setText(isRepo
                ? (branchName.isEmpty() ? "…" : branchName)
                : getString(R.string.git_not_repo_short));
        if (repoNameView != null) {
            repoNameView.setText(repoDisplayName());
            boolean connected = isRepo && !remoteUrl.isEmpty();
            repoStatusView.setText(connected ? "Connected"
                    : isRepo ? "Local only" : "Not a repository");
            repoStatusView.setTextColor(connected ? Palette.success
                    : Palette.warning);
            repoStatusView.setBackground(cardBg(20, connected
                    ? Palette.successContainer
                    : Palette.warningContainer, 0));
            pushTargetView.setText(connected
                    ? "Push goes to origin / "
                            + (branchName.isEmpty() ? "…" : branchName)
                    : isRepo
                            ? "No remote yet. Publish to connect "
                                    + "this project to GitHub."
                            : "Create a repository below, or init "
                                    + "git in this project.");
        }
        remoteView.setText(remoteUrl);
        remoteView.setVisibility(remoteUrl.isEmpty()
                ? View.GONE : View.VISIBLE);
        boolean showCard = !isRepo || remoteUrl.isEmpty();
        if (publishCard.getVisibility() != (showCard
                ? View.VISIBLE : View.GONE)) {
            publishCard.setVisibility(showCard
                    ? View.VISIBLE : View.GONE);
            if (showCard) {
                Anim.in(publishCard);
            }
        }
        publishTitleView.setVisibility(isRepo
                ? View.GONE : View.VISIBLE);
        publishHelpView.setText(isRepo
                ? getString(R.string.git_publish_help)
                : getString(R.string.git_not_repo_help));
        initButton.setVisibility(isRepo ? View.GONE : View.VISIBLE);
        if (repoSection != null
                && repoSection.getVisibility() != (isRepo
                        ? View.VISIBLE : View.GONE)) {
            repoSection.setVisibility(isRepo
                    ? View.VISIBLE : View.GONE);
            if (isRepo) {
                Anim.in(repoSection);
            }
        }

        int total = changedFiles.size();
        int deleted = 0;
        int added = 0;
        for (ChangedFile file : changedFiles) {
            if (file.badge() == 'D') {
                deleted++;
            } else if (file.badge() == 'A' || file.badge() == 'U') {
                added++;
            }
        }
        StringBuilder summary = new StringBuilder(
                total == 1 ? "1 file changed" : total + " files changed");
        if (added > 0) {
            summary.append(" · ").append(added).append(" new");
        }
        if (deleted > 0) {
            summary.append(" · ").append(deleted).append(" deleted");
        }
        changedCountView.setText(summary.toString());

        stageActionsRow.removeAllViews();
        if (stagedCount > 0) {
            stageActionsRow.addView(smallAction(R.string.git_unstage_all,
                    v -> runGit(new String[]{"git", "unstage"}, true)));
        }
        if (changesCount > 0) {
            stageActionsRow.addView(smallAction(R.string.git_stage_all,
                    v -> runGit(new String[]{"git", "add"}, true)));
        }
        stageActionsRow.setVisibility(stageActionsRow.getChildCount() > 0
                ? View.VISIBLE : View.GONE);

        changedBox.removeAllViews();
        if (statusFailed) {
            TextView error = text(getString(R.string.git_status_failed), 14, false);
            error.setTextColor(Palette.error);
            changedBox.addView(error);
            changedBox.addView(smallAction(R.string.git_retry, v -> refresh()));
        } else if (total == 0) {
            TextView clean = text(getString(R.string.git_clean), 14, false);
            clean.setTextColor(Palette.muted);
            clean.setLineSpacing(0, 1.15f);
            changedBox.addView(clean);
        } else {
            LinearLayout card = column();
            card.setBackground(cardBg(16, Palette.card, Palette.border));
            card.setClipToOutline(true);
            for (int i = 0; i < changedFiles.size(); i++) {
                if (i > 0) {
                    card.addView(divider());
                }
                card.addView(changedRow(changedFiles.get(i)));
            }
            changedBox.addView(card);
        }

        if (commitInput != null) {
            commitInput.setHint(statusLoaded && stagedCount == 0
                    && changesCount > 0
                    ? "Commit message — nothing is staged, so all changes will be committed"
                    : "Commit message — what changed?");
        }
        applyBusyToRows();
    }

    private View changedRow(ChangedFile file) {
        LinearLayout row = row();
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(16), dp(14), dp(14), dp(14));
        char badge = file.badge();
        int color = badgeColor(badge);
        int icon = badge == 'A' ? IconView.FILE_PLUS
                : badge == 'D' ? IconView.TRASH : IconView.FILE;
        row.addView(new IconView(this, icon, color, dp(20)));
        // File name big, its folder under it, so it is clear at
        // a glance which folder and which file changed.
        LinearLayout names = column();
        int slash = file.path.lastIndexOf('/');
        String base = slash >= 0 ? file.path.substring(slash + 1) : file.path;
        String folder = slash >= 0 ? file.path.substring(0, slash) : "";
        TextView name = text(base, 14, true);
        name.setTypeface(Typeface.MONOSPACE, Typeface.BOLD);
        name.setTextColor(color);
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        names.addView(name);
        TextView where = text(folder.isEmpty()
                ? "Project root" : folder + "/", 12, false);
        where.setTypeface(Typeface.MONOSPACE);
        where.setTextColor(Palette.muted);
        where.setSingleLine(true);
        where.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        names.addView(where);
        LinearLayout.LayoutParams nameParams = weight();
        nameParams.leftMargin = dp(12);
        names.setLayoutParams(nameParams);
        row.addView(names);
        if (file.staged()) {
            TextView stagedLabel = text("staged", 11, true);
            stagedLabel.setTextColor(Palette.primary);
            LinearLayout.LayoutParams stagedParams = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT,
                    LinearLayout.LayoutParams.WRAP_CONTENT);
            stagedParams.rightMargin = dp(6);
            stagedLabel.setLayoutParams(stagedParams);
            row.addView(stagedLabel);
            View dot = new View(this);
            GradientDrawable dotBg = new GradientDrawable();
            dotBg.setShape(GradientDrawable.OVAL);
            dotBg.setColor(Palette.primary);
            dot.setBackground(dotBg);
            LinearLayout.LayoutParams dotParams =
                    new LinearLayout.LayoutParams(dp(7), dp(7));
            dotParams.rightMargin = dp(8);
            dot.setLayoutParams(dotParams);
            row.addView(dot);
        }
        TextView badgeView = pill(String.valueOf(badge), color, badgeBg(badge));
        badgeView.setTypeface(Typeface.MONOSPACE, Typeface.BOLD);
        badgeView.setPadding(dp(9), dp(3), dp(9), dp(3));
        // Tap the badge to stage / unstage, tap the row for diff.
        badgeView.setOnClickListener(v -> toggleStage(file));
        row.addView(badgeView);
        row.setOnClickListener(v -> {
            if (!busy) {
                showDiff(file);
            }
        });
        row.setOnLongClickListener(v -> {
            showFileMenu(row, file);
            return true;
        });
        return row;
    }

    private void showFileMenu(View anchor, ChangedFile file) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(0, 1, 0, "View diff");
        menu.getMenu().add(0, 2, 0, file.unstaged()
                ? R.string.git_stage : R.string.git_unstage);
        menu.getMenu().add(0, 3, 0, R.string.git_discard);
        menu.setOnMenuItemClickListener(item -> {
            if (item.getItemId() == 1) {
                showDiff(file);
            } else if (item.getItemId() == 2) {
                toggleStage(file);
            } else {
                confirmDiscard(file.path, () -> runGit(
                        new String[]{"git", "discard", file.path}, true));
            }
            return true;
        });
        menu.show();
    }

    private void toggleStage(ChangedFile file) {
        if (busy) {
            Toasts.show(this, R.string.git_running, Toast.LENGTH_SHORT);
            return;
        }
        runGit(file.unstaged()
                ? new String[]{"git", "add", file.path}
                : new String[]{"git", "unstage", file.path}, true);
    }

    private void confirmDiscard(String path, Runnable action) {
        Dialogs.showConfirm(this, getString(R.string.git_discard),
                getString(R.string.git_discard_confirm, path),
                getString(R.string.git_discard), true, action);
    }

    private static int badgeColor(char badge) {
        switch (badge) {
            case 'M': return Palette.warning;
            case 'A': return Palette.success;
            case 'D': return Palette.error;
            case 'U': return Palette.info;
            case 'R': return Palette.info;
            default: return Palette.muted;
        }
    }

    private static int badgeBg(char badge) {
        switch (badge) {
            case 'M': return Palette.warningContainer;
            case 'A': return Palette.successContainer;
            case 'D': return Palette.errorContainer;
            case 'U': return Palette.infoContainer;
            case 'R': return Palette.infoContainer;
            default: return Palette.elevated;
        }
    }

    private TextView smallAction(int textRes, View.OnClickListener onClick) {
        TextView action = text(getString(textRes), 13, true);
        action.setTextColor(Palette.primary);
        action.setPadding(dp(10), dp(4), dp(2), dp(8));
        action.setOnClickListener(v -> {
            if (busy && textRes != R.string.git_retry) {
                Toasts.show(this, R.string.git_running,
                        Toast.LENGTH_SHORT);
                return;
            }
            onClick.onClick(v);
        });
        return action;
    }

    // ------------------------------------------------------------------
    // My Repositories screen
    // ------------------------------------------------------------------

    private void showRepos(boolean forConnect) {
        repoPickForConnect = forConnect;
        screen = Screen.REPOS;
        buttons.clear();
        LinearLayout root = column();
        root.setBackgroundColor(Palette.bg);

        LinearLayout body = column();
        body.setPadding(dp(16), dp(18), dp(16), 0);

        LinearLayout titleRow = row();
        titleRow.setGravity(Gravity.CENTER_VERTICAL);
        if (forConnect) {
            titleRow.addView(backButton(v -> showPublishScreen()));
        }
        TextView title = text("My Repositories", 28, true);
        LinearLayout.LayoutParams titleParams = weight();
        if (forConnect) {
            titleParams.leftMargin = dp(12);
        }
        title.setLayoutParams(titleParams);
        titleRow.addView(title);
        repoTotalView = text("", 14, false);
        repoTotalView.setTextColor(Palette.muted);
        titleRow.addView(repoTotalView);
        body.addView(titleRow);

        // Search box.
        LinearLayout searchBox = row();
        searchBox.setGravity(Gravity.CENTER_VERTICAL);
        searchBox.setBackground(cardBg(14, Palette.card, Palette.border));
        searchBox.setPadding(dp(14), 0, dp(8), 0);
        LinearLayout.LayoutParams searchParams = matchWrap();
        searchParams.topMargin = dp(16);
        searchBox.setLayoutParams(searchParams);
        searchBox.addView(new IconView(this, IconView.SEARCH, Palette.primary, dp(20)));
        EditText search = new EditText(this);
        search.setHint("Find a repository by name or topic…");
        search.setHintTextColor(Palette.muted);
        search.setTextColor(Palette.text);
        search.setTextSize(15);
        search.setSingleLine(true);
        search.setBackgroundColor(0);
        search.setPadding(dp(10), dp(14), dp(6), dp(14));
        search.setLayoutParams(weight());
        search.setText(repoQuery);
        search.setSelection(repoQuery.length());
        search.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void afterTextChanged(Editable s) {
                repoQuery = s.toString();
                renderRepos();
            }
        });
        searchBox.addView(search);
        body.addView(searchBox);

        repoChipsRow = row();
        LinearLayout.LayoutParams chipsParams = matchWrap();
        chipsParams.topMargin = dp(14);
        repoChipsRow.setLayoutParams(chipsParams);
        body.addView(repoChipsRow);
        root.addView(body);

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        repoListBox = column();
        repoListBox.setPadding(dp(16), dp(14), dp(16), dp(20));
        scroll.addView(repoListBox);
        root.addView(scroll);

        root.addView(bottomNav("Repos"));
        setContentView(root);
        Anim.in(root);
        renderRepos();
        fetchAccount(false);
    }

    private void renderRepos() {
        if (screen != Screen.REPOS || repoListBox == null) {
            return;
        }
        repoTotalView.setText(reposLoaded ? repos.size() + " total" : "");

        repoChipsRow.removeAllViews();
        for (String chip : new String[]{"All", "Public", "Private", "Forks"}) {
            boolean selected = chip.equals(repoFilter);
            TextView chipView = pill(chip, selected ? Palette.onPrimary : Palette.muted,
                    selected ? Palette.primary : Palette.card);
            chipView.setTextSize(14);
            chipView.setTypeface(null, selected ? Typeface.BOLD : Typeface.NORMAL);
            chipView.setPadding(dp(18), dp(8), dp(18), dp(8));
            if (!selected) {
                chipView.setBackground(cardBg(20, Palette.card, Palette.border));
            }
            LinearLayout.LayoutParams chipParams = wrapWrap();
            chipParams.rightMargin = dp(8);
            chipView.setLayoutParams(chipParams);
            chipView.setOnClickListener(v -> {
                repoFilter = chip;
                renderRepos();
            });
            repoChipsRow.addView(chipView);
        }

        repoListBox.removeAllViews();
        if (!reposLoaded) {
            if (reposError != null) {
                TextView error = text(reposError, 14, false);
                error.setTextColor(Palette.error);
                repoListBox.addView(error);
                repoListBox.addView(smallAction(R.string.git_retry, v -> {
                    // Show the loading state while the retry
                    // runs; a fresh failure brings the error
                    // and this button back.
                    reposError = null;
                    renderRepos();
                    fetchAccount(true);
                }));
            } else {
                TextView loading = text(
                        getString(R.string.git_repos_loading), 14, false);
                loading.setTextColor(Palette.muted);
                repoListBox.addView(loading);
                for (int i = 0; i < 4; i++) {
                    repoListBox.addView(skeletonCard());
                }
            }
            return;
        }
        if (reposError != null) {
            // The list below is from the last good load; the
            // refresh failed, so say so and offer the retry
            // instead of silently showing stale repositories.
            TextView error = text(reposError, 14, false);
            error.setTextColor(Palette.error);
            repoListBox.addView(error);
            repoListBox.addView(smallAction(R.string.git_retry, v -> {
                reposError = null;
                renderRepos();
                fetchAccount(true);
            }));
        }
        String query = repoQuery.trim().toLowerCase(Locale.ROOT);
        int shown = 0;
        for (RepoInfo repo : repos) {
            if ("Public".equals(repoFilter) && (repo.priv || repo.fork)) {
                continue;
            }
            if ("Private".equals(repoFilter) && !repo.priv) {
                continue;
            }
            if ("Forks".equals(repoFilter) && !repo.fork) {
                continue;
            }
            if (!query.isEmpty()) {
                String haystack = (repo.fullName + " "
                        + (repo.description != null ? repo.description : "") + " "
                        + (repo.language != null ? repo.language : ""))
                        .toLowerCase(Locale.ROOT);
                if (!haystack.contains(query)) {
                    continue;
                }
            }
            repoListBox.addView(repoCard(repo));
            shown++;
        }
        if (shown == 0) {
            TextView empty = text(repos.isEmpty()
                    ? getString(R.string.git_no_repos)
                    : getString(R.string.git_repos_no_match), 14, false);
            empty.setTextColor(Palette.muted);
            repoListBox.addView(empty);
        }
    }

    private View skeletonCard() {
        LinearLayout card = column();
        card.setBackground(cardBg(16, Palette.card, Palette.border));
        card.setPadding(dp(18), dp(18), dp(18), dp(18));
        LinearLayout.LayoutParams params = matchWrap();
        params.topMargin = dp(12);
        card.setLayoutParams(params);
        card.addView(skeletonBar(150, 14));
        View second = skeletonBar(230, 11);
        LinearLayout.LayoutParams secondParams =
                new LinearLayout.LayoutParams(dp(230), dp(11));
        secondParams.topMargin = dp(12);
        second.setLayoutParams(secondParams);
        card.addView(second);
        return card;
    }

    private View skeletonBar(int widthDp, int heightDp) {
        View bar = new View(this);
        bar.setLayoutParams(new LinearLayout.LayoutParams(dp(widthDp), dp(heightDp)));
        bar.setBackground(cardBg(heightDp / 2, Palette.elevated, 0));
        return bar;
    }

    private View repoCard(RepoInfo repo) {
        LinearLayout card = column();
        card.setBackground(cardBg(16, Palette.card, Palette.border));
        card.setPadding(dp(18), dp(16), dp(18), dp(16));
        LinearLayout.LayoutParams params = matchWrap();
        params.bottomMargin = dp(12);
        card.setLayoutParams(params);

        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        TextView name = text(repo.name, 17, true);
        name.setTextColor(Palette.primary);
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        name.setLayoutParams(weight());
        head.addView(name);
        String label = repo.fork ? "Fork"
                : repo.priv ? getString(R.string.git_repo_private_pill)
                : getString(R.string.git_repo_public_pill);
        head.addView(pill(label, Palette.muted, Palette.elevated));
        card.addView(head);

        if (repo.description != null && !repo.description.trim().isEmpty()) {
            TextView desc = text(repo.description.trim(), 14, false);
            desc.setTextColor(Palette.muted);
            desc.setLineSpacing(0, 1.2f);
            desc.setMaxLines(2);
            desc.setEllipsize(android.text.TextUtils.TruncateAt.END);
            desc.setPadding(0, dp(8), 0, 0);
            card.addView(desc);
        }

        LinearLayout meta = row();
        meta.setGravity(Gravity.CENTER_VERTICAL);
        LinearLayout.LayoutParams metaParams = matchWrap();
        metaParams.topMargin = dp(14);
        meta.setLayoutParams(metaParams);
        if (repo.language != null && !repo.language.isEmpty()) {
            View dot = new View(this);
            GradientDrawable dotBg = new GradientDrawable();
            dotBg.setShape(GradientDrawable.OVAL);
            dotBg.setColor(languageColor(repo.language));
            dot.setBackground(dotBg);
            dot.setLayoutParams(new LinearLayout.LayoutParams(dp(10), dp(10)));
            meta.addView(dot);
            TextView language = text(repo.language, 13, false);
            language.setTextColor(Palette.muted);
            language.setPadding(dp(7), 0, dp(16), 0);
            meta.addView(language);
        }
        meta.addView(new IconView(this, IconView.STAR, Palette.warning, dp(15)));
        TextView stars = text(formatCount(repo.stars), 13, false);
        stars.setTextColor(Palette.muted);
        stars.setPadding(dp(5), 0, dp(16), 0);
        meta.addView(stars);
        meta.addView(new IconView(this, IconView.BRANCH, Palette.muted, dp(14)));
        TextView forks = text(formatCount(repo.forks), 13, false);
        forks.setTextColor(Palette.muted);
        forks.setPadding(dp(5), 0, 0, 0);
        meta.addView(forks);
        View spacer = new View(this);
        spacer.setLayoutParams(weight());
        meta.addView(spacer);
        String updated = relativeTime(repo.updatedAt);
        if (!updated.isEmpty()) {
            TextView updatedView = text("Updated " + updated, 13, false);
            updatedView.setTextColor(Palette.muted);
            meta.addView(updatedView);
        }
        card.addView(meta);

        card.setOnClickListener(v -> {
            if (repoPickForConnect) {
                showMain();
                connectRemote(repo.cloneUrl);
            } else {
                showMain();
                cloneUrl(repo.cloneUrl);
            }
        });
        return card;
    }

    private static int languageColor(String language) {
        switch (language) {
            case "Java": return 0xFFB07219;
            case "Kotlin": return 0xFFA97BFF;
            case "Xtend": case "Dart": return Palette.primary;
            case "Go": return 0xFF00ADD8;
            case "TypeScript": return 0xFF3178C6;
            case "JavaScript": return 0xFFF1E05A;
            case "Python": return 0xFF3572A5;
            case "Rust": return 0xFFDEA584;
            case "C": return 0xFF555555;
            case "C++": return 0xFFF34B7D;
            case "HTML": return 0xFFE34C26;
            case "CSS": return 0xFF663399;
            case "Shell": return 0xFF89E051;
            case "Ruby": return 0xFF701516;
            case "PHP": return 0xFF4F5D95;
            case "Swift": return 0xFFF05138;
            default: return Palette.muted;
        }
    }

    // ------------------------------------------------------------------
    // Diff screen
    // ------------------------------------------------------------------

    private void showDiff(ChangedFile file) {
        if (!GitBridge.isRepo(projectDir)) {
            showNotRepoDialog();
            return;
        }
        runGitCapture(new String[]{"git", "diff", file.path}, lines -> {
            screen = Screen.DIFF;
            buttons.clear();
            LinearLayout root = column();
            root.setBackgroundColor(Palette.bg);

            int added = 0;
            int removed = 0;
            for (String line : lines) {
                if (line.startsWith("+ ")) {
                    added++;
                } else if (line.startsWith("- ")) {
                    removed++;
                }
            }

            // Header: back, path with +N -N, hunk position + arrows.
            LinearLayout head = row();
            head.setGravity(Gravity.CENTER_VERTICAL);
            head.setBackgroundColor(Palette.card);
            head.setPadding(dp(12), dp(12), dp(12), dp(12));
            head.addView(backButton(v -> {
                showMain();
                refresh();
            }));
            LinearLayout titles = column();
            LinearLayout.LayoutParams titlesParams = weight();
            titlesParams.leftMargin = dp(12);
            titles.setLayoutParams(titlesParams);
            TextView path = text(file.path, 15, false);
            path.setTypeface(Typeface.MONOSPACE);
            path.setSingleLine(true);
            path.setEllipsize(android.text.TextUtils.TruncateAt.START);
            titles.addView(path);
            SpannableStringBuilder counts = new SpannableStringBuilder();
            counts.append("+" + added);
            counts.setSpan(new ForegroundColorSpan(Palette.success), 0, counts.length(),
                    Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            int start = counts.length();
            counts.append("  -" + removed);
            counts.setSpan(new ForegroundColorSpan(Palette.error), start, counts.length(),
                    Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            TextView countsView = text("", 13, true);
            countsView.setTypeface(Typeface.MONOSPACE, Typeface.BOLD);
            countsView.setText(counts);
            countsView.setPadding(0, dp(2), 0, 0);
            titles.addView(countsView);
            head.addView(titles);

            TextView hunkPos = text("", 14, false);
            hunkPos.setTextColor(Palette.muted);
            hunkPos.setPadding(dp(8), 0, dp(10), 0);
            head.addView(hunkPos);
            final List<View> hunks = new ArrayList<>();
            final int[] hunkIndex = {0};
            final ScrollView[] scrollRef = new ScrollView[1];
            head.addView(iconButton(IconView.CHEVRON_UP, Palette.text, v -> {
                if (!hunks.isEmpty()) {
                    hunkIndex[0] = Math.max(0, hunkIndex[0] - 1);
                    scrollToHunk(scrollRef[0], hunks.get(hunkIndex[0]));
                    hunkPos.setText((hunkIndex[0] + 1) + "/" + hunks.size());
                }
            }));
            View down = iconButton(IconView.CHEVRON_DOWN, Palette.text, v -> {
                if (!hunks.isEmpty()) {
                    hunkIndex[0] = Math.min(hunks.size() - 1, hunkIndex[0] + 1);
                    scrollToHunk(scrollRef[0], hunks.get(hunkIndex[0]));
                    hunkPos.setText((hunkIndex[0] + 1) + "/" + hunks.size());
                }
            });
            LinearLayout.LayoutParams downParams =
                    new LinearLayout.LayoutParams(dp(44), dp(44));
            downParams.leftMargin = dp(8);
            down.setLayoutParams(downParams);
            head.addView(down);
            root.addView(head);
            root.addView(divider());

            LinearLayout content = column();
            content.setMinimumWidth(getResources().getDisplayMetrics().widthPixels);
            boolean any = false;
            for (String line : lines) {
                if (line.startsWith("DIFFFILE") || line.equals("NODIFF")) {
                    continue;
                }
                any = true;
                View rowView = diffLine(line);
                if (line.startsWith("@@")) {
                    hunks.add(rowView);
                }
                content.addView(rowView);
            }
            if (!any) {
                TextView empty = text(getString(R.string.git_no_diff), 14, false);
                empty.setTextColor(Palette.muted);
                empty.setPadding(dp(16), dp(18), dp(16), dp(18));
                content.addView(empty);
            }
            hunkPos.setText(hunks.isEmpty() ? "" : "1/" + hunks.size());

            HorizontalScrollView hScroll = new HorizontalScrollView(this);
            hScroll.addView(content);
            ScrollView scroll = new ScrollView(this);
            scroll.setLayoutParams(new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
            scroll.addView(hScroll);
            scrollRef[0] = scroll;
            root.addView(scroll);

            // Bottom actions: discard the file, or stage it.
            LinearLayout actions = row();
            actions.setBackgroundColor(Palette.card);
            actions.setPadding(dp(16), dp(12), dp(16), dp(16));
            Button discard = new Button(this);
            discard.setText(R.string.git_discard);
            discard.setAllCaps(false);
            discard.setTextSize(15);
            discard.setTypeface(null, Typeface.BOLD);
            discard.setTextColor(Palette.error);
            discard.setBackground(cardBg(14, Palette.errorContainer, 0));
            discard.setLayoutParams(new LinearLayout.LayoutParams(0, dp(54), 1f));
            discard.setOnClickListener(v -> confirmDiscard(file.path, () -> {
                showMain();
                runGit(new String[]{"git", "discard", file.path}, true);
            }));
            buttons.add(discard);
            actions.addView(discard);

            boolean fullyStaged = file.staged() && !file.unstaged();
            Button stage = tealButton(fullyStaged ? "Staged" : "Stage file",
                    IconView.CHECK, v -> {
                        if (!fullyStaged) {
                            showMain();
                            runGit(new String[]{"git", "add", file.path}, true);
                        }
                    });
            LinearLayout.LayoutParams stageParams =
                    new LinearLayout.LayoutParams(0, dp(54), 1f);
            stageParams.leftMargin = dp(12);
            stage.setLayoutParams(stageParams);
            stage.setEnabled(!fullyStaged);
            if (fullyStaged) {
                stage.setAlpha(0.55f);
            }
            actions.addView(stage);
            root.addView(actions);
            setContentView(root);
        Anim.in(root);
        });
    }

    private void scrollToHunk(ScrollView scroll, View hunk) {
        if (scroll != null && hunk != null) {
            scroll.smoothScrollTo(0, Math.max(0, hunk.getTop() - dp(8)));
        }
    }

    private View diffLine(String line) {
        TextView view = text("", 12, false);
        view.setTypeface(Typeface.MONOSPACE);
        view.setPadding(dp(12), dp(3), dp(16), dp(3));
        view.setSingleLine(true);
        if (line.equals("BINARY")) {
            view.setText(getString(R.string.git_binary_diff));
            view.setTextColor(Palette.muted);
        } else if (line.startsWith("@@")) {
            view.setText(line);
            view.setTextColor(Palette.info);
            view.setBackgroundColor(Palette.card);
            view.setPadding(dp(12), dp(7), dp(16), dp(7));
        } else if (line.startsWith("...")) {
            view.setText(line);
            view.setTextColor(Palette.muted);
        } else if (line.length() > 2 && (line.charAt(0) == '+'
                || line.charAt(0) == '-' || line.charAt(0) == ' ')) {
            char kind = line.charAt(0);
            String[] parts = line.substring(2).split(" ", kind == ' ' ? 3 : 2);
            String gutter;
            String code;
            if (kind == ' ' && parts.length >= 2) {
                gutter = String.format(Locale.ROOT, "%4s %4s   ",
                        parts[0], parts[1]);
                code = parts.length == 3 ? parts[2] : "";
            } else if (kind != ' ' && parts.length >= 1) {
                gutter = kind == '+'
                        ? String.format(Locale.ROOT, "%4s %4s + ", "", parts[0])
                        : String.format(Locale.ROOT, "%4s %4s - ", parts[0], "");
                code = parts.length == 2 ? parts[1] : "";
            } else {
                gutter = "";
                code = line;
            }
            SpannableStringBuilder sb = new SpannableStringBuilder();
            sb.append(gutter);
            sb.setSpan(new ForegroundColorSpan(
                            kind == '+' ? Palette.success : kind == '-' ? Palette.error : Palette.muted),
                    0, gutter.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            sb.append(code);
            view.setText(sb);
            view.setTextColor(kind == '+' ? Palette.success
                    : kind == '-' ? Palette.error : Palette.text);
            if (kind == '+') {
                view.setBackgroundColor(Palette.successContainer);
            } else if (kind == '-') {
                view.setBackgroundColor(Palette.errorContainer);
            }
        } else {
            view.setText(line);
            view.setTextColor(Palette.muted);
        }
        return view;
    }

    // ------------------------------------------------------------------
    // Commit screen
    // ------------------------------------------------------------------

    private void openCommitScreen() {
        if (accountMode) {
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            showNotRepoDialog();
            return;
        }
        if (statusLoaded && stagedCount == 0 && changesCount == 0) {
            Toasts.show(this, R.string.git_clean, Toast.LENGTH_SHORT);
            return;
        }
        if (commitSummaryDraft == null) {
            String[] parts = commitDraft.trim().split("\n\n", 2);
            commitSummaryDraft = parts[0].replace('\n', ' ').trim();
            commitDescDraft = parts.length > 1 ? parts[1].trim() : "";
        }
        showCommitScreen();
    }

    private void showCommitScreen() {
        screen = Screen.COMMIT;
        buttons.clear();
        LinearLayout root = column();
        root.setBackgroundColor(Palette.bg);
        root.addView(subHeader("Commit Changes",
                stagedCount + " staged", Palette.primary));
        root.addView(divider());

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = column();
        body.setPadding(dp(16), dp(18), dp(16), dp(20));
        scroll.addView(body);
        root.addView(scroll);

        TextView label = text("Staged & Unstaged Files", 14, false);
        label.setTextColor(Palette.muted);
        label.setPadding(0, 0, 0, dp(10));
        body.addView(label);

        if (changedFiles.isEmpty()) {
            TextView clean = text(getString(R.string.git_clean), 14, false);
            clean.setTextColor(Palette.muted);
            body.addView(clean);
        } else {
            LinearLayout card = column();
            card.setBackground(cardBg(16, Palette.card, Palette.border));
            card.setClipToOutline(true);
            for (int i = 0; i < changedFiles.size(); i++) {
                if (i > 0) {
                    card.addView(divider());
                }
                card.addView(commitFileRow(changedFiles.get(i)));
            }
            body.addView(card);
        }

        // Summary + extended description in one card.
        LinearLayout messageCard = column();
        messageCard.setBackground(cardBg(16, Palette.card, Palette.border));
        messageCard.setPadding(dp(16), dp(16), dp(16), dp(16));
        LinearLayout.LayoutParams messageParams = matchWrap();
        messageParams.topMargin = dp(16);
        messageCard.setLayoutParams(messageParams);
        TextView summaryLabel = text("Commit Summary", 14, false);
        summaryLabel.setTextColor(Palette.muted);
        messageCard.addView(summaryLabel);
        EditText summary = field("What changed?", false);
        summary.setBackground(cardBg(12, Palette.elevated, 0));
        LinearLayout.LayoutParams summaryParams = matchWrap();
        summaryParams.topMargin = dp(8);
        summary.setLayoutParams(summaryParams);
        summary.setText(commitSummaryDraft);
        summary.addTextChangedListener(simpleWatcher(
                s -> commitSummaryDraft = s));
        messageCard.addView(summary);
        TextView descLabel = text("Extended Description", 14, false);
        descLabel.setTextColor(Palette.muted);
        descLabel.setPadding(0, dp(16), 0, 0);
        messageCard.addView(descLabel);
        EditText description = field("More detail (optional)", true);
        description.setBackground(cardBg(12, Palette.elevated, 0));
        description.setMinHeight(dp(88));
        description.setGravity(Gravity.TOP | Gravity.START);
        LinearLayout.LayoutParams descParams = matchWrap();
        descParams.topMargin = dp(8);
        description.setLayoutParams(descParams);
        description.setText(commitDescDraft);
        description.addTextChangedListener(simpleWatcher(
                s -> commitDescDraft = s));
        messageCard.addView(description);
        body.addView(messageCard);

        // Author, exactly as the CLI will write it.
        if (GitHubAccount.isConnected(this)) {
            String login = GitHubAccount.user(this);
            LinearLayout authorCard = row();
            authorCard.setGravity(Gravity.CENTER_VERTICAL);
            authorCard.setBackground(cardBg(16, Palette.card, Palette.border));
            authorCard.setPadding(dp(16), dp(16), dp(16), dp(16));
            LinearLayout.LayoutParams authorParams = matchWrap();
            authorParams.topMargin = dp(16);
            authorCard.setLayoutParams(authorParams);
            TextView authorLabel = text("Author", 14, false);
            authorLabel.setTextColor(Palette.muted);
            authorLabel.setLayoutParams(weight());
            authorCard.addView(authorLabel);
            TextView author = text(login + " <" + login
                    + "@users.noreply.github.com>", 12, false);
            author.setTypeface(Typeface.MONOSPACE);
            author.setSingleLine(true);
            author.setEllipsize(android.text.TextUtils.TruncateAt.END);
            authorCard.addView(author);
            body.addView(authorCard);
        }

        LinearLayout actions = row();
        LinearLayout.LayoutParams actionsParams = matchWrap();
        actionsParams.topMargin = dp(18);
        actions.setLayoutParams(actionsParams);
        Button commit = darkButtonWithIcon("Commit", IconView.CHECK,
                v -> doCommitFromScreen(summary, false));
        commit.setLayoutParams(new LinearLayout.LayoutParams(0, dp(56), 1f));
        actions.addView(commit);
        Button commitPush = tealButton("Commit & Push", IconView.CLOUD,
                v -> doCommitFromScreen(summary, true));
        LinearLayout.LayoutParams pushParams =
                new LinearLayout.LayoutParams(0, dp(56), 1f);
        pushParams.leftMargin = dp(12);
        commitPush.setLayoutParams(pushParams);
        actions.addView(commitPush);
        body.addView(actions);

        setContentView(root);
        Anim.in(root);
        setBusy(busy);
    }

    private View commitFileRow(ChangedFile file) {
        LinearLayout row = row();
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(16), dp(14), dp(14), dp(14));
        // Checkbox: teal with a tick when staged, dark when not.
        FrameLayout box = new FrameLayout(this);
        box.setLayoutParams(new LinearLayout.LayoutParams(dp(24), dp(24)));
        box.setBackground(cardBg(6, file.staged() ? Palette.primary : Palette.elevated, 0));
        if (file.staged()) {
            IconView tick = new IconView(this, IconView.CHECK, Palette.onPrimary, dp(16));
            FrameLayout.LayoutParams tickParams =
                    new FrameLayout.LayoutParams(dp(16), dp(16));
            tickParams.gravity = Gravity.CENTER;
            tick.setLayoutParams(tickParams);
            box.addView(tick);
        }
        row.addView(box);
        TextView name = text(file.path, 13, false);
        name.setTypeface(Typeface.MONOSPACE);
        name.setTextColor(file.staged() ? Palette.text : Palette.muted);
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        LinearLayout.LayoutParams nameParams = weight();
        nameParams.leftMargin = dp(12);
        name.setLayoutParams(nameParams);
        row.addView(name);
        char badge = file.badge();
        TextView badgeView = pill(String.valueOf(badge),
                badgeColor(badge), badgeBg(badge));
        badgeView.setTypeface(Typeface.MONOSPACE, Typeface.BOLD);
        badgeView.setPadding(dp(9), dp(3), dp(9), dp(3));
        row.addView(badgeView);
        row.setOnClickListener(v -> {
            if (busy) {
                Toasts.show(this, R.string.git_running,
                        Toast.LENGTH_SHORT);
                return;
            }
            // Toggling stages / unstages for real, then the
            // screen re-reads the status.
            String[] args = file.staged() && !file.unstaged()
                    ? new String[]{"git", "unstage", file.path}
                    : new String[]{"git", "add", file.path};
            runGit(args, false, () -> {
                int generation = ++refreshGeneration;
                loadStatus(generation, this::showCommitScreen);
            });
        });
        return row;
    }

    private void doCommitFromScreen(EditText summary, boolean pushAfter) {
        String message = commitSummaryDraft == null
                ? "" : commitSummaryDraft.trim();
        if (message.isEmpty()) {
            summary.setError(getString(R.string.git_commit_empty));
            summary.requestFocus();
            return;
        }
        summary.setError(null);
        if (!commitDescDraft.trim().isEmpty()) {
            message = message + "\n\n" + commitDescDraft.trim();
        }
        final String fullMessage = message;
        showMain();
        runGit(new String[]{"git", "commit", "-m", fullMessage}, true, () -> {
            commitDraft = "";
            commitSummaryDraft = null;
            commitDescDraft = "";
            if (commitInput != null) {
                commitInput.setText("");
            }
            if (pushAfter) {
                runGit(new String[]{"git", "push"}, true);
            }
        });
    }

    // ------------------------------------------------------------------
    // Publish screen
    // ------------------------------------------------------------------

    private void openPublishScreen() {
        if (accountMode) {
            return;
        }
        if (!GitHubAccount.isConnected(this)) {
            askConnect();
            return;
        }
        if (!commitsKnown) {
            refresh();
            Toasts.show(this, R.string.git_loading,
                    Toast.LENGTH_SHORT);
            return;
        }
        // No commits yet is fine: publish stages and commits
        // everything automatically, like VS Code.
        showPublishScreen();
    }

    private void showPublishScreen() {
        screen = Screen.PUBLISH;
        buttons.clear();
        LinearLayout root = column();
        root.setBackgroundColor(Palette.bg);
        root.addView(subHeader("Publish to GitHub", null, 0));
        root.addView(divider());

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = column();
        body.setPadding(dp(16), dp(18), dp(16), dp(20));
        scroll.addView(body);
        root.addView(scroll);

        // Account card.
        LinearLayout accountCard = row();
        accountCard.setGravity(Gravity.CENTER_VERTICAL);
        accountCard.setBackground(cardBg(16, Palette.card, Palette.border));
        accountCard.setPadding(dp(16), dp(14), dp(16), dp(14));
        AvatarView avatar = new AvatarView(this);
        avatar.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        String login = GitHubAccount.user(this);
        avatar.setAvatar(avatarBitmap,
                login != null && !login.isEmpty() ? login.substring(0, 1) : "G");
        accountCard.addView(avatar);
        LinearLayout names = column();
        names.setPadding(dp(12), 0, 0, 0);
        names.setLayoutParams(weight());
        TextView loginView = text(login != null ? "@" + login : "", 16, true);
        names.addView(loginView);
        TextView sub = text("Personal GitHub Account", 13, false);
        sub.setTextColor(Palette.muted);
        sub.setPadding(0, dp(2), 0, 0);
        names.addView(sub);
        accountCard.addView(names);
        accountCard.addView(new IconView(this, IconView.CHEVRON_DOWN, Palette.muted, dp(20)));
        accountCard.setOnClickListener(v -> accountTapped());
        body.addView(accountCard);

        // Name + description card.
        LinearLayout formCard = column();
        formCard.setBackground(cardBg(16, Palette.card, Palette.border));
        formCard.setPadding(dp(16), dp(16), dp(16), dp(16));
        LinearLayout.LayoutParams formParams = matchWrap();
        formParams.topMargin = dp(16);
        formCard.setLayoutParams(formParams);
        TextView nameLabel = text("Repository Name", 14, false);
        nameLabel.setTextColor(Palette.muted);
        formCard.addView(nameLabel);
        EditText nameInput = field(getString(R.string.git_repo_name_hint), false);
        nameInput.setTypeface(Typeface.MONOSPACE);
        nameInput.setBackground(cardBg(12, Palette.elevated, 0));
        LinearLayout.LayoutParams nameParams = matchWrap();
        nameParams.topMargin = dp(8);
        nameInput.setLayoutParams(nameParams);
        nameInput.setText(projectDir.getName());
        formCard.addView(nameInput);
        TextView descLabel = text("Description", 14, false);
        descLabel.setTextColor(Palette.muted);
        descLabel.setPadding(0, dp(16), 0, 0);
        formCard.addView(descLabel);
        EditText descInput = field("What is this project? (optional)", true);
        descInput.setBackground(cardBg(12, Palette.elevated, 0));
        descInput.setMinHeight(dp(76));
        descInput.setGravity(Gravity.TOP | Gravity.START);
        LinearLayout.LayoutParams descParams = matchWrap();
        descParams.topMargin = dp(8);
        descInput.setLayoutParams(descParams);
        formCard.addView(descInput);
        body.addView(formCard);

        // Private toggle card.
        LinearLayout privateCard = row();
        privateCard.setGravity(Gravity.CENTER_VERTICAL);
        privateCard.setBackground(cardBg(16, Palette.card, Palette.border));
        privateCard.setPadding(dp(16), dp(16), dp(16), dp(16));
        LinearLayout.LayoutParams privateParams = matchWrap();
        privateParams.topMargin = dp(16);
        privateCard.setLayoutParams(privateParams);
        privateCard.addView(new IconView(this, IconView.LOCK, Palette.primary, dp(22)));
        LinearLayout privateTexts = column();
        LinearLayout.LayoutParams privateTextParams = weight();
        privateTextParams.leftMargin = dp(12);
        privateTexts.setLayoutParams(privateTextParams);
        privateTexts.addView(text("Private Repository", 16, false));
        TextView privateSub = text("Only you and invited collaborators",
                13, false);
        privateSub.setTextColor(Palette.muted);
        privateSub.setPadding(0, dp(2), 0, 0);
        privateTexts.addView(privateSub);
        privateCard.addView(privateTexts);
        Switch privateSwitch = new Switch(this);
        privateSwitch.setChecked(true);
        privateSwitch.setShowText(false);
        android.content.res.ColorStateList trackColors =
                new android.content.res.ColorStateList(
                        new int[][]{{android.R.attr.state_checked}, {}},
                        new int[]{Palette.primary, Palette.elevated});
        privateSwitch.setTrackTintList(trackColors);
        android.content.res.ColorStateList thumbColors =
                new android.content.res.ColorStateList(
                        new int[][]{{android.R.attr.state_checked}, {}},
                        new int[]{Palette.onPrimary, Palette.muted});
        privateSwitch.setThumbTintList(thumbColors);
        privateCard.addView(privateSwitch);
        privateCard.setOnClickListener(
                v -> privateSwitch.setChecked(!privateSwitch.isChecked()));
        body.addView(privateCard);

        Button publish = tealButton("Publish to GitHub", IconView.UPLOAD, v -> {
            String name = nameInput.getText().toString().trim();
            if (!GitBridge.isValidRepoName(name)) {
                nameInput.setError(getString(R.string.git_repo_name_invalid));
                nameInput.requestFocus();
                return;
            }
            nameInput.setError(null);
            String description = descInput.getText().toString();
            boolean priv = privateSwitch.isChecked();
            showMain();
            Runnable doPublish = () -> runGit(new String[]{"git", "publish",
                    "--name", name, "--private=" + priv}, true,
                    () -> patchRepoDescription(name, description));
            if (!GitBridge.isRepo(projectDir)) {
                runGit(new String[]{"git", "init"}, false, doPublish);
            } else {
                doPublish.run();
            }
        });
        LinearLayout.LayoutParams publishParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(56));
        publishParams.topMargin = dp(18);
        publish.setLayoutParams(publishParams);
        body.addView(publish);

        Button existing = darkButton(
                getString(R.string.git_publish_existing),
                v -> connectExistingMenu());
        LinearLayout.LayoutParams existingParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
        existingParams.topMargin = dp(12);
        existing.setLayoutParams(existingParams);
        body.addView(existing);

        setContentView(root);
        Anim.in(root);
        setBusy(busy);
    }

    private void connectExistingMenu() {
        Dialogs.showList(this, getString(R.string.git_publish_existing),
                java.util.Arrays.asList(
                        getString(R.string.git_my_repos),
                        getString(R.string.git_connect_existing_url)),
                which -> {
                    if (which == 0) {
                        showRepos(true);
                    } else {
                        Dialogs.showTextInput(this,
                                R.string.git_connect_existing_url,
                                R.string.git_clone_hint, null,
                                text -> GitBridge.hasEmbeddedCredentials(text)
                                        ? getString(R.string.git_url_credentials)
                                        : GitBridge.isCloneInput(text)
                                        ? null
                                        : getString(R.string.git_clone_invalid),
                                url -> {
                                    showMain();
                                    connectRemote(url);
                                });
                    }
                });
    }

    private void connectRemote(String url) {
        if (accountMode) {
            return;
        }
        // Save the normalised https URL, never the shorthand or
        // SSH form as typed, and never a credential URL.
        String normalized = GitBridge.normalizeRemoteUrl(url);
        if (normalized == null) {
            Toasts.show(this, GitBridge.hasEmbeddedCredentials(url)
                    ? R.string.git_url_credentials
                    : R.string.git_clone_invalid, Toast.LENGTH_LONG);
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            runGit(new String[]{"git", "init"}, false,
                    () -> runGit(new String[]{"git", "remote", normalized}, true));
        } else {
            runGit(new String[]{"git", "remote", normalized}, true);
        }
    }

    // ------------------------------------------------------------------
    // Branches screen
    // ------------------------------------------------------------------

    private static final class BranchInfo {
        String name;
        boolean current;
        boolean remote;
        long timeMillis;
    }

    private void showBranches() {
        if (accountMode || busy) {
            return;
        }
        if (!GitBridge.isRepo(projectDir)) {
            showNotRepoDialog();
            return;
        }
        runGitCapture(new String[]{"git", "branch"}, lines -> {
            List<BranchInfo> branches = new ArrayList<>();
            for (String line : lines) {
                if (line.startsWith("BRANCHLINE ")) {
                    String rest = line.substring(11).trim();
                    BranchInfo branch = new BranchInfo();
                    branch.current = rest.startsWith("*");
                    branch.name = rest.replace("* ", "").trim();
                    branch.timeMillis = branchTime(branch.name, false);
                    branches.add(branch);
                }
            }
            branches.addAll(remoteBranches(branches));
            showBranchScreen(branches, "");
        });
    }

    /** Remote branches from .git refs (the CLI lists local only). */
    private List<BranchInfo> remoteBranches(List<BranchInfo> local) {
        List<BranchInfo> result = new ArrayList<>();
        File gitDir = findGitDir(projectDir);
        if (gitDir == null) {
            return result;
        }
        java.util.Set<String> names = new java.util.TreeSet<>();
        File refsDir = new File(gitDir, "refs/remotes/origin");
        collectRefNames(refsDir, "", names);
        File packed = new File(gitDir, "packed-refs");
        if (packed.isFile()) {
            try {
                String text = new String(FileIo.readFileBytes(packed), StandardCharsets.UTF_8);
                for (String line : text.split("\n")) {
                    int space = line.indexOf(' ');
                    if (space > 0) {
                        String ref = line.substring(space + 1).trim();
                        if (ref.startsWith("refs/remotes/origin/")) {
                            names.add(ref.substring("refs/remotes/origin/".length()));
                        }
                    }
                }
            } catch (Exception ignored) {
                // Loose refs above still count.
            }
        }
        names.remove("HEAD");
        for (String name : names) {
            BranchInfo branch = new BranchInfo();
            branch.name = "origin/" + name;
            branch.remote = true;
            branch.timeMillis = branchTime(name, true);
            result.add(branch);
        }
        return result;
    }

    private void collectRefNames(File dir, String prefix,
                                 java.util.Set<String> names) {
        File[] files = dir.listFiles();
        if (files == null) {
            return;
        }
        for (File file : files) {
            String name = prefix.isEmpty() ? file.getName()
                    : prefix + "/" + file.getName();
            if (file.isDirectory()) {
                collectRefNames(file, name, names);
            } else {
                names.add(name);
            }
        }
    }

    private File findGitDir(File dir) {
        File current = dir;
        while (current != null) {
            File git = new File(current, ".git");
            if (git.isDirectory()) {
                return git;
            }
            if (git.isFile()) {
                try {
                    String text = new String(FileIo.readFileBytes(git), StandardCharsets.UTF_8).trim();
                    if (text.startsWith("gitdir:")) {
                        String path = text.substring(7).trim();
                        File target = new File(path);
                        return target.isAbsolute() ? target
                                : new File(current, path);
                    }
                } catch (Exception ignored) {
                    return null;
                }
            }
            current = current.getParentFile();
        }
        return null;
    }

    /** Last reflog time for a branch, or the ref file's mtime. */
    private long branchTime(String name, boolean remote) {
        File gitDir = findGitDir(projectDir);
        if (gitDir == null) {
            return 0;
        }
        String refPath = remote ? "refs/remotes/origin/" + name
                : "refs/heads/" + name;
        File log = new File(gitDir, "logs/" + refPath);
        if (log.isFile()) {
            try {
                String logText = new String(FileIo.readFileBytes(log),
                        StandardCharsets.UTF_8);
                List<String> lines = java.util.Arrays.asList(
                        logText.split("\n"));
                if (!lines.isEmpty()) {
                    String last = lines.get(lines.size() - 1);
                    int gt = last.indexOf('>');
                    if (gt >= 0) {
                        String[] parts = last.substring(gt + 1).trim().split(" ");
                        if (parts.length > 0) {
                            return Long.parseLong(parts[0]) * 1000;
                        }
                    }
                }
            } catch (Exception ignored) {
                // Fall through to mtime.
            }
        }
        File ref = new File(gitDir, refPath);
        return ref.isFile() ? ref.lastModified() : 0;
    }

    private void showBranchScreen(List<BranchInfo> branches, String query) {
        screen = Screen.BRANCHES;
        buttons.clear();
        LinearLayout root = column();
        root.setBackgroundColor(Palette.bg);

        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        head.setBackgroundColor(Palette.card);
        head.setPadding(dp(12), dp(12), dp(12), dp(12));
        head.addView(backButton(v -> {
            showMain();
            refresh();
        }));
        TextView title = text("Branches", 20, true);
        LinearLayout.LayoutParams titleParams = weight();
        titleParams.leftMargin = dp(12);
        title.setLayoutParams(titleParams);
        head.addView(title);
        Button newBranch = tealButton("New Branch", IconView.PLUS,
                v -> askNewBranch());
        newBranch.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, dp(42)));
        newBranch.setPadding(dp(16), 0, dp(16), 0);
        head.addView(newBranch);
        root.addView(head);
        root.addView(divider());

        ScrollView scroll = new ScrollView(this);
        scroll.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        LinearLayout body = column();
        body.setPadding(dp(16), dp(16), dp(16), dp(20));
        scroll.addView(body);
        root.addView(scroll);

        LinearLayout searchBox = row();
        searchBox.setGravity(Gravity.CENTER_VERTICAL);
        searchBox.setBackground(cardBg(14, Palette.card, Palette.border));
        searchBox.setPadding(dp(14), 0, dp(8), 0);
        searchBox.addView(new IconView(this, IconView.SEARCH, Palette.muted, dp(20)));
        EditText search = new EditText(this);
        search.setHint("Filter local or remote branches…");
        search.setHintTextColor(Palette.muted);
        search.setTextColor(Palette.text);
        search.setTextSize(15);
        search.setSingleLine(true);
        search.setBackgroundColor(0);
        search.setPadding(dp(10), dp(14), dp(6), dp(14));
        search.setLayoutParams(weight());
        search.setText(query);
        search.setSelection(query.length());
        searchBox.addView(search);
        body.addView(searchBox);

        LinearLayout listBox = column();
        body.addView(listBox);
        search.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void afterTextChanged(Editable s) {
                renderBranchList(listBox, branches,
                        s.toString().trim().toLowerCase(Locale.ROOT));
            }
        });
        renderBranchList(listBox, branches,
                query.trim().toLowerCase(Locale.ROOT));

        setContentView(root);
        Anim.in(root);
        setBusy(busy);
    }

    private void renderBranchList(LinearLayout listBox,
                                  List<BranchInfo> branches, String query) {
        listBox.removeAllViews();
        BranchInfo current = null;
        List<BranchInfo> local = new ArrayList<>();
        List<BranchInfo> remote = new ArrayList<>();
        for (BranchInfo branch : branches) {
            if (!query.isEmpty()
                    && !branch.name.toLowerCase(Locale.ROOT).contains(query)) {
                continue;
            }
            if (branch.current) {
                current = branch;
            } else if (branch.remote) {
                remote.add(branch);
            } else {
                local.add(branch);
            }
        }

        if (current != null) {
            listBox.addView(branchSectionLabel("Current Branch"));
            LinearLayout card = row();
            card.setGravity(Gravity.CENTER_VERTICAL);
            card.setBackground(cardBg(14, Palette.primaryContainer, Palette.primary));
            card.setPadding(dp(16), dp(16), dp(16), dp(16));
            card.addView(new IconView(this, IconView.BRANCH, Palette.primary, dp(20)));
            TextView name = text(current.name, 15, false);
            name.setTypeface(Typeface.MONOSPACE);
            name.setTextColor(Palette.primary);
            LinearLayout.LayoutParams nameParams = weight();
            nameParams.leftMargin = dp(12);
            name.setLayoutParams(nameParams);
            card.addView(name);
            String when = relativeTime(current.timeMillis);
            if (!when.isEmpty()) {
                TextView whenView = text(when, 13, false);
                whenView.setTextColor(Palette.primary);
                card.addView(whenView);
            }
            listBox.addView(card);
        }
        if (!local.isEmpty()) {
            listBox.addView(branchSectionLabel("Local Branches"));
            listBox.addView(branchCard(local, "Checkout"));
        }
        if (!remote.isEmpty()) {
            listBox.addView(branchSectionLabel("Remote (origin)"));
            listBox.addView(branchCard(remote, "Track"));
        }
        if (current == null && local.isEmpty() && remote.isEmpty()) {
            TextView empty = text("No branch matches that name.", 14, false);
            empty.setTextColor(Palette.muted);
            empty.setPadding(0, dp(18), 0, 0);
            listBox.addView(empty);
        }
    }

    private TextView branchSectionLabel(String label) {
        TextView view = text(label, 14, false);
        view.setTextColor(Palette.muted);
        view.setPadding(0, dp(20), 0, dp(10));
        return view;
    }

    private View branchCard(List<BranchInfo> branches, String actionLabel) {
        LinearLayout card = column();
        card.setBackground(cardBg(16, Palette.card, Palette.border));
        card.setClipToOutline(true);
        for (int i = 0; i < branches.size(); i++) {
            if (i > 0) {
                card.addView(divider());
            }
            BranchInfo branch = branches.get(i);
            LinearLayout row = row();
            row.setGravity(Gravity.CENTER_VERTICAL);
            row.setPadding(dp(16), dp(14), dp(14), dp(14));
            LinearLayout texts = column();
            texts.setLayoutParams(weight());
            TextView name = text(branch.name, 15, false);
            name.setTypeface(Typeface.MONOSPACE);
            name.setSingleLine(true);
            name.setEllipsize(android.text.TextUtils.TruncateAt.END);
            texts.addView(name);
            String when = relativeTime(branch.timeMillis);
            if (!when.isEmpty()) {
                TextView whenView = text(when, 13, false);
                whenView.setTextColor(Palette.muted);
                whenView.setPadding(0, dp(3), 0, 0);
                texts.addView(whenView);
            }
            row.addView(texts);
            TextView action = pill(actionLabel,
                    branch.remote ? Palette.text : Palette.primary, Palette.elevated);
            action.setTextSize(14);
            action.setPadding(dp(16), dp(8), dp(16), dp(8));
            String checkoutName = branch.remote
                    ? branch.name.substring("origin/".length()) : branch.name;
            action.setOnClickListener(v -> {
                showMain();
                runGit(new String[]{"git", "checkout", checkoutName}, true);
            });
            row.addView(action);
            card.addView(row);
        }
        return card;
    }

    private void askNewBranch() {
        if (!GitBridge.isRepo(projectDir)) {
            showNotRepoDialog();
            return;
        }
        Dialogs.showTextInput(this, R.string.git_branch_new, R.string.git_branch_hint,
                null,
                text -> GitBridge.isValidBranchName(text)
                        ? null : getString(R.string.git_branch_invalid),
                name -> {
                    showMain();
                    runGit(new String[]{"git", "branch-create", name.trim()}, true);
                });
    }

    // ------------------------------------------------------------------
    // Sign-in
    // ------------------------------------------------------------------

    /**
     * Connect: device sign-in is the main path (short code, approve
     * in the browser, no token to copy). Pasting a personal access
     * token stays as a quiet fallback.
     */
    private void askConnect() {
        LinearLayout box = column();
        int pad = dp(20);
        box.setPadding(pad, dp(8), pad, 0);
        TextView help = text(getString(R.string.git_signin_help), 14, false);
        help.setTextColor(Palette.muted);
        box.addView(help);
        Button signIn = tealButton(getString(R.string.git_signin), 0, null);
        LinearLayout.LayoutParams signInParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
        signInParams.topMargin = dp(16);
        signIn.setLayoutParams(signInParams);
        box.addView(signIn);
        Button useToken = new Button(this);
        useToken.setText(R.string.git_use_token);
        useToken.setAllCaps(false);
        useToken.setBackgroundColor(0);
        useToken.setTextColor(Palette.primary);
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
            Toasts.show(this, R.string.git_running, Toast.LENGTH_SHORT);
            return;
        }
        setBusy(true);

        LinearLayout box = column();
        box.setGravity(Gravity.CENTER_HORIZONTAL);
        int pad = dp(20);
        box.setPadding(pad, dp(8), pad, 0);
        TextView codeView = text(getString(R.string.git_signin_getting_code), 16, false);
        codeView.setGravity(Gravity.CENTER);
        codeView.setTypeface(Typeface.MONOSPACE);
        codeView.setBackground(Dialogs.codeBox(this));
        codeView.setPadding(dp(16), dp(14), dp(16), dp(14));
        box.addView(codeView, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT));
        Button copyCode = new Button(this);
        copyCode.setText(R.string.git_signin_copy_code);
        copyCode.setAllCaps(false);
        copyCode.setBackgroundColor(0);
        copyCode.setTextColor(Palette.primary);
        copyCode.setEnabled(false);
        box.addView(copyCode);
        TextView help = text(getString(R.string.git_signin_code_help), 14, false);
        help.setTextColor(Palette.muted);
        help.setGravity(Gravity.CENTER);
        help.setPadding(0, dp(10), 0, 0);
        box.addView(help);
        TextView waiting = text("", 13, false);
        waiting.setTextColor(Palette.muted);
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
                        Toasts.show(this, verifyUrl[0],
                                Toast.LENGTH_LONG);
                    }
                }
            });
        });
        dialog.show();

        new Thread(() -> {
            String token = null;
            String refresh = null;
            long expiry = 0;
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
                                    View.OnClickListener copy = v -> copyText(userCode);
                                    codeView.setOnClickListener(copy);
                                    copyCode.setOnClickListener(copy);
                                    copyCode.setEnabled(true);
                                    codeView.setTextSize(36);
                                    codeView.setTypeface(Typeface.MONOSPACE,
                                            Typeface.BOLD);
                                    codeView.setLetterSpacing(0.15f);
                                    codeView.setTextColor(Palette.primary);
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
                        } else if (line.startsWith("REFRESH ")) {
                            String[] parts = line.substring(8).trim().split(" ");
                            refresh = parts[0];
                            if (parts.length > 1) {
                                try {
                                    expiry = Long.parseLong(parts[1]) * 1000;
                                } catch (NumberFormatException ignored) {
                                }
                            }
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
            final String finalRefresh = refresh;
            final long finalExpiry = expiry;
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
                    verifyAndConnect(finalToken, finalRefresh, finalExpiry);
                } else {
                    setOutput(errorText.isEmpty()
                            ? getString(R.string.git_connect_failed) : errorText);
                    Toasts.show(this, R.string.git_connect_failed,
                            Toast.LENGTH_LONG);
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
        input.setSingleLine(true);
        input.setTextColor(Palette.text);
        input.setHintTextColor(Palette.muted);
        input.setBackground(cardBg(14, Palette.elevated, Palette.primary));
        input.setPadding(dp(16), dp(14), dp(16), dp(14));
        LinearLayout box = column();
        box.setPadding(dp(20), dp(8), dp(20), 0);
        box.addView(input);
        new AlertDialog.Builder(this)
                .setTitle(R.string.git_connect_title)
                .setMessage(R.string.git_connect_help)
                .setView(box)
                .setPositiveButton(R.string.git_connect, (d, which) -> {
                    String token = input.getText().toString().trim();
                    if (!token.isEmpty()) {
                        verifyAndConnect(token, null, 0);
                    }
                })
                .setNegativeButton(R.string.cancel, null)
                .show();
    }

    private void verifyAndConnect(final String token,
                                  final String refresh,
                                  final long expiry) {
        setBusy(true);
        setOutput(getString(R.string.git_loading));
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
                                        user, name, null, token,
                                        refresh, expiry)) {
                                    updateAccountCard();
                                    Toasts.show(GitActivity.this,
                                            getString(R.string.git_connected_as, "@" + user),
                                            Toast.LENGTH_SHORT);
                                    refresh();
                                    fetchAccount(true);
                                } else {
                                    setOutput(getString(R.string.git_connect_failed));
                                }
                            } else {
                                setOutput(out.toString().trim());
                                Toasts.show(GitActivity.this,
                                        R.string.git_connect_failed,
                                        Toast.LENGTH_LONG);
                            }
                        });
                    }
                });
    }

    // ------------------------------------------------------------------
    // Clone
    // ------------------------------------------------------------------

    private void askCloneUrl() {
        Dialogs.showTextInput(this, R.string.git_clone_title, R.string.git_clone_hint,
                null,
                text -> GitBridge.hasEmbeddedCredentials(text)
                        ? getString(R.string.git_url_credentials)
                        : GitBridge.isCloneInput(text)
                        ? null : getString(R.string.git_clone_invalid),
                url -> {
                    showMain();
                    cloneUrl(url);
                });
    }

    private void cloneUrl(String url) {
        if (GitBridge.hasEmbeddedCredentials(url)) {
            Toasts.show(this, R.string.git_url_credentials,
                    Toast.LENGTH_LONG);
            return;
        }
        String name = GitBridge.deriveCloneName(url);
        // Account mode: projectDir IS the projects folder, so the
        // clone goes inside it. Project mode: beside the project,
        // in the same projects folder.
        File parent = accountMode ? projectDir : projectDir.getParentFile();
        if (name == null || parent == null) {
            Toasts.show(this, R.string.git_clone_invalid, Toast.LENGTH_LONG);
            return;
        }
        File target = new File(parent, name);
        if (target.exists()) {
            Toasts.show(this, R.string.git_clone_exists, Toast.LENGTH_LONG);
            return;
        }
        runGit(new String[]{"git", "clone", url, target.getAbsolutePath()}, false,
                () -> Toasts.show(this,
                        getString(R.string.git_clone_done, name),
                        Toast.LENGTH_LONG));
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

    /** Commands that only make sense inside a repository. */
    private static boolean needsRepo(String[] args) {
        if (args.length < 2) {
            return false;
        }
        switch (args[1]) {
            case "status": case "log": case "branch":
            case "checkout": case "branch-create": case "add":
            case "unstage": case "discard": case "diff":
            case "commit": case "push": case "pull":
                return true;
            default:
                return false;
        }
    }

    /** Not a repository: explain, and offer the two ways in. */
    private void showNotRepoDialog() {
        if (isFinishing() || isDestroyed()) {
            return;
        }
        Dialogs.showChoice(this, getString(R.string.git_not_repo_title),
                getString(R.string.git_not_repo_help),
                getString(R.string.git_init_here),
                getString(R.string.git_publish),
                () -> runGit(new String[]{"git", "init"}, true),
                this::openPublishScreen);
    }

    /**
     * The saved sign-in died and could not be refreshed (an old
     * token from before refresh support, or a revoked one).
     * Offer a fresh sign-in right here instead of a raw error.
     */
    private void showAuthExpiredDialog() {
        if (isFinishing() || isDestroyed()) {
            return;
        }
        new AlertDialog.Builder(this)
                .setTitle(R.string.git_auth_expired_title)
                .setMessage(R.string.git_auth_expired_body)
                .setPositiveButton(R.string.git_signin,
                        (d, which) -> startDeviceLogin())
                .setNegativeButton(R.string.cancel, null)
                .show();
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
            Toasts.show(this, R.string.git_running, Toast.LENGTH_SHORT);
            return;
        }
        if (!accountMode && needsRepo(args)
                && !GitBridge.isRepo(projectDir)) {
            // Push, pull, commit, stage and friends have nothing
            // to act on outside a repository. Offer Publish or
            // Initialize instead of running into the raw error.
            isRepo = false;
            if (screen == Screen.MAIN) {
                renderStatus();
            }
            showNotRepoDialog();
            return;
        }
        setBusy(true);
        setOutput(getString(R.string.git_loading));
        CliBridge.runCli(this, args, projectDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final StringBuilder out = new StringBuilder();

                    @Override public void onOutput(String line) {
                        if ("AUTH-EXPIRED".equals(line.trim())) {
                            out.append(line).append('\n');
                            return;
                        }
                        out.append(line).append('\n');
                        final String snapshot = out.toString()
                                .replace("AUTH-EXPIRED\n", "");
                        runOnUiThread(() -> {
                            if (!isFinishing() && !isDestroyed()) {
                                setOutput(snapshot);
                            }
                        });
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            setBusy(false);
                            if (code != 0 && out.toString()
                                    .contains("AUTH-EXPIRED")) {
                                setOutput("");
                                showAuthExpiredDialog();
                            } else if (code != 0 && out.toString()
                                    .contains("not a git repository")) {
                                isRepo = false;
                                setOutput("");
                                showNotRepoDialog();
                            } else if (code != 0) {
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

    private void setOutput(String value) {
        if (outputView == null) {
            return;
        }
        outputView.setText(value);
        outputView.setVisibility(value == null || value.trim().isEmpty()
                ? View.GONE : View.VISIBLE);
    }

    private void setBusy(boolean value) {
        busy = value;
        for (Button button : buttons) {
            button.setEnabled(!value);
        }
        applyBusyToRows();
    }

    private void applyBusyToRows() {
        if (changedBox != null) {
            setEnabledRecursive(changedBox, !busy);
            changedBox.setAlpha(busy ? 0.45f : 1f);
        }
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

    private void copyText(String value) {
        if (value == null || value.isEmpty()) {
            return;
        }
        ClipboardManager clipboard = (ClipboardManager) getSystemService(
                Context.CLIPBOARD_SERVICE);
        if (clipboard != null) {
            clipboard.setPrimaryClip(ClipData.newPlainText("Aixfy", value));
            Toasts.show(this, R.string.git_copied,
                    Toast.LENGTH_SHORT);
        }
    }

    // ------------------------------------------------------------------
    // Small view helpers
    // ------------------------------------------------------------------

    private LinearLayout column() {
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.VERTICAL);
        return layout;
    }

    private LinearLayout row() {
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.HORIZONTAL);
        return layout;
    }

    private LinearLayout.LayoutParams matchWrap() {
        return new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
    }

    private LinearLayout.LayoutParams wrapWrap() {
        return new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
    }

    private LinearLayout.LayoutParams weight() {
        return new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
    }

    private TextView text(String value, int sp, boolean bold) {
        TextView view = new TextView(this);
        view.setText(value);
        view.setTextSize(sp);
        view.setTextColor(Palette.text);
        if (bold) {
            view.setTypeface(null, Typeface.BOLD);
        }
        return view;
    }

    private TextView pill(String label, int fg, int bg) {
        TextView view = text(label, 12, true);
        view.setTextColor(fg);
        view.setGravity(Gravity.CENTER);
        view.setPadding(dp(10), dp(4), dp(10), dp(4));
        view.setBackground(cardBg(20, bg, 0));
        return view;
    }

    private GradientDrawable cardBg(int radiusDp, int fill, int stroke) {
        GradientDrawable shape = new GradientDrawable();
        shape.setCornerRadius(dp(radiusDp));
        shape.setColor(fill);
        if (stroke != 0) {
            shape.setStroke(Math.max(1, dp(1)), stroke);
        }
        return shape;
    }

    private View divider() {
        View view = new View(this);
        view.setBackgroundColor(Palette.border);
        view.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, Math.max(1, dp(1))));
        return view;
    }

    private EditText field(String hint, boolean multiline) {
        EditText input = new EditText(this);
        input.setHint(hint);
        input.setHintTextColor(Palette.muted);
        input.setTextColor(Palette.text);
        input.setTextSize(15);
        input.setBackground(cardBg(14, Palette.card, Palette.border));
        input.setPadding(dp(16), dp(14), dp(16), dp(14));
        if (multiline) {
            input.setInputType(InputType.TYPE_CLASS_TEXT
                    | InputType.TYPE_TEXT_FLAG_MULTI_LINE
                    | InputType.TYPE_TEXT_FLAG_CAP_SENTENCES);
            input.setMinLines(2);
            input.setMaxLines(6);
        } else {
            input.setSingleLine(true);
            input.setInputType(InputType.TYPE_CLASS_TEXT
                    | InputType.TYPE_TEXT_FLAG_CAP_SENTENCES);
        }
        return input;
    }

    private interface TextChanged {
        void onChanged(String value);
    }

    private TextWatcher simpleWatcher(TextChanged listener) {
        return new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) { }
            @Override public void afterTextChanged(Editable s) {
                listener.onChanged(s.toString());
            }
        };
    }

    /** Teal button with an optional icon beside the label. */
    private Button tealButton(String label, int icon,
                              View.OnClickListener onClick) {
        Button button = baseButton(label, Palette.onPrimary, Palette.primary,
                icon, Palette.onPrimary);
        if (onClick != null) {
            button.setOnClickListener(onClick);
        }
        buttons.add(button);
        return button;
    }

    private Button darkButton(String label, View.OnClickListener onClick) {
        Button button = baseButton(label, Palette.text, Palette.card, 0, 0);
        button.setBackground(cardBg(14, Palette.card, Palette.border));
        button.setOnClickListener(onClick);
        buttons.add(button);
        return button;
    }

    private Button darkButtonWithIcon(String label, int icon,
                                      View.OnClickListener onClick) {
        Button button = baseButton(label, Palette.text, Palette.card,
                icon, Palette.text);
        button.setBackground(cardBg(14, Palette.card, Palette.border));
        button.setOnClickListener(onClick);
        buttons.add(button);
        return button;
    }

    private Button baseButton(String label, int fg, int bg,
                              int icon, int iconColor) {
        Button button = icon != 0
                ? new IconLabelButton(icon, iconColor)
                : new Button(this);
        button.setText(label);
        button.setAllCaps(false);
        button.setTextSize(16);
        button.setTypeface(null, Typeface.BOLD);
        button.setTextColor(fg);
        button.setBackground(cardBg(14, bg, 0));
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        return button;
    }

    /** Rounded square icon button, like the design's top corners. */
    private View iconButton(int icon, int color, View.OnClickListener onClick) {
        FrameLayout box = new FrameLayout(this);
        box.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        box.setBackground(cardBg(12, Palette.card, Palette.border));
        IconView iconView = new IconView(this, icon, color, dp(21));
        FrameLayout.LayoutParams params =
                new FrameLayout.LayoutParams(dp(21), dp(21));
        params.gravity = Gravity.CENTER;
        iconView.setLayoutParams(params);
        box.addView(iconView);
        box.setOnClickListener(onClick);
        return box;
    }

    private View backButton(View.OnClickListener onClick) {
        return iconButton(IconView.ARROW_BACK, Palette.text, onClick);
    }

    /** Sub-screen header: back square, title, optional right label. */
    private View subHeader(String title, String rightLabel, int rightColor) {
        LinearLayout head = row();
        head.setGravity(Gravity.CENTER_VERTICAL);
        head.setBackgroundColor(Palette.card);
        head.setPadding(dp(12), dp(12), dp(16), dp(12));
        head.addView(backButton(v -> {
            showMain();
            refresh();
        }));
        TextView titleView = text(title, 20, true);
        LinearLayout.LayoutParams titleParams = weight();
        titleParams.leftMargin = dp(12);
        titleView.setLayoutParams(titleParams);
        head.addView(titleView);
        if (rightLabel != null) {
            TextView right = text(rightLabel, 14, true);
            right.setTextColor(rightColor);
            right.setTypeface(Typeface.MONOSPACE, Typeface.BOLD);
            head.addView(right);
        }
        return head;
    }

    private static String formatCount(int value) {
        if (value < 1000) {
            return String.valueOf(value);
        }
        if (value < 10000) {
            return String.format(Locale.ROOT, "%.1fk", value / 1000f)
                    .replace(".0k", "k");
        }
        return String.format(Locale.ROOT, "%dk", Math.round(value / 1000f));
    }

    /** "2m ago" / "1h ago" / "3d ago" from an ISO time or millis. */
    private static String relativeTime(String iso) {
        if (iso == null || iso.isEmpty()) {
            return "";
        }
        try {
            SimpleDateFormat format = new SimpleDateFormat(
                    "yyyy-MM-dd'T'HH:mm:ss'Z'", Locale.ROOT);
            format.setTimeZone(java.util.TimeZone.getTimeZone("UTC"));
            return relativeTime(format.parse(iso).getTime());
        } catch (Exception e) {
            return "";
        }
    }

    private static String relativeTime(long millis) {
        if (millis <= 0) {
            return "";
        }
        long diff = System.currentTimeMillis() - millis;
        if (diff < 60_000) {
            return "just now";
        }
        long minutes = diff / 60_000;
        if (minutes < 60) {
            return minutes + "m ago";
        }
        long hours = minutes / 60;
        if (hours < 24) {
            return hours + "h ago";
        }
        long days = hours / 24;
        if (days < 7) {
            return days + "d ago";
        }
        if (days < 30) {
            return (days / 7) + "w ago";
        }
        return new SimpleDateFormat("d MMM yyyy", Locale.ROOT)
                .format(new java.util.Date(millis));
    }

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    // ------------------------------------------------------------------
    // Icons, drawn in code (no shared drawables touched)
    // ------------------------------------------------------------------

    /**
     * Button whose icon sits right beside the label, the pair
     * centered together. A compound drawable would stick to the
     * left edge while the label centers on its own.
     */
    private final class IconLabelButton extends Button {
        private final int icon;
        private final int iconColor;
        private final int iconSize = dp(19);
        private final int gap = dp(8);

        IconLabelButton(int icon, int iconColor) {
            super(GitActivity.this);
            this.icon = icon;
            this.iconColor = iconColor;
        }

        @Override
        protected void onMeasure(int widthSpec, int heightSpec) {
            super.onMeasure(widthSpec, heightSpec);
            if (MeasureSpec.getMode(widthSpec) != MeasureSpec.EXACTLY) {
                setMeasuredDimension(
                        getMeasuredWidth() + iconSize + gap,
                        getMeasuredHeight());
            }
        }

        @Override
        protected void onDraw(Canvas canvas) {
            float shift = (iconSize + gap) / 2f;
            canvas.save();
            canvas.translate(shift, 0);
            super.onDraw(canvas);
            canvas.restore();
            float textWidth = getPaint().measureText(getText().toString());
            float left = Math.max(getPaddingLeft(),
                    (getWidth() - textWidth - iconSize - gap) / 2f);
            float top = (getHeight() - iconSize) / 2f;
            canvas.save();
            canvas.translate(left, top);
            IconView.drawIcon(canvas, icon, iconColor, iconSize);
            canvas.restore();
        }
    }

    private static final class IconView extends View {
        static final int HOME = 1;
        static final int CODE = 2;
        static final int FOLDER = 3;
        static final int BRANCH = 4;
        static final int GEAR = 5;
        static final int REFRESH = 6;
        static final int SEARCH = 7;
        static final int CHECK = 8;
        static final int CLOUD = 9;
        static final int FILE = 10;
        static final int FILE_PLUS = 11;
        static final int TRASH = 12;
        static final int LOCK = 13;
        static final int STAR = 14;
        static final int CHEVRON_DOWN = 15;
        static final int CHEVRON_UP = 16;
        static final int ARROW_BACK = 17;
        static final int PLUS = 18;
        static final int UPLOAD = 19;
        static final int MORE = 20;
        static final int DOWNLOAD = 21;

        private final int type;
        private final int color;

        IconView(Context ctx, int type, int color, int sizePx) {
            super(ctx);
            this.type = type;
            this.color = color;
            setLayoutParams(new LinearLayout.LayoutParams(sizePx, sizePx));
        }

        @Override
        protected void onMeasure(int widthSpec, int heightSpec) {
            int size = getLayoutParams() != null
                    && getLayoutParams().width > 0
                    ? getLayoutParams().width : 24;
            setMeasuredDimension(size, size);
        }

        @Override
        protected void onDraw(Canvas canvas) {
            drawIcon(canvas, type, color, Math.min(getWidth(), getHeight()));
        }

        /** Draws on a 24-unit grid scaled to {@code size} pixels. */
        static void drawIcon(Canvas canvas, int type, int color, int size) {
            float s = size / 24f;
            Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);
            paint.setColor(color);
            paint.setStyle(Paint.Style.STROKE);
            paint.setStrokeWidth(1.9f * s);
            paint.setStrokeCap(Paint.Cap.ROUND);
            paint.setStrokeJoin(Paint.Join.ROUND);
            Path path = new Path();
            switch (type) {
                case HOME:
                    path.moveTo(4 * s, 11 * s);
                    path.lineTo(12 * s, 4 * s);
                    path.lineTo(20 * s, 11 * s);
                    path.moveTo(6.5f * s, 9.5f * s);
                    path.lineTo(6.5f * s, 20 * s);
                    path.lineTo(17.5f * s, 20 * s);
                    path.lineTo(17.5f * s, 9.5f * s);
                    canvas.drawPath(path, paint);
                    break;
                case CODE:
                    path.moveTo(8 * s, 7 * s);
                    path.lineTo(3.5f * s, 12 * s);
                    path.lineTo(8 * s, 17 * s);
                    path.moveTo(16 * s, 7 * s);
                    path.lineTo(20.5f * s, 12 * s);
                    path.lineTo(16 * s, 17 * s);
                    path.moveTo(13.5f * s, 5 * s);
                    path.lineTo(10.5f * s, 19 * s);
                    canvas.drawPath(path, paint);
                    break;
                case FOLDER:
                    path.moveTo(3 * s, 7 * s);
                    path.lineTo(9 * s, 7 * s);
                    path.lineTo(11 * s, 9.5f * s);
                    path.lineTo(21 * s, 9.5f * s);
                    path.lineTo(21 * s, 19 * s);
                    path.lineTo(3 * s, 19 * s);
                    path.close();
                    canvas.drawPath(path, paint);
                    break;
                case BRANCH:
                    canvas.drawCircle(6.5f * s, 5.5f * s, 2.3f * s, paint);
                    canvas.drawCircle(17.5f * s, 5.5f * s, 2.3f * s, paint);
                    canvas.drawCircle(6.5f * s, 18.5f * s, 2.3f * s, paint);
                    path.moveTo(6.5f * s, 7.8f * s);
                    path.lineTo(6.5f * s, 16.2f * s);
                    path.moveTo(17.5f * s, 7.8f * s);
                    path.cubicTo(17.5f * s, 12 * s, 6.5f * s, 11 * s,
                            6.5f * s, 16.2f * s);
                    canvas.drawPath(path, paint);
                    break;
                case GEAR:
                    canvas.drawCircle(12 * s, 12 * s, 3.2f * s, paint);
                    for (int i = 0; i < 8; i++) {
                        double angle = i * Math.PI / 4;
                        float x1 = (float) (12 + 5.6 * Math.cos(angle)) * s;
                        float y1 = (float) (12 + 5.6 * Math.sin(angle)) * s;
                        float x2 = (float) (12 + 8.2 * Math.cos(angle)) * s;
                        float y2 = (float) (12 + 8.2 * Math.sin(angle)) * s;
                        canvas.drawLine(x1, y1, x2, y2, paint);
                    }
                    break;
                case REFRESH:
                    RectF arc = new RectF(5 * s, 5 * s, 19 * s, 19 * s);
                    canvas.drawArc(arc, -60, 250, false, paint);
                    path.moveTo(18.6f * s, 3.8f * s);
                    path.lineTo(18.9f * s, 8.4f * s);
                    path.lineTo(14.4f * s, 7.6f * s);
                    canvas.drawPath(path, paint);
                    break;
                case SEARCH:
                    canvas.drawCircle(10.5f * s, 10.5f * s, 6 * s, paint);
                    canvas.drawLine(15 * s, 15 * s, 20.5f * s, 20.5f * s, paint);
                    break;
                case CHECK:
                    path.moveTo(4.5f * s, 12.5f * s);
                    path.lineTo(9.5f * s, 17.5f * s);
                    path.lineTo(19.5f * s, 6.5f * s);
                    canvas.drawPath(path, paint);
                    break;
                case CLOUD:
                    path.moveTo(7 * s, 18 * s);
                    path.arcTo(new RectF(3.5f * s, 11 * s, 11 * s, 18.5f * s),
                            90, 180, false);
                    path.arcTo(new RectF(8 * s, 6 * s, 17 * s, 15 * s),
                            180, 180, false);
                    path.arcTo(new RectF(14 * s, 11 * s, 20.5f * s, 18.5f * s),
                            270, 180, false);
                    path.lineTo(7 * s, 18 * s);
                    canvas.drawPath(path, paint);
                    path.reset();
                    path.moveTo(12 * s, 21 * s);
                    path.lineTo(12 * s, 14.5f * s);
                    path.moveTo(9 * s, 17 * s);
                    path.lineTo(12 * s, 14 * s);
                    path.lineTo(15 * s, 17 * s);
                    canvas.drawPath(path, paint);
                    break;
                case FILE:
                case FILE_PLUS:
                    path.moveTo(6 * s, 3.5f * s);
                    path.lineTo(14 * s, 3.5f * s);
                    path.lineTo(18 * s, 7.5f * s);
                    path.lineTo(18 * s, 20.5f * s);
                    path.lineTo(6 * s, 20.5f * s);
                    path.close();
                    path.moveTo(14 * s, 3.5f * s);
                    path.lineTo(14 * s, 7.5f * s);
                    path.lineTo(18 * s, 7.5f * s);
                    canvas.drawPath(path, paint);
                    if (type == FILE_PLUS) {
                        canvas.drawLine(12 * s, 11.5f * s, 12 * s, 17 * s, paint);
                        canvas.drawLine(9.25f * s, 14.25f * s,
                                14.75f * s, 14.25f * s, paint);
                    }
                    break;
                case TRASH:
                    path.moveTo(4 * s, 6.5f * s);
                    path.lineTo(20 * s, 6.5f * s);
                    path.moveTo(9.5f * s, 6.5f * s);
                    path.lineTo(10 * s, 4 * s);
                    path.lineTo(14 * s, 4 * s);
                    path.lineTo(14.5f * s, 6.5f * s);
                    path.moveTo(6 * s, 6.5f * s);
                    path.lineTo(7 * s, 20 * s);
                    path.lineTo(17 * s, 20 * s);
                    path.lineTo(18 * s, 6.5f * s);
                    path.moveTo(10 * s, 10.5f * s);
                    path.lineTo(10.4f * s, 16.5f * s);
                    path.moveTo(14 * s, 10.5f * s);
                    path.lineTo(13.6f * s, 16.5f * s);
                    canvas.drawPath(path, paint);
                    break;
                case LOCK:
                    canvas.drawRoundRect(new RectF(5.5f * s, 10.5f * s,
                            18.5f * s, 20.5f * s), 2 * s, 2 * s, paint);
                    path.arcTo(new RectF(8 * s, 4 * s, 16 * s, 13 * s),
                            180, 180, false);
                    canvas.drawPath(path, paint);
                    paint.setStyle(Paint.Style.FILL);
                    canvas.drawCircle(12 * s, 15.5f * s, 1.6f * s, paint);
                    break;
                case STAR:
                    for (int i = 0; i < 10; i++) {
                        double angle = -Math.PI / 2 + i * Math.PI / 5;
                        float radius = (i % 2 == 0 ? 8.5f : 3.6f) * s;
                        float x = 12 * s + (float) (radius * Math.cos(angle));
                        float y = 12 * s + (float) (radius * Math.sin(angle));
                        if (i == 0) {
                            path.moveTo(x, y);
                        } else {
                            path.lineTo(x, y);
                        }
                    }
                    path.close();
                    paint.setStyle(Paint.Style.FILL);
                    canvas.drawPath(path, paint);
                    break;
                case CHEVRON_DOWN:
                    path.moveTo(6 * s, 9 * s);
                    path.lineTo(12 * s, 15 * s);
                    path.lineTo(18 * s, 9 * s);
                    canvas.drawPath(path, paint);
                    break;
                case CHEVRON_UP:
                    path.moveTo(6 * s, 15 * s);
                    path.lineTo(12 * s, 9 * s);
                    path.lineTo(18 * s, 15 * s);
                    canvas.drawPath(path, paint);
                    break;
                case ARROW_BACK:
                    path.moveTo(20 * s, 12 * s);
                    path.lineTo(5 * s, 12 * s);
                    path.moveTo(11 * s, 6 * s);
                    path.lineTo(5 * s, 12 * s);
                    path.lineTo(11 * s, 18 * s);
                    canvas.drawPath(path, paint);
                    break;
                case PLUS:
                    canvas.drawLine(12 * s, 5 * s, 12 * s, 19 * s, paint);
                    canvas.drawLine(5 * s, 12 * s, 19 * s, 12 * s, paint);
                    break;
                case UPLOAD:
                    path.moveTo(12 * s, 15 * s);
                    path.lineTo(12 * s, 4 * s);
                    path.moveTo(7 * s, 8.5f * s);
                    path.lineTo(12 * s, 3.5f * s);
                    path.lineTo(17 * s, 8.5f * s);
                    path.moveTo(4.5f * s, 15 * s);
                    path.lineTo(4.5f * s, 19.5f * s);
                    path.lineTo(19.5f * s, 19.5f * s);
                    path.lineTo(19.5f * s, 15 * s);
                    canvas.drawPath(path, paint);
                    break;
                case DOWNLOAD:
                    path.moveTo(12 * s, 4 * s);
                    path.lineTo(12 * s, 15 * s);
                    path.moveTo(7 * s, 10.5f * s);
                    path.lineTo(12 * s, 15.5f * s);
                    path.lineTo(17 * s, 10.5f * s);
                    path.moveTo(4.5f * s, 15 * s);
                    path.lineTo(4.5f * s, 19.5f * s);
                    path.lineTo(19.5f * s, 19.5f * s);
                    path.lineTo(19.5f * s, 15 * s);
                    canvas.drawPath(path, paint);
                    break;
                case MORE:
                    paint.setStyle(Paint.Style.FILL);
                    canvas.drawCircle(12 * s, 5.5f * s, 1.7f * s, paint);
                    canvas.drawCircle(12 * s, 12 * s, 1.7f * s, paint);
                    canvas.drawCircle(12 * s, 18.5f * s, 1.7f * s, paint);
                    break;
                default:
                    break;
            }
        }
    }

    /** Round avatar: the real GitHub picture, or the first letter. */
    private static final class AvatarView extends View {
        private Bitmap bitmap;
        private String letter = "G";

        AvatarView(Context ctx) {
            super(ctx);
        }

        void setAvatar(Bitmap bitmap, String letter) {
            this.bitmap = bitmap;
            this.letter = letter != null && !letter.isEmpty()
                    ? letter.toUpperCase(Locale.ROOT) : "G";
            invalidate();
        }

        @Override
        protected void onDraw(Canvas canvas) {
            float radius = Math.min(getWidth(), getHeight()) / 2f;
            Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);
            if (bitmap != null && !bitmap.isRecycled()) {
                BitmapShader shader = new BitmapShader(bitmap,
                        Shader.TileMode.CLAMP, Shader.TileMode.CLAMP);
                android.graphics.Matrix matrix = new android.graphics.Matrix();
                float scale = Math.max(getWidth() / (float) bitmap.getWidth(),
                        getHeight() / (float) bitmap.getHeight());
                matrix.setScale(scale, scale);
                shader.setLocalMatrix(matrix);
                paint.setShader(shader);
                canvas.drawCircle(radius, radius, radius, paint);
            } else {
                paint.setColor(Palette.primaryContainer);
                canvas.drawCircle(radius, radius, radius, paint);
                paint.setColor(Palette.primary);
                paint.setTextAlign(Paint.Align.CENTER);
                paint.setTypeface(Typeface.DEFAULT_BOLD);
                paint.setTextSize(radius * 0.85f);
                Paint.FontMetrics metrics = paint.getFontMetrics();
                canvas.drawText(letter, radius,
                        radius - (metrics.ascent + metrics.descent) / 2, paint);
            }
            paint.setShader(null);
            paint.setStyle(Paint.Style.STROKE);
            paint.setStrokeWidth(Math.max(1f, radius / 28f));
            paint.setColor(Palette.border);
            canvas.drawCircle(radius, radius, radius - paint.getStrokeWidth(),
                    paint);
        }
    }
}
