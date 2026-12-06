package com.riaddeveloper.aixfy;

import android.content.Context;
import android.graphics.Typeface;
import android.text.Editable;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.ForegroundColorSpan;
import android.util.AttributeSet;
import android.util.TypedValue;
import android.view.KeyEvent;
import android.view.ViewTreeObserver;
import android.view.inputmethod.EditorInfo;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

/**
 * Log-view + input line for the in-app terminal.
 *
 * <p>Deliberately simple: a {@link ScrollView} holding one monospace
 * {@link TextView} for output, plus an {@link EditText} input line at the
 * bottom. There is no terminal emulator here — no PTY, no escape-sequence
 * parsing, no cursor addressing. The CLI is run as a plain subprocess and
 * its stdout/stderr are streamed in line by line, which is all the
 * in-app terminal needs (one command at a time, then its output).
 *
 * <p>UPGRADE PATH: if a real interactive terminal is ever wanted (PTY,
 * ANSI colours, cursor movement, Ctrl-C, interactive prompts), swap this
 * class for the Termux terminal-view library (terminal-view AAR +
 * terminal-emulator AAR) and drive it from TerminalActivity the same way:
 * keep the public surface ({@link #appendLine}, {@link #append},
 * {@link #clear}, {@link #getInputField}, {@link #setOnCommandListener})
 * and put the emulator behind it. Everything else — CliBridge, the
 * suggestions row, the Build button — stays untouched. That swap needs a
 * Gradle build (the AARs cannot be compiled with plain javac), which is
 * why the shell builds with javac only today.
 *
 * <p>Colour rules (simple spans, applied per line):
 * <ul>
 *   <li>lines containing "error" / "failed" (any case) — red</li>
 *   <li>lines containing "warning" / "warn" (any case) — amber</li>
 *   <li>lines containing "success" / "successful" — green</li>
 *   <li>echoed command lines (starting with "$ ") — cyan, bold-ish</li>
 *   <li>everything else — default light text</li>
 * </ul>
 * Auto-scroll: new output scrolls to the bottom only while the user is
 * already at (or near) the bottom. Once the user scrolls up to read, the
 * view stays put until they scroll back down.
 */
public class TerminalView extends LinearLayout {

    /** Colours for the span rules. */
    private static final int COLOR_TEXT = 0xFFD6D6D6;
    private static final int COLOR_BACKGROUND = 0xFF141414;
    private static final int COLOR_ERROR = 0xFFFF6B5E;
    private static final int COLOR_WARNING = 0xFFFFB74D;
    private static final int COLOR_SUCCESS = 0xFF7ED07E;
    private static final int COLOR_COMMAND = 0xFF6FD3E7;
    private static final int COLOR_INPUT_BACKGROUND = 0xFF1E1E1E;

    /** Keep at most this many lines so a huge build log cannot grow forever. */
    private static final int MAX_LINES = 4000;

    /** Pixels from the bottom that still count as "at the bottom". */
    private static final int BOTTOM_SLACK_PX = 48;

    private final ScrollView scrollView;
    private final TextView logView;
    private final EditText inputField;

    /** True while the user is sitting at the bottom of the log. */
    private boolean following = true;

    /** Fired when the user submits a line (Enter / Done on the keyboard). */
    public interface OnCommandListener {
        void onCommand(String line);
    }

    private OnCommandListener commandListener;

    public TerminalView(Context context) {
        this(context, null);
    }

    public TerminalView(Context context, AttributeSet attrs) {
        super(context, attrs);
        setOrientation(VERTICAL);
        setBackgroundColor(COLOR_BACKGROUND);

        scrollView = new ScrollView(context);
        LayoutParams scrollParams = new LayoutParams(
                LayoutParams.MATCH_PARENT, 0, 1f);
        scrollView.setLayoutParams(scrollParams);

        logView = new TextView(context);
        logView.setLayoutParams(new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT));
        int pad = dp(10);
        logView.setPadding(pad, pad, pad, pad);
        logView.setTypeface(Typeface.MONOSPACE);
        logView.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        logView.setTextColor(COLOR_TEXT);
        logView.setTextIsSelectable(true);
        scrollView.addView(logView);
        addView(scrollView);

