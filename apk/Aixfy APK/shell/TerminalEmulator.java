package com.riaddeveloper.aixfy;

import java.util.ArrayList;

/**
 * A small VT/xterm terminal emulator: screen grid, scrollback,
 * cursor, colours and the escape sequences bash/readline and
 * full-screen programs (vi, top, less) actually send.
 *
 * <p>Pure Java, no Android classes, so it can be unit-tested on
 * a plain JVM. The panel feeds it shell output as text (escape
 * sequences included, possibly split across chunks) and draws
 * the grid it maintains. Typing never touches this class: keys
 * go to the PTY and the shell's echo comes back through here,
 * exactly like a real terminal.</p>
 */
final class TerminalEmulator {

    /** Default foreground/background (the view picks the colour). */
    static final int DEFAULT_COLOR = -1;

    static final int FLAG_BOLD = 1;
    static final int FLAG_DIM = 2;
    static final int FLAG_ITALIC = 4;
    static final int FLAG_UNDERLINE = 8;
    static final int FLAG_REVERSE = 16;
    static final int FLAG_STRIKE = 32;
    /** Second half of a wide (2-cell) character. */
    static final int FLAG_WIDE_SPACER = 64;

    private static final int MAX_SCROLLBACK = 3000;

    /** One grid cell: a code point plus its style. */
    static final class Cell {
        int ch = ' ';
        int fg = DEFAULT_COLOR;
        int bg = DEFAULT_COLOR;
        int flags;

        Cell copy() {
            Cell c = new Cell();
            c.ch = ch;
            c.fg = fg;
            c.bg = bg;
            c.flags = flags;
            return c;
        }
    }

    /** Answers the emulator owes the program (cursor report, DA). */
    interface ResponseListener {
        void onResponse(String response);
    }

    private int cols;
    private int rows;
    private Cell[][] screen;
    private final ArrayList<Cell[]> scrollback = new ArrayList<>();

    private int cursorRow;
    private int cursorCol;
    private boolean wrapPending;
    /** Last printed code point, for CSI b (repeat). */
    private int lastPrinted = -1;
    private int scrollTop;
    private int scrollBottom;

    // Current drawing style.
    private int curFg = DEFAULT_COLOR;
    private int curBg = DEFAULT_COLOR;
    private int curFlags;

    // Modes.
    private boolean autowrap = true;
    private boolean insertMode;
    private boolean cursorVisible = true;
    private boolean appCursorKeys;
    private boolean bracketedPaste;

    // Alternate screen (vi/top): the main grid waits untouched.
    private boolean altScreen;
    private Cell[][] savedMainScreen;
    private int savedMainRow;
    private int savedMainCol;

    // Saved cursor (ESC 7/8, CSI s/u, mode 1048).
    private int savedRow;
    private int savedCol;
    private int savedFg = DEFAULT_COLOR;
    private int savedBg = DEFAULT_COLOR;
    private int savedFlags;
    private boolean savedWrapPending;

    // Character sets: G0/G1, DEC special graphics for box drawing.
    private boolean g0Graphics;
    private boolean g1Graphics;
    private boolean useG1;

    // Parser state, kept across feed() chunks.
    private static final int STATE_GROUND = 0;
    private static final int STATE_ESC = 1;
    private static final int STATE_CSI = 2;
    private static final int STATE_OSC = 3;
    private static final int STATE_STRING = 4; // DCS/APC/PM/SOS
    private static final int STATE_CHARSET = 5;
    private int state = STATE_GROUND;
    private final StringBuilder csiParams = new StringBuilder();
    private int charsetTarget; // 0 = G0, 1 = G1
    private char pendingHighSurrogate;

    private ResponseListener responseListener;

    TerminalEmulator(int cols, int rows) {
        this.cols = clampCols(cols);
        this.rows = clampRows(rows);
        screen = blankGrid(this.rows, this.cols);
        scrollBottom = this.rows - 1;
    }

    void setResponseListener(ResponseListener listener) {
        responseListener = listener;
    }

    int cols() {
        return cols;
    }

    int rows() {
        return rows;
    }

    int cursorRow() {
        return cursorRow;
    }

    int cursorCol() {
        return cursorCol;
    }

    boolean cursorVisible() {
        return cursorVisible;
    }

    boolean isAltScreen() {
        return altScreen;
    }

    boolean bracketedPaste() {
        return bracketedPaste;
    }

    boolean appCursorKeys() {
        return appCursorKeys;
    }

    int scrollbackSize() {
        return scrollback.size();
    }

