package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.Dialog;
import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.ColorDrawable;
import android.graphics.drawable.GradientDrawable;
import android.view.Gravity;
import android.view.LayoutInflater;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputMethodManager;
import android.widget.Button;
import android.widget.EditText;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.util.List;

/**
 * Shared dialogs, one look everywhere (Stitch Dialogs): a rounded
 * dark card, icon + title, pill buttons on the right — teal for the
 * main action, red for delete, plain dark for cancel.
 *
 * <p>The text-input dialog opens the keyboard itself and stays open
 * while the input is invalid, with the error on the field. Rename /
 * new-file prompts get their own button word from the title name.</p>
 */
public final class Dialogs {

    private Dialogs() {}

    // Stitch palette.
    private static final int CARD = 0xFF1A1D24;
    private static final int BORDER = 0xFF2A2F3A;
    private static final int TEAL = 0xFF48F5E2;
    private static final int ON_TEAL = 0xFF003732;
    private static final int TEXT = 0xFFF2F4F8;
    private static final int MUTED = 0xFF9AA3B2;
    private static final int RED = 0xFFC62828;
    private static final int AMBER = 0xFFFFB74D;

    /** Returns an error message for the text, or null when it is valid. */
    public interface Validator {
        String validate(String text);
    }

    /** Called only after the input passed validation. */
    public interface OnConfirmed {
        void onConfirmed(String text);
    }

