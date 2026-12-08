package com.riaddeveloper.aixfy;

import android.content.Context;
import android.content.SharedPreferences;
import android.graphics.Typeface;
import android.text.Editable;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.ForegroundColorSpan;
import android.text.style.StyleSpan;
import android.util.AttributeSet;
import android.util.TypedValue;
import android.view.KeyEvent;
import android.view.View;
import android.view.ViewTreeObserver;
import android.view.inputmethod.EditorInfo;
import android.widget.Button;
import android.widget.EditText;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import java.io.File;
import java.util.ArrayList;
import java.util.List;

/**
 * VS Code-like terminal view: a dark surface with a prompt showing the
 * current directory, a blinking cursor on the input line, ANSI-coloured
 * output, command history, Tab completion and an extra-keys row.
 *
 * <p>What this is NOT — read before "fixing" it: there is still no PTY
 * and no terminal emulator here. The CLI runs as a plain subprocess
 * and its stdout/stderr are streamed in line by line (see
 * TerminalActivity). That means no interactive prompts (a command
 * that waits for stdin hangs until it is killed), no true cursor
 * addressing (a progress line that rewrites itself is approximated
 * by keeping only the text after the last {@code \r}), and no
 * job control — Ctrl+C here destroys the process, it does not send
 * SIGINT to a foreground process group. A real PTY needs the Termux
 * terminal-view/emulator AARs, which need a Gradle build — that is a
 * separate decision for the user (see DESIGN.md). Everything in this
 * file is the best VS Code-like experience possible inside the
 * javac-only, zero-library build.</p>
 *
 * <p>Colour rules: ANSI SGR colours from the CLI win when present
 * (parsed by {@link AnsiParser}); lines without ANSI fall back to the
 * old keyword rules (error/warning/success, echoed commands cyan).</p>
 *
 * <p>Public surface kept from the old log view so callers do not
 * change: {@link #appendLine}, {@link #append}, {@link #clear},
 * {@link #getInputField}, {@link #setOnCommandListener}.</p>
 */
public class TerminalView extends LinearLayout {

    /** VS Code terminal palette — the surface stays dark in both app themes. */
    private static final int COLOR_BACKGROUND = 0xFF1E1E1E;
    private static final int COLOR_INPUT_BACKGROUND = 0xFF252526;
    private static final int COLOR_TEXT = 0xFFCCCCCC;
    private static final int COLOR_PROMPT = 0xFF4EC9B0;
    private static final int COLOR_ERROR = 0xFFF48771;
    private static final int COLOR_WARNING = 0xFFFFB74D;
    private static final int COLOR_SUCCESS = 0xFF7ED07E;
    private static final int COLOR_COMMAND = 0xFF6FD3E7;
    private static final int COLOR_PREVIEW = 0xFFDCDCAA;

    /** Keep at most this many lines so a huge build log cannot grow forever. */
    private static final int MAX_LINES = 4000;

    /** Pixels from the bottom that still count as "at the bottom". */
    private static final int BOTTOM_SLACK_PX = 48;

    /** Command history kept per project (newest last), capped. */
    private static final int MAX_HISTORY = 50;
    private static final String HISTORY_KEY_PREFIX = "terminal_history|";
    private static final String HISTORY_SEPARATOR = "\u0001";

    /** Extra keys above the keyboard (mirrors the editor's row). */
    private static final String[] EXTRA_KEYS = {
            "Tab", "↑", "↓", "←", "→", "Ctrl+C",
            "|", "/", "\\", "\"", "'", ";", "=", "-", "_", "~", "$"
    };

    private final ScrollView scrollView;
    private final TextView logView;
    private final TextView promptView;
    private final EditText inputField;
    private final LinearLayout previewBar;
    private final TextView previewText;

    /** True while the user is sitting at the bottom of the log. */
    private boolean following = true;

    private File workDir;
    private String prompt = "$ ";

    /** Fired when the user submits a line (Enter / Done on the keyboard). */
    public interface OnCommandListener {
        void onCommand(String line);
    }

    /** Fired when the user runs a natural-language preview (Run / Enter). */
    public interface OnPreviewRunListener {
        void onPreviewRun(String[] args);
    }

