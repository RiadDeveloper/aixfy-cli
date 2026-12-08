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
import android.util.Log;
import android.text.format.DateUtils;
import android.view.LayoutInflater;
import android.view.MenuItem;
import android.view.View;
import android.view.ViewGroup;
import android.widget.ArrayAdapter;
import android.widget.BaseAdapter;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.ListView;
import android.widget.PopupMenu;
import android.widget.Spinner;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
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
    private static final int REQ_MIGRATE_PICK = 1004;
    private static final int REQ_STORAGE_PERMISSION = 1005;

    /** True once the Android 7-10 storage permission has been asked for. */
    private static final String KEY_STORAGE_PERM_ASKED = "storage_perm_asked";

    private View onboardingView;
    private View homeView;
    private Button fabCreate;
    private ListView projectList;
    private View emptyView;
    private TextView folderPathView;
    private String themeAtCreate;

    private File projectsDir;
    private final List<ProjectInfo> projects = new ArrayList<>();
    private ProjectAdapter adapter;

    @Override
    protected void attachBaseContext(Context base) {
        // Applies the Settings theme choice (system/light/dark) before
        // anything is inflated — see AppSettings.wrapContext.
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        CrashLog.install(this);
        themeAtCreate = AppSettings.getTheme(this);
        setContentView(R.layout.activity_main);

        onboardingView = findViewById(R.id.onboarding_view);
        homeView = findViewById(R.id.home_view);
        fabCreate = findViewById(R.id.fab_create);
        projectList = findViewById(R.id.list_projects);
        emptyView = findViewById(R.id.txt_empty);
        folderPathView = findViewById(R.id.txt_folder_path);

        adapter = new ProjectAdapter(this, projects);
        projectList.setAdapter(adapter);
        projectList.setOnItemClickListener((parent, view, position, id) -> {
            ProjectInfo info = projects.get(position);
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
        // Long-press: Git view and terminal for this project (the tap
        // itself opens the editor, as before).
        projectList.setOnItemLongClickListener((parent, view, position, id) -> {
            ProjectInfo info = projects.get(position);
            showProjectMenu(view, info);
            return true;
        });

        fabCreate.setOnClickListener(v -> showCreateDialog());
        findViewById(R.id.btn_migrate).setOnClickListener(v -> openMigratePicker());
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
                TermuxSetup.setupIfNeeded(MainActivity.this,
                        line -> Log.i("MainActivity", "termux: " + line));
            } catch (IOException e) {
                Log.w("MainActivity", "Termux setup failed", e);
                String reason = TermuxSetup.setupFailureReason(MainActivity.this);
                if (reason == null || reason.isEmpty()) {
                    reason = e.getMessage();
                }
                final String message = "Aixfy setup failed: " + reason
                        + " It will retry when you reopen the app.";
                runOnUiThread(() -> Toast.makeText(MainActivity.this,
                        message, Toast.LENGTH_LONG).show());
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
        findViewById(R.id.btn_notif).setVisibility(needed && !granted ? View.VISIBLE : View.GONE);
        findViewById(R.id.btn_notif_skip).setVisibility(needed && !granted ? View.VISIBLE : View.GONE);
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
        } else if (requestCode == REQ_MIGRATE_PICK && resultCode == RESULT_OK && data != null) {
            Uri zipUri = data.getData();
            if (zipUri != null) {
                runMigrate(zipUri);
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
        projects.clear();
        File[] children = projectsDir.listFiles();
        if (children != null) {
            Arrays.sort(children, Comparator.comparing(File::getName, String.CASE_INSENSITIVE_ORDER));
            for (File child : children) {
                if (child.isDirectory() && !child.getName().startsWith(".")) {
                    // Language is detected from the real sources, not
                    // from aixfy.yml — see ProjectMeta (item 16).
                    // Last build status comes from SharedPreferences
                    // (recorded by the terminal — see BuildStatus).
                    projects.add(new ProjectInfo(child,
                            ProjectMeta.detectLanguage(child), child.lastModified(),
                            BuildStatus.get(this, child)));
                }
            }
        }
        adapter.notifyDataSetChanged();
        boolean empty = projects.isEmpty();
        emptyView.setVisibility(empty ? View.VISIBLE : View.GONE);
        projectList.setVisibility(empty ? View.GONE : View.VISIBLE);
    }

    // ------------------------------------------------------------------
    // Migrate — import a project ZIP from the homepage (item 3)
    // ------------------------------------------------------------------

    private void openMigratePicker() {
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.setType("application/zip");
        startActivityForResult(intent, REQ_MIGRATE_PICK);
    }

    /**
     * Runs a Migrate import on a background thread: copy the picked
     * ZIP into the cache, unzip + detect the format, then either
     * import it directly (aixfy project / plain source tree) or hand
     * it to the CLI's {@code migrate} (Rush / Fast / AI2 / template —
     * the CLI is the only thing that knows those formats).
     */
    private void runMigrate(final Uri zipUri) {
        AlertDialog progress = new AlertDialog.Builder(this)
                .setTitle(R.string.migrate_running)
                .setMessage("")
                .setCancelable(false)
                .create();
        progress.show();
        final TextView messageView = progress.findViewById(android.R.id.message);
        final StringBuilder migrateOutput = new StringBuilder();

        new Thread(() -> {
            String error = null;
            File tmpZip = null;
            File stageDir = null;
            File destDir = null;
            ProjectImport.Format format = null;
            try {
                tmpZip = new File(getCacheDir(),
                        "aixfy-migrate-" + System.currentTimeMillis() + ".zip");
                try (InputStream in = getContentResolver().openInputStream(zipUri);
                     OutputStream out = new FileOutputStream(tmpZip)) {
                    if (in == null) {
                        throw new IOException("Could not read the picked file.");
                    }
                    byte[] buf = new byte[8192];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        out.write(buf, 0, n);
                    }
                }
                stageDir = new File(getCacheDir(),
                        "aixfy-migrate-" + System.currentTimeMillis());
                ProjectImport.unzip(tmpZip, stageDir);
                File root = ProjectImport.unwrapSingleTopDir(stageDir);
                ProjectImport.Detection detection = ProjectImport.detect(root);
                format = detection.format;
                if (format == ProjectImport.Format.UNKNOWN) {
                    error = detection.reason;
                } else {
                    String name = ProjectImport.suggestName(root, format);
                    destDir = ProjectImport.uniqueDir(projectsDir, name);
                    if (format == ProjectImport.Format.AIXFY) {
                        error = ProjectImport.importAixfy(root, destDir);
                        if (error == null) {
                            destDir = null; // imported — keep it
                        }
                    } else if (format == ProjectImport.Format.SOURCE_TREE) {
                        error = ProjectImport.importSourceTree(root, destDir, name);
                        if (error == null) {
                            destDir = null; // imported — keep it
                        }
                    } else {
                        // Rush / Fast / AI2 / template: stage the tree
                        // as the project, then let the CLI convert it
                        // in place (runCliMigrate blocks until it exits).
                        if (!ProjectImport.moveDir(root, destDir)) {
                            error = getString(R.string.migrate_failed);
                        } else {
                            final File projectDir = destDir;
                            destDir = null; // owned by the migrate run now
                            String migrateError = runCliMigrate(format, projectDir,
                                    line -> {
                                        migrateOutput.append(line).append('\n');
                                        runOnUiThread(() -> {
                                            if (messageView != null) {
                                                messageView.setText(migrateOutput.toString());
                                            }
                                        });
                                    });
                            if (migrateError != null) {
                                ProjectImport.deleteTree(projectDir);
                                error = migrateError;
                            }
                        }
                    }
                }
            } catch (IOException e) {
                error = e.getMessage() != null ? e.getMessage()
                        : getString(R.string.migrate_failed);
            } finally {
                if (tmpZip != null) {
                    tmpZip.delete();
                }
                if (stageDir != null) {
                    ProjectImport.deleteTree(stageDir);
                }
                if (destDir != null) {
                    // A failed direct import leaves a half-written
                    // project behind — remove it, the ZIP is untouched.
                    ProjectImport.deleteTree(destDir);
                }
            }
            final String failure = error;
            final ProjectImport.Format doneFormat = format;
            runOnUiThread(() -> {
                progress.dismiss();
                if (failure == null) {
                    Toast.makeText(MainActivity.this,
                            R.string.migrate_done, Toast.LENGTH_SHORT).show();
                    loadProjects();
                } else {
                    showMigrateError(failure, doneFormat);
                }
            });
        }, "aixfy-migrate").start();
    }

    /**
     * Runs the CLI's {@code migrate} over an already-staged project
     * dir and blocks until it exits. Returns null on success, else a
     * human error (the last lines of the CLI's output).
     */
    private String runCliMigrate(ProjectImport.Format format, File projectDir,
                                 MigrateOutput outputListener) {
        final String[] args;
        switch (format) {
            case RUSH:
                args = new String[]{"migrate", "rush", projectDir.getAbsolutePath()};
                break;
            case FAST:
                args = new String[]{"migrate", "fast", projectDir.getAbsolutePath()};
                break;
            case TEMPLATE:
            case AI2: {
                String[] pair = ProjectImport.findTemplatePair(projectDir);
                if (pair == null) {
                    return getString(R.string.migrate_failed);
                }
                args = new String[]{"migrate",
                        format == ProjectImport.Format.TEMPLATE ? "template" : "ai2",
                        pair[0], pair[1]};
                break;
            }
            default:
                return getString(R.string.migrate_failed);
        }
        final Object lock = new Object();
        final int[] exitCode = {-1};
        final StringBuilder output = new StringBuilder();
        CliBridge.runCli(this, args, projectDir, new CliBridge.CliListener() {
            @Override
            public void onOutput(String line) {
                output.append(line).append('\n');
                outputListener.onLine(line);
            }

            @Override
            public void onExit(int code) {
                synchronized (lock) {
                    exitCode[0] = code;
                    lock.notifyAll();
                }
            }
        });
        synchronized (lock) {
            while (exitCode[0] < 0) {
                try {
                    lock.wait();
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    return getString(R.string.migrate_failed);
                }
            }
        }
        if (exitCode[0] == 0) {
            return null;
        }
        String tail = lastLines(output.toString(), 8);
        return getString(R.string.migrate_cli_failed, exitCode[0])
                + (tail.isEmpty() ? "" : "\n\n" + tail);
    }

    /** One output line from a {@code migrate} run (for the progress dialog). */
    interface MigrateOutput {
        void onLine(String line);
    }

    private static String lastLines(String text, int count) {
        if (text == null || text.isEmpty()) {
            return "";
        }
        String[] lines = text.split("\n");
        int start = Math.max(0, lines.length - count);
        StringBuilder out = new StringBuilder();
        for (int i = start; i < lines.length; i++) {
            if (out.length() > 0) {
                out.append('\n');
            }
            out.append(lines[i]);
        }
        return out.toString();
    }

    private void showMigrateError(String reason, ProjectImport.Format format) {
        String title = getString(R.string.migrate_failed_title);
        String body = reason;
        if (format == ProjectImport.Format.UNKNOWN) {
            body = reason + "\n\n" + getString(R.string.migrate_formats);
        }
        new AlertDialog.Builder(this)
                .setTitle(title)
                .setMessage(body)
                .setPositiveButton(android.R.string.ok, null)
                .show();
    }

    /** Long-press menu on a project row: Git view / terminal. */
    private void showProjectMenu(View anchor, ProjectInfo info) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.home_git);
        menu.getMenu().add(R.string.home_terminal);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
            if (item.getTitle().equals(getString(R.string.home_git))) {
                GitActivity.start(this, info.dir);
                return true;
            }
            if (item.getTitle().equals(getString(R.string.home_terminal))) {
                TerminalActivity.start(this, info.dir, null);
                return true;
            }
            return false;
        });
        menu.show();
    }

    private void showOverflowMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.home_settings);
        menu.getMenu().add(R.string.home_change_folder);
        menu.getMenu().add(R.string.home_about);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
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
        Spinner languageSpinner = view.findViewById(R.id.spinner_language);
        ArrayAdapter<String> langAdapter = new ArrayAdapter<>(this,
                android.R.layout.simple_spinner_item,
                new String[]{"Java", "Kotlin", "Xtend"});
        langAdapter.setDropDownViewResource(android.R.layout.simple_spinner_dropdown_item);
        languageSpinner.setAdapter(langAdapter);

        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(R.string.create_title)
                .setView(view)
                .setPositiveButton(R.string.create_button, null) // set below, to validate first
                .setNegativeButton(R.string.create_cancel, null)
                .create();
        dialog.setOnShowListener(d -> {
            nameInput.requestFocus();
            Dialogs.showKeyboard(this, nameInput);
            dialog.getButton(AlertDialog.BUTTON_POSITIVE)
                .setOnClickListener(v -> {
                    String name = nameInput.getText().toString().trim();
                    String pkg = packageInput.getText().toString().trim();
                    String author = authorInput.getText().toString().trim();
                    String lang = (String) languageSpinner.getSelectedItem();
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
                .setMessage("")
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
                            if (messageView != null) {
                                messageView.setText(output.toString());
                            }
                        });
                    }

                    @Override
                    public void onExit(int code) {
                        runOnUiThread(() -> {
                            progress.dismiss();
                            if (code == 0) {
                                Toast.makeText(MainActivity.this,
                                        R.string.create_done, Toast.LENGTH_SHORT).show();
                                loadProjects();
                            } else {
                                Toast.makeText(MainActivity.this,
                                        getString(R.string.create_failed, code),
                                        Toast.LENGTH_LONG).show();
                            }
                        });
                    }
                });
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
            ((TextView) view.findViewById(R.id.txt_project_name)).setText(name);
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
            langView.setText(info.language != null ? info.language
                    : context.getString(R.string.project_language_unknown));
            ((TextView) view.findViewById(R.id.txt_project_modified)).setText(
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
