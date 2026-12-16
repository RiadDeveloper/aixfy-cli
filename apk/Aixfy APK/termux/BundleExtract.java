package com.riaddeveloper.aixfy;

import java.io.BufferedOutputStream;
import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.io.RandomAccessFile;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Comparator;
import java.util.Enumeration;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.concurrent.atomic.AtomicLong;
import java.util.zip.ZipEntry;
import java.util.zip.ZipFile;

/**
 * The extraction core of first-run / update setup, pure Java with
 * no Android imports so it is unit-testable on a plain JVM (same
 * shape as BundleIdentity and PrewarmPlan). TermuxSetup owns the
 * Android side (assets, markers, Os.symlink); this class owns
 * turning a staged zip into files on disk.
 *
 * <p>Why it exists: setup used to extract the ~573 MB CLI bundle
 * single-threaded through ZipInputStream into unbuffered
 * FileOutputStreams -- hundreds of thousands of tiny writes, the
 * whole app waiting behind it with no progress shown. Extraction
 * here is random-access (ZipFile on the staged zip), largest
 * files first across a small thread pool, every file written
 * through a 256 KB buffered stream, with percent/MB progress
 * reported as bytes land. The result is deterministic: the same
 * entries, modes and contents as the sequential extractor,
 * whatever order the threads finish in.
 */
final class BundleExtract {

    /** Receives one line of setup progress at a time. */
    interface Progress {
        void onProgress(String line);
    }

    /**
     * Creates one symlink. TermuxSetup supplies the Android
     * spelling (Os.symlink, /system/bin/ln fallback); tests supply
     * the plain-JVM one. Returns false when the link could not be
     * created (counted, not fatal -- same as the old ln loop).
     */
    interface LinkCreator {
        boolean create(String target, File link) throws IOException;
    }

    /** Buffered-write size: big enough that small files land in one write. */
    static final int BUFFER_BYTES = 256 * 1024;

    private BundleExtract() {
    }

    /**
     * Extracts {@code zip} into {@code dest}. When {@code only} is
     * non-null, just those entry names are extracted (the delta
     * update path); directory entries are always created so empty
     * dirs survive either way. Entries named in {@code last} are
     * extracted after everything else, in name order -- the bundle
     * manifest goes last so a failed delta still compares against
     * the OLD installed manifest on retry. Unix modes come from the
     * zip central directory; zip-slip entries fail loudly.
     * Progress lines carry the label, percent and MB done/total.
     */
    static void extractZip(File zip, File dest, Set<String> only,
                           Set<String> last, String label,
                           Progress progress) throws IOException {
        dest.mkdirs();
        String destCanonical = dest.getCanonicalPath();
        Map<String, Integer> modes = readZipModes(zip);
        List<ZipEntry> files = new ArrayList<>();
        List<ZipEntry> lastFiles = new ArrayList<>();
        long totalBytes = 0;
        ZipFile zf = new ZipFile(zip);
        try {
            Enumeration<? extends ZipEntry> entries = zf.entries();
            while (entries.hasMoreElements()) {
                ZipEntry entry = entries.nextElement();
                String name = entry.getName();
                checkEntryInside(destCanonical, name);
                if (entry.isDirectory()) {
                    new File(dest, name).mkdirs();
                    continue;
                }
                if (only != null && !only.contains(name)) {
                    continue;
                }
                if (last != null && last.contains(name)) {
                    lastFiles.add(entry);
                } else {
                    files.add(entry);
                }
                if (entry.getSize() > 0) {
                    totalBytes += entry.getSize();
                }
            }
        } finally {
            zf.close();
        }
        // Largest first: the big jars start immediately on every
        // thread instead of one thread discovering a 40 MB jar at
        // the end while the others idle.
        Collections.sort(files, new Comparator<ZipEntry>() {
            @Override
            public int compare(ZipEntry a, ZipEntry b) {
                long d = b.getSize() - a.getSize();
                if (d != 0) {
                    return d > 0 ? 1 : -1;
                }
                return a.getName().compareTo(b.getName());
            }
        });
        Collections.sort(lastFiles, new Comparator<ZipEntry>() {
            @Override
            public int compare(ZipEntry a, ZipEntry b) {
                return a.getName().compareTo(b.getName());
            }
        });

        ProgressReporter reporter =
                new ProgressReporter(label, totalBytes, progress);
        reporter.report(0, true);
        extractEntries(zip, dest, files, modes, reporter);
        // The manifest (and its .sig) land only once every file
        // they describe is in place.
        extractEntries(zip, dest, lastFiles, modes, reporter);
        reporter.report(totalBytes, true);
    }

