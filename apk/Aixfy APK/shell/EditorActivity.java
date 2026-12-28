package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.content.SharedPreferences;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.Editable;
import android.text.Layout;
import android.text.SpannableString;
import android.text.TextWatcher;
import android.text.style.ForegroundColorSpan;
import android.util.TypedValue;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.graphics.drawable.GradientDrawable;
import android.view.LayoutInflater;
import android.view.MenuItem;
import android.view.MotionEvent;
import android.view.View;
import android.view.ViewGroup;
import android.widget.ImageView;
import android.widget.PopupMenu;
import android.widget.ArrayAdapter;
import android.widget.BaseAdapter;
import android.widget.Button;
import android.widget.CheckBox;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ListView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.List;
import java.util.Set;
import java.util.zip.ZipEntry;
import java.util.zip.ZipOutputStream;
import java.util.concurrent.atomic.AtomicBoolean;

/**
 * VS Code-style project editor: collapsible file tree, multi-file tabs
 * with dirty dots + session restore, span-based syntax highlighting,
 * auto-indent + bracket auto-close + bracket matching,
 * find/replace, quick open, go to line, project-wide search,
 * word + snippet completion, undo/redo, and a Problems panel fed by
 * {@code aixfy check} / build output (see {@link ProblemStore}).
 * The bottom extra-keys row is gone (Stitch redesign): word/snippet
 * completion lives in the toolbar overflow menu instead.
 *
 * <p>Plain framework widgets only (no androidx/RecyclerView — see
 * DESIGN.md). Text files open in the editor; images open in a viewer
 * and other binary files show an info view instead of garbage.
 * Generated / VCS trees ({@code .git},
 * {@code .AIXFY}, {@code build}) are hidden from the tree.</p>
 *
 * <p>Settings wired in here (all read through {@link AppSettings}):
 * editor font size, tab size, line numbers, word wrap, auto-save
 * (via {@link AutosaveHelper}) and theme (via
 * {@code attachBaseContext} + recreate on change, like MainActivity).
 * Auto-save is ON by default; the manual Save button stays as well.</p>
 */
public class EditorActivity extends Activity {

    public static final String EXTRA_PROJECT_DIR = "project_dir";

    /** Open the editor for a project directory. */
    public static void start(Context context, File projectDir) {
        Intent intent = new Intent(context, EditorActivity.class);
        intent.putExtra(EXTRA_PROJECT_DIR, projectDir.getAbsolutePath());
        context.startActivity(intent);
    }

    private static final List<String> HIDDEN_DIRS = Arrays.asList(
            ".git", ".AIXFY", "build", ".gradle", ".idea");

    /** Max file size the editor will open (1 MB — editing is for sources). */
    private static final long MAX_EDITABLE_BYTES = 1024 * 1024;
    /** Max file size project search reads (bigger files are skipped). */
    private static final long MAX_SEARCH_BYTES = 512 * 1024;
    /** Highlight debounce after the last keystroke. */
    private static final long HIGHLIGHT_DELAY_MS = 250;

    private static final String PREF_TABS = "editor_open_tabs|";
    private static final String PREF_ACTIVE_TAB = "editor_active_tab|";
    /** Most tabs restored from the last session (a stale list never floods the strip). */
    private static final int MAX_RESTORED_TABS = 20;

    private File projectDir;
    private File selectedDir;
    /** Last explorer entry the user picked (file or folder); the
     *  Delete button acts on this, or on the viewer file. */
    private File explorerSelection;
    /** True after Discard: onPause must not autosave the edits away. */
    private boolean discarding;
    /** Files with a background read in flight + their afterOpen queue. */
    private final Map<String, List<Runnable>> pendingOpens = new HashMap<>();
    private String themeAtCreate;
    private boolean nightAtCreate;

    /** Collapsed folders in the tree, by absolute path. */
    private final Set<String> collapsedDirs = new HashSet<>();
    private final List<FileEntry> entries = new ArrayList<>();
    /** What the tree shows after the filter box (entries, filtered). */
    private final List<FileEntry> displayEntries = new ArrayList<>();
    private FileAdapter adapter;
    private ListView fileList;
    /** Git state per project-relative path: M/A/D/U/R. */
    private final Map<String, Character> gitFileState = new HashMap<>();
    /** How many changed files sit under each folder path. */
    private final Map<String, Integer> gitFolderCount = new HashMap<>();
    private boolean gitStatusRunning;
    private boolean gitStatusAgain;
    private TextView branchView;
    private TextView explorerPath;
    private EditText explorerFilter;

    /** Open tabs, in strip order; the active one owns the editor text. */
    private final List<OpenTab> tabs = new ArrayList<>();
    private OpenTab activeTab;
    private LinearLayout tabStrip;
    private View tabScroll;
    private List<CompletionHelper.Snippet> snippets;

    private View editorPane;
    private View editorEmpty;
    /** Breadcrumb line above the editor (active/viewed file path). */
    private TextView breadcrumb;
    /** File the breadcrumb names (active tab, or the viewer file). */
    private File breadcrumbFile;
    private TextView gutter;
    private CodeEditText codeEdit;
    private View saveButton;
    private View deleteButton;
    /** Left explorer sidebar (resizable) + the button that re-opens it when hidden. */
    private View sidebarView;
    private View sidebarShowButton;
    /** Collapsible terminal panel (hidden by default): real bash. */
    private View terminalPanel;
    private TerminalPanel terminal;
    private View terminalHost;
    private View outputPanel;
    private TextView outputTitle;
    private TextView outputStatus;
    private TextView outputLog;
    /** Panel tab: 0 Terminal, 1 Output, 2 Debug. */
    private int panelTab;
    private final StringBuilder checkOutput = new StringBuilder();
    /** Image / binary viewer pane. */
    private View viewerPane;
    private ImageView viewerImage;
    private TextView viewerInfo;
    private File viewerFile;
    private float viewerZoom = 1f;

    private AutosaveHelper autosave;
    private final EditHistory history = new EditHistory();
    private final Handler uiHandler = new Handler(Looper.getMainLooper());

    /** True while a file is being loaded into the editor (not a user edit). */
    private boolean loading;
    /** True while the editor itself is changing the text (auto-indent, …). */
    private boolean applyingEdit;
    /** Text + cursor captured before the current edit (for undo). */
    private String pendingHistoryText;
    private int pendingHistorySel;
    /** Last undo snapshot time; typing bursts share one snapshot. */
    private long lastHistoryAt;
    private boolean gutterPending;
    private final Runnable gutterRunnable = () -> {
        gutterPending = false;
        updateGutter();
    };
    private final Runnable cursorSpansRunnable =
            () -> refreshCursorSpans();

    private int tabSize = AppSettings.DEFAULT_TAB_SIZE;
    private boolean checkRunning;

    // Find in file -------------------------------------------------------
    private View findBar;
    private EditText findInput;
    private EditText replaceInput;
    private Button caseButton;
    private boolean findCaseSensitive;
    private final List<int[]> findMatches = new ArrayList<>();
    private int findCurrent = -1;
    private TextView findCountView;
    /** The edit the watcher just saw (for single-char auto-close). */
    private int lastEditStart;
    private int lastEditBefore;
    private int lastEditCount;

    // Problems panel -----------------------------------------------------
    private View problemsPanel;
    private TextView problemsTitle;
    /** Red icon + count in the title bar; tap re-opens the panel. */
    private View problemsBadge;
    private android.widget.ImageView problemsBadgeIcon;
    private TextView problemsBadgeCount;
    private View problemsEmpty;
    private View problemsCopyButton;
    private View problemsSelectAllButton;
    /** True after the user closed the panel: restoring the last
     *  list on resume must not pop it back open (the badge stays). */
    private boolean problemsDismissed;
    /** Long-press selection mode: tap rows to (de)select, copy the set. */
    private boolean problemsSelecting;
    /** Problems tab: true = Errors, false = Warnings. */
    private boolean problemsShowErrors = true;
    /** Rows on show, as indices into problems (tab filter applied). */
    private final List<Integer> problemDisplay = new ArrayList<>();
    private final List<ProblemParser.Problem> problems = new ArrayList<>();
    private ProblemAdapter problemAdapter;
    private final ProblemStore.Listener problemListener =
            (dir, list) -> {
                if (dir != null && dir.equals(projectDir)) {
                    showProblems(list);
                }
            };

    private final Runnable highlightRunnable = new Runnable() {
        @Override
        public void run() {
            if (activeTab == null || codeEdit == null) {
                return;
            }
            Editable text = codeEdit.getText();
            if (text == null) {
                return;
            }
            SyntaxHighlighter.highlight(EditorActivity.this, text, activeTab.file.getName());
            refreshCursorSpans();
            refreshFindSpans();
        }
    };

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
        setContentView(R.layout.activity_editor);

        // A null or empty project-dir extra used to NPE the File
        // constructor below — refuse to open instead of crashing.
        Intent intent = getIntent();
        String dirPath = intent == null ? null : intent.getStringExtra(EXTRA_PROJECT_DIR);
        if (dirPath == null || dirPath.isEmpty()) {
            Toasts.show(this, R.string.editor_open_failed, Toast.LENGTH_LONG);
            finish();
            return;
        }
        projectDir = new File(dirPath);
        if (!projectDir.isDirectory()) {
            Toasts.show(this, R.string.editor_open_failed, Toast.LENGTH_LONG);
            finish();
            return;
        }
        selectedDir = projectDir;

