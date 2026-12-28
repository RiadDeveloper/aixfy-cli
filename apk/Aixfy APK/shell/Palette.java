package com.riaddeveloper.aixfy;

import android.content.Context;

/**
 * The one palette every programmatic screen reads. Values come
 * from colors.xml, so Light, Dark and System all follow the
 * Stitch design instead of each screen hardcoding dark colours.
 *
 * <p>Loaded in {@link AppSettings#wrapContext} before any screen
 * is built. The defaults below are the dark values, so a screen
 * built without a wrap still looks right.</p>
 */
public final class Palette {

    private Palette() {}

    public static int bg = 0xFF111317;
    public static int card = 0xFF1A1D24;
    public static int elevated = 0xFF22262F;
    public static int border = 0xFF262B36;
    public static int text = 0xFFF2F4F8;
    public static int muted = 0xFF9AA3B2;
    public static int primary = 0xFF48F5E2;
    public static int onPrimary = 0xFF003732;
    public static int primaryContainer = 0xFF0B3D36;
    public static int secondary = 0xFF5ADACE;
    public static int error = 0xFFF87171;
    public static int errorContainer = 0xFF450A0A;
    public static int success = 0xFF4ADE80;
    public static int successContainer = 0xFF0B3D24;
    public static int warning = 0xFFFBBF24;
    public static int warningContainer = 0xFF3A2A12;
    public static int info = 0xFF7DD3FC;
    public static int infoContainer = 0xFF12293D;

    /** Reads the palette for the theme this context resolves to. */
    public static void load(Context context) {
        try {
            loadColors(context);
        } catch (RuntimeException ignored) {
            // Keep the last good palette; a colour lookup must
            // never crash a theme change.
        }
    }

    private static void loadColors(Context context) {
        bg = color(context, R.color.aixfy_bg);
        card = color(context, R.color.aixfy_card);
        elevated = color(context, R.color.aixfy_elevated);
        border = color(context, R.color.aixfy_border);
        text = color(context, R.color.aixfy_text);
        muted = color(context, R.color.aixfy_muted);
        primary = color(context, R.color.aixfy_primary);
        onPrimary = color(context, R.color.aixfy_on_primary);
        // The container colour in resources is the bright teal used
        // for fills; chips and icon boxes want the deep tint.
        primaryContainer = isLight(context)
                ? color(context, R.color.aixfy_primary_container)
                : 0xFF0B3D36;
        secondary = color(context, R.color.aixfy_secondary);
        error = color(context, R.color.aixfy_red);
        errorContainer = color(context, R.color.aixfy_red_container);
        success = color(context, R.color.aixfy_green);
        successContainer = color(context, R.color.aixfy_green_container);
        warning = color(context, R.color.aixfy_amber);
        warningContainer = color(context, R.color.aixfy_amber_container);
        info = color(context, R.color.aixfy_blue);
        infoContainer = color(context, R.color.aixfy_blue_container);
    }

    /** True when this context resolves to the light palette. */
    public static boolean isLight(Context context) {
        int night = context.getResources().getConfiguration().uiMode
                & android.content.res.Configuration.UI_MODE_NIGHT_MASK;
        return night != android.content.res.Configuration.UI_MODE_NIGHT_YES;
    }

    private static int color(Context context, int res) {
        return context.getResources().getColor(res, context.getTheme());
    }
}