    /** Extracts one batch of entries across the thread pool. */
    private static void extractEntries(final File zip, final File dest,
                                       List<ZipEntry> entries,
                                       final Map<String, Integer> modes,
                                       final ProgressReporter reporter)
            throws IOException {
        if (entries.isEmpty()) {
            return;
        }
        int threads = Math.min(4, Math.max(1,
                Runtime.getRuntime().availableProcessors()));
        threads = Math.min(threads, entries.size());
        ExecutorService pool = Executors.newFixedThreadPool(threads);
        final List<IOException> failures =
                Collections.synchronizedList(new ArrayList<IOException>());
        // One ZipFile per worker thread: ZipFile entry streams are
        // not documented thread-safe, and four handles on the same
        // staged file cost nothing.
        final ThreadLocal<ZipFile> localZip = new ThreadLocal<>();
        final List<ZipFile> opened =
                Collections.synchronizedList(new ArrayList<ZipFile>());
        for (final ZipEntry entry : entries) {
            pool.execute(new Runnable() {
                @Override
                public void run() {
                    if (!failures.isEmpty()) {
                        return; // a sibling failed: stop adding work
                    }
                    try {
                        ZipFile zf = localZip.get();
                        if (zf == null) {
                            zf = new ZipFile(zip);
                            localZip.set(zf);
                            opened.add(zf);
                        }
                        ZipEntry mine = zf.getEntry(entry.getName());
                        if (mine == null) {
                            throw new IOException(
                                    "Zip entry vanished: " + entry.getName());
                        }
                        File out = new File(dest, entry.getName());
                        File parent = out.getParentFile();
                        if (parent != null) {
                            parent.mkdirs();
                        }
                        // A stale symlink where a file belongs would
                        // make the write follow the link out of the
                        // tree; unlink it first.
                        if (FileIo.isSymlink(out)) {
                            out.delete();
                        }
                        InputStream in = zf.getInputStream(mine);
                        try {
                            OutputStream os = new BufferedOutputStream(
                                    new FileOutputStream(out), BUFFER_BYTES);
                            try {
                                byte[] buf = new byte[BUFFER_BYTES];
                                int n;
                                while ((n = in.read(buf)) != -1) {
                                    os.write(buf, 0, n);
                                }
                            } finally {
                                os.close();
                            }
                        } finally {
                            in.close();
                        }
                        applyMode(out, entry.getName(), modes);
                        reporter.add(entry.getSize() > 0
                                ? entry.getSize() : 0);
                    } catch (IOException e) {
                        failures.add(e);
                    } catch (RuntimeException e) {
                        failures.add(new IOException(
                                "Extracting " + entry.getName()
                                        + " failed: " + e, e));
                    }
                }
            });
        }
        pool.shutdown();
        try {
            // Extraction of a few hundred MB on a slow phone can
            // legitimately take minutes; the bound only exists so
            // a wedged worker cannot hang setup forever.
            if (!pool.awaitTermination(30, TimeUnit.MINUTES)) {
                pool.shutdownNow();
                throw new IOException("Extraction timed out");
            }
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            pool.shutdownNow();
            throw new IOException("Extraction interrupted", e);
        } finally {
            synchronized (opened) {
                for (ZipFile zf : opened) {
                    try {
                        zf.close();
                    } catch (IOException ignored) {
                    }
                }
            }
        }
        if (!failures.isEmpty()) {
            throw failures.get(0);
        }
    }

