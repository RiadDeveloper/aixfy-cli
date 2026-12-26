package com.riaddeveloper.aixfy;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.provider.DocumentsContract;
import android.provider.Settings;
import android.text.Editable;
import android.text.TextWatcher;
import android.util.Log;
import android.text.format.DateUtils;
import android.view.LayoutInflater;
import android.view.MenuItem;
import android.view.View;
import android.view.ViewGroup;
import android.widget.BaseAdapter;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.ImageButton;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.ProgressBar;
import android.widget.PopupMenu;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Calendar;
import java.util.Arrays;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * Launcher activity: setup (storage permission, notification
 * permission, projects-folder picker) then the project home screen.
 *
 * <p>No external libraries: plain {@link Activity}, {@link ListView} and
 * framework widgets only, so this compiles with javac + android.jar.
 * The CLI is invoked through {@link CliBridge} (worker B) and the editor
 * through {@link EditorActivity}.</p>
 */
public class MainActivity extends Activity {

    static final String PREFS_NAME = "aixfy_prefs";
    static final String KEY_PROJECTS_DIR = "projects_dir";

    private static final int REQ_FOLDER_PICKER = 1001;
    private static final int REQ_NOTIF_PERMISSION = 1002;
    private static final int REQ_STORAGE_SETTINGS = 1003;
    private static final int REQ_STORAGE_PERMISSION = 1005;

    /** True once the Android 7-10 storage permission has been asked for. */
    private static final String KEY_STORAGE_PERM_ASKED = "storage_perm_asked";

    private View onboardingView;
    private View homeView;
    private ListView projectList;
    private View emptyView;
    private TextView emptyMessageView;
    private TextView folderPathView;
    private TextView greetingView;
    private TextView subtitleView;
    private TextView setupStatusView;
    private EditText searchInput;
    private String themeAtCreate;

    private File projectsDir;
    private final List<ProjectInfo> projects = new ArrayList<>();
    private String languageFilter = "All";

    /** Projects after the search filter (what the list actually shows). */
    private final List<ProjectInfo> displayed = new ArrayList<>();
    private ProjectAdapter adapter;
    private int loadGeneration;

