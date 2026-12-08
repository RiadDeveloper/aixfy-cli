package com.riaddeveloper.aixfy;

import android.content.Context;
import android.text.Editable;
import android.text.Spannable;
import android.text.style.BackgroundColorSpan;
import android.text.style.ForegroundColorSpan;

import java.util.Arrays;
import java.util.HashSet;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Syntax highlighting for the editor: pure-Java spans, no library.
 *
 * <p>Languages are picked by file extension: Java / Kotlin / Xtend share
 * one C-like scanner (keywords, strings, char literals, line + block
 * comments, numbers, {@code @annotations}); XML gets tags / attributes /
 * strings / comments; YAML gets keys / strings / comments / numbers.
 * {@code .properties} and {@code .gradle} files are left plain, exactly
 * as the redesign brief says. Colours come from
 * {@code aixfy_syntax_*} in the active theme (light + night), so the
 * same code respects both themes.</p>
 *
 * <p>The caller debounces {@link #highlight} (re-highlighting the whole
 * text on every keystroke would stutter); {@link #refreshCursorSpans}
 * is cheap and runs on every cursor move. Both are no-ops above
 * {@link #MAX_HIGHLIGHT_CHARS} so a huge file never freezes the UI.</p>
 */
public final class SyntaxHighlighter {

    private SyntaxHighlighter() {}

    /** Above this many characters the editor stays plain (perf guard). */
    public static final int MAX_HIGHLIGHT_CHARS = 150_000;

    // --- span types: distinct classes so each pass can clear only its own
    static final class SyntaxSpan extends ForegroundColorSpan {
        SyntaxSpan(int color) { super(color); }
    }

    static final class CurrentLineSpan extends BackgroundColorSpan {
        CurrentLineSpan(int color) { super(color); }
    }

    static final class BracketSpan extends BackgroundColorSpan {
        BracketSpan(int color) { super(color); }
    }

    static final class FindSpan extends BackgroundColorSpan {
        FindSpan(int color) { super(color); }
    }

    static final class FindCurrentSpan extends BackgroundColorSpan {
        FindCurrentSpan(int color) { super(color); }
    }

    private static final Set<String> C_KEYWORDS = new HashSet<>(Arrays.asList(
            // Java
            "abstract", "assert", "boolean", "break", "byte", "case", "catch",
            "char", "class", "const", "continue", "default", "do", "double",
            "else", "enum", "extends", "final", "finally", "float", "for",
            "goto", "if", "implements", "import", "instanceof", "int",
            "interface", "long", "native", "new", "package", "private",
            "protected", "public", "return", "short", "static", "strictfp",
            "super", "switch", "synchronized", "this", "throw", "throws",
            "transient", "try", "void", "volatile", "while", "var", "record",
            "sealed", "permits", "yield", "true", "false", "null",
            // Kotlin extras
            "as", "fun", "in", "is", "object", "typealias", "typeof", "val",
            "when", "by", "constructor", "data", "delegate", "dynamic",
            "field", "file", "get", "init", "param", "property", "receiver",
            "set", "setparam", "where", "it", "out", "crossinline",
            "noinline", "reified", "sealed", "suspend", "tailrec",
            // Xtend extras
            "def", "extension", "override", "dispatch", "throws"
    ));

    private static final Pattern C_PATTERN;
    private static final Pattern XML_PATTERN = Pattern.compile(
            "<!--.*?-->|\"(?:[^\"\\\\\\n]|\\\\.)*\"|</?[A-Za-z][\\w:.-]*|[\\w:.-]+(?==)",
            Pattern.DOTALL);
    private static final Pattern YAML_PATTERN = Pattern.compile(
            "(?m)(#[^\\n]*)|(\"(?:[^\"\\\\\\n]|\\\\.)*\"|'(?:[^'\\\\\\n]|\\\\.)*')|"
            + "(^\\s*[\\w.-]+)(?=:)|\\b(\\d[\\w.]*)\\b|\\b(true|false|null)\\b");

    static {
        StringBuilder kw = new StringBuilder();
        for (String k : C_KEYWORDS) {
            if (kw.length() > 0) {
                kw.append('|');
            }
            kw.append(Pattern.quote(k));
        }
        C_PATTERN = Pattern.compile(
                "(//[^\\n]*)|(/\\*.*?\\*/)|(\"(?:[^\"\\\\\\n]|\\\\.)*\")"
                + "|('(?:[^'\\\\\\n]|\\\\.)*')|(@[A-Za-z_][A-Za-z0-9_]*)"
                + "|\\b(\\d[\\w.]*)\\b|\\b(" + kw + ")\\b",
                Pattern.DOTALL);
    }

    /** Language the highlighter picks for a file name. */
    public enum Language { C_LIKE, XML, YAML, PLAIN }

    public static Language languageFor(String fileName) {
        String name = fileName.toLowerCase();
        if (name.endsWith(".java") || name.endsWith(".kt") || name.endsWith(".kts")
                || name.endsWith(".xtend")) {
            return Language.C_LIKE;
        }
        if (name.endsWith(".xml")) {
            return Language.XML;
        }
        if (name.endsWith(".yml") || name.endsWith(".yaml")) {
            return Language.YAML;
        }
        return Language.PLAIN;
    }

    /**
     * Applies syntax spans to the whole text. Clears only the spans this
     * class owns; selection and the text itself are untouched.
     */
    public static void highlight(Context context, Editable text, String fileName) {
        clearSpans(text, SyntaxSpan.class);
        if (text.length() > MAX_HIGHLIGHT_CHARS) {
            return;
        }
        Language lang = languageFor(fileName);
        if (lang == Language.PLAIN) {
            return;
        }
        int keyword = color(context, R.color.aixfy_syntax_keyword);
        int string = color(context, R.color.aixfy_syntax_string);
        int comment = color(context, R.color.aixfy_syntax_comment);
        int number = color(context, R.color.aixfy_syntax_number);
        int annotation = color(context, R.color.aixfy_syntax_annotation);
        switch (lang) {
            case C_LIKE:
                Matcher m = C_PATTERN.matcher(text);
                while (m.find()) {
                    if (m.group(1) != null || m.group(2) != null) {
                        text.setSpan(new SyntaxSpan(comment), m.start(), m.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (m.group(3) != null || m.group(4) != null) {
                        text.setSpan(new SyntaxSpan(string), m.start(), m.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (m.group(5) != null) {
                        text.setSpan(new SyntaxSpan(annotation), m.start(), m.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (m.group(6) != null) {
                        text.setSpan(new SyntaxSpan(number), m.start(), m.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (m.group(7) != null) {
                        text.setSpan(new SyntaxSpan(keyword), m.start(), m.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                }
                break;
            case XML:
                Matcher x = XML_PATTERN.matcher(text);
                while (x.find()) {
                    String hit = x.group();
                    int c;
                    if (hit.startsWith("<!--")) {
                        c = comment;
                    } else if (hit.startsWith("\"")) {
                        c = string;
                    } else if (hit.startsWith("<")) {
                        c = keyword;
                    } else {
                        c = annotation; // attribute name
                    }
                    text.setSpan(new SyntaxSpan(c), x.start(), x.end(),
                            Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                }
                break;
            case YAML:
                Matcher y = YAML_PATTERN.matcher(text);
                while (y.find()) {
                    if (y.group(1) != null) {
                        text.setSpan(new SyntaxSpan(comment), y.start(), y.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (y.group(2) != null) {
                        text.setSpan(new SyntaxSpan(string), y.start(), y.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (y.group(3) != null) {
                        text.setSpan(new SyntaxSpan(keyword), y.start(), y.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (y.group(4) != null) {
                        text.setSpan(new SyntaxSpan(number), y.start(), y.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    } else if (y.group(5) != null) {
                        text.setSpan(new SyntaxSpan(annotation), y.start(), y.end(),
                                Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
                    }
                }
                break;
            default:
                break;
        }
    }

    /**
     * Current-line background + matching-bracket highlight for the cursor
     * position. Cheap: only touches the line and the bracket pair.
     */
    public static void refreshCursorSpans(Context context, Editable text, int cursor) {
        clearSpans(text, CurrentLineSpan.class);
        clearSpans(text, BracketSpan.class);
        if (text.length() > MAX_HIGHLIGHT_CHARS) {
            return;
        }
        if (cursor < 0 || cursor > text.length()) {
            return;
        }
        int lineColor = color(context, R.color.aixfy_editor_current_line);
        int lineStart = cursor;
        while (lineStart > 0 && text.charAt(lineStart - 1) != '\n') {
            lineStart--;
        }
        int lineEnd = cursor;
        while (lineEnd < text.length() && text.charAt(lineEnd) != '\n') {
            lineEnd++;
        }
        if (lineEnd > lineStart) {
            text.setSpan(new CurrentLineSpan(lineColor), lineStart, lineEnd,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
        int bracketColor = color(context, R.color.aixfy_editor_bracket_match);
        int match = findMatchingBracket(text, cursor);
        if (match >= 0) {
            int open = bracketAtCursor(text, cursor);
            text.setSpan(new BracketSpan(bracketColor), open, open + 1,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
            text.setSpan(new BracketSpan(bracketColor), match, match + 1,
                    Spannable.SPAN_EXCLUSIVE_EXCLUSIVE);
        }
    }

    /** Position of the bracket at/before the cursor, or -1. */
    private static int bracketAtCursor(Editable text, int cursor) {
        if (cursor > 0 && isBracket(text.charAt(cursor - 1))) {
            return cursor - 1;
        }
        if (cursor < text.length() && isBracket(text.charAt(cursor))) {
            return cursor;
        }
        return -1;
    }

    private static boolean isBracket(char c) {
        return "()[]{}".indexOf(c) >= 0;
    }

    /** Matching bracket position for the bracket at/before the cursor, or -1. */
    private static int findMatchingBracket(Editable text, int cursor) {
        int pos = bracketAtCursor(text, cursor);
        if (pos < 0) {
            return -1;
        }
        char open = text.charAt(pos);
        char close;
        int dir;
        switch (open) {
            case '(': close = ')'; dir = 1; break;
            case '[': close = ']'; dir = 1; break;
            case '{': close = '}'; dir = 1; break;
            case ')': close = '('; dir = -1; break;
            case ']': close = '['; dir = -1; break;
            case '}': close = '{'; dir = -1; break;
            default: return -1;
        }
        int depth = 0;
        if (dir > 0) {
            for (int i = pos; i < text.length(); i++) {
                char c = text.charAt(i);
                if (c == open) {
                    depth++;
                } else if (c == close && --depth == 0) {
                    return i;
                }
            }
        } else {
            for (int i = pos; i >= 0; i--) {
                char c = text.charAt(i);
                if (c == open) {
                    depth++;
                } else if (c == close && --depth == 0) {
                    return i;
                }
            }
        }
        return -1;
    }

    static <T> void clearSpans(Editable text, Class<T> type) {
        for (Object span : text.getSpans(0, text.length(), type)) {
            text.removeSpan(span);
        }
    }

    @SuppressWarnings("deprecation")
    private static int color(Context context, int res) {
        return context.getResources().getColor(res);
    }
}