    /** Zip-slip guard: the entry must land inside dest. */
    static void checkEntryInside(String destCanonical, String name)
            throws IOException {
        File out = new File(destCanonical, name);
        if (!out.getCanonicalPath().startsWith(
                destCanonical + File.separator)) {
            throw new IOException("Zip entry escapes staging dir: " + name);
        }
    }

    /** Throttled percent/MB progress: one line per percent step. */
    private static final class ProgressReporter {
        private final String label;
        private final long totalBytes;
        private final Progress progress;
        private final AtomicLong doneBytes = new AtomicLong();
        private int lastPercent = -1;

        ProgressReporter(String label, long totalBytes, Progress progress) {
            this.label = label;
            this.totalBytes = totalBytes;
            this.progress = progress;
        }

        void add(long bytes) {
            report(doneBytes.addAndGet(bytes), false);
        }

        synchronized void report(long done, boolean force) {
            if (progress == null) {
                return;
            }
            int percent = totalBytes > 0
                    ? (int) Math.min(100, done * 100 / totalBytes) : 100;
            if (!force && percent == lastPercent) {
                return;
            }
            lastPercent = percent;
            progress.onProgress(label + ": " + percent + "% ("
                    + mb(done) + " / " + mb(totalBytes) + " MB)");
        }
    }

    static long mb(long bytes) {
        return bytes / (1024L * 1024L);
    }

    /** Total uncompressed size of a zip's entries. */
    static long totalUncompressedBytes(File zip) throws IOException {
        long total = 0;
        ZipFile zf = new ZipFile(zip);
        try {
            Enumeration<? extends ZipEntry> entries = zf.entries();
            while (entries.hasMoreElements()) {
                long size = entries.nextElement().getSize();
                if (size > 0) {
                    total += size;
                }
            }
        } finally {
            zf.close();
        }
        return total;
    }

    /** Entry name to uncompressed size, for every file entry. */
    static Map<String, Long> entrySizes(File zip) throws IOException {
        Map<String, Long> sizes = new HashMap<>();
        ZipFile zf = new ZipFile(zip);
        try {
            Enumeration<? extends ZipEntry> entries = zf.entries();
            while (entries.hasMoreElements()) {
                ZipEntry entry = entries.nextElement();
                if (!entry.isDirectory()) {
                    sizes.put(entry.getName(),
                            Math.max(0, entry.getSize()));
                }
            }
        } finally {
            zf.close();
        }
        return sizes;
    }

    /** One zip entry as text, or null when the zip has no such entry. */
    static String readEntryText(File zip, String name) throws IOException {
        ZipFile zf = new ZipFile(zip);
        try {
            ZipEntry entry = zf.getEntry(name);
            if (entry == null) {
                return null;
            }
            InputStream in = zf.getInputStream(entry);
            try {
                java.io.ByteArrayOutputStream out =
                        new java.io.ByteArrayOutputStream();
                byte[] buf = new byte[BUFFER_BYTES];
                int n;
                while ((n = in.read(buf)) != -1) {
                    out.write(buf, 0, n);
                }
                return new String(out.toByteArray(), StandardCharsets.UTF_8);
            } finally {
                in.close();
            }
        } finally {
            zf.close();
        }
    }

