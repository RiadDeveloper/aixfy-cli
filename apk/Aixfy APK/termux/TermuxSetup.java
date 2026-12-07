package com.riaddeveloper.aixfy;

import android.content.Context;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;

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
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.zip.ZipEntry;
import java.util.zip.ZipInputStream;

/**
 * Sets up and describes the Termux-like Linux prefix that the Aixfy app
 * runs the CLI in. The prefix is a real Termux bootstrap (termux-app
 * v0.118.3, aarch64) extracted under the app's files directory; it is NOT
 * the NDK and it is NOT a chroot -- plain files under {@code <filesDir>/usr}
 * executed by the app's own processes.
 *
 * <p>Asset contract (worker A packs these into the APK):
 * <ul>
 *   <li>{@code termux/bootstrap-aarch64.zip} -- the bootstrap zip from
 *       {@code apk/Aixfy APK/termux/bootstrap/} in this repo.</li>
 *   <li>{@code termux/first-run.sh} and {@code termux/packages.txt} --
 *       from {@code apk/Aixfy APK/termux/} in this repo.</li>
 *   <li>{@code apk-template/**} -- the app template itself (shell +
 *       Termux files + packaging), packed by {@code aixfy
 *       package-apk} and extracted by {@link #installTemplate} so
 *       the app can rebuild itself on the phone.</li>
 *   <li>{@code lib/arm64-v8a/libaixfy_jvm_runner.so} -- the JVM
 *       runner (aixfy-jvm-runner/jvm_runner.c, built by
 *       scripts/build-jvm-runner.sh), packed by {@code aixfy
 *       package-apk} as a native library so the app can exec it
 *       from nativeLibraryDir; {@link #env} points
 *       {@code AIXFY_JVM_RUNNER} at it.</li>
 *   <li>{@code cli/aixfy-android-bundle.zip} -- the CLI bundle
 *       (tool tree, bundled JDK, {@code aixfy} binary), packed by
 *       {@code aixfy package-apk} and extracted by
 *       {@link #installCliBundle} into the files directory
 *       ({@code AIXFY_HOME}) so the CLI finds its tools and JDK.</li>
 * </ul>
 *
 * <p>Proxy contract: the app runs a loopback CONNECT proxy
 * ({@link LoopbackProxy}, the Flutter LocalProxy fix from
 * aixfy-android commit 25a2ce1, reimplemented in Java) because
 * pure-Go binaries cannot do DNS on Android -- they read
 * {@code /etc/resolv.conf}, which does not exist, and fall back to
 * {@code [::1]:53}. {@link LoopbackProxy#startAndPublish} publishes
 * its URL through {@link #publishProxyUrl} (SharedPreferences
 * {@code aixfy_termux} under key {@code proxy_url}, plus the first
 * line of {@code <filesDir>/termux-proxy.url}) before {@link #env}
 * is called; {@link #env} then exports it as
 * HTTP_PROXY/HTTPS_PROXY (upper- and lowercase) with NO_PROXY for
 * loopback.
 */
public final class TermuxSetup {

    /** Termux-app release the bundled bootstrap was taken from. */
    public static final String BOOTSTRAP_VERSION = "0.118.3";

    /** Name of the SharedPreferences holding the published proxy URL. */
    public static final String PREFS_NAME = "aixfy_termux";

    /** SharedPreferences key for the loopback proxy URL. */
    public static final String PROXY_URL_PREF_KEY = "proxy_url";

    private static final String BOOTSTRAP_ASSET = "termux/bootstrap-aarch64.zip";
    private static final String FIRST_RUN_ASSET = "termux/first-run.sh";
    private static final String PACKAGES_ASSET = "termux/packages.txt";
    private static final String PROXY_URL_FILE = "termux-proxy.url";
    private static final String TEMPLATE_ASSET_PREFIX = "apk-template";
    private static final String TEMPLATE_VERSION_FILE = ".template-version";
    private static final String BUNDLE_ASSET = "cli/aixfy-android-bundle.zip";

    /** Native-library name of the JVM runner shipped in the APK. */
    private static final String JVM_RUNNER_LIB_NAME = "libaixfy_jvm_runner.so";
    private static final String BUNDLE_VERSION_FILE = ".bundle-version";

