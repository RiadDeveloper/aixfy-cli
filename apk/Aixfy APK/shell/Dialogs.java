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
        fieldBg.setColor(Palette.elevated);
        fieldBg.setCornerRadius(dp(activity, 12));
        fieldBg.setStroke(dp(activity, 1), Palette.primary);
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
        card.addView(titleRow(activity, icon, Palette.primary, activity.getString(titleRes)));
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
        card.addView(buttonRow(activity, "Cancel", confirmLabel, Palette.primary, Palette.onPrimary,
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
                destructive ? Palette.error : Palette.warning, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, "Cancel", confirmLabel,
                destructive ? Palette.error : Palette.primary,
                destructive ? Color.WHITE : Palette.onPrimary,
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
        card.addView(titleRow(activity, R.drawable.ic_problem, Palette.warning,
                "Unsaved Changes"));
        card.addView(messageText(activity,
                "Save edits to " + fileName + " before closing this tab?"));
        card.addView(buttonRow(activity, "Discard", "Save", Palette.primary, Palette.onPrimary,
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
        card.addView(titleRow(activity, R.drawable.ic_problem, Palette.primary, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, null, "OK", Palette.primary, Palette.onPrimary,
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
        card.addView(titleRow(activity, R.drawable.ic_problem, Palette.warning, title));
        card.addView(messageText(activity, message));
        card.addView(buttonRow(activity, leftLabel, rightLabel, Palette.primary, Palette.onPrimary,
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
        card.addView(titleRow(activity, R.drawable.ic_description, Palette.primary, title));

        LinearLayout rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        for (int i = 0; i < items.size(); i++) {
            if (i > 0) {
                View line = new View(activity);
                line.setBackgroundColor(Palette.border);
                rows.addView(line, new LinearLayout.LayoutParams(
                        ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 1)));
            }
            final int index = i;
            TextView row = new TextView(activity);
            row.setText(items.get(i));
            row.setTextSize(15);
            row.setTextColor(Palette.text);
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


    // --- extra dialogs (Stitch Extra Dialogs) ----------------------

    /** Git log: hash and message rows in the card. */
    public static void showGitLog(Activity activity, String title,
                                  List<String> lines, String emptyText) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_code,
                Palette.primary, title));
        LinearLayout rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        if (lines.isEmpty()) {
            rows.addView(messageText(activity, emptyText));
        }
        for (String line : lines) {
            LinearLayout row = new LinearLayout(activity);
            row.setOrientation(LinearLayout.VERTICAL);
            row.setPadding(dp(activity, 6), dp(activity, 10),
                    dp(activity, 6), dp(activity, 10));
            String hash = line;
            String message = "";
            int space = line.indexOf(' ');
            if (space > 0) {
                hash = line.substring(0, space);
                message = line.substring(space + 1);
            }
            TextView hashView = new TextView(activity);
            hashView.setText(hash);
            hashView.setTypeface(Typeface.MONOSPACE);
            hashView.setTextSize(12);
            hashView.setTextColor(Palette.primary);
            row.addView(hashView);
            if (!message.isEmpty()) {
                TextView messageView = new TextView(activity);
                messageView.setText(message);
                messageView.setTextSize(14);
                messageView.setTextColor(Palette.text);
                row.addView(messageView);
            }
            rows.addView(row);
            rows.addView(divider(activity));
        }
        card.addView(scroll(activity, rows));
        card.addView(buttonRow(activity, null, "OK", Palette.primary,
                Palette.onPrimary, null, dialog::dismiss));
        dialog.setContentView(card);
        dialog.show();
    }

    /** About: logo box, name, version, note, OK pill. */
    public static void showAbout(Activity activity, String version,
                                 String note) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.setGravity(Gravity.CENTER_HORIZONTAL);
        ImageView logo = new ImageView(activity);
        logo.setImageResource(R.drawable.ic_code);
        logo.setColorFilter(Palette.primary);
        GradientDrawable logoBg = new GradientDrawable();
        logoBg.setColor(Palette.primaryContainer);
        logoBg.setCornerRadius(dp(activity, 12));
        logo.setBackground(logoBg);
        logo.setPadding(dp(activity, 12), dp(activity, 12),
                dp(activity, 12), dp(activity, 12));
        card.addView(logo, new LinearLayout.LayoutParams(
                dp(activity, 44), dp(activity, 44)));
        TextView name = new TextView(activity);
        name.setText("About Aixfy");
        name.setTextSize(18);
        name.setTypeface(Typeface.create("sans-serif-medium", Typeface.NORMAL));
        name.setTextColor(Palette.text);
        name.setGravity(Gravity.CENTER);
        name.setPadding(0, dp(activity, 12), 0, 0);
        card.addView(name);
        TextView versionView = new TextView(activity);
        versionView.setText(version);
        versionView.setTextSize(13);
        versionView.setTextColor(Palette.muted);
        versionView.setGravity(Gravity.CENTER);
        card.addView(versionView);
        TextView noteView = messageText(activity, note);
        noteView.setGravity(Gravity.CENTER);
        card.addView(noteView);
        card.addView(buttonRow(activity, null, "OK", Palette.primary,
                Palette.onPrimary, null, dialog::dismiss));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Progress card with a percent bar; update it, then dismiss. */
    public static final class Progress {
        private final Dialog dialog;
        private final TextView detail;
        private final View bar;
        private final TextView percent;
        private View cancelRow;

        private Progress(Dialog dialog, TextView detail, View bar,
                         TextView percent) {
            this.dialog = dialog;
            this.detail = detail;
            this.bar = bar;
            this.percent = percent;
        }

        public void update(int value, String text) {
            int clamped = Math.max(0, Math.min(100, value));
            percent.setText(clamped + "%");
            detail.setText(text);
            bar.setPivotX(0);
            bar.animate().cancel();
            bar.animate().scaleX(clamped / 100f).setDuration(140).start();
        }

        public void update(String text) {
            detail.setText(text);
        }

        /** Cancel pressed: dim the button until the work really stops. */
        public void setCancelling(String text) {
            detail.setText(text);
            if (cancelRow != null) {
                cancelRow.setEnabled(false);
                cancelRow.setAlpha(0.45f);
                for (int i = 0; i < ((ViewGroup) cancelRow).getChildCount(); i++) {
                    ((ViewGroup) cancelRow).getChildAt(i).setEnabled(false);
                }
            }
        }

        public void dismiss() {
            dialog.dismiss();
        }
    }

    public static Progress showProgress(Activity activity, String title,
                                        Runnable onCancel) {
        Dialog dialog = cardDialog(activity);
        dialog.setCancelable(false);
        LinearLayout card = card(activity);
        LinearLayout head = new LinearLayout(activity);
        head.setOrientation(LinearLayout.HORIZONTAL);
        head.setGravity(Gravity.CENTER_VERTICAL);
        TextView titleView = new TextView(activity);
        titleView.setText(title);
        titleView.setTextSize(16);
        titleView.setTypeface(Typeface.create("sans-serif-medium",
                Typeface.NORMAL));
        titleView.setTextColor(Palette.text);
        titleView.setLayoutParams(new LinearLayout.LayoutParams(
                0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        head.addView(titleView);
        TextView percent = new TextView(activity);
        percent.setText("");
        percent.setTextSize(14);
        percent.setTextColor(Palette.primary);
        head.addView(percent);
        card.addView(head);

        android.widget.FrameLayout track = new android.widget.FrameLayout(activity);
        GradientDrawable trackBg = new GradientDrawable();
        trackBg.setColor(Palette.elevated);
        trackBg.setCornerRadius(dp(activity, 999));
        track.setBackground(trackBg);
        View bar = new View(activity);
        GradientDrawable barBg = new GradientDrawable();
        barBg.setColor(Palette.primary);
        barBg.setCornerRadius(dp(activity, 999));
        bar.setBackground(barBg);
        track.addView(bar, new android.widget.FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 6)));
        LinearLayout.LayoutParams trackParams = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 6));
        trackParams.topMargin = dp(activity, 14);
        track.setLayoutParams(trackParams);
        card.addView(track);

        TextView detail = messageText(activity, "");
        card.addView(detail);
        Progress progress = new Progress(dialog, detail, bar, percent);
        if (onCancel != null) {
            // The caller dismisses once the work has really stopped;
            // closing here would hide work still running behind it.
            LinearLayout row = buttonRow(activity, "Cancel", null,
                    Palette.primary, Palette.onPrimary, onCancel, null);
            progress.cancelRow = row;
            card.addView(row);
        }
        dialog.setContentView(card);
        dialog.show();
        bar.setPivotX(0);
        bar.setScaleX(onCancel == null ? 0.35f : 0f);
        return progress;
    }

    /** Go to line: range in the title row, Jump pill. */
    public static void showGoToLine(Activity activity, int lineCount,
                                    java.util.function.IntConsumer onJump) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_code, Palette.primary,
                "Go to Line  ·  1\u2013" + lineCount));
        EditText input = field(activity, "Line number");
        input.setInputType(android.text.InputType.TYPE_CLASS_NUMBER);
        card.addView(input);
        Runnable jump = () -> {
            String text = input.getText().toString().trim();
            try {
                int line = Integer.parseInt(text);
                if (line < 1 || line > lineCount) {
                    input.setError("1\u2013" + lineCount);
                    return;
                }
                dialog.dismiss();
                onJump.accept(line);
            } catch (NumberFormatException e) {
                input.setError("1\u2013" + lineCount);
            }
        };
        card.addView(buttonRow(activity, "Cancel", "Jump", Palette.primary,
                Palette.onPrimary, dialog::dismiss, jump));
        dialog.setContentView(card);
        dialog.setOnShowListener(d -> {
            input.requestFocus();
            showKeyboard(activity, input);
        });
        dialog.show();
    }

    /** Move file: folder rows with chevrons. */
    public static void showMoveFile(Activity activity, String fileName,
                                    List<String> folders, OnPicked onPicked) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_folder, Palette.primary,
                "Move " + fileName));
        LinearLayout rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        for (int i = 0; i < folders.size(); i++) {
            final int index = i;
            LinearLayout row = new LinearLayout(activity);
            row.setOrientation(LinearLayout.HORIZONTAL);
            row.setGravity(Gravity.CENTER_VERTICAL);
            GradientDrawable rowBg = new GradientDrawable();
            rowBg.setColor(Palette.elevated);
            rowBg.setCornerRadius(dp(activity, 12));
            rowBg.setStroke(dp(activity, 1), Palette.border);
            row.setBackground(rowBg);
            row.setPadding(dp(activity, 12), dp(activity, 10),
                    dp(activity, 12), dp(activity, 10));
            ImageView folder = new ImageView(activity);
            folder.setImageResource(R.drawable.ic_folder);
            folder.setColorFilter(Palette.primary);
            row.addView(folder, new LinearLayout.LayoutParams(
                    dp(activity, 20), dp(activity, 20)));
            TextView name = new TextView(activity);
            name.setText(folders.get(i));
            name.setTextSize(14);
            name.setTypeface(Typeface.MONOSPACE);
            name.setTextColor(Palette.text);
            LinearLayout.LayoutParams nameParams = new LinearLayout.LayoutParams(
                    0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
            nameParams.leftMargin = dp(activity, 10);
            name.setLayoutParams(nameParams);
            row.addView(name);
            ImageView chevron = new ImageView(activity);
            chevron.setImageResource(R.drawable.ic_chevron_right);
            chevron.setColorFilter(Palette.muted);
            row.addView(chevron, new LinearLayout.LayoutParams(
                    dp(activity, 18), dp(activity, 18)));
            row.setClickable(true);
            row.setOnClickListener(v -> {
                dialog.dismiss();
                onPicked.onPicked(index);
            });
            LinearLayout.LayoutParams rowParams = new LinearLayout.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.WRAP_CONTENT);
            rowParams.topMargin = dp(activity, 8);
            row.setLayoutParams(rowParams);
            rows.addView(row);
        }
        card.addView(scroll(activity, rows));
        card.addView(buttonRow(activity, "Cancel", null, Palette.primary,
                Palette.onPrimary, dialog::dismiss, null));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Completion list: kind icon, name, kind label on the right. */
    public static void showCompletions(Activity activity, String title,
                                       List<String> items,
                                       List<String> kinds,
                                       OnPicked onPicked) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_code, Palette.primary,
                title));
        LinearLayout rows = new LinearLayout(activity);
        rows.setOrientation(LinearLayout.VERTICAL);
        for (int i = 0; i < items.size(); i++) {
            final int index = i;
            LinearLayout row = new LinearLayout(activity);
            row.setOrientation(LinearLayout.HORIZONTAL);
            row.setGravity(Gravity.CENTER_VERTICAL);
            row.setPadding(dp(activity, 6), dp(activity, 11),
                    dp(activity, 6), dp(activity, 11));
            ImageView icon = new ImageView(activity);
            icon.setImageResource(R.drawable.ic_code);
            icon.setColorFilter(Palette.primary);
            row.addView(icon, new LinearLayout.LayoutParams(
                    dp(activity, 20), dp(activity, 20)));
            TextView name = new TextView(activity);
            name.setText(items.get(i));
            name.setTextSize(15);
            name.setTypeface(Typeface.MONOSPACE);
            name.setTextColor(Palette.text);
            LinearLayout.LayoutParams nameParams = new LinearLayout.LayoutParams(
                    0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
            nameParams.leftMargin = dp(activity, 10);
            name.setLayoutParams(nameParams);
            row.addView(name);
            TextView kind = new TextView(activity);
            kind.setText(kinds.get(i));
            kind.setTextSize(12);
            kind.setTextColor(Palette.muted);
            row.addView(kind);
            row.setClickable(true);
            row.setOnClickListener(v -> {
                dialog.dismiss();
                onPicked.onPicked(index);
            });
            rows.addView(row);
            rows.addView(divider(activity));
        }
        card.addView(scroll(activity, rows));
        dialog.setContentView(card);
        dialog.show();
    }

    /** Manual path entry: mono field, Browse and Confirm pills. */
    public static void showManualPath(Activity activity, String title,
                                      String hint, String initial,
                                      Validator validator,
                                      OnConfirmed onConfirmed,
                                      Runnable onBrowse) {
        Dialog dialog = cardDialog(activity);
        LinearLayout card = card(activity);
        card.addView(titleRow(activity, R.drawable.ic_folder, Palette.primary,
                title));
        EditText input = field(activity, hint);
        input.setTypeface(Typeface.MONOSPACE);
        input.setTextSize(13);
        if (initial != null) {
            input.setText(initial);
            input.setSelection(initial.length());
        }
        card.addView(input);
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
        card.addView(buttonRow(activity, onBrowse != null ? "Browse" : "Cancel",
                "Confirm", Palette.primary, Palette.onPrimary, () -> {
                    dialog.dismiss();
                    if (onBrowse != null) {
                        onBrowse.run();
                    }
                }, confirm));
        dialog.setContentView(card);
        dialog.setOnShowListener(d -> {
            input.requestFocus();
            showKeyboard(activity, input);
        });
        dialog.show();
    }

    /** The big sign-in code box: elevated, teal border, mono. */
    public static GradientDrawable codeBox(Activity activity) {
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(Palette.elevated);
        bg.setCornerRadius(dp(activity, 12));
        bg.setStroke(dp(activity, 1), Palette.primary);
        return bg;
    }

    private static EditText field(Activity activity, String hint) {
        EditText input = new EditText(activity);
        GradientDrawable bg = new GradientDrawable();
        bg.setColor(Palette.elevated);
        bg.setCornerRadius(dp(activity, 12));
        bg.setStroke(dp(activity, 1), Palette.primary);
        input.setBackground(bg);
        input.setHint(hint);
        input.setTextColor(Palette.text);
        input.setHintTextColor(Palette.muted);
        input.setPadding(dp(activity, 12), dp(activity, 10),
                dp(activity, 12), dp(activity, 10));
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(activity, 14);
        input.setLayoutParams(params);
        return input;
    }

    private static View divider(Activity activity) {
        View line = new View(activity);
        line.setBackgroundColor(Palette.border);
        line.setLayoutParams(new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, dp(activity, 1)));
        return line;
    }

    private static ScrollView scroll(Activity activity, View content) {
        final int maxHeight = (int) (activity.getResources()
                .getDisplayMetrics().heightPixels * 0.6f);
        ScrollView scroll = new ScrollView(activity) {
            @Override
            protected void onMeasure(int widthSpec, int heightSpec) {
                super.onMeasure(widthSpec, MeasureSpec.makeMeasureSpec(
                        maxHeight, MeasureSpec.AT_MOST));
            }
        };
        scroll.addView(content);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
        params.topMargin = dp(activity, 8);
        scroll.setLayoutParams(params);
        return scroll;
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
            window.setWindowAnimations(R.style.Anim_Aixfy_Dialog);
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
        bg.setColor(Palette.card);
        bg.setCornerRadius(dp(activity, 16));
        bg.setStroke(dp(activity, 1), Palette.border);
        card.setBackground(bg);
        int pad = dp(activity, 16);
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
        text.setTextColor(Palette.text);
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
        text.setTextColor(Palette.muted);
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
            row.addView(pill(activity, cancelLabel, Palette.border, Palette.muted,
                    onCancel));
        }
        if (confirmLabel != null) {
            Button confirm = pill(activity, confirmLabel, confirmBg,
                    confirmText, onConfirm);
            LinearLayout.LayoutParams confirmParams =
                    (LinearLayout.LayoutParams) confirm.getLayoutParams();
            confirmParams.leftMargin = cancelLabel != null ? dp(activity, 10) : 0;
            row.addView(confirm);
        }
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
