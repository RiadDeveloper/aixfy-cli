package com.riaddeveloper.aixfy;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Typeface;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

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

    /**
     * Clone input the CLI accepts: a full URL, the SSH form,
     * github.com/owner/repo, or owner/repo shorthand (the CLI
     * normalises all of these to https).
     */
    public static boolean isCloneInput(String text) {
        if (text == null) {
            return false;
        }
        String t = text.trim();
        if (t.contains("://") || t.startsWith("git@")) {
            return deriveCloneName(t) != null;
        }
        String[] parts = t.split("/");
        if (parts.length == 2) {
            return !parts[0].isEmpty() && !parts[1].isEmpty()
                    && !parts[0].contains(".") && !t.contains(" ");
        }
        return parts.length >= 3 && parts[0].contains(".")
                && deriveCloneName(t) != null;
    }

    /**
     * A git failure with the real reason on screen: the full CLI
     * output in a scrollable, selectable dialog with a Copy
     * button — never a bare "Git failed" toast hiding the cause
     * (phone report 2026-12-25).
     */
    public static void showGitError(Activity activity, String output) {
        String text = output == null ? "" : output.trim();
        if (text.isEmpty()) {
            text = activity.getString(R.string.git_failed_short);
        }
        TextView view = new TextView(activity);
        view.setText(text);
        view.setTextSize(13);
        view.setTypeface(Typeface.MONOSPACE);
        view.setTextColor(activity.getColor(R.color.aixfy_on_surface));
        view.setTextIsSelectable(true);
        int pad = Math.round(16 * activity.getResources()
                .getDisplayMetrics().density);
        view.setPadding(pad, pad, pad, pad);
        ScrollView scroll = new ScrollView(activity);
        scroll.addView(view);
        final String copyText = text;
        new AlertDialog.Builder(activity)
                .setTitle(R.string.git_failed_title)
                .setView(scroll)
                .setPositiveButton(android.R.string.ok, null)
                .setNeutralButton(R.string.git_copy_output, (d, which) -> {
                    ClipboardManager clipboard = (ClipboardManager)
                            activity.getSystemService(Context.CLIPBOARD_SERVICE);
                    if (clipboard != null) {
                        clipboard.setPrimaryClip(
                                ClipData.newPlainText("git output", copyText));
                        Toast.makeText(activity, R.string.git_copied,
                                Toast.LENGTH_SHORT).show();
                    }
                })
                .show();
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
