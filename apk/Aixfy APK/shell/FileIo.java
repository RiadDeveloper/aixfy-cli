package com.riaddeveloper.aixfy;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.RandomAccessFile;

/**
 * Small file helpers the shell shares, written against APIs that
 * exist on the app's minSdk (24, Android 7): the newer
 * java.nio.file helpers only arrived in API 26 and crash there
 * with NoSuchMethodError. Pure Java, no Android classes —
 * unit-testable on a plain JVM. package-apk scans the shell
 * sources for the API-26+ spellings so they cannot creep back.
 */
public final class FileIo {

    private FileIo() {}

    /** Reads a whole file. */
    public static byte[] readFileBytes(File file) throws IOException {
        try (InputStream in = new FileInputStream(file)) {
            ByteArrayOutputStream out = new ByteArrayOutputStream(
                    (int) Math.min(Math.max(file.length(), 32), 1 << 20));
            byte[] buf = new byte[8192];
            int n;
            while ((n = in.read(buf)) > 0) {
                out.write(buf, 0, n);
            }
            return out.toByteArray();
        }
    }

    /**
     * Writes {@code data} to {@code file} atomically: a temp file
     * in the same directory is written and fsynced, then renamed
     * over the target, so a crash or a full disk mid-save leaves
     * the old file intact instead of a truncated one. The rename
     * is the atomic step; where the filesystem refuses to rename
     * over an existing file (some shared-storage mounts), the
     * temp is copied over as a fallback — still correct, just not
     * atomic. Directory fsync is best-effort.
     */
    public static void writeAtomically(File file, byte[] data) throws IOException {
        File parent = file.getAbsoluteFile().getParentFile();
        if (parent != null && !parent.isDirectory() && !parent.mkdirs()) {
            throw new IOException("Could not create " + parent.getAbsolutePath());
        }
        File tmp = new File(parent, "." + file.getName()
                + ".aixfy-tmp-" + System.nanoTime());
        try {
            try (FileOutputStream out = new FileOutputStream(tmp)) {
                out.write(data);
                out.flush();
                try {
                    out.getFD().sync();
                } catch (IOException ignored) {
                    // fsync is best-effort (some mounts refuse it);
                    // the rename below is what makes the save atomic.
                }
            }
            if (!tmp.renameTo(file)) {
                // Rename-over refused: copy over, then drop the temp.
                try (InputStream in = new FileInputStream(tmp);
                     FileOutputStream out = new FileOutputStream(file)) {
                    byte[] buf = new byte[8192];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        out.write(buf, 0, n);
                    }
                    out.flush();
                    try {
                        out.getFD().sync();
                    } catch (IOException ignored) {
                    }
                }
            }
            syncDirQuietly(parent);
        } finally {
            if (tmp.exists()) {
                tmp.delete();
            }
        }
    }

    private static void syncDirQuietly(File dir) {
        if (dir == null) {
            return;
        }
        try (RandomAccessFile raf = new RandomAccessFile(dir, "r")) {
            raf.getFD().sync();
        } catch (IOException | RuntimeException ignored) {
            // Best effort only.
        }
    }

    /**
     * True when {@code file} itself is a symbolic link (a symlinked
     * parent directory does not count — /sdcard is one on most
     * phones). Compares the canonical path against the canonical
     * parent plus the file's own name, the API-24-safe spelling.
     */
    public static boolean isSymlink(File file) {
        try {
            File abs = file.getAbsoluteFile();
            File parent = abs.getParentFile();
            if (parent == null) {
                return false;
            }
            File expected = new File(parent.getCanonicalFile(), abs.getName());
            return !expected.equals(abs.getCanonicalFile());
        } catch (IOException e) {
            return false;
        }
    }

    /**
     * Deletes a file or tree without following symlinks: a symlink
     * (to a file or a directory, wherever it points) is unlinked
     * itself, never emptied through. Best effort, like the
     * recursive deletes this replaces.
     */
    public static void deleteTreeNoFollow(File file) {
        if (file == null) {
            return;
        }
        if (!isSymlink(file) && file.isDirectory()) {
            File[] children = file.listFiles();
            if (children != null) {
                for (File child : children) {
                    deleteTreeNoFollow(child);
                }
            }
        }
        file.delete();
    }

    /** {@code child} relative to {@code root} (both absolute), '/'-joined. */
    public static String relativePath(File root, File child) {
        String rootPath = root.getAbsolutePath();
        String childPath = child.getAbsolutePath();
        if (childPath.equals(rootPath)) {
            return "";
        }
        String prefix = rootPath.endsWith(File.separator)
                ? rootPath : rootPath + File.separator;
        if (childPath.startsWith(prefix)) {
            return childPath.substring(prefix.length());
        }
        return childPath;
    }
}
