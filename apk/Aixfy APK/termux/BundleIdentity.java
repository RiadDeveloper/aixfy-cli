package com.riaddeveloper.aixfy;

import java.util.LinkedHashMap;
import java.util.Map;

/**
 * Content identity for everything setup extracts from the APK:
 * which extracted tree is current is decided by WHAT the APK
 * carries, never by versionCode.
 *
 * <p>Why: versionCode is frozen at 2 across v1.0.0 replace
 * releases (Android only refuses a LOWER versionCode, and the
 * version never bumps), so the old markers -- .bundle-version,
 * .template-version, .aapt2-libs-version, .setup-ok, each holding
 * the versionCode -- matched forever after the first install.
 * Every replace release updated the shell and the native
 * libraries (Android replaces those itself) but left the
 * extracted CLI bundle, template and aapt2 closure stale on the
 * phone: old jars, old CLI tree, indefinitely. That is how the
 * Xtend validator note survived a jar fix that was proven clean
 * in the sandbox -- the phone was still running the old jar.
 *
 * <p>{@code aixfy package-apk} now stamps the APK with a small
 * asset, {@code cli/aixfy-content.identity}: one
 * {@code key=sha256hex} line per extracted payload (bundle,
 * template, bootstrap, aapt2libs). The bundle hash is over the
 * bundle's own signed manifest entry, which hashes every file
 * in the bundle zip, so any changed jar or binary changes it.
 * Setup stores the expected marker for each payload next to the
 * extracted tree and re-extracts exactly when it differs:
 * same content skips, changed content re-extracts once, a
 * downgrade to different content re-extracts too, and a missing
 * or corrupt marker never matches.
 *
 * <p>Pure Java, no Android imports, so the marker decisions are
 * unit-testable on a plain JVM (same shape as PrewarmPlan).
 * TermuxSetup owns the file I/O; this class owns the rules.
 */
final class BundleIdentity {

    /** Identity keys, one per extracted payload. */
    static final String KEY_BUNDLE = "bundle";
    static final String KEY_TEMPLATE = "template";
    static final String KEY_BOOTSTRAP = "bootstrap";
    static final String KEY_AAPT2_LIBS = "aapt2libs";
    static final String KEY_NATIVE_TOOLCHAIN = "nativetoolchain";
    static final String KEY_TERMINAL_LIBS = "terminallibs";

    private BundleIdentity() {
    }

    /**
     * Parses the identity asset text ({@code key=sha256hex} lines,
     * {@code #} comments and blank lines ignored). A line without
     * {@code =}, an empty key, or a value that is not 64 lowercase
     * hex chars is dropped -- a corrupt identity must degrade to
     * "unknown" for that payload, never to a marker that could
     * accidentally match. Returns an empty map for null input.
     */
    static Map<String, String> parse(String text) {
        Map<String, String> out = new LinkedHashMap<>();
        if (text == null) {
            return out;
        }
        for (String raw : text.split("\n")) {
            String line = raw.trim();
            if (line.isEmpty() || line.startsWith("#")) {
                continue;
            }
            int eq = line.indexOf('=');
            if (eq <= 0) {
                continue;
            }
            String key = line.substring(0, eq).trim();
            String value = line.substring(eq + 1).trim();
            if (!key.isEmpty() && isSha256Hex(value)) {
                out.put(key, value);
            }
        }
        return out;
    }

    private static boolean isSha256Hex(String value) {
        if (value.length() != 64) {
            return false;
        }
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'))) {
                return false;
            }
        }
        return true;
    }

    /**
     * The marker content setup expects for one payload:
     * {@code <key>:<sha256hex>} when the APK carries an identity
     * for it. When it does not (an APK packed by an older
     * package-apk, which wrote no identity asset), fall back to
     * the legacy versionCode marker so such an APK behaves
     * exactly as it did before -- re-extracting on every launch
     * would be worse than the old staleness. Unknown versionCode
     * (0) yields null: nothing can match, always re-extract,
     * same as the old markers.
     */
    static String expectedMarker(Map<String, String> identity, String key,
                                 int versionCode) {
        String hash = identity != null ? identity.get(key) : null;
        if (hash != null) {
            return key + ":" + hash;
        }
        return versionCode > 0 ? String.valueOf(versionCode) : null;
    }

    /**
     * The setup-completion marker: every payload's expected
     * marker joined, so setup re-runs when ANY extracted payload
     * changed. Null when any payload has no expected marker
     * (unknown versionCode and no identity) -- setup then always
     * re-runs, as before.
     */
    static String expectedSetupMarker(Map<String, String> identity,
                                      int versionCode) {
        String[] keys = {KEY_BUNDLE, KEY_TEMPLATE, KEY_BOOTSTRAP,
                KEY_AAPT2_LIBS, KEY_NATIVE_TOOLCHAIN, KEY_TERMINAL_LIBS};
        StringBuilder sb = new StringBuilder();
        for (String key : keys) {
            String marker = expectedMarker(identity, key, versionCode);
            if (marker == null) {
                return null;
            }
            if (sb.length() > 0) {
                sb.append('\n');
            }
            sb.append(marker);
        }
        return sb.toString();
    }

    /**
     * The one decision every payload shares: skip extraction
     * only when the saved marker is exactly the expected one AND
     * the extracted files are actually present. A missing marker
     * (first install, half-finished extraction -- markers are
     * deleted before extraction and written last), a corrupt
     * marker, a changed payload, a downgrade, or missing files
     * all re-extract.
     */
    static boolean needsExtract(String savedMarker, String expectedMarker,
                                boolean filesPresent) {
        if (expectedMarker == null || savedMarker == null) {
            return true;
        }
        return !savedMarker.trim().equals(expectedMarker) || !filesPresent;
    }
}
