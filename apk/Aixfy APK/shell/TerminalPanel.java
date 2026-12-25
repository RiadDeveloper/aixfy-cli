package com.riaddeveloper.aixfy;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.InputType;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.ForegroundColorSpan;
import android.text.style.StyleSpan;
import android.view.Gravity;
import android.view.KeyEvent;
import android.view.MotionEvent;
import android.view.View;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.InputConnection;
import android.view.inputmethod.InputConnectionWrapper;
import android.view.inputmethod.InputMethodManager;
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
 * The editor's terminal panel: a real bash (PTY) under the code
 * editor, Termux-style but fully inside the app. The play-icon
 * build box is untouched — this panel is separate.
 *
 * <p>Typing goes straight into the terminal surface, like a real
 * terminal: there is no separate input box. Every keystroke is
 * forwarded to the PTY as typed and bash echoes it back, so
 * history (up/down), Tab completion, Ctrl+C and line editing are
 * bash's own. The extra-keys row sends the keys a phone keyboard
 * lacks. Output renders ANSI colours via {@link AnsiParser};
 * carriage returns rewrite the current line and backspaces erase,
 * so readline redraws and progress bars look right; other
 * cursor-addressing sequences are stripped (full-screen TUIs are
 * approximate).
 *
 * <p>Sessions survive the panel closing: hiding the panel only
 * hides the view — shells keep running and output keeps
 * buffering, and re-opening lands back in the same session at
 * the bottom. The pill on top drags the panel taller/shorter
 * (the activity owns the container height and remembers it).</p>
 */
final class TerminalPanel extends LinearLayout {

    private static final int MAX_SESSIONS = 4;
    private static final int MAX_OUTPUT_CHARS = 200_000;
    private static final int BG = 0xFF141218;
    private static final int FG = 0xFFE6E0E9;
    private static final int ACCENT = 0xFFB39DDB;
    private static final int CHIP_BG = 0xFF2A2733;
    private static final int CHIP_ACTIVE_BG = 0xFF4527A0;
    private static final int DRAG_PILL = 0xFF79747E;

    /** Drag on the top pill; dy is measured from the drag start. */
    interface ResizeListener {
        void onDragStart();
        void onDrag(float dyFromStart);
        void onDragEnd();
    }

    private static final class Session {
        ShellSession shell;
        ScrollView scroll;
        TerminalSurface output;
        Button chip;
        boolean exited;
    }

    private final File projectDir;
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final List<Session> sessions = new ArrayList<>();
    private Session active;
    private LinearLayout chipRow;
    private LinearLayout outputHost;
    private ResizeListener resizeListener;
    private boolean started;

    TerminalPanel(Context ctx, File projectDir) {
        super(ctx);
        this.projectDir = projectDir;
        setOrientation(VERTICAL);
        setBackgroundColor(BG);
        buildDragHandle(ctx);
        buildHeader(ctx);
        outputHost = new LinearLayout(ctx);
        outputHost.setOrientation(VERTICAL);
        addView(outputHost, new LayoutParams(
                LayoutParams.MATCH_PARENT, 0, 1f));
        buildExtraKeys(ctx);
    }

    void setResizeListener(ResizeListener listener) {
        resizeListener = listener;
    }

    // ------------------------------------------------------------------
    // Layout
    // ------------------------------------------------------------------

    /** Pill on top: pull up to grow the panel, down to shrink. */
    private void buildDragHandle(Context ctx) {
        LinearLayout handle = new LinearLayout(ctx);
        handle.setOrientation(HORIZONTAL);
        handle.setGravity(Gravity.CENTER);
        handle.setContentDescription(
                "Drag to resize the terminal panel");
        View pill = new View(ctx);
        pill.setBackgroundColor(DRAG_PILL);
        handle.addView(pill, new LayoutParams(dp(48), dp(5)));
        handle.setOnTouchListener(new OnTouchListener() {
            private float startY;

            @Override
            public boolean onTouch(View v, MotionEvent event) {
                if (resizeListener == null) {
                    return false;
                }
                switch (event.getActionMasked()) {
                    case MotionEvent.ACTION_DOWN:
                        startY = event.getRawY();
                        resizeListener.onDragStart();
                        return true;
                    case MotionEvent.ACTION_MOVE:
                        resizeListener.onDrag(event.getRawY() - startY);
                        return true;
                    case MotionEvent.ACTION_UP:
                    case MotionEvent.ACTION_CANCEL:
                        resizeListener.onDragEnd();
                        v.performClick();
                        return true;
                    default:
                        return false;
                }
            }
        });
        addView(handle, new LayoutParams(LayoutParams.MATCH_PARENT, dp(22)));
    }

