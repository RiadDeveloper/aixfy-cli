package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.content.Intent;
import android.os.Bundle;
import android.util.TypedValue;
import android.view.View;
import android.view.ViewGroup;
import android.widget.AdapterView;
import android.widget.ArrayAdapter;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.SeekBar;
import android.widget.Spinner;
import android.widget.Switch;
import android.widget.TextView;
import android.widget.Toast;

import java.io.File;
import java.util.Locale;

/**
 * Settings screen: every customisation the app offers, in one
 * scrollable list. Rows are built in code (one helper per row type)
 * so adding a setting is a few lines, not a new layout file.
 *
 * <p>Sections: Appearance (theme), Editor (font size, tab size, line
 * numbers, word wrap), Auto-save (on/off, delay), Terminal (font
 * size, build output, resolver, haptics), Projects (folder, read-only),
 * About (app + bundled CLI versions).</p>
 *
 * <p>Every row writes straight to {@link AppSettings} — there is no
 * Save button and no staging. The theme row recreates this activity
 * so the new palette applies immediately; other activities pick the
 * change up on resume (MainActivity recreates when its theme changed).</p>
 */
public class SettingsActivity extends Activity {

    public static void start(Context context) {
        context.startActivity(new Intent(context, SettingsActivity.class));
    }

    private LinearLayout container;

    @Override
    protected void attachBaseContext(Context base) {
        super.attachBaseContext(AppSettings.wrapContext(base));
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(R.layout.activity_settings);
        findViewById(R.id.btn_back).setOnClickListener(v -> finish());

        container = findViewById(R.id.settings_container);
        buildRows();
    }

    private void buildRows() {
        // --- Appearance -------------------------------------------------
        addSection(R.string.settings_appearance, true);
        addSpinnerRow(R.string.settings_theme, R.string.settings_theme_summary,
                new String[]{
                        getString(R.string.theme_system),
                        getString(R.string.theme_light),
                        getString(R.string.theme_dark)},
                themeIndex(AppSettings.getTheme(this)),
                position -> {
                    String theme = position == 1 ? AppSettings.THEME_LIGHT
                            : position == 2 ? AppSettings.THEME_DARK
                            : AppSettings.THEME_SYSTEM;
                    if (!theme.equals(AppSettings.getTheme(this))) {
                        AppSettings.setTheme(this, theme);
                        recreate();
                    }
                });

        // --- Editor -----------------------------------------------------
        addSection(R.string.settings_editor, false);
        addSliderRow(R.string.settings_editor_font, 0,
                AppSettings.EDITOR_FONT_MIN_SP, AppSettings.EDITOR_FONT_MAX_SP, 1,
                Math.round(AppSettings.getEditorFontSizeSp(this)),
                value -> value + " sp",
                value -> AppSettings.setEditorFontSizeSp(this, value));
        addSliderRow(R.string.settings_tab_size, 0,
                AppSettings.TAB_SIZE_MIN, AppSettings.TAB_SIZE_MAX, 1,
                AppSettings.getTabSize(this),
                value -> value + " spaces",
                value -> AppSettings.setTabSize(this, value));
        addSwitchRow(R.string.settings_line_numbers, 0,
                AppSettings.getShowLineNumbers(this),
                checked -> AppSettings.setShowLineNumbers(this, checked));
        addSwitchRow(R.string.settings_word_wrap, 0,
                AppSettings.getWordWrap(this),
                checked -> AppSettings.setWordWrap(this, checked));

        // --- Auto-save --------------------------------------------------
        addSection(R.string.settings_autosave, false);
        addSwitchRow(R.string.settings_autosave, R.string.settings_autosave_summary,
                AppSettings.getAutoSave(this),
                checked -> AppSettings.setAutoSave(this, checked));
        addSliderRow(R.string.settings_autosave_delay, 0,
                AppSettings.AUTO_SAVE_DELAY_MIN_MS, AppSettings.AUTO_SAVE_DELAY_MAX_MS,
                AppSettings.AUTO_SAVE_DELAY_STEP_MS,
                AppSettings.getAutoSaveDelayMs(this),
                value -> String.format(Locale.US, "%.1f s", value / 1000f),
                value -> AppSettings.setAutoSaveDelayMs(this, value));

        // --- Terminal ---------------------------------------------------
        addSection(R.string.settings_terminal, false);
        addSliderRow(R.string.settings_terminal_font, 0,
                AppSettings.TERMINAL_FONT_MIN_SP, AppSettings.TERMINAL_FONT_MAX_SP, 1,
                Math.round(AppSettings.getTerminalFontSizeSp(this)),
                value -> value + " sp",
                value -> AppSettings.setTerminalFontSizeSp(this, value));
        addSpinnerRow(R.string.settings_verbosity, 0,
                new String[]{
                        getString(R.string.verbosity_quiet),
                        getString(R.string.verbosity_normal),
                        getString(R.string.verbosity_verbose)},
                verbosityIndex(AppSettings.getVerbosity(this)),
                position -> {
                    String verbosity = position == 0 ? AppSettings.VERBOSITY_QUIET
                            : position == 2 ? AppSettings.VERBOSITY_VERBOSE
                            : AppSettings.VERBOSITY_NORMAL;
                    AppSettings.setVerbosity(this, verbosity);
                });
        addSpinnerRow(R.string.settings_resolver, R.string.settings_resolver_summary,
                new String[]{
                        getString(R.string.resolver_maven),
                        getString(R.string.resolver_gradle)},
                AppSettings.RESOLVER_GRADLE.equals(AppSettings.getResolver(this)) ? 1 : 0,
                position -> AppSettings.setResolver(this,
                        position == 1 ? AppSettings.RESOLVER_GRADLE : AppSettings.RESOLVER_MAVEN));
        addSwitchRow(R.string.settings_haptics, R.string.settings_haptics_summary,
                AppSettings.getHaptics(this),
                checked -> AppSettings.setHaptics(this, checked));

        // --- Projects ---------------------------------------------------
        addSection(R.string.settings_projects, false);
        File projectsDir = AppSettings.getProjectsDir(this);
        addInfoRow(R.string.settings_projects_folder,
                projectsDir != null ? projectsDir.getAbsolutePath()
                        : getString(R.string.settings_projects_folder_unset),
                R.string.settings_projects_folder_hint);

        // --- Diagnostics ------------------------------------------------
        addSection(R.string.settings_diagnostics, false);
        addButtonRow(R.string.settings_crash_log, R.string.settings_crash_log_summary,
                R.string.settings_crash_log_view, v -> showCrashLog());

        // --- About ------------------------------------------------------
        addSection(R.string.settings_about, false);
        addInfoRow(R.string.settings_app_version, AppSettings.APP_VERSION, 0);
        addInfoRow(R.string.settings_cli_version, AppSettings.CLI_VERSION, 0);
        addNoteRow(R.string.settings_about_note);
    }

