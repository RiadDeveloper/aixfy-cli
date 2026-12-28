package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.content.SharedPreferences;
import android.content.res.Configuration;

import java.io.File;

/**
 * All in-app settings, backed by one SharedPreferences file
 * ({@code aixfy_prefs} — the same file MainActivity already uses for
 * the projects folder, so nothing new is created on disk).
 *
 * <p>Defaults (what a fresh install sees): theme is Dark (the Stitch
 * palette is the dark theme; Light/System stay available in Settings),
 * editor 14sp, terminal 13sp, tab size 4, auto-save ON with a 1s idle
 * delay, line numbers shown, word wrap off, haptics on, normal build
 * output, Maven resolver.</p>
 *
 * <p>How each setting is applied — the reads live where the setting
 * takes effect, not in a dead list:</p>
 * <ul>
 *   <li>Theme: every activity overrides {@code attachBaseContext} and
 *       passes its base through {@link #wrapContext(Context)} <em>before</em>
 *       {@code super.attachBaseContext}. That swaps the night-mode bit
 *       of the configuration, so the {@code values-night} palette is
 *       picked up exactly as if the system were in dark mode — no
 *       duplicated theme, no AppCompat. Activities already doing this:
 *       MainActivity, SettingsActivity. EditorActivity and
 *       TerminalActivity must add the same one-line override when
 *       their workers touch them (one line each, copy MainActivity).</li>
 *   <li>Editor font size / tab size / line numbers / word wrap /
 *       auto-save: read by the editor worker in EditorActivity via the
 *       getters below, and by {@link AutosaveHelper}.</li>
 *   <li>Terminal font size / verbosity / resolver / haptics: read by
 *       the terminal worker in TerminalActivity / TerminalView.</li>
 * </ul>
 *
 * <p>Changing the theme needs an activity restart: SettingsActivity
 * recreates itself on change, and MainActivity recreates in
 * {@code onResume} when the stored theme no longer matches the one it
 * started with.</p>
 */
public final class AppSettings {

    private AppSettings() {}

    /** Same file MainActivity already uses (see MainActivity.PREFS_NAME). */
    static final String PREFS_NAME = "aixfy_prefs";

    /** App version — keep in sync with {@code packaging/version.txt}. */
    public static final String APP_VERSION = "1.0.0";
    /** Bundled CLI version (frozen at 1.0.0, same as the app). */
    public static final String CLI_VERSION = "1.0.0";

    // --- keys -----------------------------------------------------------
    public static final String KEY_THEME = "theme";
    public static final String KEY_EDITOR_FONT_SIZE = "editor_font_size_sp";
    public static final String KEY_TERMINAL_FONT_SIZE = "terminal_font_size_sp";
    public static final String KEY_TAB_SIZE = "tab_size";
    public static final String KEY_AUTO_SAVE = "auto_save";
    public static final String KEY_AUTO_SAVE_DELAY_MS = "auto_save_delay_ms";
    public static final String KEY_SHOW_LINE_NUMBERS = "show_line_numbers";
    public static final String KEY_WORD_WRAP = "word_wrap";
    public static final String KEY_HAPTICS = "haptics";
    public static final String KEY_VERBOSITY = "build_verbosity";
    public static final String KEY_RESOLVER = "default_resolver";

    // --- values ---------------------------------------------------------
    public static final String THEME_SYSTEM = "system";
    public static final String THEME_LIGHT = "light";
    public static final String THEME_DARK = "dark";

    public static final String VERBOSITY_QUIET = "quiet";
    public static final String VERBOSITY_NORMAL = "normal";
    public static final String VERBOSITY_VERBOSE = "verbose";

    public static final String RESOLVER_MAVEN = "maven";
    public static final String RESOLVER_GRADLE = "gradle";

    // --- defaults -------------------------------------------------------
    public static final String DEFAULT_THEME = THEME_DARK;
    public static final float DEFAULT_EDITOR_FONT_SIZE_SP = 14f;
    public static final float DEFAULT_TERMINAL_FONT_SIZE_SP = 13f;
    public static final int DEFAULT_TAB_SIZE = 4;
    public static final boolean DEFAULT_AUTO_SAVE = true;
    public static final int DEFAULT_AUTO_SAVE_DELAY_MS = 1000;
    public static final boolean DEFAULT_SHOW_LINE_NUMBERS = true;
    public static final boolean DEFAULT_WORD_WRAP = true;
    public static final boolean DEFAULT_HAPTICS = true;
    public static final String DEFAULT_VERBOSITY = VERBOSITY_NORMAL;
    /** Maven: Gradle falls back to Maven on Android anyway (see DESIGN.md). */
    public static final String DEFAULT_RESOLVER = RESOLVER_MAVEN;