    /** Scrollback lines first, then the screen: 0 is the oldest. */
    Cell[] lineAt(int index) {
        if (index < scrollback.size()) {
            return scrollback.get(index);
        }
        return screen[index - scrollback.size()];
    }

    int totalLines() {
        return scrollback.size() + rows;
    }

    /** All text, scrollback included, for copy. */
    String plainText() {
        java.util.List<String> lines = new java.util.ArrayList<>();
        for (int i = 0; i < totalLines(); i++) {
            Cell[] line = lineAt(i);
            int end = line.length;
            while (end > 0 && (line[end - 1].ch == ' '
                    || (line[end - 1].flags & FLAG_WIDE_SPACER) != 0)) {
                end--;
            }
            StringBuilder sb = new StringBuilder();
            for (int c = 0; c < end; c++) {
                if ((line[c].flags & FLAG_WIDE_SPACER) == 0) {
                    sb.appendCodePoint(line[c].ch);
                }
            }
            lines.add(sb.toString());
        }
        while (!lines.isEmpty()
                && lines.get(lines.size() - 1).isEmpty()) {
            lines.remove(lines.size() - 1);
        }
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < lines.size(); i++) {
            if (i > 0) {
                out.append('\n');
            }
            out.append(lines.get(i));
        }
        return out.toString();
    }

    /** Clear button: wipe scrollback and screen, cursor home. */
    void clearAll() {
        scrollback.clear();
        screen = blankGrid(rows, cols);
        if (altScreen) {
            savedMainScreen = blankGrid(rows, cols);
        }
        cursorRow = 0;
        cursorCol = 0;
        wrapPending = false;
    }

    // ------------------------------------------------------------------
    // Resize
    // ------------------------------------------------------------------

    /**
     * The panel changed size. Lines keep their cells (no
     * reflow: bash redraws its prompt on SIGWINCH anyway, and
     * copy-all never loses text to a narrower panel).
     * Shrinking the height moves top lines into the
     * scrollback so nothing is lost; growing pulls them back.
     */
    void resize(int newCols, int newRows) {
        newCols = clampCols(newCols);
        newRows = clampRows(newRows);
        if (newCols == cols && newRows == rows) {
            return;
        }
        if (newCols != cols) {
            // Scrollback keeps the width it was written at:
            // truncating it would lose text from copy-all, and
            // widening again brings the full lines back. The
            // view draws only the cells that fit.
            screen = resizeGrid(screen, newCols);
            if (savedMainScreen != null) {
                savedMainScreen = resizeGrid(savedMainScreen, newCols);
            }
            cols = newCols;
            cursorCol = Math.min(cursorCol, cols - 1);
        }
        if (newRows != rows) {
            if (altScreen) {
                Cell[][] next = blankGrid(newRows, cols);
                int keep = Math.min(newRows, rows);
                System.arraycopy(screen, 0, next, 0, keep);
                screen = next;
                if (savedMainScreen != null) {
                    Cell[][] main = blankGrid(newRows, cols);
                    System.arraycopy(savedMainScreen, 0, main, 0,
                            Math.min(newRows, savedMainScreen.length));
                    savedMainScreen = main;
                }
                cursorRow = Math.min(cursorRow, newRows - 1);
            } else if (newRows < rows) {
                int diff = rows - newRows;
                int toScrollback = Math.min(diff, cursorRow);
                Cell[][] next = blankGrid(newRows, cols);
                for (int i = 0; i < toScrollback; i++) {
                    pushScrollback(screen[i]);
                }
                System.arraycopy(screen, toScrollback, next, 0, newRows);
                screen = next;
                cursorRow -= toScrollback;
            } else {
                int diff = newRows - rows;
                int pull = Math.min(diff, scrollback.size());
                Cell[][] next = blankGrid(newRows, cols);
                for (int i = pull - 1; i >= 0; i--) {
                    next[i] = resizeLine(
                        scrollback.remove(scrollback.size() - 1), cols);
                }
                System.arraycopy(screen, 0, next, pull, rows);
                screen = next;
                cursorRow += pull;
            }
            rows = newRows;
        }
        scrollTop = 0;
        scrollBottom = rows - 1;
        wrapPending = false;
        cursorRow = clamp(cursorRow, 0, rows - 1);
        cursorCol = clamp(cursorCol, 0, cols - 1);
    }

    private Cell[][] resizeGrid(Cell[][] grid, int newCols) {
        Cell[][] next = new Cell[grid.length][];
        for (int i = 0; i < grid.length; i++) {
            next[i] = resizeLine(grid[i], newCols);
        }
        return next;
    }

    private Cell[] resizeLine(Cell[] line, int newCols) {
        if (line.length >= newCols) {
            // Shrinking never throws cells away: the view clips
            // at the new width, copy-all keeps the full line,
            // and widening again shows it whole. (No reflow:
            // bash redraws its prompt on SIGWINCH.)
            return line;
        }
        Cell[] next = blankLine(newCols);
        System.arraycopy(line, 0, next, 0, line.length);
        return next;
    }

    // ------------------------------------------------------------------
    // Input
    // ------------------------------------------------------------------

    /** Feeds shell output. Escape sequences may split anywhere. */
    void feed(String text) {
        if (text == null || text.isEmpty()) {
            return;
        }
        int i = 0;
        if (pendingHighSurrogate != 0) {
            // Last chunk ended mid-character; join it back up.
            text = pendingHighSurrogate + text;
            pendingHighSurrogate = 0;
        }
        while (i < text.length()) {
            char c = text.charAt(i);
            if (Character.isHighSurrogate(c)) {
                if (i + 1 >= text.length()) {
                    pendingHighSurrogate = c;
                    break;
                }
                int cp = Character.toCodePoint(c, text.charAt(i + 1));
                i += 2;
                if (state == STATE_GROUND) {
                    putChar(cp);
                }
                continue;
            }
            i++;
            feedChar(c);
        }
    }

    private void feedChar(char c) {
        switch (state) {
            case STATE_GROUND:
                ground(c);
                break;
            case STATE_ESC:
                escape(c);
                break;
            case STATE_CSI:
                csi(c);
                break;
            case STATE_OSC:
            case STATE_STRING:
                // Skip until BEL (OSC only) or ST (ESC \).
                if (c == '\u0007' && state == STATE_OSC) {
                    state = STATE_GROUND;
                } else if (c == '\u001b') {
                    state = STATE_ESC;
                    escFromString = true;
                }
                break;
            case STATE_CHARSET:
                if (charsetTarget == 0) {
                    g0Graphics = c == '0';
                } else if (charsetTarget == 1) {
                    g1Graphics = c == '0';
                }
                // Target 2 is a swallowed ESC # / ESC % pair.
                state = STATE_GROUND;
                break;
            default:
                state = STATE_GROUND;
                break;
        }
    }

    private boolean escFromString;

    private void ground(char c) {
        switch (c) {
            case '\u001b':
                state = STATE_ESC;
                escFromString = false;
                break;
            case '\r':
                cursorCol = 0;
                wrapPending = false;
                break;
            case '\n':
            case '\u000b':
            case '\f':
                lineFeed();
                break;
            case '\b':
                if (cursorCol > 0) {
                    cursorCol--;
                }
                wrapPending = false;
                break;
            case '\t': {
                int next = (cursorCol / 8 + 1) * 8;
                cursorCol = Math.min(next, cols - 1);
                wrapPending = false;
                break;
            }
            case '\u000e': // SO: use G1
                useG1 = true;
                break;
            case '\u000f': // SI: use G0
                useG1 = false;
                break;
            default:
                if (c >= 0x20 && c != 0x7f) {
                    putChar(c);
                }
                // Bell and other controls: nothing to draw.
                break;
        }
    }

    private void escape(char c) {
        if (escFromString) {
            // ESC inside OSC/DCS: only ST (ESC \) ends it; any
            // other char means the string was aborted, so treat
            // this ESC as a fresh escape start.
            escFromString = false;
            if (c == '\\') {
                state = STATE_GROUND;
                return;
            }
            escape(c);
            return;
        }
        state = STATE_GROUND;
        switch (c) {
            case '[':
                csiParams.setLength(0);
                state = STATE_CSI;
                break;
            case ']':
                state = STATE_OSC;
                break;
            case 'P': // DCS
            case 'X': // SOS
            case '^': // PM
            case '_': // APC
                state = STATE_STRING;
                break;
            case '(':
                charsetTarget = 0;
                state = STATE_CHARSET;
                break;
            case ')':
                charsetTarget = 1;
                state = STATE_CHARSET;
                break;
            case '7':
                saveCursor();
                break;
            case '8':
                restoreCursor();
                break;
            case 'D': // IND
                lineFeed();
                break;
            case 'E': // NEL
                cursorCol = 0;
                lineFeed();
                break;
            case 'M': // RI
                reverseIndex();
                break;
            case 'c': // Full reset
                reset();
                break;
            default:
                // Keypad modes, DECALN (#8), etc.: ignored. '#'
                // and '%' take one more char; eating it here
                // would need another state, and programs send
                // those rarely enough that the stray char is
                // harmless... except it would print. Handle it:
                if (c == '#' || c == '%') {
                    state = STATE_CHARSET;
                    charsetTarget = 2; // swallow, apply nowhere
                }
                break;
        }
    }

    private void csi(char c) {
        if (c >= 0x40 && c <= 0x7e) {
            state = STATE_GROUND;
            handleCsi(csiParams.toString(), c);
            csiParams.setLength(0);
        } else if (c == '\u001b') {
            // Aborted sequence; start the new escape.
            state = STATE_ESC;
            escFromString = false;
        } else if (c < 0x20) {
            ground(c);
            state = STATE_CSI;
        } else {
            csiParams.append(c);
        }
    }

    private void handleCsi(String raw, char fin) {
        boolean priv = raw.startsWith("?");
        String body = priv ? raw.substring(1) : raw;
        // Intermediates (space, !, ", $, ') sit after the params.
        int cut = 0;
        while (cut < body.length()) {
            char c = body.charAt(cut);
            if ((c >= '0' && c <= '9') || c == ';' || c == ':') {
                cut++;
            } else {
                break;
            }
        }
        String intermediate = body.substring(cut);
        body = body.substring(0, cut);
        if (raw.startsWith(">") || raw.startsWith("=")) {
            return; // Secondary DA / kitty keyboard: not ours.
        }
        int[] p = parseParams(body);
        switch (fin) {
            case 'A':
                cursorRow = Math.max(0, cursorRow - param(p, 0, 1));
                wrapPending = false;
                break;
            case 'B':
                cursorRow = Math.min(rows - 1,
                        cursorRow + param(p, 0, 1));
                wrapPending = false;
                break;
            case 'C':
            case 'a':
                cursorCol = Math.min(cols - 1,
                        cursorCol + param(p, 0, 1));
                wrapPending = false;
                break;
            case 'D':
                cursorCol = Math.max(0, cursorCol - param(p, 0, 1));
                wrapPending = false;
                break;
            case 'E':
                cursorRow = Math.min(rows - 1,
                        cursorRow + param(p, 0, 1));
                cursorCol = 0;
                wrapPending = false;
                break;
            case 'F':
                cursorRow = Math.max(0, cursorRow - param(p, 0, 1));
                cursorCol = 0;
                wrapPending = false;
                break;
            case 'G':
            case '`':
                cursorCol = clamp(param(p, 0, 1) - 1, 0, cols - 1);
                wrapPending = false;
                break;
            case 'H':
            case 'f':
                cursorRow = clamp(param(p, 0, 1) - 1, 0, rows - 1);
                cursorCol = clamp(param(p, 1, 1) - 1, 0, cols - 1);
                wrapPending = false;
                break;
            case 'd':
                cursorRow = clamp(param(p, 0, 1) - 1, 0, rows - 1);
                wrapPending = false;
                break;
            case 'e':
                cursorRow = Math.min(rows - 1,
                        cursorRow + param(p, 0, 1));
                wrapPending = false;
                break;
            case 'J':
                eraseDisplay(param(p, 0, 0));
                break;
            case 'K':
                eraseLine(param(p, 0, 0));
                break;
            case 'L':
                insertLines(param(p, 0, 1));
                break;
            case 'M':
                deleteLines(param(p, 0, 1));
                break;
            case 'P':
                deleteChars(param(p, 0, 1));
                break;
            case '@':
                insertBlankChars(param(p, 0, 1));
                break;
            case 'X':
                eraseChars(param(p, 0, 1));
                break;
            case 'b':
                if (lastPrinted >= 0) {
                    int n = Math.min(param(p, 0, 1), cols * rows);
                    for (int i = 0; i < n; i++) {
                        putChar(lastPrinted);
                    }
                }
                break;
            case 'Z': {
                int n = param(p, 0, 1);
                for (int i = 0; i < n && cursorCol > 0; i++) {
                    cursorCol = ((cursorCol - 1) / 8) * 8;
                }
                wrapPending = false;
                break;
            }
            case 'S':
                scrollUpRegion(param(p, 0, 1));
                break;
            case 'T':
                if (p.length <= 1) {
                    scrollDownRegion(param(p, 0, 1));
                }
                break;
            case 'r': {
                int top = clamp(param(p, 0, 1) - 1, 0, rows - 1);
                int bottom = clamp(param(p, 1, rows) - 1, 0, rows - 1);
                if (bottom > top) {
                    scrollTop = top;
                    scrollBottom = bottom;
                } else {
                    scrollTop = 0;
                    scrollBottom = rows - 1;
                }
                cursorRow = 0;
                cursorCol = 0;
                wrapPending = false;
                break;
            }
            case 's':
                if (!priv) {
                    saveCursor();
                }
                break;
            case 'u':
                if (!priv && intermediate.isEmpty()) {
                    restoreCursor();
                }
                break;
            case 'm':
                applySgr(body);
                break;
            case 'h':
                setMode(p, priv, true);
                break;
            case 'l':
                setMode(p, priv, false);
                break;
            case 'n':
                if (!priv && param(p, 0, 0) == 6) {
                    respond("\u001b[" + (cursorRow + 1) + ";"
                            + (cursorCol + 1) + "R");
                }
                break;
            case 'c':
                if (!priv) {
                    respond("\u001b[?62;22c");
                }
                break;
            case 'p':
                if (intermediate.equals("!")) {
                    softReset();
                }
                break;
            default:
                // Window ops, cursor style, tab clear, etc.
                break;
        }
    }

    private void respond(String s) {
        if (responseListener != null) {
            responseListener.onResponse(s);
        }
    }

    private void setMode(int[] p, boolean priv, boolean on) {
        for (int mode : p) {
            if (priv) {
                switch (mode) {
                    case 1:
                        appCursorKeys = on;
                        break;
                    case 7:
                        autowrap = on;
                        if (!on) {
                            wrapPending = false;
                        }
                        break;
                    case 25:
                        cursorVisible = on;
                        break;
                    case 47:
                    case 1047:
                        if (on) {
                            enterAlt(false);
                        } else {
                            exitAlt(false);
                        }
                        break;
                    case 1048:
                        if (on) {
                            saveCursor();
                        } else {
                            restoreCursor();
                        }
                        break;
                    case 1049:
                        if (on) {
                            saveCursor();
                            enterAlt(true);
                        } else {
                            exitAlt(true);
                        }
                        break;
                    case 2004:
                        bracketedPaste = on;
                        break;
                    default:
                        break;
                }
            } else if (mode == 4) {
                insertMode = on;
            }
        }
    }

    private void enterAlt(boolean clearAndHome) {
        if (altScreen) {
            if (clearAndHome) {
                screen = blankGrid(rows, cols);
                cursorRow = 0;
                cursorCol = 0;
                wrapPending = false;
            }
            return;
        }
        altScreen = true;
        savedMainScreen = screen;
        savedMainRow = cursorRow;
        savedMainCol = cursorCol;
        screen = blankGrid(rows, cols);
        scrollTop = 0;
        scrollBottom = rows - 1;
        if (clearAndHome) {
            cursorRow = 0;
            cursorCol = 0;
            wrapPending = false;
        }
    }

    private void exitAlt(boolean restoreSavedCursor) {
        if (!altScreen) {
            return;
        }
        altScreen = false;
        screen = savedMainScreen != null
                ? savedMainScreen : blankGrid(rows, cols);
        savedMainScreen = null;
        scrollTop = 0;
        scrollBottom = rows - 1;
        if (restoreSavedCursor) {
            restoreCursor();
        } else {
            cursorRow = clamp(savedMainRow, 0, rows - 1);
            cursorCol = clamp(savedMainCol, 0, cols - 1);
        }
        wrapPending = false;
    }

    // ------------------------------------------------------------------
    // Drawing into the grid
    // ------------------------------------------------------------------

    private void putChar(int cp) {
        boolean graphics = useG1 ? g1Graphics : g0Graphics;
        if (graphics) {
            cp = decGraphics(cp);
        }
        int width = charWidth(cp);
        if (width == 0) {
            return; // Combining mark: no cell of its own.
        }
        if (wrapPending) {
            cursorCol = 0;
            lineFeed();
            wrapPending = false;
        }
        if (width == 2 && cursorCol == cols - 1) {
            // No room for a wide char: blank the last cell, wrap.
            screen[cursorRow][cursorCol] = blankCell();
            cursorCol = 0;
            lineFeed();
        }
        if (insertMode) {
            insertBlankChars(width);
        }
        lastPrinted = cp;
        Cell cell = screen[cursorRow][cursorCol];
        cell.ch = cp;
        cell.fg = curFg;
        cell.bg = curBg;
        cell.flags = curFlags;
        if (width == 2 && cursorCol + 1 < cols) {
            Cell spacer = screen[cursorRow][cursorCol + 1];
            spacer.ch = ' ';
            spacer.fg = curFg;
            spacer.bg = curBg;
            spacer.flags = curFlags | FLAG_WIDE_SPACER;
        }
        cursorCol += width;
        if (cursorCol >= cols) {
            cursorCol = cols - 1;
            wrapPending = autowrap;
        }
    }

    private void lineFeed() {
        if (cursorRow == scrollBottom) {
            scrollUpRegion(1);
        } else if (cursorRow < rows - 1) {
            cursorRow++;
        }
    }

    private void reverseIndex() {
        if (cursorRow == scrollTop) {
            scrollDownRegion(1);
        } else if (cursorRow > 0) {
            cursorRow--;
        }
        wrapPending = false;
    }

    /** Scrolls the region up; lines leaving the top are kept. */
    private void scrollUpRegion(int n) {
        n = Math.min(n, scrollBottom - scrollTop + 1);
        for (int i = 0; i < n; i++) {
            Cell[] leaving = screen[scrollTop];
            System.arraycopy(screen, scrollTop + 1, screen, scrollTop,
                    scrollBottom - scrollTop);
            screen[scrollBottom] = blankLine(cols);
            if (scrollTop == 0 && !altScreen) {
                pushScrollback(leaving);
            }
        }
    }

    private void scrollDownRegion(int n) {
        n = Math.min(n, scrollBottom - scrollTop + 1);
        for (int i = 0; i < n; i++) {
            System.arraycopy(screen, scrollTop, screen, scrollTop + 1,
                    scrollBottom - scrollTop);
            screen[scrollTop] = blankLine(cols);
        }
    }

    private void pushScrollback(Cell[] line) {
        scrollback.add(line);
        if (scrollback.size() > MAX_SCROLLBACK) {
            scrollback.subList(0, scrollback.size() - MAX_SCROLLBACK)
                    .clear();
        }
    }

    private void insertLines(int n) {
        if (cursorRow < scrollTop || cursorRow > scrollBottom) {
            return;
        }
        n = Math.min(n, scrollBottom - cursorRow + 1);
        for (int i = 0; i < n; i++) {
            System.arraycopy(screen, cursorRow, screen, cursorRow + 1,
                    scrollBottom - cursorRow);
            screen[cursorRow] = blankLine(cols);
        }
    }

    private void deleteLines(int n) {
        if (cursorRow < scrollTop || cursorRow > scrollBottom) {
            return;
        }
        n = Math.min(n, scrollBottom - cursorRow + 1);
        for (int i = 0; i < n; i++) {
            System.arraycopy(screen, cursorRow + 1, screen, cursorRow,
                    scrollBottom - cursorRow);
            screen[scrollBottom] = blankLine(cols);
        }
    }

    private void deleteChars(int n) {
        Cell[] line = screen[cursorRow];
        n = Math.min(n, cols - cursorCol);
        System.arraycopy(line, cursorCol + n, line, cursorCol,
                cols - cursorCol - n);
        for (int i = cols - n; i < cols; i++) {
            line[i] = blankCell();
        }
        wrapPending = false;
    }

    private void insertBlankChars(int n) {
        Cell[] line = screen[cursorRow];
        n = Math.min(n, cols - cursorCol);
        System.arraycopy(line, cursorCol, line, cursorCol + n,
                cols - cursorCol - n);
        for (int i = cursorCol; i < cursorCol + n; i++) {
            line[i] = blankCell();
        }
    }

    private void eraseChars(int n) {
        Cell[] line = screen[cursorRow];
        int end = Math.min(cols, cursorCol + n);
        for (int i = cursorCol; i < end; i++) {
            line[i] = blankCell();
        }
    }

    private void eraseLine(int mode) {
        Cell[] line = screen[cursorRow];
        int from = mode == 1 ? 0 : cursorCol;
        int to = mode == 0 ? cols : cursorCol + 1;
        if (mode == 2) {
            from = 0;
            to = cols;
        }
        for (int i = from; i < to && i < cols; i++) {
            line[i] = blankCell();
        }
    }

    private void eraseDisplay(int mode) {
        if (mode == 3) {
            scrollback.clear();
            mode = 2;
        }
        if (mode == 2) {
            screen = blankGrid(rows, cols);
        } else if (mode == 0) {
            eraseLine(0);
            for (int r = cursorRow + 1; r < rows; r++) {
                screen[r] = blankLine(cols);
            }
        } else if (mode == 1) {
            eraseLine(1);
            for (int r = 0; r < cursorRow; r++) {
                screen[r] = blankLine(cols);
            }
        }
    }

    private void saveCursor() {
        savedRow = cursorRow;
        savedCol = cursorCol;
        savedFg = curFg;
        savedBg = curBg;
        savedFlags = curFlags;
        savedWrapPending = wrapPending;
    }

    private void restoreCursor() {
        cursorRow = clamp(savedRow, 0, rows - 1);
        cursorCol = clamp(savedCol, 0, cols - 1);
        curFg = savedFg;
        curBg = savedBg;
        curFlags = savedFlags;
        wrapPending = savedWrapPending;
    }

    private void softReset() {
        insertMode = false;
        autowrap = true;
        cursorVisible = true;
        scrollTop = 0;
        scrollBottom = rows - 1;
        curFg = DEFAULT_COLOR;
        curBg = DEFAULT_COLOR;
        curFlags = 0;
    }

    private void reset() {
        softReset();
        appCursorKeys = false;
        bracketedPaste = false;
        g0Graphics = false;
        g1Graphics = false;
        useG1 = false;
        if (altScreen) {
            exitAlt(false);
        }
        screen = blankGrid(rows, cols);
        cursorRow = 0;
        cursorCol = 0;
        wrapPending = false;
    }

    // ------------------------------------------------------------------
    // SGR colours
    // ------------------------------------------------------------------

    /**
     * SGR: semicolon segments, each possibly colon sub-params
     * (38:2::r:g:b true colour, 4:3 curly underline). Only the
     * first value of a segment is a code; the rest belong to it.
     */
    private void applySgr(String body) {
        if (body.isEmpty()) {
            body = "0";
        }
        String[] segments = body.split(";");
        for (int i = 0; i < segments.length; i++) {
            String[] sub = segments[i].split(":");
            int code = parseInt(sub[0], 0);
            switch (code) {
                case 0:
                    curFg = DEFAULT_COLOR;
                    curBg = DEFAULT_COLOR;
                    curFlags = 0;
                    break;
                case 1:
                    curFlags |= FLAG_BOLD;
                    break;
                case 2:
                    curFlags |= FLAG_DIM;
                    break;
                case 3:
                    curFlags |= FLAG_ITALIC;
                    break;
                case 4:
                    curFlags |= FLAG_UNDERLINE;
                    break;
                case 7:
                    curFlags |= FLAG_REVERSE;
                    break;
                case 9:
                    curFlags |= FLAG_STRIKE;
                    break;
                case 22:
                    curFlags &= ~(FLAG_BOLD | FLAG_DIM);
                    break;
                case 23:
                    curFlags &= ~FLAG_ITALIC;
                    break;
                case 24:
                    curFlags &= ~FLAG_UNDERLINE;
                    break;
                case 27:
                    curFlags &= ~FLAG_REVERSE;
                    break;
                case 29:
                    curFlags &= ~FLAG_STRIKE;
                    break;
                case 39:
                    curFg = DEFAULT_COLOR;
                    break;
                case 49:
                    curBg = DEFAULT_COLOR;
                    break;
                case 38:
                case 48: {
                    boolean fg = code == 38;
                    int colour = DEFAULT_COLOR;
                    boolean found = false;
                    if (sub.length > 1) {
                        // Colon form: 38:5:n or 38:2::r:g:b
                        // (the empty slot is a colour-space id).
                        int kind = parseInt(sub[1], -1);
                        if (kind == 5 && sub.length > 2) {
                            colour = AnsiParser.color256(
                                    parseInt(sub[2], -1));
                            found = true;
                        } else if (kind == 2) {
                            int base = sub.length > 5 ? 3 : 2;
                            if (sub.length > base + 2) {
                                colour = rgb(parseInt(sub[base], 0),
                                        parseInt(sub[base + 1], 0),
                                        parseInt(sub[base + 2], 0));
                                found = true;
                            }
                        }
                    } else if (i + 2 < segments.length
                            && parseInt(segments[i + 1], -1) == 5) {
                        colour = AnsiParser.color256(
                                parseInt(segments[i + 2], -1));
                        found = true;
                        i += 2;
                    } else if (i + 4 < segments.length
                            && parseInt(segments[i + 1], -1) == 2) {
                        colour = rgb(parseInt(segments[i + 2], 0),
                                parseInt(segments[i + 3], 0),
                                parseInt(segments[i + 4], 0));
                        found = true;
                        i += 4;
                    }
                    if (found) {
                        if (fg) {
                            curFg = colour;
                        } else {
                            curBg = colour;
                        }
                    }
                    break;
                }
                default:
                    if (code >= 30 && code <= 37) {
                        curFg = AnsiParser.color256(code - 30);
                    } else if (code >= 90 && code <= 97) {
                        curFg = AnsiParser.color256(code - 90 + 8);
                    } else if (code >= 40 && code <= 47) {
                        curBg = AnsiParser.color256(code - 40);
                    } else if (code >= 100 && code <= 107) {
                        curBg = AnsiParser.color256(code - 100 + 8);
                    }
                    break;
            }
        }
    }

    private static int parseInt(String s, int fallback) {
        if (s == null || s.isEmpty()) {
            return fallback;
        }
        try {
            return Integer.parseInt(s);
        } catch (NumberFormatException e) {
            return fallback;
        }
    }

    // ------------------------------------------------------------------
    // Helpers
    // ------------------------------------------------------------------

    private Cell blankCell() {
        Cell c = new Cell();
        c.bg = curBg;
        return c;
    }

    private Cell[] blankLine(int width) {
        Cell[] line = new Cell[width];
        for (int i = 0; i < width; i++) {
            line[i] = new Cell();
        }
        return line;
    }

    private Cell[][] blankGrid(int height, int width) {
        Cell[][] grid = new Cell[height][];
        for (int i = 0; i < height; i++) {
            grid[i] = blankLine(width);
        }
        return grid;
    }

    /** CSI params; empty slots are -1 so defaults can apply. */
    private static int[] parseParams(String body) {
        if (body.isEmpty()) {
            return new int[0];
        }
        String[] parts = body.split("[;:]");
        int[] out = new int[parts.length];
        for (int i = 0; i < parts.length; i++) {
            if (parts[i].isEmpty()) {
                out[i] = -1;
            } else {
                try {
                    out[i] = Integer.parseInt(parts[i]);
                } catch (NumberFormatException e) {
                    out[i] = -1;
                }
            }
        }
        return out;
    }

    private static int param(int[] p, int index, int fallback) {
        if (index >= p.length || p[index] < 0) {
            return fallback;
        }
        // A written 0 means the default for movement counts.
        if (p[index] == 0 && fallback == 1) {
            return 1;
        }
        return p[index];
    }

    private static int clamp(int v, int min, int max) {
        return v < min ? min : (v > max ? max : v);
    }

    private static int clampCols(int cols) {
        return clamp(cols, 2, 500);
    }

    private static int clampRows(int rows) {
        return clamp(rows, 1, 500);
    }

    private static int rgb(int r, int g, int b) {
        return 0xFF000000 | (clamp(r, 0, 255) << 16)
                | (clamp(g, 0, 255) << 8) | clamp(b, 0, 255);
    }

    /** DEC special graphics: l q k etc. become box-drawing. */
    private static int decGraphics(int cp) {
        switch (cp) {
            case '_':
                return ' ';
            case '`':
                return '\u25c6';
            case 'a':
                return '\u2592';
            case 'f':
                return '\u00b0';
            case 'g':
                return '\u00b1';
            case 'j':
                return '\u2518';
            case 'k':
                return '\u2510';
            case 'l':
                return '\u250c';
            case 'm':
                return '\u2514';
            case 'n':
                return '\u253c';
            case 'q':
                return '\u2500';
            case 't':
                return '\u251c';
            case 'u':
                return '\u2524';
            case 'v':
                return '\u2534';
            case 'w':
                return '\u252c';
            case 'x':
                return '\u2502';
            default:
                return cp;
        }
    }

    /** Cell width: 0 combining, 2 wide (CJK/emoji), else 1. */
    private static int charWidth(int cp) {
        if (cp == 0) {
            return 0;
        }
        int type = Character.getType(cp);
        if (type == Character.NON_SPACING_MARK
                || type == Character.ENCLOSING_MARK
                || type == Character.FORMAT) {
            return 0;
        }
        if ((cp >= 0x1100 && cp <= 0x115f)
                || (cp >= 0x2e80 && cp <= 0xa4cf && cp != 0x303f)
                || (cp >= 0xac00 && cp <= 0xd7a3)
                || (cp >= 0xf900 && cp <= 0xfaff)
                || (cp >= 0xfe30 && cp <= 0xfe6f)
                || (cp >= 0xff00 && cp <= 0xff60)
                || (cp >= 0xffe0 && cp <= 0xffe6)
                || (cp >= 0x1f300 && cp <= 0x1f64f)
                || (cp >= 0x1f900 && cp <= 0x1f9ff)
                || (cp >= 0x20000 && cp <= 0x3fffd)) {
            return 2;
        }
        return 1;
    }
}
