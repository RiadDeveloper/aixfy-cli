package com.riaddeveloper.aixfy;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.Typeface;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.InputType;
import android.util.TypedValue;
import android.view.GestureDetector;
import android.view.KeyEvent;
import android.view.MenuItem;
import android.view.MotionEvent;
import android.view.View;
import android.view.inputmethod.BaseInputConnection;
import android.view.inputmethod.EditorInfo;
import android.view.inputmethod.ExtractedText;
import android.view.inputmethod.ExtractedTextRequest;
import android.view.inputmethod.InputConnection;
import android.view.inputmethod.InputMethodManager;
import android.widget.PopupMenu;
import android.widget.Scroller;
import android.widget.Toast;

/**
 * The terminal surface: a custom view that draws the emulator's
 * grid itself — monospace cells, colours, block cursor — and
 * forwards every keystroke to the PTY. There is no editable
 * buffer to fight with: typing goes to bash, bash echoes, the
 * emulator grid is what appears. That is the whole fix for
 * "typing goes here and there": output and input no longer
 * share a text buffer whose cursor any tap can move.
 *
 * <p>Tap focuses and raises the keyboard. Drag scrolls the
 * scrollback (output arriving while scrolled up does not yank
 * the view back down; typing does). Long-press offers copy-all
 * and paste. The view measures itself in cells and reports
 * size changes so the PTY always matches the real width.</p>
 */
final class TerminalSurface extends View {

    interface TypingListener {
        void onTyped(String text);
    }

    interface SizeListener {
        void onSizeChanged(int cols, int rows);
    }

    // Stitch palette: bg #111317, text #F2F4F8, teal cursor.
    static final int BG = 0xFF111317;
    static final int FG = 0xFFF2F4F8;
    private static final int CURSOR = 0xFF48F5E2;

    private final TerminalEmulator emulator;
    private final Paint paint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final float charWidth;
    private final float lineHeight;
    private final float baselineOffset;
    private final int padX;
    private final int padY;

    private TypingListener typingListener;
    private SizeListener sizeListener;

    /** Pixels scrolled up from the bottom; 0 follows output. */
    private float scrollPx;
    private final Scroller scroller;
    private final GestureDetector gestures;

    private final Handler ui = new Handler(Looper.getMainLooper());
    private boolean cursorOn = true;
    private final Runnable blink = new Runnable() {
        @Override
        public void run() {
            cursorOn = !cursorOn;
            invalidate();
            ui.postDelayed(this, 530);
        }
    };

    TerminalSurface(Context ctx, TerminalEmulator emulator) {
        super(ctx);
        this.emulator = emulator;
        setFocusable(true);
        setFocusableInTouchMode(true);
        setBackgroundColor(BG);

        float density = getResources().getDisplayMetrics().density;
        padX = Math.round(8 * density);
        padY = Math.round(4 * density);
        paint.setTypeface(Typeface.MONOSPACE);
        paint.setTextSize(TypedValue.applyDimension(
                TypedValue.COMPLEX_UNIT_SP, 12,
                getResources().getDisplayMetrics()));
        charWidth = paint.measureText("M");
        Paint.FontMetrics fm = paint.getFontMetrics();
        lineHeight = (float) Math.ceil((fm.descent - fm.ascent) * 1.12f);
        baselineOffset = -fm.ascent
                + (lineHeight - (fm.descent - fm.ascent)) / 2f;

        scroller = new Scroller(ctx);
        gestures = new GestureDetector(ctx,
                new GestureDetector.SimpleOnGestureListener() {
                    @Override
                    public boolean onDown(MotionEvent e) {
                        scroller.forceFinished(true);
                        return true;
                    }

                    @Override
                    public boolean onSingleTapUp(MotionEvent e) {
                        focusAndShowKeyboard();
                        performClick();
                        return true;
                    }

                    @Override
                    public void onLongPress(MotionEvent e) {
                        showCopyPasteMenu();
                    }

                    @Override
                    public boolean onScroll(MotionEvent e1, MotionEvent e2,
                                            float distanceX,
                                            float distanceY) {
                        // Finger down (distanceY < 0) reads older
                        // lines; finger up returns to the bottom.
                        scrollPx = clampScroll(scrollPx - distanceY);
                        invalidate();
                        return true;
                    }

                    @Override
                    public boolean onFling(MotionEvent e1, MotionEvent e2,
                                           float velocityX,
                                           float velocityY) {
                        scroller.fling(0, Math.round(scrollPx), 0,
                                Math.round(velocityY), 0, 0, 0,
                                Math.round(maxScrollPx()));
                        invalidate();
                        return true;
                    }
                });
    }