    // --- ranges (shared with the Settings sliders) ----------------------
    public static final int EDITOR_FONT_MIN_SP = 10;
    public static final int EDITOR_FONT_MAX_SP = 24;
    public static final int TERMINAL_FONT_MIN_SP = 10;
    public static final int TERMINAL_FONT_MAX_SP = 20;
    public static final int TAB_SIZE_MIN = 2;
    public static final int TAB_SIZE_MAX = 8;
    public static final int AUTO_SAVE_DELAY_MIN_MS = 500;
    public static final int AUTO_SAVE_DELAY_MAX_MS = 3000;
    public static final int AUTO_SAVE_DELAY_STEP_MS = 250;

    private static SharedPreferences prefs(Context context) {
        return context.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
    }

    // --- theme ----------------------------------------------------------

    public static String getTheme(Context context) {
        try {
            String theme = prefs(context).getString(KEY_THEME, DEFAULT_THEME);
            if (THEME_SYSTEM.equals(theme) || THEME_LIGHT.equals(theme)
                    || THEME_DARK.equals(theme)) {
                return theme;
            }
        } catch (ClassCastException ignored) {
            // A damaged preference must not crash every launch.
        }
        return DEFAULT_THEME;
    }

    public static void setTheme(Context context, String theme) {
        prefs(context).edit().putString(KEY_THEME, theme).apply();
    }

    /**
     * Applies the stored theme choice to a base context. Call from
     * {@code attachBaseContext} in every activity, before
     * {@code super.attachBaseContext}:
     * <pre>
     *   protected void attachBaseContext(Context base) {
     *       super.attachBaseContext(AppSettings.wrapContext(base));
     *   }
     * </pre>
     * "system" leaves the configuration alone (values-night follows
     * the OS); "light"/"dark" force the night-mode bit off/on.
     */
    public static Context wrapContext(Context base) {
        String theme = getTheme(base);
        if (THEME_SYSTEM.equals(theme)) {
            Palette.load(base);
            return base;
        }
        Configuration config = new Configuration(
                base.getResources().getConfiguration());
        int nightBit = THEME_DARK.equals(theme)
                ? Configuration.UI_MODE_NIGHT_YES
                : Configuration.UI_MODE_NIGHT_NO;
        config.uiMode = (config.uiMode & ~Configuration.UI_MODE_NIGHT_MASK) | nightBit;
        Context wrapped = base.createConfigurationContext(config);
        Palette.load(wrapped);
        return wrapped;
    }

    // --- editor ---------------------------------------------------------

    public static float getEditorFontSizeSp(Context context) {
        return prefs(context).getFloat(KEY_EDITOR_FONT_SIZE, DEFAULT_EDITOR_FONT_SIZE_SP);
    }

    public static void setEditorFontSizeSp(Context context, float sizeSp) {
        prefs(context).edit().putFloat(KEY_EDITOR_FONT_SIZE, sizeSp).apply();
    }

    public static int getTabSize(Context context) {
        return prefs(context).getInt(KEY_TAB_SIZE, DEFAULT_TAB_SIZE);
    }

    public static void setTabSize(Context context, int size) {
        prefs(context).edit().putInt(KEY_TAB_SIZE, size).apply();
    }

    public static boolean getShowLineNumbers(Context context) {
        return prefs(context).getBoolean(KEY_SHOW_LINE_NUMBERS, DEFAULT_SHOW_LINE_NUMBERS);
    }

    public static void setShowLineNumbers(Context context, boolean show) {
        prefs(context).edit().putBoolean(KEY_SHOW_LINE_NUMBERS, show).apply();
    }

    public static boolean getWordWrap(Context context) {
        return prefs(context).getBoolean(KEY_WORD_WRAP, DEFAULT_WORD_WRAP);
    }

    public static void setWordWrap(Context context, boolean wrap) {
        prefs(context).edit().putBoolean(KEY_WORD_WRAP, wrap).apply();
    }

    // --- auto-save ------------------------------------------------------

