package com.riaddeveloper.aixfy;

import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.os.Handler;
import android.os.Looper;
import android.text.SpannableStringBuilder;
import android.text.Spanned;
import android.text.style.ForegroundColorSpan;
import android.text.style.StyleSpan;
import android.view.Gravity;
import android.view.KeyEvent;
import android.view.View;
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
 * The editor's terminal panel: a real bash (PTY) under the code
 * editor, Termux-style but fully inside the app. The play-icon
 * build box is untouched — this panel is separate.
 *
 * <p>Multiple sessions (tabs, max {@link #MAX_SESSIONS}), each its
 * own bash process and scrollback. Line input with history
 * (up/down keys and the extra-keys row), Ctrl+C interrupts the
 * foreground command through the PTY, Tab sends a real tab for
 * bash completion. Output renders ANSI colours via
 * {@link AnsiParser}; cursor-addressing sequences are stripped
 * (this is a log-style surface, not a full VT emulator — plain
 * commands, pipes and colours are perfect, full-screen TUIs are
 * approximate).
 */
final class TerminalPanel extends LinearLayout {

    private static final int MAX_SESSIONS = 4;
    private static final int MAX_OUTPUT_CHARS = 200_000;
    private static final int BG = 0xFF141218;
    private static final int FG = 0xFFE6E0E9;
    private static final int ACCENT = 0xFFB39DDB;
    private static final int CHIP_BG = 0xFF2A2733;
    private static final int CHIP_ACTIVE_BG = 0xFF4527A0;

    private static final class Session {
        ShellSession shell;
        ScrollView scroll;
        TextView output;
        Button chip;
        final List<String> history = new ArrayList<>();
        int historyIndex = -1;
        boolean exited;
    }

    private final File projectDir;
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final List<Session> sessions = new ArrayList<>();
    private Session active;
    private LinearLayout chipRow;
    private LinearLayout outputHost;
    private EditText input;
    private boolean started;

    TerminalPanel(Context ctx, File projectDir) {
        super(ctx);
        this.projectDir = projectDir;
        setOrientation(VERTICAL);
        setBackgroundColor(BG);
        buildHeader(ctx);
        outputHost = new LinearLayout(ctx);
        outputHost.setOrientation(VERTICAL);
        addView(outputHost, new LayoutParams(
                LayoutParams.MATCH_PARENT, 0, 1f));
        buildExtraKeys(ctx);
        buildInputRow(ctx);
    }

    // ------------------------------------------------------------------
    // Layout
    // ------------------------------------------------------------------

    private void buildHeader(Context ctx) {
        LinearLayout header = new LinearLayout(ctx);
        header.setOrientation(HORIZONTAL);
        header.setGravity(Gravity.CENTER_VERTICAL);
        header.setPadding(dp(10), dp(4), dp(6), dp(4));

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
        row.setPadding(dp(6), dp(2), dp(6), 0);
        row.addView(extraKey(ctx, "Ctrl+C", "\u0003"));
        row.addView(extraKey(ctx, "Tab", "\t"));
        row.addView(extraKey(ctx, "↑", null));
        row.addView(extraKey(ctx, "↓", null));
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
                if (active == null) {
                    return;
                }
                if ("↑".equals(label)) {
                    recallHistory(-1);
                } else if ("↓".equals(label)) {
                    recallHistory(1);
                } else if (send != null && active.shell != null) {
                    active.shell.write(send);
                }
            }
        });
        return b;
    }

    private void buildInputRow(Context ctx) {
        LinearLayout row = new LinearLayout(ctx);
        row.setOrientation(HORIZONTAL);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(dp(8), dp(4), dp(6), dp(6));

        TextView prompt = new TextView(ctx);
        prompt.setText("$");
        prompt.setTextColor(ACCENT);
        prompt.setTypeface(Typeface.MONOSPACE);
        prompt.setTextSize(14);
        row.addView(prompt);

        input = new EditText(ctx);
        input.setHint("command…");
        input.setHintTextColor(0xFF8A8496);
        input.setTextColor(FG);
        input.setTypeface(Typeface.MONOSPACE);
        input.setTextSize(13);
        input.setSingleLine(true);
        input.setBackgroundColor(0xFF211F26);
        input.setPadding(dp(8), dp(6), dp(8), dp(6));
        input.setImeOptions(EditorInfo.IME_ACTION_SEND);
        input.setOnEditorActionListener(
                new TextView.OnEditorActionListener() {
                    @Override
                    public boolean onEditorAction(TextView v, int actionId,
                                                  KeyEvent event) {
                        sendInput();
                        return true;
                    }
                });
        input.setOnKeyListener(new OnKeyListener() {
            @Override
            public boolean onKey(View v, int keyCode, KeyEvent event) {
                if (event.getAction() != KeyEvent.ACTION_DOWN) {
                    return false;
                }
                if (keyCode == KeyEvent.KEYCODE_ENTER) {
                    sendInput();
                    return true;
                }
                if (keyCode == KeyEvent.KEYCODE_DPAD_UP) {
                    recallHistory(-1);
                    return true;
                }
                if (keyCode == KeyEvent.KEYCODE_DPAD_DOWN) {
                    recallHistory(1);
                    return true;
                }
                if (keyCode == KeyEvent.KEYCODE_TAB) {
                    // Real tab to bash: completion happens in the
                    // shell; the typed line goes first so bash
                    // completes what is on screen.
                    if (active != null && active.shell != null) {
                        active.shell.write(input.getText().toString() + "\t");
                        input.setText("");
                    }
                    return true;
                }
                return false;
            }
        });
        row.addView(input, new LayoutParams(0,
                LayoutParams.WRAP_CONTENT, 1f));

        Button send = new Button(ctx);
        send.setText("↵");
        send.setTextColor(ACCENT);
        send.setTextSize(16);
        send.setBackgroundColor(Color.TRANSPARENT);
        send.setMinWidth(0);
        send.setMinimumWidth(0);
        send.setOnClickListener(new OnClickListener() {
            @Override
            public void onClick(View v) {
                sendInput();
            }
        });
        row.addView(send);
        addView(row, new LayoutParams(LayoutParams.MATCH_PARENT,
                LayoutParams.WRAP_CONTENT));
    }

    // ------------------------------------------------------------------
    // Sessions
    // ------------------------------------------------------------------

    /** First show: start the first session. Later shows keep it. */
    void ensureStarted() {
        if (!started) {
            started = true;
            newSession();
        }
        input.requestFocus();
    }

    private void newSession() {
        if (sessions.size() >= MAX_SESSIONS) {
            if (active != null) {
                appendText(active, "[max " + MAX_SESSIONS
                        + " sessions — close one with exit]\n");
            }
            return;
        }
        final Session s = new Session();
        Context ctx = getContext();
        s.output = new TextView(ctx);
        s.output.setTextColor(FG);
        s.output.setTypeface(Typeface.MONOSPACE);
        s.output.setTextSize(12);
        s.output.setTextIsSelectable(true);
        s.output.setPadding(dp(10), dp(6), dp(10), dp(6));
        s.scroll = new ScrollView(ctx);
        s.scroll.addView(s.output, new ScrollView.LayoutParams(
                ScrollView.LayoutParams.MATCH_PARENT,
                ScrollView.LayoutParams.WRAP_CONTENT));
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
                                appendText(s, "\n[session exited: "
                                        + code + " — tap + for a new one]\n");
                            }
                        });
                    }
                });
        s.shell.start();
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

    private void sendInput() {
        if (active == null || active.shell == null) {
            return;
        }
        String line = input.getText().toString();
        input.setText("");
        if (!line.trim().isEmpty()) {
            active.history.add(line);
            active.historyIndex = active.history.size();
        }
        active.shell.write(line + "\n");
    }

    private void recallHistory(int delta) {
        if (active == null || active.history.isEmpty()) {
            return;
        }
        int next = active.historyIndex + delta;
        if (next < 0) {
            next = 0;
        }
        if (next >= active.history.size()) {
            active.historyIndex = active.history.size();
            input.setText("");
            return;
        }
        active.historyIndex = next;
        String line = active.history.get(next);
        input.setText(line);
        input.setSelection(line.length());
    }

    // ------------------------------------------------------------------
    // Output
    // ------------------------------------------------------------------

    private void appendText(Session s, String raw) {
        // PTY lines end \r\n; a lone \r rewrites the line (progress
        // bars) — keep only the text after the last \r per line,
        // the same approximation TerminalView makes.
        String text = raw.replace("\r\n", "\n");
        StringBuilder cleaned = new StringBuilder(text.length());
        for (String line : text.split("\n", -1)) {
            int cr = line.lastIndexOf('\r');
            cleaned.append(cr >= 0 ? line.substring(cr + 1) : line);
            cleaned.append('\n');
        }
        if (cleaned.length() > 0) {
            cleaned.setLength(cleaned.length() - 1);
        }
        SpannableStringBuilder sb = new SpannableStringBuilder(
                s.output.getText());
        for (AnsiParser.Segment seg : AnsiParser.parse(cleaned.toString())) {
            int start = sb.length();
            sb.append(seg.text);
            if (seg.fgColor != AnsiParser.NO_COLOR) {
                sb.setSpan(new ForegroundColorSpan(seg.fgColor), start,
                        sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            }
            if (seg.bold) {
                sb.setSpan(new StyleSpan(Typeface.BOLD), start,
                        sb.length(), Spanned.SPAN_EXCLUSIVE_EXCLUSIVE);
            }
        }
        if (sb.length() > MAX_OUTPUT_CHARS) {
            sb.delete(0, sb.length() - MAX_OUTPUT_CHARS);
        }
        s.output.setText(sb);
        if (s == active) {
            scrollToBottom(s);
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
}