    void setTypingListener(TypingListener listener) {
        typingListener = listener;
    }

    void setSizeListener(SizeListener listener) {
        sizeListener = listener;
    }

    TerminalEmulator emulator() {
        return emulator;
    }

    /** Cells that fit a pixel width; for the panel's first guess. */
    int measureCols(int widthPx) {
        return Math.max(10,
                (int) ((widthPx - padX * 2) / charWidth));
    }

    int measureRows(int heightPx) {
        return Math.max(3,
                (int) ((heightPx - padY * 2) / lineHeight));
    }

    @Override
    protected void onSizeChanged(int w, int h, int oldw, int oldh) {
        super.onSizeChanged(w, h, oldw, oldh);
        if (w <= 0 || h <= 0) {
            return;
        }
        int cols = measureCols(w);
        int rows = measureRows(h);
        if (cols != emulator.cols() || rows != emulator.rows()) {
            emulator.resize(cols, rows);
            scrollPx = clampScroll(scrollPx);
            if (sizeListener != null) {
                sizeListener.onSizeChanged(cols, rows);
            }
            invalidate();
        }
    }

    // ------------------------------------------------------------------
    // Output side
    // ------------------------------------------------------------------

    /**
     * New output was fed to the emulator. Follow it only when
     * already at the bottom; scrolled up, stay where the user
     * is reading.
     */
    void outputArrived(int newScrollbackLines) {
        if (scrollPx > 0 && newScrollbackLines > 0) {
            scrollPx = clampScroll(
                    scrollPx + newScrollbackLines * lineHeight);
        }
        invalidate();
    }

    void snapToBottom() {
        scrollPx = 0;
        scroller.forceFinished(true);
        invalidate();
    }

    private float maxScrollPx() {
        return emulator.scrollbackSize() * lineHeight;
    }

    private float clampScroll(float px) {
        return Math.max(0, Math.min(px, maxScrollPx()));
    }

    @Override
    public void computeScroll() {
        if (scroller.computeScrollOffset()) {
            scrollPx = clampScroll(scroller.getCurrY());
            invalidate();
        }
    }

    // ------------------------------------------------------------------
    // Drawing
    // ------------------------------------------------------------------

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        int rows = emulator.rows();
        int cols = emulator.cols();
        // Top line can be fractional while scrolling.
        float topFloat = emulator.scrollbackSize()
                - scrollPx / lineHeight;
        int firstLine = (int) Math.floor(topFloat);
        float yTop = padY - (topFloat - firstLine) * lineHeight;

        for (int r = 0; r <= rows; r++) {
            int index = firstLine + r;
            if (index < 0 || index >= emulator.totalLines()) {
                continue;
            }
            float y = yTop + r * lineHeight;
            if (y + lineHeight < 0 || y > getHeight()) {
                continue;
            }
            drawLine(canvas, emulator.lineAt(index), cols, y);
        }