    /**
     * Top-level entries of the CLI bundle that belong to the tool
     * itself. Deleted before a re-extraction so stale files from an
     * older bundle cannot survive; {@code dependencies/},
     * {@code cache/} and {@code temp/} are deliberately NOT listed --
     * they hold the user's synced dependencies and caches after
     * first use.
     */
    private static final String[] BUNDLE_TOOL_ENTRIES = {
        "platform", "runtime", "compilers", "optimizers", "tools", "jdk",
        "aixfy", ".aixfy-tools-manifest.json", ".aixfy-tools-manifest.json.sig",
        "aixfy-android-bundle.manifest.json", "aixfy-android-bundle.manifest.json.sig",
    };

    private TermuxSetup() {
    }

    /** Receives one line of setup output at a time. */
    public interface ProgressListener {
        void onProgress(String line);
    }

    /** The Termux prefix: {@code <filesDir>/usr}. */
    public static File prefixDir(Context ctx) {
        return new File(ctx.getFilesDir(), "usr");
    }

    /** The app template extracted from the APK assets: {@code <filesDir>/apk-template}. */
    public static File templateDir(Context ctx) {
        return new File(ctx.getFilesDir(), "apk-template");
    }

    /**
     * Publishes the loopback proxy URL (see the class doc): writes it
     * to SharedPreferences and to {@code <filesDir>/termux-proxy.url}.
     * Either store is enough for {@link #readProxyUrl}; both are
     * written so a stale one can never shadow the live proxy.
     */
    public static void publishProxyUrl(Context ctx, String url) {
        if (url == null || url.isEmpty()) {
            return;
        }
        ctx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)
                .edit().putString(PROXY_URL_PREF_KEY, url).apply();
        try {
            FileOutputStream os = new FileOutputStream(
                    new File(ctx.getFilesDir(), PROXY_URL_FILE));
            try {
                os.write((url + "\n").getBytes(StandardCharsets.UTF_8));
            } finally {
                os.close();
            }
        } catch (IOException ignored) {
            // The SharedPreferences copy is the live one; the file
            // is only the fallback first-run.sh also reads.
        }
    }

    /**
     * Extracts the app template from the APK assets
     * ({@code apk-template/}, packed by {@code aixfy package-apk})
     * into {@link #templateDir}, so {@code aixfy package-apk} can
     * rebuild the app on the phone. Skipped when the marker file
     * already holds this APK's versionCode, so an app update
     * re-extracts exactly once and later starts cost nothing. A
     * half-finished extraction leaves no marker, so the next start
     * retries it.
     */
    public static void installTemplate(Context ctx, ProgressListener listener)
            throws IOException {
        File dir = templateDir(ctx);
        int version = appVersionCode(ctx);
        File marker = new File(dir, TEMPLATE_VERSION_FILE);
        if (version > 0 && marker.isFile()) {
            String saved = readSmallFile(marker);
            if (saved != null && saved.trim().equals(String.valueOf(version))) {
                return; // already the current template
            }
        }
        if (listener != null) {
            listener.onProgress("Extracting app template...");
        }
        deleteRecursively(dir);
        extractAssetTree(ctx, TEMPLATE_ASSET_PREFIX, dir);
        if (version > 0) {
            FileOutputStream os = new FileOutputStream(marker);
            try {
                os.write(String.valueOf(version).getBytes(StandardCharsets.UTF_8));
            } finally {
                os.close();
            }
        }
    }

    /**
     * Extracts the CLI bundle from the APK assets
     * ({@code cli/aixfy-android-bundle.zip}, packed by {@code aixfy
     * package-apk}) into the app's files directory -- which is also
     * {@code AIXFY_HOME} (see {@link #env}) -- so the CLI finds its
     * tool tree and its bundled JDK there: {@code ResolveLibPath("jdk")}
     * resolves to {@code <filesDir>/jdk} and {@code BundledJDKHome()}
     * stops returning "". Without this step the files directory holds
     * only the Termux prefix and the template, and {@code aixfy build}
     * fails with "no bundled OpenJDK found".
     *
     * <p>Skipped when the marker file already holds this APK's
     * versionCode. On an app update the pure tool entries are deleted
     * first and the bundle is re-extracted; {@code dependencies/},
     * {@code cache/} and {@code temp/} are user data after first use
     * and are NEVER deleted here. The marker is written LAST, so a
     * half-finished extraction leaves no marker and the next start
     * retries it.
     */
    public static void installCliBundle(Context ctx, ProgressListener listener)
            throws IOException {
        File filesDir = ctx.getFilesDir();
        int version = appVersionCode(ctx);
        File marker = new File(filesDir, BUNDLE_VERSION_FILE);
        if (version > 0 && marker.isFile()) {
            String saved = readSmallFile(marker);
            if (saved != null && saved.trim().equals(String.valueOf(version))) {
                return; // already the current bundle
            }
        }
        if (listener != null) {
            listener.onProgress("Extracting CLI bundle...");
        }
        // Re-extracting over an old tree would leave stale files behind
        // (entries removed from a newer bundle), so the pure tool
        // entries go first. User data -- dependencies/, cache/, temp/
        // -- is never touched; on a first install these deletes are
        // no-ops because the entries do not exist yet.
        for (String entry : BUNDLE_TOOL_ENTRIES) {
            deleteRecursively(new File(filesDir, entry));
        }
        // The asset stream can only be read once, but the Unix modes
        // live in the zip central directory, which is read separately
        // from the entries -- so stage the zip as a file first (same
        // pattern as the bootstrap path in setupIfNeeded).
        File bundleZip = new File(filesDir, "aixfy-android-bundle.zip");
        copyAsset(ctx, BUNDLE_ASSET, bundleZip);
        Map<String, Integer> modes = readZipModes(bundleZip);
        InputStream in = new FileInputStream(bundleZip);
        try {
            extractZip(in, filesDir, modes);
        } finally {
            in.close();
        }
        bundleZip.delete();
        if (version > 0) {
            FileOutputStream os = new FileOutputStream(marker);
            try {
                os.write(String.valueOf(version).getBytes(StandardCharsets.UTF_8));
            } finally {
                os.close();
            }
        }
    }

    /**
     * Recursively copies one asset subtree into a directory.
     * AssetManager.list() returns an empty array for a file and its
     * children for a directory, so that decides the branch; an
     * empty directory has nothing to copy and is just created.
     */
    private static void extractAssetTree(Context ctx, String assetPath, File dest)
            throws IOException {
        String[] children = ctx.getAssets().list(assetPath);
        if (children == null || children.length == 0) {
            File parent = dest.getParentFile();
            if (parent != null) {
                parent.mkdirs();
            }
            try {
                copyAsset(ctx, assetPath, dest);
            } catch (java.io.FileNotFoundException e) {
                dest.mkdirs();
            }
            return;
        }
        dest.mkdirs();
        for (String child : children) {
            extractAssetTree(ctx, assetPath + "/" + child,
                    new File(dest, child));
        }
    }

    private static int appVersionCode(Context ctx) {
        try {
            PackageInfo info = ctx.getPackageManager()
                    .getPackageInfo(ctx.getPackageName(), 0);
            return info.versionCode;
        } catch (PackageManager.NameNotFoundException ignored) {
            return 0; // unknown: always re-extract
        }
    }

    private static String readSmallFile(File f) {
        try {
            FileInputStream in = new FileInputStream(f);
            try {
                byte[] buf = new byte[64];
                int n = in.read(buf);
                return n < 0 ? "" : new String(buf, 0, n, StandardCharsets.UTF_8);
            } finally {
                in.close();
            }
        } catch (IOException ignored) {
            return null;
        }
    }

    /**
     * True when a usable prefix is already installed: the bootstrap bash
     * and apt are present and executable.
     */
    public static boolean isInstalled(Context ctx) {
        File prefix = prefixDir(ctx);
        File bash = new File(prefix, "bin/bash");
        File apt = new File(prefix, "bin/apt");
        return bash.isFile() && bash.canExecute()
                && apt.isFile() && apt.canExecute();
    }

    /**
     * Installs the prefix if {@link #isInstalled} is false, then runs
     * first-run.sh inside it. Safe to call on every app start: an existing
     * install returns immediately.
     *
     * <p>Install steps: extract the bootstrap zip to a staging directory
     * next to the prefix, restore the Unix modes from the zip entries,
     * apply SYMLINKS.txt, then move the staging directory into place
     * (old prefix, if any, is moved aside first and deleted after the
     * move succeeds). first-run.sh is then run with the bootstrap bash
     * and the environment from {@link #env}; its output is forwarded to
     * {@code listener} and a non-zero exit becomes an IOException.
     */
    public static void setupIfNeeded(Context ctx, ProgressListener listener)
            throws IOException {
        // The template is version-marked, so this is a no-op after
        // the first extraction for each app version.
        installTemplate(ctx, listener);
        // The CLI bundle must be in place before first-run.sh runs
        // (it carries the bundled JDK the jvm-runner loads).
        installCliBundle(ctx, listener);
        if (isInstalled(ctx)) {
            if (listener != null) {
                listener.onProgress("Termux prefix already installed.");
            }
            return;
        }

        File filesDir = ctx.getFilesDir();
        File prefix = prefixDir(ctx);
        File staging = new File(filesDir, "usr-staging");
        File oldPrefix = new File(filesDir, "usr-old");
        deleteRecursively(staging);
        deleteRecursively(oldPrefix);

        if (listener != null) {
            listener.onProgress("Extracting Termux bootstrap " + BOOTSTRAP_VERSION + "...");
        }
        // The asset stream can only be read once, but the Unix modes live
        // in the zip central directory, which is read separately from the
        // entries — so stage the zip as a file first.
        File bootstrapZip = new File(filesDir, "bootstrap-aarch64.zip");
        copyAsset(ctx, BOOTSTRAP_ASSET, bootstrapZip);
        Map<String, Integer> modes = readZipModes(bootstrapZip);
        InputStream in = new FileInputStream(bootstrapZip);
        try {
            extractZip(in, staging, modes);
        } finally {
            in.close();
        }
        bootstrapZip.delete();
        applySymlinks(staging, listener);

        // NOTE: the bootstrap's own etc/termux/bootstrap/
        // termux-bootstrap-second-stage.sh is deliberately NOT run: it
        // hardcodes TERMUX_PREFIX=/data/data/com.termux/files/usr and
        // runs postinst scripts against that path. first-run.sh plus
        // apt (which runs maintainer scripts properly via dpkg) is the
        // configuration path for this prefix instead.

        // Atomic-ish move: staging and prefix are siblings on the same
        // filesystem, so rename is atomic; a half-installed old prefix
        // is moved aside first and only deleted once the new one is in.
        if (prefix.exists()) {
            if (!prefix.renameTo(oldPrefix)) {
                throw new IOException("Could not move aside old prefix: " + prefix);
            }
        }
        if (!staging.renameTo(prefix)) {
            // Best effort: put the old prefix back.
            oldPrefix.renameTo(prefix);
            throw new IOException("Could not move staged prefix into place: " + prefix);
        }
        deleteRecursively(oldPrefix);

        // Make sure the tools first-run.sh itself needs are executable.
        // (Modes already came from the zip entries; this is a belt-and-
        // braces pass for the handful of paths the script invokes first.)
        for (String tool : new String[]{"bin/bash", "bin/apt", "bin/apt-get",
                "bin/dpkg", "bin/sh"}) {
            File f = new File(prefix, tool);
            if (f.isFile() && !f.canExecute()) {
                f.setExecutable(true, false);
            }
        }

        runFirstRun(ctx, listener);
    }

    /**
     * Environment for any child process that runs inside the prefix
     * (worker B's CliBridge passes this map to the process builder).
     * Termux bin comes first on PATH; HOME is the prefix home; the
     * loopback proxy vars are included only when a proxy URL has been
     * published (see the class doc) -- without them pure-Go DNS fails.
     * AIXFY_JVM_RUNNER points at the runner in nativeLibraryDir --
     * Android 10+ only lets an app exec from there, so the files-dir
     * copy under the tool tree would die with EACCES.
     * LD_LIBRARY_PATH points at the Termux prefix lib dir
     * ({@code <filesDir>/usr/lib}): the bundled JDK's
     * {@code libandroid-spawn.so} (needed by {@code libjava.so}) links
     * against {@code libc++_shared.so}, and {@code libzip.so} /
     * {@code libjli.so} link against {@code libz.so.1} — neither lives
     * in the JDK tree, only in the prefix lib dir (the bootstrap zip
     * ships {@code lib/libc++_shared.so} and {@code lib/libz.so.1.3.1},
     * with {@code libz.so.1} as a SYMLINKS.txt symlink). Without this
     * the JVM dies at init with {@code dlopen failed: library
     * "libc++_shared.so" not found}. The JVM runner prepends the JDK
     * lib dirs ({@code lib/server}, {@code lib}, {@code lib/termux})
     * and keeps this value after them, so the JDK's own copies of
     * {@code libiconv.so} / {@code libcharset.so} (under
     * {@code jdk/lib/termux}) still win over the prefix copies. This
     * is also what real Termux does — its processes run with
     * {@code LD_LIBRARY_PATH=$PREFIX/lib}.
     */
    public static Map<String, String> env(Context ctx) {
        File prefix = prefixDir(ctx);
        Map<String, String> env = new LinkedHashMap<>();
        env.put("PREFIX", prefix.getAbsolutePath());
        env.put("PATH", prefix.getAbsolutePath() + "/bin:"
                + prefix.getAbsolutePath() + "/bin/applets:"
                + "/system/bin:/system/xbin");
        env.put("HOME", new File(prefix, "home").getAbsolutePath());
        env.put("TMPDIR", new File(prefix, "tmp").getAbsolutePath());
        env.put("TERM", "xterm-256color");
        env.put("TERMUX_VERSION", BOOTSTRAP_VERSION);
        env.put("AIXFY_TERMUX_ENV", "1");
        env.put("AIXFY_HOME", ctx.getFilesDir().getAbsolutePath());
        // Where `aixfy package-apk` finds the template on-device
        // (extracted by installTemplate); missing dir fails loudly
        // in the command, which is the right behaviour mid-setup.
        env.put("AIXFY_APK_TEMPLATE", templateDir(ctx).getAbsolutePath());
        // The JVM runner, as a native library: Android 10+ only
        // lets an app exec files from nativeLibraryDir, so the
        // CLI's JVM spawns must use the runner shipped there as
        // libaixfy_jvm_runner.so — the files-dir copy under the
        // tool tree (tools/aixfy-jvm-runner) dies with EACCES.
        // Termux-style installs, where exec from the home dir
        // works, never set this and keep the files-dir fallback.
        String nativeDir = ctx.getApplicationInfo().nativeLibraryDir;
        if (nativeDir != null) {
            env.put("AIXFY_JVM_RUNNER",
                    new File(nativeDir, JVM_RUNNER_LIB_NAME).getAbsolutePath());
        }
        // The prefix lib dir, for the JDK libs that link against
        // Termux libraries outside the JDK tree (see the env()
        // doc above). Set exactly — nothing the CLI spawns needs
        // the app process's own ambient LD_LIBRARY_PATH: the CLI
        // binary is static, the runner needs only system libs,
        // and every JVM child gets its path from the runner, which
        // prepends the JDK dirs and keeps this value after them.
        env.put("LD_LIBRARY_PATH",
                new File(prefix, "lib").getAbsolutePath());

        String proxyUrl = readProxyUrl(ctx);
        if (proxyUrl != null && !proxyUrl.isEmpty()) {
            env.put("HTTP_PROXY", proxyUrl);
            env.put("HTTPS_PROXY", proxyUrl);
            env.put("http_proxy", proxyUrl);
            env.put("https_proxy", proxyUrl);
            env.put("NO_PROXY", "127.0.0.1,localhost");
            env.put("no_proxy", "127.0.0.1,localhost");
        }
        return env;
    }

    // ------------------------------------------------------------------
    // Internals
    // ------------------------------------------------------------------

    private static void extractZip(InputStream in, File dest,
            Map<String, Integer> modes) throws IOException {
        ZipInputStream zip = new ZipInputStream(in);
        byte[] buf = new byte[64 * 1024];
        ZipEntry entry;
        while ((entry = zip.getNextEntry()) != null) {
            File out = new File(dest, entry.getName());
            // Never let a crafted zip escape the staging directory.
            if (!out.getCanonicalPath().startsWith(
                    dest.getCanonicalPath() + File.separator)) {
                throw new IOException("Zip entry escapes staging dir: " + entry.getName());
            }
            if (entry.isDirectory()) {
                out.mkdirs();
            } else {
                File parent = out.getParentFile();
                if (parent != null) {
                    parent.mkdirs();
                }
                OutputStream os = new FileOutputStream(out);
                try {
                    int n;
                    while ((n = zip.read(buf)) != -1) {
                        os.write(buf, 0, n);
                    }
                } finally {
                    os.close();
                }
                applyMode(out, entry.getName(), modes);
            }
            zip.closeEntry();
        }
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
     */
    private static Map<String, Integer> readZipModes(File zipFile) {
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

    /**
     * Applies the bootstrap's SYMLINKS.txt. Each line is
     * {@code <target><-<link>} (U+2190), both paths relative to the
     * directory holding the link, e.g.
     * {@code ../../LICENSES/GPL-2.0.txt<-./share/doc/net-tools/LICENSE}.
     * Created with {@code ln -sfn} via /system/bin/ln so re-running
     * overwrites instead of failing on existing links.
     */
    private static void applySymlinks(File prefix, ProgressListener listener)
            throws IOException {
        File symlinks = new File(prefix, "SYMLINKS.txt");
        if (!symlinks.isFile()) {
            return; // Older/alternate bootstrap without the file.
        }
        BufferedReader reader = new BufferedReader(new InputStreamReader(
                new FileInputStream(symlinks), StandardCharsets.UTF_8));
        int created = 0;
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
                File link = new File(prefix, linkPath);
                File parent = link.getParentFile();
                if (parent != null) {
                    parent.mkdirs();
                }
                List<String> cmd = new ArrayList<>();
                cmd.add("/system/bin/ln");
                cmd.add("-sfn");
                cmd.add(target);
                cmd.add(link.getAbsolutePath());
                Process p = new ProcessBuilder(cmd).start();
                try {
                    int rc = p.waitFor();
                    if (rc == 0) {
                        created++;
                    }
                } catch (InterruptedException e) {
                    Thread.currentThread().interrupt();
                    throw new IOException("Interrupted while creating symlinks", e);
                }
            }
        } finally {
            reader.close();
        }
        if (listener != null) {
            listener.onProgress("Created " + created + " symlinks from SYMLINKS.txt.");
        }
    }

    /** Copies first-run.sh + packages.txt out of assets and runs them. */
    private static void runFirstRun(Context ctx, ProgressListener listener)
            throws IOException {
        File prefix = prefixDir(ctx);
        File setupDir = new File(ctx.getFilesDir(), "termux-setup");
        setupDir.mkdirs();
        File script = new File(setupDir, "first-run.sh");
        File packages = new File(setupDir, "packages.txt");
        copyAsset(ctx, FIRST_RUN_ASSET, script);
        copyAsset(ctx, PACKAGES_ASSET, packages);
        script.setExecutable(true, false);

        List<String> cmd = new ArrayList<>();
        cmd.add(new File(prefix, "bin/bash").getAbsolutePath());
        cmd.add(script.getAbsolutePath());
        ProcessBuilder pb = new ProcessBuilder(cmd);
        pb.directory(setupDir);
        pb.environment().putAll(env(ctx));
        pb.redirectErrorStream(true);
        Process p = pb.start();

        BufferedReader out = new BufferedReader(new InputStreamReader(
                p.getInputStream(), StandardCharsets.UTF_8));
        try {
            String line;
            while ((line = out.readLine()) != null) {
                if (listener != null) {
                    listener.onProgress(line);
                }
            }
            int rc = p.waitFor();
            if (rc != 0) {
                throw new IOException(
                        "first-run.sh failed with exit code " + rc
                        + " -- see the setup log; re-run setup to retry.");
            }
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IOException("Interrupted while running first-run.sh", e);
        } finally {
            out.close();
        }
        if (listener != null) {
            listener.onProgress("Termux setup complete.");
        }
    }

    private static void copyAsset(Context ctx, String asset, File dest)
            throws IOException {
        InputStream in = ctx.getAssets().open(asset);
        try {
            OutputStream os = new FileOutputStream(dest);
            try {
                byte[] buf = new byte[32 * 1024];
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
    }

    /** Proxy URL from SharedPreferences, else the termux-proxy.url file. */
    private static String readProxyUrl(Context ctx) {
        SharedPreferences prefs =
                ctx.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE);
        String url = prefs.getString(PROXY_URL_PREF_KEY, null);
        if (url != null && !url.isEmpty()) {
            return url.trim();
        }
        File f = new File(ctx.getFilesDir(), PROXY_URL_FILE);
        if (f.isFile()) {
            BufferedReader reader = null;
            try {
                reader = new BufferedReader(new InputStreamReader(
                        new FileInputStream(f), StandardCharsets.UTF_8));
                String line = reader.readLine();
                if (line != null && !line.trim().isEmpty()) {
                    return line.trim();
                }
            } catch (IOException ignored) {
                // No published proxy URL; env() simply omits the vars.
            } finally {
                if (reader != null) {
                    try {
                        reader.close();
                    } catch (IOException ignored) {
                    }
                }
            }
        }
        return null;
    }

    private static void deleteRecursively(File f) {
        if (f == null || !f.exists()) {
            return;
        }
        if (f.isDirectory()) {
            File[] children = f.listFiles();
            if (children != null) {
                for (File child : children) {
                    deleteRecursively(child);
                }
            }
        }
        f.delete();
    }
}
