package com.riaddeveloper.aixfy;

import android.content.Context;
import android.content.SharedPreferences;
import android.content.pm.PackageInfo;
import android.content.pm.PackageManager;
import android.system.ErrnoException;
import android.system.Os;

import java.io.BufferedOutputStream;
import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.HashSet;
import java.util.Map;
import java.util.Set;

/**
 * Sets up and describes the Termux-like Linux prefix that the Aixfy app
 * runs the CLI in. The prefix is a real Termux bootstrap (termux-app
 * v0.118.3, aarch64) extracted under the app's files directory; it is NOT
 * the NDK and it is NOT a chroot -- plain files under {@code <filesDir>/usr}
 * executed by the app's own processes.
 *
 * <p>Asset contract (worker A packs these into the APK):
 * <ul>
 *   <li>{@code termux/bootstrap-aarch64.tar.xz} -- the bootstrap
 *       (from {@code apk/Aixfy APK/termux/bootstrap/} in this
 *       repo) as a solid XZ tar, stream-extracted at setup.
 *       {@code termux/bootstrap-aarch64.zip} is the old form,
 *       still accepted when the tar.xz is absent. The native
 *       toolchain ({@code termux/native-toolchain.tar.xz} /
 *       {@code .zip}) and the CLI bundle follow the same rule:
 *       tar.xz first, zip fallback.</li>
 *   <li>{@code cli/aixfy-payload.info} -- uncompressed totals
 *       for the three tar.xz payloads plus every bundle entry's
 *       original size, for the space checks and the delta plan
 *       (a stream has no central directory to ask).</li>
 *   <li>{@code cli/bundle-manifest.json} -- copy of the bundle
 *       manifest, so a delta can plan without reading it out of
 *       the tar stream.</li>
 *   <li>{@code termux/aapt2-libs/*} -- aapt2's shared-library closure
 *       (one file per SONAME, from {@code apk/Aixfy APK/aapt2-libs/}
 *       in this repo), copied by {@link #installAapt2Libs} into
 *       {@code <filesDir>/usr/lib/aapt2} so the native-lib aapt2
 *       can load. No first-run.sh / packages.txt any more: Android
 *       10+ refuses to exec prefix binaries (proven on the user's
 *       Galaxy A50, 2026-12-08 -- prefix bash died with EACCES),
 *       so first-run apt can never run and was deleted outright.</li>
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
 *   <li>{@code lib/arm64-v8a/libaapt2.so} -- aapt2, shipped the
 *       same way by {@code aixfy package-apk}; {@link #env}
 *       points {@code AIXFY_AAPT2} at it so {@code aixfy apk}
 *       never depends on the apt-installed aapt2, and
 *       {@code AIXFY_AAPT2_LIBS} at its closure dir so the
 *       loader finds the closure (see {@link #installAapt2Libs}).</li>
 *   <li>{@code cli/aixfy-android-bundle.tar.xz} (or the old
 *       {@code .zip}) -- the CLI bundle (tool tree, bundled JDK,
 *       {@code aixfy} binary), packed by {@code aixfy
 *       package-apk} and extracted by {@link #installCliBundle}
 *       into the files directory ({@code AIXFY_HOME}) so the
 *       CLI finds its tools and JDK. Big jars inside the tar
 *       ride as stored-entry zips (pax {@code aixfy.repack=zip})
 *       so the solid XZ sees through them; setup writes them
 *       back out deflated.</li>
 *   <li>{@code cli/aixfy-content.identity} -- one
 *       {@code key=sha256hex} line per extracted payload (bundle,
 *       template, bootstrap, aapt2libs), stamped by
 *       {@code aixfy package-apk}. Freshness is decided by this
 *       content identity, NOT versionCode: versionCode is frozen
 *       at 2 across v1.0.0 replace releases, so versionCode
 *       markers matched forever and the extracted trees stayed
 *       stale across updates (see {@link BundleIdentity}).</li>
 * </ul>
 *
 * <p>What setup does NOT do any more: exec anything from the prefix.
 * There is no shell, no apt, no dpkg on the phone -- clang, cmake,
 * gradle, git, apksigner and adb from the old packages.txt cannot be
 * installed at all, and setup no longer tries. The prefix is now
 * only a data dir: the bootstrap's libraries (libc++_shared.so,
 * libz) that the bundled JDK links against, plus the aapt2 closure.
 * On-device C/C++ compile, git, and adb are known limitations until
 * a native-lib seam is built for each of them the way aapt2 got one.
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
    /** Solid XZ form of the bootstrap; preferred over the zip. */
    private static final String BOOTSTRAP_TAR_XZ_ASSET =
            "termux/bootstrap-aarch64.tar.xz";
    private static final String PROXY_URL_FILE = "termux-proxy.url";
    private static final String TEMPLATE_ASSET_PREFIX = "apk-template";
    private static final String TEMPLATE_VERSION_FILE = ".template-version";
    private static final String BUNDLE_ASSET = "cli/aixfy-android-bundle.zip";
    /** Solid XZ form of the CLI bundle; preferred over the zip. */
    private static final String BUNDLE_TAR_XZ_ASSET =
            "cli/aixfy-android-bundle.tar.xz";
    /**
     * Payload totals and bundle entry sizes for the tar.xz
     * payloads (see BundleExtract.parsePayloadInfo): a stream
     * has no central directory to ask for them.
     */
    private static final String PAYLOAD_INFO_ASSET = "cli/aixfy-payload.info";
    /**
     * Copy of the bundle manifest, as its own asset, so a delta
     * can plan without reading it out of the tar stream (where
     * it may sit anywhere). Absent on zip-packed APKs, which
     * read it from the staged zip instead.
     */
    private static final String BUNDLE_MANIFEST_ASSET =
            "cli/bundle-manifest.json";
    /** Content identity stamped by package-apk (see BundleIdentity). */
    private static final String IDENTITY_ASSET = "cli/aixfy-content.identity";
    /** Asset subtree holding aapt2's shared-library closure. */
    private static final String AAPT2_LIBS_ASSET_PREFIX = "termux/aapt2-libs";
    /** Where the aapt2 closure lives on-device, under the prefix. */
    private static final String AAPT2_LIBS_DIR_NAME = "aapt2";
    private static final String AAPT2_LIBS_VERSION_FILE = ".aapt2-libs-version";
    /** Asset subtree holding bash/busybox's shared-library closure. */
    private static final String TERMINAL_LIBS_ASSET_PREFIX = "termux/terminal-libs";
    /** Where the terminal closure lives on-device, under the prefix. */
    private static final String TERMINAL_LIBS_DIR_NAME = "terminal";
    private static final String TERMINAL_LIBS_VERSION_FILE = ".terminal-libs-version";
    /** Zip fallback asset for the on-device C/C++ toolchain. */
    private static final String NATIVE_TOOLCHAIN_ASSET =
            "termux/native-toolchain.zip";
    /** Solid XZ form of the toolchain; preferred over the zip. */
    private static final String NATIVE_TOOLCHAIN_TAR_XZ_ASSET =
            "termux/native-toolchain.tar.xz";
    /** Where the toolchain tree lives on-device, under the prefix. */
    private static final String NATIVE_TOOLCHAIN_DIR_NAME = "native-toolchain";
    private static final String NATIVE_TOOLCHAIN_VERSION_FILE =
            ".native-toolchain-version";

    /** Native-library name of the JVM runner shipped in the APK. */
    private static final String JVM_RUNNER_LIB_NAME = "libaixfy_jvm_runner.so";
    /** Native-library name of the aapt2 binary shipped in the APK. */
    private static final String AAPT2_LIB_NAME = "libaapt2.so";
    /** Native-library names of the on-device C/C++ compiler. */
    private static final String CLANG_LIB_NAME = "libaixfy_clang.so";
    private static final String LLD_LIB_NAME = "libaixfy_lld.so";
    private static final String LLVM_STRIP_LIB_NAME = "libaixfy_llvm_strip.so";
    /** Native-library names of the editor terminal binaries. */
    private static final String BASH_LIB_NAME = "libaixfy_bash.so";
    private static final String BUSYBOX_LIB_NAME = "libaixfy_busybox.so";
    private static final String PTY_LIB_NAME = "libaixfy_pty.so";
    private static final String BUNDLE_VERSION_FILE = ".bundle-version";
    /** Per-file SHA-256 manifest inside the bundle (delta updates). */
    private static final String BUNDLE_MANIFEST_FILE =
            "aixfy-android-bundle.manifest.json";
    /**
     * Top-level entries a delta update must never delete, whatever
     * a manifest says: user data plus the other setup payloads.
     */
    private static final Set<String> PROTECTED_TOP_ENTRIES =
            new HashSet<>(java.util.Arrays.asList(
                    "dependencies", "cache", "temp", "usr",
                    "apk-template", "termux-setup"));

    /**
     * Setup completion marker, under {@code <filesDir>/termux-setup/}:
     * holds the expected content-identity marker for every
     * extracted payload (see {@link BundleIdentity}) and is written
     * ONLY when the whole no-exec setup (template, bundle, prefix,
     * aapt2 libs) finishes. Same scheme as
     * {@code .template-version} / {@code .bundle-version}. A failed
     * setup used to be sticky and invisible -- setup returned early
     * once the prefix existed and nothing ever retried it -- so the
     * marker is checked on EVERY launch and a missing or stale
     * marker re-runs setup. (The old {@code .first-run-ok} marker
     * died with first-run.sh: prefix exec is blocked on Android
     * 10+, so that run could never succeed; the legacy files are
     * deleted on the next success.)
     */
    private static final String SETUP_MARKER_FILE = ".setup-ok";
    /**
     * Bootstrap identity marker, next to the setup marker (NOT in
     * the prefix -- the prefix swap would delete it): holds the
     * expected bootstrap marker for the prefix currently in place.
     */
    private static final String BOOTSTRAP_MARKER_FILE = ".bootstrap-identity";
    /**
     * Setup failure cause, next to the marker: one line naming why
     * the last setup attempt failed, so the next diagnosis does not
     * have to guess. Deleted when a run succeeds.
     */
    private static final String SETUP_STATUS_FILE = ".setup-status";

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
        "build-tools",
        "aixfy", ".aixfy-tools-manifest.json", ".aixfy-tools-manifest.json.sig",
        "aixfy-android-bundle.manifest.json", "aixfy-android-bundle.manifest.json.sig",
    };

    /**
     * Files that must exist for the extracted CLI bundle to be
     * usable. The markers (.bundle-version, .setup-ok) used to be
     * the only proof setup had finished -- but a marker says
     * nothing about the files: on 2026-12-09 a phone showed both
     * markers current for versionCode 2 while jdk/ was gone
     * (a re-extraction after the reinstall had deleted the old
     * tree and then failed), and every build died with "no bundled
     * OpenJDK found" while the app insisted setup was done. The
     * markers are a shortcut, never the truth: these sentinels
     * are checked on the marker-hit path and after every
     * extraction, and a missing one re-extracts.
     */
    private static final String[] BUNDLE_SENTINELS = {
        "jdk/lib/server/libjvm.so",
        "platform/android-36/android.jar",
        "tools/aixfy-processor.jar",
        "aixfy",
    };

    /** True when the extracted CLI bundle has every file a build needs. */
    public static boolean isBundleComplete(File filesDir) {
        for (String rel : BUNDLE_SENTINELS) {
            if (!new File(filesDir, rel).isFile()) {
                return false;
            }
        }
        return true;
    }

    /**
     * True when setup is done for THIS APK's content AND the
     * bundle is actually on disk. This is the check the terminal
     * and the CLI bridge use: the .setup-ok marker alone can lie
     * (see BUNDLE_SENTINELS), and a bundle extracted from a
     * previous replace release must never read as ready -- its
     * marker names the old bundle hash, so it does not match.
     */
    public static boolean isReady(Context ctx) {
        return isSetupComplete(ctx) && isBundleCurrent(ctx)
                && isBundleComplete(ctx.getFilesDir());
    }

    /**
     * Tiered readiness, bundle tier: the CLI bundle is current and
     * complete AND the prefix libraries the bundled JDK links
     * against are present. Create/build/check/sync need only this
     * tier -- they must not wait for the template or aapt2 libs
     * (only the apk command needs those, see ensureFullReady).
     * On an update the prefix is already installed, so this tier
     * is ready the moment the bundle delta lands.
     */
    public static boolean isBundleReady(Context ctx) {
        return isBundleCurrent(ctx)
                && isBundleComplete(ctx.getFilesDir())
                && isPrefixLibsPresent(ctx);
    }

    /** The prefix libs the JDK needs at load time (see env()). */
    private static boolean isPrefixLibsPresent(Context ctx) {
        File lib = new File(prefixDir(ctx), "lib");
        return new File(lib, "libc++_shared.so").isFile()
                && new File(lib, "libz.so.1").exists();
    }

    /** True when the installed bootstrap matches this APK. */
    private static boolean isBootstrapCurrent(Context ctx) {
        String expected = expectedMarker(ctx, BundleIdentity.KEY_BOOTSTRAP);
        File marker = new File(setupDir(ctx), BOOTSTRAP_MARKER_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        return !BundleIdentity.needsExtract(saved, expected, isInstalled(ctx));
    }

    /** True when the extracted bundle's marker matches this APK. */
    private static boolean isBundleCurrent(Context ctx) {
        String expected = expectedMarker(ctx, BundleIdentity.KEY_BUNDLE);
        if (expected == null) {
            return false;
        }
        File marker = new File(ctx.getFilesDir(), BUNDLE_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        return saved != null && saved.trim().equals(expected);
    }

    // ------------------------------------------------------------------
    // Content identity (see BundleIdentity)
    // ------------------------------------------------------------------

    /** Cached identity asset parse; the asset cannot change per process. */
    private static volatile Map<String, String> cachedIdentity;

    /**
     * This APK's content identity, parsed once per process. An
     * APK packed before the identity asset existed yields an
     * empty map, and every payload falls back to the legacy
     * versionCode marker (see BundleIdentity.expectedMarker).
     */
    private static Map<String, String> contentIdentity(Context ctx) {
        Map<String, String> identity = cachedIdentity;
        if (identity != null) {
            return identity;
        }
        String text = null;
        InputStream in = null;
        try {
            in = ctx.getAssets().open(IDENTITY_ASSET);
            byte[] buf = new byte[4096];
            int total = 0;
            int n;
            while (total < buf.length
                    && (n = in.read(buf, total, buf.length - total)) != -1) {
                total += n;
            }
            text = new String(buf, 0, total, StandardCharsets.UTF_8);
        } catch (IOException ignored) {
            // No identity asset: legacy versionCode markers.
        } finally {
            if (in != null) {
                try {
                    in.close();
                } catch (IOException ignored) {
                }
            }
        }
        identity = BundleIdentity.parse(text);
        cachedIdentity = identity;
        return identity;
    }

    /** Expected marker content for one payload in this APK. */
    private static String expectedMarker(Context ctx, String key) {
        return BundleIdentity.expectedMarker(contentIdentity(ctx), key,
                appVersionCode(ctx));
    }

    /**
     * Writes a marker file atomically-ish: tmp sibling, then
     * rename over the marker, so a kill mid-write can never leave
     * a torn marker that might read as current. Markers are
     * written LAST, after the files they vouch for are proven.
     */
    private static void writeMarker(File marker, String content)
            throws IOException {
        File parent = marker.getParentFile();
        if (parent != null) {
            parent.mkdirs();
        }
        File tmp = new File(parent, marker.getName() + ".tmp");
        FileOutputStream os = new FileOutputStream(tmp);
        try {
            os.write(content.getBytes(StandardCharsets.UTF_8));
        } finally {
            os.close();
        }
        if (!tmp.renameTo(marker)) {
            // Rename over an existing file can refuse on some
            // filesystems; fall back to delete + rename. A marker
            // missing in between only costs a re-extraction.
            marker.delete();
            if (!tmp.renameTo(marker)) {
                tmp.delete();
                throw new IOException("Could not write marker " + marker);
            }
        }
    }

    /** Free-space headroom kept above the bundle's own footprint. */
    private static final long SETUP_FREE_SPACE_MARGIN_BYTES = 64L * 1024L * 1024L;

    /** Total uncompressed size of a staged bundle zip's entries. */
    private static long zipUncompressedBytes(File zipFile) throws IOException {
        return BundleExtract.totalUncompressedBytes(zipFile);
    }

    /** Total size of files under the given top-level entries, or 0 when absent. */
    private static long sizeOfEntries(File filesDir, String[] entries) {
        long total = 0;
        for (String entry : entries) {
            total += sizeOf(new File(filesDir, entry));
        }
        return total;
    }

    private static long sizeOf(File f) {
        if (f == null || !f.exists()) {
            return 0;
        }
        if (f.isFile()) {
            return f.length();
        }
        long total = 0;
        File[] children = f.listFiles();
        if (children != null) {
            for (File child : children) {
                total += sizeOf(child);
            }
        }
        return total;
    }

    private static String mb(long bytes) {
        return String.valueOf(bytes / (1024L * 1024L));
    }

    private TermuxSetup() {
    }

    /** Receives one line of setup output at a time. */
    public interface ProgressListener {
        void onProgress(String line);
    }

    /**
     * Listeners registered by whoever is currently WAITING for
     * setup (a create dialog, the terminal, the home banner) so
     * progress reaches them even when another thread is the one
     * running setup. Without this, a command that blocks on the
     * setup lock waits in silence -- the blank "please waiting"
     * the user kept hitting.
     */
    private static final List<ProgressListener> progressListeners =
            new ArrayList<>();

    public static void addProgressListener(ProgressListener listener) {
        if (listener == null) {
            return;
        }
        synchronized (progressListeners) {
            progressListeners.add(listener);
        }
    }

    public static void removeProgressListener(ProgressListener listener) {
        synchronized (progressListeners) {
            progressListeners.remove(listener);
        }
    }

    /** Emits one progress line to the runner's listener and all waiters. */
    private static void emitProgress(ProgressListener listener, String line) {
        List<ProgressListener> targets;
        synchronized (progressListeners) {
            targets = new ArrayList<>(progressListeners);
        }
        boolean runnerIncluded = false;
        for (ProgressListener target : targets) {
            if (target == listener) {
                runnerIncluded = true;
            }
            try {
                target.onProgress(line);
            } catch (RuntimeException ignored) {
                // A broken listener must never break setup.
            }
        }
        if (listener != null && !runnerIncluded) {
            try {
                listener.onProgress(line);
            } catch (RuntimeException ignored) {
            }
        }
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
            // is only the fallback readProxyUrl reads.
        }
    }

    /**
     * Extracts the app template from the APK assets
     * ({@code apk-template/}, packed by {@code aixfy package-apk})
     * into {@link #templateDir}, so {@code aixfy package-apk} can
     * rebuild the app on the phone. Skipped when the marker file
     * already holds this APK's template content identity, so a
     * replace release with a changed template re-extracts exactly
     * once and later starts cost nothing. Extraction goes to a
     * staging sibling and swaps in by rename (the template is
     * small), so a half-finished extraction never leaves a
     * half-written template marked current; the marker is written
     * into the staging tree before the swap.
     */
    public static void installTemplate(Context ctx, ProgressListener listener)
            throws IOException {
        File dir = templateDir(ctx);
        String expected = expectedMarker(ctx, BundleIdentity.KEY_TEMPLATE);
        File marker = new File(dir, TEMPLATE_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        if (!BundleIdentity.needsExtract(saved, expected, dir.isDirectory())) {
            return; // already the current template
        }
        if (listener != null) {
            emitProgress(listener, "Extracting app template...");
        }
        File staging = new File(ctx.getFilesDir(), "apk-template-staging");
        File old = new File(ctx.getFilesDir(), "apk-template-old");
        deleteRecursively(staging);
        deleteRecursively(old);
        extractAssetTree(ctx, TEMPLATE_ASSET_PREFIX, staging);
        if (expected != null) {
            writeMarker(new File(staging, TEMPLATE_VERSION_FILE), expected);
        }
        if (dir.exists() && !dir.renameTo(old)) {
            deleteRecursively(staging);
            throw new IOException("Could not move aside old template: " + dir);
        }
        if (!staging.renameTo(dir)) {
            old.renameTo(dir); // best effort: put the old template back
            throw new IOException("Could not move staged template into place: " + dir);
        }
        deleteRecursively(old);
    }

    /**
     * Extracts the CLI bundle from the APK assets
     * ({@code cli/aixfy-android-bundle.tar.xz}, or the old
     * {@code .zip}; packed by {@code aixfy package-apk}) into
     * the app's files directory -- which is also
     * {@code AIXFY_HOME} (see {@link #env}) -- so the CLI finds its
     * tool tree and its bundled JDK there: {@code ResolveLibPath("jdk")}
     * resolves to {@code <filesDir>/jdk} and {@code BundledJDKHome()}
     * stops returning "". Without this step the files directory holds
     * only the Termux prefix and the template, and {@code aixfy build}
     * fails with "no bundled OpenJDK found".
     *
     * <p>Skipped when the marker file already holds this APK's
     * bundle content identity AND the bundle files are actually
     * on disk (see {@link #isBundleComplete}): a current marker
     * with missing files re-extracts instead of trusting the
     * marker, and a bundle extracted from a previous replace
     * release (same versionCode, different content) re-extracts
     * because its marker names the old hash. On an update with a
     * complete tree and readable manifests the update is a DELTA:
     * the installed bundle manifest is compared with the new
     * bundle's and only new/changed files extract (removed files
     * delete, unchanged files are not touched -- see
     * BundleExtract.applyDelta). A first install, missing files
     * or an unreadable manifest extracts fully: the pure tool
     * entries are deleted first and the bundle is re-extracted.
     * {@code dependencies/}, {@code cache/} and
     * {@code temp/} are user data after first use and are NEVER
     * deleted here. The markers are deleted BEFORE the old tree
     * is touched and the new marker is written LAST, so a
     * half-finished extraction is never marked ready and the
     * next start retries it. Running compiler daemons (old JVMs
     * holding the old jars) are stopped best-effort before the
     * tree is replaced, bounded so setup can never hang on them.
     *
     * <p>A failed extraction used to leave the phone worse than
     * before: the old tree was deleted first, so a disk-full or
     * interrupted run destroyed a working JDK and left nothing.
     * The free space is therefore checked BEFORE anything is
     * deleted, against exactly what will land (delta bytes, or
     * the extracted tree minus the refundable old tree) -- a
     * doomed extraction fails with the old tree still intact
     * and a message naming the megabytes needed. The tar.xz
     * form streams straight from the asset, so no staged zip
     * needs room of its own; the zip fallback stages first and
     * demands the staged zip's size up front.
     */
    public static void installCliBundle(Context ctx, ProgressListener listener)
            throws IOException {
        File filesDir = ctx.getFilesDir();
        String expected = expectedMarker(ctx, BundleIdentity.KEY_BUNDLE);
        File marker = new File(filesDir, BUNDLE_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        boolean complete = isBundleComplete(filesDir);
        if (!BundleIdentity.needsExtract(saved, expected, complete)) {
            return; // already the current bundle, files prove it
        }
        if (saved != null && expected != null
                && saved.trim().equals(expected) && !complete
                && listener != null) {
            emitProgress(listener, "Bundle marker is current but files "
                    + "are missing — re-extracting the CLI bundle...");
        }
        if (listener != null) {
            emitProgress(listener, "Extracting CLI bundle...");
        }
        // The tar.xz form streams straight from the asset: no
        // staged file, and the payload info carries the totals
        // and entry sizes a stream cannot be asked for. Without
        // that info there is no honest space check before the
        // old tree is touched, so a tar.xz packed without it
        // fails here, with the old tree still intact.
        boolean tarXz = assetExists(ctx, BUNDLE_TAR_XZ_ASSET);
        BundleExtract.PayloadInfo info = tarXz ? payloadInfo(ctx) : null;
        if (tarXz && (info == null || info.bundleTotal <= 0)) {
            throw new IOException("CLI bundle payload info is missing "
                    + "from the APK (" + PAYLOAD_INFO_ASSET
                    + ") — reinstall the app.");
        }
        File bundleZip = null;
        if (!tarXz) {
            // Zip fallback: the asset stream can only be read
            // once, but the Unix modes live in the zip central
            // directory, which is read separately from the
            // entries -- so stage the zip as a file first (same
            // pattern as the bootstrap path in setupIfNeeded).
            // Staging happens BEFORE the old tree is touched, so
            // a failure here (or in the space check below) leaves
            // a working tree alone. The pre-copy gate demands the
            // staged zip's own size plus margin -- not the whole
            // APK: on a delta update the staged zip is nearly all
            // the space setup needs, and demanding apkBytes
            // refused updates that would have fitted.
            long stagingBytes = assetSize(ctx, BUNDLE_ASSET);
            if (stagingBytes <= 0) {
                try {
                    String apkPath = ctx.getApplicationInfo().sourceDir;
                    if (apkPath != null) {
                        stagingBytes = new File(apkPath).length();
                    }
                } catch (RuntimeException ignored) {
                    // Unknown size: the precise check after staging applies.
                }
            }
            if (stagingBytes > 0 && filesDir.getUsableSpace()
                    < stagingBytes + SETUP_FREE_SPACE_MARGIN_BYTES) {
                throw new IOException("Not enough free storage to extract "
                        + "the CLI bundle: need about " + mb(stagingBytes
                        + SETUP_FREE_SPACE_MARGIN_BYTES)
                        + " MB free, have about "
                        + mb(filesDir.getUsableSpace())
                        + " MB. Free some storage and reopen the app to retry.");
            }
            bundleZip = new File(filesDir, "aixfy-android-bundle.zip");
            copyAsset(ctx, BUNDLE_ASSET, bundleZip, listener,
                    "Preparing CLI bundle");
        }
        try {
            // Delta or full? When a complete tree and both
            // manifests (installed + the new bundle's: its own
            // asset on the tar.xz path, read from the staged zip
            // on the fallback) and the entry sizes are readable,
            // only new/changed files extract and removed files
            // delete -- the JDK/Gradle/compiler jars that
            // dominate the bundle usually do not change between
            // releases, so an update writes a fraction of the
            // tree instead of all of it. Anything unreadable
            // (first install, missing files, corrupt manifest)
            // falls back to the full extraction below.
            Map<String, String> installedManifest = null;
            Map<String, String> nextManifest = null;
            Map<String, Long> entrySizes = tarXz
                    ? info.bundleEntrySizes
                    : BundleExtract.entrySizes(bundleZip);
            if (complete) {
                File installedFile = new File(filesDir, BUNDLE_MANIFEST_FILE);
                if (installedFile.isFile()) {
                    installedManifest = BundleExtract.parseManifestFiles(
                            readWholeFile(installedFile));
                }
                nextManifest = BundleExtract.parseManifestFiles(tarXz
                        ? readAssetText(ctx, BUNDLE_MANIFEST_ASSET)
                        : BundleExtract.readEntryText(bundleZip,
                                BUNDLE_MANIFEST_FILE));
                if (installedManifest == null || installedManifest.isEmpty()
                        || nextManifest == null || nextManifest.isEmpty()
                        || entrySizes.isEmpty()) {
                    installedManifest = null;
                    nextManifest = null;
                }
            }
            boolean delta = installedManifest != null;
            BundleExtract.DeltaPlan plan = null;
            long need;
            long have = filesDir.getUsableSpace();
            if (delta) {
                plan = BundleExtract.planDelta(installedManifest,
                        nextManifest, entrySizes, filesDir,
                        PROTECTED_TOP_ENTRIES,
                        tarXz ? info.bundleRepackEntries : null);
                // Only the changed bytes land and the unchanged
                // tree stays, so neither is demanded again. (On
                // the zip path the staged zip is already written
                // and counted in usable space; the tar.xz path
                // stages nothing at all.)
                need = plan.extractBytes + SETUP_FREE_SPACE_MARGIN_BYTES;
            } else {
                long extractedBytes = tarXz ? info.bundleTotal
                        : zipUncompressedBytes(bundleZip);
                // The old tree is deleted below, freeing its size;
                // count it as space we will have, not space we need.
                // The staged zip, when there is one, is already on
                // disk, so it is not demanded a second time either.
                long refundable = sizeOfEntries(filesDir, BUNDLE_TOOL_ENTRIES);
                need = extractedBytes + SETUP_FREE_SPACE_MARGIN_BYTES;
                have += refundable;
            }
            if (have < need) {
                throw new IOException("Not enough free storage to extract "
                        + "the CLI bundle: need about " + mb(need)
                        + " MB free, have about " + mb(have)
                        + " MB. Free some storage and reopen the app to retry.");
            }
            // The space check passed, so extraction will really
            // happen: stop any compiler daemons still holding the
            // old jars (best-effort, bounded -- a wedged daemon
            // must never block setup, and its fingerprint will
            // not match the new tree, so it can never serve a
            // build from it). Skipped on a first install, when no
            // daemon can exist yet.
            if (complete || new File(filesDir, "aixfy").isFile()) {
                DaemonPrewarm.stopAllForBundleReplacement(ctx);
            }
            // Unmark BEFORE touching the tree: from here until the
            // new marker lands, nothing may read this tree as
            // ready, however the extraction ends (kill, power,
            // I/O error). The setup marker goes too -- setup as a
            // whole is not complete for this content yet. A failed
            // delta therefore retries next launch, against the old
            // installed manifest (replaced only at the very end).
            marker.delete();
            new File(setupDir(ctx), SETUP_MARKER_FILE).delete();
            if (delta && installedManifest.equals(nextManifest)
                    && plan.delete.isEmpty()
                    && plan.unchanged >= nextManifest.size()) {
                // Nothing in the bundle actually changed (a shell-only
                // update): every file is already on disk with the
                // right hash and size, so do not decompress the
                // whole archive just to rewrite the manifest.
                emitProgress(listener, "CLI bundle already up to date.");
            } else if (delta) {
                emitProgress(listener, "Updating CLI bundle: "
                        + plan.extract.size() + " files changed, "
                        + plan.unchanged + " unchanged ("
                        + mb(plan.extractBytes) + " MB to write)...");
                if (tarXz) {
                    BundleExtract.applyDeltaTarXz(
                            ctx.getAssets().open(BUNDLE_TAR_XZ_ASSET),
                            filesDir, installedManifest, nextManifest,
                            entrySizes, PROTECTED_TOP_ENTRIES,
                            info.bundleRepackEntries,
                            "Updating CLI bundle",
                            progressAdapter(listener),
                            plan.extractBytes, symlinkCreator());
                } else {
                    BundleExtract.applyDelta(bundleZip, filesDir,
                            installedManifest, nextManifest,
                            PROTECTED_TOP_ENTRIES,
                            "Updating CLI bundle", progressAdapter(listener));
                }
            } else {
                // Re-extracting over an old tree would leave stale
                // files behind (entries removed from a newer
                // bundle), so the pure tool entries go first. User
                // data -- dependencies/, cache/, temp/ -- is never
                // touched; on a first install these deletes are
                // no-ops because the entries do not exist yet.
                for (String entry : BUNDLE_TOOL_ENTRIES) {
                    deleteRecursively(new File(filesDir, entry));
                }
                if (tarXz) {
                    BundleExtract.extractTarXz(
                            ctx.getAssets().open(BUNDLE_TAR_XZ_ASSET),
                            filesDir, null,
                            BundleExtract.manifestLastEntries(),
                            "Extracting CLI bundle",
                            progressAdapter(listener), info.bundleTotal,
                            symlinkCreator());
                } else {
                    BundleExtract.extractZip(bundleZip, filesDir, null,
                            BundleExtract.manifestLastEntries(),
                            "Extracting CLI bundle",
                            progressAdapter(listener));
                }
            }
        } finally {
            if (bundleZip != null) {
                bundleZip.delete();
            }
        }
        // The extraction returned without an exception, but that only
        // proves the archive was readable -- prove the files landed
        // before the marker claims success, or the next launch
        // trusts a lie.
        if (!isBundleComplete(filesDir)) {
            throw new IOException("CLI bundle extraction finished but files "
                    + "are missing (jdk/ not found) — the bundle is "
                    + "incomplete. Reopen the app to retry.");
        }
        if (expected != null) {
            writeMarker(marker, expected);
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

    // versionCode is the pre-P field (minSdk 24); P+ reads the
    // long form. The value is frozen at 2 across replace
    // releases, so the int cast loses nothing.
    @SuppressWarnings("deprecation")
    private static int appVersionCode(Context ctx) {
        try {
            PackageInfo info = ctx.getPackageManager()
                    .getPackageInfo(ctx.getPackageName(), 0);
            if (android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.P) {
                return (int) info.getLongVersionCode();
            }
            return info.versionCode;
        } catch (PackageManager.NameNotFoundException ignored) {
            return 0; // unknown: always re-extract
        }
    }

    /**
     * Size of an asset in bytes, or -1 when unknown. openFd works
     * because package-apk stores assets uncompressed; a compressed
     * asset throws and the caller falls back.
     */
    private static long assetSize(Context ctx, String asset) {
        try {
            android.content.res.AssetFileDescriptor fd =
                    ctx.getAssets().openFd(asset);
            try {
                return fd.getLength();
            } finally {
                fd.close();
            }
        } catch (IOException | RuntimeException ignored) {
            return -1;
        }
    }

    /**
     * True when the APK carries this asset. Asked through the
     * parent directory's listing, so checking for a several-
     * hundred-MB payload asset opens nothing.
     */
    private static boolean assetExists(Context ctx, String asset) {
        int slash = asset.lastIndexOf('/');
        String parent = slash >= 0 ? asset.substring(0, slash) : "";
        String name = slash >= 0 ? asset.substring(slash + 1) : asset;
        try {
            String[] children = ctx.getAssets().list(parent);
            if (children != null) {
                for (String child : children) {
                    if (child.equals(name)) {
                        return true;
                    }
                }
            }
        } catch (IOException ignored) {
            // No such asset directory: the asset is absent.
        }
        return false;
    }

    /** Whole asset as UTF-8 text, or null when absent/unreadable. */
    private static String readAssetText(Context ctx, String asset) {
        InputStream in = null;
        try {
            in = ctx.getAssets().open(asset);
            java.io.ByteArrayOutputStream out =
                    new java.io.ByteArrayOutputStream();
            byte[] buf = new byte[BundleExtract.BUFFER_BYTES];
            int n;
            while ((n = in.read(buf)) != -1) {
                out.write(buf, 0, n);
            }
            return new String(out.toByteArray(), StandardCharsets.UTF_8);
        } catch (IOException ignored) {
            return null;
        } finally {
            if (in != null) {
                try {
                    in.close();
                } catch (IOException ignored) {
                }
            }
        }
    }

    /** Cached payload info parse; the asset cannot change per process. */
    private static volatile BundleExtract.PayloadInfo cachedPayloadInfo;
    private static volatile boolean payloadInfoRead;

    /**
     * This APK's payload info ({@code cli/aixfy-payload.info}),
     * parsed once per process, or null when the asset is absent
     * or malformed (a zip-packed APK has none).
     */
    private static BundleExtract.PayloadInfo payloadInfo(Context ctx) {
        if (!payloadInfoRead) {
            cachedPayloadInfo = BundleExtract.parsePayloadInfo(
                    readAssetText(ctx, PAYLOAD_INFO_ASSET));
            payloadInfoRead = true;
        }
        return cachedPayloadInfo;
    }

    /**
     * Free-space gate for a staging extraction that coexists
     * with the tree it will replace (bootstrap, native
     * toolchain): the staging tree needs its full uncompressed
     * size plus margin free before anything is touched, so a
     * doomed extraction fails with the old tree intact and a
     * message naming the megabytes needed. An unknown total
     * (no payload info) skips the gate -- extraction into
     * staging still cannot hurt the old tree.
     */
    private static void checkStagingSpace(File filesDir, long totalBytes,
                                          String what) throws IOException {
        if (totalBytes <= 0) {
            return;
        }
        long need = totalBytes + SETUP_FREE_SPACE_MARGIN_BYTES;
        long have = filesDir.getUsableSpace();
        if (have < need) {
            throw new IOException("Not enough free storage to extract "
                    + "the " + what + ": need about " + mb(need)
                    + " MB free, have about " + mb(have)
                    + " MB. Free some storage and reopen the app to retry.");
        }
    }

    /** Whole file as UTF-8 text, or null when unreadable. */
    private static String readWholeFile(File f) {
        try {
            InputStream in = new FileInputStream(f);
            try {
                java.io.ByteArrayOutputStream out =
                        new java.io.ByteArrayOutputStream();
                byte[] buf = new byte[BundleExtract.BUFFER_BYTES];
                int n;
                while ((n = in.read(buf)) != -1) {
                    out.write(buf, 0, n);
                }
                return new String(out.toByteArray(), StandardCharsets.UTF_8);
            } finally {
                in.close();
            }
        } catch (IOException ignored) {
            return null;
        }
    }

    private static String readSmallFile(File f) {
        try {
            FileInputStream in = new FileInputStream(f);
            try {
                // Read the whole file (markers are a few bytes; the
                // setup status line is longer -- a fixed 64-byte
                // buffer used to truncate it mid-sentence).
                byte[] buf = new byte[2048];
                int total = 0;
                int n;
                while (total < buf.length
                        && (n = in.read(buf, total, buf.length - total)) != -1) {
                    total += n;
                }
                return total == 0 ? "" : new String(buf, 0, total, StandardCharsets.UTF_8);
            } finally {
                in.close();
            }
        } catch (IOException ignored) {
            return null;
        }
    }

    /**
     * True when setup has completed successfully for this APK's
     * content: the marker file holds the expected identity marker
     * for every extracted payload. A missing marker means setup
     * never ran or never finished; a marker naming other hashes
     * means the app was updated (or downgraded) to different
     * content since the last successful run -- versionCode alone
     * cannot tell, it is frozen across replace releases. Mirrors
     * the {@code .template-version} / {@code .bundle-version}
     * checks; no identity and unknown versionCode (0) always
     * re-runs, same as those markers.
     */
    public static boolean isSetupComplete(Context ctx) {
        String expected = BundleIdentity.expectedSetupMarker(
                contentIdentity(ctx), appVersionCode(ctx));
        if (expected == null) {
            return false;
        }
        File marker = new File(setupDir(ctx), SETUP_MARKER_FILE);
        if (!marker.isFile()) {
            return false;
        }
        String saved = readSmallFile(marker);
        return saved != null && saved.trim().equals(expected);
    }

    /**
     * Plain-language reason the last setup attempt failed, from the
     * status file -- or null when there is no recorded failure (never
     * attempted yet, or the last run succeeded).
     */
    public static String setupFailureReason(Context ctx) {
        File status = new File(setupDir(ctx), SETUP_STATUS_FILE);
        if (!status.isFile()) {
            return null;
        }
        String saved = readSmallFile(status);
        if (saved == null) {
            return null;
        }
        saved = saved.trim();
        return saved.isEmpty() || saved.equals("OK") ? null : saved;
    }

    /** The {@code <filesDir>/termux-setup} directory (marker + status live here). */
    private static File setupDir(Context ctx) {
        return new File(ctx.getFilesDir(), "termux-setup");
    }

    /** Best-effort write of the failure-cause line; never breaks setup. */
    private static void recordSetupFailure(Context ctx, String reason) {
        try {
            File dir = setupDir(ctx);
            dir.mkdirs();
            FileOutputStream os = new FileOutputStream(
                    new File(dir, SETUP_STATUS_FILE));
            try {
                os.write(reason.getBytes(StandardCharsets.UTF_8));
            } finally {
                os.close();
            }
        } catch (IOException ignored) {
            // Diagnostic only; the thrown IOException carries the cause.
        }
    }

    /** Best-effort clear of the failure record after a successful run. */
    private static void clearSetupFailure(Context ctx) {
        new File(setupDir(ctx), SETUP_STATUS_FILE).delete();
        // Legacy first-run files from before the no-exec rewrite:
        // the old marker could never be written (first-run.sh could
        // never run), but the old status file may hold the
        // FAILED_TO_START text -- drop both so nothing stale is read.
        new File(setupDir(ctx), ".first-run-ok").delete();
        new File(setupDir(ctx), ".first-run-status").delete();
    }

    /**
     * True when a usable prefix is already installed: the bootstrap
     * bash and the JDK's libc++ are present. Presence only -- the
     * old check also demanded them executable, but nothing in the
     * prefix is ever exec'd any more (Android 10+ refuses), so the
     * +x bit is no longer a signal of anything. apt is deliberately
     * NOT checked: it is dead weight in the prefix now.
     */
    public static boolean isInstalled(Context ctx) {
        File prefix = prefixDir(ctx);
        File bash = new File(prefix, "bin/bash");
        File libcxx = new File(prefix, "lib/libc++_shared.so");
        return bash.isFile() && libcxx.isFile();
    }

    /** The dir holding aapt2's shared-library closure: {@code <filesDir>/usr/lib/aapt2}. */
    public static File aapt2LibsDir(Context ctx) {
        return new File(new File(prefixDir(ctx), "lib"), AAPT2_LIBS_DIR_NAME);
    }

    /**
     * The extracted on-device C/C++ toolchain tree:
     * {@code <filesDir>/usr/lib/native-toolchain} (closure libs,
     * clang resource headers, trimmed sysroot). The compiler
     * binaries themselves are native libraries; see env().
     */
    /** The dir holding bash/busybox's closure: {@code <filesDir>/usr/lib/terminal}. */
    public static File terminalLibsDir(Context ctx) {
        return new File(new File(prefixDir(ctx), "lib"), TERMINAL_LIBS_DIR_NAME);
    }

    public static File nativeToolchainDir(Context ctx) {
        return new File(new File(prefixDir(ctx), "lib"),
                NATIVE_TOOLCHAIN_DIR_NAME);
    }

    // ------------------------------------------------------------------
    // Tiered readiness: who waits for what
    // ------------------------------------------------------------------

    /**
     * Setup run state, guarded by STATE_LOCK. The setup runner
     * holds the class lock (setupIfNeeded is synchronized) for the
     * whole run; waiters must NOT queue on that lock -- a create
     * or build only needs the bundle tier and unblocks the moment
     * that tier is ready, while template/aapt2 setup continues
     * behind it. Waiters sleep on STATE_LOCK and re-check their
     * tier on every stage publish (plus a short poll backstop).
     */
    private static final Object STATE_LOCK = new Object();
    /** Serialises setup runs; tier waiters never touch this lock. */
    private static final Object SETUP_RUN_LOCK = new Object();
    private static boolean setupRunning;
    private static int setupGeneration;
    private static String lastSetupFailure;

    /** Wakes tier waiters so they can re-check readiness. */
    private static void publishSetupState() {
        synchronized (STATE_LOCK) {
            STATE_LOCK.notifyAll();
        }
    }

    /** True while a setup run is in flight on some thread. */
    public static boolean isSetupRunning() {
        synchronized (STATE_LOCK) {
            return setupRunning;
        }
    }

    /**
     * Ensures the bundle tier (see isBundleReady) before a CLI
     * command runs: create/build/check/sync and friends wait only
     * for the bundle + prefix libs, never for the template or
     * aapt2 libs. Returns immediately when the tier is ready;
     * waits (with progress lines to {@code listener}) while
     * another thread's setup is running; runs setup itself when
     * nobody is -- the self-heal for a missing JDK, so the next
     * command fixes the bundle instead of failing until reopen.
     */
    public static void ensureBundleReady(Context ctx,
            ProgressListener listener) throws IOException {
        ensureReady(ctx, listener, false);
    }

    /**
     * Ensures FULL setup (bundle, bootstrap, template, aapt2 libs)
     * before a command that needs it -- the apk command, which
     * loads aapt2's library closure from the prefix.
     */
    public static void ensureFullReady(Context ctx,
            ProgressListener listener) throws IOException {
        ensureReady(ctx, listener, true);
    }

    private static void ensureReady(Context ctx, ProgressListener listener,
                                    boolean full) throws IOException {
        if (full ? isReady(ctx) : isBundleReady(ctx)) {
            return;
        }
        addProgressListener(listener);
        try {
            int seenGeneration;
            synchronized (STATE_LOCK) {
                seenGeneration = setupGeneration;
            }
            while (true) {
                if (full ? isReady(ctx) : isBundleReady(ctx)) {
                    return;
                }
                synchronized (STATE_LOCK) {
                    if (setupGeneration != seenGeneration
                            && lastSetupFailure != null) {
                        // The run we waited on failed: report it
                        // instead of immediately re-running the
                        // whole extraction behind the same command.
                        // The next command (or launch) retries.
                        throw new IOException(lastSetupFailure);
                    }
                    if (!setupRunning) {
                        break; // nobody is setting up: do it ourselves
                    }
                    try {
                        STATE_LOCK.wait(500);
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        throw new IOException(
                                "Interrupted while waiting for setup", e);
                    }
                }
            }
            setupIfNeeded(ctx, listener);
            if (full ? isReady(ctx) : isBundleReady(ctx)) {
                return;
            }
            String reason = setupFailureReason(ctx);
            throw new IOException(reason != null ? reason
                    : "setup did not finish");
        } finally {
            removeProgressListener(listener);
        }
    }

    /**
     * Installs the prefix if {@link #isInstalled} is false or the
     * installed bootstrap's content identity differs from this
     * APK's, then finishes setup WITHOUT exec'ing anything from
     * the prefix. Safe to call on every app start: when the setup
     * marker already holds this APK's content identity it returns
     * immediately. A missing or stale marker re-runs setup even
     * when the prefix is already installed -- a failed setup used
     * to be sticky (setup returned early on every later launch
     * and the failure was never retried or shown), and it must
     * not be again.
     *
     * <p>Install steps, in readiness order (setupStages): the CLI
     * bundle first, then the bootstrap extracted to a staging
     * directory next to the prefix (modes restored, SYMLINKS.txt
     * applied, staging moved into place, old prefix moved aside
     * first and deleted after the move succeeds), then the
     * template, then the no-exec steps in plain Java: prefix
     * tmp/home dirs, aapt2's library closure into
     * {@code <filesDir>/usr/lib/aapt2}, and the marker. Commands
     * wait only for their tier (ensureBundleReady /
     * ensureFullReady), with progress lines while they wait.
     *
     * <p>What used to happen here -- running first-run.sh with the
     * prefix bash to apt-install clang/cmake/gradle/git/aapt2/
     * apksigner/adb -- is gone: Android 10+ refuses to exec prefix
     * binaries (EACCES, proven on the Galaxy A50 2026-12-08), so
     * that script could never run and retrying it only failed
     * forever. aapt2 now ships as a native library + the closure
     * copied here; the other tools cannot be installed on the phone
     * at all (known limitation, see the class doc).
     */
    public static void setupIfNeeded(Context ctx, ProgressListener listener)
            throws IOException {
        synchronized (SETUP_RUN_LOCK) {
            setupIfNeededLocked(ctx, listener);
        }
    }

    private static void setupIfNeededLocked(Context ctx,
            ProgressListener listener) throws IOException {
        synchronized (STATE_LOCK) {
            setupRunning = true;
        }
        publishSetupState();
        try {
            setupStages(ctx, listener);
            synchronized (STATE_LOCK) {
                lastSetupFailure = null;
            }
        } catch (IOException e) {
            recordSetupFailure(ctx, e.getMessage());
            synchronized (STATE_LOCK) {
                lastSetupFailure = e.getMessage();
            }
            throw e;
        } finally {
            synchronized (STATE_LOCK) {
                setupRunning = false;
                setupGeneration++;
            }
            publishSetupState();
        }
    }

    /**
     * The setup stages, in readiness order: CLI bundle first
     * (create/build unblock here), then the bootstrap prefix
     * (the JDK's libraries), then the template and aapt2 libs
     * (only the apk command waits for those). Synchronized so
     * exactly one thread ever extracts; tier waiters sleep on
     * STATE_LOCK instead of queueing behind this lock.
     */
    private static synchronized void setupStages(Context ctx,
            ProgressListener listener) throws IOException {
        if (isSetupComplete(ctx) && isBundleCurrent(ctx)
                && isBundleComplete(ctx.getFilesDir())) {
            emitProgress(listener, "Termux setup complete.");
            return;
        }
        // The bundle and the prefix half touch different trees, so
        // they run side by side: on a first install both are big
        // XZ streams and the phone has cores to spare, and on an
        // update the unchanged half returns at once. The setup
        // marker is written only after both halves succeed.
        IOException[] failure = new IOException[1];
        Thread bundleThread = new Thread(() -> {
            try {
                installCliBundle(ctx, listener);
                publishSetupState();
            } catch (IOException e) {
                synchronized (failure) {
                    if (failure[0] == null) {
                        failure[0] = e;
                    }
                }
            }
        }, "aixfy-bundle-setup");
        bundleThread.start();
        try {
            setupPrefixStages(ctx, listener);
        } catch (IOException e) {
            synchronized (failure) {
                if (failure[0] == null) {
                    failure[0] = e;
                }
            }
        }
        try {
            bundleThread.join();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IOException("Setup interrupted", e);
        }
        if (failure[0] != null) {
            throw failure[0];
        }
        publishSetupState();
        if (isBundleReady(ctx)) {
            DaemonPrewarm.onSetupReady(ctx);
        }
        String expected = BundleIdentity.expectedSetupMarker(
                contentIdentity(ctx), appVersionCode(ctx));
        if (expected != null) {
            writeMarker(new File(setupDir(ctx), SETUP_MARKER_FILE),
                    expected);
        }
        clearSetupFailure(ctx);
        emitProgress(listener, "Termux setup complete.");
    }

    /** Bootstrap prefix, template and the no-exec installs. */
    private static void setupPrefixStages(Context ctx,
            ProgressListener listener) throws IOException {

        File filesDir = ctx.getFilesDir();
        File prefix = prefixDir(ctx);
        String expectedBootstrap = expectedMarker(ctx,
                BundleIdentity.KEY_BOOTSTRAP);
        File bootstrapMarker = new File(setupDir(ctx), BOOTSTRAP_MARKER_FILE);
        String savedBootstrap = bootstrapMarker.isFile()
                ? readSmallFile(bootstrapMarker) : null;
        if (BundleIdentity.needsExtract(savedBootstrap, expectedBootstrap,
                isInstalled(ctx))) {
            File staging = new File(filesDir, "usr-staging");
            File oldPrefix = new File(filesDir, "usr-old");
            deleteRecursively(staging);
            deleteRecursively(oldPrefix);

            if (listener != null) {
                emitProgress(listener, "Extracting Termux bootstrap " + BOOTSTRAP_VERSION + "...");
            }
            if (assetExists(ctx, BOOTSTRAP_TAR_XZ_ASSET)) {
                // Stream straight from the asset into staging;
                // the old prefix stays in place until the swap,
                // so the staging tree needs its full size free.
                BundleExtract.PayloadInfo info = payloadInfo(ctx);
                long total = info != null ? info.bootstrapTotal : 0;
                checkStagingSpace(filesDir, total, "Termux bootstrap");
                BundleExtract.extractTarXz(
                        ctx.getAssets().open(BOOTSTRAP_TAR_XZ_ASSET),
                        staging, null, null,
                        "Extracting Termux bootstrap",
                        progressAdapter(listener), total,
                        symlinkCreator());
            } else {
                // Zip fallback: the asset stream can only be read
                // once, but the Unix modes live in the zip central
                // directory, which is read separately from the
                // entries — so stage the zip as a file first.
                File bootstrapZip = new File(filesDir, "bootstrap-aarch64.zip");
                copyAsset(ctx, BOOTSTRAP_ASSET, bootstrapZip, listener,
                        "Preparing Termux bootstrap");
                BundleExtract.extractZip(bootstrapZip, staging, null, null,
                        "Extracting Termux bootstrap",
                        progressAdapter(listener));
                bootstrapZip.delete();
            }
            applySymlinks(staging, listener);

            // NOTE: the bootstrap's own etc/termux/bootstrap/
            // termux-bootstrap-second-stage.sh is deliberately NOT run: it
            // hardcodes TERMUX_PREFIX=/data/data/com.termux/files/usr and
            // runs postinst scripts against that path. There is no
            // configuration script to run any more -- setup is plain
            // Java below, because prefix exec is blocked.

            // Atomic-ish move: staging and prefix are siblings on the same
            // filesystem, so rename is atomic; a half-installed old prefix
            // is moved aside first and only deleted once the new one is in.
            // prefix/home is user data (HOME for CLI children), so it is
            // carried across a bootstrap replacement; tmp is not.
            File preservedHome = new File(filesDir, "usr-home-preserved");
            File oldHome = new File(prefix, "home");
            // A preserved home left by a crashed earlier swap is
            // the user's only copy when the prefix has none: keep
            // it and restore it below instead of deleting it.
            boolean homePreserved = preservedHome.isDirectory()
                    && !oldHome.isDirectory();
            if (!homePreserved) {
                deleteRecursively(preservedHome);
                homePreserved = oldHome.isDirectory()
                        && oldHome.renameTo(preservedHome);
            }
            if (prefix.exists()) {
                if (!prefix.renameTo(oldPrefix)) {
                    if (homePreserved) {
                        preservedHome.renameTo(oldHome);
                    }
                    throw new IOException("Could not move aside old prefix: " + prefix);
                }
            }
            if (!staging.renameTo(prefix)) {
                // Best effort: put the old prefix (and its home) back.
                if (oldPrefix.renameTo(prefix) && homePreserved) {
                    deleteRecursively(oldHome);
                    preservedHome.renameTo(oldHome);
                }
                throw new IOException("Could not move staged prefix into place: " + prefix);
            }
            if (homePreserved) {
                deleteRecursively(new File(prefix, "home"));
                if (!preservedHome.renameTo(new File(prefix, "home"))) {
                    // Never lose the preserved home silently: leave
                    // it where it is and fail, so the next launch
                    // retries setup instead of marking this done.
                    throw new IOException("Could not restore prefix home from "
                            + preservedHome);
                }
            }
            deleteRecursively(oldPrefix);
            if (expectedBootstrap != null) {
                writeMarker(bootstrapMarker, expectedBootstrap);
            }
        } else if (listener != null) {
            // Prefix is there but setup never finished (or the app
            // was updated since it did): retry it instead of
            // silently assuming the tools are installed.
            emitProgress(listener, "Termux prefix installed but setup "
                    + "never finished — retrying it...");
        }

        publishSetupState();
        // Template and the library closures are independent trees;
        // install them side by side. Each is identity-gated, so an
        // unchanged one returns at once.
        runParallel(
                () -> installTemplate(ctx, listener),
                () -> runNoExecSetup(ctx, listener));
    }

    private interface IoTask {
        void run() throws IOException;
    }

    /** Runs independent setup tasks together, first failure wins. */
    private static void runParallel(IoTask... tasks) throws IOException {
        IOException[] failure = new IOException[1];
        Thread[] threads = new Thread[tasks.length];
        for (int i = 0; i < tasks.length; i++) {
            IoTask task = tasks[i];
            threads[i] = new Thread(() -> {
                try {
                    task.run();
                } catch (IOException e) {
                    synchronized (failure) {
                        if (failure[0] == null) {
                            failure[0] = e;
                        }
                    }
                }
            }, "aixfy-setup-" + i);
            threads[i].start();
        }
        for (Thread thread : threads) {
            try {
                thread.join();
            } catch (InterruptedException e) {
                Thread.currentThread().interrupt();
                throw new IOException("Setup interrupted", e);
            }
        }
        if (failure[0] != null) {
            throw failure[0];
        }
    }

    /**
     * The no-exec half of setup, in plain Java: prefix tmp/home
     * dirs, then aapt2's library closure. The completion marker is
     * written ONLY when everything finishes (and any stale marker
     * is deleted first, so a marker can never survive a failed
     * run); a failure records its cause in the status file and
     * throws, so the caller can show it and the next launch
     * retries.
     */
    private static void runNoExecSetup(Context ctx, ProgressListener listener)
            throws IOException {
        File setupDir = setupDir(ctx);
        setupDir.mkdirs();
        // A marker from an older version (or a half-finished run) must
        // not survive this attempt: only a clean finish below rewrites it.
        new File(setupDir, SETUP_MARKER_FILE).delete();
        try {
            File prefix = prefixDir(ctx);
            new File(prefix, "tmp").mkdirs();
            new File(prefix, "home").mkdirs();
            runParallel(
                    () -> installAapt2Libs(ctx, listener),
                    () -> installTerminalLibs(ctx, listener),
                    () -> installNativeToolchain(ctx, listener));
        } catch (IOException e) {
            recordSetupFailure(ctx, e.getMessage());
            throw e;
        }
        // The completion marker is written by setupStages once
        // the bundle half has also succeeded.
    }

    /**
     * Copies aapt2's shared-library closure from the APK assets
     * ({@code termux/aapt2-libs/}) into {@link #aapt2LibsDir}
     * ({@code <filesDir>/usr/lib/aapt2}), so the native-lib aapt2
     * can load. Pure file copies -- no exec, no symlinks: each
     * asset is already named by its SONAME, which is exactly what
     * the loader looks up. Identity-gated like the template and
     * the bundle: skipped when the marker already holds this
     * APK's aapt2libs content identity. Copies land in a staging
     * sibling and swap in by rename (the closure is small), so a
     * half-copied closure is never marked current and stale
     * libraries from an older closure cannot survive. An empty
     * asset list fails loudly -- a closure with zero libs means
     * the build did not pack one.
     */
    public static void installAapt2Libs(Context ctx, ProgressListener listener)
            throws IOException {
        File dir = aapt2LibsDir(ctx);
        String expected = expectedMarker(ctx, BundleIdentity.KEY_AAPT2_LIBS);
        File marker = new File(dir, AAPT2_LIBS_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        if (!BundleIdentity.needsExtract(saved, expected, dir.isDirectory())) {
            return; // already the current closure
        }
        if (listener != null) {
            emitProgress(listener, "Installing aapt2 libraries...");
        }
        String[] names = ctx.getAssets().list(AAPT2_LIBS_ASSET_PREFIX);
        if (names == null || names.length == 0) {
            throw new IOException("aapt2 library closure is missing from the APK "
                    + "(no assets under " + AAPT2_LIBS_ASSET_PREFIX
                    + ") — reinstall the app.");
        }
        File staging = new File(dir.getParentFile(), AAPT2_LIBS_DIR_NAME + "-staging");
        File old = new File(dir.getParentFile(), AAPT2_LIBS_DIR_NAME + "-old");
        deleteRecursively(staging);
        deleteRecursively(old);
        staging.mkdirs();
        for (String name : names) {
            copyAsset(ctx, AAPT2_LIBS_ASSET_PREFIX + "/" + name,
                    new File(staging, name));
        }
        if (expected != null) {
            writeMarker(new File(staging, AAPT2_LIBS_VERSION_FILE), expected);
        }
        if (dir.exists() && !dir.renameTo(old)) {
            deleteRecursively(staging);
            throw new IOException("Could not move aside old aapt2 libraries: " + dir);
        }
        if (!staging.renameTo(dir)) {
            old.renameTo(dir); // best effort: put the old closure back
            throw new IOException("Could not move staged aapt2 libraries into place: " + dir);
        }
        deleteRecursively(old);
    }

    /**
     * Copies bash/busybox's shared-library closure from the APK
     * assets ({@code termux/terminal-libs/}) into
     * {@link #terminalLibsDir} ({@code <filesDir>/usr/lib/terminal}),
     * so the native-lib bash/busybox can load. Same shape as
     * {@link #installAapt2Libs}: identity-gated, staging sibling,
     * swap by rename, empty asset list fails loudly.
     */
    public static void installTerminalLibs(Context ctx, ProgressListener listener)
            throws IOException {
        File dir = terminalLibsDir(ctx);
        String expected = expectedMarker(ctx, BundleIdentity.KEY_TERMINAL_LIBS);
        File marker = new File(dir, TERMINAL_LIBS_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        if (!BundleIdentity.needsExtract(saved, expected, dir.isDirectory())) {
            return; // already the current closure
        }
        if (listener != null) {
            emitProgress(listener, "Installing terminal libraries...");
        }
        String[] names = ctx.getAssets().list(TERMINAL_LIBS_ASSET_PREFIX);
        if (names == null || names.length == 0) {
            throw new IOException("terminal library closure is missing from the APK "
                    + "(no assets under " + TERMINAL_LIBS_ASSET_PREFIX
                    + ") — reinstall the app.");
        }
        File staging = new File(dir.getParentFile(), TERMINAL_LIBS_DIR_NAME + "-staging");
        File old = new File(dir.getParentFile(), TERMINAL_LIBS_DIR_NAME + "-old");
        deleteRecursively(staging);
        deleteRecursively(old);
        staging.mkdirs();
        for (String name : names) {
            copyAsset(ctx, TERMINAL_LIBS_ASSET_PREFIX + "/" + name,
                    new File(staging, name));
        }
        if (expected != null) {
            writeMarker(new File(staging, TERMINAL_LIBS_VERSION_FILE), expected);
        }
        if (dir.exists() && !dir.renameTo(old)) {
            deleteRecursively(staging);
            throw new IOException("Could not move aside old terminal libraries: " + dir);
        }
        if (!staging.renameTo(dir)) {
            old.renameTo(dir); // best effort: put the old closure back
            throw new IOException("Could not move staged terminal libraries into place: " + dir);
        }
        deleteRecursively(old);
    }

    /**
     * Extracts the on-device C/C++ toolchain
     * ({@code termux/native-toolchain.tar.xz}, or the old
     * {@code .zip}: the clang/lld shared-library closure,
     * resource headers and trimmed sysroot) into
     * {@link #nativeToolchainDir}, so the native-library
     * clang/lld can load and compile. Identity-gated like the
     * aapt2 closure; extraction lands in a staging sibling and
     * swaps in by rename, so a half-extracted tree is never
     * marked current. A missing asset fails loudly -- the APK
     * was packed without the toolchain.
     */
    public static void installNativeToolchain(Context ctx,
            ProgressListener listener) throws IOException {
        File dir = nativeToolchainDir(ctx);
        String expected = expectedMarker(ctx,
                BundleIdentity.KEY_NATIVE_TOOLCHAIN);
        File marker = new File(dir, NATIVE_TOOLCHAIN_VERSION_FILE);
        String saved = marker.isFile() ? readSmallFile(marker) : null;
        boolean present = new File(dir, "sysroot/usr/include/jni.h").isFile()
                && new File(dir, "lib/libLLVM.so").isFile();
        if (!BundleIdentity.needsExtract(saved, expected, present)) {
            return; // already the current toolchain
        }
        if (listener != null) {
            emitProgress(listener, "Installing C/C++ compiler...");
        }
        File staging = new File(dir.getParentFile(),
                NATIVE_TOOLCHAIN_DIR_NAME + "-staging");
        File old = new File(dir.getParentFile(),
                NATIVE_TOOLCHAIN_DIR_NAME + "-old");
        deleteRecursively(staging);
        deleteRecursively(old);
        if (assetExists(ctx, NATIVE_TOOLCHAIN_TAR_XZ_ASSET)) {
            // Stream straight from the asset into staging; the
            // old tree stays in place until the swap, so the
            // staging tree needs its full size free.
            BundleExtract.PayloadInfo info = payloadInfo(ctx);
            long total = info != null ? info.nativeTotal : 0;
            checkStagingSpace(ctx.getFilesDir(), total, "C/C++ compiler");
            BundleExtract.extractTarXz(
                    ctx.getAssets().open(NATIVE_TOOLCHAIN_TAR_XZ_ASSET),
                    staging, null, null,
                    "Extracting C/C++ compiler",
                    progressAdapter(listener), total, symlinkCreator());
        } else {
            File zip = new File(ctx.getFilesDir(), "native-toolchain.zip");
            copyAsset(ctx, NATIVE_TOOLCHAIN_ASSET, zip, listener,
                    "Preparing C/C++ compiler");
            BundleExtract.extractZip(zip, staging, null, null,
                    "Extracting C/C++ compiler", progressAdapter(listener));
            zip.delete();
        }
        if (expected != null) {
            writeMarker(new File(staging, NATIVE_TOOLCHAIN_VERSION_FILE),
                    expected);
        }
        if (dir.exists() && !dir.renameTo(old)) {
            deleteRecursively(staging);
            throw new IOException("Could not move aside old C/C++ toolchain: "
                    + dir);
        }
        if (!staging.renameTo(dir)) {
            old.renameTo(dir); // best effort: put the old tree back
            throw new IOException("Could not move staged C/C++ toolchain "
                    + "into place: " + dir);
        }
        deleteRecursively(old);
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
     * AIXFY_AAPT2 points at aapt2 the same way (libaapt2.so in
     * nativeLibraryDir, shipped by {@code aixfy package-apk}) so
     * {@code aixfy apk} never depends on the apt-installed aapt2,
     * which only exists once first-run.sh has completed.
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
        // Create the tmp/home dirs env() names: setup's no-exec
        // half makes them only in the full tier, and a child
        // handed a TMPDIR that does not exist dies inside the
        // JVM (java.io.tmpdir, 2026-12-17). mkdirs is idempotent
        // and cheap; env() is the one place every child env is
        // built, so the dirs exist before any process starts.
        //noinspection ResultOfMethodCallIgnored
        new File(prefix, "tmp").mkdirs();
        //noinspection ResultOfMethodCallIgnored
        new File(prefix, "home").mkdirs();
        env.put("TMPDIR", new File(prefix, "tmp").getAbsolutePath());
        env.put("TERM", "xterm-256color");
        env.put("TERMUX_VERSION", BOOTSTRAP_VERSION);
        env.put("AIXFY_TERMUX_ENV", "1");
        // No sync-time upgrade check in the app (nothing to act
        // on; the CLI also skips it on AIXFY_TERMUX_ENV alone).
        env.put("AIXFY_NO_UPGRADE_CHECK", "1");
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
            // aapt2 as a native library, same seam as the JVM runner:
            // Android 10+ only lets an app exec from nativeLibraryDir,
            // so `aixfy apk` reads this path instead of relying on an
            // apt-installed aapt2, which the phone can never install.
            // The .so itself is shipped by `aixfy package-apk`; when
            // it is absent the CLI falls back to resolving aapt2 the
            // old way.
            env.put("AIXFY_AAPT2",
                    new File(nativeDir, AAPT2_LIB_NAME).getAbsolutePath());
            // The on-device C/C++ compiler, same seam: clang, lld
            // and llvm-strip as native libraries (exec from
            // nativeLibraryDir), their closure/resource/sysroot in
            // the extracted toolchain tree AIXFY_NATIVE_TOOLCHAIN
            // names. The CLI drives clang directly -- no CMake or
            // NDK on the phone.
            env.put("AIXFY_CLANG",
                    new File(nativeDir, CLANG_LIB_NAME).getAbsolutePath());
            env.put("AIXFY_LLD",
                    new File(nativeDir, LLD_LIB_NAME).getAbsolutePath());
            env.put("AIXFY_LLVM_STRIP",
                    new File(nativeDir, LLVM_STRIP_LIB_NAME).getAbsolutePath());
            // The editor terminal binaries, same seam: bash,
            // busybox and the PTY relay as native libraries.
            // ShellSession execs the relay, which forks bash on a
            // PTY; busybox applets are shell functions.
            env.put("AIXFY_BASH",
                    new File(nativeDir, BASH_LIB_NAME).getAbsolutePath());
            env.put("AIXFY_BUSYBOX",
                    new File(nativeDir, BUSYBOX_LIB_NAME).getAbsolutePath());
            env.put("AIXFY_PTY",
                    new File(nativeDir, PTY_LIB_NAME).getAbsolutePath());
        }
        env.put("AIXFY_TERMINAL_LIBS", terminalLibsDir(ctx).getAbsolutePath());
        env.put("AIXFY_NATIVE_TOOLCHAIN",
                nativeToolchainDir(ctx).getAbsolutePath());
        // Where aapt2's shared-library closure lives (installed by
        // installAapt2Libs): `aixfy apk` prepends this dir to
        // LD_LIBRARY_PATH for the aapt2 child only, so the closure
        // resolves without touching the global value every other
        // child (notably the JVM runner) relies on.
        env.put("AIXFY_AAPT2_LIBS", aapt2LibsDir(ctx).getAbsolutePath());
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

    /** Adapts the setup listener to the extraction core's progress. */
    private static BundleExtract.Progress progressAdapter(
            final ProgressListener listener) {
        if (listener == null) {
            return null;
        }
        return new BundleExtract.Progress() {
            @Override
            public void onProgress(String line) {
                emitProgress(listener, line);
            }
        };
    }

    /**
     * Applies the bootstrap's SYMLINKS.txt (see BundleExtract for
     * the format). Links are created with Os.symlink directly --
     * the old loop spawned /system/bin/ln once per link, 1146
     * process spawns on first run -- and only a link Os.symlink
     * refuses falls back to ln -sfn.
     */
    private static void applySymlinks(File prefix, ProgressListener listener)
            throws IOException {
        BundleExtract.applySymlinks(prefix, symlinkCreator(),
                progressAdapter(listener));
    }

    /** The Android symlink spelling, shared by every extractor. */
    private static BundleExtract.LinkCreator symlinkCreator() {
        return new BundleExtract.LinkCreator() {
            @Override
            public boolean create(String target, File link)
                    throws IOException {
                // ln -sfn overwrote whatever was there; Os.symlink
                // refuses an existing path, so unlink first. Never
                // delete a real directory tree to make room for a
                // link: that shape means the bootstrap changed
                // under us, and ln would fail on it too.
                if (FileIo.isSymlink(link) || link.isFile()) {
                    link.delete();
                }
                try {
                    Os.symlink(target, link.getAbsolutePath());
                    return true;
                } catch (ErrnoException | RuntimeException e) {
                    return createLinkWithLn(target, link);
                }
            }
        };
    }

    /** Fallback symlink creation via /system/bin/ln -sfn. */
    private static boolean createLinkWithLn(String target, File link)
            throws IOException {
        List<String> cmd = new ArrayList<>();
        cmd.add("/system/bin/ln");
        cmd.add("-sfn");
        cmd.add(target);
        cmd.add(link.getAbsolutePath());
        Process p = new ProcessBuilder(cmd).start();
        try {
            return p.waitFor() == 0;
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            throw new IOException("Interrupted while creating symlinks", e);
        }
    }

    private static void copyAsset(Context ctx, String asset, File dest)
            throws IOException {
        copyAsset(ctx, asset, dest, null, null);
    }

    /**
     * Copies one asset to a file, buffered (256 KB): the bundle
     * staging copy is ~400 MB and used to go through a 32 KB
     * unbuffered stream. When a listener and label are given,
     * percent/MB progress is reported as bytes land (the asset
     * size comes from openFd, which works because package-apk
     * stores assets uncompressed; a compressed asset simply
     * reports MB copied without a percent).
     */
    private static void copyAsset(Context ctx, String asset, File dest,
                                  ProgressListener listener, String label)
            throws IOException {
        long total = listener != null ? assetSize(ctx, asset) : -1;
        InputStream in = ctx.getAssets().open(asset);
        try {
            OutputStream os = new BufferedOutputStream(
                    new FileOutputStream(dest), BundleExtract.BUFFER_BYTES);
            try {
                byte[] buf = new byte[BundleExtract.BUFFER_BYTES];
                long done = 0;
                int lastPercent = -1;
                int n;
                while ((n = in.read(buf)) != -1) {
                    os.write(buf, 0, n);
                    done += n;
                    if (listener != null && label != null) {
                        if (total > 0) {
                            int percent = (int) Math.min(100,
                                    done * 100 / total);
                            if (percent != lastPercent) {
                                lastPercent = percent;
                                emitProgress(listener, label + ": " + percent
                                        + "% (" + BundleExtract.mb(done)
                                        + " / " + BundleExtract.mb(total)
                                        + " MB)");
                            }
                        } else if (done % (16L * 1024 * 1024) < n) {
                            emitProgress(listener, label + ": "
                                    + BundleExtract.mb(done) + " MB copied");
                        }
                    }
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
        // Never follow symlinks: the extracted trees contain
        // links (the Termux prefix is full of them), and emptying
        // a link's target would delete outside the tree.
        FileIo.deleteTreeNoFollow(f);
    }
}