    /** Fired when the user taps Ctrl+C in the extra-keys row. */
    public interface OnInterruptListener {
        void onInterrupt();
    }

    private OnCommandListener commandListener;
    private OnPreviewRunListener previewRunListener;
    private OnInterruptListener interruptListener;

    private final List<String> history = new ArrayList<>();
    /** -1 = typing a fresh line; otherwise an index into {@link #history}. */
    private int historyPos = -1;
    private String historyDraft = "";

    /** Args of the natural-language preview currently shown, or null. */
    private String[] pendingPreviewArgs;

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

        // Natural-language preview bar (hidden until a match is shown).
        previewBar = new LinearLayout(context);
        previewBar.setOrientation(HORIZONTAL);
        previewBar.setLayoutParams(new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT));
        previewBar.setBackgroundColor(COLOR_INPUT_BACKGROUND);
        previewBar.setVisibility(GONE);
        previewText = new TextView(context);
        previewText.setLayoutParams(new LayoutParams(0,
                LayoutParams.WRAP_CONTENT, 1f));
        previewText.setPadding(pad, dp(6), pad, dp(6));
        previewText.setTypeface(Typeface.MONOSPACE);
        previewText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        previewText.setTextColor(COLOR_PREVIEW);
        previewBar.addView(previewText);
        Button runButton = new Button(context);
        runButton.setText("Run");
        runButton.setAllCaps(false);
        runButton.setMinWidth(0);
        runButton.setMinimumWidth(0);
        runButton.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                runPreview();
            }
        });
        previewBar.addView(runButton);
        Button dismissButton = new Button(context);
        dismissButton.setText("✕");
        dismissButton.setAllCaps(false);
        dismissButton.setMinWidth(0);
        dismissButton.setMinimumWidth(0);
        dismissButton.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                hidePreview();
                inputField.requestFocus();
            }
        });
        previewBar.addView(dismissButton);
        addView(previewBar);

        // Extra-keys row (same pattern as the editor's).
        HorizontalScrollView keysScroll = new HorizontalScrollView(context);
        keysScroll.setLayoutParams(new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT));
        keysScroll.setHorizontalScrollBarEnabled(false);
        keysScroll.setBackgroundColor(COLOR_INPUT_BACKGROUND);
        LinearLayout keysRow = new LinearLayout(context);
        keysRow.setOrientation(HORIZONTAL);
        keysScroll.addView(keysRow);
        for (String key : EXTRA_KEYS) {
            Button button = new Button(context);
            button.setText(key);
            button.setAllCaps(false);
            button.setTypeface(Typeface.MONOSPACE);
            button.setMinWidth(0);
            button.setMinimumWidth(0);
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(
                    LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT);
            int margin = dp(2);
            params.setMargins(margin, margin, margin, margin);
            button.setLayoutParams(params);
            button.setOnClickListener(new OnClickListener() {
                @Override
                public void onClick(View v) {
                    onExtraKey(key);
                }
            });
            keysRow.addView(button);
        }
        addView(keysScroll);

        // Input row: prompt + input line (the cursor blinks natively).
        LinearLayout inputRow = new LinearLayout(context);
        inputRow.setOrientation(HORIZONTAL);
        inputRow.setLayoutParams(new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.WRAP_CONTENT));
        inputRow.setBackgroundColor(COLOR_INPUT_BACKGROUND);
        promptView = new TextView(context);
        promptView.setLayoutParams(new LayoutParams(
                LayoutParams.WRAP_CONTENT, LayoutParams.WRAP_CONTENT));
        promptView.setPadding(pad, dp(8), 0, dp(8));
        promptView.setTypeface(Typeface.MONOSPACE);
        promptView.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        promptView.setTextColor(COLOR_PROMPT);
        promptView.setText(prompt);
        inputRow.addView(promptView);

        inputField = new EditText(context);
        inputField.setLayoutParams(new LayoutParams(0,
                LayoutParams.WRAP_CONTENT, 1f));
        inputField.setPadding(dp(6), dp(8), pad, dp(8));
        inputField.setBackgroundColor(COLOR_INPUT_BACKGROUND);
        inputField.setTypeface(Typeface.MONOSPACE);
        inputField.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        inputField.setTextColor(COLOR_TEXT);
        inputField.setHint("type a command…");
        inputField.setHintTextColor(0xFF777777);
        inputField.setSingleLine(true);
        inputField.setCursorVisible(true);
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
        inputField.setOnKeyListener(new OnKeyListener() {
            @Override
            public boolean onKey(View v, int keyCode, KeyEvent event) {
                if (event.getAction() != KeyEvent.ACTION_DOWN) {
                    return false;
                }
                switch (keyCode) {
                    case KeyEvent.KEYCODE_DPAD_UP:
                        recallHistory(-1);
                        return true;
                    case KeyEvent.KEYCODE_DPAD_DOWN:
                        recallHistory(1);
                        return true;
                    case KeyEvent.KEYCODE_TAB:
                        completeCurrentWord();
                        return true;
                    default:
                        return false;
                }
            }
        });
        inputRow.addView(inputField);
        addView(inputRow);

        scrollView.getViewTreeObserver().addOnScrollChangedListener(
                new ViewTreeObserver.OnScrollChangedListener() {
                    @Override
                    public void onScrollChanged() {
                        following = isAtBottom();
                    }
                });
    }

    // ------------------------------------------------------------------
    // Wiring
    // ------------------------------------------------------------------

    /** The input line the user types commands into. */
    public EditText getInputField() {
        return inputField;
    }

    public void setOnCommandListener(OnCommandListener listener) {
        this.commandListener = listener;
    }

    public void setOnPreviewRunListener(OnPreviewRunListener listener) {
        this.previewRunListener = listener;
    }

    public void setOnInterruptListener(OnInterruptListener listener) {
        this.interruptListener = listener;
    }

    /**
     * Sets the working directory: drives the prompt
     * ({@code ~/projects/MyExt $} when under the projects folder,
     * otherwise the last two path segments) and loads that project's
     * command history. Also the base for Tab file completion.
     */
    public void setWorkDir(File dir) {
        workDir = dir;
        prompt = shortPrompt(dir);
        promptView.setText(prompt);
        loadHistory();
    }

    /** The prompt text, e.g. {@code "~/MyExt $ "} — for echoing commands. */
    public String getPromptText() {
        return prompt;
    }

    /** Applies the Settings terminal font size to log, prompt and input. */
    public void setTerminalFontSize(float sizeSp) {
        logView.setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeSp);
        promptView.setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeSp + 1);
        inputField.setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeSp + 1);
        previewText.setTextSize(TypedValue.COMPLEX_UNIT_SP, sizeSp);
    }

    private String shortPrompt(File dir) {
        if (dir == null) {
            return "$ ";
        }
        File projects = AppSettings.getProjectsDir(getContext());
        String path = dir.getAbsolutePath();
        if (projects != null) {
            String base = projects.getAbsolutePath();
            if (path.equals(base)) {
                return "~/ $ ";
            }
            if (path.startsWith(base + File.separator)) {
                return "~/" + path.substring(base.length() + 1) + " $ ";
            }
        }
        // Outside the projects folder: last two segments, e.g. "0/MyExt $ ".
        String[] parts = path.split(File.separator);
        int start = Math.max(0, parts.length - 2);
        StringBuilder out = new StringBuilder();
        for (int i = start; i < parts.length; i++) {
            if (parts[i].isEmpty()) {
                continue;
            }
            if (out.length() > 0) {
                out.append('/');
            }
            out.append(parts[i]);
        }
        return out.length() == 0 ? "$ " : out + " $ ";
    }

    // ------------------------------------------------------------------
    // Natural-language preview bar
    // ------------------------------------------------------------------

    /** Shows the matched command as a preview line (e.g. {@code → aixfy build}). */
    public void showPreview(String display, String[] args) {
        pendingPreviewArgs = args;
        previewText.setText("→ " + display);
        previewBar.setVisibility(VISIBLE);
    }

    public void hidePreview() {
        pendingPreviewArgs = null;
        previewBar.setVisibility(GONE);
    }

    public boolean isPreviewVisible() {
        return pendingPreviewArgs != null;
    }

    private void runPreview() {
        if (pendingPreviewArgs == null) {
            return;
        }
        String[] args = pendingPreviewArgs;
        hidePreview();
        inputField.setText("");
        if (previewRunListener != null) {
            previewRunListener.onPreviewRun(args);
        }
    }

    // ------------------------------------------------------------------
    // Output
    // ------------------------------------------------------------------

    /** Appends one line (plus newline) with ANSI / keyword styling. */
    public void appendLine(final String line) {
        append(line == null ? "" : line);
        append("\n");
    }

    /** Appends raw text, splitting it into lines for styling. */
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
        String normalised = text.replace("\r\n", "\n");
        String[] lines = normalised.split("\n", -1);
        for (int i = 0; i < lines.length; i++) {
            String line = lines[i];
            // CR-overwrite approximation (no PTY): a progress line that
            // rewrites itself keeps only the text after the last \r.
            int cr = line.lastIndexOf('\r');
            if (cr >= 0) {
                line = line.substring(cr + 1);
            }
            List<AnsiParser.Segment> segments = AnsiParser.parse(line);
            boolean hasAnsi = false;
            for (AnsiParser.Segment s : segments) {
                if (s.fgColor != AnsiParser.NO_COLOR || s.bold) {
                    hasAnsi = true;
                    break;
                }
            }
            if (hasAnsi) {
                for (AnsiParser.Segment s : segments) {
                    int start = styled.length();
                    styled.append(s.text);
                    if (s.fgColor != AnsiParser.NO_COLOR) {
                        styled.setSpan(new ForegroundColorSpan(s.fgColor),
                                start, styled.length(),
                                Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                    if (s.bold) {
                        styled.setSpan(new StyleSpan(Typeface.BOLD),
                                start, styled.length(),
                                Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                }
            } else {
                int start = styled.length();
                styled.append(line);
                int color = colorForLine(line);
                if (color != COLOR_TEXT) {
                    styled.setSpan(new ForegroundColorSpan(color), start,
                            styled.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
                }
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

    /** Current log contents as plain text (ANSI stripped). */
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
        if (line.startsWith("$ ") || line.startsWith("~/")) {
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

    // ------------------------------------------------------------------
    // Input: submit, history, Tab completion, extra keys
    // ------------------------------------------------------------------

    private void submitInput() {
        String line = inputField.getText().toString();
        // Enter on an empty line with a preview showing runs the preview.
        if (line.trim().isEmpty() && pendingPreviewArgs != null) {
            runPreview();
            return;
        }
        inputField.setText("");
        historyPos = -1;
        if (pendingPreviewArgs != null) {
            hidePreview();
        }
        if (!line.trim().isEmpty()) {
            addToHistory(line.trim());
        }
        if (commandListener != null) {
            commandListener.onCommand(line);
        }
    }

    /** Up/down recall. direction -1 = older, +1 = newer. */
    private void recallHistory(int direction) {
        if (history.isEmpty()) {
            return;
        }
        if (historyPos == -1) {
            if (direction > 0) {
                return; // already at the fresh line
            }
            historyDraft = inputField.getText().toString();
            historyPos = history.size() - 1;
        } else {
            historyPos += direction;
            if (historyPos < 0) {
                historyPos = 0;
                return;
            }
            if (historyPos >= history.size()) {
                historyPos = -1;
                inputField.setText(historyDraft);
                inputField.setSelection(inputField.length());
                return;
            }
        }
        inputField.setText(history.get(historyPos));
        inputField.setSelection(inputField.length());
    }

    private void addToHistory(String line) {
        if (!history.isEmpty() && history.get(history.size() - 1).equals(line)) {
            return;
        }
        history.add(line);
        while (history.size() > MAX_HISTORY) {
            history.remove(0);
        }
        saveHistory();
    }

    private void loadHistory() {
        history.clear();
        historyPos = -1;
        if (workDir == null) {
            return;
        }
        String saved = prefs().getString(HISTORY_KEY_PREFIX + workDir.getAbsolutePath(), "");
        if (saved.isEmpty()) {
            return;
        }
        for (String item : saved.split(HISTORY_SEPARATOR, -1)) {
            if (!item.isEmpty()) {
                history.add(item);
            }
        }
    }

    private void saveHistory() {
        if (workDir == null) {
            return;
        }
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < history.size(); i++) {
            if (i > 0) {
                out.append(HISTORY_SEPARATOR);
            }
            out.append(history.get(i));
        }
        prefs().edit().putString(HISTORY_KEY_PREFIX + workDir.getAbsolutePath(),
                out.toString()).apply();
    }

    private SharedPreferences prefs() {
        return getContext().getSharedPreferences(AppSettings.PREFS_NAME,
                Context.MODE_PRIVATE);
    }

    /**
     * Tab completion for the word at the cursor: command names for the
     * first word, file names in the project dir after that. One match
     * completes it; several complete the shared prefix and list the
     * candidates; none does nothing.
     */
    private void completeCurrentWord() {
        Editable editable = inputField.getText();
        if (editable == null) {
            return;
        }
        int cursor = Math.max(0, Math.min(inputField.getSelectionStart(),
                editable.length()));
        int wordStart = cursor;
        while (wordStart > 0 && editable.charAt(wordStart - 1) != ' ') {
            wordStart--;
        }
        String word = editable.subSequence(wordStart, cursor).toString();
        if (word.isEmpty()) {
            return;
        }
        boolean firstWord = editable.subSequence(0, wordStart).toString().trim().isEmpty();
        List<String> candidates = new ArrayList<>();
        if (firstWord) {
            for (String name : CliBridge.getCommandNames(getContext())) {
                if (!CliBridge.isDisabledInApp(name) && name.startsWith(word)) {
                    candidates.add(name);
                }
            }
        } else if (workDir != null) {
            String[] files = workDir.list();
            if (files != null) {
                for (String file : files) {
                    if (file.startsWith(word)) {
                        candidates.add(file);
                    }
                }
            }
        }
        if (candidates.isEmpty()) {
            return;
        }
        if (candidates.size() == 1) {
            replaceWord(wordStart, cursor, candidates.get(0));
            return;
        }
        String prefix = commonPrefix(candidates);
        if (prefix.length() > word.length()) {
            replaceWord(wordStart, cursor, prefix);
        }
        appendLine(joinWithSpaces(candidates));
    }

    private void replaceWord(int start, int end, String replacement) {
        Editable editable = inputField.getText();
        if (editable == null) {
            return;
        }
        editable.replace(start, end, replacement);
        inputField.setSelection(start + replacement.length());
    }

    private static String commonPrefix(List<String> words) {
        String prefix = words.get(0);
        for (int i = 1; i < words.size(); i++) {
            String word = words.get(i);
            int len = Math.min(prefix.length(), word.length());
            int j = 0;
            while (j < len && prefix.charAt(j) == word.charAt(j)) {
                j++;
            }
            prefix = prefix.substring(0, j);
            if (prefix.isEmpty()) {
                break;
            }
        }
        return prefix;
    }

    private static String joinWithSpaces(List<String> words) {
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < words.size(); i++) {
            if (i > 0) {
                out.append("  ");
            }
            out.append(words.get(i));
        }
        return out.toString();
    }

    private void onExtraKey(String key) {
        if (AppSettings.getHaptics(getContext())) {
            inputField.performHapticFeedback(
                    android.view.HapticFeedbackConstants.KEYBOARD_TAP);
        }
        inputField.requestFocus();
        switch (key) {
            case "Tab":
                completeCurrentWord();
                break;
            case "↑":
                recallHistory(-1);
                break;
            case "↓":
                recallHistory(1);
                break;
            case "←": {
                int pos = Math.max(0, inputField.getSelectionStart() - 1);
                inputField.setSelection(pos);
                break;
            }
            case "→": {
                int pos = Math.min(inputField.length(),
                        inputField.getSelectionEnd() + 1);
                inputField.setSelection(pos);
                break;
            }
            case "Ctrl+C":
                if (interruptListener != null) {
                    interruptListener.onInterrupt();
                }
                break;
            default:
                insertAtCursor(key);
                break;
        }
    }

    /** Inserts text at the cursor (replacing any selection). */
    private void insertAtCursor(String text) {
        Editable editable = inputField.getText();
        if (editable == null) {
            return;
        }
        int start = inputField.getSelectionStart();
        int end = inputField.getSelectionEnd();
        if (start < 0) {
            start = end = editable.length();
        }
        editable.replace(Math.min(start, end), Math.max(start, end), text);
        inputField.setSelection(Math.min(start, end) + text.length());
    }
}
