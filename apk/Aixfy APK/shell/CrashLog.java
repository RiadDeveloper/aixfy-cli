package com.riaddeveloper.aixfy;

import android.content.Context;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.PrintWriter;
import java.io.StringWriter;
import java.text.SimpleDateFormat;
import java.util.Date;
import java.util.Locale;

/**
 * Crash evidence, kept on the phone: every crash the app records
 * lands in {@code <filesDir>/crash-log.txt}, readable from
 * Settings &gt; Diagnostics &gt; Crash log (view / share / clear).
 *
 * <p>The log never swallows a crash: {@link #install} chains to the
 * previously installed default handler after writing, so the app
 * still dies visibly on something truly unexpected — the log is
 * only the evidence of what happened. Logging itself never throws:
 * every failure here is swallowed, because a logger must never be
 * the thing that crashes the app.</p>
 */
public final class CrashLog {

    private static final String FILE_NAME = "crash-log.txt";
    /** Over this size the file is trimmed back to {@link #KEEP_BYTES}. */
    private static final long MAX_BYTES = 256 * 1024;
    private static final long KEEP_BYTES = 128 * 1024;

    private static boolean installed;
    private static Thread.UncaughtExceptionHandler previousHandler;

    private CrashLog() {}

    /**
     * Installs the default uncaught-exception handler: it logs the
     * throwable, then delegates to whatever handler was installed
     * before (the system one, which still kills the process).
     * Safe to call on every launch — only the first call installs.
     */
    public static synchronized void install(Context context) {
        if (installed) {
            return;
        }
        installed = true;
        final Context app = context.getApplicationContext();
        previousHandler = Thread.getDefaultUncaughtExceptionHandler();
        Thread.setDefaultUncaughtExceptionHandler((thread, throwable) -> {
            try {
                log(app, throwable);
            } catch (Throwable ignored) {
                // Logging must never interfere with the crash itself.
            }
            if (previousHandler != null) {
                previousHandler.uncaughtException(thread, throwable);
            }
        });
    }

    /**
     * Short, screenshot-readable description of a failure: the
     * exception's simple name and message, plus the first two
     * causes the same way ("Caused by: ..."). A
     * NoClassDefFoundError names the missing class in its
     * message, and an ExceptionInInitializerError carries its
     * real failure only as its cause — without the chain the
     * Toast says nothing actionable. Each message is collapsed
     * to one line and truncated to ~120 characters so the whole
     * Toast still fits in a screenshot.
     */
    public static String shortCauseChain(Throwable throwable) {
        if (throwable == null) {
            return "";
        }
        StringBuilder out = new StringBuilder();
        appendCause(out, throwable);
        Throwable cause = throwable.getCause();
        int shown = 0;
        while (cause != null && shown < 2) {
            out.append(" — Caused by: ");
            appendCause(out, cause);
            cause = cause.getCause();
            shown++;
        }
        return out.toString();
    }

    private static void appendCause(StringBuilder out, Throwable throwable) {
        out.append(throwable.getClass().getSimpleName());
        String message = throwable.getMessage();
        if (message != null && !message.isEmpty()) {
            message = message.replaceAll("\\s+", " ").trim();
            if (message.length() > 120) {
                message = message.substring(0, 120) + "…";
            }
            out.append(": ").append(message);
        }
    }

    /** Appends a throwable (timestamp + full stack trace) to the log. */
    public static void log(Context context, Throwable throwable) {
        if (throwable == null) {
            return;
        }
        StringWriter writer = new StringWriter();
        PrintWriter out = new PrintWriter(writer);
        throwable.printStackTrace(out);
        out.flush();
        log(context, writer.toString());
    }

    /** Appends a plain-text entry (timestamp + text) to the log. */
    public static void log(Context context, String text) {
        if (context == null || text == null) {
            return;
        }
        try {
            File file = logFile(context);
            trimIfNeeded(file);
            String entry = timestamp() + "\n" + text;
            if (!entry.endsWith("\n")) {
                entry += "\n";
            }
            try (FileOutputStream stream = new FileOutputStream(file, true)) {
                stream.write(entry.getBytes("UTF-8"));
            }
        } catch (Throwable ignored) {
            // The crash log must never crash the app.
        }
    }

    /** How many crash entries the log holds (lines starting "--- "). */
    public static int countEvents(Context context) {
        String tail = readTail(context, Integer.MAX_VALUE);
        if (tail.isEmpty()) {
            return 0;
        }
        int count = 0;
        for (String line : tail.split("\n")) {
            if (line.startsWith("--- ")) {
                count++;
            }
        }
        return count;
    }

    /** The last {@code maxChars} characters of the log, or "" when none. */
    public static String readTail(Context context, int maxChars) {
        if (context == null || maxChars <= 0) {
            return "";
        }
        try {
            File file = logFile(context);
            if (!file.isFile()) {
                return "";
            }
            byte[] bytes = readAll(file);
            String text = new String(bytes, "UTF-8");
            if (text.length() <= maxChars) {
                return text;
            }
            return text.substring(text.length() - maxChars);
        } catch (Throwable ignored) {
            return "";
        }
    }

    /** Deletes the log file. Best effort — a failure is silent. */
    public static void clear(Context context) {
        if (context == null) {
            return;
        }
        try {
            logFile(context).delete();
        } catch (Throwable ignored) {
            // Best effort only.
        }
    }

    private static File logFile(Context context) {
        return new File(context.getFilesDir(), FILE_NAME);
    }

    private static String timestamp() {
        return "--- " + new SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.US)
                .format(new Date()) + " ---";
    }

    /**
     * When the file is over the cap, drops the oldest half: rewrites
     * it keeping the last {@link #KEEP_BYTES} bytes, starting at the
     * next newline so the kept part begins at an entry boundary.
     */
    private static void trimIfNeeded(File file) {
        try {
            if (!file.isFile() || file.length() <= MAX_BYTES) {
                return;
            }
            byte[] bytes = readAll(file);
            int keepFrom = bytes.length - (int) KEEP_BYTES;
            if (keepFrom < 0) {
                keepFrom = 0;
            }
            // Advance to the next line start so no entry is half-kept.
            while (keepFrom < bytes.length && bytes[keepFrom] != '\n') {
                keepFrom++;
            }
            if (keepFrom < bytes.length) {
                keepFrom++; // skip the newline itself
            }
            try (FileOutputStream stream = new FileOutputStream(file, false)) {
                stream.write(bytes, keepFrom, bytes.length - keepFrom);
            }
        } catch (Throwable ignored) {
            // Trimming is best effort; the append below still runs.
        }
    }

    private static byte[] readAll(File file) throws IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        try (FileInputStream in = new FileInputStream(file)) {
            byte[] buf = new byte[8192];
            int read;
            while ((read = in.read(buf)) > 0) {
                out.write(buf, 0, read);
            }
        }
        return out.toByteArray();
    }
}