        if (scrollPx < 1 && emulator.cursorVisible()) {
            drawCursor(canvas, cols);
        }
    }

    private void drawLine(Canvas canvas, TerminalEmulator.Cell[] line,
                          int cols, float y) {
        // A line with wide characters is drawn cell by cell:
        // the font's advance for a wide glyph is not two cells,
        // so a run would drift out of its grid.
        for (int i = 0; i < cols && i < line.length; i++) {
            if ((line[i].flags
                    & TerminalEmulator.FLAG_WIDE_SPACER) != 0) {
                drawLinePerCell(canvas, line, cols, y);
                return;
            }
        }
        int col = 0;
        while (col < cols && col < line.length) {
            // Group a run of equal style into one draw.
            TerminalEmulator.Cell first = line[col];
            int end = col + 1;
            StringBuilder text = new StringBuilder();
            appendCell(text, first);
            while (end < cols && end < line.length
                    && sameStyle(line[end], first)) {
                appendCell(text, line[end]);
                end++;
            }
            int bg = effectiveBg(first);
            if (bg != BG) {
                paint.setColor(bg);
                canvas.drawRect(padX + col * charWidth, y,
                        padX + end * charWidth, y + lineHeight, paint);
            }
            String run = text.toString();
            if (!run.trim().isEmpty()) {
                applyStyle(first);
                canvas.drawText(run, padX + col * charWidth,
                        y + baselineOffset, paint);
            }
            col = end;
        }
        resetStyle();
    }

    private void drawLinePerCell(Canvas canvas,
                                 TerminalEmulator.Cell[] line,
                                 int cols, float y) {
        for (int col = 0; col < cols && col < line.length; col++) {
            TerminalEmulator.Cell cell = line[col];
            int bg = effectiveBg(cell);
            if (bg != BG) {
                paint.setColor(bg);
                canvas.drawRect(padX + col * charWidth, y,
                        padX + (col + 1) * charWidth,
                        y + lineHeight, paint);
            }
            if (cell.ch != ' ' && (cell.flags
                    & TerminalEmulator.FLAG_WIDE_SPACER) == 0) {
                applyStyle(cell);
                canvas.drawText(
                        String.valueOf(Character.toChars(cell.ch)),
                        padX + col * charWidth,
                        y + baselineOffset, paint);
            }
        }
        resetStyle();
    }

    private void drawCursor(Canvas canvas, int cols) {
        int row = emulator.cursorRow();
        int col = Math.min(emulator.cursorCol(), cols - 1);
        TerminalEmulator.Cell cell =
                emulator.lineAt(emulator.scrollbackSize() + row)[col];
        if ((cell.flags & TerminalEmulator.FLAG_WIDE_SPACER) != 0
                && col > 0) {
            col--;
            cell = emulator.lineAt(emulator.scrollbackSize() + row)[col];
        }
        float x = padX + col * charWidth;
        float y = padY + row * lineHeight;
        boolean focused = hasFocus();
        if (focused && cursorOn) {
            paint.setColor(CURSOR);
            canvas.drawRect(x, y, x + charWidth, y + lineHeight, paint);
            if (cell.ch != ' ') {
                resetStyle();
                paint.setColor(BG);
                canvas.drawText(String.valueOf(
                        Character.toChars(cell.ch)),
                        x, y + baselineOffset, paint);
            }
        } else {
            paint.setColor(CURSOR);
            paint.setStyle(Paint.Style.STROKE);
            paint.setStrokeWidth(1.5f);
            canvas.drawRect(x + 0.75f, y + 0.75f,
                    x + charWidth - 0.75f, y + lineHeight - 0.75f,
                    paint);
            paint.setStyle(Paint.Style.FILL);
        }
        resetStyle();
    }

    private static boolean sameStyle(TerminalEmulator.Cell a,
                                     TerminalEmulator.Cell b) {
        return a.fg == b.fg && a.bg == b.bg && a.flags == b.flags;
    }

    private static void appendCell(StringBuilder sb,
                                   TerminalEmulator.Cell cell) {
        if ((cell.flags & TerminalEmulator.FLAG_WIDE_SPACER) != 0) {
            return;
        }
        sb.appendCodePoint(cell.ch);
    }

    private int effectiveFg(TerminalEmulator.Cell cell) {
        boolean reverse =
                (cell.flags & TerminalEmulator.FLAG_REVERSE) != 0;
        int fg = reverse ? cell.bg : cell.fg;
        if (fg == TerminalEmulator.DEFAULT_COLOR) {
            fg = reverse ? BG : FG;
        }
        if ((cell.flags & TerminalEmulator.FLAG_DIM) != 0) {
            fg = dim(fg);
        }
        return fg;
    }

    private int effectiveBg(TerminalEmulator.Cell cell) {
        boolean reverse =
                (cell.flags & TerminalEmulator.FLAG_REVERSE) != 0;
        int bg = reverse ? cell.fg : cell.bg;
        if (bg == TerminalEmulator.DEFAULT_COLOR) {
            bg = reverse ? FG : BG;
        }
        return bg;
    }

    private static int dim(int colour) {
        int r = (int) (((colour >> 16) & 0xFF) * 0.6f);
        int g = (int) (((colour >> 8) & 0xFF) * 0.6f);
        int b = (int) ((colour & 0xFF) * 0.6f);
        return 0xFF000000 | (r << 16) | (g << 8) | b;
    }

    private void applyStyle(TerminalEmulator.Cell cell) {
        paint.setColor(effectiveFg(cell));
        paint.setFakeBoldText(
                (cell.flags & TerminalEmulator.FLAG_BOLD) != 0);
        paint.setTextSkewX(
                (cell.flags & TerminalEmulator.FLAG_ITALIC) != 0
                        ? -0.25f : 0f);
        paint.setUnderlineText(
                (cell.flags & TerminalEmulator.FLAG_UNDERLINE) != 0);
        paint.setStrikeThruText(
                (cell.flags & TerminalEmulator.FLAG_STRIKE) != 0);
    }

    private void resetStyle() {
        paint.setFakeBoldText(false);
        paint.setTextSkewX(0f);
        paint.setUnderlineText(false);
        paint.setStrikeThruText(false);
        paint.setStyle(Paint.Style.FILL);
    }

    // ------------------------------------------------------------------
    // Focus, blink, touch
    // ------------------------------------------------------------------

    void focusAndShowKeyboard() {
        requestFocus();
        InputMethodManager imm = (InputMethodManager) getContext()
                .getSystemService(Context.INPUT_METHOD_SERVICE);
        if (imm != null) {
            imm.showSoftInput(this, InputMethodManager.SHOW_IMPLICIT);
        }
    }

    @Override
    protected void onFocusChanged(boolean focused, int direction,
                                  android.graphics.Rect previouslyFocusedRect) {
        super.onFocusChanged(focused, direction, previouslyFocusedRect);
        ui.removeCallbacks(blink);
        cursorOn = true;
        if (focused) {
            ui.postDelayed(blink, 530);
        }
        invalidate();
    }

    @Override
    protected void onAttachedToWindow() {
        super.onAttachedToWindow();
        if (hasFocus()) {
            ui.removeCallbacks(blink);
            ui.postDelayed(blink, 530);
        }
    }

    @Override
    protected void onDetachedFromWindow() {
        ui.removeCallbacks(blink);
        super.onDetachedFromWindow();
    }

    @Override
    public boolean onTouchEvent(MotionEvent event) {
        if (event.getActionMasked() == MotionEvent.ACTION_DOWN
                && getParent() != null) {
            // Dragging reads scrollback; no parent may steal it.
            getParent().requestDisallowInterceptTouchEvent(true);
        }
        return gestures.onTouchEvent(event) || super.onTouchEvent(event);
    }

    @Override
    public boolean performClick() {
        return super.performClick();
    }

    // ------------------------------------------------------------------
    // Copy / paste
    // ------------------------------------------------------------------

    private void showCopyPasteMenu() {
        PopupMenu menu = new PopupMenu(getContext(), this);
        menu.getMenu().add(0, 1, 0, "Copy all");
        menu.getMenu().add(0, 2, 1, "Paste");
        menu.setOnMenuItemClickListener(new PopupMenu.OnMenuItemClickListener() {
            @Override
            public boolean onMenuItemClick(MenuItem item) {
                if (item.getItemId() == 1) {
                    copyAll();
                    return true;
                }
                if (item.getItemId() == 2) {
                    paste();
                    focusAndShowKeyboard();
                    return true;
                }
                return false;
            }
        });
        menu.show();
    }

    void copyAll() {
        ClipboardManager clipboard = (ClipboardManager) getContext()
                .getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboard == null) {
            return;
        }
        clipboard.setPrimaryClip(ClipData.newPlainText(
                "terminal", emulator.plainText()));
        Toast.makeText(getContext(), "Terminal text copied",
                Toast.LENGTH_SHORT).show();
    }

    void paste() {
        ClipboardManager clipboard = (ClipboardManager) getContext()
                .getSystemService(Context.CLIPBOARD_SERVICE);
        if (clipboard == null || !clipboard.hasPrimaryClip()) {
            return;
        }
        ClipData clip = clipboard.getPrimaryClip();
        if (clip == null || clip.getItemCount() == 0) {
            return;
        }
        CharSequence text = clip.getItemAt(0).coerceToText(getContext());
        if (text == null || text.length() == 0) {
            return;
        }
        String pasted = text.toString()
                .replace("\r\n", "\r").replace('\n', '\r');
        if (emulator.bracketedPaste()) {
            // The program asked for bracketed paste: it can tell
            // pasted newlines from typed Enter and will not run
            // them one by one.
            pasted = "\u001b[200~" + pasted + "\u001b[201~";
        }
        typed(pasted);
    }

    // ------------------------------------------------------------------
    // Keyboard input: everything goes to the PTY
    // ------------------------------------------------------------------

    private void typed(String text) {
        if (text == null || text.isEmpty()) {
            return;
        }
        snapToBottom();
        cursorOn = true;
        if (typingListener != null) {
            typingListener.onTyped(text);
        }
    }

    @Override
    public InputConnection onCreateInputConnection(EditorInfo outAttrs) {
        // TYPE_NULL asks the keyboard for raw key events, the way
        // Termux does it: no composing region, no autocorrect, no
        // suggestion strip rewriting the command. Each key arrives
        // once through sendKeyEvent and goes straight to the PTY.
        // The old visible-password type still let some OEM
        // keyboards compose, and forwarding composing diffs
        // garbled the line (a word sent twice, backspace eating
        // the wrong character). A keyboard that composes anyway
        // is handled by buffering in the connection below: only
        // committed text ever reaches the PTY.
        outAttrs.inputType = InputType.TYPE_NULL;
        outAttrs.imeOptions = EditorInfo.IME_FLAG_NO_EXTRACT_UI
                | EditorInfo.IME_FLAG_NO_FULLSCREEN
                | EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING;
        // Gboard: no microphone key in a terminal.
        outAttrs.privateImeOptions = "nm";
        outAttrs.initialSelStart = 0;
        outAttrs.initialSelEnd = 0;
        return new TerminalInputConnection();
    }

    @Override
    public boolean onCheckIsTextEditor() {
        return true;
    }

    /**
     * The input connection has no editable text behind it: it
     * translates whatever the keyboard does — commit, compose,
     * delete, editor action, raw keys — into PTY bytes.
     */
    private final class TerminalInputConnection
            extends BaseInputConnection {

        private String composing = "";

        TerminalInputConnection() {
            super(TerminalSurface.this, false);
        }

        private String normalize(CharSequence text) {
            if (text == null) {
                return "";
            }
            // Enter arrives as \n from some keyboards, \r from
            // others; the PTY wants \r.
            return text.toString().replace("\r\n", "\r")
                    .replace('\n', '\r');
        }

        // Composing text is buffered here and never forwarded
        // as it changes. Diffing it into the PTY is what garbled
        // typing on real keyboards: the keyboard restarts its
        // composing region (our text before the cursor is not a
        // real editable), the same word arrives again, and a
        // backspace arrives both as a delete and as a shorter
        // composing text. Only committed text reaches the PTY,
        // exactly once. With TYPE_NULL most keyboards never
        // compose at all and send raw keys instead.
        private void flushComposing() {
            if (!composing.isEmpty()) {
                typed(composing);
                composing = "";
            }
        }

        @Override
        public boolean commitText(CharSequence text,
                                  int newCursorPosition) {
            // The committed text replaces the composing buffer,
            // which was never sent, so send the commit as-is.
            composing = "";
            typed(normalize(text));
            return true;
        }

        @Override
        public boolean setComposingText(CharSequence text,
                                        int newCursorPosition) {
            composing = normalize(text);
            return true;
        }

        @Override
        public boolean finishComposingText() {
            // Finishing without a commit accepts the buffer.
            flushComposing();
            return true;
        }

        @Override
        public boolean setComposingRegion(int start, int end) {
            return true;
        }

        @Override
        public boolean deleteSurroundingText(int beforeLength,
                                             int afterLength) {
            // Deleting inside the composing buffer only trims
            // the buffer; those characters never reached the
            // PTY, so no DEL goes out for them. Only deletions
            // past the buffer are real backspaces.
            int fromBuffer = Math.min(beforeLength,
                    composing.length());
            if (fromBuffer > 0) {
                composing = composing.substring(0,
                        composing.length() - fromBuffer);
                beforeLength -= fromBuffer;
            }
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
        public boolean deleteSurroundingTextInCodePoints(
                int beforeLength, int afterLength) {
            return deleteSurroundingText(beforeLength, afterLength);
        }

        @Override
        public boolean performEditorAction(int editorAction) {
            // Some keyboards send an editor action instead of a
            // newline. In a terminal that is Enter. Any buffered
            // composing text lands first, in order.
            flushComposing();
            typed("\r");
            return true;
        }

        @Override
        public boolean sendKeyEvent(KeyEvent event) {
            if (event.getAction() == KeyEvent.ACTION_MULTIPLE
                    && event.getCharacters() != null) {
                flushComposing();
                typed(normalize(event.getCharacters()));
                return true;
            }
            if (event.getAction() == KeyEvent.ACTION_DOWN) {
                // A raw key while composing: the buffer is the
                // older text, so it goes out first. Enter and
                // backspace are the exceptions: Enter accepts
                // the buffer then runs the line, backspace eats
                // the buffer before the line.
                int code = event.getKeyCode();
                if (code == KeyEvent.KEYCODE_DEL
                        && !composing.isEmpty()) {
                    composing = composing.substring(0,
                            composing.length() - 1);
                    return true;
                }
                flushComposing();
                if (handleKey(event)) {
                    return true;
                }
            }
            return super.sendKeyEvent(event);
        }

        @Override
        public CharSequence getTextBeforeCursor(int length, int flags) {
            // The composing buffer is the only text the keyboard
            // may reason about; reporting empty here made it
            // restart composing and resend whole words.
            String text = composing;
            return text.length() <= length ? text
                    : text.substring(text.length() - length);
        }

        @Override
        public CharSequence getTextAfterCursor(int length, int flags) {
            return "";
        }

        @Override
        public CharSequence getSelectedText(int flags) {
            return null;
        }

        @Override
        public ExtractedText getExtractedText(
                ExtractedTextRequest request, int flags) {
            ExtractedText text = new ExtractedText();
            text.text = composing;
            text.selectionStart = composing.length();
            text.selectionEnd = composing.length();
            return text;
        }

        @Override
        public boolean performPrivateCommand(String action, Bundle data) {
            return true;
        }
    }

    @Override
    public boolean onKeyDown(int keyCode, KeyEvent event) {
        if (handleKey(event)) {
            return true;
        }
        return super.onKeyDown(keyCode, event);
    }

    /** One hardware/IME key to the PTY. True when handled. */
    private boolean handleKey(KeyEvent event) {
        boolean app = emulator.appCursorKeys();
        switch (event.getKeyCode()) {
            case KeyEvent.KEYCODE_ENTER:
            case KeyEvent.KEYCODE_NUMPAD_ENTER:
                typed("\r");
                return true;
            case KeyEvent.KEYCODE_DEL:
                typed("\u007f");
                return true;
            case KeyEvent.KEYCODE_FORWARD_DEL:
                typed("\u001b[3~");
                return true;
            case KeyEvent.KEYCODE_TAB:
                typed(event.isShiftPressed() ? "\u001b[Z" : "\t");
                return true;
            case KeyEvent.KEYCODE_DPAD_UP:
                typed(app ? "\u001bOA" : "\u001b[A");
                return true;
            case KeyEvent.KEYCODE_DPAD_DOWN:
                typed(app ? "\u001bOB" : "\u001b[B");
                return true;
            case KeyEvent.KEYCODE_DPAD_RIGHT:
                typed(app ? "\u001bOC" : "\u001b[C");
                return true;
            case KeyEvent.KEYCODE_DPAD_LEFT:
                typed(app ? "\u001bOD" : "\u001b[D");
                return true;
            case KeyEvent.KEYCODE_MOVE_HOME:
                typed(app ? "\u001bOH" : "\u001b[H");
                return true;
            case KeyEvent.KEYCODE_MOVE_END:
                typed(app ? "\u001bOF" : "\u001b[F");
                return true;
            case KeyEvent.KEYCODE_PAGE_UP:
                if (event.isShiftPressed()) {
                    scrollPx = clampScroll(
                            scrollPx + emulator.rows() * lineHeight);
                    invalidate();
                } else {
                    typed("\u001b[5~");
                }
                return true;
            case KeyEvent.KEYCODE_PAGE_DOWN:
                if (event.isShiftPressed()) {
                    scrollPx = clampScroll(
                            scrollPx - emulator.rows() * lineHeight);
                    invalidate();
                } else {
                    typed("\u001b[6~");
                }
                return true;
            case KeyEvent.KEYCODE_ESCAPE:
                typed("\u001b");
                return true;
            case KeyEvent.KEYCODE_F1:
                typed("\u001bOP");
                return true;
            case KeyEvent.KEYCODE_F2:
                typed("\u001bOQ");
                return true;
            case KeyEvent.KEYCODE_F3:
                typed("\u001bOR");
                return true;
            case KeyEvent.KEYCODE_F4:
                typed("\u001bOS");
                return true;
            case KeyEvent.KEYCODE_F5:
                typed("\u001b[15~");
                return true;
            case KeyEvent.KEYCODE_F6:
                typed("\u001b[17~");
                return true;
            case KeyEvent.KEYCODE_F7:
                typed("\u001b[18~");
                return true;
            case KeyEvent.KEYCODE_F8:
                typed("\u001b[19~");
                return true;
            case KeyEvent.KEYCODE_F9:
                typed("\u001b[20~");
                return true;
            case KeyEvent.KEYCODE_F10:
                typed("\u001b[21~");
                return true;
            case KeyEvent.KEYCODE_F11:
                typed("\u001b[23~");
                return true;
            case KeyEvent.KEYCODE_F12:
                typed("\u001b[24~");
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
            switch (code) {
                case KeyEvent.KEYCODE_SPACE:
                    typed("\u0000");
                    return true;
                case KeyEvent.KEYCODE_LEFT_BRACKET:
                    typed("\u001b");
                    return true;
                case KeyEvent.KEYCODE_BACKSLASH:
                    typed("\u001c");
                    return true;
                case KeyEvent.KEYCODE_RIGHT_BRACKET:
                    typed("\u001d");
                    return true;
                default:
                    break;
            }
        }
        int unicode = event.getUnicodeChar(event.getMetaState());
        if (unicode != 0) {
            String text = String.valueOf((char) unicode);
            if (event.isAltPressed()) {
                text = "\u001b" + text;
            }
            typed(text);
            return true;
        }
        return false;
    }

    /** Arrow/home/end bytes for the extra-keys row. */
    String arrowSequence(char direction) {
        if (emulator.appCursorKeys()) {
            return "\u001bO" + direction;
        }
        return "\u001b[" + direction;
    }
}
