package com.riaddeveloper.aixfy;

import java.util.ArrayList;
import java.util.List;

/**
 * Minimal ANSI escape-sequence parser for CLI output — pure Java, no
 * Android classes, so it is unit-testable on a plain JVM.
 *
 * <p>What it does (enough for {@code aixfy build} output, which is
 * coloured with the usual SGR codes):</p>
 * <ul>
 *   <li>SGR colours — {@code 30–37} / {@code 90–97}, {@code 38;5;n}
 *       (256-colour palette) and {@code 38;2;r;g;b} (true colour),
 *       bold ({@code 1} / {@code 22}) and reset ({@code 0}).</li>
 *   <li>Every other escape sequence is stripped, not rendered:
 *       cursor moves ({@code A/B/C/D/H}), erase line/display
 *       ({@code K/J}), OSC sequences, charset switches. A real
 *       terminal emulator would honour those; this log view cannot
 *       (no PTY — see TerminalView's header), so stripping is the
 *       honest approximation.</li>
 *   <li>Background colours ({@code 40–47} / {@code 100–107} /
 *       {@code 48;…}) are ignored — the terminal surface is always
 *       dark, and a coloured background would hide the text.</li>
 * </ul>
 *
 * <p>Carriage returns ({@code \r}) are NOT handled here — the caller
 * (TerminalView) keeps only the text after the last {@code \r} on a
 * line, which is how progress lines that rewrite themselves look
 * right in a log view.</p>
 */
public final class AnsiParser {

    private AnsiParser() {}

    /** "No colour" — render with the view's default text colour. */
    public static final int NO_COLOR = -1;

    /** One run of text sharing a style. */
    public static final class Segment {
        public final String text;
        /** ARGB foreground colour, or {@link #NO_COLOR} for default. */
        public final int fgColor;
        public final boolean bold;

        public Segment(String text, int fgColor, boolean bold) {
            this.text = text;
            this.fgColor = fgColor;
            this.bold = bold;
        }
    }

    /** Standard 16 ANSI foreground colours as ARGB (VS Code palette). */
    private static final int[] COLOR_16 = {
            0xFF000000, // 30 black
            0xFFCD3131, // 31 red
            0xFF0DBC79, // 32 green
            0xFFE5E510, // 33 yellow
            0xFF2472C8, // 34 blue
            0xFFBC3FBC, // 35 magenta
            0xFF11A8CD, // 36 cyan
            0xFFE5E5E5, // 37 white
            0xFF666666, // 90 bright black
            0xFFF14C4C, // 91 bright red
            0xFF23D18B, // 92 bright green
            0xFFF5F543, // 93 bright yellow
            0xFF3B8EEA, // 94 bright blue
            0xFFD670D6, // 95 bright magenta
            0xFF29B8DB, // 96 bright cyan
            0xFFFFFFFF, // 97 bright white
    };

    /**
     * Parses {@code text} into styled runs. Escape sequences never
     * appear in the output text. Returns at least one segment for
     * non-empty input; empty input returns an empty list.
     */
    public static List<Segment> parse(String text) {
        List<Segment> out = new ArrayList<>();
        if (text == null || text.isEmpty()) {
            return out;
        }
        StringBuilder current = new StringBuilder();
        int fg = NO_COLOR;
        boolean bold = false;
        int i = 0;
        while (i < text.length()) {
            char c = text.charAt(i);
            if (c == '\u001B') {
            if (i + 1 >= text.length()) {
                // Trailing lone ESC: drop it.
                i++;
                continue;
            }
            char next = text.charAt(i + 1);
                if (next == '[') {
                    // CSI: ESC [ params final-byte(@-~)
                    int j = i + 2;
                    while (j < text.length()) {
                        char f = text.charAt(j);
                        if (f >= '@' && f <= '~') {
                            break;
                        }
                        j++;
                    }
                    if (j < text.length() && text.charAt(j) == 'm') {
                        // SGR — flush the run, then apply the codes.
                        flush(out, current, fg, bold);
                        int[] params = sgrParams(text.substring(i + 2, j));
                        int[] style = applySgr(params, fg, bold);
                        fg = style[0];
                        bold = style[1] == 1;
                    }
                    // Any other CSI final byte: stripped, style unchanged.
                    i = j + 1;
                    continue;
                }
                if (next == ']') {
                    // OSC: ESC ] ... BEL or ESC \
                    int j = i + 2;
                    while (j < text.length() && text.charAt(j) != '\u0007') {
                        if (text.charAt(j) == '\u001B' && j + 1 < text.length()
                                && text.charAt(j + 1) == '\\') {
                            break;
                        }
                        j++;
                    }
                    if (j < text.length() && text.charAt(j) == '\u0007') {
                        i = j + 1;
                    } else if (j + 1 < text.length()) {
                        i = j + 2;
                    } else {
                        i = text.length();
                    }
                    continue;
                }
                if (next == '(' || next == ')' || next == '#' || next == '%') {
                    // Charset / line-drawing switch: ESC + letter + 1 char.
                    i += 3;
                    continue;
                }
                // Any other ESC + char: drop both.
                i += 2;
                continue;
            }
            current.append(c);
            i++;
        }
        flush(out, current, fg, bold);
        return out;
    }

