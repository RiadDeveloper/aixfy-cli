package com.riaddeveloper.aixfy;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.res.Configuration;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.content.res.ColorStateList;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.view.Gravity;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.util.TypedValue;
import android.view.View;
import android.view.ViewGroup;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.SeekBar;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.util.Locale;

/**
 * Settings screen (Stitch Settings, 2026-12-09): grouped cards —
 * Editor (Auto Save, Theme, Editor font size), Terminal, System &
 * Diagnostics (Storage permission with a Granted badge, Diagnostics
 * with the crash-log count), Projects, About. Rows are built in code
 * (one helper per row type) so the list of settings stays in one place.
 *
 * <p>Every setting that existed before is still here — nothing was
 * dropped, only restyled: theme / verbosity / resolver are now
 * chevron rows that open a picker dialog (Stitch shows a chevron,
 * not a spinner); the editor font-size slider runs 11–20 with a live
 * "14px" readout; switches are teal when on.</p>
 *
 * <p>Every row writes straight to {@link AppSettings} — there is no
 * Save button and no staging. The theme row recreates this activity
 * so the new palette applies immediately; other activities pick the
 * change up on resume (MainActivity recreates when its theme changed).</p>
 */
public class SettingsActivity extends Activity {

    private String themeAtCreate;
    private boolean nightAtCreate;

    public static void start(Context context) {
        context.startActivity(new Intent(context, SettingsActivity.class));
    }

    // Stitch palette.