    private void buildHeader(Context ctx) {
        LinearLayout header = new LinearLayout(ctx);
        header.setOrientation(HORIZONTAL);
        header.setGravity(Gravity.CENTER_VERTICAL);
        header.setPadding(dp(10), dp(2), dp(6), dp(4));

        TextView title = new TextView(ctx);
        title.setText("Terminal");
        title.setTextColor(FG);
        title.setTextSize(13);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        header.addView(title);

        HorizontalScrollView chipScroll = new HorizontalScrollView(ctx);
        chipScroll.setHorizontalScrollBarEnabled(false);
        chipRow = new LinearLayout(ctx);
        chipRow.setOrientation(HORIZONTAL);
        chipRow.setPadding(dp(8), 0, dp(4), 0);
        chipScroll.addView(chipRow);
        header.addView(chipScroll, new LayoutParams(0,
                LayoutParams.WRAP_CONTENT, 1f));

        header.addView(headerButton(ctx, "+", new OnClickListener() {
            @Override
            public void onClick(View v) {
                newSession();
            }
        }));
        header.addView(headerButton(ctx, "Clear", new OnClickListener() {
            @Override
            public void onClick(View v) {
                if (active != null) {
                    active.output.setText("");
                    if (!active.exited && active.shell != null) {
                        // Ctrl+L: readline clears and redraws the
                        // prompt (with any half-typed line) instead
                        // of leaving a blank screen with no prompt.
                        // A newline would execute that half-typed
                        // line, so it is never sent here.
                        active.shell.write("\u000c");
                    }
                    focusSurface(active);
                }
            }
        }));
        addView(header, new LayoutParams(LayoutParams.MATCH_PARENT,
                LayoutParams.WRAP_CONTENT));
    }

    private Button headerButton(Context ctx, String text,
                                OnClickListener listener) {
        Button b = new Button(ctx);
        b.setText(text);
        b.setTextColor(ACCENT);
        b.setTextSize(12);
        b.setBackgroundColor(Color.TRANSPARENT);
        b.setMinWidth(0);
        b.setMinimumWidth(0);
        b.setPadding(dp(8), dp(2), dp(8), dp(2));
        b.setOnClickListener(listener);
        return b;
    }

    private void buildExtraKeys(Context ctx) {
        LinearLayout row = new LinearLayout(ctx);
        row.setOrientation(HORIZONTAL);
        row.setPadding(dp(6), dp(2), dp(6), dp(6));
        row.addView(extraKey(ctx, "Ctrl+C", "\u0003"));
        row.addView(extraKey(ctx, "Tab", "\t"));
        row.addView(extraKey(ctx, "↑", "\u001b[A"));
        row.addView(extraKey(ctx, "↓", "\u001b[B"));
        row.addView(extraKey(ctx, "Esc", "\u001b"));
        row.addView(extraKey(ctx, "Ctrl+D", "\u0004"));
        addView(row, new LayoutParams(LayoutParams.MATCH_PARENT,
                LayoutParams.WRAP_CONTENT));
    }

