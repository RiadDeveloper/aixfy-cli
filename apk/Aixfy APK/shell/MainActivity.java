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
import android.widget.ListView;
import android.widget.PopupMenu;
import android.widget.Spinner;
import android.widget.TextView;
import android.widget.Toast;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileReader;
import java.io.IOException;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;
import java.util.Locale;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Launcher activity: first-run setup (storage permission, notification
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

    private static final Pattern LANGUAGE_LINE =
            Pattern.compile("^language\\s*:\\s*\"?([^\"\\s#]+)\"?");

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
            EditorActivity.start(MainActivity.this, info.dir);
        });

        fabCreate.setOnClickListener(v -> showCreateDialog());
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
        // first-run already completed for this version -- so this is
        // safe to run on every launch. A failed setup is shown to the
        // user as a Toast (never logcat alone again) and retried on
        // the next launch: setupIfNeeded re-runs first-run whenever
        // its completion marker is absent or stale.
        new Thread(() -> {
            LoopbackProxy.startAndPublish(MainActivity.this);
            try {
                TermuxSetup.setupIfNeeded(MainActivity.this,
                        line -> Log.i("MainActivity", "termux: " + line));
            } catch (IOException e) {
                Log.w("MainActivity", "Termux setup failed", e);
                String reason = TermuxSetup.firstRunFailureReason(MainActivity.this);
                if (reason == null || reason.isEmpty()) {
                    reason = e.getMessage();
                }
                final String message = "Aixfy setup failed: " + reason
                        + " It will retry when you reopen the app.";
                runOnUiThread(() -> Toast.makeText(MainActivity.this,
                        message, Toast.LENGTH_LONG).show());
            }
        }, "aixfy-first-run").start();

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

    static boolean hasStorageAccess() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            return Environment.isExternalStorageManager();
        }
        return Environment.getExternalStorageState().equals(Environment.MEDIA_MOUNTED);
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
        projects.clear();
        File[] children = projectsDir.listFiles();
        if (children != null) {
            Arrays.sort(children, Comparator.comparing(File::getName, String.CASE_INSENSITIVE_ORDER));
            for (File child : children) {
                if (child.isDirectory() && !child.getName().startsWith(".")) {
                    projects.add(new ProjectInfo(child, readLanguage(child), child.lastModified()));
                }
            }
        }
        adapter.notifyDataSetChanged();
        boolean empty = projects.isEmpty();
        emptyView.setVisibility(empty ? View.VISIBLE : View.GONE);
        projectList.setVisibility(empty ? View.GONE : View.VISIBLE);
    }

    /** Reads the `language:` key out of a project's aixfy.yml, if any. */
    static String readLanguage(File projectDir) {
        File yml = new File(projectDir, "aixfy.yml");
        if (!yml.isFile()) {
            return null;
        }
        try (BufferedReader reader = new BufferedReader(new FileReader(yml))) {
            String line;
            while ((line = reader.readLine()) != null) {
                Matcher m = LANGUAGE_LINE.matcher(line.trim());
                if (m.find()) {
                    return m.group(1);
                }
            }
        } catch (IOException ignored) {
            // Unreadable config: show the project without a language chip.
        }
        return null;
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

        ProjectInfo(File dir, String language, long lastModified) {
            this.dir = dir;
            this.language = language;
            this.lastModified = lastModified;
        }
    }

    private static final class ProjectAdapter extends BaseAdapter {
        private final Context context;
        private final List<ProjectInfo> items;

        ProjectAdapter(Context context, List<ProjectInfo> items) {
            this.context = context;
            this.items = items;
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
            ((TextView) view.findViewById(R.id.txt_project_avatar)).setText(
                    name.isEmpty() ? "?" : name.substring(0, 1).toUpperCase(Locale.ROOT));
            TextView langView = view.findViewById(R.id.txt_project_lang);
            langView.setText(info.language != null ? info.language
                    : context.getString(R.string.project_language_unknown));
            ((TextView) view.findViewById(R.id.txt_project_modified)).setText(
                    context.getString(R.string.project_modified,
                            DateUtils.getRelativeTimeSpanString(info.lastModified,
                                    System.currentTimeMillis(), DateUtils.MINUTE_IN_MILLIS)));
            return view;
        }
    }
}