        inputField = new EditText(context);
        LayoutParams inputParams = new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT);
        inputField.setLayoutParams(inputParams);
        inputField.setPadding(pad, dp(8), pad, dp(8));
        inputField.setBackgroundColor(COLOR_INPUT_BACKGROUND);
        inputField.setTypeface(Typeface.MONOSPACE);
        inputField.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        inputField.setTextColor(COLOR_TEXT);
        inputField.setHint("$ type a command…");
        inputField.setHintTextColor(0xFF777777);
        inputField.setSingleLine(true);
        inputField.setImeOptions(EditorInfo.IME_ACTION_DONE);
        inputField.setOnEditorActionListener(new TextView.OnEditorActionListener() {
            @Override
            public boolean onEditorAction(TextView v, int actionId, KeyEvent event) {
                boolean enterPressed = event != null
                        && event.getAction() == KeyEvent.ACTION_DOWN
                        && event.getKeyCode() == KeyEvent.KEYCODE_ENTER;
                if (actionId == EditorInfo.IME_ACTION_DONE || enterPressed) {
                    submitInput();
                    return true;
                }
                return false;
            }
        });
        addView(inputField);

        scrollView.getViewTreeObserver().addOnScrollChangedListener(
                new ViewTreeObserver.OnScrollChangedListener() {
                    @Override
                    public void onScrollChanged() {
                        following = isAtBottom();
                    }
                });
    }

    /** The input line the user types commands into. */
    public EditText getInputField() {
        return inputField;
    }

    public void setOnCommandListener(OnCommandListener listener) {
        this.commandListener = listener;
    }

    /** Appends one line (plus newline) with the span rules applied. */
    public void appendLine(final String line) {
        append(line == null ? "" : line);
        append("\n");
    }

    /** Appends raw text, splitting it into lines for the span rules. */
    public void append(final String text) {
        if (text == null || text.isEmpty()) {
            return;
        }
        if (android.os.Looper.myLooper() == android.os.Looper.getMainLooper()) {
            appendNow(text);
        } else {
            post(new Runnable() {
                @Override
                public void run() {
                    appendNow(text);
                }
            });
        }
    }

    private void appendNow(String text) {
        SpannableStringBuilder styled = new SpannableStringBuilder();
        // Split keeping line endings so partial lines still style correctly.
        String[] lines = text.split("\n", -1);
        for (int i = 0; i < lines.length; i++) {
            String line = lines[i];
            int start = styled.length();
            styled.append(line);
            int color = colorForLine(line);
            if (color != COLOR_TEXT) {
                styled.setSpan(new ForegroundColorSpan(color), start, styled.length(),
                        Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            }
            if (i < lines.length - 1) {
                styled.append("\n");
            }
        }
        logView.append(styled);
        trimOldLines();
        if (following) {
            scrollToBottom();
        }
    }

    /** Clears the whole log. */
    public void clear() {
        if (android.os.Looper.myLooper() == android.os.Looper.getMainLooper()) {
            logView.setText("");
        } else {
            post(new Runnable() {
                @Override
                public void run() {
                    logView.setText("");
                }
            });
        }
    }

    /** Current log contents as plain text (for the `copy` command). */
    public String getLogText() {
        CharSequence text = logView.getText();
        return text == null ? "" : text.toString();
    }

    /** True while the view is following new output at the bottom. */
    public boolean isFollowing() {
        return following;
    }

    private int colorForLine(String line) {
        String lower = line.toLowerCase(java.util.Locale.ROOT);
        if (line.startsWith("$ ")) {
            return COLOR_COMMAND;
        }
        if (lower.contains("error") || lower.contains("failed")
                || lower.contains("failure")) {
            return COLOR_ERROR;
        }
        if (lower.contains("warning") || lower.contains("warn:")) {
            return COLOR_WARNING;
        }
        if (lower.contains("success")) {
            return COLOR_SUCCESS;
        }
        return COLOR_TEXT;
    }

    private boolean isAtBottom() {
        if (logView.getHeight() <= scrollView.getHeight()) {
            return true;
        }
        int maxScroll = logView.getHeight() - scrollView.getHeight();
        return scrollView.getScrollY() >= maxScroll - BOTTOM_SLACK_PX;
    }

    private void scrollToBottom() {
        scrollView.post(new Runnable() {
            @Override
            public void run() {
                scrollView.fullScroll(ScrollView.FOCUS_DOWN);
            }
        });
    }

    private void trimOldLines() {
        Editable text = logView.getEditableText();
        if (text == null) {
            return;
        }
        int lines = countLines(text);
        if (lines <= MAX_LINES) {
            return;
        }
        // Drop the oldest lines down to the limit.
        int toDelete = 0;
        int seen = 0;
        int target = lines - MAX_LINES;
        for (int i = 0; i < text.length() && seen < target; i++) {
            if (text.charAt(i) == '\n') {
                seen++;
                toDelete = i + 1;
            }
        }
        if (toDelete > 0) {
            text.delete(0, toDelete);
        }
    }

    private static int countLines(CharSequence text) {
        int lines = 1;
        for (int i = 0; i < text.length(); i++) {
            if (text.charAt(i) == '\n') {
                lines++;
            }
        }
        return lines;
    }

    private int dp(int value) {
        float density = getResources().getDisplayMetrics().density;
        return Math.round(value * density);
    }

    private void submitInput() {
        String line = inputField.getText().toString();
        inputField.setText("");
        if (commandListener != null) {
            commandListener.onCommand(line);
        }
    }
}