    private LinearLayout container;
    /** The grouped card rows are currently being added to. */
    private LinearLayout currentCard;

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
        setContentView(R.layout.activity_settings);
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());

        container = findViewById(R.id.settings_container);
        TextView version = findViewById(R.id.txt_settings_version);
        version.setText("v" + AppSettings.APP_VERSION);
        buildRows();
    }

    private void buildRows() {
        addProfileRow();
        // --- Editor (Stitch group) --------------------------------------
        addSection(R.string.settings_group_editor);
        addSwitchRow(R.string.settings_autosave, R.string.settings_autosave_summary,
                AppSettings.getAutoSave(this),
                R.drawable.ic_save, R.color.aixfy_primary,
                checked -> AppSettings.setAutoSave(this, checked));
        addThemeRow();
        addSliderRow(R.string.settings_editor_font, 0,
                11, 20, 1,
                Math.max(11, Math.min(20, Math.round(AppSettings.getEditorFontSizeSp(this)))),
                value -> value + "px",
                value -> AppSettings.setEditorFontSizeSp(this, value),
                R.drawable.ic_format_size);
        addSliderRow(R.string.settings_tab_size, 0,
                AppSettings.TAB_SIZE_MIN, AppSettings.TAB_SIZE_MAX, 1,
                AppSettings.getTabSize(this),
                value -> value + " spaces",
                value -> AppSettings.setTabSize(this, value),
                R.drawable.ic_tune);
        addSwitchRow(R.string.settings_line_numbers, 0,
                AppSettings.getShowLineNumbers(this),
                R.drawable.ic_code, R.color.aixfy_on_surface_variant,
                checked -> AppSettings.setShowLineNumbers(this, checked));
        addSwitchRow(R.string.settings_word_wrap, 0,
                AppSettings.getWordWrap(this),
                R.drawable.ic_description, R.color.aixfy_on_surface_variant,
                checked -> AppSettings.setWordWrap(this, checked));
        addSliderRow(R.string.settings_autosave_delay, 0,
                AppSettings.AUTO_SAVE_DELAY_MIN_MS, AppSettings.AUTO_SAVE_DELAY_MAX_MS,
                AppSettings.AUTO_SAVE_DELAY_STEP_MS,
                AppSettings.getAutoSaveDelayMs(this),
                value -> String.format(Locale.US, "%.1f s", value / 1000f),
                value -> AppSettings.setAutoSaveDelayMs(this, value),
                R.drawable.ic_save);

        // --- Terminal ---------------------------------------------------
        addSection(R.string.settings_group_terminal);
        addSliderRow(R.string.settings_terminal_font, 0,
                AppSettings.TERMINAL_FONT_MIN_SP, AppSettings.TERMINAL_FONT_MAX_SP, 1,
                Math.round(AppSettings.getTerminalFontSizeSp(this)),
                value -> value + " sp",
                value -> AppSettings.setTerminalFontSizeSp(this, value),
                R.drawable.ic_format_size);
        addPickerRow(R.string.settings_verbosity, 0,
                new String[]{
                        getString(R.string.verbosity_quiet),
                        getString(R.string.verbosity_normal),
                        getString(R.string.verbosity_verbose)},
                verbosityIndex(AppSettings.getVerbosity(this)),
                R.drawable.ic_terminal,
                position -> {
                    String verbosity = position == 0 ? AppSettings.VERBOSITY_QUIET
                            : position == 2 ? AppSettings.VERBOSITY_VERBOSE
                            : AppSettings.VERBOSITY_NORMAL;
                    AppSettings.setVerbosity(this, verbosity);
                });
        addPickerRow(R.string.settings_resolver, R.string.settings_resolver_summary,
                new String[]{
                        getString(R.string.resolver_maven),
                        getString(R.string.resolver_gradle)},
                AppSettings.RESOLVER_GRADLE.equals(AppSettings.getResolver(this)) ? 1 : 0,
                R.drawable.ic_inventory,
                position -> AppSettings.setResolver(this,
                        position == 1 ? AppSettings.RESOLVER_GRADLE : AppSettings.RESOLVER_MAVEN));
        addSwitchRow(R.string.settings_haptics, R.string.settings_haptics_summary,
                AppSettings.getHaptics(this),
                R.drawable.ic_tune, R.color.aixfy_on_surface_variant,
                checked -> AppSettings.setHaptics(this, checked));

        // --- System & Diagnostics (Stitch group) ------------------------
        addSection(R.string.settings_group_system);
        addStorageRow();
        addCacheRow();
        addDiagnosticsRow();

        // --- Projects ---------------------------------------------------
        addSection(R.string.settings_group_projects);
        File projectsDir = AppSettings.getProjectsDir(this);
        addInfoRow(R.string.settings_projects_folder,
                projectsDir != null ? projectsDir.getAbsolutePath()
                        : getString(R.string.settings_projects_folder_unset),
                R.string.settings_projects_folder_hint,
                R.drawable.ic_folder_open);

        // --- About ------------------------------------------------------
        addSection(R.string.settings_group_about);
        addInfoRow(R.string.settings_app_version, AppSettings.APP_VERSION, 0,
                R.drawable.ic_description).setOnClickListener(v ->
                Dialogs.showAbout(this,
                        "v" + AppSettings.APP_VERSION + "  ·  arm64",
                        getString(R.string.settings_about_note)));
        addInfoRow(R.string.settings_cli_version, AppSettings.CLI_VERSION, 0,
                R.drawable.ic_description);
        addNoteRow(R.string.settings_about_note);
    }

    // ------------------------------------------------------------------
    // Row builders (Stitch: grouped cards, dividers, icons, chevrons)
    // ------------------------------------------------------------------

    private int dp(int value) {
        return Math.round(TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP,
                value, getResources().getDisplayMetrics()));
    }

    /**
     * Profile card at the top (Stitch Settings): the connected
     * GitHub account, or a connect prompt. Tap opens the account
     * screen, same as the home screen's GitHub row.
     */
    private void addProfileRow() {
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.HORIZONTAL);
        card.setGravity(Gravity.CENTER_VERTICAL);
        card.setBackground(rounded(Palette.card, 20, Palette.border));
        card.setPadding(dp(16), dp(16), dp(16), dp(16));
        LinearLayout.LayoutParams cardParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        cardParams.topMargin = dp(8);
        card.setLayoutParams(cardParams);

        boolean connected = GitHubAccount.isConnected(this);
        String user = GitHubAccount.user(this);
        TextView avatar = new TextView(this);
        avatar.setText(connected && user != null && !user.isEmpty()
                ? user.substring(0, 1).toUpperCase(java.util.Locale.ROOT)
                : "?");
        avatar.setTextSize(TypedValue.COMPLEX_UNIT_SP, 20);
        avatar.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        avatar.setTextColor(Palette.onPrimary);
        avatar.setGravity(Gravity.CENTER);
        GradientDrawable circle = new GradientDrawable();
        circle.setShape(GradientDrawable.OVAL);
        circle.setColor(Palette.primary);
        avatar.setBackground(circle);
        avatar.setLayoutParams(new LinearLayout.LayoutParams(dp(52), dp(52)));
        card.addView(avatar);

        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams textsParams = new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        textsParams.leftMargin = dp(14);
        texts.setLayoutParams(textsParams);
        TextView name = new TextView(this);
        name.setText(connected ? GitHubAccount.displayName(this) : "GitHub");
        name.setTextSize(TypedValue.COMPLEX_UNIT_SP, 17);
        name.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        name.setTextColor(Palette.text);
        name.setSingleLine(true);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        texts.addView(name);
        TextView sub = new TextView(this);
        sub.setText(connected ? "Connected"
                : "Not connected — tap to connect");
        sub.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        sub.setTextColor(connected ? Palette.success : Palette.muted);
        sub.setPadding(0, dp(2), 0, 0);
        texts.addView(sub);
        card.addView(texts);

        ImageView chevron = new ImageView(this);
        chevron.setImageResource(R.drawable.ic_chevron_right);
        chevron.setColorFilter(Palette.muted);
        chevron.setLayoutParams(new LinearLayout.LayoutParams(dp(20), dp(20)));
        card.addView(chevron);

        card.setOnClickListener(v -> GitActivity.startAccount(this,
                AppSettings.getProjectsDir(this)));
        container.addView(card);
    }

    private GradientDrawable rounded(int color, int radiusDp, int strokeColor) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(color);
        bg.setCornerRadius(dp(radiusDp));
        bg.setStroke(dp(1), strokeColor);
        return bg;
    }

    /** A section header + a fresh rounded card the rows go into. */
    private void addSection(int titleRes) {
        TextView header = new TextView(this);
        header.setText(titleRes);
        header.setTextAppearance(this, R.style.Text_Aixfy_SectionHeader);
        header.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        header.setTextColor(Palette.muted);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(22);
        params.bottomMargin = dp(8);
        header.setLayoutParams(params);
        container.addView(header);
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setBackground(rounded(Palette.card, 20, Palette.border));
        card.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT));
        container.addView(card);
        currentCard = card;
    }

    /** Divider above the next row in the current card, when needed. */
    private void addDividerIfNeeded() {
        if (currentCard.getChildCount() == 0) {
            return;
        }
        View divider = new View(this);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(1));
        params.leftMargin = dp(16);
        params.rightMargin = dp(16);
        divider.setLayoutParams(params);
        divider.setBackgroundColor(Palette.border);
        currentCard.addView(divider);
    }

    /** A row inside the current card, with a divider above it when needed. */
    private LinearLayout newRow() {
        addDividerIfNeeded();
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(android.view.Gravity.CENTER_VERTICAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.setPadding(dp(16), dp(8), dp(16), dp(8));
        row.setMinimumHeight(dp(56));
        currentCard.addView(row);
        return row;
    }

    /**
     * Width cap for a value sitting on the right of a row, as a share
     * of the screen width. Without a cap a long value (a folder path,
     * "Dark (VS Code)") is measured at its full intrinsic width first
     * and the weighted label side gets whatever is left — on a phone
     * that squeezed "Projects folder" into a narrow column of broken
     * lines. Capping the value (it ellipsizes instead) always leaves
     * the label a readable width, at any phone width.
     */
    private int trailingValueMaxWidth(float screenShare, int minDp, int maxDp) {
        float density = getResources().getDisplayMetrics().density;
        int screenWidthDp = Math.round(
                getResources().getDisplayMetrics().widthPixels / density);
        int shareDp = Math.round(screenWidthDp * screenShare);
        return dp(Math.max(minDp, Math.min(maxDp, shareDp)));
    }

    /** Right-side value text: one line, ellipsized, never squeezing the label. */
    private void styleTrailingValue(TextView valueView, float screenShare,
                                    int minDp, int maxDp) {
        valueView.setSingleLine(true);
        valueView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        valueView.setGravity(android.view.Gravity.END);
        valueView.setMaxWidth(trailingValueMaxWidth(screenShare, minDp, maxDp));
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.leftMargin = dp(12);
        valueView.setLayoutParams(params);
    }

    /** Leading icon for a row (20dp, tinted). */
    private void addIcon(LinearLayout row, int iconRes, int tintRes) {
        if (iconRes == 0) {
            return;
        }
        ImageView icon = new ImageView(this);
        icon.setImageResource(iconRes);
        icon.setColorFilter(getColor(tintRes));
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(dp(20), dp(20));
        params.rightMargin = dp(12);
        icon.setLayoutParams(params);
        row.addView(icon);
    }

    /** Text side of a row: title + optional subtitle, stacked. */
    private LinearLayout addTextSide(LinearLayout row, int titleRes, int subtitleRes) {
        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        texts.setLayoutParams(new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView title = new TextView(this);
        title.setText(titleRes);
        title.setTextAppearance(this, R.style.Text_Aixfy_Body);
        title.setTextColor(Palette.text);
        // Wrap at word boundaries over as many lines as the width
        // allows — never one broken fragment per line.
        title.setBreakStrategy(android.text.Layout.BREAK_STRATEGY_SIMPLE);
        texts.addView(title);
        if (subtitleRes != 0) {
            TextView subtitle = new TextView(this);
            subtitle.setText(subtitleRes);
            subtitle.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            subtitle.setTextColor(Palette.muted);
            subtitle.setBreakStrategy(android.text.Layout.BREAK_STRATEGY_SIMPLE);
            subtitle.setPadding(0, dp(2), 0, 0);
            texts.addView(subtitle);
        }
        row.addView(texts);
        return texts;
    }

    private ImageView addChevron(LinearLayout row) {
        ImageView chevron = new ImageView(this);
        chevron.setImageResource(R.drawable.ic_chevron_right);
        chevron.setColorFilter(Palette.muted);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(dp(20), dp(20));
        params.leftMargin = dp(8);
        chevron.setLayoutParams(params);
        row.addView(chevron);
        return chevron;
    }

    private interface OnToggle {
        void onToggle(boolean checked);
    }

    private void addSwitchRow(int titleRes, int subtitleRes, boolean initial,
                              int iconRes, int iconTintRes, OnToggle onToggle) {
        LinearLayout row = newRow();
        addIcon(row, iconRes, iconTintRes);
        addTextSide(row, titleRes, subtitleRes);
        Switch toggle = new Switch(this);
        LinearLayout.LayoutParams toggleParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        toggleParams.leftMargin = dp(12);
        toggle.setLayoutParams(toggleParams);
        toggle.setChecked(initial);
        toggle.setTrackTintList(new ColorStateList(
                new int[][]{{android.R.attr.state_checked}, {}},
                new int[]{Palette.primary, Palette.border}));
        toggle.setThumbTintList(new ColorStateList(
                new int[][]{{android.R.attr.state_checked}, {}},
                new int[]{Palette.primaryContainer, Palette.muted}));
        toggle.setOnCheckedChangeListener((button, checked) -> onToggle.onToggle(checked));
        row.addView(toggle);
    }

    private interface OnSelected {
        void onSelected(int position);
    }

    /** Chevron row that opens a picker dialog; the current value shows on the right. */
    private void addPickerRow(int titleRes, int subtitleRes, final String[] options,
                              int selected, int iconRes, final OnSelected onSelected) {
        LinearLayout row = newRow();
        addIcon(row, iconRes, R.color.aixfy_on_surface_variant);
        addTextSide(row, titleRes, subtitleRes);
        final TextView valueView = new TextView(this);
        valueView.setText(options[selected]);
        valueView.setTextAppearance(this, R.style.Text_Aixfy_Body);
        valueView.setTextColor(Palette.muted);
        styleTrailingValue(valueView, 0.38f, 88, 150);
        row.addView(valueView);
        addChevron(row);
        row.setOnClickListener(v -> Dialogs.showList(SettingsActivity.this,
                getString(titleRes), java.util.Arrays.asList(options),
                which -> {
                    valueView.setText(options[which]);
                    onSelected.onSelected(which);
                }));
    }

    /** Theme row (Stitch: "Dark (VS Code)" + chevron). */
    private void addThemeRow() {
        addPickerRow(R.string.settings_theme, 0,
                new String[]{
                        getString(R.string.theme_system),
                        getString(R.string.settings_theme_light),
                        getString(R.string.settings_theme_dark_vscode)},
                themeIndex(AppSettings.getTheme(this)),
                R.drawable.ic_dark_mode,
                position -> {
                    String theme = position == 1 ? AppSettings.THEME_LIGHT
                            : position == 2 ? AppSettings.THEME_DARK
                            : AppSettings.THEME_SYSTEM;
                    if (!theme.equals(AppSettings.getTheme(this))) {
                        AppSettings.setTheme(this, theme);
                        AppSettings.safeRecreate(this);
                    }
                });
    }

    /** Storage permission row with a Granted / Not granted badge. */
    private void addStorageRow() {
        LinearLayout row = newRow();
        addIcon(row, R.drawable.ic_folder_open, R.color.aixfy_on_surface_variant);
        addTextSide(row, R.string.settings_storage_title,
                R.string.settings_storage_summary);
        boolean granted = hasStorageAccess();
        TextView badge = new TextView(this);
        badge.setText(granted ? R.string.settings_storage_granted
                : R.string.settings_storage_not_granted);
        badge.setBackground(rounded(Palette.elevated, 999, Palette.border));
        badge.setTextColor(getColor(granted
                ? R.color.aixfy_success : R.color.aixfy_error));
        badge.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        badge.setTypeface(android.graphics.Typeface.MONOSPACE);
        badge.setPadding(dp(8), dp(4), dp(8), dp(4));
        styleTrailingValue(badge, 0.34f, 80, 132);
        row.addView(badge);
    }

    /** Cache & storage row: opens the cache screen (CacheActivity). */
    private void addCacheRow() {
        LinearLayout row = newRow();
        addIcon(row, R.drawable.ic_inventory, R.color.aixfy_on_surface_variant);
        addTextSide(row, R.string.settings_cache_title,
                R.string.settings_cache_summary);
        addChevron(row);
        row.setOnClickListener(v -> CacheActivity.start(this));
    }

    private boolean hasStorageAccess() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            return Environment.isExternalStorageManager();
        }
        return checkSelfPermission(Manifest.permission.WRITE_EXTERNAL_STORAGE)
                == PackageManager.PERMISSION_GRANTED;
    }

    /** Diagnostics row: crash-log count + chevron, opens the log viewer. */
    private void addDiagnosticsRow() {
        LinearLayout row = newRow();
        addIcon(row, R.drawable.ic_bug_report, R.color.aixfy_on_surface_variant);
        int events = CrashLog.countEvents(this);
        LinearLayout texts = new LinearLayout(this);
        texts.setOrientation(LinearLayout.VERTICAL);
        texts.setLayoutParams(new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        TextView title = new TextView(this);
        title.setText(R.string.settings_diagnostics_title);
        title.setTextAppearance(this, R.style.Text_Aixfy_Body);
        title.setTextColor(Palette.text);
        texts.addView(title);
        TextView subtitle = new TextView(this);
        subtitle.setText(getString(R.string.settings_diagnostics_summary, events));
        subtitle.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            subtitle.setTextColor(Palette.muted);
        subtitle.setPadding(0, dp(2), 0, 0);
        texts.addView(subtitle);
        row.addView(texts);
        addChevron(row);
        row.setOnClickListener(v -> showCrashLog());
    }

    private interface ValueLabel {
        String label(int value);
    }

    private interface OnValue {
        void onValue(int value);
    }

    private void addSliderRow(int titleRes, int subtitleRes,
                              int min, int max, int step, int value,
                              ValueLabel label, OnValue onValue, int iconRes) {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.VERTICAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.setPadding(dp(16), dp(12), dp(16), dp(12));
        addDividerIfNeeded();
        currentCard.addView(row);

        LinearLayout top = new LinearLayout(this);
        top.setOrientation(LinearLayout.HORIZONTAL);
        top.setGravity(android.view.Gravity.CENTER_VERTICAL);
        top.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.addView(top);
        addIcon(top, iconRes, R.color.aixfy_on_surface_variant);
        addTextSide(top, titleRes, subtitleRes);
        final TextView valueView = new TextView(this);
        valueView.setText(label.label(value));
        valueView.setTextAppearance(this, R.style.Text_Aixfy_Label);
        valueView.setTypeface(android.graphics.Typeface.MONOSPACE);
        valueView.setTextColor(Palette.primary);
        valueView.setBackground(rounded(Palette.elevated, 999, Palette.border));
        valueView.setPadding(dp(8), dp(4), dp(8), dp(4));
        styleTrailingValue(valueView, 0.30f, 64, 110);
        top.addView(valueView);

        SeekBar seek = new SeekBar(this);
        int steps = (max - min) / step;
        seek.setMax(steps);
        seek.setProgress((value - min) / step);
        seek.setProgressTintList(ColorStateList.valueOf(Palette.primary));
        seek.setProgressBackgroundTintList(ColorStateList.valueOf(Palette.border));
        seek.setThumbTintList(ColorStateList.valueOf(Palette.primary));
        seek.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        seek.setOnSeekBarChangeListener(new SeekBar.OnSeekBarChangeListener() {
            @Override
            public void onProgressChanged(SeekBar seekBar, int progress, boolean fromUser) {
                if (!fromUser) {
                    return;
                }
                int newValue = min + progress * step;
                valueView.setText(label.label(newValue));
                onValue.onValue(newValue);
            }

            @Override public void onStartTrackingTouch(SeekBar seekBar) {}
            @Override public void onStopTrackingTouch(SeekBar seekBar) {}
        });
        row.addView(seek);

        // Min / max labels under the slider (Stitch shows 11 … 20).
        LinearLayout minMax = new LinearLayout(this);
        minMax.setOrientation(LinearLayout.HORIZONTAL);
        minMax.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        TextView minView = new TextView(this);
        minView.setLayoutParams(new LinearLayout.LayoutParams(0,
                ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        minView.setText(String.valueOf(min));
        minView.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        minView.setTextColor(Palette.muted);
        minMax.addView(minView);
        TextView maxView = new TextView(this);
        maxView.setText(String.valueOf(max));
        maxView.setTextAppearance(this, R.style.Text_Aixfy_Caption);
        maxView.setTextColor(Palette.muted);
        minMax.addView(maxView);
        row.addView(minMax);
    }

    /**
     * Crash log viewer: the recorded log in a scrollable dialog, with
     * Share (whole log as plain text, nothing uploaded) and Clear.
     * When nothing was ever recorded, a short empty state instead.
     */
    private void showCrashLog() {
        String tail = CrashLog.readTail(this, 32768);
        if (tail.isEmpty()) {
            Toasts.show(this, R.string.settings_crash_log_empty,
                    Toast.LENGTH_SHORT);
            return;
        }
        TextView text = new TextView(this);
        text.setText(tail);
        text.setTypeface(android.graphics.Typeface.MONOSPACE);
        text.setTextColor(Palette.text);
        text.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        int pad = dp(16);
        text.setPadding(pad, pad, pad, pad);
        ScrollView scroll = new ScrollView(this);
        scroll.addView(text);
        AlertDialog crashDialog = new AlertDialog.Builder(this)
                .setTitle(R.string.settings_crash_log_title)
                .setView(scroll)
                .setPositiveButton(R.string.settings_crash_log_share,
                        (dialog, which) -> shareCrashLog())
                .setNeutralButton(R.string.settings_crash_log_clear,
                        (dialog, which) -> {
                            CrashLog.clear(this);
                            Toasts.show(this, R.string.settings_crash_log_cleared,
                                    Toast.LENGTH_SHORT);
                            AppSettings.safeRecreate(SettingsActivity.this);
                        })
                .setNegativeButton(android.R.string.cancel, null)
                .show();
        styleDialogWindow(crashDialog);
    }

    /** Dark rounded window behind the list / log dialogs. */
    private void styleDialogWindow(AlertDialog dialog) {
        if (dialog.getWindow() != null) {
            dialog.getWindow().setBackgroundDrawable(
                    rounded(Palette.card, 20, Palette.border));
        }
    }

    private void shareCrashLog() {
        Intent share = new Intent(Intent.ACTION_SEND);
        share.setType("text/plain");
        share.putExtra(Intent.EXTRA_SUBJECT, getString(R.string.settings_crash_log_title));
        share.putExtra(Intent.EXTRA_TEXT, CrashLog.readTail(this, Integer.MAX_VALUE));
        startActivity(Intent.createChooser(share,
                getString(R.string.settings_crash_log_share)));
    }

    /**
     * Read-only info row (projects folder, versions). The value goes
     * UNDER the label at the full row width, not on the right: a long
     * value like /storage/emulated/0/Download/Aixfy measured at its
     * intrinsic width on the right left the label only a sliver, so
     * "Projects folder" broke into narrow fragments. Below the label
     * the value wraps over up to two lines (then ellipsizes) and the
     * label always keeps the whole width.
     */
    private LinearLayout addInfoRow(int titleRes, String value, int hintRes, int iconRes) {
        addDividerIfNeeded();
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.VERTICAL);
        row.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.setPadding(dp(16), dp(12), dp(16), dp(12));
        row.setMinimumHeight(dp(56));
        currentCard.addView(row);

        LinearLayout top = new LinearLayout(this);
        top.setOrientation(LinearLayout.HORIZONTAL);
        top.setGravity(android.view.Gravity.CENTER_VERTICAL);
        top.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.addView(top);
        addIcon(top, iconRes, R.color.aixfy_on_surface_variant);
        addTextSide(top, titleRes, 0);

        // Indented to line up with the label text (icon 20dp + 12dp gap).
        int indent = iconRes != 0 ? dp(32) : 0;
        TextView valueView = new TextView(this);
        valueView.setText(value);
        valueView.setTextAppearance(this, R.style.Text_Aixfy_Body);
        valueView.setTextColor(Palette.muted);
        valueView.setBreakStrategy(android.text.Layout.BREAK_STRATEGY_SIMPLE);
        valueView.setMaxLines(2);
        valueView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        valueView.setTextIsSelectable(true);
        LinearLayout.LayoutParams valueParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        valueParams.leftMargin = indent;
        valueParams.topMargin = dp(4);
        valueView.setLayoutParams(valueParams);
        row.addView(valueView);

        if (hintRes != 0) {
            TextView hint = new TextView(this);
            hint.setText(hintRes);
            hint.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            hint.setTextColor(Palette.muted);
            hint.setBreakStrategy(android.text.Layout.BREAK_STRATEGY_SIMPLE);
            LinearLayout.LayoutParams hintParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
            hintParams.leftMargin = indent;
            hintParams.topMargin = dp(2);
            hint.setLayoutParams(hintParams);
            row.addView(hint);
        }
            return row;
    }

    private void addNoteRow(int textRes) {
        TextView note = new TextView(this);
        note.setText(textRes);
        note.setTextAppearance(this, R.style.Text_Aixfy_Body);
        note.setTextColor(Palette.muted);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(8);
        note.setLayoutParams(params);
        container.addView(note);
    }

    // ------------------------------------------------------------------
    // Index helpers (picker position <-> stored value)
    // ------------------------------------------------------------------

    private static int themeIndex(String theme) {
        if (AppSettings.THEME_LIGHT.equals(theme)) {
            return 1;
        }
        if (AppSettings.THEME_DARK.equals(theme)) {
            return 2;
        }
        return 0;
    }

    private static int verbosityIndex(String verbosity) {
        if (AppSettings.VERBOSITY_QUIET.equals(verbosity)) {
            return 0;
        }
        if (AppSettings.VERBOSITY_VERBOSE.equals(verbosity)) {
            return 2;
        }
        return 1;
    }
}
