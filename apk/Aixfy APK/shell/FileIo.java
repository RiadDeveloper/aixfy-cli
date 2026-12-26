package com.riaddeveloper.aixfy;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.RandomAccessFile;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;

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

    /** Progress of a tree delete, called from worker threads. */
    public interface DeleteProgress {
        /** Still walking the tree; {@code found} items so far. */
        void onCounting(int found);

        /** Deleting: {@code done} of {@code total} items gone. */
        void onDeleting(int done, int total);
    }

    /** How a tree delete ended. */
    public static final class DeleteResult {
        public final int total;
        public final int deleted;
        public final int failed;
        public final boolean cancelled;

        DeleteResult(int total, int deleted, int failed, boolean cancelled) {
            this.total = total;
            this.deleted = deleted;
            this.failed = failed;
            this.cancelled = cancelled;
        }

        public boolean complete() {
            return !cancelled && failed == 0;
        }
    }

    /**
     * Deletes a file or tree without following symlinks: a symlink
     * (to a file or a directory, wherever it points) is unlinked
     * itself, never emptied through. Best effort, like the
     * recursive deletes this replaces.
     */
    public static void deleteTreeNoFollow(File file) {
        deleteTreeFast(file, null, null);
    }

    /**
     * Fast tree delete for big projects. The old recursive delete
     * resolved the canonical path of every file (very slow on
     * shared storage) and blew the stack on deep folders, so a
     * large project froze the app and then got it killed.
     *
     * <p>This walks the tree once with an explicit stack — only
     * directories pay the symlink check, plain files never do —
     * then deletes the files with a few workers in parallel and
     * the folders deepest-first. Progress is reported as it goes,
     * and {@code cancelled} stops it between items, leaving
     * whatever is left in place for the caller to restore.</p>
     */
    public static DeleteResult deleteTreeFast(File root,
                                              AtomicBoolean cancelled,
                                              DeleteProgress progress) {
        if (root == null || !root.exists()) {
            return new DeleteResult(0, 0, 0, false);
        }
        if (isSymlink(root) || !root.isDirectory()) {
            boolean gone = deleteOne(root);
            return new DeleteResult(1, gone ? 1 : 0, gone ? 0 : 1, false);
        }

        List<File> files = new ArrayList<>();
        List<File> dirs = new ArrayList<>();
        ArrayDeque<File> stack = new ArrayDeque<>();
        stack.push(root);
        int failed = 0;
        int found = 0;
        while (!stack.isEmpty()) {
            if (isCancelled(cancelled)) {
                return new DeleteResult(found, 0, failed, true);
            }
            File dir = stack.pop();
            File[] children = dir.listFiles();
            if (children == null) {
                failed++;
                continue;
            }
            for (File child : children) {
                found++;
                if (child.isDirectory() && !isSymlink(child)) {
                    dirs.add(child);
                    stack.push(child);
                } else {
                    files.add(child);
                }
                if (progress != null && found % 250 == 0) {
                    progress.onCounting(found);
                }
            }
        }
        int total = files.size() + dirs.size() + 1;
        if (progress != null) {
            progress.onDeleting(0, total);
        }

        AtomicInteger done = new AtomicInteger();
        AtomicInteger fileFailed = new AtomicInteger();
        int workers = Math.max(2, Math.min(6,
                Runtime.getRuntime().availableProcessors()));
        ExecutorService pool = Executors.newFixedThreadPool(workers);
        AtomicInteger next = new AtomicInteger();
        for (int i = 0; i < workers; i++) {
            pool.execute(() -> {
                int index;
                while (!isCancelled(cancelled)
                        && (index = next.getAndIncrement()) < files.size()) {
                    if (!deleteOne(files.get(index))) {
                        fileFailed.incrementAndGet();
                    }
                    int count = done.incrementAndGet();
                    if (progress != null && (count % 100 == 0
                            || count == files.size())) {
                        progress.onDeleting(count, total);
                    }
                }
            });
        }
        pool.shutdown();
        try {
            pool.awaitTermination(1, TimeUnit.HOURS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            pool.shutdownNow();
        }
        failed += fileFailed.get();
        if (isCancelled(cancelled)) {
            return new DeleteResult(total, done.get(), failed, true);
        }

        // Folders last, deepest first, so each is empty by its turn.
        Collections.sort(dirs, (a, b) -> Integer.compare(
                b.getPath().length(), a.getPath().length()));
        for (File dir : dirs) {
            if (isCancelled(cancelled)) {
                return new DeleteResult(total, done.get(), failed, true);
            }
            if (!deleteOne(dir)) {
                failed++;
            }
            int count = done.incrementAndGet();
            if (progress != null && count % 100 == 0) {
                progress.onDeleting(count, total);
            }
        }
        if (!deleteOne(root)) {
            failed++;
        }
        done.incrementAndGet();
        if (progress != null) {
            progress.onDeleting(Math.min(done.get(), total), total);
        }
        return new DeleteResult(total, done.get(), failed, false);
    }

    private static boolean isCancelled(AtomicBoolean cancelled) {
        return cancelled != null && cancelled.get();
    }

    /** Deletes one item; read-only items (git objects) retry writable. */
    private static boolean deleteOne(File file) {
        if (file.delete() || !file.exists()) {
            return true;
        }
        file.setWritable(true);
        return file.delete() || !file.exists();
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
