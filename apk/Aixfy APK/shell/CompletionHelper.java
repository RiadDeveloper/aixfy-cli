package com.riaddeveloper.aixfy;

import java.io.File;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.util.ArrayList;
import java.util.LinkedHashSet;
import java.util.List;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Word-based completion + MIT-annotation snippets for the editor —
 * the realistic 80% of IntelliSense without a language server (see the
 * research report: full LSP is explicitly out).
 *
 * <ul>
 *   <li>Words: every identifier already in the open file, so typing
 *       half a long annotation or method name and tapping "Word"
 *       completes it. Candidates are words the partial word is a
 *       prefix of, longest use first is overkill — alphabetical,
 *       capped, deduped.</li>
 *   <li>Snippets: the CLI already generates
 *       {@code .vscode/aixfy.code-snippets} for desktop VS Code
 *       ({@code aixfy ide} / sync); this reads that same file instead
 *       of re-authoring the data. The file is plain JSON and there is
 *       no JSON library in the app, so the parse is a small tolerant
 *       scanner over the generated shape ({@code "prefix": "..."},
 *       {@code "body": [...]}) — it skips anything it cannot read
 *       rather than failing. Snippet placeholders
 *       ({@code ${1:default}}, {@code $0}) expand to their default
 *       text on insert.</li>
 * </ul>
 */
public final class CompletionHelper {

    private CompletionHelper() {}

    /** One snippet entry from the generated snippets file. */
    public static final class Snippet {
        public final String prefix;
        public final String body;
        public final String description;

        public Snippet(String prefix, String body, String description) {
            this.prefix = prefix;
            this.body = body;
            this.description = description;
        }
    }

    private static final Pattern WORD = Pattern.compile("[A-Za-z_][A-Za-z0-9_]*");
    private static final Pattern PLACEHOLDER_DEFAULT = Pattern.compile("\\$\\{\\d+:([^}]*)\\}");
    private static final Pattern PLACEHOLDER_BARE = Pattern.compile("\\$\\{\\d+\\}|\\$\\d+");
    private static final int MAX_CANDIDATES = 20;

    /**
     * Words from the open text that start with {@code partial}
     * (case-insensitive), plus snippet prefixes that match. The partial
     * word itself is never offered back.
     */
    public static List<String> candidates(String text, String partial,
                                          List<Snippet> snippets) {
        Set<String> out = new LinkedHashSet<>();
        if (partial != null && !partial.isEmpty()) {
            String lower = partial.toLowerCase();
            if (snippets != null) {
                for (Snippet snippet : snippets) {
                    if (snippet.prefix.toLowerCase().startsWith(lower)) {
                        out.add(snippet.prefix);
                    }
                }
            }
            if (text != null) {
                Matcher m = WORD.matcher(text);
                while (m.find() && out.size() < MAX_CANDIDATES) {
                    String word = m.group();
                    if (word.length() >= partial.length() + 1
                            && word.toLowerCase().startsWith(lower)
                            && !word.equals(partial)) {
                        out.add(word);
                    }
                }
            }
        }
        return new ArrayList<>(out);
    }

    /** Finds the snippet whose prefix equals {@code text}, or null. */
    public static Snippet findSnippet(List<Snippet> snippets, String text) {
        if (snippets == null || text == null) {
            return null;
        }
        for (Snippet snippet : snippets) {
            if (snippet.prefix.equals(text)) {
                return snippet;
            }
        }
        return null;
    }

    /** {@code ${1:default}} → {@code default}; {@code $0} / {@code $1} → "". */
    public static String expandPlaceholders(String body) {
        if (body == null) {
            return "";
        }
        String out = PLACEHOLDER_DEFAULT.matcher(body).replaceAll("$1");
        return PLACEHOLDER_BARE.matcher(out).replaceAll("");
    }

