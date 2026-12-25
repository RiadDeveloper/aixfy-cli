package com.riaddeveloper.aixfy;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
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
import android.widget.ListView;
import android.widget.PopupMenu;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Comparator;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;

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
    private View fabCreate;
    private ListView projectList;
    private View emptyView;
    private TextView folderPathView;
    private TextView projectCountView;
    private TextView setupStatusView;
    private EditText searchInput;
    private String themeAtCreate;

    private File projectsDir;
    private final List<ProjectInfo> projects = new ArrayList<>();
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
        fabCreate = findViewById(R.id.fab_create);
        projectList = findViewById(R.id.list_projects);
        emptyView = findViewById(R.id.txt_empty);
        folderPathView = findViewById(R.id.txt_folder_path);

        projectCountView = findViewById(R.id.txt_project_count);
        setupStatusView = findViewById(R.id.txt_setup_status);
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
                Toast.makeText(MainActivity.this,
                        getString(R.string.editor_open_failed)
                                + " (" + CrashLog.shortCauseChain(e) + ")",
                        Toast.LENGTH_LONG).show();
            }
        });
        // Long-press: Git view, terminal, rename and delete for this
        // project (the tap itself opens the editor, as before).
        projectList.setOnItemLongClickListener((parent, view, position, id) -> {
            ProjectInfo info = displayed.get(position);
            showProjectMenu(view, info);
            return true;
        });

        fabCreate.setOnClickListener(v -> showCreateDialog());
        findViewById(R.id.btn_migrate).setOnClickListener(v -> openMigratePicker());
        findViewById(R.id.btn_clone_home).setOnClickListener(v -> showCloneDialog());
        findViewById(R.id.btn_menu).setOnClickListener(v -> showOverflowMenu(v));
        findViewById(R.id.btn_settings).setOnClickListener(v -> SettingsActivity.start(this));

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
                        if ("Termux setup complete.".equals(line)) {
                            setupStatusView.setVisibility(View.GONE);
                        } else {
                            setupStatusView.setText(line);
                            setupStatusView.setVisibility(View.VISIBLE);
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
                    Toast.makeText(MainActivity.this,
                            message, Toast.LENGTH_LONG).show();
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
        findViewById(R.id.btn_storage).setEnabled(!storageOk);
        findViewById(R.id.txt_storage_done).setVisibility(storageOk ? View.VISIBLE : View.GONE);
        findViewById(R.id.btn_folder).setEnabled(storageOk);

        String saved = getSharedPreferences(PREFS_NAME, MODE_PRIVATE)
                .getString(KEY_PROJECTS_DIR, null);
        projectsDir = saved != null ? new File(saved) : null;
        if (projectsDir != null && !projectsDir.isDirectory()) {
            projectsDir = null;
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
        fabCreate.setVisibility(View.GONE);
    }

    private void showHome() {
        onboardingView.setVisibility(View.GONE);
        homeView.setVisibility(View.VISIBLE);
        fabCreate.setVisibility(View.VISIBLE);
        folderPathView.setText(getString(R.string.folder_picked, projectsDir.getAbsolutePath()));
        loadProjects();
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
                    Toast.makeText(this, R.string.folder_invalid, Toast.LENGTH_LONG).show();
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
        Dialogs.showTextInput(this, R.string.folder_manual_title,
                R.string.folder_manual_hint,
                projectsDir != null ? projectsDir.getAbsolutePath() : null,
                text -> {
                    File dir = new File(text);
                    if (dir.isDirectory() && dir.canRead() && dir.canWrite()) {
                        return null;
                    }
                    return getString(R.string.folder_invalid);
                },
                text -> saveProjectsDir(new File(text)));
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
            List<ProjectInfo> found = new ArrayList<>();
            File[] children = root.listFiles();
            if (children != null) {
                Arrays.sort(children, Comparator.comparing(File::getName,
                        String.CASE_INSENSITIVE_ORDER));
                for (File child : children) {
                    if (child.isDirectory()
                            && !child.getName().startsWith(".")) {
                        found.add(new ProjectInfo(child,
                                ProjectMeta.detectLanguage(child),
                                child.lastModified(),
                                BuildStatus.get(MainActivity.this, child)));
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
            });
        }, "aixfy-home-scan").start();
    }

    /** Applies the home search filter to the project list. */
    private void applyFilter(String query) {
        String q = query == null ? "" : query.trim().toLowerCase(Locale.ROOT);
        displayed.clear();
        for (ProjectInfo info : projects) {
            if (q.isEmpty() || info.dir.getName().toLowerCase(Locale.ROOT).contains(q)) {
                displayed.add(info);
            }
        }
        adapter.notifyDataSetChanged();
        // The count follows the filter: searching shows how
        // many projects match, not the unfiltered total.
        if (projectCountView != null) {
            projectCountView.setText(String.valueOf(displayed.size()));
        }
        boolean empty = displayed.isEmpty();
        if (empty && emptyView instanceof TextView) {
            ((TextView) emptyView).setText(!q.isEmpty() && !projects.isEmpty()
                    ? getString(R.string.home_search_empty, query.trim())
                    : getString(R.string.home_empty));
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
        EditText urlInput = new EditText(this);
        urlInput.setHint(R.string.git_clone_hint);
        urlInput.setInputType(android.text.InputType.TYPE_CLASS_TEXT
                | android.text.InputType.TYPE_TEXT_VARIATION_URI);
        urlInput.setSingleLine(true);
        int pad = Math.round(16 * getResources().getDisplayMetrics().density);
        urlInput.setPadding(pad, pad, pad, pad);

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(R.string.git_clone_title)
                .setView(urlInput)
                .setPositiveButton(R.string.git_clone, null)
                .setNeutralButton(connected
                        ? R.string.git_my_repos : R.string.git_connect, null)
                .setNegativeButton(R.string.cancel, null)
                .create();
        dialog.setOnShowListener(d -> {
            urlInput.requestFocus();
            Dialogs.showKeyboard(this, urlInput);
            dialog.getButton(AlertDialog.BUTTON_POSITIVE)
                    .setOnClickListener(v -> {
                        String url = urlInput.getText().toString().trim();
                        if (GitBridge.hasEmbeddedCredentials(url)) {
                            urlInput.setError(getString(R.string.git_url_credentials));
                            return;
                        }
                        if (!GitBridge.isCloneInput(url)) {
                            urlInput.setError(getString(R.string.git_clone_invalid));
                            return;
                        }
                        dialog.dismiss();
                        cloneFromHome(url);
                    });
            dialog.getButton(AlertDialog.BUTTON_NEUTRAL)
                    .setOnClickListener(v -> {
                        dialog.dismiss();
                        if (connected) {
                            showMyReposForClone();
                        } else {
                            GitActivity.startAccount(this, projectsDir);
                        }
                    });
        });
        dialog.show();
    }

    /** My repositories, picked one clones into the projects folder. */
    private void showMyReposForClone() {
        GitBridge.showRepoPicker(this, projectsDir, this::cloneFromHome);
    }

    private void cloneFromHome(String url) {
        if (GitBridge.hasEmbeddedCredentials(url)) {
            Toast.makeText(this, R.string.git_url_credentials,
                    Toast.LENGTH_LONG).show();
            return;
        }
        String name = GitBridge.deriveCloneName(url);
        if (name == null || projectsDir == null) {
            Toast.makeText(this, R.string.git_clone_invalid,
                    Toast.LENGTH_LONG).show();
            return;
        }
        File target = new File(projectsDir, name);
        if (target.exists()) {
            Toast.makeText(this, R.string.git_clone_exists,
                    Toast.LENGTH_LONG).show();
            return;
        }
        AlertDialog progress = new AlertDialog.Builder(this)
                .setTitle(getString(R.string.git_clone_running, name))
                .setMessage(R.string.git_loading)
                .setCancelable(false)
                .create();
        progress.show();
        TextView messageView = progress.findViewById(android.R.id.message);

        CliBridge.runCli(this,
                new String[]{"git", "clone", url, target.getAbsolutePath()},
                projectsDir, GitHubAccount.env(this),
                new CliBridge.CliListener() {
                    private final StringBuilder output = new StringBuilder();

                    @Override public void onOutput(String line) {
                        runOnUiThread(() -> {
                            output.append(line).append('\n');
                            if (messageView != null
                                    && !isFinishing() && !isDestroyed()) {
                                messageView.setText(output.toString());
                            }
                        });
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            progress.dismiss();
                            if (code == 0) {
                                Toast.makeText(MainActivity.this,
                                        getString(R.string.git_clone_done, name),
                                        Toast.LENGTH_SHORT).show();
                                loadProjects();
                                return;
                            }
                            String out = output.toString();
                            boolean authProblem = out.contains("sign-in failed")
                                    || out.contains("authentication")
                                    || out.contains("authorization");
                            if (authProblem
                                    && !GitHubAccount.isConnected(MainActivity.this)) {
                                new AlertDialog.Builder(MainActivity.this)
                                        .setTitle(R.string.git_connect_title)
                                        .setMessage(R.string.git_clone_connect_first)
                                        .setPositiveButton(R.string.git_connect,
                                                (d, which) -> GitActivity.startAccount(
                                                        MainActivity.this, projectsDir))
                                        .setNegativeButton(R.string.cancel, null)
                                        .show();
                            } else if (authProblem) {
                                Toast.makeText(MainActivity.this,
                                        R.string.git_clone_no_access,
                                        Toast.LENGTH_LONG).show();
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
            Toast.makeText(this, getString(R.string.project_rename_failed,
                    info.dir.getName()), Toast.LENGTH_LONG).show();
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
            Toast.makeText(this, getString(R.string.project_rename_exists, newName),
                    Toast.LENGTH_LONG).show();
            return;
        }
        if (!info.dir.renameTo(target)) {
            Toast.makeText(this, getString(R.string.project_rename_failed,
                    info.dir.getName()), Toast.LENGTH_LONG).show();
            loadProjects();
            return;
        }
        moveBuildStatus(info.dir, target);
        Toast.makeText(this, getString(R.string.project_renamed, newName),
                Toast.LENGTH_SHORT).show();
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
        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(getString(R.string.project_delete_title, name))
                .setMessage(getString(R.string.project_delete_body, name))
                .setPositiveButton(R.string.project_delete_confirm,
                        (d, which) -> deleteProject(info))
                .setNegativeButton(R.string.cancel, null)
                .create();
        dialog.setOnShowListener(d -> dialog
                .getButton(AlertDialog.BUTTON_POSITIVE)
                .setTextColor(getColor(R.color.aixfy_error)));
        dialog.show();
    }

    private void deleteProject(ProjectInfo info) {
        String name = info.dir.getName();
        // Safety: only ever delete a direct child of the projects
        // folder — never the projects folder itself, never anything
        // outside it, whatever the list happened to hold.
        if (!isDirectChildOfProjectsDir(info.dir)) {
            Toast.makeText(this, getString(R.string.project_delete_failed, name),
                    Toast.LENGTH_LONG).show();
            loadProjects();
            return;
        }
        AlertDialog progress = new AlertDialog.Builder(this)
                .setMessage(getString(R.string.project_deleting, name))
                .setCancelable(false)
                .create();
        progress.show();
        new Thread(() -> {
            boolean deleted;
            try {
                deleted = deleteRecursively(info.dir, info.dir.getCanonicalPath());
            } catch (IOException e) {
                deleted = false;
            }
            final boolean success = deleted && !info.dir.exists();
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                progress.dismiss();
                if (success) {
                    moveBuildStatus(info.dir, null);
                    Toast.makeText(this, getString(R.string.project_deleted, name),
                            Toast.LENGTH_SHORT).show();
                } else {
                    Toast.makeText(this,
                            getString(R.string.project_delete_failed, name),
                            Toast.LENGTH_LONG).show();
                }
                loadProjects();
            });
        }, "aixfy-delete-project").start();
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
     * Deletes a folder tree, children first. A symlink inside the
     * project is deleted as a link, never followed into its target:
     * anything whose real path leaves the project folder is removed
     * with a plain delete() (which unlinks the link itself).
     * Read-only files (git objects) are made writable so the delete
     * can proceed. Returns false when anything could not be removed.
     */
    private static boolean deleteRecursively(File file, String rootCanonicalPath) {
        try {
            String canonical = file.getCanonicalPath();
            boolean insideRoot = canonical.equals(rootCanonicalPath)
                    || canonical.startsWith(rootCanonicalPath + File.separator);
            if (!insideRoot) {
                file.setWritable(true);
                return file.delete() || !file.exists();
            }
        } catch (IOException e) {
            return false;
        }
        boolean ok = true;
        if (file.isDirectory()) {
            File[] children = file.listFiles();
            if (children == null) {
                ok = false;
            } else {
                for (File child : children) {
                    if (!deleteRecursively(child, rootCanonicalPath)) {
                        ok = false;
                    }
                }
            }
        }
        file.setWritable(true);
        if (!file.delete() && file.exists()) {
            ok = false;
        }
        return ok;
    }

    private void showOverflowMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.home_github);
        menu.getMenu().add(R.string.home_clone);
        menu.getMenu().add(R.string.home_settings);
        menu.getMenu().add(R.string.home_change_folder);
        menu.getMenu().add(R.string.home_about);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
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
                new AlertDialog.Builder(this)
                        .setTitle(R.string.app_name)
                        .setMessage(R.string.onboarding_subtitle)
                        .setPositiveButton(android.R.string.ok, null)
                        .show();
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
        // Language is a 3-column selectable grid (Stitch dialog),
        // not a Spinner — same validation + creation logic as before.
        final Button[] langButtons = {
                view.findViewById(R.id.btn_lang_java),
                view.findViewById(R.id.btn_lang_kotlin),
                view.findViewById(R.id.btn_lang_xtend)};
        final String[] languages = {"Java", "Kotlin", "Xtend"};
        final String[] selectedLang = {"Java"};
        Runnable refreshLangButtons = () -> {
            for (int i = 0; i < langButtons.length; i++) {
                boolean selected = languages[i].equals(selectedLang[0]);
                langButtons[i].setBackgroundResource(selected
                        ? R.drawable.bg_lang_selected : R.drawable.bg_lang_unselected);
                langButtons[i].setTextColor(getColor(selected
                        ? R.color.aixfy_primary : R.color.aixfy_on_surface));
            }
        };
        for (int i = 0; i < langButtons.length; i++) {
            final int index = i;
            langButtons[i].setOnClickListener(v -> {
                selectedLang[0] = languages[index];
                refreshLangButtons.run();
                // Warm the language daemon while the rest of
                // the dialog is filled in — a new project's
                // first build must not pay the cold compile.
                DaemonPrewarm.warmForLanguage(this, languages[index]);
            });
        }
        refreshLangButtons.run();

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setView(view)
                .setPositiveButton(R.string.create_button, null) // set below, to validate first
                .setNegativeButton(R.string.create_cancel, null)
                .create();
        dialog.setOnShowListener(d -> {
            view.findViewById(R.id.btn_create_close)
                    .setOnClickListener(v -> dialog.dismiss());
            nameInput.requestFocus();
            Dialogs.showKeyboard(this, nameInput);
            dialog.getButton(AlertDialog.BUTTON_POSITIVE)
                .setOnClickListener(v -> {
                    String name = nameInput.getText().toString().trim();
                    String pkg = packageInput.getText().toString().trim();
                    String author = authorInput.getText().toString().trim();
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
                    if (author.isEmpty()) {
                        authorInput.setError(getString(R.string.field_required));
                        return;
                    }
                    dialog.dismiss();
                    runCreate(name, pkg, author, lang);
                });
        });
        dialog.show();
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
                                Toast.makeText(MainActivity.this,
                                        R.string.create_done, Toast.LENGTH_SHORT).show();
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

        ProjectInfo(File dir, String language, long lastModified,
                    BuildStatus.Status buildStatus) {
            this.dir = dir;
            this.language = language;
            this.lastModified = lastModified;
            this.buildStatus = buildStatus;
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
                avatarView.setText(
                        name.isEmpty() ? "?" : name.substring(0, 1).toUpperCase(Locale.ROOT));
            }
            TextView langView = view.findViewById(R.id.txt_project_lang);
            String lang = info.language != null ? info.language
                    : context.getString(R.string.project_language_unknown);
            langView.setText(lang);
            int badgeBg;
            int badgeColor;
            if ("Kotlin".equals(lang)) {
                badgeBg = R.drawable.bg_badge_kotlin;
                badgeColor = R.color.aixfy_primary;
            } else if ("Java".equals(lang)) {
                badgeBg = R.drawable.bg_badge_java;
                badgeColor = R.color.aixfy_tertiary;
            } else if ("Xtend".equals(lang)) {
                badgeBg = R.drawable.bg_badge_xtend;
                badgeColor = R.color.aixfy_secondary;
            } else {
                badgeBg = R.drawable.bg_badge_unknown;
                badgeColor = R.color.aixfy_on_surface_variant;
            }
            langView.setBackgroundResource(badgeBg);
            langView.setTextColor(context.getColor(badgeColor));
            view.<TextView>findViewById(R.id.txt_project_modified).setText(
                    context.getString(R.string.project_modified,
                            DateUtils.getRelativeTimeSpanString(info.lastModified,
                                    System.currentTimeMillis(), DateUtils.MINUTE_IN_MILLIS)));
            // Last build result, when the project built in-app
            // (recorded by the terminal — see BuildStatus). Green on
            // success, red on failure; hidden when never built.
            TextView buildView = view.findViewById(R.id.txt_project_build);
            String buildLine = BuildStatus.format(info.buildStatus);
            if (buildLine == null) {
                buildView.setVisibility(View.GONE);
            } else {
                buildView.setVisibility(View.VISIBLE);
                buildView.setText(buildLine);
                int colorRes = info.buildStatus.ok
                        ? R.color.aixfy_success : R.color.aixfy_error;
                buildView.setTextColor(context.getResources()
                        .getColor(colorRes, context.getTheme()));
            }
            return view;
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
