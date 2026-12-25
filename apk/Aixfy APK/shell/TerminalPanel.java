package com.riaddeveloper.aixfy;

import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.os.Handler;
import android.os.Looper;
import android.view.Gravity;
import android.view.MotionEvent;
import android.view.View;
import android.view.inputmethod.InputMethodManager;
import android.widget.Button;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;
import android.widget.TextView;

import java.io.File;
import java.util.ArrayList;
import java.util.List;

/**
 * The editor's terminal panel: a real bash (PTY) under the code
 * editor, Termux-style but fully inside the app. The play-icon
 * build box is untouched — this panel is separate.
 *
 * <p>Each session is a shell, a {@link TerminalEmulator} grid
 * and a {@link TerminalSurface} that draws the grid. Typing
 * goes straight to the PTY and bash echoes it back, so history,
 * Tab completion, Ctrl+C and line editing are bash's own. The
 * surface measures itself in cells and the PTY is started and
 * resized at exactly that size, so readline wrapping and
 * redraws line up with what is on screen. The extra-keys row
 * sends the keys a phone keyboard lacks.</p>
 *
 * <p>Sessions survive the panel closing: hiding the panel only
 * hides the view — shells keep running and output keeps
 * buffering, and re-opening lands back in the same session.
 * The pill on top drags the panel taller/shorter (the activity
 * owns the container height and remembers it).</p>
 */
final class TerminalPanel extends LinearLayout {

    private static final int MAX_SESSIONS = 4;
    private static final int FG = TerminalSurface.FG;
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
        TerminalEmulator emulator;
        TerminalSurface surface;
        Button chip;
        boolean exited;
        /** Pending debounced PTY resize. */
        Runnable pendingResize;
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
        setBackgroundColor(TerminalSurface.BG);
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
                if (active == null) {
                    return;
                }
                // Wipe scrollback and screen, then Ctrl+L so
                // readline (or vi/less) redraws its prompt with
                // any half-typed line. A newline would execute
                // that line, so it is never sent here.
                active.emulator.clearAll();
                active.surface.snapToBottom();
                if (!active.exited && active.shell != null) {
                    active.shell.write("\u000c");
                }
                focusSurface(active);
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

    /**
     * The keys a phone keyboard lacks. Every press hands focus
     * straight back to the terminal so typing continues there.
     */
    private void buildExtraKeys(Context ctx) {
        LinearLayout row = new LinearLayout(ctx);
        row.setOrientation(HORIZONTAL);
        row.setPadding(dp(6), dp(2), dp(6), dp(6));
        row.addView(extraKey(ctx, "Ctrl+C", new Runnable() {
            @Override
            public void run() {
                writeActive("\u0003");
            }
        }));
        row.addView(extraKey(ctx, "Tab", new Runnable() {
            @Override
            public void run() {
                writeActive("\t");
            }
        }));
        row.addView(extraKey(ctx, "←", new Runnable() {
            @Override
            public void run() {
                writeArrow('D');
            }
        }));
        row.addView(extraKey(ctx, "↑", new Runnable() {
            @Override
            public void run() {
                writeArrow('A');
            }
        }));
        row.addView(extraKey(ctx, "↓", new Runnable() {
            @Override
            public void run() {
                writeArrow('B');
            }
        }));
        row.addView(extraKey(ctx, "→", new Runnable() {
            @Override
            public void run() {
                writeArrow('C');
            }
        }));
        row.addView(extraKey(ctx, "Esc", new Runnable() {
            @Override
            public void run() {
                writeActive("\u001b");
            }
        }));
        row.addView(extraKey(ctx, "Paste", new Runnable() {
            @Override
            public void run() {
                if (active != null) {
                    active.surface.paste();
                }
            }
        }));
        addView(row, new LayoutParams(LayoutParams.MATCH_PARENT,
                LayoutParams.WRAP_CONTENT));
    }