        // Safety net: anything the open path still throws lands the
        // user back on the home list with the cause logged, instead
        // of a crash. finish() during onCreate never shows the editor.
        try {
            onCreateBody();
            // Project open: warm this project's needed daemons
            // in parallel (language-aware, background, deduped —
            // see DaemonPrewarm / PrewarmPlan).
            DaemonPrewarm.warmForProject(this, projectDir);
        } catch (Throwable t) {
            CrashLog.log(this, t);
            if (!(t instanceof MissingViewException)) {
                // requireView already toasted for a missing view.
                // The cause chain is the diagnosis: a bare class
                // name says nothing when the failure is an
                // ExceptionInInitializerError (real cause nested)
                // or a NoClassDefFoundError (missing class is the
                // message, not the name).
                Toasts.show(this, getString(R.string.editor_open_failed)
                        + " (" + CrashLog.shortCauseChain(t) + ")", Toast.LENGTH_LONG);
            }
            finish();
        }
    }

    /**
     * findViewById for a view onCreate cannot run without. A missing
     * view (layout/code drift) toasts, finishes the activity and
     * throws, so no later line can dereference the null — the
     * onCreate catch above logs it and finishes.
     */
    private <T extends View> T requireView(int id) {
        T view = findViewById(id);
        if (view == null) {
            Toasts.show(this, R.string.editor_open_failed, Toast.LENGTH_LONG);
            finish();
            throw new MissingViewException(id);
        }
        return view;
    }

    /** Thrown by {@link #requireView} — never escapes onCreate. */
    private static final class MissingViewException extends RuntimeException {
        private static final long serialVersionUID = 1L;

        MissingViewException(int id) {
            super("required view missing from layout: " + id);
        }
    }

    /** The old onCreate body, so the safety net above can wrap it. */
    private void onCreateBody() {
        snippets = CompletionHelper.loadSnippets(projectDir);

        TextView titleView = requireView(R.id.txt_project_title);
        titleView.setText(projectDir.getName());
        branchView = requireView(R.id.txt_project_branch);
        updateBranch();
        explorerPath = requireView(R.id.txt_explorer_path);
        explorerFilter = requireView(R.id.edt_explorer_filter);
        explorerFilter.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence c, int a, int b, int d) {}
            @Override public void onTextChanged(CharSequence c, int a, int b, int d) {}
            @Override public void afterTextChanged(Editable c) {
                applyExplorerFilter();
            }
        });
        requireView(R.id.btn_explorer_tree).setOnClickListener(v -> {
            explorerFilter.setText("");
            fileList.setSelection(0);
        });
        requireView(R.id.btn_explorer_collapse).setOnClickListener(v -> {
            List<File> dirs = new ArrayList<>();
            collectDirs(projectDir, dirs);
            for (File dir : dirs) {
                collapsedDirs.add(dir.getAbsolutePath());
            }
            persistCollapsedDirs();
            refreshTree();
        });
        requireView(R.id.btn_explorer_sync).setOnClickListener(v -> {
            updateBranch();
            refreshTree();
        });
        requireView(R.id.btn_explorer_more).setOnClickListener(
                v -> showEditorMenu(v));

        fileList = requireView(R.id.list_files);
        adapter = new FileAdapter(this, displayEntries);
        fileList.setAdapter(adapter);
        fileList.setOnItemClickListener((parent, view, position, id) -> {
            FileEntry entry = displayEntries.get(position);
            if (entry.file.isDirectory()) {
                String path = entry.file.getAbsolutePath();
                if (collapsedDirs.contains(path)) {
                    collapsedDirs.remove(path);
                } else {
                    collapsedDirs.add(path);
                }
                persistCollapsedDirs();
                // Smooth open/close: fade the tree in after the
                // toggle instead of a hard jump.
                fileList.setAlpha(0.35f);
                fileList.animate().alpha(1f).setDuration(160).start();
                selectedDir = entry.file;
                explorerSelection = entry.file;
                deleteButton.setVisibility(View.VISIBLE);
                refreshTree();
            } else {
                explorerSelection = entry.file;
                openFile(entry.file);
            }
        });
        fileList.setOnItemLongClickListener((parent, view, position, id) -> {
            showEntryMenu(displayEntries.get(position));
            return true;
        });

        tabStrip = requireView(R.id.layout_tabs);
        breadcrumb = requireView(R.id.txt_breadcrumb);
        editorPane = requireView(R.id.editor_pane);
        editorEmpty = requireView(R.id.txt_editor_empty);
        gutter = requireView(R.id.txt_gutter);
        codeEdit = requireView(R.id.edit_code);
        saveButton = requireView(R.id.btn_save);
        deleteButton = requireView(R.id.btn_delete);
        tabScroll = requireView(R.id.scroll_tabs);
        sidebarView = requireView(R.id.sidebar);
        sidebarShowButton = requireView(R.id.btn_sidebar_show);
        terminalPanel = requireView(R.id.panel_terminal);
        terminalHost = requireView(R.id.layout_terminal_host);
        terminal = new TerminalPanel(this, projectDir);
        ((android.widget.LinearLayout) terminalHost).addView(terminal,
                new android.widget.LinearLayout.LayoutParams(
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT,
                        android.widget.LinearLayout.LayoutParams.MATCH_PARENT));
        setupTerminalResize();
        setupPanelTabs();
        viewerPane = requireView(R.id.viewer_pane);
        viewerImage = requireView(R.id.img_viewer);
        viewerInfo = requireView(R.id.txt_viewer_info);
        setupViewer();

        codeEdit.addTextChangedListener(editorWatcher);
        codeEdit.setOnSelectionChangedListener((start, end) -> {
            // Debounced: clearing and re-adding cursor spans on
            // every keystroke stutters typing in a big file.
            uiHandler.removeCallbacks(cursorSpansRunnable);
            uiHandler.postDelayed(cursorSpansRunnable, 120);
        });
        // Width changes rewrap the text; the gutter follows.
        codeEdit.addOnLayoutChangeListener((v, l, t, r, b,
                ol, ot, orr, ob) -> {
            if (r - l != orr - ol) {
                gutterLines = -1;
                scheduleGutter();
            }
        });
        codeEdit.setOnScrollChangeListener((v, scrollX, scrollY, oldX, oldY) ->
                gutter.setScrollY(scrollY));
        codeEdit.setOnClickListener(v -> refreshCursorSpans());

        // Auto-save: construct + attach per AutosaveHelper's hook.
        // The saver writes the active tab; markSaved() is called by
        // saveOpenFile() after a manual save.
        autosave = new AutosaveHelper(this, codeEdit,
                requireView(R.id.txt_save_status),
                () -> saveOpenFile());
        autosave.attach();

        requireView(R.id.btn_back).setOnClickListener(v -> onBackPressed());
        saveButton.setOnClickListener(v -> saveOpenFileManual());
        requireView(R.id.btn_build).setOnClickListener(v -> startBuild());
        requireView(R.id.btn_github).setOnClickListener(
                v -> GitActivity.start(this, projectDir));
        requireView(R.id.btn_terminal_toggle).setOnClickListener(v -> toggleTerminalPanel());
        requireView(R.id.btn_editor_menu).setOnClickListener(v -> showEditorMenu(v));
        requireView(R.id.btn_add_file).setOnClickListener(v -> showAddDialog(false));
        requireView(R.id.btn_add_folder).setOnClickListener(v -> showAddDialog(true));
        deleteButton.setOnClickListener(v -> confirmDeleteSelected());
        requireView(R.id.btn_sidebar_toggle).setOnClickListener(v -> toggleSidebar(false));
        sidebarShowButton.setOnClickListener(v -> toggleSidebar(true));
        requireView(R.id.btn_explorer_toggle).setOnClickListener(v ->
                toggleSidebar(sidebarView.getVisibility() != View.VISIBLE));
        setupSidebarResize();

        setupFindBar();
        setupProblemsPanel();

        applyEditorSettings();
        restoreCollapsedDirs();
        refreshTree();
        restoreTabs();
        refreshTabs();
        updateUndoRedoButtons();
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
        // Back in the editor after a long absence the daemons
        // may have idle-exited; re-warm this project's needed
        // set (deduped to a no-op inside DaemonPrewarm's
        // re-warm windows).
        if (projectDir != null) {
            DaemonPrewarm.warmForProject(this, projectDir);
        }
        if (AppSettings.recreateIfThemeChanged(this, themeAtCreate)) {
            return;
        }
        if (branchView != null) {
            updateBranch();
        }
        refreshGitStatus();
        applyEditorSettings();
        if (autosave != null) {
            autosave.refreshFromSettings();
        }
        ProblemStore.addListener(problemListener);
        if (ProblemStore.hasLast(projectDir)) {
            // Apply even an empty list: a clean build while the
            // editor was away must clear the badge, not leave the
            // old problems showing. Restore badge + list only: a
            // panel the user closed stays closed until they tap
            // the badge.
            showProblems(ProblemStore.getLast(projectDir), false);
        }
    }

    @Override
    protected void onPause() {
        saveActiveTabState();
        if (!discarding && AppSettings.getAutoSave(this)) {
            // Every dirty tab, not just the active one: a theme
            // recreate (or the process dying) must not lose the
            // non-active tabs' edits. The autosave setting is
            // respected — with it off, nothing is written here.
            if (saveAllDirtyTabs() && autosave != null) {
                autosave.markSaved();
            }
        } else if (autosave != null) {
            autosave.discardPending();
        }
        persistTabs();
        ProblemStore.removeListener(problemListener);
        super.onPause();
    }

    @Override
    protected void onDestroy() {
        if (terminal != null) {
            terminal.destroy();
        }
        if (autosave != null) {
            autosave.detach();
        }
        uiHandler.removeCallbacks(highlightRunnable);
        super.onDestroy();
    }

    // onBackPressed is deprecated on API 33+ in favour of
    // OnBackInvokedCallback, but the override still works on
    // every API level the app supports (minSdk 24) and keeps
    // the unsaved-changes dialog behaviour identical; migrating
    // needs a phone test, so the warning is suppressed here
    // rather than changing back behaviour blind.
    @Override
    @SuppressWarnings("deprecation")
    public void onBackPressed() {
        boolean anyDirty = false;
        for (OpenTab tab : tabs) {
            if (tab.dirty) {
                anyDirty = true;
                break;
            }
        }
        if (anyDirty) {
            Dialogs.showConfirm(this,
                    getString(R.string.editor_discard_title),
                    getString(R.string.editor_discard_body_multi),
                    getString(R.string.editor_discard_confirm), true,
                    () -> {
                                // Discard means discard: cancel the
                                // pending autosave and mark every
                                // tab clean so onPause cannot write
                                // the discarded edits back.
                                discarding = true;
                                if (autosave != null) {
                                    autosave.discardPending();
                                }
                                for (OpenTab tab : tabs) {
                                    tab.dirty = false;
                                }
                                EditorActivity.super.onBackPressed();
                            });
        } else {
            super.onBackPressed();
        }
    }


    // ------------------------------------------------------------------
    // Design helpers: branch line, explorer filter, bottom panel tabs,
    // build output log, file preview. Looks only — no editor logic.
    // ------------------------------------------------------------------

    /** True when the dark (Stitch) palette is active. */
    private boolean isNight() {
        int mode = getResources().getConfiguration().uiMode
                & android.content.res.Configuration.UI_MODE_NIGHT_MASK;
        return mode == android.content.res.Configuration.UI_MODE_NIGHT_YES;
    }

    /** Rounded card background; exact Stitch card colour in dark. */
    private GradientDrawable cardBg(int colorRes, int radiusDp) {
        GradientDrawable bg = new GradientDrawable();
        bg.setShape(GradientDrawable.RECTANGLE);
        bg.setCornerRadius(dp(radiusDp));
        bg.setColor(colorRes == R.color.aixfy_surface_container && isNight()
                ? Palette.card : getColor(colorRes));
        return bg;
    }

    /** Branch name under the project title, from .git/HEAD. */
    private void updateBranch() {
        String branch = readBranch();
        if (branch != null && !gitFileState.isEmpty()) {
            int n = gitFileState.size();
            branch = branch + "  \u2022  " + n
                    + (n == 1 ? " change" : " changes");
        }
        branchView.setText(branch == null ? "" : branch);
        branchView.setVisibility(branch == null ? View.GONE : View.VISIBLE);
    }

    /**
     * Reads `aixfy git status` and marks the explorer: changed
     * files get their M/A/D/U letter in colour, every folder
     * above a change shows how many changed files it holds,
     * and the branch line carries the total. Runs in the
     * background; a second request while one is in flight is
     * remembered, not stacked.
     */
    private void refreshGitStatus() {
        if (projectDir == null) {
            return;
        }
        if (!new File(projectDir, ".git").exists()) {
            if (!gitFileState.isEmpty()) {
                gitFileState.clear();
                gitFolderCount.clear();
                if (adapter != null) {
                    adapter.notifyDataSetChanged();
                }
                updateBranch();
            }
            return;
        }
        if (gitStatusRunning) {
            gitStatusAgain = true;
            return;
        }
        gitStatusRunning = true;
        final List<String> lines = new ArrayList<>();
        CliBridge.runCli(this, new String[]{"git", "status"}, projectDir,
                new CliBridge.CliListener() {
                    @Override public void onOutput(String line) {
                        synchronized (lines) {
                            lines.add(line);
                        }
                    }

                    @Override public void onExit(int code) {
                        runOnUiThread(() -> {
                            gitStatusRunning = false;
                            if (isFinishing() || isDestroyed()) {
                                return;
                            }
                            if (code == 0) {
                                Map<String, Character> states = new HashMap<>();
                                Map<String, Integer> folders = new HashMap<>();
                                synchronized (lines) {
                                    for (String line : lines) {
                                        if (!line.startsWith("FILE ")
                                                || line.length() <= 8) {
                                            continue;
                                        }
                                        char staged = line.charAt(5);
                                        char work = line.charAt(6);
                                        String path = line.substring(8);
                                        char state = work != '.' ? work : staged;
                                        if (state == '?') {
                                            state = 'U';
                                        }
                                        if (state == '.') {
                                            continue;
                                        }
                                        states.put(path, state);
                                        String parent = path;
                                        int slash;
                                        while ((slash = parent.lastIndexOf('/')) > 0) {
                                            parent = parent.substring(0, slash);
                                            Integer count = folders.get(parent);
                                            folders.put(parent,
                                                    count == null ? 1 : count + 1);
                                        }
                                    }
                                }
                                gitFileState.clear();
                                gitFileState.putAll(states);
                                gitFolderCount.clear();
                                gitFolderCount.putAll(folders);
                                if (adapter != null) {
                                    adapter.notifyDataSetChanged();
                                }
                                updateBranch();
                            }
                            if (gitStatusAgain) {
                                gitStatusAgain = false;
                                refreshGitStatus();
                            }
                        });
                    }
                });
    }

    /** Colour of a git state letter, both themes via Palette. */
    static int gitStateColor(char state) {
        switch (state) {
            case 'M': return Palette.warning;
            case 'A': return Palette.success;
            case 'D': return Palette.error;
            case 'U': return Palette.info;
            case 'R': return Palette.primary;
            default: return Palette.muted;
        }
    }

    private String readBranch() {
        try {
            File git = new File(projectDir, ".git");
            File head = new File(git, "HEAD");
            if (git.isFile()) {
                // Worktree: .git is a file pointing at the real dir.
                String pointer = new String(FileIo.readFileBytes(git),
                        StandardCharsets.UTF_8).trim();
                if (!pointer.startsWith("gitdir:")) {
                    return null;
                }
                File real = new File(pointer.substring(7).trim());
                if (!real.isAbsolute()) {
                    real = new File(projectDir, pointer.substring(7).trim());
                }
                head = new File(real, "HEAD");
            }
            if (!head.isFile()) {
                return null;
            }
            String ref = new String(FileIo.readFileBytes(head),
                    StandardCharsets.UTF_8).trim();
            if (ref.startsWith("ref: refs/heads/")) {
                return ref.substring("ref: refs/heads/".length());
            }
            return ref.length() > 7 ? ref.substring(0, 7) : ref;
        } catch (IOException | RuntimeException e) {
            return null;
        }
    }

    /** Filter box: show only rows whose name or path matches. */
    private void applyExplorerFilter() {
        String query = explorerFilter == null ? ""
                : explorerFilter.getText().toString().trim().toLowerCase(
                        java.util.Locale.ROOT);
        displayEntries.clear();
        for (FileEntry entry : entries) {
            if (query.isEmpty()
                    || entry.file.getName().toLowerCase(
                            java.util.Locale.ROOT).contains(query)
                    || relativePath(entry.file).toLowerCase(
                            java.util.Locale.ROOT).contains(query)) {
                displayEntries.add(entry);
            }
        }
        if (adapter != null) {
            adapter.notifyDataSetChanged();
        }
        updateExplorerPath();
    }

    /** Explorer breadcrumb: project > folder, last part teal. */
    private void updateExplorerPath() {
        if (explorerPath == null) {
            return;
        }
        String rel = selectedDir == null || selectedDir.equals(projectDir)
                ? "" : relativePath(selectedDir);
        String text = projectDir.getName()
                + (rel.isEmpty() ? "" : "  >  "
                        + rel.replace(File.separator, "  >  "));
        SpannableString span = new SpannableString(text);
        int at = text.lastIndexOf('>');
        span.setSpan(new ForegroundColorSpan(getColor(R.color.aixfy_primary)),
                at < 0 ? 0 : at + 1, text.length(),
                android.text.Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
        explorerPath.setText(span);
    }

    /** Terminal / Output / Debug tabs over the bottom panel. */
    private void setupPanelTabs() {
        outputPanel = requireView(R.id.panel_output);
        outputTitle = requireView(R.id.txt_output_title);
        outputStatus = requireView(R.id.txt_output_status);
        outputLog = requireView(R.id.txt_output_log);
        requireView(R.id.btn_panel_tab_terminal).setOnClickListener(
                v -> selectPanelTab(0));
        requireView(R.id.btn_panel_tab_output).setOnClickListener(
                v -> selectPanelTab(1));
        requireView(R.id.btn_panel_tab_debug).setOnClickListener(
                v -> selectPanelTab(2));
        requireView(R.id.btn_panel_collapse).setOnClickListener(
                v -> toggleTerminalPanel());
        requireView(R.id.btn_output_clear).setOnClickListener(v -> {
            checkOutput.setLength(0);
            refreshOutput();
        });
        requireView(R.id.btn_output_copy).setOnClickListener(v -> {
            ClipboardManager clipboard = (ClipboardManager)
                    getSystemService(Context.CLIPBOARD_SERVICE);
            if (clipboard != null) {
                clipboard.setPrimaryClip(ClipData.newPlainText(
                        "Aixfy output", outputLog.getText().toString()));
                Toasts.show(this, "Copied",
                        Toast.LENGTH_SHORT);
            }
        });
        requireView(R.id.btn_output_rebuild).setOnClickListener(
                v -> startBuild());
        selectPanelTab(0);
    }

    private void selectPanelTab(int tab) {
        panelTab = tab;
        int[] labels = {R.id.btn_panel_tab_terminal,
                R.id.btn_panel_tab_output, R.id.btn_panel_tab_debug};
        int[] lines = {R.id.view_panel_tab_terminal_line,
                R.id.view_panel_tab_output_line,
                R.id.view_panel_tab_debug_line};
        for (int i = 0; i < labels.length; i++) {
            TextView label = requireView(labels[i]);
            label.setTextColor(getColor(i == tab
                    ? R.color.aixfy_primary
                    : R.color.aixfy_on_surface_variant));
            requireView(lines[i]).setBackgroundColor(getColor(i == tab
                    ? R.color.aixfy_primary : android.R.color.transparent));
        }
        terminalHost.setVisibility(tab == 0 ? View.VISIBLE : View.GONE);
        outputPanel.setVisibility(tab == 0 ? View.GONE : View.VISIBLE);
        if (tab != 0) {
            refreshOutput();
        }
    }

    /** Output tab: check log + last build. Debug tab: diagnostics. */
    private void refreshOutput() {
        if (outputLog == null) {
            return;
        }
        if (panelTab == 2) {
            outputTitle.setText("Debug");
            outputStatus.setVisibility(View.VISIBLE);
            outputStatus.setText(problems.size() + " diagnostics");
            if (problems.isEmpty()) {
                outputLog.setText(getString(R.string.editor_problems_none));
            } else {
                StringBuilder text = new StringBuilder();
                for (ProblemParser.Problem problem : problems) {
                    if (text.length() > 0) {
                        text.append("\n\n");
                    }
                    text.append(problem.error ? "[ERR] " : "[WARN] ")
                            .append(problem.copyText(projectDir));
                }
                outputLog.setText(text.toString());
            }
            return;
        }
        outputTitle.setText("Build Output");
        String status = checkRunning ? "Running…"
                : BuildStatus.format(BuildStatus.get(this, projectDir));
        outputStatus.setVisibility(status == null ? View.GONE : View.VISIBLE);
        outputStatus.setText(status == null ? "" : status);
        outputLog.setText(checkOutput.length() == 0
                ? "Run Check or Build — the log shows here."
                : checkOutput.toString());
        android.widget.ScrollView scroll = findViewById(R.id.scroll_output);
        if (scroll != null) {
            scroll.post(() -> scroll.fullScroll(View.FOCUS_DOWN));
        }
    }

    /** Preview zoom + Share / Open in Editor buttons. */
    private void setupViewer() {
        requireView(R.id.btn_viewer_zoom_in).setOnClickListener(
                v -> setViewerZoom(viewerZoom * 1.25f));
        requireView(R.id.btn_viewer_zoom_out).setOnClickListener(
                v -> setViewerZoom(viewerZoom / 1.25f));
        requireView(R.id.btn_viewer_fit).setOnClickListener(
                v -> setViewerZoom(1f));
        requireView(R.id.btn_viewer_share).setOnClickListener(
                v -> shareViewerFile());
        requireView(R.id.btn_viewer_open).setOnClickListener(
                v -> openViewerInEditor());
    }

    private void setViewerZoom(float zoom) {
        viewerZoom = Math.max(0.25f, Math.min(4f, zoom));
        viewerImage.setScaleX(viewerZoom);
        viewerImage.setScaleY(viewerZoom);
        TextView label = requireView(R.id.txt_viewer_zoom);
        label.setText(Math.round(viewerZoom * 100) + "%");
    }

    /** Share = a copy in Downloads/Aixfy, like the .aix share. */
    private void shareViewerFile() {
        if (viewerFile == null) {
            return;
        }
        final File source = viewerFile;
        new Thread(() -> {
            String message;
            try {
                File dir = new File(android.os.Environment
                        .getExternalStoragePublicDirectory(
                                android.os.Environment.DIRECTORY_DOWNLOADS),
                        "Aixfy");
                if (!dir.isDirectory() && !dir.mkdirs()) {
                    throw new IOException("no Downloads/Aixfy");
                }
                File copy = new File(dir, source.getName());
                try (FileInputStream in = new FileInputStream(source);
                     FileOutputStream out = new FileOutputStream(copy)) {
                    byte[] buffer = new byte[64 * 1024];
                    int read;
                    while ((read = in.read(buffer)) > 0) {
                        out.write(buffer, 0, read);
                    }
                }
                message = getString(R.string.share_body, source.getName());
            } catch (IOException | RuntimeException e) {
                message = getString(R.string.share_failed);
            }
            final String shown = message;
            runOnUiThread(() -> Toasts.show(this, shown,
                    Toast.LENGTH_LONG));
        }, "aixfy-share").start();
    }

    /** Open a previewed file as text, after a plain warning. */
    private void openViewerInEditor() {
        if (viewerFile == null) {
            return;
        }
        if (isImageFile(viewerFile)) {
            Toasts.show(this, R.string.editor_binary_file,
                    Toast.LENGTH_SHORT);
            return;
        }
        final File file = viewerFile;
        Dialogs.showConfirm(this, file.getName(),
                "This file is not plain text. Opening it "
                        + "in the editor can corrupt it if you save.",
                "Open anyway", false,
                () -> openFile(file, null, true));
    }

    // ------------------------------------------------------------------
    // Settings
    // ------------------------------------------------------------------

    private void applyEditorSettings() {
        float fontSize = AppSettings.getEditorFontSizeSp(this);
        codeEdit.setTextSize(TypedValue.COMPLEX_UNIT_SP, fontSize);
        gutter.setTextSize(TypedValue.COMPLEX_UNIT_SP, fontSize);
        tabSize = AppSettings.getTabSize(this);
        gutter.setVisibility(AppSettings.getShowLineNumbers(this)
                ? View.VISIBLE : View.GONE);
        boolean wrap = AppSettings.getWordWrap(this);
        codeEdit.setHorizontallyScrolling(!wrap);
        codeEdit.setHorizontalScrollBarEnabled(!wrap);
        // No autocorrect in code. No password variation either:
        // some phones block screenshots while a password field
        // is focused, and screenshots must always work here.
        codeEdit.setInputType(android.text.InputType.TYPE_CLASS_TEXT
                | android.text.InputType.TYPE_TEXT_FLAG_MULTI_LINE
                | android.text.InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        codeEdit.setImeOptions(
                android.view.inputmethod.EditorInfo.IME_FLAG_NO_EXTRACT_UI
                        | android.view.inputmethod.EditorInfo.IME_FLAG_NO_FULLSCREEN);
        codeEdit.setVerticalScrollBarEnabled(true);
        codeEdit.setScrollbarFadingEnabled(true);
        gutterLines = -1;
        gutterText = "";
        scheduleGutter();
    }

    // ------------------------------------------------------------------
    // File tree (collapsible, nested, rename/delete via long-press)
    // ------------------------------------------------------------------

    private int treeGeneration;

    /** Explorer refresh off the UI thread: big trees never freeze taps. */
    private void refreshTree() {
        final int generation = ++treeGeneration;
        final java.util.Set<String> collapsed =
                new java.util.HashSet<>(collapsedDirs);
        if (entries.isEmpty() && fileList != null) {
            fileList.setAlpha(0.4f);
        }
        new Thread(() -> {
            List<FileEntry> fresh = new ArrayList<>();
            List<FileTree.Entry> walked = new ArrayList<>();
            FileTree.walk(projectDir, new HashSet<>(HIDDEN_DIRS),
                    FileTree.DEFAULT_MAX_DEPTH,
                    child -> !collapsed.contains(child.getAbsolutePath()),
                    walked);
            for (FileTree.Entry entry : walked) {
                fresh.add(new FileEntry(entry.file, entry.depth));
            }
            runOnUiThread(() -> {
                if (generation != treeGeneration || isFinishing()) {
                    return;
                }
                entries.clear();
                entries.addAll(fresh);
                applyExplorerFilter();
                fileList.animate().alpha(1f).setDuration(160).start();
            });
        }, "aixfy-tree").start();
    }

    /** Depth-first tree walk, via {@link FileTree} (cycle/depth-safe). */
    private void collectEntries(File dir, int depth, List<FileEntry> out) {
        List<FileTree.Entry> walked = new ArrayList<>();
        FileTree.walk(dir, new HashSet<>(HIDDEN_DIRS),
                Math.max(0, FileTree.DEFAULT_MAX_DEPTH - depth),
                child -> !collapsedDirs.contains(child.getAbsolutePath()),
                walked);
        for (FileTree.Entry entry : walked) {
            out.add(new FileEntry(entry.file, entry.depth + depth));
        }
    }

    /** Flat list of every file under the project (for quick open / search). */
    private void collectFiles(File dir, List<File> out, int cap) {
        FileTree.walkFiles(dir, new HashSet<>(HIDDEN_DIRS),
                FileTree.DEFAULT_MAX_DEPTH, cap, out);
    }

    private String relativePath(File file) {
        String base = projectDir.getAbsolutePath();
        String path = file.getAbsolutePath();
        return path.startsWith(base + File.separator)
                ? path.substring(base.length() + 1) : file.getName();
    }

    // ------------------------------------------------------------------
    // Tabs + opening / saving files
    // ------------------------------------------------------------------

    private OpenTab tabFor(File file) {
        for (OpenTab tab : tabs) {
            if (tab.file.equals(file)) {
                return tab;
            }
        }
        return null;
    }

    private void openFile(File file) {
        openFile(file, null);
    }

    /**
     * Opens a file; {@code afterOpen} runs once its tab is active
     * (immediately for an already-open tab, after the background
     * read otherwise) — the Problems panel uses it to land on the
     * exact line even when the file was not open yet. It does not
     * run when the file opens in the viewer or fails to open.
     */
    private void openFile(File file, Runnable afterOpen) {
        openFile(file, afterOpen, false);
    }

    /** forceText: preview's Open in Editor, past the binary check. */
    private void openFile(File file, Runnable afterOpen, boolean forceText) {
        OpenTab existing = tabFor(file);
        if (existing != null) {
            switchTab(existing);
            if (afterOpen != null) {
                afterOpen.run();
            }
            return;
        }
        // A read for this file is already in flight (double tap,
        // Problems + Search on the same file): queue this
        // afterOpen behind it instead of starting a second read
        // whose completion would drop the first callback.
        String key = file.getAbsolutePath();
        List<Runnable> queued = pendingOpens.get(key);
        if (queued != null) {
            if (afterOpen != null) {
                queued.add(afterOpen);
            }
            return;
        }
        // Any file type is viewable: images open in a viewer, other
        // binary files show an info view — never garbage text, never
        // a crash. Only text files become editable tabs.
        if (isImageFile(file)) {
            showViewer(file);
            return;
        }
        if (file.length() > MAX_EDITABLE_BYTES) {
            Toasts.show(this, R.string.editor_file_too_big, Toast.LENGTH_LONG);
            return;
        }
        if (!forceText && isProbablyBinary(file)) {
            showViewer(file);
            return;
        }
        List<Runnable> callbacks = new ArrayList<>();
        if (afterOpen != null) {
            callbacks.add(afterOpen);
        }
        pendingOpens.put(key, callbacks);
        // Read off the UI thread: a big file must never freeze
        // the tap that opened it. The tab appears when ready.
        Toasts.show(this, getString(R.string.editor_loading_file,
                file.getName()), Toast.LENGTH_SHORT);
        new Thread(() -> {
            final String text;
            try {
                text = new String(FileIo.readFileBytes(file),
                        StandardCharsets.UTF_8);
            } catch (IOException e) {
                runOnUiThread(() -> {
                    pendingOpens.remove(key);
                    if (!isFinishing() && !isDestroyed()) {
                        Toasts.show(this,
                                R.string.editor_open_failed,
                                Toast.LENGTH_LONG);
                    }
                });
                return;
            }
            runOnUiThread(() -> {
                List<Runnable> done = pendingOpens.remove(key);
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                OpenTab tab = tabFor(file);
                if (tab == null) {
                    tab = new OpenTab(file);
                    tab.text = text;
                    tabs.add(tab);
                }
                switchTab(tab);
                if (done != null) {
                    for (Runnable callback : done) {
                        callback.run();
                    }
                }
                selectedDir = file.getParentFile();
                explorerSelection = file;
                deleteButton.setVisibility(View.VISIBLE);
                persistTabs();
            });
        }, "aixfy-open").start();
    }

    private void switchTab(OpenTab tab) {
        if (activeTab != null && activeTab != tab) {
            saveActiveTabState();
        }
        activeTab = tab;
        breadcrumbFile = tab.file;
        explorerSelection = tab.file;
        loading = true;
        try {
            history.clear();
            codeEdit.setText(tab.text);
            codeEdit.setSelection(Math.min(tab.cursor, tab.text.length()));
            codeEdit.scrollTo(0, tab.scrollY);
            gutter.setScrollY(tab.scrollY);
        } finally {
            loading = false;
        }
        // setText() fired the autosave watcher, which marked the file
        // dirty and scheduled a save of identical content — undo that.
        if (autosave != null) {
            autosave.markSaved();
        }
        viewerPane.setVisibility(View.GONE);
        editorPane.setVisibility(View.VISIBLE);
        editorEmpty.setVisibility(View.GONE);
        saveButton.setVisibility(tab.dirty ? View.VISIBLE : View.GONE);
        deleteButton.setVisibility(View.VISIBLE);
        updateGutter();
        scheduleHighlight();
        refreshTabs();
        updateUndoRedoButtons();
        persistTabs();
        // Find matches belong to the previous tab's text.
        if (findBar != null && findBar.getVisibility() == View.VISIBLE) {
            updateFindMatches();
        }
    }

    private void saveActiveTabState() {
        if (activeTab == null) {
            return;
        }
        // Keep the tab's text in memory: switching tabs must never
        // re-read from disk, or dirty edits would be lost.
        activeTab.text = codeEdit.getText().toString();
        activeTab.cursor = codeEdit.getSelectionStart();
        activeTab.scrollY = codeEdit.getScrollY();
    }

    private void closeTab(OpenTab tab) {
        if (tab.dirty) {
            Dialogs.showConfirm(this,
                    getString(R.string.editor_discard_title),
                    getString(R.string.editor_discard_body, tab.file.getName()),
                    getString(R.string.editor_discard_confirm), true,
                    () -> {
                                tab.dirty = false;
                                if (tab == activeTab && autosave != null) {
                                    autosave.discardPending();
                                }
                                closeTabNow(tab);
                            });
            return;
        }
        closeTabNow(tab);
    }

    private void closeTabNow(OpenTab tab) {
        boolean wasActive = tab == activeTab;
        tabs.remove(tab);
        if (wasActive) {
            activeTab = null;
            if (!tabs.isEmpty()) {
                switchTab(tabs.get(tabs.size() - 1));
            } else {
                loading = true;
                codeEdit.setText("");
                loading = false;
                if (autosave != null) {
                    autosave.markSaved();
                }
                history.clear();
                breadcrumbFile = null;
                editorPane.setVisibility(View.GONE);
                editorEmpty.setVisibility(View.VISIBLE);
                saveButton.setVisibility(View.GONE);
                deleteButton.setVisibility(View.GONE);
            }
        }
        refreshTabs();
        updateUndoRedoButtons();
        persistTabs();
    }

    /**
     * Writes the active tab to disk (autosave). Returns true on
     * success. A file changed on disk since it was loaded is
     * never silently overwritten: autosave stops with a warning,
     * and the manual Save button asks overwrite-or-reload (see
     * {@link #saveOpenFileManual()}).
     */
    private boolean saveOpenFile() {
        if (activeTab == null) {
            return false;
        }
        saveActiveTabState();
        if (!saveTab(activeTab, false)) {
            return false;
        }
        afterSave();
        Toasts.show(this, R.string.editor_saved, Toast.LENGTH_SHORT);
        return true;
    }

    /** The Save button: a changed-on-disk file gets a choice, not a refusal. */
    private void saveOpenFileManual() {
        if (activeTab == null) {
            return;
        }
        saveActiveTabState();
        if (changedOnDisk(activeTab)) {
            final OpenTab tab = activeTab;
            Dialogs.showChoice(this,
                    getString(R.string.editor_changed_title),
                    getString(R.string.editor_changed_body,
                            tab.file.getName()),
                    getString(R.string.editor_reload),
                    getString(R.string.editor_overwrite),
                    () -> {
                        try {
                            tab.text = new String(FileIo.readFileBytes(tab.file),
                                    StandardCharsets.UTF_8);
                            tab.loadedMtime = tab.file.lastModified();
                            tab.dirty = false;
                            if (tab == activeTab) {
                                loading = true;
                                codeEdit.setText(tab.text);
                                loading = false;
                                if (autosave != null) {
                                    autosave.markSaved();
                                }
                            }
                            afterSave();
                        } catch (IOException e) {
                            Toasts.show(this, R.string.editor_open_failed,
                                    Toast.LENGTH_LONG);
                        }
                    },
                    () -> {
                        if (saveTab(tab, true)) {
                            afterSave();
                            Toasts.show(this, R.string.editor_saved,
                                    Toast.LENGTH_SHORT);
                        }
                    });
            return;
        }
        saveOpenFile();
    }

    /** True when the file's disk mtime moved since load/last save. */
    private boolean changedOnDisk(OpenTab tab) {
        return tab.loadedMtime != 0 && tab.file.isFile()
                && tab.file.lastModified() != tab.loadedMtime;
    }

    /**
     * Atomically writes one tab. Refuses (with a warning) when
     * the file changed on disk and {@code force} is false.
     */
    private boolean saveTab(OpenTab tab, boolean force) {
        if (!force && changedOnDisk(tab)) {
            Toasts.show(this, getString(R.string.editor_changed_on_disk,
                    tab.file.getName()), Toast.LENGTH_LONG);
            return false;
        }
        try {
            FileIo.writeAtomically(tab.file,
                    tab.text.getBytes(StandardCharsets.UTF_8));
        } catch (IOException e) {
            Toasts.show(this, R.string.editor_save_failed,
                    Toast.LENGTH_LONG);
            return false;
        }
        tab.dirty = false;
        tab.loadedMtime = tab.file.lastModified();
        return true;
    }

    private void afterSave() {
        saveButton.setVisibility(
                activeTab != null && activeTab.dirty ? View.VISIBLE : View.GONE);
        if (autosave != null) {
            autosave.markSaved();
        }
        refreshTabs();
        refreshTree();
        refreshGitStatus();
    }

    /**
     * Saves every dirty tab (the build must compile what is on
     * screen, in every tab — not just the active one). Returns
     * false when any save failed or was refused, so the caller
     * can stop instead of building stale sources.
     */
    private boolean saveAllDirtyTabs() {
        saveActiveTabState();
        boolean ok = true;
        for (OpenTab tab : tabs) {
            if (tab.dirty && !saveTab(tab, false)) {
                ok = false;
            }
        }
        if (ok) {
            afterSave();
        } else {
            refreshTabs();
        }
        return ok;
    }

    /** Open tabs survive the editor closing: paths + active tab in prefs. */
    private void persistTabs() {
        SharedPreferences prefs = getSharedPreferences(
                AppSettings.PREFS_NAME, Context.MODE_PRIVATE);
        StringBuilder joined = new StringBuilder();
        for (OpenTab tab : tabs) {
            if (joined.length() > 0) {
                joined.append('\n');
            }
            joined.append(tab.file.getAbsolutePath());
        }
        SharedPreferences.Editor editor = prefs.edit();
        editor.putString(PREF_TABS + projectDir.getAbsolutePath(), joined.toString());
        editor.putString(PREF_ACTIVE_TAB + projectDir.getAbsolutePath(),
                activeTab != null ? activeTab.file.getAbsolutePath() : "");
        editor.apply();
    }

    /** Folder open/close state survives leaving the project. */
    private void persistCollapsedDirs() {
        StringBuilder joined = new StringBuilder();
        for (String path : collapsedDirs) {
            if (joined.length() > 0) {
                joined.append('\n');
            }
            joined.append(path);
        }
        getSharedPreferences(AppSettings.PREFS_NAME, Context.MODE_PRIVATE)
                .edit()
                .putString("collapsed_dirs:" + projectDir.getAbsolutePath(),
                        joined.toString())
                .apply();
    }

    private void restoreCollapsedDirs() {
        String saved = getSharedPreferences(
                AppSettings.PREFS_NAME, Context.MODE_PRIVATE)
                .getString("collapsed_dirs:" + projectDir.getAbsolutePath(), "");
        collapsedDirs.clear();
        if (saved != null && !saved.isEmpty()) {
            for (String path : saved.split("\n")) {
                if (new File(path).isDirectory()) {
                    collapsedDirs.add(path);
                }
            }
        }
    }

    private void restoreTabs() {
        SharedPreferences prefs = getSharedPreferences(
                AppSettings.PREFS_NAME, Context.MODE_PRIVATE);
        String saved = prefs.getString(PREF_TABS + projectDir.getAbsolutePath(), "");
        String activePath = prefs.getString(PREF_ACTIVE_TAB + projectDir.getAbsolutePath(), "");
        if (saved == null || saved.isEmpty()) {
            return;
        }
        OpenTab active = null;
        int restored = 0;
        for (String path : saved.split("\n")) {
            if (restored >= MAX_RESTORED_TABS) {
                break;
            }
            File file = new File(path);
            if (!file.isFile() || file.length() > MAX_EDITABLE_BYTES
                    || isProbablyBinary(file)) {
                continue;
            }
            if (tabFor(file) != null) {
                continue;
            }
            OpenTab tab = new OpenTab(file);
            try {
                tab.text = new String(FileIo.readFileBytes(file),
                        StandardCharsets.UTF_8);
            } catch (IOException | RuntimeException e) {
                // One unreadable tab must never abort the whole restore.
                continue;
            }
            tabs.add(tab);
            restored++;
            if (file.getAbsolutePath().equals(activePath)) {
                active = tab;
            }
        }
        if (!tabs.isEmpty()) {
            try {
                switchTab(active != null ? active : tabs.get(0));
            } catch (RuntimeException e) {
                // A bad restored tab leaves the editor with no active
                // tab instead of crashing the open.
                CrashLog.log(this, e);
                activeTab = null;
                editorPane.setVisibility(View.GONE);
                editorEmpty.setVisibility(View.VISIBLE);
            }
        }
    }

    private void refreshTabs() {
        tabStrip.removeAllViews();
        for (OpenTab tab : tabs) {
            View view = LayoutInflater.from(this).inflate(R.layout.item_tab, tabStrip, false);
            TextView nameView = view.findViewById(R.id.txt_tab_name);
            nameView.setText(tab.file.getName());
            TextView parentView = view.findViewById(R.id.txt_tab_parent);
            File parent = tab.file.getParentFile();
            parentView.setText(parent != null ? parent.getName() : "");
            parentView.setVisibility(parent != null
                    ? View.VISIBLE : View.GONE);
            TextView dot = view.findViewById(R.id.txt_tab_dot);
            dot.setVisibility(View.VISIBLE);
            dot.setTextColor(getColor(tab.dirty
                    ? R.color.aixfy_warning
                    : FileAdapter.tintForFile(tab.file.getName())));
            boolean active = tab == activeTab;
            view.findViewById(R.id.view_tab_top).setBackgroundColor(
                    getColor(active
                            ? R.color.aixfy_primary : android.R.color.transparent));
            view.setBackgroundColor(getColor(active
                    ? R.color.aixfy_surface : android.R.color.transparent));
            nameView.setTextColor(getColor(active
                    ? R.color.aixfy_primary : R.color.aixfy_on_surface_variant));
            view.setOnClickListener(v -> switchTab(tab));
            view.findViewById(R.id.btn_tab_close).setOnClickListener(v -> closeTab(tab));
            tabStrip.addView(view);
        }
        sidebarShowButton.setVisibility(
                sidebarView.getVisibility() == View.VISIBLE ? View.GONE : View.VISIBLE);
        tabScroll.setVisibility(
                tabs.isEmpty() && sidebarView.getVisibility() == View.VISIBLE
                        ? View.GONE : View.VISIBLE);
        updateBreadcrumb();
        // Dirty dots in the explorer follow the tabs.
        if (adapter != null) {
            adapter.notifyDataSetChanged();
        }
    }

    /**
     * Breadcrumb above the editor: the active (or viewed) file's
     * path relative to the project, segments joined with \u203a —
     * src \u203a com \u203a example \u203a Foo.java. Hidden when
     * no file is open.
     */
    private void updateBreadcrumb() {
        if (breadcrumb == null) {
            return;
        }
        if (breadcrumbFile == null) {
            breadcrumb.setVisibility(View.GONE);
            return;
        }
        String path = relativePath(breadcrumbFile)
                .replace(File.separator, "  >  ");
        SpannableString span = new SpannableString(path);
        int at = path.lastIndexOf('>');
        span.setSpan(new ForegroundColorSpan(
                        getColor(R.color.aixfy_on_surface)),
                at < 0 ? 0 : at + 1, path.length(),
                android.text.Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
        breadcrumb.setText(span);
        breadcrumb.setVisibility(View.VISIBLE);
        updateExplorerPath();
    }

    // ------------------------------------------------------------------
    // Editor text: watcher (dirty / indent / brackets / history), gutter
    // ------------------------------------------------------------------

    private final TextWatcher editorWatcher = new TextWatcher() {
        @Override
        public void beforeTextChanged(CharSequence s, int start, int count, int after) {
            if (loading || applyingEdit) {
                return;
            }
            if (s.length() > EditHistory.MAX_TEXT_CHARS) {
                pendingHistoryText = null;
                return;
            }
            // One snapshot per typing burst, not per keystroke:
            // copying the whole file before every character is
            // the typing lag in a big file. Undo steps back over
            // the burst, which is how editors normally group it.
            long now = System.currentTimeMillis();
            if (now - lastHistoryAt < 700) {
                pendingHistoryText = null;
                return;
            }
            lastHistoryAt = now;
            pendingHistoryText = s.toString();
            pendingHistorySel = codeEdit.getSelectionStart();
        }

        @Override
        public void onTextChanged(CharSequence s, int start, int before, int count) {
            lastEditStart = start;
            lastEditBefore = before;
            lastEditCount = count;
        }

        @Override
        public void afterTextChanged(Editable s) {
            if (loading || applyingEdit || activeTab == null) {
                return;
            }
            if (pendingHistoryText != null && !pendingHistoryText.contentEquals(s)) {
                history.push(pendingHistoryText, pendingHistorySel);
                pendingHistoryText = null;
            }
            // Auto-close/auto-indent only for a single typed
            // character: a delete or a paste must never trigger
            // it (pasting "{" used to grow a stray "}").
            if (lastEditBefore == 0 && lastEditCount == 1) {
                handleInsertedChar(s, lastEditStart);
            }
            if (findBar != null && findBar.getVisibility() == View.VISIBLE) {
                updateFindMatches();
            }
            if (!activeTab.dirty) {
                activeTab.dirty = true;
                refreshTabs();
            }
            saveButton.setVisibility(View.VISIBLE);
            scheduleGutter();
            updateUndoRedoButtons();
            scheduleHighlight();
        }
    };

    /**
     * Auto-indent (copy the previous line's indent, + one level after
     * {@code {}}) and bracket auto-close / skip-over-closer, for the one
     * character the user just typed. Soft keyboards commit text instead
     * of sending key events, so this runs in the text watcher, not in a
     * key listener.
     */
    private void handleInsertedChar(Editable s, int start) {
        int cursor = start + 1;
        if (start < 0 || cursor > s.length()) {
            return;
        }
        char inserted = s.charAt(start);
        applyingEdit = true;
        try {
            if (inserted == '\n') {
                String indent = indentOfLine(s, cursor - 1);
                String prevLine = lineText(s, cursor - 1);
                if (prevLine.trim().endsWith("{")) {
                    indent += spaces(tabSize);
                }
                if (!indent.isEmpty()) {
                    s.insert(cursor, indent);
                    codeEdit.setSelection(cursor + indent.length());
                }
            } else if (inserted == '{' || inserted == '(' || inserted == '[') {
                char closer = inserted == '{' ? '}' : inserted == '(' ? ')' : ']';
                boolean needClose = cursor >= s.length()
                        || isCloserContext(s.charAt(cursor));
                if (needClose) {
                    s.insert(cursor, String.valueOf(closer));
                    codeEdit.setSelection(cursor);
                }
            } else if (inserted == '}' || inserted == ')' || inserted == ']') {
                // Typed a closer right before the auto-inserted one:
                // drop the typed char, step over the existing one.
                if (cursor < s.length() && s.charAt(cursor) == inserted) {
                    s.delete(cursor - 1, cursor);
                    codeEdit.setSelection(cursor);
                }
            }
        } finally {
            applyingEdit = false;
        }
    }

    private static boolean isCloserContext(char next) {
        return next == '\n' || next == ' ' || next == '\t' || next == ';'
                || next == ',' || next == ')' || next == ']' || next == '}';
    }

    private static String spaces(int count) {
        StringBuilder out = new StringBuilder(count);
        for (int i = 0; i < count; i++) {
            out.append(' ');
        }
        return out.toString();
    }

    /** Leading whitespace of the line containing {@code pos}. */
    private static String indentOfLine(CharSequence text, int pos) {
        int start = pos;
        while (start > 0 && text.charAt(start - 1) != '\n') {
            start--;
        }
        StringBuilder indent = new StringBuilder();
        for (int i = start; i < text.length(); i++) {
            char c = text.charAt(i);
            if (c == ' ' || c == '\t') {
                indent.append(c);
            } else {
                break;
            }
        }
        return indent.toString();
    }

    /** The full text of the line containing {@code pos} (no newline). */
    private static String lineText(CharSequence text, int pos) {
        int start = pos;
        while (start > 0 && text.charAt(start - 1) != '\n') {
            start--;
        }
        int end = pos;
        while (end < text.length() && text.charAt(end) != '\n') {
            end++;
        }
        return text.subSequence(start, end).toString();
    }

    private int gutterLines = -1;
    private String gutterText = "";

    /** Coalesced gutter refresh, off the typing path. */
    private void scheduleGutter() {
        if (gutterPending) {
            return;
        }
        gutterPending = true;
        uiHandler.postDelayed(gutterRunnable, 80);
    }

    // The gutter mirrors the editor's visual lines: with word
    // wrap on, a long line takes several rows and only the first
    // row carries its number, the wrapped rows stay blank. That
    // keeps numbers beside their code at any screen width.
    private void updateGutter() {
        if (gutter.getVisibility() != View.VISIBLE) {
            return;
        }
        Editable text = codeEdit.getText();
        if (text == null) {
            return;
        }
        android.text.Layout layout = codeEdit.getLayout();
        StringBuilder numbers = new StringBuilder();
        if (layout != null) {
            int logical = 0;
            for (int i = 0; i < layout.getLineCount(); i++) {
                int start = layout.getLineStart(i);
                boolean lineStart = start == 0
                        || (start <= text.length()
                                && text.charAt(start - 1) == '\n');
                if (lineStart) {
                    logical++;
                    numbers.append(logical);
                }
                numbers.append('\n');
            }
            gutterLines = logical;
        } else {
            int lines = 1;
            for (int i = 0; i < text.length(); i++) {
                if (text.charAt(i) == '\n') {
                    lines++;
                }
            }
            if (lines == gutterLines) {
                return;
            }
            gutterLines = lines;
            for (int i = 1; i <= lines; i++) {
                numbers.append(i).append('\n');
            }
        }
        String built = numbers.toString();
        if (!built.equals(gutterText)) {
            gutterText = built;
            gutter.setText(built);
        }
    }

    private void scheduleHighlight() {
        uiHandler.removeCallbacks(highlightRunnable);
        Editable text = codeEdit == null ? null : codeEdit.getText();
        long delay = text != null && text.length() > 40_000
                ? 700 : HIGHLIGHT_DELAY_MS;
        uiHandler.postDelayed(highlightRunnable, delay);
    }

    private void refreshCursorSpans() {
        if (activeTab == null || codeEdit == null) {
            return;
        }
        Editable text = codeEdit.getText();
        if (text == null) {
            return;
        }
        SyntaxHighlighter.refreshCursorSpans(
                this, text, codeEdit.getSelectionStart());
    }

    /** Sniffs the first bytes for NUL — good enough to keep jars/pngs out.
     * Reads at most the first 4096 bytes, never the whole file. */
    private boolean isProbablyBinary(File file) {
        try (FileInputStream in = new FileInputStream(file)) {
            byte[] head = new byte[4096];
            int read = in.read(head);
            if (read < 0) {
                return false;
            }
            for (int i = 0; i < read; i++) {
                if (head[i] == 0) {
                    return true;
                }
            }
            return false;
        } catch (IOException e) {
            return true;
        }
    }

    // ------------------------------------------------------------------
    // Undo / redo
    // ------------------------------------------------------------------

    private void doUndo() {
        if (activeTab == null || !history.canUndo()) {
            return;
        }
        EditHistory.State state = history.undo(
                codeEdit.getText().toString(), codeEdit.getSelectionStart());
        if (state == null) {
            return;
        }
        applyHistoryState(state);
    }

    private void doRedo() {
        if (activeTab == null || !history.canRedo()) {
            return;
        }
        EditHistory.State state = history.redo(
                codeEdit.getText().toString(), codeEdit.getSelectionStart());
        if (state == null) {
            return;
        }
        applyHistoryState(state);
    }

    private void applyHistoryState(EditHistory.State state) {
        applyingEdit = true;
        loading = true;
        try {
            codeEdit.setText(state.text);
            codeEdit.setSelection(Math.min(state.selection, state.text.length()));
        } finally {
            loading = false;
            applyingEdit = false;
        }
        // Undo/redo is an edit: autosave must schedule again,
        // not stay cancelled from the setText above.
        if (autosave != null) {
            autosave.notifyEdited();
        }
        if (activeTab != null && !activeTab.dirty) {
            activeTab.dirty = true;
            refreshTabs();
        }
        saveButton.setVisibility(View.VISIBLE);
        updateGutter();
        updateUndoRedoButtons();
        scheduleHighlight();
        if (findBar != null && findBar.getVisibility() == View.VISIBLE) {
            updateFindMatches();
        }
    }

    private void updateUndoRedoButtons() {
        // Undo/Redo now live in the toolbar overflow menu, which has
        // no disabled state — doUndo()/doRedo() guard on the history.
    }

    // ------------------------------------------------------------------
    // Find in file + replace
    // ------------------------------------------------------------------

    private void setupFindBar() {
        findBar = requireView(R.id.find_bar);
        findInput = requireView(R.id.edt_find);
        // Match count ("3/12") next to the find field, built in
        // code so the layout stays untouched.
        findCountView = new TextView(this);
        findCountView.setTextSize(13);
        findCountView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        findCountView.setPadding(dp(8), 0, dp(4), 0);
        // The find row sits inside the card (child 1, row 0).
        LinearLayout card = (LinearLayout) ((LinearLayout) findBar).getChildAt(1);
        ((LinearLayout) card.getChildAt(0)).addView(findCountView, 1);
        updateFindCount();
        replaceInput = requireView(R.id.edt_replace);
        caseButton = requireView(R.id.btn_find_case);
        findInput.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) {}
            @Override public void afterTextChanged(Editable s) {
                updateFindMatches();
            }
        });
        requireView(R.id.btn_find_next).setOnClickListener(v -> stepFind(1));
        requireView(R.id.btn_find_prev).setOnClickListener(v -> stepFind(-1));
        caseButton.setOnClickListener(v -> {
            findCaseSensitive = !findCaseSensitive;
            caseButton.setAlpha(findCaseSensitive ? 1.0f : 0.45f);
            updateFindMatches();
        });
        caseButton.setAlpha(0.45f);
        requireView(R.id.btn_replace).setOnClickListener(v -> replaceCurrent());
        requireView(R.id.btn_replace_all).setOnClickListener(v -> replaceAll());
        requireView(R.id.btn_find_close).setOnClickListener(v -> toggleFindBar(false));
        requireView(R.id.btn_search_tab_find).setOnClickListener(v -> {
            selectSearchTab(0);
            findInput.requestFocus();
            Dialogs.showKeyboard(this, findInput);
        });
        requireView(R.id.btn_search_tab_replace).setOnClickListener(v -> {
            selectSearchTab(1);
            replaceInput.requestFocus();
            Dialogs.showKeyboard(this, replaceInput);
        });
        requireView(R.id.btn_search_tab_quick).setOnClickListener(v -> {
            selectSearchTab(2);
            showQuickOpenDialog();
        });
        selectSearchTab(0);
    }

    /** Find / Replace / Quick Open tab underline + label colour. */
    private void selectSearchTab(int tab) {
        int[] labels = {R.id.btn_search_tab_find,
                R.id.btn_search_tab_replace, R.id.btn_search_tab_quick};
        int[] lines = {R.id.view_search_tab_find_line,
                R.id.view_search_tab_replace_line,
                R.id.view_search_tab_quick_line};
        for (int i = 0; i < labels.length; i++) {
            TextView label = requireView(labels[i]);
            label.setTextColor(getColor(i == tab
                    ? R.color.aixfy_primary
                    : R.color.aixfy_on_surface_variant));
            requireView(lines[i]).setBackgroundColor(getColor(i == tab
                    ? R.color.aixfy_primary : android.R.color.transparent));
        }
    }

    /** One styled row for the quick-open / search result lists. */
    private View dialogRow(CharSequence text) {
        TextView row = new TextView(this);
        row.setText(text);
        row.setTextSize(13);
        row.setTypeface(android.graphics.Typeface.MONOSPACE);
        row.setTextColor(Palette.text);
        GradientDrawable rowBg = new GradientDrawable();
        rowBg.setColor(Palette.elevated);
        rowBg.setCornerRadius(dp(14));
        row.setBackground(rowBg);
        row.setPadding(dp(14), dp(12), dp(14), dp(12));
        LinearLayout wrap = new LinearLayout(this);
        wrap.setPadding(dp(12), dp(4), dp(12), dp(4));
        wrap.addView(row, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        return wrap;
    }

    private void toggleFindBar(boolean show) {
        findBar.setVisibility(show ? View.VISIBLE : View.GONE);
        if (show) {
            findInput.requestFocus();
            Dialogs.showKeyboard(this, findInput);
            updateFindMatches();
        } else {
            findMatches.clear();
            findCurrent = -1;
            refreshFindSpans();
            updateFindCount();
        }
    }

    private void updateFindMatches() {
        findMatches.clear();
        findCurrent = -1;
        Editable text = codeEdit.getText();
        String query = findInput.getText().toString();
        if (text == null || query.isEmpty()) {
            refreshFindSpans();
            updateFindCount();
            return;
        }
        String haystack = findCaseSensitive ? text.toString() : text.toString().toLowerCase();
        String needle = findCaseSensitive ? query : query.toLowerCase();
        int from = 0;
        while (from < haystack.length() && findMatches.size() < 500) {
            int at = haystack.indexOf(needle, from);
            if (at < 0) {
                break;
            }
            findMatches.add(new int[]{at, at + needle.length()});
            from = at + Math.max(1, needle.length());
        }
        // No match is "current" yet: the first Next lands on the
        // first match at/after the cursor (see stepFind), it
        // does not skip it.
        findCurrent = -1;
        refreshFindSpans();
        updateFindCount();
    }

    private void updateFindCount() {
        if (findCountView == null) {
            return;
        }
        if (findInput == null || findInput.getText().toString().isEmpty()) {
            findCountView.setText("");
        } else {
            findCountView.setText((findCurrent + 1) + "/" + findMatches.size());
        }
    }

    private void refreshFindSpans() {
        Editable text = codeEdit.getText();
        if (text == null) {
            return;
        }
        SyntaxHighlighter.clearSpans(text, SyntaxHighlighter.FindSpan.class);
        SyntaxHighlighter.clearSpans(text, SyntaxHighlighter.FindCurrentSpan.class);
        if (findMatches.isEmpty() || text.length() > SyntaxHighlighter.MAX_HIGHLIGHT_CHARS) {
            return;
        }
        int matchColor = getColor(R.color.aixfy_editor_find_match);
        int currentColor = getColor(R.color.aixfy_editor_find_current);
        for (int i = 0; i < findMatches.size(); i++) {
            int[] m = findMatches.get(i);
            if (m[1] > text.length()) {
                continue;
            }
            if (i == findCurrent) {
                text.setSpan(new SyntaxHighlighter.FindCurrentSpan(currentColor),
                        m[0], m[1], android.text.Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
            } else {
                text.setSpan(new SyntaxHighlighter.FindSpan(matchColor),
                        m[0], m[1], android.text.Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
            }
        }
    }

    private void stepFind(int direction) {
        if (findMatches.isEmpty()) {
            Toasts.show(this, R.string.editor_find_none, Toast.LENGTH_SHORT);
            return;
        }
        if (findCurrent < 0) {
            // First step after typing/editing/switching tabs:
            // land on the nearest match from the cursor, not
            // blindly on the second match in the file.
            int cursor = codeEdit.getSelectionStart();
            if (direction > 0) {
                findCurrent = 0;
                for (int i = 0; i < findMatches.size(); i++) {
                    if (findMatches.get(i)[0] >= cursor) {
                        findCurrent = i;
                        break;
                    }
                }
            } else {
                findCurrent = findMatches.size() - 1;
                for (int i = findMatches.size() - 1; i >= 0; i--) {
                    if (findMatches.get(i)[0] < cursor) {
                        findCurrent = i;
                        break;
                    }
                }
            }
        } else {
            findCurrent = (findCurrent + direction + findMatches.size())
                    % findMatches.size();
        }
        int[] match = findMatches.get(findCurrent);
        codeEdit.setSelection(match[0], match[1]);
        codeEdit.requestFocus();
        refreshFindSpans();
        updateFindCount();
    }

    private void replaceCurrent() {
        if (findMatches.isEmpty() || findCurrent < 0) {
            return;
        }
        int[] match = findMatches.get(findCurrent);
        int matchStart = match[0];
        String replacement = replaceInput.getText().toString();
        applyingEdit = true;
        try {
            codeEdit.getText().replace(match[0], match[1], replacement);
        } finally {
            applyingEdit = false;
        }
        markEdited();
        updateFindMatches();
        // Stay at this spot: Next goes to the following match.
        for (int i = 0; i < findMatches.size(); i++) {
            if (findMatches.get(i)[0] >= matchStart) {
                findCurrent = i;
                break;
            }
        }
        refreshFindSpans();
        updateFindCount();
    }

    private void replaceAll() {
        String query = findInput.getText().toString();
        if (query.isEmpty() || activeTab == null) {
            return;
        }
        String replacement = replaceInput.getText().toString();
        String text = codeEdit.getText().toString();
        String replaced = findCaseSensitive ? text.replace(query, replacement)
                : replaceIgnoreCase(text, query, replacement);
        if (replaced.equals(text)) {
            Toasts.show(this, R.string.editor_find_none, Toast.LENGTH_SHORT);
            return;
        }
        applyingEdit = true;
        loading = true;
        try {
            codeEdit.setText(replaced);
        } finally {
            loading = false;
            applyingEdit = false;
        }
        markEdited();
        updateFindMatches();
    }

    private static String replaceIgnoreCase(String text, String query, String replacement) {
        StringBuilder out = new StringBuilder();
        String lower = text.toLowerCase();
        String needle = query.toLowerCase();
        int from = 0;
        while (true) {
            int at = lower.indexOf(needle, from);
            if (at < 0) {
                out.append(text, from, text.length());
                break;
            }
            out.append(text, from, at).append(replacement);
            from = at + needle.length();
        }
        return out.toString();
    }

    /** Marks the active tab dirty after a programmatic edit (replace, …). */
    private void markEdited() {
        if (autosave != null) {
            autosave.notifyEdited();
        }
        if (activeTab != null && !activeTab.dirty) {
            activeTab.dirty = true;
            refreshTabs();
        }
        saveButton.setVisibility(View.VISIBLE);
        updateGutter();
        scheduleHighlight();
    }

    /** Word completion: words from the file + snippet prefixes for the word at the cursor. */
    private void showCompletionPopup() {
        if (activeTab == null) {
            return;
        }
        Editable text = codeEdit.getText();
        if (text == null) {
            return;
        }
        int cursor = codeEdit.getSelectionStart();
        int wordStart = cursor;
        while (wordStart > 0) {
            char c = text.charAt(wordStart - 1);
            if (Character.isLetterOrDigit(c) || c == '_' || c == '@') {
                wordStart--;
            } else {
                break;
            }
        }
        String partial = text.subSequence(wordStart, cursor).toString();
        List<String> candidates = CompletionHelper.candidates(
                text.toString(), partial, snippets);
        if (candidates.isEmpty()) {
            Toasts.show(this, R.string.editor_complete_none, Toast.LENGTH_SHORT);
            return;
        }
        final int start = wordStart;
        final int end = cursor;
        List<String> kinds = new ArrayList<>();
        for (String candidate : candidates) {
            kinds.add(CompletionHelper.findSnippet(snippets, candidate) != null
                    ? "Snippet" : "Word");
        }
        Dialogs.showCompletions(this, getString(R.string.editor_complete_title),
                candidates, kinds, which -> {
                            String picked = candidates.get(which);
                            CompletionHelper.Snippet snippet =
                                    CompletionHelper.findSnippet(snippets, picked);
                            applyingEdit = true;
                            try {
                                Editable editable = codeEdit.getText();
                                if (snippet != null) {
                                    String body = CompletionHelper.expandPlaceholders(snippet.body);
                                    editable.replace(start, end, body);
                                    codeEdit.setSelection(start + body.length());
                                } else {
                                    editable.replace(start, end, picked);
                                    codeEdit.setSelection(start + picked.length());
                                }
                            } finally {
                                applyingEdit = false;
                            }
                            markEdited();
                        });
    }

    // ------------------------------------------------------------------
    // Go to line / quick open / project search
    // ------------------------------------------------------------------

    private void showGoToLineDialog() {
        if (activeTab == null) {
            return;
        }
        int lineCount = codeEdit.getText().toString().split("\n", -1).length;
        Dialogs.showGoToLine(this, lineCount, this::goToLine);
    }

    /** Moves the cursor to the start of a 1-based line. */
    private void goToLine(int line) {
        goToLineColumn(line, 1);
    }

    /**
     * Moves the cursor to a 1-based line/column and scrolls it
     * into view (a third down from the top, like VS Code), so a
     * Problems tap visibly lands on the exact spot.
     */
    private void goToLineColumn(int line, int column) {
        if (activeTab == null) {
            return;
        }
        Editable text = codeEdit.getText();
        if (text == null) {
            return;
        }
        int offset = 0;
        int current = 1;
        while (current < line && offset < text.length()) {
            if (text.charAt(offset) == '\n') {
                current++;
            }
            offset++;
        }
        // Advance within the line, never past its end.
        int advance = Math.max(0, column - 1);
        while (advance > 0 && offset < text.length()
                && text.charAt(offset) != '\n') {
            offset++;
            advance--;
        }
        final int target = offset;
        codeEdit.setSelection(target);
        codeEdit.requestFocus();
        refreshCursorSpans();
        codeEdit.post(() -> {
            Layout layout = codeEdit.getLayout();
            if (layout == null) {
                return;
            }
            int lineIndex = layout.getLineForOffset(
                    Math.min(target, layout.getText().length()));
            int y = Math.max(0, layout.getLineTop(lineIndex)
                    - codeEdit.getHeight() / 3);
            codeEdit.scrollTo(0, y);
            gutter.setScrollY(y);
        });
    }

    private void showQuickOpenDialog() {
        List<File> files = new ArrayList<>();
        collectFiles(projectDir, files, 500);
        List<String> names = new ArrayList<>();
        for (File file : files) {
            names.add(relativePath(file));
        }
        LinearLayout layout = new LinearLayout(this);
        layout.setOrientation(LinearLayout.VERTICAL);
        int pad = (int) TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, 16,
                getResources().getDisplayMetrics());
        layout.setPadding(pad, pad, pad, pad);
        EditText filter = new EditText(this);
        filter.setHint(R.string.editor_quick_hint);
        GradientDrawable filterBg = new GradientDrawable();
        filterBg.setColor(Palette.elevated);
        filterBg.setCornerRadius(dp(14));
        filterBg.setStroke(dp(1), Palette.primary);
        filter.setBackground(filterBg);
        filter.setTextColor(Palette.text);
        filter.setHintTextColor(Palette.muted);
        filter.setPadding(dp(14), dp(12), dp(14), dp(12));
        filter.setSingleLine(true);
        layout.addView(filter);
        ListView list = new ListView(this);
        list.setDivider(null);
        ArrayAdapter<String> adapter = new ArrayAdapter<String>(this,
                android.R.layout.simple_list_item_1, new ArrayList<>(names)) {
            @Override
            public View getView(int position, View convertView,
                                ViewGroup parent) {
                return dialogRow("<>  " + getItem(position));
            }
        };
        list.setAdapter(adapter);
        layout.addView(list);
        AlertDialog dialog = new AlertDialog.Builder(this)
                .setTitle(R.string.editor_quick_open)
                .setView(layout)
                .create();
        filter.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) {}
            @Override public void afterTextChanged(Editable s) {
                String q = s.toString().toLowerCase();
                adapter.clear();
                for (String name : names) {
                    if (name.toLowerCase().contains(q)) {
                        adapter.add(name);
                    }
                }
                adapter.notifyDataSetChanged();
            }
        });
        list.setOnItemClickListener((parent, view, position, id) -> {
            String picked = adapter.getItem(position);
            dialog.dismiss();
            for (File file : files) {
                if (relativePath(file).equals(picked)) {
                    openFile(file);
                    break;
                }
            }
        });
        dialog.show();
        filter.requestFocus();
        Dialogs.showKeyboard(this, filter);
    }

    private void showProjectSearchDialog() {
        Dialogs.showTextInput(this, R.string.editor_search, R.string.editor_search_hint,
                null,
                text -> text.isEmpty() ? getString(R.string.field_required) : null,
                query -> runProjectSearch(query));
    }

    private void runProjectSearch(final String query) {
        new Thread(() -> {
            List<String> matches = new ArrayList<>();
            List<File> matchFiles = new ArrayList<>();
            List<Integer> matchLines = new ArrayList<>();
            List<File> files = new ArrayList<>();
            collectFiles(projectDir, files, 500);
            for (File file : files) {
                if (matches.size() >= 200 || file.length() > MAX_SEARCH_BYTES
                        || isProbablyBinary(file)) {
                    continue;
                }
                String content;
                try {
                    content = new String(FileIo.readFileBytes(file),
                            StandardCharsets.UTF_8);
                } catch (IOException e) {
                    continue;
                }
                String[] lines = content.split("\n", -1);
                for (int i = 0; i < lines.length && matches.size() < 200; i++) {
                    if (lines[i].contains(query)) {
                        matches.add(relativePath(file) + ":" + (i + 1) + ": "
                                + lines[i].trim());
                        matchFiles.add(file);
                        matchLines.add(i + 1);
                    }
                }
            }
            final List<String> found = matches;
            final List<File> foundFiles = matchFiles;
            final List<Integer> foundLines = matchLines;
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                if (found.isEmpty()) {
                    Toasts.show(EditorActivity.this,
                            R.string.editor_search_none, Toast.LENGTH_SHORT);
                    return;
                }
                List<CharSequence> rows = new ArrayList<>();
                for (String row : found) {
                    SpannableString span = new SpannableString(row);
                    int at = row.indexOf(query);
                    if (at >= 0) {
                        span.setSpan(new ForegroundColorSpan(Palette.primary),
                                at, at + query.length(),
                                android.text.Spannable
                                        .SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                    rows.add(span);
                }
                Dialogs.showList(EditorActivity.this,
                        getString(R.string.editor_search_results, found.size())
                                + "  ·  " + query,
                        rows, which -> {
                            // afterOpen, like Problems: the file may
                            // still be loading, so jumping now would
                            // land in the previous tab.
                            final int line = foundLines.get(which);
                            openFile(foundFiles.get(which),
                                    () -> goToLine(line));
                        });
            });
        }).start();
    }

    // ------------------------------------------------------------------
    // Problems panel + Check
    // ------------------------------------------------------------------

    private static final String PREF_PROBLEMS_HEIGHT_DP = "problems_height_dp";
    private static final String PREF_TERMINAL_HEIGHT_DP = "terminal_height_dp";
    private static final int PROBLEMS_MIN_DP = 120;
    private static final int PROBLEMS_DEFAULT_DP = 200;
    private static final int TERMINAL_MIN_DP = 160;
    private static final int TERMINAL_DEFAULT_DP = 300;

    /**
     * Problems panel, professional-editor style: a red badge with
     * the count lives in the title bar whenever problems exist
     * (tap = open/close, so closing never loses the way back),
     * the pill on top drags the panel taller/shorter (height
     * remembered, capped so the editor always keeps room), a tap
     * jumps to the exact file/line/column, a long-press copies
     * that problem and starts multi-selection (tap rows to pick,
     * All selects everything, the copy button copies the set;
     * without selection it copies all).
     */
    private void setupProblemsPanel() {
        problemsPanel = requireView(R.id.panel_problems);
        problemsTitle = requireView(R.id.txt_problems_title);
        problemsBadge = requireView(R.id.btn_problems_badge);
        problemsBadgeIcon = requireView(R.id.img_problems_badge);
        problemsBadgeCount = requireView(R.id.txt_problems_badge_count);
        problemsEmpty = requireView(R.id.txt_problems_empty);
        problemsCopyButton = requireView(R.id.btn_problems_copy);
        problemsSelectAllButton = requireView(R.id.btn_problems_select_all);
        ListView list = requireView(R.id.list_problems);
        problemAdapter = new ProblemAdapter(this, problems,
                problemDisplay, projectDir);
        list.setAdapter(problemAdapter);
        // Red count badge on the problems icon, always shown.
        GradientDrawable badgeBg = new GradientDrawable();
        badgeBg.setShape(GradientDrawable.OVAL);
        badgeBg.setColor(Palette.error);
        problemsBadgeCount.setBackground(badgeBg);
        requireView(R.id.btn_problems_tab_errors).setOnClickListener(v -> {
            problemsShowErrors = true;
            updateProblemsUi();
        });
        requireView(R.id.btn_problems_tab_warnings).setOnClickListener(v -> {
            problemsShowErrors = false;
            updateProblemsUi();
        });

        int heightDp = getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE)
                .getInt(PREF_PROBLEMS_HEIGHT_DP, PROBLEMS_DEFAULT_DP);
        // Restored heights are clamped like dragged ones: a
        // height saved on a taller screen (or a corrupt pref)
        // must not swallow the editor.
        setPanelHeight(problemsPanel, dp(heightDp), PROBLEMS_MIN_DP);
        problemsPanel.post(() -> setPanelHeight(problemsPanel,
                problemsPanel.getLayoutParams().height, PROBLEMS_MIN_DP));
        setupPanelDrag(requireView(R.id.problems_drag), problemsPanel,
                PROBLEMS_MIN_DP, PREF_PROBLEMS_HEIGHT_DP);

        problemsBadge.setOnClickListener(v -> toggleProblemsPanel());
        list.setOnItemClickListener((parent, view, position, id) -> {
            int index = problemDisplay.get(position);
            if (problemsSelecting) {
                if (!problemAdapter.selected.remove(index)) {
                    problemAdapter.selected.add(index);
                }
                if (problemAdapter.selected.isEmpty()) {
                    exitProblemSelection();
                }
                updateProblemsUi();
                return;
            }
            openProblem(problems.get(index));
        });
        list.setOnItemLongClickListener((parent, view, position, id) -> {
            // Long-press copies this problem right away and starts
            // selection with it picked, so more can be added and
            // copied together.
            int index = problemDisplay.get(position);
            copyProblems(java.util.Collections.singletonList(index));
            problemsSelecting = true;
            problemAdapter.selecting = true;
            problemAdapter.selected.add(index);
            updateProblemsUi();
            return true;
        });
        problemsCopyButton.setOnClickListener(v -> {
            if (problemsSelecting) {
                copyProblems(new ArrayList<>(problemAdapter.selected));
            } else {
                List<Integer> all = new ArrayList<>();
                for (int i = 0; i < problems.size(); i++) {
                    all.add(i);
                }
                copyProblems(all);
            }
        });
        problemsSelectAllButton.setOnClickListener(v -> {
            for (int i = 0; i < problems.size(); i++) {
                problemAdapter.selected.add(i);
            }
            updateProblemsUi();
        });
        requireView(R.id.btn_problems_close).setOnClickListener(v -> {
            if (problemsSelecting) {
                exitProblemSelection();
                updateProblemsUi();
            } else {
                problemsDismissed = true;
                problemsPanel.setVisibility(View.GONE);
            }
        });
        updateProblemsUi();
    }

    /** Tap on a problem: open its file at the exact line/column. */
    private void openProblem(ProblemParser.Problem problem) {
        if (problem.file == null) {
            Toasts.show(this, problem.message, Toast.LENGTH_LONG);
            return;
        }
        if (!problem.file.isFile()) {
            Toasts.show(this, getString(
                    R.string.editor_problem_file_missing,
                    problem.locationLabel(projectDir)),
                    Toast.LENGTH_LONG);
            return;
        }
        openFile(problem.file, () -> {
            if (problem.line > 0) {
                goToLineColumn(problem.line, problem.column);
            }
        });
    }

    private void exitProblemSelection() {
        problemsSelecting = false;
        problemAdapter.selecting = false;
        problemAdapter.selected.clear();
    }

    /** Copies the given problems (in list order), one per line. */
    private void copyProblems(List<Integer> positions) {
        if (positions.isEmpty()) {
            return;
        }
        List<Integer> sorted = new ArrayList<>(positions);
        java.util.Collections.sort(sorted);
        StringBuilder text = new StringBuilder();
        for (int position : sorted) {
            if (position < 0 || position >= problems.size()) {
                continue;
            }
            if (text.length() > 0) {
                text.append('\n');
            }
            text.append(problems.get(position).copyText(projectDir));
        }
        ClipboardManager clipboard = (ClipboardManager)
                getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboard == null) {
            return;
        }
        clipboard.setPrimaryClip(
                ClipData.newPlainText("Aixfy problems", text.toString()));
        Toasts.show(this, sorted.size() == 1
                ? getString(R.string.editor_problem_copied)
                : getString(R.string.editor_problems_copied, sorted.size()),
                Toast.LENGTH_SHORT);
    }

    /** Badge, tabs, header and rows follow the list. */
    private void updateProblemsUi() {
        boolean has = !problems.isEmpty();
        int errors = 0;
        for (ProblemParser.Problem problem : problems) {
            if (problem.error) {
                errors++;
            }
        }
        int warnings = problems.size() - errors;
        // Icon + red count always show, even at zero.
        problemsBadge.setVisibility(View.VISIBLE);
        problemsBadgeIcon.setColorFilter(getColor(has
                ? R.color.aixfy_error : R.color.aixfy_on_surface));
        problemsBadgeCount.setVisibility(View.VISIBLE);
        problemsBadgeCount.setText(String.valueOf(problems.size()));
        // Errors / Warnings tabs with their counts.
        TextView errorsTab = requireView(R.id.btn_problems_tab_errors);
        TextView warningsTab = requireView(R.id.btn_problems_tab_warnings);
        errorsTab.setText("\u2297  Errors " + errors);
        warningsTab.setText("\u26a0  Warnings " + warnings);
        errorsTab.setTextColor(getColor(problemsShowErrors
                ? R.color.aixfy_on_surface
                : R.color.aixfy_on_surface_variant));
        warningsTab.setTextColor(getColor(problemsShowErrors
                ? R.color.aixfy_on_surface_variant
                : R.color.aixfy_on_surface));
        requireView(R.id.view_problems_tab_errors_line)
                .setBackgroundColor(getColor(problemsShowErrors
                        ? R.color.aixfy_primary
                        : android.R.color.transparent));
        requireView(R.id.view_problems_tab_warnings_line)
                .setBackgroundColor(getColor(problemsShowErrors
                        ? android.R.color.transparent
                        : R.color.aixfy_primary));
        // Rows for the picked tab only.
        problemDisplay.clear();
        for (int i = 0; i < problems.size(); i++) {
            if (problems.get(i).error == problemsShowErrors) {
                problemDisplay.add(i);
            }
        }
        problemsEmpty.setVisibility(
                problemDisplay.isEmpty() ? View.VISIBLE : View.GONE);
        ((TextView) problemsEmpty).setText(has
                ? (problemsShowErrors ? "No errors." : "No warnings.")
                : getString(R.string.editor_problems_empty));
        TextView count = requireView(R.id.txt_problems_count);
        count.setText(problems.size() + " diagnostics");
        problemsBadge.setContentDescription(has
                ? getString(R.string.editor_problems_title, problems.size())
                : getString(R.string.editor_problems));
        problemsCopyButton.setVisibility(has ? View.VISIBLE : View.GONE);
        problemsCopyButton.setContentDescription(getString(problemsSelecting
                ? R.string.editor_problems_copy_selected
                : R.string.editor_problems_copy_all));
        problemsSelectAllButton.setVisibility(
                problemsSelecting ? View.VISIBLE : View.GONE);
        problemsTitle.setText(problemsSelecting
                ? getString(R.string.editor_problems_selected,
                        problemAdapter.selected.size())
                : getString(R.string.editor_problems));
        problemAdapter.notifyDataSetChanged();
    }

    private void toggleProblemsPanel() {
        if (problemsPanel.getVisibility() == View.VISIBLE) {
            problemsDismissed = true;
            exitProblemSelection();
            Anim.out(problemsPanel);
            updateProblemsUi();
            return;
        }
        problemsDismissed = false;
        problemsPanel.setVisibility(View.VISIBLE);
        Anim.in(problemsPanel);
        setPanelHeight(problemsPanel,
                problemsPanel.getLayoutParams().height, PROBLEMS_MIN_DP);
        updateProblemsUi();
    }

    private void showProblems(List<ProblemParser.Problem> list) {
        showProblems(list, true);
    }

    /**
     * New list: badge + rows update; with {@code autoOpen} the
     * panel opens (a fresh build/check result), without it the
     * panel keeps whatever visibility the user left it in.
     */
    private void showProblems(List<ProblemParser.Problem> list,
                              boolean autoOpen) {
        problems.clear();
        if (list != null) {
            problems.addAll(list);
        }
        problemsShowErrors = false;
        for (ProblemParser.Problem problem : problems) {
            if (problem.error) {
                problemsShowErrors = true;
                break;
            }
        }
        exitProblemSelection();
        if (autoOpen && !problems.isEmpty()) {
            problemsDismissed = false;
            problemsPanel.setVisibility(View.VISIBLE);
            Anim.in(problemsPanel);
            setPanelHeight(problemsPanel,
                    problemsPanel.getLayoutParams().height, PROBLEMS_MIN_DP);
        }
        updateProblemsUi();
    }

    /**
     * Drag-to-resize for a bottom panel: pull the handle up to
     * grow, down to shrink. Height is clamped between
     * {@code minDp} and 85% of the editor column (the editor
     * always keeps room) and remembered across sessions.
     */
    private void setupPanelDrag(View handle, View panel, int minDp,
                                String prefKey) {
        handle.setOnTouchListener(new View.OnTouchListener() {
            private float startY;
            private int startHeight;

            @Override
            public boolean onTouch(View v, MotionEvent event) {
                switch (event.getActionMasked()) {
                    case MotionEvent.ACTION_DOWN:
                        startY = event.getRawY();
                        startHeight = panel.getHeight();
                        return true;
                    case MotionEvent.ACTION_MOVE:
                        int height = startHeight
                                + Math.round(startY - event.getRawY());
                        setPanelHeight(panel, height, minDp);
                        return true;
                    case MotionEvent.ACTION_UP:
                    case MotionEvent.ACTION_CANCEL:
                        int heightDp = Math.round(panel.getHeight()
                                / getResources().getDisplayMetrics().density);
                        getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE)
                                .edit().putInt(prefKey, heightDp).apply();
                        v.performClick();
                        return true;
                    default:
                        return false;
                }
            }
        });
    }

    /**
     * Clamps and applies a bottom panel's height. The cap is
     * combined: terminal + problems together must always leave
     * the editor a usable slice, so the other panel's visible
     * height and an editor reserve come off this panel's max.
     */
    private void setPanelHeight(View panel, int heightPx, int minDp) {
        int total = getResources().getDisplayMetrics().heightPixels;
        View parent = (View) panel.getParent();
        if (parent != null && parent.getHeight() > 0) {
            total = parent.getHeight();
        }
        int otherHeight = 0;
        View other = panel == terminalPanel ? problemsPanel
                : panel == problemsPanel ? terminalPanel : null;
        if (other != null && other.getVisibility() == View.VISIBLE) {
            ViewGroup.LayoutParams otherLp = other.getLayoutParams();
            otherHeight = otherLp != null && otherLp.height > 0
                    ? otherLp.height : other.getHeight();
        }
        int max = Math.min(Math.round(total * 0.85f),
                total - otherHeight - dp(160));
        max = Math.max(dp(80), max);
        int min = Math.min(dp(minDp), max);
        int height = Math.max(min, Math.min(max, heightPx));
        ViewGroup.LayoutParams lp = panel.getLayoutParams();
        if (lp == null) {
            return;
        }
        lp.height = height;
        panel.setLayoutParams(lp);
    }

    /**
     * Terminal panel height: restored from last time, dragged by
     * the pill on top of the panel (TerminalPanel reports the
     * drag; the container height lives here).
     */
    private void setupTerminalResize() {
        int heightDp = getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE)
                .getInt(PREF_TERMINAL_HEIGHT_DP, TERMINAL_DEFAULT_DP);
        setPanelHeight(terminalPanel, dp(heightDp), TERMINAL_MIN_DP);
        terminalPanel.post(() -> setPanelHeight(terminalPanel,
                terminalPanel.getLayoutParams().height, TERMINAL_MIN_DP));
        terminal.setResizeListener(new TerminalPanel.ResizeListener() {
            private int startHeight;

            @Override
            public void onDragStart() {
                startHeight = terminalPanel.getHeight();
            }

            @Override
            public void onDrag(float dyFromStart) {
                setPanelHeight(terminalPanel,
                        startHeight - Math.round(dyFromStart),
                        TERMINAL_MIN_DP);
            }

            @Override
            public void onDragEnd() {
                int heightDpNow = Math.round(terminalPanel.getHeight()
                        / getResources().getDisplayMetrics().density);
                getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE).edit()
                        .putInt(PREF_TERMINAL_HEIGHT_DP, heightDpNow).apply();
            }
        });
    }

    /**
     * Runs {@code aixfy check} on the built .aix in {@code out/} and
     * feeds its output through the Problems panel. There is no
     * source-check CLI command — live build diagnostics reach the
     * panel through {@link ProblemStore} instead (the terminal worker
     * publishes them when a build exits; see its javadoc).
     */
    private void runCheck() {
        if (checkRunning) {
            Toasts.show(this, R.string.editor_check_running, Toast.LENGTH_SHORT);
            return;
        }
        checkRunning = true;
        checkOutput.setLength(0);
        checkOutput.append("$ aixfy check\n");
        refreshOutput();
        final StringBuilder output = new StringBuilder();
        CliBridge.runCli(this, new String[]{"check"}, projectDir,
                new CliBridge.CliListener() {
                    @Override
                    public void onOutput(String line) {
                        output.append(line).append('\n');
                        runOnUiThread(() -> {
                            checkOutput.append(line).append('\n');
                            if (panelTab == 1) {
                                refreshOutput();
                            }
                        });
                    }

                    @Override
                    public void onExit(int code) {
                        final List<ProblemParser.Problem> found =
                                ProblemParser.parse(output.toString(), projectDir);
                        runOnUiThread(() -> {
                            checkRunning = false;
                            refreshOutput();
                            showProblems(found);
                            if (found.isEmpty()) {
                                Toasts.show(EditorActivity.this,
                                        code == 0 ? R.string.editor_check_pass
                                                : R.string.editor_check_fail,
                                        Toast.LENGTH_SHORT);
                            }
                        });
                    }
                });
    }

    // ------------------------------------------------------------------
    // Add / rename / duplicate / move / delete (item 13 leftover fixed)
    // ------------------------------------------------------------------

    /** The add-file/folder prompt now uses Dialogs.showTextInput: an
     * invalid name keeps the dialog open with the error on the field
     * instead of dismissing silently. Nested paths (util/Helper.java)
     * are still allowed — parent folders are created. */
    private void showAddDialog(boolean folder) {
        Dialogs.showTextInput(this,
                folder ? R.string.editor_new_folder_title : R.string.editor_new_file_title,
                R.string.editor_new_name_hint,
                null,
                text -> validateNewName(text, folder, selectedDir),
                name -> {
                    File target = new File(selectedDir, name);
                    try {
                        if (folder) {
                            if (!target.isDirectory() && !target.mkdirs()) {
                                throw new IOException("mkdirs failed");
                            }
                        } else {
                            File parent = target.getParentFile();
                            if (parent != null && !parent.isDirectory()
                                    && !parent.mkdirs()) {
                                throw new IOException("mkdirs failed");
                            }
                            if (!target.createNewFile()) {
                                throw new IOException("create failed");
                            }
                        }
                        refreshTree();
                        if (!folder) {
                            openFile(target);
                        }
                    } catch (IOException e) {
                        Toasts.show(this, R.string.editor_create_failed,
                                Toast.LENGTH_LONG);
                    }
                });
    }

    /** Error message for a new file/folder name, or null when it is valid. */
    private String validateNewName(String name, boolean folder, File parent) {
        if (name.isEmpty()) {
            return getString(R.string.field_required);
        }
        String[] parts = name.split("/");
        for (String part : parts) {
            if (part.isEmpty() || ".".equals(part) || "..".equals(part)
                    || part.contains("\\") || part.contains("\0")) {
                return getString(R.string.editor_name_invalid);
            }
        }
        if (!folder && name.endsWith("/")) {
            return getString(R.string.editor_name_invalid);
        }
        if (new File(parent, name).exists()) {
            return getString(R.string.editor_name_exists);
        }
        return null;
    }

    private void showEntryMenu(FileEntry entry) {
        explorerSelection = entry.file;
        selectedDir = entry.file.isDirectory() ? entry.file : entry.file.getParentFile();
        List<String> items = new ArrayList<>();
        items.add(getString(R.string.editor_rename));
        items.add(getString(R.string.editor_duplicate));
        items.add(getString(R.string.editor_move));
        items.add(getString(R.string.editor_new_here_file));
        items.add(getString(R.string.editor_new_here_folder));
        items.add(getString(R.string.editor_delete));
        Dialogs.showList(this, entry.file.getName(), items, which -> {
                    switch (which) {
                        case 0: showRenameDialog(entry.file); break;
                        case 1: duplicateEntry(entry.file); break;
                        case 2: showMoveDialog(entry.file); break;
                        case 3: showAddDialog(false); break;
                        case 4: showAddDialog(true); break;
                        case 5: confirmDelete(entry.file); break;
                        default: break;
                    }
                });
    }

    private void showRenameDialog(final File file) {
        Dialogs.showTextInput(this, R.string.editor_rename_title, R.string.editor_rename_hint,
                file.getName(),
                text -> {
                    if (text.isEmpty()) {
                        return getString(R.string.field_required);
                    }
                    if (text.contains("/") || text.contains("\\") || text.contains("..")) {
                        return getString(R.string.editor_name_invalid);
                    }
                    File dest = new File(file.getParentFile(), text);
                    if (!dest.equals(file) && dest.exists()) {
                        return getString(R.string.editor_name_exists);
                    }
                    return null;
                },
                name -> {
                    File dest = new File(file.getParentFile(), name);
                    if (dest.equals(file)) {
                        return;
                    }
                    if (!file.renameTo(dest)) {
                        Toasts.show(this, R.string.editor_save_failed,
                                Toast.LENGTH_LONG);
                        return;
                    }
                    retargetOpenTabs(file, dest);
                    if (selectedDir != null
                            && isAtOrUnder(selectedDir, file)) {
                        selectedDir = retargeted(selectedDir, file, dest);
                    }
                    refreshTree();
                    refreshTabs();
                    persistTabs();
                });
    }

    private void duplicateEntry(File file) {
        File parent = file.getParentFile();
        String name = file.getName();
        String base;
        String ext;
        int dot = name.lastIndexOf('.');
        if (dot > 0) {
            base = name.substring(0, dot);
            ext = name.substring(dot);
        } else {
            base = name;
            ext = "";
        }
        File dest = new File(parent, base + "_copy" + ext);
        int n = 2;
        while (dest.exists()) {
            dest = new File(parent, base + "_copy" + n + ext);
            n++;
        }
        try {
            copyRecursively(file, dest);
            refreshTree();
        } catch (IOException e) {
            Toasts.show(this, R.string.editor_save_failed, Toast.LENGTH_LONG);
        }
    }

    private void copyRecursively(File src, File dest) throws IOException {
        if (src.isDirectory()) {
            if (!dest.isDirectory() && !dest.mkdirs()) {
                throw new IOException("mkdirs failed");
            }
            File[] children = src.listFiles();
            if (children != null) {
                for (File child : children) {
                    copyRecursively(child, new File(dest, child.getName()));
                }
            }
            return;
        }
        try (FileInputStream in = new FileInputStream(src);
             FileOutputStream out = new FileOutputStream(dest)) {
            byte[] buf = new byte[8192];
            int read;
            while ((read = in.read(buf)) > 0) {
                out.write(buf, 0, read);
            }
        }
    }

    /** Move a file/folder into another folder of the same project. */
    private void showMoveDialog(final File file) {
        List<File> dirs = new ArrayList<>();
        collectDirs(projectDir, dirs);
        List<String> names = new ArrayList<>();
        for (File dir : dirs) {
            names.add(relativePath(dir));
        }
        Dialogs.showMoveFile(this, file.getName(), names, which -> {
                    File destDir = dirs.get(which);
                    if (destDir.equals(file.getParentFile())) {
                        return;
                    }
                    if (file.isDirectory()
                            && destDir.getAbsolutePath().startsWith(
                                    file.getAbsolutePath() + File.separator)) {
                        Toasts.show(this, R.string.editor_move_invalid,
                                Toast.LENGTH_LONG);
                        return;
                    }
                    File dest = new File(destDir, file.getName());
                    if (dest.exists()) {
                        Toasts.show(this, R.string.editor_name_exists,
                                Toast.LENGTH_LONG);
                        return;
                    }
                    if (!file.renameTo(dest)) {
                        Toasts.show(this, R.string.editor_save_failed,
                                Toast.LENGTH_LONG);
                        return;
                    }
                    retargetOpenTabs(file, dest);
                    if (selectedDir != null
                            && isAtOrUnder(selectedDir, file)) {
                        selectedDir = retargeted(selectedDir, file, dest);
                    }
                    refreshTree();
                    refreshTabs();
                    persistTabs();
                });
    }

    private static boolean isAtOrUnder(File file, File dir) {
        String path = file.getAbsolutePath();
        String base = dir.getAbsolutePath();
        return path.equals(base) || path.startsWith(base + File.separator);
    }

    private static File retargeted(File file, File oldBase, File newBase) {
        String suffix = file.getAbsolutePath()
                .substring(oldBase.getAbsolutePath().length());
        return suffix.isEmpty() ? newBase
                : new File(newBase.getAbsolutePath() + suffix);
    }

    /**
     * After a rename/move, every open tab at or under the old
     * path points at the new one — renaming a folder must not
     * leave its open files saving to the old location. The
     * loaded mtime is refreshed: the rename itself is not an
     * external edit.
     */
    private void retargetOpenTabs(File oldFile, File newFile) {
        for (OpenTab tab : tabs) {
            if (isAtOrUnder(tab.file, oldFile)) {
                tab.file = retargeted(tab.file, oldFile, newFile);
                tab.loadedMtime = tab.file.lastModified();
            }
        }
    }

    private void collectDirs(File dir, List<File> out) {
        FileTree.walkDirs(dir, new HashSet<>(HIDDEN_DIRS),
                FileTree.DEFAULT_MAX_DEPTH, out);
    }

    private void confirmDeleteSelected() {
        // The button deletes what the user is looking at: the
        // viewer file when the viewer is up, else the explorer
        // entry last picked (a selected folder included), else
        // the active tab. It used to always take the active
        // tab, so deleting a selected folder deleted the open
        // file instead.
        File target = null;
        if (viewerPane != null && viewerPane.getVisibility() == View.VISIBLE
                && breadcrumbFile != null) {
            target = breadcrumbFile;
        } else if (explorerSelection != null && explorerSelection.exists()) {
            target = explorerSelection;
        } else if (activeTab != null) {
            target = activeTab.file;
        } else if (selectedDir != null) {
            target = selectedDir;
        }
        if (target == null || target.equals(projectDir)) {
            return;
        }
        confirmDelete(target);
    }

    private void confirmDelete(final File target) {
        Dialogs.showConfirm(this,
                getString(R.string.editor_delete_title,
                        relativePath(target)),
                getString(R.string.editor_delete_body)
                        + "\n\n" + relativePath(target),
                getString(R.string.editor_delete_confirm), true,
                () -> deleteInBackground(target));
    }

    /**
     * Delete off the UI thread, however many files the folder
     * holds. It used to run right here on the tap, so a big
     * folder froze the app until Android killed it. Now the
     * target is renamed to a hidden sibling at once, counted
     * and deleted in parallel behind a progress card with
     * items done of total; Cancel stops and renames what is
     * left back. Tabs on the target close first.
     */
    private void deleteInBackground(final File target) {
        String targetPath = target.getAbsolutePath();
        List<OpenTab> doomed = new ArrayList<>();
        for (OpenTab t : tabs) {
            String path = t.file.getAbsolutePath();
            if (path.equals(targetPath)
                    || path.startsWith(targetPath + File.separator)) {
                doomed.add(t);
            }
        }
        boolean wasActive = doomed.contains(activeTab);
        tabs.removeAll(doomed);
        if (wasActive) {
            activeTab = null;
            if (!tabs.isEmpty()) {
                switchTab(tabs.get(tabs.size() - 1));
            } else {
                loading = true;
                codeEdit.setText("");
                loading = false;
                if (autosave != null) {
                    autosave.markSaved();
                }
                history.clear();
                editorPane.setVisibility(View.GONE);
                editorEmpty.setVisibility(View.VISIBLE);
                saveButton.setVisibility(View.GONE);
                deleteButton.setVisibility(View.GONE);
            }
        }
        if (breadcrumbFile != null
                && isAtOrUnder(breadcrumbFile, target)
                && (activeTab == null
                || !breadcrumbFile.equals(activeTab.file))) {
            breadcrumbFile = activeTab != null ? activeTab.file : null;
            viewerPane.setVisibility(View.GONE);
            editorPane.setVisibility(activeTab != null
                    ? View.VISIBLE : View.GONE);
            editorEmpty.setVisibility(activeTab != null
                    ? View.GONE : View.VISIBLE);
            updateBreadcrumb();
        }
        explorerSelection = activeTab != null ? activeTab.file : null;
        selectedDir = projectDir;
        deleteButton.setVisibility(activeTab != null
                ? View.VISIBLE : View.GONE);
        refreshTabs();
        persistTabs();

        String name = target.getName();
        AtomicBoolean cancelled = new AtomicBoolean();
        Dialogs.Progress[] holder = new Dialogs.Progress[1];
        Dialogs.Progress progress = Dialogs.showProgress(this,
                getString(R.string.editor_deleting, name), () -> {
                    cancelled.set(true);
                    if (holder[0] != null) {
                        holder[0].setCancelling(
                                getString(R.string.delete_stopping));
                    }
                });
        holder[0] = progress;
        progress.update(getString(R.string.delete_counting, 0));
        new Thread(() -> {
            File parent = target.getParentFile();
            File trash = parent == null ? null : new File(parent,
                    MainActivity.DELETING_PREFIX + name + "-"
                            + System.currentTimeMillis());
            boolean renamed = trash != null && target.renameTo(trash);
            File deleting = renamed ? trash : target;
            if (renamed) {
                runOnUiThread(this::refreshTree);
            }
            long[] lastShown = {0};
            FileIo.DeleteResult result = FileIo.deleteTreeFast(deleting,
                    cancelled, new FileIo.DeleteProgress() {
                        @Override public void onCounting(int found) {
                            showDeleteProgress(progress, lastShown, -1, found);
                        }

                        @Override public void onDeleting(int done, int total) {
                            showDeleteProgress(progress, lastShown, done, total);
                        }
                    });
            if ((result.cancelled || !result.complete()) && renamed
                    && deleting.exists() && !target.exists()) {
                deleting.renameTo(target);
            }
            final boolean success = result.complete() && !deleting.exists();
            runOnUiThread(() -> {
                if (isFinishing() || isDestroyed()) {
                    return;
                }
                progress.dismiss();
                if (result.cancelled) {
                    Toasts.show(this,
                            R.string.editor_delete_cancelled,
                            Toast.LENGTH_LONG);
                } else if (success) {
                    Toasts.show(this,
                            getString(R.string.editor_deleted, name),
                            Toast.LENGTH_SHORT);
                } else {
                    Toasts.show(this,
                            getString(R.string.editor_delete_failed, name),
                            Toast.LENGTH_LONG);
                }
                refreshTree();
                refreshGitStatus();
            });
        }, "aixfy-delete-file").start();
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

    // ------------------------------------------------------------------
    // Export ZIP (backup / share a project off the phone)
    // ------------------------------------------------------------------

    private void exportProjectZip() {
        final File zip = new File(projectDir.getParentFile(),
                projectDir.getName() + ".zip");
        new Thread(() -> {
            try (ZipOutputStream out = new ZipOutputStream(new FileOutputStream(zip))) {
                zipDir(projectDir, projectDir, out);
            } catch (IOException e) {
                runOnUiThread(() -> Toasts.show(EditorActivity.this,
                        R.string.editor_export_failed, Toast.LENGTH_LONG));
                return;
            }
            runOnUiThread(() -> Toasts.show(EditorActivity.this,
                    getString(R.string.editor_export_done, zip.getAbsolutePath()),
                    Toast.LENGTH_LONG));
        }).start();
    }

    private void zipDir(File root, File dir, ZipOutputStream out) throws IOException {
        File[] children = dir.listFiles();
        if (children == null) {
            return;
        }
        for (File child : children) {
            if (dir == root && HIDDEN_DIRS.contains(child.getName())) {
                continue;
            }
            String rel = FileIo.relativePath(root, child);
            if (child.isDirectory()) {
                zipDir(root, child, out);
            } else {
                out.putNextEntry(new ZipEntry(rel));
                try (FileInputStream in = new FileInputStream(child)) {
                    byte[] buf = new byte[8192];
                    int read;
                    while ((read = in.read(buf)) > 0) {
                        out.write(buf, 0, read);
                    }
                }
                out.closeEntry();
            }
        }
    }

    // ------------------------------------------------------------------
    // Toolbar overflow menu (Stitch): every editor action that used
    // to live in the action row now lives here — Find, Check,
    // Problems, Go to line, Quick Open, Search, Undo, Redo, Complete
    // word, Export ZIP. Nothing was removed, only moved.
    // ------------------------------------------------------------------

    private void showEditorMenu(View anchor) {
        PopupMenu menu = new PopupMenu(this, anchor);
        menu.getMenu().add(R.string.editor_find);
        menu.getMenu().add(R.string.editor_check);
        menu.getMenu().add(problems.isEmpty()
                ? getString(R.string.editor_problems)
                : getString(R.string.editor_problems_title, problems.size()));
        menu.getMenu().add(R.string.editor_goto_line);
        menu.getMenu().add(R.string.editor_quick_open);
        menu.getMenu().add(R.string.editor_search);
        menu.getMenu().add(R.string.editor_undo);
        menu.getMenu().add(R.string.editor_redo);
        menu.getMenu().add(R.string.editor_complete_word);
        menu.getMenu().add(R.string.editor_export_zip);
        menu.setOnMenuItemClickListener((MenuItem item) -> {
            if (item.getTitle().equals(getString(R.string.editor_find))) {
                toggleFindBar(true);
            } else if (item.getTitle().equals(getString(R.string.editor_check))) {
                runCheck();
            } else if (item.getTitle().equals(getString(R.string.editor_problems))
                    || item.getTitle().equals(getString(
                            R.string.editor_problems_title, problems.size()))) {
                toggleProblemsPanel();
            } else if (item.getTitle().equals(getString(R.string.editor_goto_line))) {
                showGoToLineDialog();
            } else if (item.getTitle().equals(getString(R.string.editor_quick_open))) {
                showQuickOpenDialog();
            } else if (item.getTitle().equals(getString(R.string.editor_search))) {
                showProjectSearchDialog();
            } else if (item.getTitle().equals(getString(R.string.editor_undo))) {
                doUndo();
            } else if (item.getTitle().equals(getString(R.string.editor_redo))) {
                doRedo();
            } else if (item.getTitle().equals(getString(R.string.editor_complete_word))) {
                showCompletionPopup();
            } else if (item.getTitle().equals(getString(R.string.editor_export_zip))) {
                exportProjectZip();
            } else {
                return false;
            }
            return true;
        });
        menu.show();
    }

    /**
     * Collapsible terminal panel: hidden by default, a real bash
     * on a PTY when shown (TerminalPanel). The play-icon build
     * button is separate and unchanged.
     */
    private void toggleTerminalPanel() {
        boolean show = terminalPanel.getVisibility() != View.VISIBLE;
        if (show) {
            terminalPanel.setVisibility(View.VISIBLE);
            Anim.in(terminalPanel);
        } else {
            Anim.out(terminalPanel);
        }
        if (show) {
            setPanelHeight(terminalPanel,
                    terminalPanel.getLayoutParams().height, TERMINAL_MIN_DP);
        }
        if (terminal == null) {
            return;
        }
        if (show) {
            // Sessions are kept while the panel is closed: the
            // shell keeps running, output keeps buffering, and
            // re-opening lands back in the same session.
            terminal.ensureStarted();
        } else {
            terminal.onPanelHidden();
        }
    }

    /** Explorer sidebar: width + open state remembered across sessions. */
    private static final String PREFS_EDITOR = "aixfy_editor";
    private static final String PREF_SIDEBAR_WIDTH_DP = "sidebar_width_dp";
    private static final String PREF_SIDEBAR_OPEN = "sidebar_open";
    private static final int SIDEBAR_MIN_DP = 140;
    private static final int SIDEBAR_MAX_DP = 420;
    private static final int SIDEBAR_DEFAULT_DP = 220;

    private int dp(int value) {
        return Math.round(value * getResources().getDisplayMetrics().density);
    }

    private void setupSidebarResize() {
        SharedPreferences prefs = getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE);
        int widthDp = prefs.getInt(PREF_SIDEBAR_WIDTH_DP, SIDEBAR_DEFAULT_DP);
        setSidebarWidthDp(widthDp);
        sidebarView.setVisibility(prefs.getBoolean(PREF_SIDEBAR_OPEN, true)
                ? View.VISIBLE : View.GONE);
        View drag = requireView(R.id.sidebar_drag);
        drag.setVisibility(sidebarView.getVisibility());
        drag.setOnTouchListener(new View.OnTouchListener() {
            private float startX;
            private int startWidth;

            @Override
            public boolean onTouch(View v, MotionEvent event) {
                switch (event.getActionMasked()) {
                    case MotionEvent.ACTION_DOWN:
                        startX = event.getRawX();
                        startWidth = sidebarView.getWidth();
                        return true;
                    case MotionEvent.ACTION_MOVE:
                        int width = startWidth + Math.round(event.getRawX() - startX);
                        int max = Math.min(dp(SIDEBAR_MAX_DP),
                                Math.round(getResources().getDisplayMetrics().widthPixels * 0.8f));
                        width = Math.max(dp(SIDEBAR_MIN_DP), Math.min(max, width));
                        ViewGroup.LayoutParams lp = sidebarView.getLayoutParams();
                        lp.width = width;
                        sidebarView.setLayoutParams(lp);
                        return true;
                    case MotionEvent.ACTION_UP:
                    case MotionEvent.ACTION_CANCEL:
                        int widthDpNow = Math.round(sidebarView.getWidth()
                                / getResources().getDisplayMetrics().density);
                        getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE).edit()
                                .putInt(PREF_SIDEBAR_WIDTH_DP, widthDpNow).apply();
                        return true;
                    default:
                        return false;
                }
            }
        });
    }

    private void setSidebarWidthDp(int widthDp) {
        int clamped = Math.max(SIDEBAR_MIN_DP, Math.min(SIDEBAR_MAX_DP, widthDp));
        ViewGroup.LayoutParams lp = sidebarView.getLayoutParams();
        lp.width = dp(clamped);
        sidebarView.setLayoutParams(lp);
    }

    /** Slide the explorer sidebar closed / open again. */
    private void toggleSidebar(boolean show) {
        sidebarView.setVisibility(show ? View.VISIBLE : View.GONE);
        requireView(R.id.sidebar_drag).setVisibility(
                show ? View.VISIBLE : View.GONE);
        getSharedPreferences(PREFS_EDITOR, MODE_PRIVATE).edit()
                .putBoolean(PREF_SIDEBAR_OPEN, show).apply();
        refreshTabs();
    }

    // ------------------------------------------------------------------
    // Any file type is viewable: images in a viewer, other binaries as
    // an info view. "Runnable" stays the toolbar Build action, which
    // builds the whole project (unchanged).
    // ------------------------------------------------------------------

    private static boolean isImageFile(File file) {
        String name = file.getName().toLowerCase(java.util.Locale.ROOT);
        return name.endsWith(".png") || name.endsWith(".jpg") || name.endsWith(".jpeg")
                || name.endsWith(".gif") || name.endsWith(".webp");
    }

    private void showViewer(File file) {
        breadcrumbFile = file;
        explorerSelection = file;
        viewerFile = file;
        updateBreadcrumb();
        editorPane.setVisibility(View.GONE);
        editorEmpty.setVisibility(View.GONE);
        viewerPane.setVisibility(View.VISIBLE);
        selectedDir = file.getParentFile();
        deleteButton.setVisibility(View.VISIBLE);
        updateExplorerPath();
        // Preview header + info card, all from the real file.
        TextView name = requireView(R.id.txt_viewer_name);
        name.setText(file.getName());
        TextView path = requireView(R.id.txt_viewer_path);
        File parent = file.getParentFile();
        path.setText(parent == null ? ""
                : relativePath(parent) + File.separator);
        TextView size = requireView(R.id.txt_viewer_size);
        size.setText(formatBytes(file.length()));
        TextView dims = requireView(R.id.txt_viewer_dims);
        TextView format = requireView(R.id.txt_viewer_format);
        String fileName = file.getName();
        int dot = fileName.lastIndexOf('.');
        format.setText(dot > 0
                ? fileName.substring(dot + 1).toUpperCase(java.util.Locale.ROOT)
                : "—");
        setViewerZoom(1f);
        if (isImageFile(file)) {
            Bitmap bitmap = decodeSampledBitmap(file);
            if (bitmap != null) {
                viewerImage.setImageBitmap(bitmap);
                viewerImage.setVisibility(View.VISIBLE);
                viewerInfo.setVisibility(View.GONE);
                dims.setText(bitmap.getWidth() + "×" + bitmap.getHeight());
                return;
            }
            // Undecodable image: fall through to the info view.
            viewerImage.setVisibility(View.GONE);
        } else {
            viewerImage.setVisibility(View.GONE);
        }
        dims.setText("—");
        viewerInfo.setVisibility(View.VISIBLE);
        viewerInfo.setText(getString(R.string.editor_binary_info,
                file.getName(), formatBytes(file.length())));
    }

    /** Decodes an image downsampled so no side exceeds 2048px. */
    private static Bitmap decodeSampledBitmap(File file) {
        try {
            BitmapFactory.Options bounds = new BitmapFactory.Options();
            bounds.inJustDecodeBounds = true;
            BitmapFactory.decodeFile(file.getAbsolutePath(), bounds);
            if (bounds.outWidth <= 0 || bounds.outHeight <= 0) {
                return null;
            }
            int sample = 1;
            while (bounds.outWidth / sample > 2048 || bounds.outHeight / sample > 2048) {
                sample *= 2;
            }
            BitmapFactory.Options opts = new BitmapFactory.Options();
            opts.inSampleSize = sample;
            return BitmapFactory.decodeFile(file.getAbsolutePath(), opts);
        } catch (RuntimeException e) {
            return null;
        }
    }

    private static String formatBytes(long bytes) {
        if (bytes < 1024) {
            return bytes + " B";
        }
        if (bytes < 1024 * 1024) {
            return String.format(java.util.Locale.ROOT, "%.1f KB", bytes / 1024.0);
        }
        return String.format(java.util.Locale.ROOT, "%.2f MB", bytes / (1024.0 * 1024.0));
    }

    // ------------------------------------------------------------------
    // Build — hands off to the terminal (worker B)
    // ------------------------------------------------------------------

    private void startBuild() {
        // Build what is on screen, in every tab, not what was
        // last saved — and stop when a save fails instead of
        // quietly building stale sources.
        if (!saveAllDirtyTabs()) {
            Toasts.show(this, R.string.editor_build_save_failed,
                    Toast.LENGTH_LONG);
            return;
        }
        // Ask for the project's daemons explicitly on the
        // Build path too (deduped inside DaemonPrewarm; starts
        // pause while the build runs and warm for the next).
        DaemonPrewarm.warmForProject(this, projectDir);
        AixfyBuildService.start(this, projectDir.getName());
        TerminalActivity.start(this, projectDir, new String[]{"build"});
    }

    // ------------------------------------------------------------------
    // Model + adapters
    // ------------------------------------------------------------------

    /** One open file: its text stays in memory so tab switches never re-read disk. */
    static final class OpenTab {
        File file;
        String text = "";
        int cursor;
        int scrollY;
        boolean dirty;
        /** Disk mtime when the text was loaded/last saved (0 = unknown). */
        long loadedMtime;

        OpenTab(File file) {
            this.file = file;
            this.loadedMtime = file.lastModified();
        }
    }

    static final class FileEntry {
        final File file;
        final int depth;

        FileEntry(File file, int depth) {
            this.file = file;
            this.depth = depth;
        }
    }

    private final class FileAdapter extends BaseAdapter {
        private final Context context;
        private final List<FileEntry> items;

        FileAdapter(Context context, List<FileEntry> items) {
            this.context = context;
            this.items = items;
        }

        @Override public int getCount() { return items.size(); }
        @Override public FileEntry getItem(int position) { return items.get(position); }
        @Override public long getItemId(int position) { return position; }

        @Override
        public View getView(int position, View convertView, ViewGroup parent) {
            View view = convertView;
            if (view == null) {
                view = LayoutInflater.from(context).inflate(R.layout.item_file, parent, false);
            }
            FileEntry entry = getItem(position);
            float density = context.getResources().getDisplayMetrics().density;
            // Indent guides: one 12dp segment per depth level (capped,
            // so deep native trees keep readable names), each with a
            // hairline down its middle.
            LinearLayout guides = view.findViewById(R.id.layout_file_guides);
            guides.removeAllViews();
            int levels = Math.min(entry.depth, 6);
            for (int i = 0; i < levels; i++) {
                View line = new View(context);
                LinearLayout.LayoutParams lineParams = new LinearLayout.LayoutParams(
                        Math.max(1, Math.round(density)),
                        ViewGroup.LayoutParams.MATCH_PARENT);
                lineParams.leftMargin = Math.round(6 * density);
                lineParams.rightMargin = Math.round(5 * density);
                line.setLayoutParams(lineParams);
                line.setBackgroundColor(
                        context.getColor(R.color.aixfy_outline_variant));
                guides.addView(line);
            }
            boolean dir = entry.file.isDirectory();
            boolean collapsed = dir && collapsedDirs.contains(entry.file.getAbsolutePath());
            boolean active = activeTab != null && entry.file.equals(activeTab.file);
            boolean selectedFolder = dir && entry.file.equals(selectedDir) && !active;
            ImageView iconView = view.findViewById(R.id.img_file_icon);
            TextView chevronView = view.findViewById(R.id.txt_file_chevron);
            TextView badgeView = view.findViewById(R.id.txt_file_badge);
            if (dir) {
                chevronView.setText(collapsed ? "\u25b8" : "\u25be");
                chevronView.setTextColor(context.getColor(selectedFolder
                        ? R.color.aixfy_primary : R.color.aixfy_outline));
                iconView.setImageResource(collapsed
                        ? R.drawable.ic_folder : R.drawable.ic_folder_open);
                iconView.setColorFilter(context.getColor(
                        collapsed ? R.color.aixfy_outline : R.color.aixfy_primary));
                badgeView.setVisibility(View.GONE);
            } else {
                chevronView.setText("");
                String name = entry.file.getName();
                iconView.setImageResource(iconForFile(name));
                iconView.setColorFilter(context.getColor(tintForFile(name)));
                String badge = badgeForFile(name);
                badgeView.setText(badge);
                badgeView.setVisibility(badge.isEmpty()
                        ? View.GONE : View.VISIBLE);
            }
            TextView nameView = view.findViewById(R.id.txt_file_name);
            nameView.setText(entry.file.getName());
            // The active file's name marquees so it stays fully readable.
            nameView.setSelected(active);
            nameView.setTypeface(null, dir || active
                    ? android.graphics.Typeface.BOLD
                    : android.graphics.Typeface.NORMAL);
            nameView.setTextColor(context.getColor(active
                    ? R.color.aixfy_primary : R.color.aixfy_on_surface));
            // Git state: letter on the file, count on its folders.
            TextView gitView = view.findViewById(R.id.txt_file_git);
            String rel = relativePath(entry.file).replace(File.separator, "/");
            if (dir) {
                Integer count = gitFolderCount.get(rel);
                if (count != null && count > 0) {
                    gitView.setText("\u25cf " + count);
                    gitView.setTextColor(Palette.warning);
                    gitView.setVisibility(View.VISIBLE);
                    if (!active) {
                        nameView.setTextColor(Palette.warning);
                    }
                } else {
                    gitView.setVisibility(View.GONE);
                }
            } else {
                Character state = gitFileState.get(rel);
                if (state != null) {
                    gitView.setText(String.valueOf(state.charValue()));
                    gitView.setTextColor(gitStateColor(state));
                    gitView.setVisibility(View.VISIBLE);
                    badgeView.setVisibility(View.GONE);
                    if (!active) {
                        nameView.setTextColor(gitStateColor(state));
                    }
                } else {
                    gitView.setVisibility(View.GONE);
                }
            }
            // Dirty dot: an open tab with unsaved edits.
            boolean dirty = false;
            for (OpenTab tab : tabs) {
                if (tab.dirty && tab.file.equals(entry.file)) {
                    dirty = true;
                    break;
                }
            }
            view.findViewById(R.id.txt_file_dirty).setVisibility(
                    dirty ? View.VISIBLE : View.GONE);
            if (dirty) {
                badgeView.setVisibility(View.GONE);
            }
            // Active file vs selected folder read differently: the
            // active file gets the stronger tint plus a primary
            // accent bar; the selected folder a quieter wash.
            view.findViewById(R.id.view_file_accent).setBackgroundColor(
                    context.getColor(android.R.color.transparent));
            if (active || selectedFolder) {
                GradientDrawable rowBg = new GradientDrawable();
                rowBg.setShape(GradientDrawable.RECTANGLE);
                rowBg.setCornerRadius(12
                        * context.getResources().getDisplayMetrics().density);
                rowBg.setColor(context.getColor(active
                        ? R.color.aixfy_explorer_active_bg
                        : R.color.aixfy_explorer_selected_bg));
                view.setBackground(rowBg);
            } else {
                view.setBackgroundColor(
                        context.getColor(android.R.color.transparent));
            }
            return view;
        }

        /** File-type icon: code / image / archive / plain text. */
        private static int iconForFile(String name) {
            String lower = name.toLowerCase(java.util.Locale.ROOT);
            if (lower.endsWith(".java") || lower.endsWith(".kt") || lower.endsWith(".kts")
                    || lower.endsWith(".xtend")) {
                return R.drawable.ic_code;
            }
            if (lower.endsWith(".png") || lower.endsWith(".jpg") || lower.endsWith(".jpeg")
                    || lower.endsWith(".gif") || lower.endsWith(".webp")
                    || lower.endsWith(".svg")) {
                return R.drawable.ic_image;
            }
            if (lower.endsWith(".jar") || lower.endsWith(".aar") || lower.endsWith(".aix")
                    || lower.endsWith(".zip")) {
                return R.drawable.ic_folder_zip;
            }
            return R.drawable.ic_description;
        }

        /** Icon tint per file type, so kinds scan apart at a glance. */
        private static int tintForFile(String name) {
            String lower = name.toLowerCase(java.util.Locale.ROOT);
            if (lower.endsWith(".java")) {
                return R.color.aixfy_file_java;
            }
            if (lower.endsWith(".kt") || lower.endsWith(".kts")) {
                return R.color.aixfy_file_kotlin;
            }
            if (lower.endsWith(".xtend")) {
                return R.color.aixfy_file_xtend;
            }
            if (lower.endsWith(".xml")) {
                return R.color.aixfy_file_xml;
            }
            if (lower.endsWith(".yml") || lower.endsWith(".yaml")) {
                return R.color.aixfy_file_yaml;
            }
            if (lower.endsWith(".png") || lower.endsWith(".jpg")
                    || lower.endsWith(".jpeg") || lower.endsWith(".gif")
                    || lower.endsWith(".webp") || lower.endsWith(".svg")) {
                return R.color.aixfy_file_image;
            }
            if (lower.endsWith(".jar") || lower.endsWith(".aar")
                    || lower.endsWith(".aix") || lower.endsWith(".zip")) {
                return R.color.aixfy_file_archive;
            }
            return R.color.aixfy_on_surface_variant;
        }

        /** Short type badge at the row end ("" = no badge). */
        private static String badgeForFile(String name) {
            String lower = name.toLowerCase(java.util.Locale.ROOT);
            if (lower.endsWith(".java")) return "JAVA";
            if (lower.endsWith(".kt") || lower.endsWith(".kts")) return "KT";
            if (lower.endsWith(".xtend")) return "XTEND";
            if (lower.endsWith(".xml")) return "XML";
            if (lower.endsWith(".yml") || lower.endsWith(".yaml")) return "YAML";
            if (lower.endsWith(".json")) return "JSON";
            if (lower.endsWith(".md")) return "MD";
            if (lower.endsWith(".png") || lower.endsWith(".jpg")
                    || lower.endsWith(".jpeg") || lower.endsWith(".gif")
                    || lower.endsWith(".webp") || lower.endsWith(".svg")) {
                return "IMG";
            }
            int dot = lower.lastIndexOf('.');
            if (dot >= 0 && (lower.endsWith(".jar") || lower.endsWith(".aar")
                    || lower.endsWith(".aix") || lower.endsWith(".zip"))) {
                return lower.substring(dot + 1)
                        .toUpperCase(java.util.Locale.ROOT);
            }
            return "";
        }
    }

    private final class ProblemAdapter extends BaseAdapter {
        private final Context context;
        private final List<ProblemParser.Problem> items;
        /** Rows on show, as indices into items (tab filter). */
        private final List<Integer> display;
        private final File projectDir;
        /** Multi-selection state (original indices), driven by the activity. */
        final Set<Integer> selected = new HashSet<>();
        boolean selecting;

        ProblemAdapter(Context context, List<ProblemParser.Problem> items,
                       List<Integer> display, File projectDir) {
            this.context = context;
            this.items = items;
            this.display = display;
            this.projectDir = projectDir;
        }

        @Override public int getCount() { return display.size(); }
        @Override public ProblemParser.Problem getItem(int position) {
            return items.get(display.get(position));
        }
        @Override public long getItemId(int position) { return position; }

        @Override
        public View getView(int position, View convertView, ViewGroup parent) {
            View view = convertView;
            if (view == null) {
                view = LayoutInflater.from(context)
                        .inflate(R.layout.item_problem, parent, false);
            }
            ProblemParser.Problem problem = getItem(position);
            int index = display.get(position);
            CheckBox check = view.findViewById(R.id.chk_problem_selected);
            check.setVisibility(selecting ? View.VISIBLE : View.GONE);
            check.setChecked(selected.contains(index));
            view.setBackground(cardBg(selecting && selected.contains(index)
                    ? R.color.aixfy_surface_container_high
                    : R.color.aixfy_surface_container, 12));
            TextView severity = view.findViewById(R.id.txt_problem_severity);
            severity.setText(problem.error ? "\u2297" : "\u26a0");
            severity.setTextColor(context.getColor(problem.error
                    ? R.color.aixfy_error : R.color.aixfy_warning));
            String location = problem.locationLabel(projectDir);
            if (problem.line > 0) {
                location = "Ln " + problem.line
                        + (problem.column > 0
                                ? ", Col " + problem.column : "")
                        + "  ·  " + location;
            }
            view.<TextView>findViewById(R.id.txt_problem_location)
                    .setText(location);
            view.<TextView>findViewById(R.id.txt_problem_message)
                    .setText(problem.message);
            return view;
        }
    }
}