    /**
     * Applies the bootstrap's SYMLINKS.txt. Each line is
     * {@code <target><-<link>} (U+2190), both paths relative to the
     * directory holding the link, e.g.
     * {@code ../../LICENSES/GPL-2.0.txt<-./share/doc/net-tools/LICENSE}.
     * Returns how many links were created.
     */
    static int applySymlinks(File prefix, LinkCreator creator,
                             Progress progress) throws IOException {
        File symlinks = new File(prefix, "SYMLINKS.txt");
        if (!symlinks.isFile()) {
            return 0; // Older/alternate bootstrap without the file.
        }
        List<String[]> links = new ArrayList<>();
        BufferedReader reader = new BufferedReader(new InputStreamReader(
                new FileInputStream(symlinks), StandardCharsets.UTF_8));
        try {
            String line;
            while ((line = reader.readLine()) != null) {
                if (line.isEmpty()) {
                    continue;
                }
                int arrow = line.indexOf('\u2190');
                if (arrow < 0) {
                    continue;
                }
                String target = line.substring(0, arrow);
                String linkPath = line.substring(arrow + 1);
                // Links are written "./..." -- strip the leading "./".
                if (linkPath.startsWith("./")) {
                    linkPath = linkPath.substring(2);
                }
                links.add(new String[]{target, linkPath});
            }
        } finally {
            reader.close();
        }
        int created = 0;
        int lastPercent = -1;
        for (int i = 0; i < links.size(); i++) {
            String[] link = links.get(i);
            File linkFile = new File(prefix, link[1]);
            File parent = linkFile.getParentFile();
            if (parent != null) {
                parent.mkdirs();
            }
            if (creator.create(link[0], linkFile)) {
                created++;
            }
            if (progress != null && !links.isEmpty()) {
                int percent = (i + 1) * 100 / links.size();
                if (percent != lastPercent && percent % 10 == 0) {
                    lastPercent = percent;
                    progress.onProgress("Creating symlinks: " + percent
                            + "% (" + (i + 1) + " / " + links.size() + ")");
                }
            }
        }
        if (progress != null) {
            progress.onProgress("Created " + created
                    + " symlinks from SYMLINKS.txt.");
        }
        return created;
    }

    /** Restores the Unix mode for one extracted file from the zip's central directory. */
    private static void applyMode(File out, String entryName,
                                  Map<String, Integer> modes) {
        Integer boxed = modes.get(entryName);
        int mode = boxed != null ? boxed.intValue() : -1;
        if (mode < 0) {
            // No mode recorded: Termux keeps its executables under bin/
            // and lib/apt/methods/, so that is the fallback rule.
            if (entryName.startsWith("bin/")
                    || entryName.startsWith("lib/apt/methods/")) {
                out.setExecutable(true, false);
            }
            return;
        }
        if ((mode & 0100) != 0) {
            out.setExecutable(true, false);
        }
        if ((mode & 0400) != 0) {
            out.setReadable(true, false);
        }
        if ((mode & 0200) != 0) {
            out.setWritable(true, false);
        }
    }

    /**
     * Reads the Unix modes (external attributes, high 16 bits) of every
     * entry from the zip central directory. java.util.zip exposes no
     * getter for them, so the central directory is parsed by hand:
     * EOCD record (PK\x05\x06), then one PK\x01\x02 header per entry
     * with the attributes at offset 38. Returns an empty map (never
     * null) when the file is not a parseable zip, so extraction can
     * still proceed with the fallback rule in {@link #applyMode}.
     * Zip64 note: the EOCD entry count saturates at 0xFFFF; the
     * bundle/bootstrap stay far below that, and a saturated count
     * simply stops mode collection early (fallback rule applies).
     */
    static Map<String, Integer> readZipModes(File zipFile) {
        Map<String, Integer> modes = new HashMap<>();
        RandomAccessFile raf = null;
        try {
            raf = new RandomAccessFile(zipFile, "r");
            long len = raf.length();
            if (len < 22) {
                return modes;
            }
            // Find the End Of Central Directory record in the tail.
            long scanStart = Math.max(0, len - 65557);
            raf.seek(scanStart);
            byte[] tail = new byte[(int) (len - scanStart)];
            raf.readFully(tail);
            int eocd = -1;
            for (int i = tail.length - 22; i >= 0; i--) {
                if (tail[i] == 0x50 && tail[i + 1] == 0x4B
                        && tail[i + 2] == 0x05 && tail[i + 3] == 0x06) {
                    eocd = i;
                    break;
                }
            }
            if (eocd < 0) {
                return modes;
            }
            int totalEntries = u16(tail, eocd + 10);
            long cdOffset = u32(tail, eocd + 16);
            raf.seek(cdOffset);
            for (int i = 0; i < totalEntries; i++) {
                byte[] h = new byte[46];
                raf.readFully(h);
                if (!(h[0] == 0x50 && h[1] == 0x4B && h[2] == 0x01 && h[3] == 0x02)) {
                    break;
                }
                int nameLen = u16(h, 28);
                int extraLen = u16(h, 30);
                int commentLen = u16(h, 32);
                int extAttrs = (int) u32(h, 38);
                byte[] nameBytes = new byte[nameLen];
                raf.readFully(nameBytes);
                raf.skipBytes(extraLen + commentLen);
                modes.put(new String(nameBytes, StandardCharsets.UTF_8),
                        (extAttrs >> 16) & 0xFFFF);
            }
        } catch (IOException ignored) {
            // Fall through with whatever was collected (possibly empty).
        } finally {
            if (raf != null) {
                try {
                    raf.close();
                } catch (IOException ignored) {
                }
            }
        }
        return modes;
    }

