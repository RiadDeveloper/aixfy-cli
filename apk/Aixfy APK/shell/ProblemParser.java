package com.riaddeveloper.aixfy;

import java.io.File;
import java.util.ArrayList;
import java.util.List;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Parses {@code file:line} diagnostics out of CLI output — the
 * Problems panel's input. No language server: the panel reuses what
 * the CLI already prints.
 *
 * <p>Understood shapes (all with ANSI colour codes stripped first):</p>
 * <ul>
 *   <li>javac: {@code src/com/example/Foo.java:23: error: ';' expected}
 *       (column optional: {@code Foo.java:23:5: error: ...})</li>
 *   <li>kotlinc: {@code e: src/Foo.kt: (23, 5): ...} / {@code w: ...}</li>
 *   <li>plain: {@code path/to/file.java:23: message}</li>
 *   <li>project-level: {@code ERROR: ...} / {@code WARNING: ...} /
 *       {@code - ...} list items (e.g. {@code aixfy check} failures) —
 *       these carry no file, so tapping one just shows the message.</li>
 * </ul>
 * Relative paths resolve against the project directory. Lines whose
 * path does not look like a source file are ignored rather than
 * guessed at.
 */
public final class ProblemParser {

    private ProblemParser() {}

    /** One parsed diagnostic. {@code file} is null for project-level ones. */
    public static final class Problem {
        public final File file;      // null when the line names no file
        public final int line;       // 1-based, 0 when unknown
        public final int column;     // 1-based, 0 when unknown
        public final String message;
        public final boolean error;  // false = warning / note

        public Problem(File file, int line, int column, String message, boolean error) {
            this.file = file;
            this.line = line;
            this.column = column;
            this.message = message;
            this.error = error;
        }

        /**
         * Short "path:line:column" label for the panel row (column
         * only when known), or "Project".
         */
        public String locationLabel(File projectDir) {
            if (file == null) {
                return "Project";
            }
            String path = file.getAbsolutePath();
            if (projectDir != null) {
                String base = projectDir.getAbsolutePath();
                if (path.startsWith(base + File.separator)) {
                    path = path.substring(base.length() + 1);
                }
            }
            if (line <= 0) {
                return path;
            }
            return column > 0
                    ? path + ":" + line + ":" + column
                    : path + ":" + line;
        }

        /** One-line copy text: {@code path:line:column — message}. */
        public String copyText(File projectDir) {
            return locationLabel(projectDir) + " — " + message;
        }
    }

    private static final Pattern ANSI = Pattern.compile("\u001B\\[[0-9;]*[A-Za-z]");

    /** kotlinc: {@code e: path: (line, col): message} */
    private static final Pattern KOTLIN = Pattern.compile(
            "^[eEwW]:\\s*(.+?):\\s*\\((\\d+),\\s*(\\d+)\\):\\s*(.*)$");
    /** kotlinc without the severity prefix: {@code path: (line, col): message} */
    private static final Pattern KOTLIN_PLAIN = Pattern.compile(
            "^(.+?):\\s*\\((\\d+),\\s*(\\d+)\\):\\s*(.*)$");
    /** javac / plain: {@code path:line[:col]: [error|warning:] message} */
    private static final Pattern FILE_LINE = Pattern.compile(
            "^(.+?):(\\d+):(?:\\s*(\\d+):)?\\s*(?:(error|warning|note):\\s*)?(.*)$");
    /** project-level: {@code ERROR: ...} / {@code WARNING: ...} / {@code - ...} */
    private static final Pattern PROJECT_LEVEL = Pattern.compile(
            "^(?:ERROR|error|WARNING|warning):\\s*(.+)$|^\\s*-\\s+(.+)$");

    private static final String[] SOURCE_SUFFIXES = {
            ".java", ".kt", ".kts", ".xtend", ".xml", ".yml", ".yaml",
            ".gradle", ".properties", ".json"
    };

    /** Parses every problem in multi-line CLI output. */
    public static List<Problem> parse(String output, File projectDir) {
        List<Problem> out = new ArrayList<>();
        if (output == null) {
            return out;
        }
        for (String rawLine : output.split("\n")) {
            Problem p = parseLine(rawLine, projectDir);
            if (p != null) {
                out.add(p);
            }
        }
        return out;
    }

    /** Parses one output line, or null when it carries no diagnostic. */
    public static Problem parseLine(String rawLine, File projectDir) {
        if (rawLine == null) {
            return null;
        }
        String line = ANSI.matcher(rawLine).replaceAll("").trim();
        if (line.isEmpty()) {
            return null;
        }
        Matcher kotlin = KOTLIN.matcher(line);
        if (kotlin.matches()) {
            File file = resolve(projectDir, kotlin.group(1));
            if (file == null) {
                return null;
            }
            return new Problem(file, parseInt(kotlin.group(2)), parseInt(kotlin.group(3)),
                    kotlin.group(4).trim(),
                    !line.startsWith("w:") && !line.startsWith("W:"));
        }
        Matcher kotlinPlain = KOTLIN_PLAIN.matcher(line);
        if (kotlinPlain.matches()) {
            String path = kotlinPlain.group(1).trim();
            if (!looksLikeSourcePath(path)) {
                return null;
            }
            File file = resolve(projectDir, path);
            if (file == null) {
                return null;
            }
            return new Problem(file, parseInt(kotlinPlain.group(2)),
                    parseInt(kotlinPlain.group(3)), kotlinPlain.group(4).trim(), true);
        }
        Matcher fileLine = FILE_LINE.matcher(line);
        if (fileLine.matches()) {
            String path = fileLine.group(1).trim();
            String severity = fileLine.group(4);
            String message = fileLine.group(5).trim();
            if (message.isEmpty() || !looksLikeSourcePath(path)) {
                return null;
            }
            // javac prints the "N errors" summary as "3 errors" — not file:line.
            File file = resolve(projectDir, path);
            if (file == null) {
                return null;
            }
            int col = fileLine.group(3) != null ? parseInt(fileLine.group(3)) : 0;
            boolean error = severity == null || !"warning".equalsIgnoreCase(severity)
                    && !"note".equalsIgnoreCase(severity);
            return new Problem(file, parseInt(fileLine.group(2)), col, message, error);
        }
        Matcher project = PROJECT_LEVEL.matcher(line);
        if (project.matches()) {
            String message = project.group(1) != null ? project.group(1) : project.group(2);
            if (message != null && !message.trim().isEmpty()) {
                boolean error = !line.toLowerCase().startsWith("warning");
                return new Problem(null, 0, 0, message.trim(), error);
            }
        }
        return null;
    }

    private static boolean looksLikeSourcePath(String path) {
        if (path.contains(" ") || path.isEmpty()) {
            return false;
        }
        String lower = path.toLowerCase();
        for (String suffix : SOURCE_SUFFIXES) {
            if (lower.endsWith(suffix)) {
                return true;
            }
        }
        return false;
    }

    /** Resolves a (usually project-relative) path, or null if unusable. */
    private static File resolve(File projectDir, String path) {
        if (path == null || path.isEmpty()) {
            return null;
        }
        File file = new File(path);
        if (!file.isAbsolute() && projectDir != null) {
            file = new File(projectDir, path);
        }
        return file;
    }

    private static int parseInt(String value) {
        try {
            return Integer.parseInt(value);
        } catch (NumberFormatException e) {
            return 0;
        }
    }
}