    private Button extraKey(Context ctx, String label,
                            final Runnable action) {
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
                action.run();
                // The button took focus; typing belongs in
                // the terminal, so hand it straight back.
                focusSurface(active);
            }
        });
        return b;
    }

    private void writeActive(String text) {
        if (active != null && active.shell != null) {
            active.surface.snapToBottom();
            active.shell.write(text);
        }
    }

    private void writeArrow(char direction) {
        if (active != null && active.shell != null) {
            active.surface.snapToBottom();
            active.shell.write(active.surface.arrowSequence(direction));
        }
    }

    // ------------------------------------------------------------------
    // Sessions
    // ------------------------------------------------------------------

    /**
     * Panel shown: start the first session once, then keep it.
     * Closing and re-opening the panel never restarts a shell —
     * the same session, scrollback and running command are
     * still there, ready to type.
     */
    void ensureStarted() {
        if (!started) {
            started = true;
            newSession();
        } else if (active != null) {
            active.surface.snapToBottom();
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
                        active.surface.getWindowToken(), 0);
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
                feed(active, "\r\n[max " + MAX_SESSIONS
                        + " live sessions — exit one first]\r\n");
            }
            return;
        }
        final Session s = new Session();
        Context ctx = getContext();

        // First size guess from the panel (or the screen when
        // the panel has not been laid out yet); the surface
        // corrects it on its first layout and the PTY follows.
        s.emulator = new TerminalEmulator(80, 24);
        s.surface = new TerminalSurface(ctx, s.emulator);
        int widthPx = getWidth() > 0 ? getWidth()
                : getResources().getDisplayMetrics().widthPixels;
        int heightPx = getHeight() > 0
                ? getHeight() - dp(110) : dp(220);
        int cols = s.surface.measureCols(widthPx);
        int rows = s.surface.measureRows(heightPx);
        s.emulator.resize(cols, rows);

        s.shell = new ShellSession(ctx, projectDir,
                new ShellSession.Listener() {
                    @Override
                    public void onOutput(final String text) {
                        ui.post(new Runnable() {
                            @Override
                            public void run() {
                                feed(s, text);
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
                                feed(s, "\r\n[session exited: "
                                        + code + " — tap + for a new one, "
                                        + "long-press its tab to close it]\r\n");
                            }
                        });
                    }
                }, cols, rows);
        s.emulator.setResponseListener(
                new TerminalEmulator.ResponseListener() {
                    @Override
                    public void onResponse(String response) {
                        // Cursor-position / device-attribute
                        // answers the program asked for.
                        if (s.shell != null) {
                            s.shell.write(response);
                        }
                    }
                });
        s.surface.setTypingListener(new TerminalSurface.TypingListener() {
            @Override
            public void onTyped(String text) {
                if (s.shell != null) {
                    s.shell.write(text);
                }
            }
        });
        s.surface.setSizeListener(new TerminalSurface.SizeListener() {
            @Override
            public void onSizeChanged(final int cols, final int rows) {
                // Dragging the panel fires this per frame; the
                // grid resizes at once, the PTY once it settles.
                if (s.pendingResize != null) {
                    ui.removeCallbacks(s.pendingResize);
                }
                s.pendingResize = new Runnable() {
                    @Override
                    public void run() {
                        if (s.shell != null) {
                            s.shell.resize(cols, rows);
                        }
                    }
                };
                ui.postDelayed(s.pendingResize, 60);
            }
        });
        outputHost.addView(s.surface, new LayoutParams(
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
                feed(s, "\r\n[session is still running — "
                        + "type exit to close it]\r\n");
                return true;
            }
        });
        chipRow.addView(s.chip);
        sessions.add(s);
        activate(s);
        s.shell.start();
        focusSurface(s);
    }

    /** Removes an exited session: views, chip and scrollback. */
    private void closeSession(Session s) {
        if (!s.exited) {
            return;
        }
        if (s.pendingResize != null) {
            ui.removeCallbacks(s.pendingResize);
        }
        if (s.shell != null) {
            s.shell.close();
        }
        sessions.remove(s);
        outputHost.removeView(s.surface);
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
            other.surface.setVisibility(other == s ? VISIBLE : GONE);
            other.chip.setBackgroundColor(
                    other == s ? CHIP_ACTIVE_BG : CHIP_BG);
        }
    }

    /** Focus the surface and raise the keyboard. */
    private void focusSurface(final Session s) {
        s.surface.post(new Runnable() {
            @Override
            public void run() {
                s.surface.focusAndShowKeyboard();
            }
        });
    }

    /** Shell output into the grid; the surface redraws. */
    private void feed(Session s, String text) {
        int before = s.emulator.scrollbackSize();
        s.emulator.feed(text);
        s.surface.outputArrived(s.emulator.scrollbackSize() - before);
    }

    /** Editor is going away: stop every shell. */
    void destroy() {
        for (Session s : sessions) {
            if (s.pendingResize != null) {
                ui.removeCallbacks(s.pendingResize);
            }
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