    /**
     * Reads the project's generated {@code .vscode/aixfy.code-snippets}
     * (written by {@code aixfy ide} / sync). Empty list when the file is
     * missing or unreadable — completion still works from words alone.
     */
    public static List<Snippet> loadSnippets(File projectDir) {
        List<Snippet> out = new ArrayList<>();
        if (projectDir == null) {
            return out;
        }
        File file = new File(new File(projectDir, ".vscode"), "aixfy.code-snippets");
        if (!file.isFile() || file.length() > 1024 * 1024) {
            return out;
        }
        String json;
        try {
            json = new String(Files.readAllBytes(file.toPath()), StandardCharsets.UTF_8);
        } catch (IOException e) {
            return out;
        }
        int pos = 0;
        while (true) {
            int prefixKey = json.indexOf("\"prefix\"", pos);
            if (prefixKey < 0) {
                break;
            }
            int colon = json.indexOf(':', prefixKey + 8);
            if (colon < 0) {
                break;
            }
            String[] prefix = readJsonString(json, colon + 1);
            if (prefix == null) {
                break;
            }
            pos = Integer.parseInt(prefix[1]);
            int bodyKey = json.indexOf("\"body\"", pos);
            int nextPrefix = json.indexOf("\"prefix\"", pos);
            if (bodyKey < 0 || (nextPrefix >= 0 && nextPrefix < bodyKey)) {
                continue; // entry without a body — skip it
            }
            int bodyColon = json.indexOf(':', bodyKey + 6);
            if (bodyColon < 0) {
                break;
            }
            List<String> lines = readJsonStringArray(json, bodyColon + 1);
            if (lines == null) {
                break;
            }
            StringBuilder body = new StringBuilder();
            for (int i = 0; i < lines.size(); i++) {
                if (i > 0) {
                    body.append('\n');
                }
                body.append(lines.get(i));
            }
            out.add(new Snippet(prefix[0], body.toString(), ""));
        }
        return out;
    }

    /**
     * Reads a JSON string starting at or after {@code from}. Returns
     * {@code [value, endOffset]} or null when there is none.
     */
    private static String[] readJsonString(String json, int from) {
        int start = json.indexOf('"', from);
        if (start < 0) {
            return null;
        }
        StringBuilder out = new StringBuilder();
        for (int i = start + 1; i < json.length(); i++) {
            char c = json.charAt(i);
            if (c == '"') {
                return new String[]{out.toString(), String.valueOf(i + 1)};
            }
            if (c == '\\' && i + 1 < json.length()) {
                char esc = json.charAt(++i);
                switch (esc) {
                    case 'n': out.append('\n'); break;
                    case 't': out.append('\t'); break;
                    case 'r': out.append('\r'); break;
                    case '"': out.append('"'); break;
                    case '\\': out.append('\\'); break;
                    case '/': out.append('/'); break;
                    case 'u':
                        if (i + 4 < json.length()) {
                            try {
                                out.append((char) Integer.parseInt(
                                        json.substring(i + 1, i + 5), 16));
                                i += 4;
                            } catch (NumberFormatException e) {
                                out.append('u');
                            }
                        }
                        break;
                    default: out.append(esc); break;
                }
            } else {
                out.append(c);
            }
        }
        return null;
    }

    /** Reads a JSON array of strings starting at or after {@code from}. */
    private static List<String> readJsonStringArray(String json, int from) {
        int open = json.indexOf('[', from);
        if (open < 0) {
            return null;
        }
        List<String> out = new ArrayList<>();
        int pos = open + 1;
        while (true) {
            int next = json.indexOf('"', pos);
            int close = json.indexOf(']', pos);
            if (close < 0) {
                return null;
            }
            if (next < 0 || close < next) {
                return out; // empty array, or end of the array
            }
            String[] value = readJsonString(json, next);
            if (value == null) {
                return null;
            }
            out.add(value[0]);
            pos = Integer.parseInt(value[1]);
        }
    }
}
