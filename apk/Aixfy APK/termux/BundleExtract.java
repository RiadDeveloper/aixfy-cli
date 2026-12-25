package com.riaddeveloper.aixfy;

import java.io.BufferedInputStream;
import java.io.BufferedOutputStream;
import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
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

import org.tukaani.xz.XZInputStream;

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
 *
 * <p>The payloads now ship as solid XZ tar streams instead of
 * zips (much smaller in the APK), extracted by
 * {@link #extractTarXz} straight from the asset stream -- no
 * staged zip file on disk first. The zip path stays as the
 * fallback for APKs packed the old way.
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

    // ------------------------------------------------------------------
    // Streaming tar.xz extraction
    // ------------------------------------------------------------------

    /**
     * Extracts a solid XZ-compressed tar stream into {@code dest},
     * reading it once from {@code in} (which this method closes).
     * {@code only} and {@code last} mean the same as in
     * {@link #extractZip}: a delta extracts just the named
     * entries, and {@code last} entries (the bundle manifest) are
     * held in memory and written only after everything else, so
     * they land last wherever they sat in the stream.
     * {@code totalBytes} is the uncompressed total for progress
     * (from the payload info, or a delta plan's extract bytes);
     * zero or less means unknown and progress reports MB written.
     * Symlinks are created through {@code links} and must stay
     * inside {@code dest}; hard links are copied from the target
     * already extracted under {@code dest} (deferred to the end,
     * so the target may sit later in the stream). Modes come
     * from the tar headers. Zip-slip entries fail loudly.
     *
     * <p>An entry whose pax header carries
     * {@code aixfy.repack=zip} holds a stored-entry zip (a jar
     * whose inner entries were left uncompressed so the solid XZ
     * could see through them); it is written back out as a normal
     * deflated jar, entry order and contents unchanged, instead
     * of landing on disk at its stored size.
     */
    static void extractTarXz(InputStream in, File dest, Set<String> only,
                             Set<String> last, String label,
                             Progress progress, long totalBytes,
                             LinkCreator links) throws IOException {
        dest.mkdirs();
        String destCanonical = dest.getCanonicalPath();
        ProgressReporter reporter =
                new ProgressReporter(label, totalBytes, progress);
        reporter.report(0, true);
        Map<String, HeldEntry> held = new HashMap<>();
        List<String> repacked = new ArrayList<>();
        List<HardLink> hardLinks = new ArrayList<>();
        List<DirMode> dirModes = new ArrayList<>();
        InputStream tar = new XZInputStream(
                new BufferedInputStream(in, BUFFER_BYTES));
        try {
            TarReader reader = new TarReader(tar);
            TarEntry entry;
            while ((entry = reader.next()) != null) {
                String name = normalizeEntryName(entry.name);
                if (name == null) {
                    reader.skipData();
                    continue; // the "." root entry
                }
                if (entry.type == '5') {
                    // Directories are always created, delta or not,
                    // so empty dirs survive either way.
                    reader.skipData();
                    File dir = new File(dest, name);
                    if (FileIo.isSymlink(dir) || dir.isFile()) {
                        dir.delete();
                    }
                    checkEntryInside(destCanonical, name);
                    dir.mkdirs();
                    if (!dir.isDirectory()) {
                        throw new IOException(
                                "Could not create directory " + dir);
                    }
                    if ((entry.mode & 0777) != 0) {
                        dirModes.add(new DirMode(dir, entry.mode));
                    }
                    continue;
                }
                if (only != null && !only.contains(name)) {
                    reader.skipData();
                    continue;
                }
                switch (entry.type) {
                    case '0':
                    case '\0':
                        if (last != null && last.contains(name)) {
                            // Held, not written: the manifest must
                            // land after every file it describes,
                            // wherever it sat in the stream.
                            held.put(name, new HeldEntry(name, entry.mode,
                                    entry.repackZip, entry.originalSize,
                                    reader.readAllData(MAX_HELD_BYTES,
                                            name)));
                        } else if (entry.repackZip) {
                            long written = writeRepackedZip(dest,
                                    destCanonical, name, entry.mode,
                                    reader.dataStream());
                            repacked.add(name);
                            reader.skipData();
                            reporter.add(entry.originalSize > 0
                                    ? entry.originalSize : written);
                        } else {
                            writeTarFile(dest, destCanonical, name,
                                    entry.mode, reader);
                            reporter.add(entry.size);
                        }
                        break;
                    case '2':
                        reader.skipData();
                        createTarSymlink(dest, destCanonical, name,
                                entry.linkName, links);
                        break;
                    case '1':
                        reader.skipData();
                        String target = normalizeEntryName(entry.linkName);
                        if (target == null) {
                            throw new IOException("Hard link " + name
                                    + " has no target");
                        }
                        checkEntryInside(destCanonical, target);
                        hardLinks.add(new HardLink(name, target, entry.mode));
                        break;
                    default:
                        throw new IOException("Unsupported tar entry type '"
                                + entry.type + "' for " + name);
                }
            }
            // Hard links last among the streamed entries: their
            // target may sit later in the archive, and on a delta
            // an unchanged target is already on disk.
            for (HardLink link : hardLinks) {
                File source = new File(dest, link.target);
                if (!source.isFile()) {
                    throw new IOException("Hard link " + link.name
                            + " points at missing file " + link.target);
                }
                long written = copyTarFile(dest, destCanonical, link.name,
                        link.mode, source);
                reporter.add(written);
            }
            // Then the held entries (the manifest), in name order.
            List<String> heldNames = new ArrayList<>(held.keySet());
            Collections.sort(heldNames);
            for (String name : heldNames) {
                HeldEntry h = held.get(name);
                if (h.repackZip) {
                    long written = writeRepackedZip(dest, destCanonical,
                            name, h.mode,
                            new java.io.ByteArrayInputStream(h.data));
                    repacked.add(name);
                    reporter.add(h.originalSize > 0
                            ? h.originalSize : written);
                } else {
                    writeTarBytes(dest, destCanonical, name, h.mode, h.data);
                    reporter.add(h.data.length);
                }
            }
            // A repacked jar's bytes differ from the published
            // jar, so a checksum sidecar next to it (.sha1 and
            // friends, shipped for the bundled Maven trees) now
            // names the wrong bytes and the resolver rejects a
            // good jar. Rewrite the sidecars that exist to match
            // what landed on disk. Done here, after every entry,
            // because a sidecar may extract after its jar.
            for (String name : repacked) {
                fixChecksumSidecars(new File(dest, name));
            }
            // Directory modes go on last: a read-only directory
            // applied early would refuse its own children.
            for (DirMode dirMode : dirModes) {
                if (dirMode.dir.isDirectory()
                        && !FileIo.isSymlink(dirMode.dir)) {
                    applyModeBits(dirMode.dir, dirMode.dir.getName(),
                            dirMode.mode);
                }
            }
        } finally {
            tar.close();
        }
        reporter.report(totalBytes > 0 ? totalBytes : reporter.done(), true);
    }

    /** A {@code last} entry held in memory until the stream ends. */
    private static final class HeldEntry {
        final String name;
        final int mode;
        final boolean repackZip;
        final long originalSize;
        final byte[] data;

        HeldEntry(String name, int mode, boolean repackZip,
                  long originalSize, byte[] data) {
            this.name = name;
            this.mode = mode;
            this.repackZip = repackZip;
            this.originalSize = originalSize;
            this.data = data;
        }
    }

    /** A hard link waiting for its target to be extracted. */
    private static final class HardLink {
        final String name;
        final String target;
        final int mode;

        HardLink(String name, String target, int mode) {
            this.name = name;
            this.target = target;
            this.mode = mode;
        }
    }

    /** A directory mode to apply once extraction finishes. */
    private static final class DirMode {
        final File dir;
        final int mode;

        DirMode(File dir, int mode) {
            this.dir = dir;
            this.mode = mode;
        }
    }

    /** Cap on a held {@code last} entry: the manifest is small. */
    private static final long MAX_HELD_BYTES = 128L * 1024L * 1024L;

    /**
     * Lexically normalises a tar entry name: "." and empty
     * segments drop out, ".." folds against earlier segments.
     * Returns null for the archive root itself. Absolute names
     * and names that climb out of the destination throw -- the
     * canonical zip-slip check then only has to catch symlinked
     * parents.
     */
    private static String normalizeEntryName(String name) throws IOException {
        if (name == null || name.startsWith("/")) {
            throw new IOException("Tar entry escapes staging dir: " + name);
        }
        List<String> parts = new ArrayList<>();
        for (String part : name.split("/")) {
            if (part.isEmpty() || part.equals(".")) {
                continue;
            }
            if (part.equals("..")) {
                if (parts.isEmpty()) {
                    throw new IOException(
                            "Tar entry escapes staging dir: " + name);
                }
                parts.remove(parts.size() - 1);
            } else {
                parts.add(part);
            }
        }
        if (parts.isEmpty()) {
            return null;
        }
        StringBuilder out = new StringBuilder();
        for (String part : parts) {
            if (out.length() > 0) {
                out.append('/');
            }
            out.append(part);
        }
        return out.toString();
    }

    /**
     * Prepares {@code dest/name} for a file, link or copy to land
     * on: parent directories created, a stale symlink or empty
     * directory at the path unlinked (writing through a symlink
     * could leave the tree), then the canonical zip-slip check
     * against symlinked parents. The name is already lexically
     * inside dest, so the unlink can only touch the link itself.
     */
    private static File prepareTarTarget(File dest, String destCanonical,
                                         String name) throws IOException {
        File out = new File(dest, name);
        File parent = out.getParentFile();
        if (parent != null) {
            parent.mkdirs();
            if (!parent.isDirectory()) {
                throw new IOException(
                        "Could not create directory " + parent);
            }
        }
        if (FileIo.isSymlink(out) || out.isFile()) {
            // A regular file is overwritten in place below; only
            // a symlink must go first. Read-only leftovers from
            // an older bundle are made writable so the write
            // cannot fail on the old mode.
            if (FileIo.isSymlink(out)) {
                out.delete();
            } else if (!out.canWrite()) {
                out.setWritable(true, false);
            }
        } else if (out.isDirectory()) {
            String[] children = out.list();
            if (children != null && children.length == 0) {
                out.delete();
            } else {
                throw new IOException("Tar entry " + name
                        + " is a file but a directory is in its place");
            }
        }
        checkEntryInside(destCanonical, name);
        return out;
    }

    /** Streams one regular tar entry to its file. */
    private static void writeTarFile(File dest, String destCanonical,
                                     String name, int mode, TarReader reader)
            throws IOException {
        File out = prepareTarTarget(dest, destCanonical, name);
        OutputStream os = new BufferedOutputStream(
                new FileOutputStream(out), BUFFER_BYTES);
        try {
            byte[] buf = new byte[BUFFER_BYTES];
            int n;
            while ((n = reader.read(buf)) != -1) {
                os.write(buf, 0, n);
            }
        } finally {
            os.close();
        }
        applyModeBits(out, name, mode);
    }

    /** Writes a held entry's bytes to its file. */
    private static void writeTarBytes(File dest, String destCanonical,
                                      String name, int mode, byte[] data)
            throws IOException {
        File out = prepareTarTarget(dest, destCanonical, name);
        OutputStream os = new BufferedOutputStream(
                new FileOutputStream(out), BUFFER_BYTES);
        try {
            os.write(data);
        } finally {
            os.close();
        }
        applyModeBits(out, name, mode);
    }

    /** Copies an extracted file to a hard link's path. */
    private static long copyTarFile(File dest, String destCanonical,
                                    String name, int mode, File source)
            throws IOException {
        File out = prepareTarTarget(dest, destCanonical, name);
        InputStream in = new BufferedInputStream(
                new FileInputStream(source), BUFFER_BYTES);
        try {
            OutputStream os = new BufferedOutputStream(
                    new FileOutputStream(out), BUFFER_BYTES);
            try {
                byte[] buf = new byte[BUFFER_BYTES];
                long written = 0;
                int n;
                while ((n = in.read(buf)) != -1) {
                    os.write(buf, 0, n);
                    written += n;
                }
                applyModeBits(out, name, mode);
                return written;
            } finally {
                os.close();
            }
        } finally {
            in.close();
        }
    }

    /**
     * Writes a stored-entry zip (see {@link #extractTarXz}) back
     * out as a deflated jar at {@code dest/name} and returns the
     * bytes written. Entry order, names and timestamps carry
     * over; contents are copied verbatim, so a nested stored zip
     * inside stays byte-identical -- only this outer layer is
     * repacked. The jar lands through a temp sibling renamed
     * into place, so a kill mid-repack never leaves a truncated
     * jar where a good one sat (its size differs from the
     * original's, so the delta size check cannot spot the
     * truncation the way it does for plain files).
     */
    private static long writeRepackedZip(File dest, String destCanonical,
                                        String name, int mode,
                                        InputStream storedZip)
            throws IOException {
        File out = prepareTarTarget(dest, destCanonical, name);
        File tmp = new File(out.getParentFile(),
                out.getName() + ".aixfy-tmp");
        if (FileIo.isSymlink(tmp) || tmp.isFile()) {
            tmp.delete();
        }
        java.util.zip.ZipInputStream zin = new java.util.zip.ZipInputStream(
                new BufferedInputStream(storedZip, BUFFER_BYTES));
        java.util.zip.ZipOutputStream zout = new java.util.zip.ZipOutputStream(
                new BufferedOutputStream(new FileOutputStream(tmp),
                        BUFFER_BYTES));
        int entries = 0;
        try {
            byte[] buf = new byte[BUFFER_BYTES];
            ZipEntry entry;
            while ((entry = zin.getNextEntry()) != null) {
                ZipEntry copy = new ZipEntry(entry.getName());
                if (entry.getTime() >= 0) {
                    copy.setTime(entry.getTime());
                }
                zout.putNextEntry(copy);
                if (!entry.isDirectory()) {
                    int n;
                    while ((n = zin.read(buf)) != -1) {
                        zout.write(buf, 0, n);
                    }
                }
                zout.closeEntry();
                entries++;
            }
        } catch (IOException e) {
            try {
                zout.close();
            } catch (IOException ignored) {
            }
            tmp.delete();
            throw new IOException("Repacking " + name + " failed: "
                    + e.getMessage(), e);
        }
        zout.close();
        if (entries == 0) {
            tmp.delete();
            throw new IOException(
                    "Repacking " + name + " failed: no zip entries");
        }
        applyModeBits(tmp, name, mode);
        if (!tmp.renameTo(out)) {
            // Rename over an existing file can refuse on some
            // filesystems; the temp is complete, so replacing
            // the old file by hand is safe here.
            out.delete();
            if (!tmp.renameTo(out)) {
                tmp.delete();
                throw new IOException(
                        "Could not move repacked " + name + " into place");
            }
        }
        return out.length();
    }

    // Rewrites the checksum sidecars next to a repacked jar so
    // they match its new bytes. Only sidecars that already exist
    // are touched, and a failure here is not fatal: the resolver
    // repairs the same sidecars when it meets them.
    private static void fixChecksumSidecars(File jar) {
        String[][] algos = {
            {".sha1", "SHA-1"},
            {".md5", "MD5"},
            {".sha256", "SHA-256"},
            {".sha512", "SHA-512"},
        };
        for (String[] algo : algos) {
            File sidecar = new File(jar.getPath() + algo[0]);
            if (!sidecar.isFile()) {
                continue;
            }
            try {
                java.security.MessageDigest digest =
                        java.security.MessageDigest.getInstance(algo[1]);
                InputStream in = new BufferedInputStream(
                        new FileInputStream(jar), BUFFER_BYTES);
                try {
                    byte[] buf = new byte[BUFFER_BYTES];
                    int n;
                    while ((n = in.read(buf)) != -1) {
                        digest.update(buf, 0, n);
                    }
                } finally {
                    in.close();
                }
                StringBuilder hex = new StringBuilder();
                for (byte b : digest.digest()) {
                    hex.append(String.format("%02x", b));
                }
                OutputStream out = new FileOutputStream(sidecar);
                try {
                    out.write((hex + "\n").getBytes(
                            StandardCharsets.UTF_8));
                } finally {
                    out.close();
                }
            } catch (Exception ignored) {
                // The resolver side repairs it later.
            }
        }
    }

    /**
     * Creates one tar symlink. The target must be relative and
     * stay inside dest: an absolute or escaping target fails
     * loudly instead of planting a link out of the tree for a
     * later entry -- or a later build -- to write through. The
     * one exception is the bootstrap's own absolute links
     * (18 of its 1146, pointing at the Termux app's prefix);
     * those are rewritten relative, into this dest, which is
     * where they were always meant to land -- as shipped they
     * dangle at a path this app does not have.
     */
    private static void createTarSymlink(File dest, String destCanonical,
                                         String name, String target,
                                         LinkCreator links)
            throws IOException {
        if (links == null) {
            throw new IOException("Tar entry " + name
                    + " is a symlink but no link creator was given");
        }
        target = rewriteSymlinkTarget(name, target);
        checkSymlinkTarget(name, target);
        File out = prepareTarTarget(dest, destCanonical, name);
        if (out.exists()) {
            out.delete();
        }
        if (!links.create(target, out)) {
            throw new IOException("Could not create symlink " + name
                    + " -> " + target);
        }
    }

    /**
     * Rewrites a symlink target that points into the Termux
     * app's own prefix ({@code /data/data/com.termux/files/usr/},
     * the bootstrap's build-time home) to the equivalent
     * relative target inside dest. Any other target passes
     * through unchanged for {@link #checkSymlinkTarget} to judge.
     */
    private static String rewriteSymlinkTarget(String name, String target) {
        String termuxPrefix = "/data/data/com.termux/files/usr/";
        if (target == null || !target.startsWith(termuxPrefix)) {
            return target;
        }
        String rel = target.substring(termuxPrefix.length());
        int depth = 0;
        int slash = name.lastIndexOf('/');
        if (slash >= 0) {
            depth = name.substring(0, slash).split("/").length;
        }
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < depth; i++) {
            out.append("../");
        }
        out.append(rel);
        return out.toString();
    }

    /** Rejects absolute symlink targets and ones escaping dest. */
    private static void checkSymlinkTarget(String name, String target)
            throws IOException {
        if (target == null || target.isEmpty() || target.startsWith("/")) {
            throw new IOException("Symlink " + name
                    + " has an absolute or empty target: " + target);
        }
        int depth = 0;
        int slash = name.lastIndexOf('/');
        if (slash >= 0) {
            depth = name.substring(0, slash).split("/").length;
        }
        for (String part : target.split("/")) {
            if (part.isEmpty() || part.equals(".")) {
                continue;
            }
            if (part.equals("..")) {
                depth--;
                if (depth < 0) {
                    throw new IOException("Symlink " + name + " -> "
                            + target + " escapes the destination");
                }
            } else {
                depth++;
            }
        }
    }

    /** One tar header, after pax/GNU overrides are applied. */
    private static final class TarEntry {
        String name;
        String linkName;
        int mode;
        long size;
        char type;
        /** pax {@code aixfy.repack=zip}: content is a stored zip. */
        boolean repackZip;
        /** pax {@code aixfy.original-size}, or -1 when absent. */
        long originalSize = -1;
    }

    /**
     * A minimal streaming tar reader: ustar prefix, pax extended
     * headers ({@code path}, {@code linkpath}, {@code size} and
     * the {@code aixfy.*} keys), GNU long name/link entries,
     * octal and base-256 numbers, header checksum verified.
     * Entry data is read through {@link #read} / {@link #dataStream}
     * or skipped with {@link #skipData}; {@link #next} skips
     * whatever the caller left unread.
     */
    private static final class TarReader {
        private final InputStream in;
        private final byte[] block = new byte[512];
        private long dataLeft;
        private long entryBytesLeft;
        private String pendingName;
        private String pendingLink;
        private long pendingSize = -1;
        private boolean pendingRepackZip;
        private long pendingOriginalSize = -1;

        TarReader(InputStream in) {
            this.in = in;
        }

        /** The next real entry, or null at the end of the archive. */
        TarEntry next() throws IOException {
            while (true) {
                skipData();
                if (!readBlock() || isZeroBlock()) {
                    return null;
                }
                verifyChecksum();
                char type = (char) (block[156] & 0xFF);
                long size = parseNumber(block, 124, 12);
                if (size < 0) {
                    throw new IOException("Tar entry with negative size");
                }
                dataLeft = size;
                entryBytesLeft = size + padding(size);
                if (type == 'x' || type == 'g') {
                    byte[] data = readAllData(16L * 1024L * 1024L,
                            "pax header");
                    if (type == 'x') {
                        parsePax(data);
                    }
                    continue;
                }
                if (type == 'L' || type == 'K') {
                    byte[] data = readAllData(16L * 1024L * 1024L,
                            "long name");
                    String value = new String(data, StandardCharsets.UTF_8);
                    int nul = value.indexOf('\0');
                    if (nul >= 0) {
                        value = value.substring(0, nul);
                    }
                    if (type == 'L') {
                        pendingName = value;
                    } else {
                        pendingLink = value;
                    }
                    continue;
                }
                TarEntry entry = new TarEntry();
                entry.type = type;
                entry.mode = (int) parseNumber(block, 100, 8);
                entry.size = pendingSize >= 0 ? pendingSize : size;
                // A pax size replaces the header's: the data
                // that follows is that long, whatever the
                // header field said.
                dataLeft = entry.size;
                entryBytesLeft = entry.size + padding(entry.size);
                entry.name = pendingName != null
                        ? pendingName : headerName();
                entry.linkName = pendingLink != null
                        ? pendingLink : field(block, 157, 100);
                entry.repackZip = pendingRepackZip;
                entry.originalSize = pendingOriginalSize;
                pendingName = null;
                pendingLink = null;
                pendingSize = -1;
                pendingRepackZip = false;
                pendingOriginalSize = -1;
                return entry;
            }
        }

        /** Reads entry data; -1 when the entry is exhausted. */
        int read(byte[] buf) throws IOException {
            if (dataLeft <= 0) {
                return -1;
            }
            int n = in.read(buf, 0,
                    (int) Math.min(buf.length, dataLeft));
            if (n < 0) {
                throw new IOException("Truncated tar stream");
            }
            dataLeft -= n;
            entryBytesLeft -= n;
            return n;
        }

        /** The current entry's data as a stream, bounded to it. */
        InputStream dataStream() {
            return new InputStream() {
                @Override
                public int read() throws IOException {
                    byte[] one = new byte[1];
                    int n = TarReader.this.read(one);
                    return n < 0 ? -1 : one[0] & 0xFF;
                }

                @Override
                public int read(byte[] buf, int off, int len)
                        throws IOException {
                    if (len == 0) {
                        return 0;
                    }
                    if (dataLeft <= 0) {
                        return -1;
                    }
                    int n = in.read(buf, off,
                            (int) Math.min(len, dataLeft));
                    if (n < 0) {
                        throw new IOException("Truncated tar stream");
                    }
                    dataLeft -= n;
                    entryBytesLeft -= n;
                    return n;
                }
            };
        }

        /** Discards unread entry data plus its block padding. */
        void skipData() throws IOException {
            byte[] buf = new byte[BUFFER_BYTES];
            while (entryBytesLeft > 0) {
                int n = in.read(buf, 0,
                        (int) Math.min(buf.length, entryBytesLeft));
                if (n < 0) {
                    throw new IOException("Truncated tar stream");
                }
                entryBytesLeft -= n;
            }
            dataLeft = 0;
        }

        /** Reads the whole entry into memory, capped. */
        byte[] readAllData(long cap, String what) throws IOException {
            if (dataLeft > cap) {
                throw new IOException("Tar " + what + " is too large: "
                        + dataLeft + " bytes");
            }
            ByteArrayOutputStream out = new ByteArrayOutputStream(
                    (int) Math.min(dataLeft, BUFFER_BYTES));
            byte[] buf = new byte[BUFFER_BYTES];
            int n;
            while ((n = read(buf)) != -1) {
                out.write(buf, 0, n);
            }
            return out.toByteArray();
        }

        private long padding(long size) {
            return (512 - (size % 512)) % 512;
        }

        /** One 512-byte header block; false at a clean end. */
        private boolean readBlock() throws IOException {
            int got = 0;
            while (got < block.length) {
                int n = in.read(block, got, block.length - got);
                if (n < 0) {
                    if (got == 0) {
                        return false;
                    }
                    throw new IOException("Truncated tar stream");
                }
                got += n;
            }
            return true;
        }

        private boolean isZeroBlock() {
            for (byte b : block) {
                if (b != 0) {
                    return false;
                }
            }
            return true;
        }

        private void verifyChecksum() throws IOException {
            long stored = parseNumber(block, 148, 8);
            long unsigned = 0;
            long signed = 0;
            for (int i = 0; i < block.length; i++) {
                int b = (i >= 148 && i < 156) ? ' ' : block[i] & 0xFF;
                unsigned += b;
                signed += (byte) b;
            }
            if (stored != unsigned && stored != signed) {
                throw new IOException("Corrupt tar header (checksum)");
            }
        }

        /** Header name, with the ustar prefix joined when present. */
        private String headerName() {
            String name = field(block, 0, 100);
            if (field(block, 257, 6).startsWith("ustar")) {
                String prefix = field(block, 345, 155);
                if (!prefix.isEmpty()) {
                    name = prefix + "/" + name;
                }
            }
            return name;
        }

        /** A NUL-terminated header field as UTF-8 text. */
        private String field(byte[] b, int off, int len) {
            int end = off;
            while (end < off + len && b[end] != 0) {
                end++;
            }
            return new String(b, off, end - off, StandardCharsets.UTF_8);
        }

        /** An octal header number, or GNU base-256 when marked. */
        private long parseNumber(byte[] b, int off, int len)
                throws IOException {
            if ((b[off] & 0x80) != 0) {
                long value = b[off] & 0x7F;
                for (int i = off + 1; i < off + len; i++) {
                    value = (value << 8) | (b[i] & 0xFFL);
                }
                return value;
            }
            long value = 0;
            boolean any = false;
            for (int i = off; i < off + len; i++) {
                int c = b[i] & 0xFF;
                if (c == 0 || c == ' ') {
                    if (any) {
                        break;
                    }
                    continue;
                }
                if (c < '0' || c > '7') {
                    throw new IOException(
                            "Corrupt tar header (number field)");
                }
                value = (value << 3) + (c - '0');
                any = true;
            }
            return value;
        }

        /**
         * Parses pax records ({@code "<len> <key>=<value>\n"})
         * into the pending overrides for the next entry. Only
         * the keys this extractor acts on are kept.
         */
        private void parsePax(byte[] data) throws IOException {
            int i = 0;
            while (i < data.length) {
                int space = i;
                while (space < data.length && data[space] != ' ') {
                    space++;
                }
                if (space >= data.length) {
                    throw new IOException("Corrupt pax header");
                }
                int len;
                try {
                    len = Integer.parseInt(new String(data, i, space - i,
                            StandardCharsets.UTF_8));
                } catch (NumberFormatException e) {
                    throw new IOException("Corrupt pax header", e);
                }
                if (len <= 0 || i + len > data.length) {
                    throw new IOException("Corrupt pax header");
                }
                String record = new String(data, space + 1,
                        i + len - space - 1, StandardCharsets.UTF_8);
                if (record.endsWith("\n")) {
                    record = record.substring(0, record.length() - 1);
                }
                int eq = record.indexOf('=');
                if (eq > 0) {
                    String key = record.substring(0, eq);
                    String value = record.substring(eq + 1);
                    if (key.equals("path")) {
                        pendingName = value;
                    } else if (key.equals("linkpath")) {
                        pendingLink = value;
                    } else if (key.equals("size")) {
                        try {
                            pendingSize = Long.parseLong(value);
                        } catch (NumberFormatException e) {
                            throw new IOException(
                                    "Corrupt pax size: " + value, e);
                        }
                    } else if (key.equals("aixfy.repack")) {
                        pendingRepackZip = value.equals("zip");
                    } else if (key.equals("aixfy.original-size")) {
                        try {
                            pendingOriginalSize = Long.parseLong(value);
                        } catch (NumberFormatException ignored) {
                            // Progress hint only; a bad value just
                            // falls back to bytes written.
                        }
                    }
                }
                i += len;
            }
        }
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

        long done() {
            return doneBytes.get();
        }

        synchronized void report(long done, boolean force) {
            if (progress == null) {
                return;
            }
            if (totalBytes <= 0) {
                // No known total (a tar stream without payload
                // info): report MB written, no invented percent.
                long doneMb = mb(done);
                int bucket = (int) (doneMb / 16);
                if (!force && bucket == lastPercent) {
                    return;
                }
                lastPercent = bucket;
                progress.onProgress(label + ": " + doneMb + " MB");
                return;
            }
            int percent = (int) Math.min(100, done * 100 / totalBytes);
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
            // Same rewrite as the tar path, so the bootstrap's
            // absolute Termux-prefix links land relative inside
            // this prefix instead of dangling -- and a tar
            // extraction that already made them is not clobbered
            // back to absolute here.
            if (creator.create(rewriteSymlinkTarget(link[1], link[0]),
                    linkFile)) {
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
        applyModeBits(out, entryName,
                boxed != null ? boxed.intValue() : -1);
    }

    /**
     * Applies Unix permission bits to an extracted file or
     * directory. A mode with no permission bits at all counts
     * as unrecorded and falls back to the bin/ rule.
     */
    private static void applyModeBits(File out, String entryName, int mode) {
        if ((mode & 0777) == 0) {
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
        return planDelta(installed, next, entrySizes, dest,
                protectedTop, null);
    }

    /**
     * As {@link #planDelta(Map, Map, Map, File, Set)}, plus the
     * names whose on-disk size cannot be checked against the
     * entry size: repacked jars, written back deflated at
     * whatever size this phone's deflater produces, not the
     * original jar's size the payload info records. Those are
     * kept on hash equality plus existence alone -- safe
     * because a repack lands by rename, never truncated in
     * place (see writeRepackedZip).
     */
    static DeltaPlan planDelta(Map<String, String> installed,
                               Map<String, String> next,
                               Map<String, Long> entrySizes,
                               File dest, Set<String> protectedTop,
                               Set<String> sizeCheckExempt) {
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
                        && (onDisk.length() == entry.getValue().longValue()
                            || (sizeCheckExempt != null
                                && sizeCheckExempt.contains(name)
                                && onDisk.length() > 0));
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
        deleteRemovedFiles(plan, dest);
        extractZip(zip, dest, plan.extract, manifestLastEntries(),
                label, progress);
        return plan;
    }

    /**
     * The tar.xz form of {@link #applyDelta}: same plan, same
     * deletions, same manifest-last rule, but the changed files
     * stream out of the solid archive -- the whole stream is
     * decompressed, only the changed entries are written. Entry
     * sizes and the repack set come from the payload info
     * (there is no central directory to read them from);
     * {@code totalBytes} is the plan's extract bytes, for
     * progress. Takes ownership of {@code in}.
     */
    static DeltaPlan applyDeltaTarXz(InputStream in, File dest,
                                     Map<String, String> installed,
                                     Map<String, String> next,
                                     Map<String, Long> entrySizes,
                                     Set<String> protectedTop,
                                     Set<String> repackEntries,
                                     String label, Progress progress,
                                     long totalBytes, LinkCreator links)
            throws IOException {
        DeltaPlan plan = planDelta(installed, next, entrySizes,
                dest, protectedTop, repackEntries);
        deleteRemovedFiles(plan, dest);
        extractTarXz(in, dest, plan.extract, manifestLastEntries(),
                label, progress, totalBytes, links);
        return plan;
    }

    /** Deletes the files a delta plan says the bundle dropped. */
    private static void deleteRemovedFiles(DeltaPlan plan, File dest)
            throws IOException {
        String destCanonical = dest.getCanonicalPath();
        for (String name : plan.delete) {
            checkEntryInside(destCanonical, name);
            File gone = new File(dest, name);
            if (FileIo.isSymlink(gone) || gone.isFile()) {
                gone.delete();
            }
            pruneEmptyParents(dest, gone.getParentFile());
        }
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

    // ------------------------------------------------------------------
    // Payload info (cli/aixfy-payload.info)
    // ------------------------------------------------------------------

    /**
     * What package-apk records about the tar.xz payloads, since
     * a stream has no central directory to ask: each payload's
     * uncompressed total (space check and progress) and every
     * bundle entry's original size (the delta plan). Repacked
     * entries are named too, so the delta plan knows their
     * on-disk size will not match the recorded original.
     */
    static final class PayloadInfo {
        long bundleTotal;
        long bootstrapTotal;
        long nativeTotal;
        final Map<String, Long> bundleEntrySizes = new HashMap<>();
        final Set<String> bundleRepackEntries = new HashSet<>();
    }

    /**
     * Parses {@code cli/aixfy-payload.info}:
     * <pre>
     * bundle_total=&lt;uncompressed bytes&gt;
     * bootstrap_total=&lt;bytes&gt;
     * native_total=&lt;bytes&gt;
     * [bundle-entry-sizes]
     * &lt;name&gt;&lt;TAB&gt;&lt;original size&gt;[&lt;TAB&gt;repack]
     * </pre>
     * Returns null for missing or malformed input -- a payload
     * info we cannot trust must fail setup loudly (the caller
     * decides), never plan a delta or a space check on half of
     * it. Unknown keys before the section are ignored, so the
     * format can grow.
     */
    static PayloadInfo parsePayloadInfo(String text) {
        if (text == null || text.trim().isEmpty()) {
            return null;
        }
        PayloadInfo info = new PayloadInfo();
        boolean entrySizes = false;
        for (String rawLine : text.split("\n")) {
            String line = rawLine.trim();
            if (line.isEmpty()) {
                continue;
            }
            if (line.equals("[bundle-entry-sizes]")) {
                entrySizes = true;
                continue;
            }
            if (!entrySizes) {
                int eq = line.indexOf('=');
                if (eq < 0) {
                    return null;
                }
                String key = line.substring(0, eq).trim();
                long value;
                try {
                    value = Long.parseLong(line.substring(eq + 1).trim());
                } catch (NumberFormatException e) {
                    return null;
                }
                if (value < 0) {
                    return null;
                }
                if (key.equals("bundle_total")) {
                    info.bundleTotal = value;
                } else if (key.equals("bootstrap_total")) {
                    info.bootstrapTotal = value;
                } else if (key.equals("native_total")) {
                    info.nativeTotal = value;
                }
                // Unknown keys are ignored on purpose.
                continue;
            }
            // <name><TAB><size> with an optional <TAB>repack.
            // Names may hold spaces but not tabs, so split on tabs.
            String[] fields = rawLine.split("\t", -1);
            if (fields.length < 2 || fields.length > 3
                    || fields[0].isEmpty()) {
                return null;
            }
            long size;
            try {
                size = Long.parseLong(fields[1].trim());
            } catch (NumberFormatException e) {
                return null;
            }
            if (size < 0) {
                return null;
            }
            info.bundleEntrySizes.put(fields[0], size);
            if (fields.length == 3) {
                if (!fields[2].trim().equals("repack")) {
                    return null;
                }
                info.bundleRepackEntries.add(fields[0]);
            }
        }
        return info;
    }

    /** Entry names that must land last in a bundle extraction. */
    static Set<String> manifestLastEntries() {
        Set<String> last = new HashSet<>();
        last.add("aixfy-android-bundle.manifest.json");
        last.add("aixfy-android-bundle.manifest.json.sig");
        return last;
    }
}
