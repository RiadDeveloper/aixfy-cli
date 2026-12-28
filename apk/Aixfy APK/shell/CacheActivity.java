package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.os.Bundle;
import android.os.Environment;
import android.os.StatFs;
import android.text.Editable;
import android.text.TextUtils;
import android.text.TextWatcher;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.graphics.Canvas;
import android.graphics.Color;
import android.graphics.Paint;
import android.graphics.RectF;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.view.ViewGroup;
import android.widget.FrameLayout;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * Cache &amp; storage screen: every cache Aixfy keeps, with sizes,
 * and the downloaded libraries one by one.
 *
 * <p>The screen never resolves a cache path itself. Everything it
 * shows comes from the CLI seam ({@code aixfy cache list/deps/clear
 * --format=json}, see cache_manage.go) run through
 * {@link CliBridge#runCli}; the JSON is the contract. Clearing is
 * always confirmed first, with the CLI's own warning text, and the
 * list refreshes afterwards with a "freed" toast.</p>
 *
 * <p>Project context: the project cache category and unused-file
 * pruning are per-project in the CLI. Opened from Settings there is
 * no project, so the most recently modified project in the projects
 * folder is used and named on screen (the Project cache card says
 * which project it means). Callers that know the project can pass
 * {@link #EXTRA_PROJECT_DIR}. With no project at all the category
 * shows as not clearable and pruning reports the CLI's reason.</p>
 */
public class CacheActivity extends Activity {

    private String themeAtCreate;
    private boolean nightAtCreate;

    public static final String EXTRA_PROJECT_DIR = "project_dir";

    // Stitch palette.

    public static void start(Context context) {
        context.startActivity(new Intent(context, CacheActivity.class));
    }

    public static void start(Context context, File projectDir) {
        Intent intent = new Intent(context, CacheActivity.class);
        if (projectDir != null) {
            intent.putExtra(EXTRA_PROJECT_DIR, projectDir.getAbsolutePath());
        }
        context.startActivity(intent);
    }

    /** Library rows shown before "Show more" (keeps a huge store smooth). */
    private static final int DEP_PAGE = 60;

    private LinearLayout container;
    private ScrollView scrollView;
    private View loadingView;
    private TextView loadingText;
    private View errorView;
    private TextView errorText;

    private File workDir;
    private File projectDir;

    private final List<Category> categories = new ArrayList<>();
    private final List<Dep> deps = new ArrayList<>();
    private long totalBytes;
    private int totalFiles;
    private long depsTotalBytes;
    private boolean loaded;
    private boolean busy;

    private String searchQuery = "";
    private int depsShown = DEP_PAGE;
    private LinearLayout depsRows;
    private TextView depsSummary;

    private static final class Category {
        String name;
        String path;
        long bytes;
        int files;
        boolean clearable;
        String warning;
    }

    private static final class Dep {
        String group;
        String artifact;
        String version;
        long bytes;
        final List<String> locations = new ArrayList<>();
        final List<String> usedBy = new ArrayList<>();

        String coordinate() {
            return group + ":" + artifact + ":" + version;
        }
    }

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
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
        AppSettings.recreateIfThemeChanged(this, themeAtCreate);
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        themeAtCreate = AppSettings.getTheme(this);
        nightAtCreate = AppSettings.isNight(this);
        setContentView(R.layout.activity_cache);
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());
        findViewById(R.id.btn_refresh).setOnClickListener(v -> load());
        findViewById(R.id.btn_cache_retry).setOnClickListener(v -> load());
        container = findViewById(R.id.cache_container);
        scrollView = findViewById(R.id.scroll_cache);
        loadingView = findViewById(R.id.cache_loading);
        loadingText = findViewById(R.id.txt_cache_loading);
        errorView = findViewById(R.id.cache_error);
        errorText = findViewById(R.id.txt_cache_error);

        projectDir = resolveProjectDir();
        workDir = projectDir != null ? projectDir : getFilesDir();
        load();
    }

    /**
     * The project the per-project numbers refer to: the caller's
     * project when given, else the most recently modified project
     * (a folder holding aixfy.yml) in the projects folder.
     */
    private File resolveProjectDir() {
        String extra = getIntent() != null
                ? getIntent().getStringExtra(EXTRA_PROJECT_DIR) : null;
        if (extra != null && new File(extra).isDirectory()) {
            return new File(extra);
        }
        File projectsDir = AppSettings.getProjectsDir(this);
        if (projectsDir == null || !projectsDir.isDirectory()) {
            return null;
        }
        File[] children = projectsDir.listFiles();
        if (children == null) {
            return null;
        }
        File newest = null;
        for (File child : children) {
            if (!child.isDirectory()
                    || !new File(child, "aixfy.yml").isFile()) {
                continue;
            }
            if (newest == null || child.lastModified() > newest.lastModified()) {
                newest = child;
            }
        }
        return newest;
    }

    // ------------------------------------------------------------------
    // CLI seam: one JSON object per run
    // ------------------------------------------------------------------

    private interface JsonCallback {
        void onResult(JSONObject json, String error);
    }

    /**
     * Runs one {@code aixfy cache ... --format=json} command. The
     * listener form of runCli merges stdout and stderr line by line;
     * the JSON contract is one object on one line (an error object
     * carries {@code ok:false} and {@code error}), so the last line
     * that parses as JSON wins and everything else is ignored.
     * Callback arrives on the UI thread.
     */
    private void runJson(String[] args, final JsonCallback callback) {
        final StringBuilder lines = new StringBuilder();
        CliBridge.runCli(this, args, workDir, new CliBridge.CliListener() {
            @Override
            public void onOutput(String line) {
                synchronized (lines) {
                    lines.append(line).append('\n');
                }
            }

            @Override
            public void onExit(final int code) {
                JSONObject json = null;
                String lastLine = "";
                synchronized (lines) {
                    for (String line : lines.toString().split("\n")) {
                        String trimmed = line.trim();
                        if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
                            try {
                                json = new JSONObject(trimmed);
                            } catch (JSONException ignored) {
                                // Not the JSON object; keep looking.
                            }
                        } else if (!trimmed.isEmpty()) {
                            lastLine = trimmed;
                        }
                    }
                }
                final JSONObject result = json;
                final String plainError = lastLine;
                runOnUiThread(() -> {
                    if (isFinishing()) {
                        return;
                    }
                    if (result == null) {
                        callback.onResult(null, plainError.isEmpty()
                                ? "The Aixfy CLI returned no result (exit "
                                        + code + ")."
                                : plainError);
                    } else if (!result.optBoolean("ok", false)) {
                        String error = result.optString("error", "");
                        callback.onResult(null, error.isEmpty()
                                ? "The Aixfy CLI failed (exit " + code + ")."
                                : error);
                    } else {
                        callback.onResult(result, null);
                    }
                });
            }
        });
    }

    // ------------------------------------------------------------------
    // Loading
    // ------------------------------------------------------------------

    private void load() {
        if (busy) {
            return;
        }
        busy = true;
        errorView.setVisibility(View.GONE);
        showLoading(R.string.cache_loading);
        final int[] pending = {2};
        final String[] firstError = {null};
        final JSONObject[] listJson = {null};
        final JSONObject[] depsJson = {null};

        JsonCallback done = (json, error) -> {
            // Both callbacks land on the UI thread; count down here.
            if (--pending[0] > 0) {
                if (error != null && firstError[0] == null) {
                    firstError[0] = error;
                }
                loadingText.setText(R.string.cache_loading_deps);
                return;
            }
            busy = false;
            hideLoading();
            String failure = error != null ? error : firstError[0];
            if (failure != null || listJson[0] == null || depsJson[0] == null) {
                showLoadError(failure != null ? failure
                        : "The Aixfy CLI returned no result.");
                return;
            }
            try {
                parseList(listJson[0]);
                parseDeps(depsJson[0]);
            } catch (JSONException e) {
                showLoadError(e.getMessage());
                return;
            }
            loaded = true;
            render();
        };

        runJson(new String[]{"cache", "list", "--format=json"}, (json, error) -> {
            listJson[0] = json;
            done.onResult(json, error);
        });
        runJson(new String[]{"cache", "deps", "--format=json"}, (json, error) -> {
            depsJson[0] = json;
            done.onResult(json, error);
        });
    }

    private void showLoadError(String reason) {
        if (loaded) {
            // A refresh failed: keep the old numbers, say why.
            Toasts.show(this, getString(R.string.cache_failed, reason),
                    Toast.LENGTH_LONG);
            return;
        }
        errorText.setText(reason);
        errorView.setVisibility(View.VISIBLE);
    }

    private void parseList(JSONObject json) throws JSONException {
        categories.clear();
        JSONArray array = json.optJSONArray("categories");
        if (array != null) {
            for (int i = 0; i < array.length(); i++) {
                JSONObject obj = array.getJSONObject(i);
                Category cat = new Category();
                cat.name = obj.optString("name", "");
                cat.path = obj.optString("path", "");
                cat.bytes = obj.optLong("bytes", 0);
                cat.files = obj.optInt("files", 0);
                cat.clearable = obj.optBoolean("clearable", false);
                cat.warning = obj.optString("warning", "");
                categories.add(cat);
            }
        }
        totalBytes = json.optLong("totalBytes", 0);
        totalFiles = json.optInt("totalFiles", 0);
    }

    private void parseDeps(JSONObject json) throws JSONException {
        deps.clear();
        JSONArray array = json.optJSONArray("dependencies");
        if (array != null) {
            for (int i = 0; i < array.length(); i++) {
                JSONObject obj = array.getJSONObject(i);
                Dep dep = new Dep();
                dep.group = obj.optString("group", "");
                dep.artifact = obj.optString("artifact", "");
                dep.version = obj.optString("version", "");
                dep.bytes = obj.optLong("bytes", 0);
                JSONArray locations = obj.optJSONArray("locations");
                if (locations != null) {
                    for (int j = 0; j < locations.length(); j++) {
                        dep.locations.add(locations.optString(j, ""));
                    }
                }
                JSONArray usedBy = obj.optJSONArray("usedBy");
                if (usedBy != null) {
                    for (int j = 0; j < usedBy.length(); j++) {
                        dep.usedBy.add(usedBy.optString(j, ""));
                    }
                }
                deps.add(dep);
            }
        }
        // Biggest first: the ones worth deleting are at the top.
        deps.sort((a, b) -> Long.compare(b.bytes, a.bytes));
        depsTotalBytes = json.optLong("totalBytes", 0);
    }

    // ------------------------------------------------------------------
    // Rendering
    // ------------------------------------------------------------------

    private void render() {
        int scrollY = scrollView.getScrollY();
        container.removeAllViews();
        depsShown = DEP_PAGE;
        renderSummary();
        addSectionHeader(R.string.cache_categories);
        LinearLayout group = card();
        group.setPadding(0, dp(4), 0, dp(4));
        boolean first = true;
        for (Category cat : categories) {
            if (!first) {
                group.addView(divider());
            }
            group.addView(categoryRow(cat));
            first = false;
        }
        container.addView(group);
        renderDepsSection();
        scrollView.post(() -> scrollView.scrollTo(0, scrollY));
    }

    /** Usage card: ring with the used share, totals on the right. */
    private void renderSummary() {
        LinearLayout card = card();
        card.setOrientation(LinearLayout.HORIZONTAL);
        card.setGravity(Gravity.CENTER_VERTICAL);
        card.setPadding(dp(20), dp(20), dp(20), dp(20));

        long free = freeBytes();
        long volume = totalBytes + free;
        float usedShare = volume > 0 ? (float) totalBytes / volume : 0f;

        FrameLayout ringBox = new FrameLayout(this);
        ringBox.setLayoutParams(new LinearLayout.LayoutParams(dp(116), dp(116)));
        ringBox.addView(new UsageRing(usedShare));
        LinearLayout ringText = new LinearLayout(this);
        ringText.setOrientation(LinearLayout.VERTICAL);
        ringText.setGravity(Gravity.CENTER);
        ringText.setLayoutParams(new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.MATCH_PARENT));
        TextView ringValue = new TextView(this);
        ringValue.setText(formatBytes(totalBytes));
        ringValue.setTextSize(TypedValue.COMPLEX_UNIT_SP, 17);
        ringValue.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        ringValue.setTextColor(Palette.text);
        ringValue.setGravity(Gravity.CENTER);
        ringText.addView(ringValue);
        TextView ringLabel = new TextView(this);
        ringLabel.setText("used");
        ringLabel.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        ringLabel.setTextColor(Palette.muted);
        ringLabel.setGravity(Gravity.CENTER);
        ringText.addView(ringLabel);
        ringBox.addView(ringText);
        card.addView(ringBox);

        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams textsParams = new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        textsParams.leftMargin = dp(20);
        texts.setLayoutParams(textsParams);
        TextView title = new TextView(this);
        title.setText(R.string.cache_total);
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 17);
        title.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        title.setTextColor(Palette.text);
        texts.addView(title);
        TextView detail = new TextView(this);
        detail.setText(formatBytes(totalBytes) + " of " + formatBytes(volume));
        detail.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        detail.setTextColor(Palette.muted);
        detail.setPadding(0, dp(4), 0, 0);
        texts.addView(detail);
        TextView available = new TextView(this);
        available.setText(getString(R.string.cache_free_space, formatBytes(free)));
        available.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        available.setTextColor(Palette.primary);
        available.setPadding(0, dp(2), 0, 0);
        texts.addView(available);
        TextView files = new TextView(this);
        files.setText(getString(R.string.cache_files_count, totalFiles));
        files.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        files.setTextColor(Palette.muted);
        files.setPadding(0, dp(2), 0, 0);
        texts.addView(files);
        card.addView(texts);
        container.addView(card);
    }

    /** The usage ring: dark track, teal arc for the used share. */
    private final class UsageRing extends View {
        private final float share;
        private final Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);

        UsageRing(float share) {
            super(CacheActivity.this);
            this.share = Math.max(0f, Math.min(1f, share));
            setLayoutParams(new FrameLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.MATCH_PARENT));
        }

        @Override
        protected void onDraw(Canvas canvas) {
            float stroke = dp(11);
            float inset = stroke / 2f + dp(2);
            RectF oval = new RectF(inset, inset,
                    getWidth() - inset, getHeight() - inset);
            paint.setStyle(Paint.Style.STROKE);
            paint.setStrokeWidth(stroke);
            paint.setStrokeCap(Paint.Cap.ROUND);
            paint.setColor(Palette.border);
            canvas.drawArc(oval, 0, 360, false, paint);
            if (share > 0f) {
                paint.setColor(Palette.primary);
                // A tiny cache still shows a visible arc tip.
                canvas.drawArc(oval, -90, Math.max(6f, 360f * share),
                        false, paint);
            }
        }
    }

    private long freeBytes() {
        try {
            StatFs stat = new StatFs(
                    Environment.getDataDirectory().getAbsolutePath());
            return stat.getAvailableBytes();
        } catch (RuntimeException e) {
            return 0;
        }
    }

    private View categoryRow(final Category cat) {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(16), dp(14), dp(16), dp(14));

        LinearLayout top = row();
        ImageView icon = new ImageView(this);
        icon.setImageResource(categoryIcon(cat.name));
        icon.setColorFilter(categoryTint(cat.name));
        LinearLayout.LayoutParams iconParams =
                new LinearLayout.LayoutParams(dp(24), dp(24));
        iconParams.rightMargin = dp(14);
        icon.setLayoutParams(iconParams);
        top.addView(icon);
        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        texts.setLayoutParams(new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView title = new TextView(this);
        title.setText(categoryLabel(cat.name));
        title.setTextAppearance(this, R.style.Text_Aixfy_Body);
        title.setTextColor(Palette.text);
        title.setTypeface(android.graphics.Typeface.create(
                "sans-serif-medium", android.graphics.Typeface.NORMAL));
        texts.addView(title);
        TextView desc = new TextView(this);
        desc.setText(categoryDescription(cat.name));
        desc.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        desc.setTextColor(Palette.muted);
        desc.setPadding(0, dp(2), dp(8), 0);
        texts.addView(desc);
        top.addView(texts);

        LinearLayout sizeSide = new LinearLayout(this);
        sizeSide.setOrientation(LinearLayout.VERTICAL);
        sizeSide.setGravity(Gravity.END);
        TextView size = new TextView(this);
        size.setText(formatBytes(cat.bytes));
        size.setTextAppearance(this, R.style.Text_Aixfy_Body);
        size.setTextColor(Palette.primary);
        size.setTypeface(android.graphics.Typeface.MONOSPACE);
        sizeSide.addView(size);
        TextView files = new TextView(this);
        files.setText(getString(R.string.cache_files_count, cat.files));
        files.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        files.setTextColor(Palette.muted);
        sizeSide.addView(files);
        top.addView(sizeSide);
        card.addView(top);

        if (!cat.path.isEmpty()) {
            LinearLayout pathRow = row();
            pathRow.setPadding(0, dp(8), 0, 0);
            TextView path = new TextView(this);
            path.setText(shortPath(cat.path));
            path.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            path.setTextColor(Palette.muted);
            path.setTypeface(android.graphics.Typeface.MONOSPACE);
            path.setSingleLine(true);
            path.setEllipsize(TextUtils.TruncateAt.START);
            path.setTextIsSelectable(true);
            path.setLayoutParams(new LinearLayout.LayoutParams(
                    0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
            pathRow.addView(path);
            ImageButton copy = new ImageButton(this);
            copy.setImageResource(R.drawable.ic_copy);
            copy.setBackgroundResource(
                    android.R.drawable.list_selector_background);
            copy.setColorFilter(Palette.muted);
            copy.setContentDescription(getString(R.string.cache_copy_path));
            copy.setLayoutParams(new LinearLayout.LayoutParams(dp(40), dp(40)));
            copy.setOnClickListener(v -> {
                CliBridge.copyToClipboard(this, cat.path);
                Toasts.show(this, R.string.cache_path_copied,
                        Toast.LENGTH_SHORT);
            });
            pathRow.addView(copy);
            card.addView(pathRow);
        }

        if (!cat.warning.isEmpty() && !cat.clearable) {
            // A category that cannot be cleared says why, in place.
            TextView warning = new TextView(this);
            warning.setText(cat.warning);
            warning.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            warning.setTextColor(Palette.warning);
            warning.setPadding(0, dp(8), 0, 0);
            card.addView(warning);
        }

        boolean canClear = cat.clearable && cat.bytes > 0;
        Button clear = new Button(this);
        clear.setText(R.string.cache_clear);
        clear.setAllCaps(false);
        clear.setEnabled(canClear);
        clear.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        clear.setTextColor(canClear ? Palette.primary : Palette.muted);
        clear.setBackground(rounded(Palette.elevated, 999,
                canClear ? Palette.primary : Palette.border));
        clear.setMinWidth(0);
        clear.setMinimumWidth(0);
        LinearLayout.LayoutParams clearParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, dp(38));
        clearParams.topMargin = dp(10);
        clearParams.gravity = Gravity.END;
        clear.setLayoutParams(clearParams);
        clear.setPadding(dp(20), 0, dp(20), 0);
        clear.setOnClickListener(v -> confirmClearCategory(cat));
        card.addView(clear);
        return card;
    }

    private void renderDepsSection() {
        addSectionHeader(R.string.cache_deps_title);
        depsSummary = new TextView(this);
        depsSummary.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        depsSummary.setTextColor(Palette.muted);
        depsSummary.setPadding(0, 0, 0, dp(8));
        container.addView(depsSummary);

        LinearLayout searchRow = new LinearLayout(this);
        searchRow.setOrientation(LinearLayout.HORIZONTAL);
        searchRow.setGravity(Gravity.CENTER_VERTICAL);
        searchRow.setBackground(rounded(Palette.card, 14, Palette.primary));
        searchRow.setPadding(dp(12), 0, dp(12), 0);
        ImageView searchIcon = new ImageView(this);
        searchIcon.setImageResource(R.drawable.ic_search);
        searchIcon.setColorFilter(Palette.muted);
        searchIcon.setLayoutParams(new LinearLayout.LayoutParams(dp(20), dp(20)));
        searchRow.addView(searchIcon);
        EditText search = new EditText(this);
        search.setHint(R.string.cache_deps_search_hint);
        search.setSingleLine(true);
        search.setBackgroundColor(android.graphics.Color.TRANSPARENT);
        search.setTextColor(Palette.text);
        search.setHintTextColor(Palette.muted);
        search.setText(searchQuery);
        search.setSelection(searchQuery.length());
        LinearLayout.LayoutParams searchParams = new LinearLayout.LayoutParams(
                0, dp(48), 1f);
        searchParams.leftMargin = dp(8);
        search.setLayoutParams(searchParams);
        search.addTextChangedListener(new TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) {}
            @Override
            public void afterTextChanged(Editable s) {
                searchQuery = s.toString();
                depsShown = DEP_PAGE;
                renderDepRows();
            }
        });
        searchRow.addView(search);
        container.addView(searchRow);

        depsRows = new LinearLayout(this);
        depsRows.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams rowsParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        rowsParams.topMargin = dp(8);
        depsRows.setLayoutParams(rowsParams);
        container.addView(depsRows);
        renderDepRows();

        Button prune = actionButton(R.string.cache_prune, false);
        prune.setOnClickListener(v -> startPrune());
        container.addView(prune);

        Button clearAll = actionButton(R.string.cache_clear_all_deps, true);
        clearAll.setEnabled(depsTotalBytes > 0);
        clearAll.setOnClickListener(v -> confirmClearAllDeps());
        container.addView(clearAll);
    }

    private void renderDepRows() {
        if (depsRows == null) {
            return;
        }
        depsRows.removeAllViews();
        String query = searchQuery.trim().toLowerCase(Locale.ROOT);
        List<Dep> matching = new ArrayList<>();
        for (Dep dep : deps) {
            if (query.isEmpty()
                    || dep.coordinate().toLowerCase(Locale.ROOT).contains(query)) {
                matching.add(dep);
            }
        }
        depsSummary.setText(getString(R.string.cache_deps_summary,
                deps.size(), formatBytes(depsTotalBytes)));
        if (matching.isEmpty()) {
            TextView empty = new TextView(this);
            empty.setText(deps.isEmpty()
                    ? R.string.cache_deps_empty : R.string.cache_deps_no_match);
            empty.setTextAppearance(this, R.style.Text_Aixfy_Body);
            empty.setTextColor(Palette.muted);
            empty.setPadding(0, dp(12), 0, dp(12));
            depsRows.addView(empty);
            return;
        }
        int shown = Math.min(depsShown, matching.size());
        LinearLayout group = card();
        ((LinearLayout.LayoutParams) group.getLayoutParams()).topMargin = 0;
        group.setPadding(0, dp(4), 0, dp(4));
        for (int i = 0; i < shown; i++) {
            if (i > 0) {
                group.addView(divider());
            }
            group.addView(depRow(matching.get(i)));
        }
        depsRows.addView(group);
        if (matching.size() > shown) {
            Button more = new Button(this);
            more.setText(getString(R.string.cache_deps_show_more,
                    matching.size() - shown));
            more.setAllCaps(false);
            more.setTextColor(Palette.primary);
            more.setBackground(rounded(Palette.card, 14, Palette.border));
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(48));
            params.topMargin = dp(8);
            more.setLayoutParams(params);
            more.setOnClickListener(v -> {
                depsShown += DEP_PAGE;
                renderDepRows();
            });
            depsRows.addView(more);
        }
    }

    private View depRow(final Dep dep) {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(16), dp(12), dp(8), dp(12));
        LinearLayout top = row();
        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        texts.setLayoutParams(new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView name = new TextView(this);
        name.setText(dep.group + ":" + dep.artifact);
        name.setTextAppearance(this, R.style.Text_Aixfy_Body);
        name.setTextColor(Palette.text);
        name.setTypeface(android.graphics.Typeface.MONOSPACE);
        name.setSingleLine(true);
        name.setEllipsize(TextUtils.TruncateAt.MIDDLE);
        texts.addView(name);
        TextView detail = new TextView(this);
        StringBuilder detailText = new StringBuilder(dep.version);
        for (String location : dep.locations) {
            detailText.append("  ·  ").append(locationLabel(location));
        }
        if (!dep.usedBy.isEmpty()) {
            List<String> names = new ArrayList<>();
            for (String used : dep.usedBy) {
                names.add(new File(used).getName());
            }
            detailText.append("  ·  ").append(getString(
                    R.string.cache_dep_used_by, TextUtils.join(", ", names)));
        }
        detail.setText(detailText.toString());
        detail.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        detail.setTextColor(Palette.muted);
        detail.setPadding(0, dp(2), dp(8), 0);
        texts.addView(detail);
        top.addView(texts);

        TextView size = new TextView(this);
        size.setText(formatBytes(dep.bytes));
        size.setTextAppearance(this, R.style.Text_Aixfy_Body);
        size.setTextColor(Palette.primary);
        size.setTypeface(android.graphics.Typeface.MONOSPACE);
        top.addView(size);

        ImageButton delete = new ImageButton(this);
        delete.setImageResource(R.drawable.ic_delete);
        delete.setBackgroundResource(
                android.R.drawable.list_selector_background);
        delete.setColorFilter(Palette.error);
        delete.setContentDescription(getString(R.string.cache_dep_delete));
        delete.setLayoutParams(new LinearLayout.LayoutParams(dp(44), dp(44)));
        delete.setOnClickListener(v -> confirmDeleteDep(dep));
        top.addView(delete);
        card.addView(top);
        return card;
    }

    // ------------------------------------------------------------------
    // Actions (always confirmed, then refresh + freed toast)
    // ------------------------------------------------------------------

    private void confirmClearCategory(final Category cat) {
        String body = cat.warning.isEmpty()
                ? getString(R.string.cache_files_count, cat.files)
                        + " · " + formatBytes(cat.bytes)
                : cat.warning + "\n\n" + formatBytes(cat.bytes)
                        + " · " + getString(R.string.cache_files_count, cat.files);
        Dialogs.showConfirm(this,
                getString(R.string.cache_clear_title, categoryLabel(cat.name)),
                body, getString(R.string.cache_clear_confirm), true,
                () -> runMutation(new String[]{
                        "cache", "clear", cat.name, "--format=json"},
                        json -> freedToast(json, getString(
                                R.string.cache_cleared,
                                categoryLabel(cat.name),
                                formatBytes(json.optLong("freedBytes", 0))))));
    }

    private void confirmDeleteDep(final Dep dep) {
        List<String> places = new ArrayList<>();
        for (String location : dep.locations) {
            places.add(locationLabel(location));
        }
        Dialogs.showConfirm(this,
                getString(R.string.cache_dep_delete_title, dep.artifact),
                getString(R.string.cache_dep_delete_body,
                        dep.coordinate(), formatBytes(dep.bytes),
                        TextUtils.join(" + ", places)),
                getString(R.string.editor_delete_confirm), true,
                () -> runMutation(new String[]{
                        "cache", "deps", "remove", dep.coordinate(),
                        "--format=json"},
                        json -> freedToast(json, getString(
                                R.string.cache_dep_deleted,
                                dep.artifact,
                                formatBytes(json.optLong("freedBytes", 0))))));
    }

    /** Prune: dry-run first, show the numbers, confirm, then really prune. */
    private void startPrune() {
        if (busy) {
            return;
        }
        busy = true;
        showLoading(R.string.cache_prune_checking);
        runJson(new String[]{"cache", "deps", "prune", "--dry-run",
                "--format=json"}, (json, error) -> {
            busy = false;
            hideLoading();
            if (error != null) {
                Toasts.show(this, getString(R.string.cache_failed, error),
                        Toast.LENGTH_LONG);
                return;
            }
            int files = json.optInt("removedFiles", 0);
            long bytes = json.optLong("freedBytes", 0);
            if (files == 0) {
                Toasts.show(this, R.string.cache_prune_none,
                        Toast.LENGTH_SHORT);
                return;
            }
            Dialogs.showConfirm(this, getString(R.string.cache_prune_title),
                    getString(R.string.cache_prune_body,
                            files, formatBytes(bytes)),
                    getString(R.string.cache_prune), true,
                    () -> runMutation(new String[]{
                            "cache", "deps", "prune", "--format=json"},
                            result -> freedToast(result, getString(
                                    R.string.cache_prune_done,
                                    result.optInt("removedFiles", 0),
                                    formatBytes(result.optLong(
                                            "freedBytes", 0))))));
        });
    }

    /** Delete-all-libraries: red warning, two confirmations. */
    private void confirmClearAllDeps() {
        Dialogs.showConfirm(this, getString(R.string.cache_clear_all_title),
                getString(R.string.cache_clear_all_body,
                        formatBytes(depsTotalBytes)),
                getString(R.string.cache_clear_all_confirm), true,
                () -> Dialogs.showConfirm(this,
                        getString(R.string.cache_clear_all_step2_title),
                        getString(R.string.cache_clear_all_step2_body),
                        getString(R.string.cache_clear_all_confirm), true,
                        () -> runMutation(new String[]{
                                "cache", "clear", "dependencies",
                                "--format=json"},
                                json -> freedToast(json, getString(
                                        R.string.cache_cleared,
                                        getString(R.string
                                                .cache_cat_dependencies),
                                        formatBytes(json.optLong(
                                                "freedBytes", 0)))))));
    }

    private interface MutationDone {
        void onDone(JSONObject json);
    }

    /** Runs a clearing command, toasts what it freed, refreshes the list. */
    private void runMutation(String[] args, final MutationDone done) {
        if (busy) {
            return;
        }
        busy = true;
        showLoading(R.string.cache_working);
        runJson(args, (json, error) -> {
            busy = false;
            hideLoading();
            if (error != null) {
                Toasts.show(this, getString(R.string.cache_failed, error),
                        Toast.LENGTH_LONG);
                return;
            }
            done.onDone(json);
            load();
        });
    }

    private void freedToast(JSONObject json, String message) {
        long freed = json.optLong("freedBytes", 0);
        Toasts.show(this, freed > 0 ? message
                        : getString(R.string.cache_nothing_freed),
                Toast.LENGTH_LONG);
    }

    // ------------------------------------------------------------------
    // Labels + small view helpers
    // ------------------------------------------------------------------

    private String categoryLabel(String name) {
        switch (name) {
            case "dependencies": return getString(R.string.cache_cat_dependencies);
            case "build": return getString(R.string.cache_cat_build);
            case "index": return getString(R.string.cache_cat_index);
            case "gradle": return getString(R.string.cache_cat_gradle);
            case "project": return getString(R.string.cache_cat_project);
            case "temp": return getString(R.string.cache_cat_temp);
            default: return name;
        }
    }

    private String categoryDescription(String name) {
        switch (name) {
            case "dependencies":
                return getString(R.string.cache_cat_dependencies_desc);
            case "build": return getString(R.string.cache_cat_build_desc);
            case "index": return getString(R.string.cache_cat_index_desc);
            case "gradle": return getString(R.string.cache_cat_gradle_desc);
            case "project":
                return projectDir != null
                        ? getString(R.string.cache_cat_project_desc,
                                projectDir.getName())
                        : getString(R.string.cache_cat_project_none);
            case "temp": return getString(R.string.cache_cat_temp_desc);
            default: return "";
        }
    }

    private String locationLabel(String location) {
        if ("store".equals(location)) {
            return getString(R.string.cache_dep_in_store);
        }
        if ("gradle".equals(location)) {
            return getString(R.string.cache_dep_in_gradle);
        }
        return location;
    }

    /** Last three path segments — enough to recognise, short enough to read. */
    private static String shortPath(String path) {
        String[] parts = path.split("/");
        List<String> kept = new ArrayList<>();
        for (String part : parts) {
            if (!part.isEmpty()) {
                kept.add(part);
            }
        }
        if (kept.size() <= 3) {
            return path;
        }
        return "…/" + TextUtils.join("/",
                kept.subList(kept.size() - 3, kept.size()));
    }

    static String formatBytes(long bytes) {
        if (bytes < 1024) {
            return bytes + " B";
        }
        if (bytes < 1024L * 1024) {
            return String.format(Locale.ROOT, "%.1f KB", bytes / 1024.0);
        }
        if (bytes < 1024L * 1024 * 1024) {
            return String.format(Locale.ROOT, "%.1f MB",
                    bytes / (1024.0 * 1024));
        }
        return String.format(Locale.ROOT, "%.2f GB",
                bytes / (1024.0 * 1024 * 1024));
    }

    private int dp(int value) {
        return Math.round(TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP,
                value, getResources().getDisplayMetrics()));
    }

    private GradientDrawable rounded(int color, int radiusDp, int strokeColor) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        bg.setStroke(dp(1), strokeColor);
        return bg;
    }

    private View divider() {
        View divider = new View(this);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(1));
        params.leftMargin = dp(16);
        params.rightMargin = dp(16);
        divider.setLayoutParams(params);
        divider.setBackgroundColor(Palette.border);
        return divider;
    }

    private int categoryIcon(String name) {
        switch (name) {
            case "dependencies": return R.drawable.ic_inventory;
            case "build": return R.drawable.ic_code;
            case "index": return R.drawable.ic_search;
            case "gradle": return R.drawable.ic_refresh;
            case "project": return R.drawable.ic_folder;
            default: return R.drawable.ic_delete;
        }
    }

    private int categoryTint(String name) {
        switch (name) {
            case "dependencies": return Palette.primary;
            case "build": return 0xFF64B5F6;
            case "index": return Palette.warning;
            case "gradle": return 0xFF81C784;
            case "project": return 0xFFBA68C8;
            default: return Palette.muted;
        }
    }

    private LinearLayout card() {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackground(rounded(Palette.card, 20, Palette.border));
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(12);
        card.setLayoutParams(params);
        return card;
    }

    private LinearLayout row() {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        return row;
    }

    private TextView text(int res, int style) {
        TextView view = new TextView(this);
        view.setText(res);
        view.setTextAppearance(this, style);
        return view;
    }

    private void addSectionHeader(int titleRes) {
        TextView header = text(titleRes, R.style.Text_Aixfy_SectionHeader);
        header.setTextSize(TypedValue.COMPLEX_UNIT_SP, 17);
        header.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        header.setTextColor(Palette.text);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(24);
        params.bottomMargin = dp(2);
        header.setLayoutParams(params);
        container.addView(header);
    }

    private Button actionButton(int textRes, boolean destructive) {
        Button button = new Button(this);
        button.setText(textRes);
        button.setAllCaps(false);
        button.setTextColor(getColor(destructive
                ? R.color.aixfy_error : R.color.aixfy_primary));
        button.setBackgroundResource(R.drawable.bg_button_tonal);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(52));
        params.topMargin = dp(12);
        button.setLayoutParams(params);
        return button;
    }

    private void showLoading(int textRes) {
        loadingText.setText(textRes);
        loadingView.setVisibility(View.VISIBLE);
    }

    private void hideLoading() {
        loadingView.setVisibility(View.GONE);
    }
}
