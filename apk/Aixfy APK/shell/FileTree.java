package com.riaddeveloper.aixfy;

import java.io.File;
import java.util.Arrays;
import java.util.Comparator;
import java.util.HashSet;
import java.util.List;
import java.util.Set;

/**
 * The project's file-tree walks, as pure Java (no Android imports)
 * so they are JVM-testable. Every walk is hardened the same way:
 *
 * <ul>
 *   <li>a null {@code listFiles()} result is an empty directory;</li>
 *   <li>{@code SecurityException} (or any {@code RuntimeException})
 *       from {@code listFiles()} is treated as an empty directory;</li>
 *   <li>visited canonical paths break symlink cycles;</li>
 *   <li>a max depth ({@link #DEFAULT_MAX_DEPTH}) bounds very deep
 *       trees, so a pathological project cannot blow the stack.</li>
 * </ul>
 *
 * <p>Ordering is part of the contract: {@link #walk} lists
 * directories first, then files, each group in case-insensitive
 * name order; {@link #walkFiles} and {@link #walkDirs} sort by
 * name only. Hidden names are skipped everywhere.</p>
 */
public final class FileTree {

    /** Deepest tree level listed (entries at this depth are kept). */
    public static final int DEFAULT_MAX_DEPTH = 64;

    /** One listed entry: the file and its depth below the walk root. */
    public static final class Entry {
        public final File file;
        public final int depth;

        public Entry(File file, int depth) {
            this.file = file;
            this.depth = depth;
        }
    }

    /** Decides whether the walk descends into a listed directory. */
    public interface DescendFilter {
        boolean descendInto(File dir);
    }

    private FileTree() {}

    /**
     * Depth-first pre-order walk: every child of {@code root} is
     * listed (directories first, case-insensitive name order),
     * descending into each directory unless {@code filter} says not
     * to (a null filter descends everywhere).
     */
    public static void walk(File root, Set<String> hiddenNames, int maxDepth,
                            DescendFilter filter, List<Entry> out) {
        walkInto(root, 0, hiddenNames, maxDepth, filter, new HashSet<String>(), out);
    }

    /** {@link #walk(File, Set, int, DescendFilter, List)} that descends everywhere. */
    public static void walk(File root, Set<String> hiddenNames, int maxDepth,
                            List<Entry> out) {
        walk(root, hiddenNames, maxDepth, null, out);
    }

    /**
     * Flat list of every file under {@code root} (directories are
     * descended into but never listed), in case-insensitive name
     * order, stopping once {@code cap} files are collected.
     */
    public static void walkFiles(File root, Set<String> hiddenNames, int maxDepth,
                                 int cap, List<File> out) {
        walkFilesInto(root, 0, hiddenNames, maxDepth, cap, new HashSet<String>(), out);
    }

    /**
     * Every directory under {@code root}, {@code root} itself first,
     * in case-insensitive name order.
     */
    public static void walkDirs(File root, Set<String> hiddenNames, int maxDepth,
                                List<File> out) {
        walkDirsInto(root, 0, hiddenNames, maxDepth, new HashSet<String>(), out);
    }

    private static void walkInto(File dir, int depth, Set<String> hiddenNames,
                                 int maxDepth, DescendFilter filter,
                                 Set<String> visited, List<Entry> out) {
        if (dir == null || depth > maxDepth || !markVisited(dir, visited)) {
            return;
        }
        File[] children = listChildren(dir);
        if (children == null) {
            return;
        }
        Arrays.sort(children, (a, b) -> {
            if (a.isDirectory() != b.isDirectory()) {
                return a.isDirectory() ? -1 : 1; // directories first
            }
            return a.getName().compareToIgnoreCase(b.getName());
        });
        for (File child : children) {
            if (isHidden(child, hiddenNames)) {
                continue;
            }
            out.add(new Entry(child, depth));
            if (child.isDirectory()
                    && (filter == null || filter.descendInto(child))) {
                walkInto(child, depth + 1, hiddenNames, maxDepth, filter, visited, out);
            }
        }
    }

    private static void walkFilesInto(File dir, int depth, Set<String> hiddenNames,
                                      int maxDepth, int cap,
                                      Set<String> visited, List<File> out) {
        if (dir == null || depth > maxDepth || out.size() >= cap
                || !markVisited(dir, visited)) {
            return;
        }
        File[] children = listChildren(dir);
        if (children == null || out.size() >= cap) {
            return;
        }
        Arrays.sort(children,
                Comparator.comparing(File::getName, String.CASE_INSENSITIVE_ORDER));
        for (File child : children) {
            if (out.size() >= cap) {
                return;
            }
            if (isHidden(child, hiddenNames)) {
                continue;
            }
            if (child.isDirectory()) {
                walkFilesInto(child, depth + 1, hiddenNames, maxDepth, cap, visited, out);
            } else {
                out.add(child);
            }
        }
    }

    private static void walkDirsInto(File dir, int depth, Set<String> hiddenNames,
                                     int maxDepth, Set<String> visited, List<File> out) {
        if (dir == null || depth > maxDepth || !markVisited(dir, visited)) {
            return;
        }
        out.add(dir);
        File[] children = listChildren(dir);
        if (children == null) {
            return;
        }
        Arrays.sort(children,
                Comparator.comparing(File::getName, String.CASE_INSENSITIVE_ORDER));
        for (File child : children) {
            if (child.isDirectory() && !isHidden(child, hiddenNames)) {
                walkDirsInto(child, depth + 1, hiddenNames, maxDepth, visited, out);
            }
        }
    }

    /** Null-safe listFiles: null or any failure reads as "no children". */
    private static File[] listChildren(File dir) {
        try {
            return dir.listFiles();
        } catch (RuntimeException e) {
            // SecurityException on a restricted directory, and anything
            // else the filesystem throws: treat as empty, never crash.
            return null;
        }
    }

    /**
     * Records the dir's canonical path; returns false when it was
     * already visited (a symlink cycle). A canonical-path failure
     * falls back to the absolute path so the guard still works.
     */
    private static boolean markVisited(File dir, Set<String> visited) {
        String path;
        try {
            path = dir.getCanonicalPath();
        } catch (Exception e) {
            path = dir.getAbsolutePath();
        }
        return visited.add(path);
    }

    private static boolean isHidden(File file, Set<String> hiddenNames) {
        return hiddenNames != null && hiddenNames.contains(file.getName());
    }
}