    private static int u16(byte[] b, int off) {
        return (b[off] & 0xFF) | ((b[off + 1] & 0xFF) << 8);
    }

    private static long u32(byte[] b, int off) {
        return (b[off] & 0xFFL) | ((b[off + 1] & 0xFFL) << 8)
                | ((b[off + 2] & 0xFFL) << 16) | ((b[off + 3] & 0xFFL) << 24);
    }


    // ------------------------------------------------------------------
    // Delta bundle update
    // ------------------------------------------------------------------

    /**
     * Parses the {@code "files"} map of a bundle manifest
     * (aixfy-android-bundle.manifest.json: every bundle file with
     * its SHA-256, written by scripts/release.sh). Returns an
     * empty map for null/unparseable input -- a manifest we cannot
     * read must degrade to a full extraction, never to a delta
     * that trusts it.
     */
    static Map<String, String> parseManifestFiles(String json) {
        Map<String, String> files = new HashMap<>();
        if (json == null) {
            return files;
        }
        int at = json.indexOf("\"files\"");
        if (at < 0) {
            return files;
        }
        int i = json.indexOf('{', at);
        if (i < 0) {
            return files;
        }
        i++;
        while (i < json.length()) {
            i = skipJsonSpace(json, i);
            if (i >= json.length() || json.charAt(i) == '}') {
                break;
            }
            StringBuilder key = new StringBuilder();
            i = parseJsonString(json, i, key);
            if (i < 0) {
                return new HashMap<>();
            }
            i = skipJsonSpace(json, i);
            if (i >= json.length() || json.charAt(i) != ':') {
                return new HashMap<>();
            }
            i = skipJsonSpace(json, i + 1);
            StringBuilder value = new StringBuilder();
            i = parseJsonString(json, i, value);
            if (i < 0) {
                return new HashMap<>();
            }
            files.put(key.toString(), value.toString());
            i = skipJsonSpace(json, i);
            if (i < json.length() && json.charAt(i) == ',') {
                i++;
            }
        }
        return files;
    }

    private static int skipJsonSpace(String json, int i) {
        while (i < json.length()) {
            char c = json.charAt(i);
            if (c != ' ' && c != '\n' && c != '\r' && c != '\t') {
                break;
            }
            i++;
        }
        return i;
    }

    /** Parses one JSON string at {@code i}; returns the index past it, or -1. */
    private static int parseJsonString(String json, int i, StringBuilder out) {
        if (i >= json.length() || json.charAt(i) != '"') {
            return -1;
        }
        i++;
        while (i < json.length()) {
            char c = json.charAt(i++);
            if (c == '"') {
                return i;
            }
            if (c == '\\' && i < json.length()) {
                char e = json.charAt(i++);
                switch (e) {
                    case 'n': out.append('\n'); break;
                    case 'r': out.append('\r'); break;
                    case 't': out.append('\t'); break;
                    case 'b': out.append('\b'); break;
                    case 'f': out.append('\f'); break;
                    case 'u':
                        if (i + 4 > json.length()) {
                            return -1;
                        }
                        try {
                            out.append((char) Integer.parseInt(
                                    json.substring(i, i + 4), 16));
                        } catch (NumberFormatException ex) {
                            return -1;
                        }
                        i += 4;
                        break;
                    default: out.append(e); break; // \" \\ \/
                }
            } else {
                out.append(c);
            }
        }
        return -1;
    }

