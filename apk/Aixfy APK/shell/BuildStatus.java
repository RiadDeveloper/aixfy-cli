package com.riaddeveloper.aixfy;

import android.content.Context;
import android.content.SharedPreferences;

import java.io.File;
import java.text.SimpleDateFormat;
import java.util.Date;
import java.util.Locale;

/**
 * The last build result per project, kept in the shared
 * {@code aixfy_prefs} file so the home list can show it without
 * opening the terminal. Recorded by {@link TerminalActivity} when a
 * build exits; read by {@link MainActivity} when it lists projects.
 *
 * <p>Storage: one key per project, {@code last_build|<absolute path>},
 * value {@code ok|<millis>|<aix name>|<bytes>} on success or
 * {@code fail|<millis>} on failure. A cancelled build records
 * nothing — the previous result stays. Parsing and formatting are
 * pure Java (no Android calls) so the harness can test them.
 */
public final class BuildStatus {

    private static final String PREFS_NAME = "aixfy_prefs";
    private static final String KEY_PREFIX = "last_build|";

    private BuildStatus() {
    }

    /** One recorded build result, or null when none was recorded. */
    public static final class Status {
        public final boolean ok;
        public final long timeMs;
        /** .aix file name, success only. */
        public final String aixName;
        /** .aix size in bytes, success only. */
        public final long bytes;

        Status(boolean ok, long timeMs, String aixName, long bytes) {
            this.ok = ok;
            this.timeMs = timeMs;
            this.aixName = aixName;
            this.bytes = bytes;
        }
    }

    /** Records a successful build of {@code aixFile} for the project. */
    public static void recordSuccess(Context ctx, File projectDir, File aixFile) {
        if (ctx == null || projectDir == null || aixFile == null) {
            return;
        }
        String value = "ok|" + System.currentTimeMillis() + "|"
                + aixFile.getName() + "|" + aixFile.length();
        prefs(ctx).edit().putString(KEY_PREFIX + projectDir.getAbsolutePath(), value).apply();
    }

    /** Records a failed build for the project. */
    public static void recordFailure(Context ctx, File projectDir) {
        if (ctx == null || projectDir == null) {
            return;
        }
        String value = "fail|" + System.currentTimeMillis();
        prefs(ctx).edit().putString(KEY_PREFIX + projectDir.getAbsolutePath(), value).apply();
    }

    /** The last recorded build for the project, or null when none. */
    public static Status get(Context ctx, File projectDir) {
        if (ctx == null || projectDir == null) {
            return null;
        }
        String raw = prefs(ctx).getString(KEY_PREFIX + projectDir.getAbsolutePath(), null);
        return parse(raw);
    }

    /** Parses a stored value; null or malformed input returns null. */
    public static Status parse(String raw) {
        if (raw == null || raw.isEmpty()) {
            return null;
        }
        String[] parts = raw.split("\\|", -1);
        try {
            if (parts.length >= 2 && "fail".equals(parts[0])) {
                return new Status(false, Long.parseLong(parts[1]), null, 0);
            }
            if (parts.length >= 4 && "ok".equals(parts[0])) {
                return new Status(true, Long.parseLong(parts[1]),
                        parts[2], Long.parseLong(parts[3]));
            }
        } catch (NumberFormatException ignored) {
            // Malformed value — treat as no record.
        }
        return null;
    }

    /**
     * The one line the home list shows under the project name, e.g.
     * {@code "Built 12:04 ✓ · 52.3 KB"} or {@code "Build failed · 12:04"}.
     * Null when there is no record.
     */
    public static String format(Status status) {
        if (status == null) {
            return null;
        }
        String time = new SimpleDateFormat("HH:mm", Locale.ROOT)
                .format(new Date(status.timeMs));
        if (status.ok) {
            return "Built " + time + " ✓ · " + formatBytes(status.bytes);
        }
        return "Build failed · " + time;
    }

    /** Same shape as TerminalActivity's formatter (kept local: pure Java). */
    static String formatBytes(long bytes) {
        if (bytes < 1024) {
            return bytes + " B";
        }
        if (bytes < 1024 * 1024) {
            return String.format(Locale.ROOT, "%.1f KB", bytes / 1024.0);
        }
        return String.format(Locale.ROOT, "%.2f MB", bytes / (1024.0 * 1024.0));
    }

    private static SharedPreferences prefs(Context ctx) {
        return ctx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
    }
}
