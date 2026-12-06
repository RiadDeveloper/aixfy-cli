package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.LayoutInflater;
import android.view.View;
import android.view.ViewGroup;
import android.widget.BaseAdapter;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ListView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;

/**
 * Project editor: a recursive file tree, a small monospace editor with a
 * line-number gutter, and a Build button that hands off to the terminal.
 *
 * <p>Plain framework widgets only (no androidx/RecyclerView — see
 * DESIGN.md). Files are read as UTF-8 text; binary files are refused
 * rather than mangled. Generated / VCS trees ({@code .git},
 * {@code .AIXFY}, {@code build}) are hidden from the tree.</p>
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

    private File projectDir;
    private File selectedDir;
    private File openFile;
    private boolean dirty;

    private ListView fileList;
    private final List<FileEntry> entries = new ArrayList<>();
    private FileAdapter adapter;

    private View editorPane;
    private View editorEmpty;
    private TextView gutter;
    private EditText codeEdit;
    private Button saveButton;
    private Button deleteButton;

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(R.layout.activity_editor);

        projectDir = new File(getIntent().getStringExtra(EXTRA_PROJECT_DIR));
        selectedDir = projectDir;

        ((TextView) findViewById(R.id.txt_project_title)).setText(projectDir.getName());

        fileList = findViewById(R.id.list_files);
        adapter = new FileAdapter(this, entries);
        fileList.setAdapter(adapter);
        fileList.setOnItemClickListener((parent, view, position, id) -> {
            FileEntry entry = entries.get(position);
            if (entry.file.isDirectory()) {
                selectedDir = entry.file;
                deleteButton.setVisibility(View.VISIBLE);
            } else {
                openFile(entry.file);
            }
            adapter.notifyDataSetChanged();
        });

        editorPane = findViewById(R.id.editor_pane);
        editorEmpty = findViewById(R.id.txt_editor_empty);
        gutter = findViewById(R.id.txt_gutter);
        codeEdit = findViewById(R.id.edit_code);
        saveButton = findViewById(R.id.btn_save);
        deleteButton = findViewById(R.id.btn_delete);

        codeEdit.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int start, int count, int after) {}
            @Override public void onTextChanged(CharSequence s, int start, int before, int count) {}
            @Override public void afterTextChanged(Editable s) {
                if (openFile != null && !dirty) {
                    dirty = true;
                    saveButton.setVisibility(View.VISIBLE);
                }
                updateGutter();
            }
        });
        codeEdit.setOnScrollChangeListener((v, scrollX, scrollY, oldX, oldY) ->
                gutter.setScrollY(scrollY));

        findViewById(R.id.btn_back).setOnClickListener(v -> onBackPressed());
        saveButton.setOnClickListener(v -> saveOpenFile());
        findViewById(R.id.btn_build).setOnClickListener(v -> startBuild());
        findViewById(R.id.btn_add_file).setOnClickListener(v -> showAddDialog(false));
        findViewById(R.id.btn_add_folder).setOnClickListener(v -> showAddDialog(true));
        deleteButton.setOnClickListener(v -> confirmDeleteSelected());

        refreshTree();
    }

    @Override
    public void onBackPressed() {
        if (dirty && openFile != null) {
            new AlertDialog.Builder(this)
                    .setTitle(R.string.editor_discard_title)
                    .setMessage(getString(R.string.editor_discard_body, openFile.getName()))
                    .setPositiveButton(R.string.editor_discard_confirm,
                            (dialog, which) -> super.onBackPressed())
                    .setNegativeButton(R.string.cancel, null)
                    .show();
        } else {
            super.onBackPressed();
        }
    }

    // ------------------------------------------------------------------
    // File tree
    // ------------------------------------------------------------------

    private void refreshTree() {
        entries.clear();
        collectEntries(projectDir, 0, entries);
        adapter.notifyDataSetChanged();
    }

    private void collectEntries(File dir, int depth, List<FileEntry> out) {
        File[] children = dir.listFiles();
        if (children == null) {
            return;
        }
        Arrays.sort(children, (a, b) -> {
            if (a.isDirectory() != b.isDirectory()) {
                return a.isDirectory() ? -1 : 1; // directories first
            }
            return a.getName().compareToIgnoreCase(b.getName());
        });
        for (File child : children) {
            String name = child.getName();
            if (name.startsWith(".") && HIDDEN_DIRS.contains(name)) {
                continue;
            }
            if (child.isDirectory() && HIDDEN_DIRS.contains(name)) {
                continue;
            }
            out.add(new FileEntry(child, depth));
            if (child.isDirectory()) {
                collectEntries(child, depth + 1, out);
            }
        }
    }

    // ------------------------------------------------------------------
    // Editing
    // ------------------------------------------------------------------

    private void openFile(File file) {
        if (dirty && openFile != null && !openFile.equals(file)) {
            new AlertDialog.Builder(this)
                    .setTitle(R.string.editor_discard_title)
                    .setMessage(getString(R.string.editor_discard_body, openFile.getName()))
                    .setPositiveButton(R.string.editor_discard_confirm, (dialog, which) -> {
                        dirty = false;
                        openFile(file);
                    })
                    .setNegativeButton(R.string.cancel, null)
                    .show();
            return;
        }
        if (file.length() > MAX_EDITABLE_BYTES || isProbablyBinary(file)) {
            Toast.makeText(this, R.string.editor_binary_file, Toast.LENGTH_LONG).show();
            return;
        }
        try {
            String text = new String(Files.readAllBytes(file.toPath()), StandardCharsets.UTF_8);
            openFile = file;
            selectedDir = file.getParentFile();
            dirty = false;
            codeEdit.setText(text);
            codeEdit.setSelection(0);
            saveButton.setVisibility(View.GONE);
            deleteButton.setVisibility(View.VISIBLE);
            editorPane.setVisibility(View.VISIBLE);
            editorEmpty.setVisibility(View.GONE);
            updateGutter();
        } catch (IOException e) {
            Toast.makeText(this, R.string.editor_open_failed, Toast.LENGTH_LONG).show();
        }
    }

    private void saveOpenFile() {
        if (openFile == null) {
            return;
        }
        try {
            Files.write(openFile.toPath(),
                    codeEdit.getText().toString().getBytes(StandardCharsets.UTF_8));
            dirty = false;
            saveButton.setVisibility(View.GONE);
            Toast.makeText(this, R.string.editor_saved, Toast.LENGTH_SHORT).show();
            refreshTree();
        } catch (IOException e) {
            Toast.makeText(this, R.string.editor_save_failed, Toast.LENGTH_LONG).show();
        }
    }

    private void updateGutter() {
        int lines = codeEdit.getText().toString().split("\n", -1).length;
        StringBuilder numbers = new StringBuilder(lines * 3);
        for (int i = 1; i <= lines; i++) {
            numbers.append(i).append('\n');
        }
        gutter.setText(numbers.toString());
    }

    /** Sniffs the first bytes for NUL — good enough to keep jars/pngs out. */
    private boolean isProbablyBinary(File file) {
        try {
            byte[] head = Files.readAllBytes(file.toPath());
            int probe = Math.min(head.length, 4096);
            for (int i = 0; i < probe; i++) {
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
    // Add / delete
    // ------------------------------------------------------------------

    private void showAddDialog(boolean folder) {
        View view = LayoutInflater.from(this).inflate(R.layout.dialog_text_input, null);
        EditText input = view.findViewById(R.id.input_text);
        input.setHint(R.string.editor_new_name_hint);
        new AlertDialog.Builder(this)
                .setTitle(getString(R.string.editor_new_title, selectedDir.getName()))
                .setView(view)
                .setPositiveButton(android.R.string.ok, (dialog, which) -> {
                    String name = input.getText().toString().trim();
                    if (name.isEmpty() || name.contains("..")) {
                        return;
                    }
                    File target = new File(selectedDir, name);
                    try {
                        if (folder) {
                            Files.createDirectories(target.toPath());
                        } else {
                            if (target.getParentFile() != null) {
                                Files.createDirectories(target.getParentFile().toPath());
                            }
                            Files.createFile(target.toPath());
                        }
                        refreshTree();
                    } catch (IOException e) {
                        Toast.makeText(this, R.string.editor_save_failed, Toast.LENGTH_LONG).show();
                    }
                })
                .setNegativeButton(R.string.cancel, null)
                .show();
    }

    private void confirmDeleteSelected() {
        File target = openFile != null ? openFile : selectedDir;
        if (target == null || target.equals(projectDir)) {
            return;
        }
        new AlertDialog.Builder(this)
                .setTitle(getString(R.string.editor_delete_title, target.getName()))
                .setMessage(R.string.editor_delete_body)
                .setPositiveButton(R.string.editor_delete_confirm, (dialog, which) -> {
                    deleteRecursively(target);
                    if (target.equals(openFile)) {
                        openFile = null;
                        dirty = false;
                        codeEdit.setText("");
                        saveButton.setVisibility(View.GONE);
                        editorPane.setVisibility(View.GONE);
                        editorEmpty.setVisibility(View.VISIBLE);
                    }
                    selectedDir = projectDir;
                    deleteButton.setVisibility(View.GONE);
                    refreshTree();
                })
                .setNegativeButton(R.string.cancel, null)
                .show();
    }

    private void deleteRecursively(File file) {
        if (file.isDirectory()) {
            File[] children = file.listFiles();
            if (children != null) {
                for (File child : children) {
                    deleteRecursively(child);
                }
            }
        }
        // Best effort — a failed delete just leaves the file in the tree.
        file.delete();
    }

    // ------------------------------------------------------------------
    // Build — hands off to the terminal (worker B)
    // ------------------------------------------------------------------

    private void startBuild() {
        AixfyBuildService.start(this, projectDir.getName());
        TerminalActivity.start(this, projectDir, new String[]{"build"});
    }

    // ------------------------------------------------------------------
    // Model + adapter
    // ------------------------------------------------------------------

    static final class FileEntry {
        final File file;
        final int depth;

        FileEntry(File file, int depth) {
            this.file = file;
            this.depth = depth;
        }
    }

    private static final class FileAdapter extends BaseAdapter {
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
            view.setPadding(entry.depth * 28, 0, 0, 0);
            boolean dir = entry.file.isDirectory();
            ((TextView) view.findViewById(R.id.txt_file_icon)).setText(dir ? "▸" : "•");
            TextView nameView = view.findViewById(R.id.txt_file_name);
            nameView.setText(entry.file.getName());
            nameView.setTypeface(null, dir ? android.graphics.Typeface.BOLD
                    : android.graphics.Typeface.NORMAL);
            return view;
        }
    }
}