    // ------------------------------------------------------------------
    // Row builders
    // ------------------------------------------------------------------

    private int dp(int value) {
        return Math.round(TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP,
                value, getResources().getDisplayMetrics()));
    }

    private void addSection(int titleRes, boolean first) {
        if (!first) {
            View divider = new View(this);
            divider.setLayoutParams(new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT, dp(1)));
            divider.setBackgroundColor(getColor(R.color.aixfy_outline_variant));
            LinearLayout.LayoutParams params =
                    (LinearLayout.LayoutParams) divider.getLayoutParams();
            params.topMargin = dp(16);
            divider.setLayoutParams(params);
            container.addView(divider);
        }
        TextView header = new TextView(this);
        header.setText(titleRes);
        header.setTextAppearance(this, R.style.Text_Aixfy_SectionHeader);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(first ? 8 : 24);
        params.bottomMargin = dp(4);
        header.setLayoutParams(params);
        container.addView(header);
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
        title.setTextColor(getColor(R.color.aixfy_on_surface));
        texts.addView(title);
        if (subtitleRes != 0) {
            TextView subtitle = new TextView(this);
            subtitle.setText(subtitleRes);
            subtitle.setTextAppearance(this, R.style.Text_Aixfy_Caption);
            subtitle.setPadding(0, dp(2), 0, 0);
            texts.addView(subtitle);
        }
        row.addView(texts);
        return texts;
    }

    private LinearLayout newRow() {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(android.view.Gravity.CENTER_VERTICAL);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(4);
        params.bottomMargin = dp(4);
        row.setLayoutParams(params);
        row.setMinimumHeight(dp(56));
        container.addView(row);
        return row;
    }

    private interface OnToggle {
        void onToggle(boolean checked);
    }

    private void addSwitchRow(int titleRes, int subtitleRes, boolean initial, OnToggle onToggle) {
        LinearLayout row = newRow();
        addTextSide(row, titleRes, subtitleRes);
        Switch toggle = new Switch(this);
        toggle.setChecked(initial);
        toggle.setOnCheckedChangeListener((button, checked) -> onToggle.onToggle(checked));
        row.addView(toggle);
    }

    private interface OnSelected {
        void onSelected(int position);
    }

    private void addSpinnerRow(int titleRes, int subtitleRes, String[] options,
                               int selected, OnSelected onSelected) {
        LinearLayout row = newRow();
        addTextSide(row, titleRes, subtitleRes);
        Spinner spinner = new Spinner(this);
        ArrayAdapter<String> adapter = new ArrayAdapter<>(this,
                android.R.layout.simple_spinner_item, options);
        adapter.setDropDownViewResource(android.R.layout.simple_spinner_dropdown_item);
        spinner.setAdapter(adapter);
        spinner.setSelection(selected);
        spinner.setOnItemSelectedListener(new AdapterView.OnItemSelectedListener() {
            @Override
            public void onItemSelected(AdapterView<?> parent, View view, int position, long id) {
                onSelected.onSelected(position);
            }

            @Override
            public void onNothingSelected(AdapterView<?> parent) {}
        });
        row.addView(spinner);
    }

    private interface ValueLabel {
        String label(int value);
    }

    private interface OnValue {
        void onValue(int value);
    }

    private void addSliderRow(int titleRes, int subtitleRes,
                              int min, int max, int step, int value,
                              ValueLabel label, OnValue onValue) {
        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(4);
        params.bottomMargin = dp(4);
        row.setLayoutParams(params);
        container.addView(row);

        LinearLayout top = new LinearLayout(this);
        top.setOrientation(LinearLayout.HORIZONTAL);
        top.setGravity(android.view.Gravity.CENTER_VERTICAL);
        top.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        row.addView(top);
        addTextSide(top, titleRes, subtitleRes);
        TextView valueView = new TextView(this);
        valueView.setText(label.label(value));
        valueView.setTextAppearance(this, R.style.Text_Aixfy_Label);
        valueView.setTextColor(getColor(R.color.aixfy_primary));
        top.addView(valueView);

        SeekBar seek = new SeekBar(this);
        int steps = (max - min) / step;
        seek.setMax(steps);
        seek.setProgress((value - min) / step);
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
    }

    private void addButtonRow(int titleRes, int subtitleRes, int buttonRes,
                              View.OnClickListener onClick) {
        LinearLayout row = newRow();
        addTextSide(row, titleRes, subtitleRes);
        Button button = new Button(this);
        button.setText(buttonRes);
        button.setOnClickListener(onClick);
        row.addView(button);
    }

    /**
     * Crash log viewer: the recorded log in a scrollable dialog, with
     * Share (whole log as plain text, nothing uploaded) and Clear.
     * When nothing was ever recorded, a short empty state instead.
     */
    private void showCrashLog() {
        String tail = CrashLog.readTail(this, 32768);
        if (tail.isEmpty()) {
            Toast.makeText(this, R.string.settings_crash_log_empty,
                    Toast.LENGTH_SHORT).show();
            return;
        }
        TextView text = new TextView(this);
        text.setText(tail);
        text.setTypeface(android.graphics.Typeface.MONOSPACE);
        text.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        int pad = dp(16);
        text.setPadding(pad, pad, pad, pad);
        ScrollView scroll = new ScrollView(this);
        scroll.addView(text);
        new AlertDialog.Builder(this)
                .setTitle(R.string.settings_crash_log_title)
                .setView(scroll)
                .setPositiveButton(R.string.settings_crash_log_share,
                        (dialog, which) -> shareCrashLog())
                .setNeutralButton(R.string.settings_crash_log_clear,
                        (dialog, which) -> {
                            CrashLog.clear(this);
                            Toast.makeText(this, R.string.settings_crash_log_cleared,
                                    Toast.LENGTH_SHORT).show();
                        })
                .setNegativeButton(android.R.string.cancel, null)
                .show();
    }

    private void shareCrashLog() {
        Intent share = new Intent(Intent.ACTION_SEND);
        share.setType("text/plain");
        share.putExtra(Intent.EXTRA_SUBJECT, getString(R.string.settings_crash_log_title));
        share.putExtra(Intent.EXTRA_TEXT, CrashLog.readTail(this, Integer.MAX_VALUE));
        startActivity(Intent.createChooser(share,
                getString(R.string.settings_crash_log_share)));
    }

    private void addInfoRow(int titleRes, String value, int hintRes) {
        LinearLayout row = newRow();
        addTextSide(row, titleRes, hintRes);
        TextView valueView = new TextView(this);
        valueView.setText(value);
        valueView.setTextAppearance(this, R.style.Text_Aixfy_Body);
        valueView.setTextColor(getColor(R.color.aixfy_on_surface_variant));
        valueView.setSingleLine(true);
        valueView.setEllipsize(android.text.TextUtils.TruncateAt.MIDDLE);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.leftMargin = dp(16);
        valueView.setLayoutParams(params);
        row.addView(valueView);
    }

    private void addNoteRow(int textRes) {
        TextView note = new TextView(this);
        note.setText(textRes);
        note.setTextAppearance(this, R.style.Text_Aixfy_Body);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(8);
        note.setLayoutParams(params);
        container.addView(note);
    }

    // ------------------------------------------------------------------
    // Index helpers (spinner position <-> stored value)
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
