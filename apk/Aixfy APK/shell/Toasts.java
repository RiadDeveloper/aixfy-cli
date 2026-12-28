package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.content.Context;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.os.Handler;
import android.os.Looper;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.FrameLayout;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

/**
 * The app's own toast, Stitch Toasts and Snackbars: a card with a
 * tinted icon box, title, message, close button and a thin
 * progress bar that runs out as it dismisses. Success, info,
 * warning and error each get their colour; a snackbar can carry
 * one action button.
 *
 * <p>Shown as an overlay on the activity, so it looks the same
 * in both themes. Outside an activity it falls back to the
 * system toast.</p>
 */
public final class Toasts {

    private Toasts() {}

    public static final int SUCCESS = 0;
    public static final int INFO = 1;
    public static final int WARNING = 2;
    public static final int ERROR = 3;

    private static View current;
    private static final Handler HANDLER = new Handler(Looper.getMainLooper());

    /** Plain message; the kind is picked from the wording. */
    public static void show(Context context, CharSequence message, int duration) {
        show(context, kindOf(message), null, message, null, null, duration);
    }

    /** Plain message from a string resource. */
    public static void show(Context context, int messageRes, int duration) {
        show(context, context.getString(messageRes), duration);
    }

    /** Typed toast with a title. */
    public static void show(Context context, int kind, String title,
                            CharSequence message, int duration) {
        show(context, kind, title, message, null, null, duration);
    }

    /** Snackbar with one action, like Undo or Retry. */
    public static void action(Context context, int kind, CharSequence message,
                              String actionLabel, Runnable onAction) {
        show(context, kind, null, message, actionLabel, onAction,
                Toast.LENGTH_LONG);
    }

    private static void show(Context context, int kind, String title,
                             CharSequence message, String actionLabel,
                             Runnable onAction, int duration) {
        if (!(context instanceof Activity)) {
            Toast.makeText(context, message, duration).show();
            return;
        }
        Activity activity = (Activity) context;
        if (activity.isFinishing() || activity.isDestroyed()) {
            return;
        }
        dismissCurrent();

        int accent = accent(kind);
        LinearLayout card = new LinearLayout(activity);
        card.setOrientation(LinearLayout.VERTICAL);
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(Palette.card);
        bg.setCornerRadius(dp(activity, 16));
        bg.setStroke(dp(activity, 1), Palette.border);
        card.setBackground(bg);
        card.setElevation(dp(activity, 6));
        card.setClipToOutline(true);

        LinearLayout row = new LinearLayout(activity);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(activity, 12), dp(activity, 12),
                dp(activity, 12), dp(activity, 12));

        ImageView icon = new ImageView(activity);
        icon.setImageResource(icon(kind));
        icon.setColorFilter(accent);
        GradientDrawable iconBg = new GradientDrawable();
        iconBg.setColor(container(kind));
        iconBg.setCornerRadius(dp(activity, 12));
        icon.setBackground(iconBg);
        icon.setPadding(dp(activity, 8), dp(activity, 8),
                dp(activity, 8), dp(activity, 8));
        row.addView(icon, new LinearLayout.LayoutParams(
                dp(activity, 36), dp(activity, 36)));

        LinearLayout texts = new LinearLayout(activity);
        texts.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams textsParams = new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        textsParams.leftMargin = dp(activity, 12);
        texts.setLayoutParams(textsParams);
        if (title != null) {
            TextView titleView = new TextView(activity);
            titleView.setText(title);
            titleView.setTextSize(15);
            titleView.setTypeface(
                    Typeface.create("sans-serif-medium", Typeface.NORMAL));
            titleView.setTextColor(Palette.text);
            texts.addView(titleView);
        }
        TextView messageView = new TextView(activity);
        messageView.setText(message);
        messageView.setTextSize(title != null ? 13 : 14);
        messageView.setTextColor(title != null ? Palette.muted : Palette.text);
        texts.addView(messageView);
        row.addView(texts);

        if (actionLabel != null) {
            TextView action = new TextView(activity);
            action.setText(actionLabel);
            action.setTextSize(14);
            action.setTypeface(
                    Typeface.create("sans-serif-medium", Typeface.NORMAL));
            action.setTextColor(Palette.primary);
            action.setPadding(dp(activity, 12), dp(activity, 8),
                    dp(activity, 4), dp(activity, 8));
            action.setClickable(true);
            action.setOnClickListener(v -> {
                dismissCurrent();
                if (onAction != null) {
                    onAction.run();
                }
            });
            row.addView(action);
        }

