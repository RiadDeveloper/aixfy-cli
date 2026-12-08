package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Context;
import android.view.LayoutInflater;
import android.view.View;
import android.view.inputmethod.InputMethodManager;
import android.widget.EditText;

/**
 * The one shared text-input dialog, so every prompt in the app
 * behaves the same way:
 *
 * <ul>
 *   <li>the keyboard opens automatically on the input field;</li>
 *   <li>the positive button does NOT dismiss while the input is
 *       invalid — the error is shown on the field itself and the user
 *       stays in the dialog;</li>
 *   <li>the dialog scrolls on small screens (its layout is a
 *       ScrollView / short LinearLayout, never a fixed height).</li>
 * </ul>
 *
 * <p>MainActivity's projects-folder dialog uses this. The editor
 * worker should use it for the add-file/folder prompt too (today
 * EditorActivity's prompt silently swallows an invalid name — see
 * DESIGN.md — this helper is the fix, one call).</p>
 */
public final class Dialogs {

    private Dialogs() {}

    /** Returns an error message for the text, or null when it is valid. */
    public interface Validator {
        String validate(String text);
    }

    /** Called only after the input passed validation. */
    public interface OnConfirmed {
        void onConfirmed(String text);
    }

    /**
     * Shows a single-field input dialog. The positive button validates
     * first and keeps the dialog open (with the error on the field)
     * until the input is good.
     */
    public static void showTextInput(Activity activity, int titleRes, int hintRes,
                                     String initialText, Validator validator,
                                     OnConfirmed onConfirmed) {
        View view = LayoutInflater.from(activity)
                .inflate(R.layout.dialog_text_input, null);
        EditText input = view.findViewById(R.id.input_text);
        input.setHint(hintRes);
        if (initialText != null) {
            input.setText(initialText);
            input.setSelection(initialText.length());
        }

        AlertDialog dialog = new AlertDialog.Builder(activity)
                .setTitle(titleRes)
                .setView(view)
                .setPositiveButton(android.R.string.ok, null) // set below, to validate first
                .setNegativeButton(R.string.cancel, null)
                .create();
        dialog.setOnShowListener(d -> {
            input.requestFocus();
            showKeyboard(activity, input);
            dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener(v -> {
                String text = input.getText().toString().trim();
                String error = validator != null ? validator.validate(text) : null;
                if (error != null) {
                    input.setError(error);
                    return;
                }
                dialog.dismiss();
                onConfirmed.onConfirmed(text);
            });
        });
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
}