    /** What a delta update will do, computed before anything is touched. */
    static final class DeltaPlan {
        /** Entry names to extract (new, changed, missing, manifest). */
        final Set<String> extract = new HashSet<>();
        /** Installed paths the new bundle no longer carries. */
        final List<String> delete = new ArrayList<>();
        /** Files already on disk with the right hash and size. */
        int unchanged;
        /** Uncompressed bytes the delta will write. */
        long extractBytes;
    }

    /**
     * Compares the installed bundle manifest against the new
     * bundle's: a file is kept only when both manifests hash it
     * identically AND it is actually on disk at the zip entry's
     * size (a missing or truncated file re-extracts -- the
     * manifest is a claim, the disk is the truth). Entries the
     * manifest does not list (the manifest itself, its .sig)
     * always extract, manifest last. Removed files are listed
     * for deletion, except anything under a protected top-level
     * entry (user data: dependencies/, cache/, temp/, ...),
     * which a delta must never touch whatever a manifest says.
     */
    static DeltaPlan planDelta(Map<String, String> installed,
                               Map<String, String> next,
                               Map<String, Long> entrySizes,
                               File dest, Set<String> protectedTop) {
        DeltaPlan plan = new DeltaPlan();
        for (Map.Entry<String, Long> entry : entrySizes.entrySet()) {
            String name = entry.getKey();
            String nextHash = next.get(name);
            String installedHash = installed.get(name);
            boolean keep = nextHash != null
                    && nextHash.equals(installedHash);
            if (keep) {
                File onDisk = new File(dest, name);
                keep = onDisk.isFile()
                        && onDisk.length() == entry.getValue().longValue();
            }
            if (keep) {
                plan.unchanged++;
            } else {
                plan.extract.add(name);
                plan.extractBytes += entry.getValue().longValue();
            }
        }
        for (String name : installed.keySet()) {
            if (next.containsKey(name)) {
                continue;
            }
            String top = name;
            int slash = name.indexOf('/');
            if (slash >= 0) {
                top = name.substring(0, slash);
            }
            if (protectedTop != null && protectedTop.contains(top)) {
                continue;
            }
            if (name.startsWith("../") || name.contains("/../")
                    || name.startsWith("/")) {
                continue; // never delete outside the tree
            }
            plan.delete.add(name);
        }
        Collections.sort(plan.delete);
        return plan;
    }

    /**
     * Applies a delta update: deletes removed files, extracts
     * only new/changed/missing ones, manifest last. The caller
     * deletes the readiness marker BEFORE calling and writes it
     * only after this returns, so a failure or kill mid-delta
     * leaves the tree unmarked and the next launch redoes the
     * delta against the still-installed old manifest (which this
     * method replaces only at the very end).
     */
    static DeltaPlan applyDelta(File zip, File dest,
                                Map<String, String> installed,
                                Map<String, String> next,
                                Set<String> protectedTop,
                                String label, Progress progress)
            throws IOException {
        DeltaPlan plan = planDelta(installed, next, entrySizes(zip),
                dest, protectedTop);
        String destCanonical = dest.getCanonicalPath();
        for (String name : plan.delete) {
            checkEntryInside(destCanonical, name);
            File gone = new File(dest, name);
            if (FileIo.isSymlink(gone) || gone.isFile()) {
                gone.delete();
            }
            pruneEmptyParents(dest, gone.getParentFile());
        }
        extractZip(zip, dest, plan.extract, manifestLastEntries(),
                label, progress);
        return plan;
    }

    /** Removes now-empty parent dirs up to (not including) dest. */
    private static void pruneEmptyParents(File dest, File dir) {
        String destPath = dest.getAbsolutePath();
        while (dir != null && !dir.getAbsolutePath().equals(destPath)
                && dir.getAbsolutePath().startsWith(destPath)) {
            String[] children = dir.list();
            if (children == null || children.length > 0) {
                return;
            }
            if (!dir.delete()) {
                return;
            }
            dir = dir.getParentFile();
        }
    }

    /** Entry names that must land last in a bundle extraction. */
    static Set<String> manifestLastEntries() {
        Set<String> last = new HashSet<>();
        last.add("aixfy-android-bundle.manifest.json");
        last.add("aixfy-android-bundle.manifest.json.sig");
        return last;
    }
}