        ImageView close = new ImageView(activity);
        close.setImageResource(R.drawable.ic_close);
        close.setColorFilter(Palette.muted);
        close.setPadding(dp(activity, 6), dp(activity, 6),
                dp(activity, 6), dp(activity, 6));
        close.setClickable(true);
        close.setOnClickListener(v -> dismissCurrent());
        row.addView(close, new LinearLayout.LayoutParams(
                dp(activity, 32), dp(activity, 32)));
        card.addView(row);

        // Thin bar at the bottom that empties as time runs out.
        FrameLayout barTrack = new FrameLayout(activity);
        barTrack.setBackgroundColor(Palette.elevated);
        View bar = new View(activity);
        bar.setBackgroundColor(accent);
        barTrack.addView(bar, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 3)));
        card.addView(barTrack, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 3)));

        FrameLayout.LayoutParams params = new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.gravity = Gravity.BOTTOM;
        params.leftMargin = dp(activity, 16);
        params.rightMargin = dp(activity, 16);
        params.bottomMargin = dp(activity, 24);
        ViewGroup decor = (ViewGroup) activity.getWindow().getDecorView();
        decor.addView(card, params);
        current = card;

        long millis = duration == Toast.LENGTH_LONG ? 4000 : 2500;
        card.setTranslationY(dp(activity, 24));
        card.setAlpha(0f);
        card.animate().translationY(0).alpha(1f).setDuration(220).start();
        bar.setPivotX(0);
        bar.animate().scaleX(0f).setDuration(millis)
                .setInterpolator(new android.view.animation.LinearInterpolator())
                .start();
        HANDLER.postDelayed(Toasts::dismissCurrent, millis);
    }

    /** Drop any showing toast, e.g. before a theme recreate. */
    public static void dismiss() {
        dismissCurrent();
    }

    private static void dismissCurrent() {
        HANDLER.removeCallbacksAndMessages(null);
        if (current != null && current.getParent() instanceof ViewGroup) {
            View view = current;
            current = null;
            view.animate().alpha(0f).translationY(dp(view.getContext(), 16))
                    .setDuration(150)
                    .withEndAction(() -> {
                        if (view.getParent() instanceof ViewGroup) {
                            ((ViewGroup) view.getParent()).removeView(view);
                        }
                    }).start();
        } else {
            current = null;
        }
    }

    /** Kind from the wording, so plain messages still colour right. */
    private static int kindOf(CharSequence message) {
        String text = message == null ? "" : message.toString().toLowerCase();
        if (text.contains("fail") || text.contains("error")
                || text.contains("invalid") || text.contains("could not")
                || text.contains("not found") || text.contains("denied")) {
            return ERROR;
        }
        if (text.contains("copied") || text.contains("saved")
                || text.contains("done") || text.contains("complete")
                || text.contains("connected") || text.contains("deleted")
                || text.contains("cleared") || text.contains("created")
                || text.contains("success")) {
            return SUCCESS;
        }
        if (text.contains("first") || text.contains("wait")
                || text.contains("running") || text.contains("loading")
                || text.contains("unsaved")) {
            return WARNING;
        }
        return INFO;
    }

    private static int accent(int kind) {
        switch (kind) {
            case SUCCESS: return Palette.success;
            case WARNING: return Palette.warning;
            case ERROR: return Palette.error;
            default: return Palette.primary;
        }
    }

    private static int container(int kind) {
        switch (kind) {
            case SUCCESS: return Palette.successContainer;
            case WARNING: return Palette.warningContainer;
            case ERROR: return Palette.errorContainer;
            default: return Palette.primaryContainer;
        }
    }

    private static int icon(int kind) {
        switch (kind) {
            case SUCCESS: return R.drawable.ic_check_circle;
            case WARNING: return R.drawable.ic_problem;
            case ERROR: return R.drawable.ic_close;
            default: return R.drawable.ic_description;
        }
    }

    private static int dp(Context context, int value) {
        return Math.round(value
                * context.getResources().getDisplayMetrics().density);
    }
}