    /** Plain text with every escape sequence removed. */
    public static String strip(String text) {
        List<Segment> segments = parse(text);
        StringBuilder out = new StringBuilder();
        for (Segment s : segments) {
            out.append(s.text);
        }
        return out.toString();
    }

    private static void flush(List<Segment> out, StringBuilder current,
                              int fg, boolean bold) {
        if (current.length() > 0) {
            out.add(new Segment(current.toString(), fg, bold));
            current.setLength(0);
        }
    }

    /** Parses "1;38;5;196" into ints; empty/missing params mean [0]. */
    private static int[] sgrParams(String params) {
        if (params == null || params.isEmpty()) {
            return new int[]{0};
        }
        String[] parts = params.split(";", -1);
        int[] out = new int[parts.length];
        for (int i = 0; i < parts.length; i++) {
            try {
                out[i] = parts[i].isEmpty() ? 0 : Integer.parseInt(parts[i]);
            } catch (NumberFormatException e) {
                out[i] = 0;
            }
        }
        return out;
    }

    /**
     * Applies SGR params to the current style.
     * Returns {@code [fgColor, boldFlag]}.
     */
    private static int[] applySgr(int[] params, int fg, boolean bold) {
        int i = 0;
        while (i < params.length) {
            int p = params[i];
            switch (p) {
                case 0:
                    fg = NO_COLOR;
                    bold = false;
                    break;
                case 1:
                    bold = true;
                    break;
                case 22:
                    bold = false;
                    break;
                case 39:
                    fg = NO_COLOR;
                    break;
                default:
                    if (p >= 30 && p <= 37) {
                        fg = COLOR_16[p - 30];
                    } else if (p >= 90 && p <= 97) {
                        fg = COLOR_16[p - 90 + 8];
                    } else if (p == 38) {
                        // 38;5;n (256) or 38;2;r;g;b (true colour).
                        if (i + 2 < params.length && params[i + 1] == 5) {
                            fg = color256(params[i + 2]);
                            i += 2;
                        } else if (i + 4 < params.length && params[i + 1] == 2) {
                            fg = rgb(params[i + 2], params[i + 3], params[i + 4]);
                            i += 4;
                        }
                    }
                    // 40-47 / 100-107 / 48;... (background) and
                    // everything else: ignored on purpose.
                    break;
            }
            i++;
        }
        return new int[]{fg, bold ? 1 : 0};
    }

    /** xterm 256-colour palette as ARGB. */
    static int color256(int n) {
        if (n < 0) {
            return NO_COLOR;
        }
        if (n < 16) {
            return COLOR_16[n];
        }
        if (n < 232) {
            int v = n - 16;
            int r = v / 36;
            int g = (v % 36) / 6;
            int b = v % 6;
            return rgb(cube(r), cube(g), cube(b));
        }
        if (n < 256) {
            int grey = 8 + (n - 232) * 10;
            return rgb(grey, grey, grey);
        }
        return NO_COLOR;
    }

    private static int cube(int v) {
        return v == 0 ? 0 : 55 + v * 40;
    }

    private static int rgb(int r, int g, int b) {
        return 0xFF000000
                | (clamp(r) << 16) | (clamp(g) << 8) | clamp(b);
    }

    private static int clamp(int v) {
        return v < 0 ? 0 : (v > 255 ? 255 : v);
    }
}