    /** Single-field input dialog (rename, new file, branch name…). */
    public static void showTextInput(Activity activity, int titleRes, int hintRes,
                                     String initialText, Validator validator,
                                     OnConfirmed onConfirmed) {
        View view = LayoutInflater.from(activity)
                .inflate(R.layout.dialog_text_input, null);
        EditText input = view.findViewById(R.id.input_text);
        // Teal-bordered field, like the rename box in the design.
        GradientDrawable fieldBg = new GradientDrawable();
        fieldBg.setColor(0xFF22262F);
        fieldBg.setCornerRadius(dp(activity, 14));
        fieldBg.setStroke(dp(activity, 1), TEAL);
        input.setBackground(fieldBg);
        input.setHint(hintRes);
        if (initialText != null) {
            input.setText(initialText);
            input.setSelection(initialText.length());
        }

        String titleName = activity.getResources().getResourceEntryName(titleRes);
        int icon = titleName.contains("rename") ? R.drawable.ic_code
                : titleName.contains("folder") ? R.drawable.ic_folder
                : R.drawable.ic_description;
        String confirmLabel = titleName.contains("rename") ? "Rename"
                : titleName.contains("new") || titleName.contains("create")
                        || titleName.contains("add") ? "Create"
                : activity.getString(android.R.string.ok);

        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, icon, TEAL, activity.getString(titleRes)));
        LinearLayout.LayoutParams inputParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        inputParams.topMargin = dp(activity, 16);
        view.setLayoutParams(inputParams);
        card.addView(view);

        Runnable confirm = () -> {
            String text = input.getText().toString().trim();
            String error = validator != null ? validator.validate(text) : null;
            if (error != null) {
                input.setError(error);
                return;
            }
            dialog.dismiss();
            onConfirmed.onConfirmed(text);
        };
        card.addView(buttonRow(activity, "Cancel", confirmLabel, TEAL, ON_TEAL,
                dialog::dismiss, confirm));
        dialog.setContentView(card);

        input.setOnEditorActionListener((v, actionId, event) -> {
            if (actionId == EditorInfo.IME_ACTION_DONE) {
                confirm.run();
                return true;
            }
            return false;
        });
        dialog.setOnShowListener(d -> {
            input.requestFocus();
            showKeyboard(activity, input);
        });
        dialog.show();
    }

    /**
     * Yes/no dialog in the same card look. Destructive actions get
     * the red trash icon and red button; the rest are teal.
     */
    public static void showConfirm(Activity activity, String title, String message,
                                   String confirmLabel, boolean destructive,
                                   Runnable onConfirm) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity,
                destructive ? R.drawable.ic_delete : R.drawable.ic_problem,
                destructive ? 0xFFFF8A80 : AMBER, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, "Cancel", confirmLabel,
                destructive ? RED : TEAL,
                destructive ? Color.WHITE : ON_TEAL,
                dialog::dismiss, () -> {
                    dialog.dismiss();
                    onConfirm.run();
                }));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Unsaved-changes prompt: Discard (plain) / Save (teal). */
    public static void showUnsavedChanges(Activity activity, String fileName,
                                          Runnable onSave, Runnable onDiscard) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_problem, AMBER,
                "Unsaved Changes"));
        card.addView(messageText(activity,
                "Save edits to " + fileName + " before closing this tab?"));
        card.addView(buttonRow(activity, "Discard", "Save", TEAL, ON_TEAL,
                () -> {
                    dialog.dismiss();
                    onDiscard.run();
                }, () -> {
                    dialog.dismiss();
                    onSave.run();
                }));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Plain message with one teal OK pill. */
    public static void showMessage(Activity activity, String title,
                                   String message) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_problem, TEAL, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, null, "OK", TEAL, ON_TEAL,
                null, dialog::dismiss));
        dialog.setContentView(card);
        dialog.show();
    }

    /**
     * Two real choices, neither is cancel (Reload / Overwrite,
     * Copy path / OK): left pill plain, right pill teal.
     */
    public static void showChoice(Activity activity, String title,
                                  String message, String leftLabel,
                                  String rightLabel, Runnable onLeft,
                                  Runnable onRight) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_problem, AMBER, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, leftLabel, rightLabel, TEAL, ON_TEAL,
                () -> {
                    dialog.dismiss();
                    if (onLeft != null) {
                        onLeft.run();
                    }
                }, () -> {
                    dialog.dismiss();
                    if (onRight != null) {
                        onRight.run();
                    }
                }));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Called with the picked row index in a list dialog. */
    public interface OnPicked {
        void onPicked(int index);
    }

    /**
     * Pick-one list in the same card: title, then rows with a
     * hairline between them, scrolling when the list is long.
     * Replaces the plain system list dialogs.
     */
    public static void showList(Activity activity, String title,
                                List<? extends CharSequence> items,
                                OnPicked onPicked) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_description, TEAL, title));

        LinearLayout rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        for (int i = 0; i < items.size(); i++) {
            if (i > 0) {
                View line = new View(activity);
                line.setBackgroundColor(BORDER);
                rows.addView(line, new LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 1)));
            }
            final int index = i;
            TextView row = new TextView(activity);
            row.setText(items.get(i));
            row.setTextSize(15);
            row.setTextColor(TEXT);
            row.setPadding(dp(activity, 6), dp(activity, 13),
                    dp(activity, 6), dp(activity, 13));
            row.setClickable(true);
            row.setFocusable(true);
            row.setOnClickListener(v -> {
                dialog.dismiss();
                onPicked.onPicked(index);
            });
            rows.addView(row, new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT));
        }
        // Long lists scroll inside the card, never off screen.
        final int maxHeight = (int) (activity.getResources()
                .getDisplayMetrics().heightPixels * 0.6f);
        ScrollView scroll = new ScrollView(activity) {
            @Override
            protected void onMeasure(int widthSpec, int heightSpec) {
                super.onMeasure(widthSpec, MeasureSpec.makeMeasureSpec(
                        maxHeight, MeasureSpec.AT_MOST));
            }
        };
        scroll.addView(rows);
        LinearLayout.LayoutParams scrollParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        scrollParams.topMargin = dp(activity, 8);
        scroll.setLayoutParams(scrollParams);
        card.addView(scroll);
        dialog.setContentView(card);
        dialog.show();
    }

    /** Opens the soft keyboard on the given field. */
    public static void showKeyboard(Activity activity, EditText input) {
        InputMethodManager imm = (InputMethodManager)
                activity.getSystemService(Context.INPUT_METHOD_SERVICE);
        if (imm != null) {
            imm.showSoftInput(input, InputMethodManager.SHOW_IMPLICIT);
        }
    }

    // --- small building blocks -------------------------------------

    private static Dialog cardDialog(Activity activity) {
        Dialog dialog = new Dialog(activity);
        dialog.requestWindowFeature(Window.FEATURE_NO_TITLE);
        Window window = dialog.getWindow();
        if (window != null) {
            window.setBackgroundDrawable(new ColorDrawable(Color.TRANSPARENT));
            window.setLayout(ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
        }
        return dialog;
    }

    private static LinearLayout card(Activity activity) {
        LinearLayout card = new LinearLayout(activity);
        card.setOrientation(LinearLayout.VERTICAL);
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(CARD);
        bg.setCornerRadius(dp(activity, 20));
        bg.setStroke(dp(activity, 1), BORDER);
        card.setBackground(bg);
        int pad = dp(activity, 20);
        card.setPadding(pad, pad, pad, pad);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.leftMargin = dp(activity, 20);
        params.rightMargin = dp(activity, 20);
        card.setLayoutParams(params);
        return card;
    }

    private static LinearLayout titleRow(Activity activity, int iconRes,
                                         int iconTint, String title) {
        LinearLayout row = new LinearLayout(activity);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        ImageView icon = new ImageView(activity);
        icon.setImageResource(iconRes);
        icon.setColorFilter(iconTint);
        icon.setLayoutParams(new LinearLayout.LayoutParams(
                dp(activity, 22), dp(activity, 22)));
        row.addView(icon);
        TextView text = new TextView(activity);
        text.setText(title);
        text.setTextSize(17);
        text.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        text.setTextColor(TEXT);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        params.leftMargin = dp(activity, 10);
        text.setLayoutParams(params);
        row.addView(text);
        return row;
    }

    private static TextView messageText(Activity activity, String message) {
        TextView text = new TextView(activity);
        text.setText(message);
        text.setTextSize(14);
        text.setLineSpacing(0, 1.35f);
        text.setTextColor(MUTED);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(activity, 12);
        text.setLayoutParams(params);
        return text;
    }

    /** Cancel/confirm pills, right aligned like the design. */
    private static LinearLayout buttonRow(Activity activity, String cancelLabel,
                                          String confirmLabel, int confirmBg,
                                          int confirmText, Runnable onCancel,
                                          Runnable onConfirm) {
        LinearLayout row = new LinearLayout(activity);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.END | Gravity.CENTER_VERTICAL);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(activity, 18);
        row.setLayoutParams(params);
        if (cancelLabel != null) {
            row.addView(pill(activity, cancelLabel, 0xFF262B36, MUTED,
                    onCancel));
        }
        Button confirm = pill(activity, confirmLabel, confirmBg, confirmText,
                onConfirm);
        LinearLayout.LayoutParams confirmParams =
                (LinearLayout.LayoutParams) confirm.getLayoutParams();
        confirmParams.leftMargin = cancelLabel != null ? dp(activity, 10) : 0;
        row.addView(confirm);
        return row;
    }

    private static Button pill(Activity activity, String label, int bgColor,
                               int textColor, Runnable onClick) {
        Button button = new Button(activity);
        button.setText(label);
        button.setAllCaps(false);
        button.setTextSize(14);
        button.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        button.setTextColor(textColor);
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(bgColor);
        bg.setCornerRadius(dp(activity, 999));
        button.setBackground(bg);
        button.setMinWidth(0);
        button.setMinimumWidth(0);
        button.setPadding(dp(activity, 22), 0, dp(activity, 22), 0);
        button.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.WRAP_CONTENT, dp(activity, 42)));
        button.setOnClickListener(v -> onClick.run());
        return button;
    }

    private static int dp(Context context, int value) {
        return Math.round(value
                * context.getResources().getDisplayMetrics().density);
    }
}