    private Button extraKey(Context ctx, final String label,
                            final String send) {
        Button b = new Button(ctx);
        b.setText(label);
        b.setTextColor(FG);
        b.setTextSize(11);
        b.setTypeface(Typeface.MONOSPACE);
        b.setBackgroundColor(CHIP_BG);
        b.setMinWidth(0);
        b.setMinimumWidth(0);
        LayoutParams lp = new LayoutParams(0, dp(30), 1f);
        lp.setMargins(dp(2), 0, dp(2), 0);
        b.setLayoutParams(lp);
        b.setPadding(0, 0, 0, 0);
        b.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                if (active != null && active.shell != null) {
                    active.shell.write(send);
                    // The button took focus; typing belongs in
                    // the terminal, so hand it straight back.
                    focusSurface(active);
                }
            }
        });
        return b;
    }

    // ------------------------------------------------------------------
    // Sessions
    // ------------------------------------------------------------------

    /**
     * Panel shown: start the first session once, then keep it.
     * Closing and re-opening the panel never restarts a shell —
     * the same session, scrollback and running command are
     * still there, scrolled to the bottom and ready to type.
     */
    void ensureStarted() {
        if (!started) {
            started = true;
            newSession();
        } else if (active != null) {
            scrollToBottom(active);
            focusSurface(active);
        } else {
            // Every session was closed after exiting.
            newSession();
        }
    }

    /** Panel hidden: keyboard away, sessions keep running. */
    void onPanelHidden() {
        if (active != null) {
            InputMethodManager imm = (InputMethodManager) getContext()
                    .getSystemService(Context.INPUT_METHOD_SERVICE);
            if (imm != null) {
                imm.hideSoftInputFromWindow(
                        active.output.getWindowToken(), 0);
            }
        }
    }

    private void newSession() {
        // The cap counts live shells only: an exited session
        // kept for its scrollback never blocks a new one.
        int alive = 0;
        for (Session other : sessions) {
            if (!other.exited) {
                alive++;
            }
        }
        if (alive >= MAX_SESSIONS) {
            if (active != null) {
                appendText(active, "[max " + MAX_SESSIONS
                        + " live sessions — exit one first]\n");
            }
            return;
        }
        final Session s = new Session();
        Context ctx = getContext();
        s.output = new TerminalSurface(ctx);
        s.output.setTextColor(FG);
        s.output.setTypeface(Typeface.MONOSPACE);
        s.output.setTextSize(12);
        s.output.setBackgroundColor(Color.TRANSPARENT);
        s.output.setPadding(dp(10), dp(6), dp(10), dp(6));
        s.output.setGravity(Gravity.TOP | Gravity.START);
        // A fresh session has two lines of text; the surface
        // still fills the panel so tapping anywhere types.
        s.output.setMinHeight(dp(240));
        s.output.setTypingListener(new TerminalSurface.TypingListener() {
            @Override
            public void onTyped(String text) {
                if (s.shell != null) {
                    s.shell.write(text);
                }
            }
        });
        s.scroll = new ScrollView(ctx);
        s.scroll.addView(s.output, new ScrollView.LayoutParams(
                ScrollView.LayoutParams.MATCH_PARENT,
                ScrollView.LayoutParams.WRAP_CONTENT));
        s.scroll.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                focusSurface(s);
            }
        });
        outputHost.addView(s.scroll, new LayoutParams(
                LayoutParams.MATCH_PARENT, LayoutParams.MATCH_PARENT));

        s.chip = new Button(ctx);
        s.chip.setText(String.valueOf(sessions.size() + 1));
        s.chip.setTextColor(FG);
        s.chip.setTextSize(12);
        s.chip.setMinWidth(0);
        s.chip.setMinimumWidth(0);
        LayoutParams chipLp = new LayoutParams(dp(36), dp(28));
        chipLp.setMargins(dp(2), 0, dp(2), 0);
        s.chip.setLayoutParams(chipLp);
        s.chip.setPadding(0, 0, 0, 0);
        s.chip.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                activate(s);
                focusSurface(s);
            }
        });
        s.chip.setOnLongClickListener(new OnLongClickListener() {
            @Override
            public boolean onLongClick(View v) {
                // An exited session can be closed and removed;
                // a live one is closed by typing exit, so a
                // long-press never kills a running command.
                if (s.exited) {
                    closeSession(s);
                    return true;
                }
                appendText(s, "[session is still running — "
                        + "type exit to close it]\n");
                return true;
            }
        });
        chipRow.addView(s.chip);
        sessions.add(s);
        activate(s);

        s.shell = new ShellSession(ctx, projectDir,
                new ShellSession.Listener() {
                    @Override
                    public void onOutput(final String text) {
                        ui.post(new Runnable() {
                            @Override
                            public void run() {
                                appendText(s, text);
                            }
                        });
                    }

                    @Override
                    public void onExit(final int code) {
                        ui.post(new Runnable() {
                            @Override
                            public void run() {
                                s.exited = true;
                                s.chip.setTextColor(ACCENT);
                                appendText(s, "\n[session exited: "
                                        + code + " — tap + for a new one, "
                                        + "long-press its tab to close it]\n");
                            }
                        });
                    }
                });
        s.shell.start();
        focusSurface(s);
    }

    /** Removes an exited session: views, chip and scrollback. */
    private void closeSession(Session s) {
        if (!s.exited) {
            return;
        }
        if (s.shell != null) {
            s.shell.close();
        }
        sessions.remove(s);
        outputHost.removeView(s.scroll);
        chipRow.removeView(s.chip);
        // Renumber the remaining tabs so they stay 1..n.
        for (int i = 0; i < sessions.size(); i++) {
            sessions.get(i).chip.setText(String.valueOf(i + 1));
        }
        if (active == s) {
            active = null;
            if (!sessions.isEmpty()) {
                Session next = sessions.get(sessions.size() - 1);
                activate(next);
                focusSurface(next);
            }
        }
    }

    private void activate(Session s) {
        active = s;
        for (Session other : sessions) {
            other.scroll.setVisibility(other == s ? VISIBLE : GONE);
            other.chip.setBackgroundColor(
                    other == s ? CHIP_ACTIVE_BG : CHIP_BG);
        }
        scrollToBottom(s);
    }

    /** Focus the surface, cursor at the end, keyboard up. */
    private void focusSurface(final Session s) {
        s.output.post(new Runnable() {
            @Override
            public void run() {
                if (s.output.requestFocus()) {
                    s.output.setSelection(s.output.getText().length());
                    InputMethodManager imm = (InputMethodManager)
                            getContext().getSystemService(
                                    Context.INPUT_METHOD_SERVICE);
                    if (imm != null) {
                        imm.showSoftInput(s.output,
                                InputMethodManager.SHOW_IMPLICIT);
                    }
                }
            }
        });
    }

    // ------------------------------------------------------------------
    // Output
    // ------------------------------------------------------------------

    private void appendText(Session s, String raw) {
        String text = raw.replace("\r\n", "\n");
        SpannableStringBuilder sb = new SpannableStringBuilder(
                s.output.getText());
        for (AnsiParser.Segment seg : AnsiParser.parse(text)) {
            appendSegment(sb, seg);
        }
        if (sb.length() > MAX_OUTPUT_CHARS) {
            sb.delete(0, sb.length() - MAX_OUTPUT_CHARS);
        }
        s.output.setText(sb, TextView.BufferType.SPANNABLE);
        if (s.output.hasFocus()) {
            s.output.setSelection(sb.length());
        }
        if (s == active) {
            scrollToBottom(s);
        }
    }

    /**
     * Appends one styled run, honouring the control characters a
     * real terminal would: {@code \r} rewrites the current line
     * (readline redraws, progress bars), {@code \b} erases the
     * last character (backspace echo), bell and other controls
     * are dropped. Plain runs append in one go.
     */
    private void appendSegment(SpannableStringBuilder sb,
                               AnsiParser.Segment seg) {
        String text = seg.text;
        if (text.indexOf('\r') < 0 && text.indexOf('\b') < 0) {
            appendStyled(sb, text, seg);
            return;
        }
        StringBuilder run = new StringBuilder();
        for (int i = 0; i < text.length(); i++) {
            char c = text.charAt(i);
            if (c == '\r') {
                appendStyled(sb, run.toString(), seg);
                run.setLength(0);
                int lineStart = sb.length();
                while (lineStart > 0
                        && sb.charAt(lineStart - 1) != '\n') {
                    lineStart--;
                }
                sb.delete(lineStart, sb.length());
            } else if (c == '\b') {
                appendStyled(sb, run.toString(), seg);
                run.setLength(0);
                if (sb.length() > 0
                        && sb.charAt(sb.length() - 1) != '\n') {
                    sb.delete(sb.length() - 1, sb.length());
                }
            } else if (c == '\u0007' || (c < 0x20 && c != '\n'
                    && c != '\t')) {
                // Bell / stray controls: never rendered.
            } else {
                run.append(c);
            }
        }
        appendStyled(sb, run.toString(), seg);
    }

    private void appendStyled(SpannableStringBuilder sb, String text,
                              AnsiParser.Segment seg) {
        if (text.isEmpty()) {
            return;
        }
        int start = sb.length();
        sb.append(text);
        if (seg.fgColor != AnsiParser.NO_COLOR) {
            sb.setSpan(new ForegroundColorSpan(seg.fgColor), start,
                    sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
        if (seg.bold) {
            sb.setSpan(new StyleSpan(Typeface.BOLD), start,
                    sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
    }

    private void scrollToBottom(final Session s) {
        s.scroll.post(new Runnable() {
            @Override
            public void run() {
                s.scroll.fullScroll(ScrollView.FOCUS_DOWN);
            }
        });
    }

    /** Editor is going away: stop every shell. */
    void destroy() {
        for (Session s : sessions) {
            if (s.shell != null) {
                s.shell.close();
            }
        }
        sessions.clear();
        active = null;
        started = false;
    }

    private int dp(int value) {
        return Math.round(value
                * getResources().getDisplayMetrics().density);
    }

    /**
     * The terminal surface itself: an EditText whose buffer is
     * only ever written by shell output. Typed text never lands
     * in the buffer — the input connection and key handling
     * forward every keystroke to the PTY, and bash's echo is
     * what appears, exactly like a real terminal. The visible-
     * password input type keeps phone keyboards from composing,
     * autocorrecting or suggesting, so keys arrive one by one.
     * Long-press selection and copy still work on the output;
     * paste forwards the clipboard to the shell instead of
     * editing the buffer.
     */
    static final class TerminalSurface extends EditText {

        interface TypingListener {
            void onTyped(String text);
        }

        private TypingListener typingListener;

        TerminalSurface(Context ctx) {
            super(ctx);
            setFocusable(true);
            setFocusableInTouchMode(true);
            setCursorVisible(true);
            setInputType(InputType.TYPE_CLASS_TEXT
                    | InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD
                    | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
            setImeOptions(EditorInfo.IME_FLAG_NO_EXTRACT_UI
                    | EditorInfo.IME_FLAG_NO_FULLSCREEN);
        }

        void setTypingListener(TypingListener listener) {
            typingListener = listener;
        }

        private void typed(String text) {
            if (typingListener != null && text != null
                    && !text.isEmpty()) {
                typingListener.onTyped(text);
            }
        }

        @Override
        public InputConnection onCreateInputConnection(
                EditorInfo outAttrs) {
            InputConnection base = super.onCreateInputConnection(outAttrs);
            if (base == null) {
                return null;
            }
            outAttrs.imeOptions |= EditorInfo.IME_FLAG_NO_EXTRACT_UI
                    | EditorInfo.IME_FLAG_NO_FULLSCREEN;
            outAttrs.inputType = InputType.TYPE_CLASS_TEXT
                    | InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD
                    | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS;
            return new InputConnectionWrapper(base, true) {
                // Some keyboards still compose despite the input
                // type; forward only the diff so nothing doubles.
                private String composing = "";

                private void sendDiff(String next) {
                    int common = 0;
                    while (common < composing.length()
                            && common < next.length()
                            && composing.charAt(common)
                                    == next.charAt(common)) {
                        common++;
                    }
                    StringBuilder send = new StringBuilder();
                    for (int i = common; i < composing.length(); i++) {
                        send.append('\u007f');
                    }
                    send.append(next.substring(common));
                    typed(send.toString());
                    composing = next;
                }

                @Override
                public boolean commitText(CharSequence text,
                                          int newCursorPosition) {
                    String committed = text == null ? "" : text.toString();
                    if (!composing.isEmpty()) {
                        sendDiff(committed);
                        composing = "";
                    } else {
                        typed(committed);
                    }
                    return true;
                }

                @Override
                public boolean setComposingText(CharSequence text,
                                                int newCursorPosition) {
                    sendDiff(text == null ? "" : text.toString());
                    return true;
                }

                @Override
                public boolean finishComposingText() {
                    composing = "";
                    return true;
                }

                @Override
                public boolean deleteSurroundingText(int beforeLength,
                                                     int afterLength) {
                    StringBuilder send = new StringBuilder();
                    for (int i = 0; i < beforeLength; i++) {
                        send.append('\u007f');
                    }
                    for (int i = 0; i < afterLength; i++) {
                        send.append("\u001b[3~");
                    }
                    typed(send.toString());
                    return true;
                }

                @Override
                public boolean sendKeyEvent(KeyEvent event) {
                    if (event.getAction() == KeyEvent.ACTION_DOWN
                            && handleKey(event)) {
                        return true;
                    }
                    return super.sendKeyEvent(event);
                }

                @Override
                public boolean performContextMenuAction(int id) {
                    return onTextContextMenuItem(id);
                }

                @Override
                public boolean performPrivateCommand(String action,
                                                     Bundle data) {
                    return true;
                }
            };
        }

        @Override
        public boolean onKeyDown(int keyCode, KeyEvent event) {
            if (handleKey(event)) {
                return true;
            }
            return super.onKeyDown(keyCode, event);
        }

        @Override
        public boolean onTextContextMenuItem(int id) {
            if (id == android.R.id.paste) {
                ClipboardManager clipboard = (ClipboardManager)
                        getContext().getSystemService(
                                Context.CLIPBOARD_SERVICE);
                if (clipboard != null && clipboard.hasPrimaryClip()) {
                    ClipData clip = clipboard.getPrimaryClip();
                    if (clip != null && clip.getItemCount() > 0) {
                        CharSequence text = clip.getItemAt(0)
                                .coerceToText(getContext());
                        if (text != null) {
                            typed(text.toString());
                        }
                    }
                }
                return true;
            }
            if (id == android.R.id.cut) {
                // Output is not editable; cut would corrupt it.
                return true;
            }
            return super.onTextContextMenuItem(id);
        }

        /** One key to the PTY, terminal-style. True when handled. */
        private boolean handleKey(KeyEvent event) {
            switch (event.getKeyCode()) {
                case KeyEvent.KEYCODE_ENTER:
                case KeyEvent.KEYCODE_NUMPAD_ENTER:
                    typed("\n");
                    return true;
                case KeyEvent.KEYCODE_DEL:
                    typed("\u007f");
                    return true;
                case KeyEvent.KEYCODE_FORWARD_DEL:
                    typed("\u001b[3~");
                    return true;
                case KeyEvent.KEYCODE_TAB:
                    typed("\t");
                    return true;
                case KeyEvent.KEYCODE_DPAD_UP:
                    typed("\u001b[A");
                    return true;
                case KeyEvent.KEYCODE_DPAD_DOWN:
                    typed("\u001b[B");
                    return true;
                case KeyEvent.KEYCODE_DPAD_RIGHT:
                    typed("\u001b[C");
                    return true;
                case KeyEvent.KEYCODE_DPAD_LEFT:
                    typed("\u001b[D");
                    return true;
                case KeyEvent.KEYCODE_MOVE_HOME:
                    typed("\u001b[H");
                    return true;
                case KeyEvent.KEYCODE_MOVE_END:
                    typed("\u001b[F");
                    return true;
                case KeyEvent.KEYCODE_PAGE_UP:
                    typed("\u001b[5~");
                    return true;
                case KeyEvent.KEYCODE_PAGE_DOWN:
                    typed("\u001b[6~");
                    return true;
                case KeyEvent.KEYCODE_ESCAPE:
                    typed("\u001b");
                    return true;
                default:
                    break;
            }
            if (event.isCtrlPressed()) {
                int code = event.getKeyCode();
                if (code >= KeyEvent.KEYCODE_A
                        && code <= KeyEvent.KEYCODE_Z) {
                    typed(String.valueOf(
                            (char) (code - KeyEvent.KEYCODE_A + 1)));
                    return true;
                }
            }
            int unicode = event.getUnicodeChar(event.getMetaState());
            if (unicode != 0) {
                typed(String.valueOf((char) unicode));
                return true;
            }
            return false;
        }
    }
}