    @Override
    protected void attachBaseContext(Context base) {
        // Applies the Settings theme choice (system/light/dark) before
        // anything is inflated — see AppSettings.wrapContext.
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        // Screenshots always work in this app.
        getWindow().clearFlags(
                android.view.WindowManager.LayoutParams.FLAG_SECURE);
        CrashLog.install(this);
        themeAtCreate = AppSettings.getTheme(this);
        setContentView(R.layout.activity_main);

        onboardingView = findViewById(R.id.onboarding_view);
        homeView = findViewById(R.id.home_view);
        projectList = findViewById(R.id.list_projects);
        emptyView = findViewById(R.id.txt_empty);
        emptyMessageView = findViewById(R.id.txt_empty_message);
        folderPathView = findViewById(R.id.txt_folder_path);
        greetingView = findViewById(R.id.txt_greeting);
        subtitleView = findViewById(R.id.txt_home_subtitle);
        setupStatusView = findViewById(R.id.txt_setup_status);
        styleScreens();
        searchInput = findViewById(R.id.edt_search);
        searchInput.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) {}
            @Override public void afterTextChanged(Editable s) {
                applyFilter(s.toString());
            }
        });

        adapter = new ProjectAdapter(this, displayed);
        projectList.setAdapter(adapter);
        projectList.setOnItemClickListener((parent, view, position, id) -> {
            ProjectInfo info = displayed.get(position);
            getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                    .putLong("last_opened:" + info.dir.getAbsolutePath(),
                            System.currentTimeMillis())
                    .apply();
            try {
                EditorActivity.start(MainActivity.this, info.dir);
            } catch (Throwable e) {
                // A failed open stays on the home list, with the
                // cause logged. Throwable, not RuntimeException:
                // if EditorActivity itself fails to load (an
                // Error from a failed static initializer), the
                // start call throws before onCreate ever runs,
                // and the user still deserves the cause on
                // screen instead of a crash.
                CrashLog.log(MainActivity.this, e);
                Toasts.show(MainActivity.this,
                        getString(R.string.editor_open_failed)
                                + " (" + CrashLog.shortCauseChain(e) + ")",
                        Toast.LENGTH_LONG);
            }
        });
        // Long-press: Git view, terminal, rename and delete for this
        // project (the tap itself opens the editor, as before).
        projectList.setOnItemLongClickListener((parent, view, position, id) -> {
            ProjectInfo info = displayed.get(position);
            showProjectMenu(view, info);
            return true;
        });

        findViewById(R.id.btn_new_project).setOnClickListener(v -> showCreateDialog());
        findViewById(R.id.btn_clone_home).setOnClickListener(v -> showCloneDialog());
        findViewById(R.id.btn_menu).setOnClickListener(v -> showOverflowMenu(v));
        findViewById(R.id.btn_view_all).setOnClickListener(v -> {
            searchInput.setText("");
            projectList.smoothScrollToPosition(0);
        });
        findViewById(R.id.nav_home).setOnClickListener(v -> {
            searchInput.setText("");
            projectList.smoothScrollToPosition(0);
        });
        findViewById(R.id.nav_git).setOnClickListener(v -> {
            File target = projects.isEmpty() ? projectsDir : projects.get(0).dir;
            if (target != null) {
                GitActivity.start(this, target);
            }
        });
        findViewById(R.id.nav_settings).setOnClickListener(
                v -> SettingsActivity.start(this));
        findViewById(R.id.btn_get_started).setOnClickListener(v -> {
            if (!hasStorageAccess()) {
                openStorageSettings();
            } else if (projectsDir == null) {
                openFolderPicker();
            } else {
                showHome();
            }
        });

        findViewById(R.id.btn_storage).setOnClickListener(v -> openStorageSettings());
        findViewById(R.id.btn_notif).setOnClickListener(v -> requestNotifPermission());
        findViewById(R.id.btn_notif_skip).setOnClickListener(v -> markNotifDone());
        findViewById(R.id.btn_folder).setOnClickListener(v -> openFolderPicker());
        findViewById(R.id.btn_folder_manual).setOnClickListener(v -> showManualPathDialog());

        // First-run environment, on a background thread: the loopback
        // proxy the CLI needs for DNS (published before any CLI run),
        // then the Termux prefix. Both are idempotent -- the proxy
        // starts once per process, setupIfNeeded returns fast when
        // setup already completed for this version -- so this is
        // safe to run on every launch. A failed setup is shown to the
        // user as a Toast (never logcat alone again) and retried on
        // the next launch: setupIfNeeded re-runs setup whenever
        // its completion marker is absent or stale.
        new Thread(() -> {
            LoopbackProxy.startAndPublish(MainActivity.this);
            try {
                TermuxSetup.setupIfNeeded(MainActivity.this, line -> {
                    Log.i("MainActivity", "termux: " + line);
                    // Home banner: real setup progress on screen,
                    // not logcat only. Hidden again on completion
                    // (and on failure, where the Toast takes over).
                    runOnUiThread(() -> {
                        if (setupStatusView == null) {
                            return;
                        }
                        TextView toolchain = findViewById(R.id.txt_toolchain_status);
                        if ("Termux setup complete.".equals(line)) {
                            setupStatusView.setVisibility(View.GONE);
                            if (toolchain != null) {
                                toolchain.setText("Ready");
                            }
                            findViewById(R.id.txt_toolchain_done)
                                    .setVisibility(View.VISIBLE);
                            ((ImageView) findViewById(R.id.img_toolchain_check))
                                    .setColorFilter(Palette.success);
                        } else {
                            setupStatusView.setText(line);
                            setupStatusView.setVisibility(View.VISIBLE);
                            if (toolchain != null) {
                                toolchain.setText(line);
                            }
                        }
                    });
                });
                // Install tree ready: warm the compiler daemons in
                // the background (first install / update path; on a
                // normal launch the foreground trigger in
                // DaemonPrewarm already queued this and it dedupes).
                DaemonPrewarm.onSetupReady(MainActivity.this);
            } catch (IOException e) {
                Log.w("MainActivity", "Termux setup failed", e);
                String reason = TermuxSetup.setupFailureReason(MainActivity.this);
                if (reason == null || reason.isEmpty()) {
                    reason = e.getMessage();
                }
                final String message = "Aixfy setup failed: " + reason
                        + " It will retry when you reopen the app.";
                runOnUiThread(() -> {
                    if (setupStatusView != null) {
                        setupStatusView.setText(message);
                        setupStatusView.setVisibility(View.VISIBLE);
                    }
                    Toasts.show(MainActivity.this,
                            message, Toast.LENGTH_LONG);
                });
            }
        }, "aixfy-setup").start();

        refreshState();
    }

    @Override
    protected void onResume() {
        super.onResume();
        // The user may come back from the Settings screen having granted
        // all-files access; re-evaluate the steps and the project list.
        // A changed theme choice recreates the activity so the new
        // palette applies everywhere.
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
        refreshState();
    }

    /** Shows onboarding until storage is granted AND a folder is chosen. */
    private void refreshState() {
        boolean storageOk = hasStorageAccess();
        findViewById(R.id.btn_storage).setVisibility(
                storageOk ? View.GONE : View.VISIBLE);
        findViewById(R.id.txt_storage_done).setVisibility(
                storageOk ? View.VISIBLE : View.GONE);
        ((TextView) findViewById(R.id.txt_storage_path)).setText(
                Environment.getExternalStorageDirectory().getAbsolutePath());

        String saved = getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .getString(KEY_PROJECTS_DIR, null);
        projectsDir = saved != null ? new File(saved) : null;
        if (projectsDir != null && !projectsDir.isDirectory()) {
            projectsDir = null;
        }
        ((TextView) findViewById(R.id.txt_folder_status)).setText(
                projectsDir != null ? projectsDir.getAbsolutePath()
                        : "Not chosen yet");
        ((ImageView) findViewById(R.id.img_folder_check)).setColorFilter(
                projectsDir != null ? Palette.success : Palette.muted);
        if (TermuxSetup.isBundleReady(this)) {
            ((TextView) findViewById(R.id.txt_toolchain_status)).setText("Ready");
            findViewById(R.id.txt_toolchain_done).setVisibility(View.VISIBLE);
            ((ImageView) findViewById(R.id.img_toolchain_check))
                    .setColorFilter(Palette.success);
        }

        // Step bars: storage, folder, toolchain.
        int step = !storageOk ? 1 : projectsDir == null ? 2 : 3;
        ((TextView) findViewById(R.id.txt_setup_step))
                .setText("Step " + step + " of 3");
        int[] bars = {R.id.setup_bar_1, R.id.setup_bar_2, R.id.setup_bar_3};
        for (int i = 0; i < bars.length; i++) {
            findViewById(bars[i]).setBackground(roundBg(
                    i < step ? Palette.primary : Palette.border, 3, null));
        }

        if (storageOk && projectsDir != null) {
            showHome();
        } else {
            showOnboarding();
        }
        refreshNotifStep();
    }

    private void showOnboarding() {
        onboardingView.setVisibility(View.VISIBLE);
        homeView.setVisibility(View.GONE);
    }

    private void showHome() {
        onboardingView.setVisibility(View.GONE);
        homeView.setVisibility(View.VISIBLE);
        folderPathView.setText(projectsDir.getAbsolutePath());
        greetingView.setText(greeting());
        try {
            String version = getPackageManager()
                    .getPackageInfo(getPackageName(), 0).versionName;
            ((TextView) findViewById(R.id.txt_sdk)).setText("v" + version);
        } catch (PackageManager.NameNotFoundException ignored) {
            ((TextView) findViewById(R.id.txt_sdk)).setText("Aixfy");
        }
        loadProjects();
    }

    /** Time-of-day greeting, with the GitHub name when connected. */
    private String greeting() {
        int hour = Calendar.getInstance().get(Calendar.HOUR_OF_DAY);
        String base = hour < 12 ? "Good morning"
                : hour < 17 ? "Good afternoon" : "Good evening";
        String name = GitHubAccount.displayName(this);
        if (name != null) {
            int cut = name.indexOf(" (");
            if (cut > 0) {
                name = name.substring(0, cut);
            }
            name = name.replace("@", "").trim();
            int space = name.indexOf(' ');
            if (space > 0) {
                name = name.substring(0, space);
            }
        }
        return name == null || name.isEmpty() ? base : base + ", " + name;
    }


    // ------------------------------------------------------------------
    // Stitch styling helpers (shared drawables stay untouched)
    // ------------------------------------------------------------------

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private GradientDrawable roundBg(int color, int radiusDp, Integer stroke) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        if (stroke != null) {
            bg.setStroke(dp(1), stroke);
        }
        return bg;
    }

    private GradientDrawable dotBg(int color) {
        GradientDrawable bg = new GradientDrawable();
        bg.setShape(GradientDrawable.OVAL);
        bg.setColor(color);
        return bg;
    }

    /** Card, button and field backgrounds for Home + setup. */
    private void styleScreens() {
        int[] cards = {R.id.card_storage, R.id.card_checklist};
        for (int id : cards) {
            findViewById(id).setBackground(roundBg(Palette.card, 20, Palette.border));
        }
        findViewById(R.id.setup_logo).setBackground(roundBg(Palette.primaryContainer, 14, null));
        findViewById(R.id.home_logo).setBackground(roundBg(Palette.primaryContainer, 14, null));
        findViewById(R.id.img_storage_icon)
                .setBackground(roundBg(Palette.successContainer, 16, null));
        findViewById(R.id.txt_storage_done)
                .setBackground(roundBg(Palette.successContainer, 999, null));
        findViewById(R.id.btn_get_started)
                .setBackground(roundBg(Palette.primary, 18, null));
        findViewById(R.id.sdk_pill).setBackground(roundBg(Palette.card, 999, Palette.border));
        buildLanguageChips();
        findViewById(R.id.sdk_dot).setBackground(dotBg(Palette.success));
        findViewById(R.id.btn_menu).setBackground(roundBg(Palette.card, 14, Palette.border));
        findViewById(R.id.search_box).setBackground(roundBg(Palette.card, 16, Palette.border));
        findViewById(R.id.btn_new_project)
                .setBackground(roundBg(Palette.primary, 18, null));
        findViewById(R.id.btn_clone_home)
                .setBackground(roundBg(Palette.card, 18, Palette.border));
        findViewById(R.id.bottom_nav).setBackground(roundBg(Palette.card, 0, null));
        setupStatusView.setBackground(roundBg(Palette.card, 18, Palette.border));
    }

    // ------------------------------------------------------------------
    // Step 1 — storage
    // ------------------------------------------------------------------

    private boolean hasStorageAccess() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            return Environment.isExternalStorageManager();
        }
        // Android 7-10: shared storage needs the runtime storage
        // permission. MEDIA_MOUNTED alone never granted access, so
        // the old check passed onboarding and every file write then
        // failed with EACCES.
        return checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE)
                == PackageManager.PERMISSION_GRANTED;
    }

    private void openStorageSettings() {
        Intent intent;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            intent = new Intent(Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION);
            intent.setData(Uri.parse("package:" + getPackageName()));
            if (intent.resolveActivity(getPackageManager()) == null) {
                intent = new Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION);
            }
        } else {
            // Android 7-10: ask for the runtime permission directly.
            // Once asked and denied, the system stops showing the
            // prompt, so send the user to the app-details page
            // where the toggle lives instead of asking into silence.
            SharedPreferences prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
            if (!prefs.getBoolean(KEY_STORAGE_PERM_ASKED, false)) {
                prefs.edit().putBoolean(KEY_STORAGE_PERM_ASKED, true).apply();
                requestPermissions(
                        new String[]{Manifest.permission.WRITE_EXTERNAL_STORAGE},
                        REQ_STORAGE_PERMISSION);
                return;
            }
            intent = new Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS);
            intent.setData(Uri.parse("package:" + getPackageName()));
        }
        startActivityForResult(intent, REQ_STORAGE_SETTINGS);
    }

    // ------------------------------------------------------------------
    // Step 2 — notifications
    // ------------------------------------------------------------------

    private void refreshNotifStep() {
        boolean needed = Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU;
        boolean granted = !needed || checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS)
                == PackageManager.PERMISSION_GRANTED;
        boolean skipped = getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .getBoolean("notif_skipped", false);
        findViewById(R.id.btn_notif).setVisibility(
                needed && !granted && !skipped ? View.VISIBLE : View.GONE);
        findViewById(R.id.btn_notif_skip).setVisibility(
                needed && !granted && !skipped ? View.VISIBLE : View.GONE);
        findViewById(R.id.txt_notif_done).setVisibility(granted ? View.VISIBLE : View.GONE);
        ((ImageView) findViewById(R.id.img_notif_check)).setColorFilter(
                granted ? Palette.success : Palette.muted);
    }

    private void requestNotifPermission() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            requestPermissions(new String[]{Manifest.permission.POST_NOTIFICATIONS},
                    REQ_NOTIF_PERMISSION);
        } else {
            markNotifDone();
        }
    }

    private void markNotifDone() {
        // Skip is a choice: remember it, so the step does not
        // come back on every launch.
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                .putBoolean("notif_skipped", true).apply();
        refreshNotifStep();
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grantResults) {
        super.onRequestPermissionsResult(requestCode, permissions, grantResults);
        if (requestCode == REQ_NOTIF_PERMISSION) {
            refreshNotifStep();
        } else if (requestCode == REQ_STORAGE_PERMISSION) {
            // Granted or denied, the storage step re-evaluates: a
            // grant moves onboarding on, a denial leaves the step
            // enabled (the next tap opens app-details settings).
            refreshState();
        }
    }

    // ------------------------------------------------------------------
    // Step 3 — projects folder (must resolve to a REAL POSIX path:
    // SAF tree URIs do not work for git / the CLI)
    // ------------------------------------------------------------------

    private void openFolderPicker() {
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT_TREE);
        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION
                | Intent.FLAG_GRANT_WRITE_URI_PERMISSION
                | Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION);
        startActivityForResult(intent, REQ_FOLDER_PICKER);
    }

    @Override
    protected void onActivityResult(int requestCode, int resultCode, Intent data) {
        super.onActivityResult(requestCode, resultCode, data);
        if (requestCode == REQ_FOLDER_PICKER && resultCode == RESULT_OK && data != null) {
            Uri treeUri = data.getData();
            if (treeUri != null) {
                getContentResolver().takePersistableUriPermission(treeUri,
                        Intent.FLAG_GRANT_READ_URI_PERMISSION
                                | Intent.FLAG_GRANT_WRITE_URI_PERMISSION);
                String path = resolveTreePath(treeUri);
                if (path != null) {
                    saveProjectsDir(new File(path));
                } else {
                    // Could not map the tree to a real path (e.g. SD card
                    // via a provider that hides it) — fall back to typing it.
                    Toasts.show(this, R.string.folder_invalid, Toast.LENGTH_LONG);
                    showManualPathDialog();
                }
            }
        }
    }

    /**
     * Maps a SAF tree URI to a filesystem path. Works for primary
     * storage ("primary:Dir/Sub") and for other volumes, which Android
     * mounts at /storage/&lt;volume-id&gt;/. Returns null when the URI
     * cannot be mapped — the caller then offers manual path entry.
     */
    static String resolveTreePath(Uri treeUri) {
        String docId = DocumentsContract.getTreeDocumentId(treeUri);
        int colon = docId.indexOf(':');
        if (colon < 0) {
            return null;
        }
        String volume = docId.substring(0, colon);
        String relative = docId.substring(colon + 1);
        File base;
        if ("primary".equals(volume)) {
            base = Environment.getExternalStorageDirectory();
        } else {
            base = new File("/storage/" + volume);
        }
        File resolved = relative.isEmpty() ? base : new File(base, relative);
        return resolved.isDirectory() ? resolved.getAbsolutePath() : null;
    }

    private void showManualPathDialog() {
        // Shared input dialog: the keyboard opens on the field, and an
        // invalid folder keeps the dialog open with the error on the
        // field instead of dismissing and toasting after the fact.
        Dialogs.showManualPath(this, getString(R.string.folder_manual_title),
                getString(R.string.folder_manual_hint),
                projectsDir != null ? projectsDir.getAbsolutePath() : null,
                text -> {
                    File dir = new File(text);
                    if (dir.isDirectory() && dir.canRead() && dir.canWrite()) {
                        return null;
                    }
                    return getString(R.string.folder_invalid);
                },
                text -> saveProjectsDir(new File(text)),
                this::openFolderPicker);
    }

    private void saveProjectsDir(File dir) {
        getSharedPreferences(PREFS_NAME, MODE_PRIVATE).edit()
                .putString(KEY_PROJECTS_DIR, dir.getAbsolutePath()).apply();
        projectsDir = dir;
        refreshState();
    }

    // ------------------------------------------------------------------
    // Home — project list
    // ------------------------------------------------------------------

    private void loadProjects() {
        if (projectsDir == null) {
            return;
        }
        // Scan off the UI thread: language detection walks each
        // project's source tree, and doing that for every
        // project on the UI thread froze the home screen.
        final int generation = ++loadGeneration;
        final File root = projectsDir;
        final SharedPreferences prefs =
                getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        new Thread(() -> {
            cleanLeftoverDeletes(root);
            List<ProjectInfo> found = new ArrayList<>();
            File[] children = root.listFiles();
            if (children != null) {
                Arrays.sort(children, Comparator.comparing(File::getName,
                        String.CASE_INSENSITIVE_ORDER));
                for (File child : children) {
                    if (child.isDirectory()
                            && !child.getName().startsWith(".")) {
                        // Heal old projects here too: without
                        // .nomedia their images and block PNGs
                        // fill the gallery. Only real projects —
                        // a stray folder is left alone.
                        if (ProjectImport.configFile(child) != null) {
                            ProjectImport.ensureNoMedia(child);
                        }
                        found.add(new ProjectInfo(child,
                                ProjectMeta.detectLanguage(child),
                                child.lastModified(),
                                BuildStatus.get(MainActivity.this, child),
                                readBranch(child)));
                    }
                }
            }
            found.sort((a, b) -> {
                long ta = prefs.getLong(
                        "last_opened:" + a.dir.getAbsolutePath(), 0);
                long tb = prefs.getLong(
                        "last_opened:" + b.dir.getAbsolutePath(), 0);
                if (ta != tb) {
                    return Long.compare(tb, ta);
                }
                return a.dir.getName().compareToIgnoreCase(b.dir.getName());
            });
            runOnUiThread(() -> {
                if (generation != loadGeneration
                        || isFinishing() || isDestroyed()) {
                    return;
                }
                projects.clear();
                projects.addAll(found);
                applyFilter(searchInput == null ? ""
                        : searchInput.getText().toString());
                countProjectChanges(found, generation);
            });
        }, "aixfy-home-scan").start();
    }

    /**
     * Counts uncommitted changes per project card, one project
     * at a time in the background, so Home shows at a glance
     * which projects have work not committed yet. Only repos
     * are asked; the card updates as each answer lands.
     */
    private void countProjectChanges(List<ProjectInfo> found, int generation) {
        List<ProjectInfo> repos = new ArrayList<>();
        for (ProjectInfo info : found) {
            if (info.branch != null) {
                repos.add(info);
            }
        }
        countNextProject(repos, 0, generation);
    }

    private void countNextProject(List<ProjectInfo> repos, int index,
                                  int generation) {
        if (index >= repos.size() || generation != loadGeneration
                || isFinishing() || isDestroyed()) {
            return;
        }
        ProjectInfo info = repos.get(index);
        final int[] count = {0};
        CliBridge.runCli(this, new String[]{"git", "status"}, info.dir,
                new CliBridge.CliListener() {
                    @Override public void onOutput(String line) {
                        if (line.startsWith("FILE ")) {
                            count[0]++;
                        }
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (generation != loadGeneration
                                    || isFinishing() || isDestroyed()) {
                                return;
                            }
                            if (code == 0) {
                                info.gitChanges = count[0];
                                if (adapter != null) {
                                    adapter.notifyDataSetChanged();
                                }
                            }
                            countNextProject(repos, index + 1, generation);
                        });
                    }
                });
    }

    /** Current git branch from .git/HEAD, or null (not a repo). */
    private static String readBranch(File project) {
        try {
            File git = new File(project, ".git");
            File head = new File(git, "HEAD");
            if (git.isFile()) {
                // Worktree/submodule: ".git" file points at the real dir.
                String pointer = new String(FileIo.readFileBytes(git),
                        StandardCharsets.UTF_8).trim();
                if (!pointer.startsWith("gitdir:")) {
                    return null;
                }
                File real = new File(pointer.substring(7).trim());
                if (!real.isAbsolute()) {
                    real = new File(project, real.getPath());
                }
                head = new File(real, "HEAD");
            }
            if (!head.isFile()) {
                return null;
            }
            String text = new String(FileIo.readFileBytes(head),
                    StandardCharsets.UTF_8).trim();
            String prefix = "ref: refs/heads/";
            return text.startsWith(prefix) ? text.substring(prefix.length()) : null;
        } catch (Exception e) {
            return null;
        }
    }

    /** All / Java / Kotlin / Xtend filter chips above the list. */
    private void buildLanguageChips() {
        LinearLayout row = findViewById(R.id.language_chips);
        if (row == null) {
            return;
        }
        row.removeAllViews();
        for (String language : new String[]{"All", "Java", "Kotlin", "Xtend"}) {
            TextView chip = new TextView(this);
            chip.setText(language);
            chip.setTextSize(13);
            chip.setPadding(dp(14), dp(7), dp(14), dp(7));
            boolean selected = language.equals(languageFilter);
            chip.setTextColor(selected ? Palette.onPrimary : Palette.muted);
            chip.setBackground(selected
                    ? roundBg(Palette.primary, 999, null)
                    : roundBg(Palette.card, 999, Palette.border));
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    LinearLayout.LayoutParams.WRAP_CONTENT,
                    LinearLayout.LayoutParams.WRAP_CONTENT);
            if (row.getChildCount() > 0) {
                params.leftMargin = dp(8);
            }
            chip.setLayoutParams(params);
            chip.setOnClickListener(v -> {
                languageFilter = language;
                buildLanguageChips();
                applyFilter(searchInput == null ? ""
                        : searchInput.getText().toString());
            });
            row.addView(chip);
        }
    }

    /** Applies the home search filter to the project list. */
    private void applyFilter(String query) {
        String q = query == null ? "" : query.trim().toLowerCase(Locale.ROOT);
        displayed.clear();
        for (ProjectInfo info : projects) {
            if (("All".equals(languageFilter)
                            || languageFilter.equalsIgnoreCase(info.language))
                    && (q.isEmpty()
                    || info.dir.getName().toLowerCase(Locale.ROOT).contains(q)
                    || (info.language != null
                            && info.language.toLowerCase(Locale.ROOT).contains(q))
                    || (info.branch != null
                            && info.branch.toLowerCase(Locale.ROOT).contains(q)))) {
                displayed.add(info);
            }
        }
        adapter.notifyDataSetChanged();
        // Subtitle carries the real count; while searching it
        // shows how many projects match.
        if (subtitleView != null) {
            if (!q.isEmpty()) {
                subtitleView.setText(displayed.size() == 1
                        ? "1 matching project"
                        : displayed.size() + " matching projects");
            } else if (projects.isEmpty()) {
                subtitleView.setText("No projects yet");
            } else {
                String text = projects.size() == 1
                        ? "1 active workspace"
                        : projects.size() + " active workspaces";
                if (GitHubAccount.isConnected(this)) {
                    text += " synced with GitHub";
                }
                subtitleView.setText(text);
            }
        }
        boolean empty = displayed.isEmpty();
        if (empty && emptyMessageView != null) {
            emptyMessageView.setText(!q.isEmpty() && !projects.isEmpty()
                    ? getString(R.string.home_search_empty, query.trim())
                    : "No projects yet.\nTap New Project to create your first extension.");
        }
        emptyView.setVisibility(empty ? View.VISIBLE : View.GONE);
        projectList.setVisibility(empty ? View.GONE : View.VISIBLE);
    }

    // ------------------------------------------------------------------
    // Migrate — import a project ZIP from the homepage (item 3)
    // ------------------------------------------------------------------

    /** Migrate now has its own screen (Stitch Migrate): the picker,
     * detection, conversion progress and success card all live there. */
    private void openMigratePicker() {
        if (projectsDir == null) {
            return;
        }
        MigrateActivity.start(this, projectsDir);
    }


    // ------------------------------------------------------------------
    // Clone — right from home. A public repository clones straight
    // away; a private one uses the connected GitHub account, and
    // without a connection the user is told to connect first
    // instead of getting a raw git error.
    // ------------------------------------------------------------------

    private void showCloneDialog() {
        if (projectsDir == null) {
            return;
        }
        boolean connected = GitHubAccount.isConnected(this);
        int pad = dp(20);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setPadding(pad, dp(18), pad, dp(22));

        // Header: back + title.
        LinearLayout header = new LinearLayout(this);
        header.setGravity(android.view.Gravity.CENTER_VERTICAL);
        ImageButton close = new ImageButton(this);
        close.setImageResource(R.drawable.ic_arrow_back);
        close.setColorFilter(Palette.text);
        close.setBackground(roundBg(Palette.card, 14, Palette.border));
        close.setPadding(dp(11), dp(11), dp(11), dp(11));
        close.setContentDescription(getString(R.string.close));
        header.addView(close, new LinearLayout.LayoutParams(dp(44), dp(44)));
        TextView title = dialogText("Clone Repository", 22, Palette.text, true);
        LinearLayout.LayoutParams titleParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        titleParams.leftMargin = dp(14);
        header.addView(title, titleParams);
        root.addView(header);

        // Fields card.
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackground(roundBg(Palette.card, 20, Palette.border));
        card.setPadding(dp(18), dp(18), dp(18), dp(18));
        LinearLayout.LayoutParams cardParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        cardParams.topMargin = dp(20);
        root.addView(card, cardParams);

        card.addView(dialogText("Git Repository URL", 14, Palette.muted, false));
        EditText urlInput = dialogInput(R.string.git_clone_hint, true);
        card.addView(urlInput, fieldParams());

        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        LinearLayout.LayoutParams rowParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        rowParams.topMargin = dp(18);
        card.addView(row, rowParams);

        LinearLayout branchBox = new LinearLayout(this);
        branchBox.setOrientation(LinearLayout.VERTICAL);
        branchBox.addView(dialogText("Branch", 14, Palette.muted, false));
        EditText branchInput = new EditText(this);
        branchInput.setHint("Default branch");
        styleField(branchInput);
        branchInput.setSingleLine(true);
        branchBox.addView(branchInput, fieldParams());
        row.addView(branchBox, new LinearLayout.LayoutParams(
                0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));

        LinearLayout authBox = new LinearLayout(this);
        authBox.setOrientation(LinearLayout.VERTICAL);
        authBox.addView(dialogText("Authentication", 14, Palette.muted, false));
        TextView authView = dialogText(connected
                ? "GitHub: " + GitHubAccount.displayName(this)
                : "Connect GitHub", 14, Palette.primary, false);
        authView.setBackground(roundBg(Palette.elevated, 14, null));
        authView.setPadding(dp(14), 0, dp(14), 0);
        authView.setGravity(android.view.Gravity.CENTER_VERTICAL);
        authView.setSingleLine(true);
        authView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        authView.setClickable(true);
        authView.setFocusable(true);
        LinearLayout.LayoutParams authParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(54));
        authParams.topMargin = dp(8);
        authBox.addView(authView, authParams);
        LinearLayout.LayoutParams authBoxParams = new LinearLayout.LayoutParams(
                0, LinearLayout.LayoutParams.WRAP_CONTENT, 1);
        authBoxParams.leftMargin = dp(14);
        row.addView(authBox, authBoxParams);

        TextView destLabel = dialogText("Destination Folder", 14, Palette.muted, false);
        LinearLayout.LayoutParams destLabelParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.WRAP_CONTENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        destLabelParams.topMargin = dp(18);
        card.addView(destLabel, destLabelParams);
        TextView destView = dialogText(projectsDir.getAbsolutePath(), 14,
                Palette.text, false);
        destView.setTypeface(android.graphics.Typeface.MONOSPACE);
        destView.setBackground(roundBg(Palette.elevated, 14, null));
        destView.setPadding(dp(16), 0, dp(16), 0);
        destView.setGravity(android.view.Gravity.CENTER_VERTICAL);
        destView.setSingleLine(true);
        destView.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        card.addView(destView, new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(54)));
        // Destination follows the URL as it is typed.
        urlInput.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void afterTextChanged(Editable s) {
                String name = GitBridge.deriveCloneName(s.toString().trim());
                destView.setText(name == null
                        ? projectsDir.getAbsolutePath()
                        : new File(projectsDir, name).getAbsolutePath());
            }
        });

        // Progress card, shown while cloning.
        LinearLayout progressCard = new LinearLayout(this);
        progressCard.setOrientation(LinearLayout.VERTICAL);
        progressCard.setBackground(roundBg(Palette.card, 20, Palette.border));
        progressCard.setPadding(dp(18), dp(16), dp(18), dp(16));
        progressCard.setVisibility(View.GONE);
        LinearLayout.LayoutParams progressParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        progressParams.topMargin = dp(14);
        root.addView(progressCard, progressParams);
        TextView progressTitle = dialogText("Receiving objects…", 15,
                Palette.text, false);
        progressCard.addView(progressTitle);
        ProgressBar progressBar = new ProgressBar(this, null,
                android.R.attr.progressBarStyleHorizontal);
        progressBar.setIndeterminate(true);
        progressBar.getIndeterminateDrawable().setColorFilter(
                Palette.primary, android.graphics.PorterDuff.Mode.SRC_IN);
        LinearLayout.LayoutParams barParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(8));
        barParams.topMargin = dp(12);
        progressCard.addView(progressBar, barParams);
        TextView progressText = dialogText("", 13, Palette.muted, false);
        progressText.setTypeface(android.graphics.Typeface.MONOSPACE);
        progressText.setMaxLines(4);
        LinearLayout.LayoutParams progressTextParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT,
                LinearLayout.LayoutParams.WRAP_CONTENT);
        progressTextParams.topMargin = dp(10);
        progressCard.addView(progressText, progressTextParams);

        // Clone button.
        TextView cloneButton = dialogText("↓  Clone Repository", 17,
                Palette.onPrimary, true);
        cloneButton.setGravity(android.view.Gravity.CENTER);
        cloneButton.setBackground(roundBg(Palette.primary, 18, null));
        cloneButton.setClickable(true);
        cloneButton.setFocusable(true);
        LinearLayout.LayoutParams cloneParams = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(60));
        cloneParams.topMargin = dp(20);
        root.addView(cloneButton, cloneParams);

        android.widget.ScrollView scroll = new android.widget.ScrollView(this);
        scroll.addView(root);
        AlertDialog dialog = new AlertDialog.Builder(this)
                .setView(scroll)
                .create();
        close.setOnClickListener(v -> dialog.dismiss());
        authView.setOnClickListener(v -> {
            dialog.dismiss();
            if (connected) {
                showMyReposForClone();
            } else {
                GitActivity.startAccount(this, projectsDir);
            }
        });
        cloneButton.setOnClickListener(v -> {
            String url = urlInput.getText().toString().trim();
            if (GitBridge.hasEmbeddedCredentials(url)) {
                urlInput.setError(getString(R.string.git_url_credentials));
                return;
            }
            if (!GitBridge.isCloneInput(url)) {
                urlInput.setError(getString(R.string.git_clone_invalid));
                return;
            }
            cloneButton.setEnabled(false);
            cloneButton.setText("Cloning…");
            progressCard.setVisibility(View.VISIBLE);
            progressTitle.setText("Receiving objects…");
            cloneFromHome(url, branchInput.getText().toString().trim(),
                    new CloneUi(dialog, progressCard, progressTitle,
                            progressText, cloneButton));
        });
        dialog.show();
        styleDialogWindow(dialog);
        urlInput.requestFocus();
        Dialogs.showKeyboard(this, urlInput);
    }

    /** The clone dialog pieces the clone run updates in place. */
    private static final class CloneUi {
        final AlertDialog dialog;
        final View progressCard;
        final TextView progressTitle;
        final TextView progressText;
        final TextView cloneButton;

        CloneUi(AlertDialog dialog, View progressCard, TextView progressTitle,
                TextView progressText, TextView cloneButton) {
            this.dialog = dialog;
            this.progressCard = progressCard;
            this.progressTitle = progressTitle;
            this.progressText = progressText;
            this.cloneButton = cloneButton;
        }
    }

    private TextView dialogText(String text, int sizeSp, int color,
                                boolean medium) {
        TextView view = new TextView(this);
        view.setText(text);
        view.setTextSize(sizeSp);
        view.setTextColor(color);
        if (medium) {
            view.setTypeface(android.graphics.Typeface.create(
                    "sans-serif-medium", android.graphics.Typeface.NORMAL));
        }
        return view;
    }

    private void styleField(EditText input) {
        input.setBackground(roundBg(Palette.elevated, 14, null));
        input.setTextColor(Palette.text);
        input.setHintTextColor(Palette.muted);
        input.setTextSize(15);
        input.setPadding(dp(16), 0, dp(16), 0);
    }

    private EditText dialogInput(int hintRes, boolean uri) {
        EditText input = new EditText(this);
        input.setHint(hintRes);
        input.setInputType(android.text.InputType.TYPE_CLASS_TEXT
                | (uri ? android.text.InputType.TYPE_TEXT_VARIATION_URI : 0));
        input.setSingleLine(true);
        styleField(input);
        return input;
    }

    private LinearLayout.LayoutParams fieldParams() {
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                LinearLayout.LayoutParams.MATCH_PARENT, dp(54));
        params.topMargin = dp(8);
        return params;
    }

    /** Full-width dark sheet, like the design screens. */
    private void styleDialogWindow(AlertDialog dialog) {
        if (dialog.getWindow() == null) {
            return;
        }
        dialog.getWindow().setBackgroundDrawable(roundBg(Palette.bg, 24, null));
        dialog.getWindow().setLayout(
                android.view.WindowManager.LayoutParams.MATCH_PARENT,
                android.view.WindowManager.LayoutParams.WRAP_CONTENT);
    }

    /** My repositories, picked one clones into the projects folder. */
    private void showMyReposForClone() {
        GitBridge.showRepoPicker(this, projectsDir, url -> cloneFromHome(url, "", null));
    }

    private void cloneFromHome(String url, String branch, CloneUi ui) {
        if (GitBridge.hasEmbeddedCredentials(url)) {
            Toasts.show(this, R.string.git_url_credentials,
                    Toast.LENGTH_LONG);
            resetCloneUi(ui);
            return;
        }
        String name = GitBridge.deriveCloneName(url);
        if (name == null || projectsDir == null) {
            Toasts.show(this, R.string.git_clone_invalid,
                    Toast.LENGTH_LONG);
            resetCloneUi(ui);
            return;
        }
        File target = new File(projectsDir, name);
        if (target.exists()) {
            Toasts.show(this, R.string.git_clone_exists,
                    Toast.LENGTH_LONG);
            resetCloneUi(ui);
            return;
        }
        Dialogs.Progress progress = null;
        if (ui == null) {
            progress = Dialogs.showProgress(this,
                    getString(R.string.git_clone_running, name), null);
            progress.update(getString(R.string.git_loading));
        }
        final Dialogs.Progress progressDialog = progress;

        CliBridge.runCli(this,
                new String[]{"git", "clone", url, target.getAbsolutePath()},
                projectsDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final StringBuilder output = new StringBuilder();

                    @Override public void onOutput(String line) {
                        runOnUiThread(() -> {
                            output.append(line).append('\n');
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            if (ui != null) {
                                ui.progressText.setText(lastLines(output));
                            } else if (progressDialog != null) {
                                progressDialog.update(output.toString());
                            }
                        });
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            if (progressDialog != null) {
                                progressDialog.dismiss();
                            }
                            if (code == 0) {
                                if (branch != null && !branch.isEmpty()) {
                                    checkoutBranch(target, name, branch, ui);
                                } else {
                                    finishClone(name, ui);
                                }
                                return;
                            }
                            resetCloneUi(ui);
                            String out = output.toString();
                            boolean authProblem = out.contains("sign-in failed")
                                    || out.contains("authentication")
                                    || out.contains("authorization");
                            if (authProblem
                                    && !GitHubAccount.isConnected(MainActivity.this)) {
                                if (ui != null) {
                                    ui.dialog.dismiss();
                                }
                                Dialogs.showConfirm(MainActivity.this,
                                        getString(R.string.git_connect_title),
                                        getString(R.string.git_clone_connect_first),
                                        getString(R.string.git_connect), false,
                                        () -> GitActivity.startAccount(
                                                MainActivity.this, projectsDir));
                            } else if (authProblem) {
                                Toasts.show(MainActivity.this,
                                        R.string.git_clone_no_access,
                                        Toast.LENGTH_LONG);
                            } else {
                                // The real reason, on screen — not a
                                // bare toast (phone report 2026-12-25).
                                GitBridge.showGitError(MainActivity.this, out);
                            }
                            loadProjects();
                        });
                    }
                });
    }

    /** Last few output lines, for the clone progress card. */
    private static String lastLines(StringBuilder output) {
        String[] lines = output.toString().trim().split("\n");
        StringBuilder tail = new StringBuilder();
        for (int i = Math.max(0, lines.length - 4); i < lines.length; i++) {
            if (tail.length() > 0) {
                tail.append('\n');
            }
            tail.append(lines[i]);
        }
        return tail.toString();
    }

    private void resetCloneUi(CloneUi ui) {
        if (ui == null) {
            return;
        }
        ui.cloneButton.setEnabled(true);
        ui.cloneButton.setText("↓  Clone Repository");
        ui.progressTitle.setText("Clone failed");
    }

    private void finishClone(String name, CloneUi ui) {
        if (ui != null) {
            ui.dialog.dismiss();
        }
        Toasts.show(this, getString(R.string.git_clone_done, name),
                Toast.LENGTH_SHORT);
        loadProjects();
    }

    /** Branch asked for in the clone dialog: check it out after clone. */
    private void checkoutBranch(File target, String name, String branch,
                                CloneUi ui) {
        if (ui != null) {
            ui.progressTitle.setText("Checking out " + branch + "…");
        }
        CliBridge.runCli(this, new String[]{"git", "checkout", branch},
                target, GitHubAccount.env(this), new CliBridge.CliListener() {
                    private final StringBuilder output = new StringBuilder();

                    @Override public void onOutput(String line) {
                        output.append(line).append('\n');
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            if (code != 0) {
                                Toasts.show(MainActivity.this,
                                        "Cloned, but branch \"" + branch
                                                + "\" could not be checked out",
                                        Toast.LENGTH_LONG);
                            }
                            finishClone(name, ui);
                        });
                    }
                });
    }

    private static final int MENU_PROJECT_GIT = 1;
    private static final int MENU_PROJECT_TERMINAL = 2;
    private static final int MENU_PROJECT_RENAME = 3;
    private static final int MENU_PROJECT_DELETE = 4;

    /** Long-press menu on a project row: Git / terminal / rename / delete. */
    private void showProjectMenu(View anchor, ProjectInfo info) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(0, MENU_PROJECT_GIT, 0, R.string.home_git);
        menu.getMenu().add(0, MENU_PROJECT_TERMINAL, 1, R.string.home_terminal);
        menu.getMenu().add(0, MENU_PROJECT_RENAME, 2, R.string.home_rename);
        menu.getMenu().add(0, MENU_PROJECT_DELETE, 3, R.string.home_delete);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
            switch (item.getItemId()) {
                case MENU_PROJECT_GIT:
                    GitActivity.start(this, info.dir);
                    return true;
                case MENU_PROJECT_TERMINAL:
                    TerminalActivity.start(this, info.dir, null);
                    return true;
                case MENU_PROJECT_RENAME:
                    showRenameProjectDialog(info);
                    return true;
                case MENU_PROJECT_DELETE:
                    showDeleteProjectDialog(info);
                    return true;
                default:
                    return false;
            }
        });
        menu.show();
    }

    /**
     * Rename: the shared input dialog, prefilled with the current
     * name. The name must follow the same rule as a new project
     * (letters, digits, underscore, starting with a letter), which
     * also keeps it a plain folder name — no path separators, no
     * "..". The folder itself is renamed on disk and the list
     * reloads; an existing folder with the new name, or a failed
     * rename, is a Toast and nothing changes.
     */
    private void showRenameProjectDialog(ProjectInfo info) {
        String oldName = info.dir.getName();
        Dialogs.showTextInput(this, R.string.project_rename_title,
                R.string.project_rename_hint, oldName,
                text -> {
                    if (!isValidProjectName(text)) {
                        return getString(R.string.name_invalid);
                    }
                    if (text.equals(oldName)) {
                        return getString(R.string.project_rename_same);
                    }
                    return null;
                },
                text -> renameProject(info, text));
    }

    private void renameProject(ProjectInfo info, String newName) {
        File parent = info.dir.getParentFile();
        if (parent == null || !info.dir.isDirectory()) {
            Toasts.show(this, getString(R.string.project_rename_failed,
                    info.dir.getName()), Toast.LENGTH_LONG);
            loadProjects();
            return;
        }
        File target = new File(parent, newName);
        // A case-only rename ("myapp" -> "MyApp") targets the same
        // folder on a case-insensitive filesystem — that is not a
        // clash. Any other existing folder with the name is.
        boolean sameFolder = false;
        try {
            sameFolder = target.getCanonicalPath()
                    .equalsIgnoreCase(info.dir.getCanonicalPath());
        } catch (IOException ignored) {
            // Fall through: the exists() check below still applies.
        }
        if (target.exists() && !sameFolder) {
            Toasts.show(this, getString(R.string.project_rename_exists, newName),
                    Toast.LENGTH_LONG);
            return;
        }
        if (!info.dir.renameTo(target)) {
            Toasts.show(this, getString(R.string.project_rename_failed,
                    info.dir.getName()), Toast.LENGTH_LONG);
            loadProjects();
            return;
        }
        moveBuildStatus(info.dir, target);
        Toasts.show(this, getString(R.string.project_renamed, newName),
                Toast.LENGTH_SHORT);
        loadProjects();
    }

    /**
     * The last-build badge is stored per project path (see
     * BuildStatus); carry it over a rename so the badge does not
     * vanish, and drop it when the project is deleted.
     */
    private void moveBuildStatus(File from, File to) {
        SharedPreferences prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        String keyFrom = "last_build|" + from.getAbsolutePath();
        String value = prefs.getString(keyFrom, null);
        if (value == null) {
            return;
        }
        SharedPreferences.Editor editor = prefs.edit().remove(keyFrom);
        if (to != null) {
            editor.putString("last_build|" + to.getAbsolutePath(), value);
        }
        editor.apply();
    }

    /**
     * Delete: a confirmation naming the project first — this removes
     * the whole folder and cannot be undone. The recursive delete
     * runs off the UI thread (a project with build output and a .git
     * can hold thousands of files); the list reloads when it ends.
     */
    private void showDeleteProjectDialog(ProjectInfo info) {
        String name = info.dir.getName();
        Dialogs.showConfirm(this,
                getString(R.string.project_delete_title, name),
                getString(R.string.project_delete_body, name),
                getString(R.string.project_delete_confirm), true,
                () -> deleteProject(info));
    }

    /** Hidden sibling a project is renamed to while it deletes. */
    static final String DELETING_PREFIX = ".aixfy-deleting-";

    /**
     * Delete runs in the background and never freezes the app.
     * The folder is first renamed to a hidden name in the same
     * folder — one instant step — so it leaves the list at once
     * and nothing can open it half-deleted. Then the tree is
     * counted and deleted in parallel with a live progress card
     * (items done of total, percent). Cancel stops between
     * items and renames what is left back to the project name.
     */
    private void deleteProject(ProjectInfo info) {
        String name = info.dir.getName();
        // Safety: only ever delete a direct child of the projects
        // folder — never the projects folder itself, never anything
        // outside it, whatever the list happened to hold.
        if (!isDirectChildOfProjectsDir(info.dir)) {
            Toasts.show(this, getString(R.string.project_delete_failed, name),
                    Toast.LENGTH_LONG);
            loadProjects();
            return;
        }
        AtomicBoolean cancelled = new AtomicBoolean();
        Dialogs.Progress[] holder = new Dialogs.Progress[1];
        Dialogs.Progress progress = Dialogs.showProgress(this,
                getString(R.string.project_deleting, name), () -> {
                    cancelled.set(true);
                    if (holder[0] != null) {
                        holder[0].setCancelling(
                                getString(R.string.delete_stopping));
                    }
                });
        holder[0] = progress;
        progress.update(getString(R.string.delete_counting, 0));
        new Thread(() -> {
            File parent = info.dir.getParentFile();
            File trash = new File(parent, DELETING_PREFIX + name
                    + "-" + System.currentTimeMillis());
            File target = info.dir;
            boolean renamed = parent != null && info.dir.renameTo(trash);
            if (renamed) {
                target = trash;
                runOnUiThread(this::loadProjects);
            }
            final File deleting = target;
            long[] lastShown = {0};
            FileIo.DeleteResult result = FileIo.deleteTreeFast(deleting,
                    cancelled, new FileIo.DeleteProgress() {
                        @Override public void onCounting(int found) {
                            showDeleteProgress(progress, lastShown,
                                    -1, found);
                        }

                        @Override public void onDeleting(int done, int total) {
                            showDeleteProgress(progress, lastShown,
                                    done, total);
                        }
                    });
            if (result.cancelled && renamed && deleting.exists()
                    && !info.dir.exists()) {
                deleting.renameTo(info.dir);
            }
            final boolean success = result.complete() && !deleting.exists();
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                progress.dismiss();
                if (result.cancelled) {
                    Toasts.show(this, getString(
                            R.string.project_delete_cancelled, name),
                            Toast.LENGTH_LONG);
                } else if (success) {
                    moveBuildStatus(info.dir, null);
                    Toasts.show(this, getString(R.string.project_deleted, name),
                            Toast.LENGTH_SHORT);
                } else {
                    // Put a half-deleted project back in the list
                    // under its own name instead of hiding it.
                    if (renamed && deleting.exists() && !info.dir.exists()) {
                        deleting.renameTo(info.dir);
                    }
                    Toasts.show(this,
                            getString(R.string.project_delete_failed, name),
                            Toast.LENGTH_LONG);
                }
                loadProjects();
            });
        }, "aixfy-delete-project").start();
    }

    /** Progress card updates, throttled so the UI never floods. */
    private void showDeleteProgress(Dialogs.Progress progress,
                                    long[] lastShown, int done, int total) {
        long now = System.currentTimeMillis();
        if (now - lastShown[0] < 120 && done != total) {
            return;
        }
        lastShown[0] = now;
        runOnUiThread(() -> {
            if (isFinishing() || isDestroyed()) {
                return;
            }
            if (done < 0) {
                progress.update(getString(R.string.delete_counting, total));
            } else {
                int percent = total == 0 ? 100
                        : (int) (done * 100L / total);
                progress.update(percent,
                        getString(R.string.delete_progress, done, total));
            }
        });
    }

    private boolean isDirectChildOfProjectsDir(File dir) {
        if (projectsDir == null || dir == null) {
            return false;
        }
        try {
            File parent = dir.getCanonicalFile().getParentFile();
            return parent != null
                    && parent.getPath().equals(projectsDir.getCanonicalPath());
        } catch (IOException e) {
            return false;
        }
    }

    /**
     * A delete the app was killed in the middle of leaves a
     * hidden ".aixfy-deleting-…" folder behind. It was already
     * confirmed, so finish deleting it quietly in the background
     * instead of letting it sit there taking space forever.
     */
    private static final java.util.Set<String> cleaningTrash =
            java.util.Collections.synchronizedSet(new java.util.HashSet<>());

    private void cleanLeftoverDeletes(File root) {
        File[] children = root.listFiles();
        if (children == null) {
            return;
        }
        for (File child : children) {
            if (!child.getName().startsWith(DELETING_PREFIX)
                    || !cleaningTrash.add(child.getAbsolutePath())) {
                continue;
            }
            new Thread(() -> {
                try {
                    FileIo.deleteTreeFast(child, null, null);
                } finally {
                    cleaningTrash.remove(child.getAbsolutePath());
                }
            }, "aixfy-delete-cleanup").start();
        }
    }

    private void showOverflowMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.home_migrate);
        menu.getMenu().add(R.string.home_github);
        menu.getMenu().add(R.string.home_clone);
        menu.getMenu().add(R.string.home_settings);
        menu.getMenu().add(R.string.home_change_folder);
        menu.getMenu().add(R.string.home_about);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
            if (item.getTitle().equals(getString(R.string.home_migrate))) {
                openMigratePicker();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_clone))) {
                showCloneDialog();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_github))) {
                // The source-control screen holds the account
                // connection (device sign-in / my repos).
                if (projectsDir != null) {
                    GitActivity.startAccount(this, projectsDir);
                }
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_settings))) {
                SettingsActivity.start(this);
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_change_folder))) {
                openFolderPicker();
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_about))) {
                Dialogs.showMessage(this, getString(R.string.app_name),
                        getString(R.string.onboarding_subtitle));
                return true;
            }
            return false;
        });
        menu.show();
    }

    // ------------------------------------------------------------------
    // Create project — delegates to the real CLI via CliBridge
    // ------------------------------------------------------------------

    private void showCreateDialog() {
        View view = LayoutInflater.from(this).inflate(R.layout.dialog_create_project, null);
        EditText nameInput = view.findViewById(R.id.input_name);
        EditText packageInput = view.findViewById(R.id.input_package);
        EditText authorInput = view.findViewById(R.id.input_author);
        TextView locationView = view.findViewById(R.id.txt_create_location);

        // Stitch surfaces: card, fields, teal Create button.
        view.findViewById(R.id.create_card)
                .setBackground(roundBg(Palette.card, 20, Palette.border));
        view.findViewById(R.id.btn_create_close)
                .setBackground(roundBg(Palette.card, 14, Palette.border));
        view.findViewById(R.id.create_location_box)
                .setBackground(roundBg(Palette.elevated, 14, null));
        view.findViewById(R.id.btn_create_project)
                .setBackground(roundBg(Palette.primary, 18, null));
        for (EditText input : new EditText[]{nameInput, packageInput, authorInput}) {
            input.setBackground(roundBg(Palette.elevated, 14, null));
        }
        // Author prefilled from the connected GitHub account.
        String author = GitHubAccount.displayName(this);
        if (author != null) {
            int cut = author.indexOf(" (");
            if (cut > 0) {
                author = author.substring(0, cut);
            }
            authorInput.setText(author.replace("@", "").trim());
        }
        // Location follows the project name as it is typed.
        Runnable refreshLocation = () -> {
            String name = nameInput.getText().toString().trim();
            locationView.setText(projectsDir == null ? ""
                    : name.isEmpty() ? projectsDir.getAbsolutePath()
                    : new File(projectsDir, name).getAbsolutePath());
        };
        refreshLocation.run();
        nameInput.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void afterTextChanged(Editable s) {
                refreshLocation.run();
            }
        });

        // Language cards (Java / Kotlin / Xtend), selected = teal.
        final View[] langCards = {
                view.findViewById(R.id.btn_lang_java),
                view.findViewById(R.id.btn_lang_kotlin),
                view.findViewById(R.id.btn_lang_xtend)};
        final TextView[] langNames = {
                view.findViewById(R.id.txt_lang_java),
                view.findViewById(R.id.txt_lang_kotlin),
                view.findViewById(R.id.txt_lang_xtend)};
        final TextView[] langSubs = {
                view.findViewById(R.id.txt_lang_java_sub),
                view.findViewById(R.id.txt_lang_kotlin_sub),
                view.findViewById(R.id.txt_lang_xtend_sub)};
        final String[] languages = {"Java", "Kotlin", "Xtend"};
        final String[] selectedLang = {"Java"};
        Runnable refreshLangCards = () -> {
            for (int i = 0; i < langCards.length; i++) {
                boolean selected = languages[i].equals(selectedLang[0]);
                GradientDrawable bg = roundBg(selected ? Palette.primaryContainer : Palette.card,
                        18, selected ? Palette.primary : Palette.border);
                if (selected) {
                    bg.setStroke(dp(2), Palette.primary);
                }
                langCards[i].setBackground(bg);
                langNames[i].setTextColor(
                        selected ? Palette.primary : Palette.text);
                langSubs[i].setTextColor(
                        selected ? Palette.primary : Palette.muted);
            }
        };
        for (int i = 0; i < langCards.length; i++) {
            final int index = i;
            langCards[i].setOnClickListener(v -> {
                selectedLang[0] = languages[index];
                refreshLangCards.run();
                // Warm the language daemon while the rest of
                // the dialog is filled in — a new project's
                // first build must not pay the cold compile.
                DaemonPrewarm.warmForLanguage(this, languages[index]);
            });
        }
        refreshLangCards.run();

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setView(view)
                .create();
        view.findViewById(R.id.btn_create_close)
                .setOnClickListener(v -> dialog.dismiss());
        view.findViewById(R.id.btn_create_cancel)
                .setOnClickListener(v -> dialog.dismiss());
        view.findViewById(R.id.btn_create_project).setOnClickListener(v -> {
            String name = nameInput.getText().toString().trim();
            String pkg = packageInput.getText().toString().trim();
            String authorName = authorInput.getText().toString().trim();
            String lang = selectedLang[0];
            // Clear stale errors first: a field fixed since the
            // last attempt must not keep showing its old error.
            nameInput.setError(null);
            packageInput.setError(null);
            authorInput.setError(null);
            if (!isValidProjectName(name)) {
                nameInput.setError(getString(R.string.name_invalid));
                return;
            }
            if (!isValidPackage(pkg)) {
                packageInput.setError(getString(R.string.package_invalid));
                return;
            }
            if (authorName.isEmpty()) {
                authorInput.setError(getString(R.string.field_required));
                return;
            }
            dialog.dismiss();
            runCreate(name, pkg, authorName, lang);
        });
        dialog.show();
        styleDialogWindow(dialog);
        nameInput.requestFocus();
        Dialogs.showKeyboard(this, nameInput);
    }

    static boolean isValidProjectName(String name) {
        return name.matches("[A-Za-z][A-Za-z0-9_]*");
    }

    static boolean isValidPackage(String pkg) {
        return pkg.matches("[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)+");
    }

    private void runCreate(String name, String pkg, String author, String lang) {
        AlertDialog progress = new AlertDialog.Builder(this)
                .setTitle(R.string.create_running)
                // Never a blank wait: setup progress lines stream
                // into this message (via CliBridge) while the
                // bundle extracts, then the CLI output follows.
                .setMessage(TermuxSetup.isBundleReady(this)
                        ? "Creating project..."
                        : "Preparing the tools first — progress below...")
                .setCancelable(false)
                .create();
        progress.show();
        TextView messageView = progress.findViewById(android.R.id.message);

        // Fire-and-forget listener form of CliBridge.runCli: output is
        // streamed line by line on a background thread; onExit fires
        // once with the CLI's exit code (1 when it could not start).
        CliBridge.runCli(this,
                new String[]{"create", name, "--package", pkg, "--author", author, "--language", lang},
                projectsDir,
                new CliBridge.CliListener() {
                    private final StringBuilder output = new StringBuilder();

                    @Override
                    public void onOutput(String line) {
                        runOnUiThread(() -> {
                            output.append(line).append('\n');
                            if (messageView != null
                                    && !isFinishing() && !isDestroyed()) {
                                messageView.setText(output.toString());
                            }
                        });
                    }

                    @Override
                    public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            progress.dismiss();
                            if (code == 0) {
                                Toasts.show(MainActivity.this,
                                        R.string.create_done, Toast.LENGTH_SHORT);
                                loadProjects();
                                // Warm the new project's daemon set
                                // right away (also records the
                                // language for launch prewarm).
                                DaemonPrewarm.warmForProject(
                                        MainActivity.this,
                                        new File(projectsDir, name));
                            } else {
                                // The full CLI output, not just an
                                // exit code in a toast.
                                showCreateError(output.toString(), code);
                                loadProjects();
                            }
                        });
                    }
                });
    }

    /** Create failure: full output in a scrollable, selectable dialog. */
    private void showCreateError(String output, int code) {
        String text = output == null ? "" : output.trim();
        if (text.isEmpty()) {
            text = getString(R.string.create_failed, code);
        }
        TextView view = new TextView(this);
        view.setText(text);
        view.setTextSize(13);
        view.setTextColor(Palette.text);
        view.setTypeface(android.graphics.Typeface.MONOSPACE);
        view.setTextIsSelectable(true);
        int pad = Math.round(16 * getResources().getDisplayMetrics().density);
        view.setPadding(pad, pad, pad, pad);
        android.widget.ScrollView scroll = new android.widget.ScrollView(this);
        scroll.addView(view);
        new AlertDialog.Builder(this)
                .setTitle(R.string.create_failed_title)
                .setView(scroll)
                .setPositiveButton(android.R.string.ok, null)
                .show();
    }

    // ------------------------------------------------------------------
    // Model + adapter
    // ------------------------------------------------------------------

    static final class ProjectInfo {
        final File dir;
        final String language;
        final long lastModified;
        /** Last build result, or null when the project never built in-app. */
        final BuildStatus.Status buildStatus;
        /** Current git branch, or null when not a repo. */
        final String branch;
        /** Changed files vs the last commit; -1 until counted. */
        int gitChanges = -1;

        ProjectInfo(File dir, String language, long lastModified,
                    BuildStatus.Status buildStatus, String branch) {
            this.dir = dir;
            this.language = language;
            this.lastModified = lastModified;
            this.buildStatus = buildStatus;
            this.branch = branch;
        }
    }

    private static final class ProjectAdapter extends BaseAdapter {
        private final Context context;
        private final List<ProjectInfo> items;
        private final int avatarPx;
        /** Decoded logos, keyed by project path + modified time (max 32). */
        private final Map<String, android.graphics.Bitmap> iconCache =
                new LinkedHashMap<String, android.graphics.Bitmap>(32, 0.75f, true) {
                    @Override
                    protected boolean removeEldestEntry(
                            Map.Entry<String, android.graphics.Bitmap> eldest) {
                        return size() > 32;
                    }
                };

        ProjectAdapter(Context context, List<ProjectInfo> items) {
            this.context = context;
            this.items = items;
            this.avatarPx = context.getResources()
                    .getDimensionPixelSize(R.dimen.avatar_size);
        }

        @Override public int getCount() { return items.size(); }
        @Override public ProjectInfo getItem(int position) { return items.get(position); }
        @Override public long getItemId(int position) { return position; }

        @Override
        public View getView(int position, View convertView, ViewGroup parent) {
            View view = convertView;
            if (view == null) {
                view = LayoutInflater.from(context).inflate(R.layout.item_project, parent, false);
            }
            ProjectInfo info = getItem(position);
            String name = info.dir.getName();
            String lang = info.language != null ? info.language
                    : context.getString(R.string.project_language_unknown);
            int accent = langColor(lang);
            int density = Math.round(context.getResources()
                    .getDisplayMetrics().density);

            // Card + tinted icon square, Stitch colours.
            GradientDrawable card = new GradientDrawable();
            card.setColor(Palette.card);
            card.setCornerRadius(20 * density);
            card.setStroke(density, Palette.border);
            view.setBackground(card);
            GradientDrawable iconBox = new GradientDrawable();
            iconBox.setColor(iconTint(lang));
            iconBox.setCornerRadius(16 * density);
            view.findViewById(R.id.project_icon_box).setBackground(iconBox);

            view.<TextView>findViewById(R.id.txt_project_name).setText(name);
            // The extension's main logo when one exists, else the
            // initial avatar (item 17). The logo is decoded once per
            // project and cached — scrolling never re-decodes.
            TextView avatarView = view.findViewById(R.id.txt_project_avatar);
            ImageView iconView = view.findViewById(R.id.img_project_icon);
            android.graphics.Bitmap icon = cachedIcon(info);
            if (icon != null) {
                iconView.setImageBitmap(icon);
                iconView.setVisibility(View.VISIBLE);
                avatarView.setVisibility(View.GONE);
            } else {
                iconView.setVisibility(View.GONE);
                iconView.setImageBitmap(null);
                avatarView.setVisibility(View.VISIBLE);
                avatarView.setTextColor(accent);
                avatarView.setText(
                        name.isEmpty() ? "?" : name.substring(0, 1).toUpperCase(Locale.ROOT));
            }
            GradientDrawable dot = new GradientDrawable();
            dot.setShape(GradientDrawable.OVAL);
            dot.setColor(accent);
            view.findViewById(R.id.lang_dot).setBackground(dot);
            view.<TextView>findViewById(R.id.txt_project_lang).setText(lang);
            TextView branchView = view.findViewById(R.id.txt_project_branch);
            if (info.branch == null || info.branch.isEmpty()) {
                branchView.setVisibility(View.GONE);
            } else {
                branchView.setVisibility(View.VISIBLE);
                branchView.setText(info.branch);
            }
            view.<TextView>findViewById(R.id.txt_project_modified)
                    .setText(relativeTime(info.lastModified));
            // Last build result, when the project built in-app
            // (recorded by the terminal — see BuildStatus). Green on
            // success, red on failure; hidden when never built.
            TextView changesView = view.findViewById(R.id.txt_project_changes);
            if (info.gitChanges > 0) {
                changesView.setVisibility(View.VISIBLE);
                changesView.setText("\u25cf " + info.gitChanges
                        + (info.gitChanges == 1
                        ? " uncommitted change" : " uncommitted changes"));
                changesView.setTextColor(Palette.warning);
            } else if (info.gitChanges == 0 && info.branch != null) {
                changesView.setVisibility(View.VISIBLE);
                changesView.setText("\u2713 All changes committed");
                changesView.setTextColor(Palette.success);
            } else {
                changesView.setVisibility(View.GONE);
            }
            TextView buildView = view.findViewById(R.id.txt_project_build);
            String buildLine = BuildStatus.format(info.buildStatus);
            if (buildLine == null) {
                buildView.setVisibility(View.GONE);
            } else {
                buildView.setVisibility(View.VISIBLE);
                buildView.setText(buildLine);
                buildView.setTextColor(info.buildStatus.ok
                        ? Palette.success : Palette.error);
            }
            return view;
        }

        private static int langColor(String lang) {
            if ("Kotlin".equals(lang)) {
                return Palette.primary;
            }
            if ("Java".equals(lang)) {
                return Palette.warning;
            }
            if ("Xtend".equals(lang)) {
                return Palette.info;
            }
            return Palette.muted;
        }

        private static int iconTint(String lang) {
            if ("Kotlin".equals(lang)) {
                return Palette.primaryContainer;
            }
            if ("Java".equals(lang)) {
                return Palette.warningContainer;
            }
            if ("Xtend".equals(lang)) {
                return Palette.infoContainer;
            }
            return Palette.elevated;
        }

        /** Short relative time, like the design: 2m ago, Yesterday. */
        private static String relativeTime(long when) {
            long diff = System.currentTimeMillis() - when;
            if (diff < DateUtils.MINUTE_IN_MILLIS) {
                return "Just now";
            }
            if (diff < DateUtils.HOUR_IN_MILLIS) {
                return (diff / DateUtils.MINUTE_IN_MILLIS) + "m ago";
            }
            if (diff < DateUtils.DAY_IN_MILLIS) {
                return (diff / DateUtils.HOUR_IN_MILLIS) + "h ago";
            }
            if (diff < 2 * DateUtils.DAY_IN_MILLIS) {
                return "Yesterday";
            }
            if (diff < 7 * DateUtils.DAY_IN_MILLIS) {
                return (diff / DateUtils.DAY_IN_MILLIS) + "d ago";
            }
            return DateUtils.formatDateTime(null, when,
                    DateUtils.FORMAT_SHOW_DATE | DateUtils.FORMAT_ABBREV_MONTH);
        }

        /** Cached circular logo for a project, or null (initial avatar). */
        private android.graphics.Bitmap cachedIcon(ProjectInfo info) {
            String key = info.dir.getAbsolutePath() + "|" + info.lastModified;
            android.graphics.Bitmap cached = iconCache.get(key);
            if (cached != null) {
                return cached;
            }
            android.graphics.Bitmap icon = ProjectIcon.loadCircular(info.dir, avatarPx);
            if (icon != null) {
                iconCache.put(key, icon);
            }
            return icon;
        }
    }
}