    public static boolean getAutoSave(Context context) {
        return prefs(context).getBoolean(KEY_AUTO_SAVE, DEFAULT_AUTO_SAVE);
    }

    public static void setAutoSave(Context context, boolean enabled) {
        prefs(context).edit().putBoolean(KEY_AUTO_SAVE, enabled).apply();
    }

    public static int getAutoSaveDelayMs(Context context) {
        return prefs(context).getInt(KEY_AUTO_SAVE_DELAY_MS, DEFAULT_AUTO_SAVE_DELAY_MS);
    }

    public static void setAutoSaveDelayMs(Context context, int delayMs) {
        prefs(context).edit().putInt(KEY_AUTO_SAVE_DELAY_MS, delayMs).apply();
    }

    // --- terminal -------------------------------------------------------

    public static float getTerminalFontSizeSp(Context context) {
        return prefs(context).getFloat(KEY_TERMINAL_FONT_SIZE, DEFAULT_TERMINAL_FONT_SIZE_SP);
    }

    public static void setTerminalFontSizeSp(Context context, float sizeSp) {
        prefs(context).edit().putFloat(KEY_TERMINAL_FONT_SIZE, sizeSp).apply();
    }

    public static String getVerbosity(Context context) {
        return prefs(context).getString(KEY_VERBOSITY, DEFAULT_VERBOSITY);
    }

    public static void setVerbosity(Context context, String verbosity) {
        prefs(context).edit().putString(KEY_VERBOSITY, verbosity).apply();
    }

    public static String getResolver(Context context) {
        return prefs(context).getString(KEY_RESOLVER, DEFAULT_RESOLVER);
    }

    public static void setResolver(Context context, String resolver) {
        prefs(context).edit().putString(KEY_RESOLVER, resolver).apply();
    }

    public static boolean getHaptics(Context context) {
        return prefs(context).getBoolean(KEY_HAPTICS, DEFAULT_HAPTICS);
    }

    public static void setHaptics(Context context, boolean enabled) {
        prefs(context).edit().putBoolean(KEY_HAPTICS, enabled).apply();
    }

    // --- projects folder (owned by MainActivity, shown read-only) ------

    /** The projects folder MainActivity stores, or null if not picked yet. */
    public static File getProjectsDir(Context context) {
        String saved = prefs(context).getString(MainActivity.KEY_PROJECTS_DIR, null);
        return saved != null ? new File(saved) : null;
    }

    /** True when this context resolves to the dark palette. */
    public static boolean isNight(Context context) {
        return isNight(context.getResources().getConfiguration());
    }

    private static boolean isNight(Configuration config) {
        return (config.uiMode & Configuration.UI_MODE_NIGHT_MASK)
                == Configuration.UI_MODE_NIGHT_YES;
    }

    /**
     * Recreates the activity when the stored theme changed since it was
     * created. Call from {@code onResume}; returns true when a recreate
     * is on its way, so the caller stops touching the old screen.
     */
    public static boolean recreateIfThemeChanged(Activity activity,
                                                 String themeAtCreate) {
        if (themeAtCreate == null
                || getTheme(activity).equals(themeAtCreate)) {
            return false;
        }
        safeRecreate(activity);
        return true;
    }

    /**
     * The system dark/light setting flipped while the app was running.
     * uiMode is declared in configChanges, so Android reports it here
     * instead of destroying every screen at once (the editor and
     * terminal died that way). When the night bit the screen was built
     * with no longer matches, recreate once so wrapContext reapplies
     * the stored choice and every colour is re-read.
     */
    public static void onUiModeChanged(Activity activity,
                                       boolean nightAtCreate,
                                       Configuration newConfig) {
        if (isNight(newConfig) != nightAtCreate) {
            safeRecreate(activity);
        }
    }

    /**
     * Recreate on the next frame, never inside onResume or a dialog
     * click, and never on a screen that is already going away.
     * A theme change must not be able to crash the app.
     */
    public static void safeRecreate(Activity activity) {
        if (activity.isFinishing() || activity.isDestroyed()) {
            return;
        }
        activity.getWindow().getDecorView().post(() -> {
            if (activity.isFinishing() || activity.isDestroyed()) {
                return;
            }
            Toasts.dismiss();
            try {
                activity.recreate();
            } catch (RuntimeException e) {
                CrashLog.log(activity, e);
            }
        });
    }
}
