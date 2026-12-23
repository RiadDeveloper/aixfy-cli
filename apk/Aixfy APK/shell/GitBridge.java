package com.riaddeveloper.aixfy;

import java.io.File;

/**
 * Small helpers for the source-control screen. The git work itself
 * runs inside the CLI ({@code aixfy git ...}, pure Go, no git binary
 * needed on the phone); the connected GitHub account lives in
 * {@link GitHubAccount}, its token encrypted with an Android
 * Keystore key and passed to the CLI through the environment only.
 */
public final class GitBridge {

    private GitBridge() {
    }

    /**
     * Folder name a clone of {@code url} would create: the last path
     * segment, minus a trailing {@code .git}. Returns null when no
     * usable name can be derived.
     */
    public static String deriveCloneName(String url) {
        if (url == null) {
            return null;
        }
        String trimmed = url.trim();
        while (trimmed.endsWith("/")) {
            trimmed = trimmed.substring(0, trimmed.length() - 1);
        }
        if (trimmed.isEmpty()) {
            return null;
        }
        int slash = Math.max(trimmed.lastIndexOf('/'), trimmed.lastIndexOf(':'));
        String name = slash >= 0 ? trimmed.substring(slash + 1) : trimmed;
        if (name.endsWith(".git")) {
            name = name.substring(0, name.length() - 4);
        }
        if (name.isEmpty() || name.contains("..") || name.contains("/")) {
            return null;
        }
        return name;
    }

    /** True when {@code dir} is (or is inside) a git working tree. */
    public static boolean isRepo(File dir) {
        if (dir == null || !dir.isDirectory()) {
            return false;
        }
        File current = dir;
        while (current != null) {
            if (new File(current, ".git").exists()) {
                return true;
            }
            current = current.getParentFile();
        }
        return false;
    }
}
