package com.riaddeveloper.aixfy;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileReader;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;

/**
 * Which compiler daemons a project (or a bare app launch) should
 * warm, decided from the project's sources and {@code aixfy.yml}
 * hints. Pure Java, no Android classes — unit-testable on a plain
 * JVM like {@link ProjectMeta}; {@link DaemonPrewarm} owns the
 * lifecycle (parallel starts, stagger, stop, build pause) and
 * only consumes the ordered command lists decided here.
 *
 * <p>The selection mirrors the CLI's own decisions, so the app
 * warms exactly what a build would use:</p>
 * <ul>
 *   <li>Xtend daemon only when {@code .xtend} sources exist AND
 *       {@code xtend: true} is set — the CLI fails a build with
 *       {@code .xtend} files but no {@code xtend: true}, and its
 *       build-time prefetch gates the same way.</li>
 *   <li>Kotlin daemon when {@code .kt} sources exist (the CLI
 *       flips Kotlin on from the sources alone).</li>
 *   <li>javac and D8 always: the annotation-processor pass and
 *       dex run in every build.</li>
 *   <li>R8 when {@code R8: true}, or forced the way the CLI
 *       forces it: Xtend or Kotlin on and no ProGuard chosen
 *       (their runtimes are too large to ship unshrunk).
 *       {@code proguard: true} without {@code R8: true} means no
 *       R8 daemon — ProGuard has no daemon.</li>
 *   <li>A project with no sources yet (just created) falls back
 *       to the config intent: {@code xtend: true}, a Kotlin
 *       config, or the legacy {@code language:} key picks the
 *       language daemon the user is about to write in.</li>
 * </ul>
 *
 * <p>Order is start order: language daemon(s) first (slowest
 * to warm, needed first in a build; Kotlin before Xtend when
 * both), then javac, R8, D8 (build order, slowest first).
 * {@link DaemonPrewarm} runs each language warmup alone —
 * parallel warmups starve each other — and staggers the rest.</p>
 *
 * <p>The config scan is deliberately shallow — top-level keys
 * only, no YAML parser. A misread hint only costs readiness
 * (the build still compiles cold and warms for next time); it
 * can never break a build. Terminal flags ({@code --r8} /
 * {@code --proguard}) are invisible here, same limit.</p>
 */
final class PrewarmPlan {

    static final String KOTLIN = "kotlin-daemon";
    static final String XTEND = "xtend-daemon";
    static final String JAVAC = "javac-daemon";
    static final String D8 = "d8-daemon";
    static final String R8 = "r8-daemon";

    /** Config file names the CLI recognises, in its own order. */
    private static final String[] CONFIG_NAMES = {
            "aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml",
    };

    private PrewarmPlan() {
    }

    /** Everything the selection reads about one project. */
    static final class Inputs {
        boolean hasXtendSrc;
        boolean hasKotlinSrc;
        boolean hasJavaSrc;
        /** Null when the key is absent or unreadable. */
        Boolean cfgXtend;
        Boolean cfgKotlin;
        Boolean cfgR8;
        Boolean cfgProguard;
        /** Normalised legacy {@code language:} value, or null. */
        String languageKey;

        boolean hasAnySrc() {
            return hasXtendSrc || hasKotlinSrc || hasJavaSrc;
        }

        @Override
        public String toString() {
            return "src[xtend=" + hasXtendSrc + " kotlin=" + hasKotlinSrc
                    + " java=" + hasJavaSrc + "] cfg[xtend=" + cfgXtend
                    + " kotlin=" + cfgKotlin + " R8=" + cfgR8
                    + " proguard=" + cfgProguard + " language=" + languageKey + "]";
        }
    }

    /** True when the folder is an extension project (has a config). */
    static boolean isProjectDir(File dir) {
        if (dir == null || !dir.isDirectory()) {
            return false;
        }
        for (String name : CONFIG_NAMES) {
            if (new File(dir, name).isFile()) {
                return true;
            }
        }
        return false;
    }

    /**
     * Reads a project's sources + config hints. Filesystem walk,
     * bounded by {@link ProjectMeta#collectSources} — call it off
     * the UI thread.
     */
    static Inputs scanProject(File projectDir) {
        Inputs in = new Inputs();
        if (projectDir == null) {
            return in;
        }
        for (File source : ProjectMeta.collectSources(projectDir)) {
            switch (ProjectMeta.extensionOf(source)) {
                case "xtend": in.hasXtendSrc = true; break;
                case "kt": in.hasKotlinSrc = true; break;
                case "java": in.hasJavaSrc = true; break;
                default: break;
            }
        }
        scanConfig(projectDir, in);
        return in;
    }

    private static boolean xtendDaemonNeeded(Inputs in) {
        if (in.hasXtendSrc) {
            return Boolean.TRUE.equals(in.cfgXtend);
        }
        return !in.hasAnySrc()
                && (Boolean.TRUE.equals(in.cfgXtend)
                        || "xtend".equals(in.languageKey));
    }

    private static boolean kotlinDaemonNeeded(Inputs in) {
        if (in.hasKotlinSrc) {
            return true;
        }
        return !in.hasAnySrc()
                && (Boolean.TRUE.equals(in.cfgKotlin)
                        || "kotlin".equals(in.languageKey));
    }

    private static boolean r8DaemonNeeded(Inputs in) {
        if (Boolean.TRUE.equals(in.cfgR8)) {
            return true;
        }
        if (Boolean.TRUE.equals(in.cfgProguard)) {
            return false;
        }
        // The CLI forces R8 when Xtend or Kotlin is on (config or
        // sources), unless ProGuard was chosen instead.
        return Boolean.TRUE.equals(in.cfgXtend)
                || in.hasKotlinSrc
                || Boolean.TRUE.equals(in.cfgKotlin)
                || (!in.hasAnySrc()
                        && ("xtend".equals(in.languageKey)
                                || "kotlin".equals(in.languageKey)));
    }

    /**
     * Ordered daemon commands to warm for a project open. The
     * set stays project-targeted so this project's javac is
     * never queued behind a language warmup it does not need;
     * the other language daemon is kept warm by the launch set
     * ({@link #launchDaemons}) and by its own project opens,
     * and a queued start for it is never dropped here.
     */
    static List<String> neededDaemons(Inputs in) {
        List<String> out = new ArrayList<>();
        if (kotlinDaemonNeeded(in)) {
            out.add(KOTLIN);
        }
        if (xtendDaemonNeeded(in)) {
            out.add(XTEND);
        }
        out.add(JAVAC);
        if (r8DaemonNeeded(in)) {
            out.add(R8);
        }
        out.add(D8);
        return out;
    }

    /**
     * Ordered daemon commands to warm at app launch and on
     * every return to the foreground, before any project is
     * open: BOTH language daemons, then javac, R8 and D8 —
     * everything stays set up, so whichever project the user
     * opens first (Java, Kotlin or Xtend) builds warm with no
     * "Still working" cold-compile wait. Warming only the
     * last-used language left the other one cold: a 1-file
     * Kotlin build took 48.8s on the phone (37.6s of it the
     * cold Kotlin compile) while warm Java took ~3s
     * (2026-12-16). Kotlin goes first and alone, then Xtend
     * alone, then the rest staggered ({@link DaemonPrewarm}
     * enforces the alone part; parallel warmups starve each
     * other).
     *
     * <p>javac warms here safely without a project: the daemon
     * is project-independent — each compile request carries
     * its project env in a sidecar file, the fingerprint is
     * jars + Java only, and the explicit-start deep warmup
     * runs the processor against a skeleton project under the
     * daemon's warmup dir (pkg/commands/javac_daemon.go).</p>
     *
     * <p>RAM: both language JVMs resident is deliberate (the
     * user's explicit demand — everything stays set up). All
     * five daemons together hold about 1.09 GB while running;
     * each idle-exits after 1800s, and TRIM_MEMORY_COMPLETE
     * stops them all as the safety valve.</p>
     */
    static List<String> launchDaemons() {
        List<String> out = new ArrayList<>();
        out.add(KOTLIN);
        out.add(XTEND);
        out.add(JAVAC);
        out.add(R8);
        out.add(D8);
        return out;
    }

    // ------------------------------------------------------------------
    // aixfy.yml hint scan (top-level keys only)
    // ------------------------------------------------------------------

    private static void scanConfig(File projectDir, Inputs in) {
        File config = null;
        for (String name : CONFIG_NAMES) {
            File candidate = new File(projectDir, name);
            if (candidate.isFile()) {
                config = candidate;
                break;
            }
        }
        if (config == null) {
            return;
        }
        boolean kotlinKeySeen = false;
        boolean kotlinVersionSeen = false;
        try (BufferedReader reader = new BufferedReader(new FileReader(config))) {
            String line;
            boolean inKotlinBlock = false;
            while ((line = reader.readLine()) != null) {
                if (line.trim().isEmpty() || line.trim().startsWith("#")) {
                    continue;
                }
                boolean indented = Character.isWhitespace(line.charAt(0));
                if (indented) {
                    // Only the kotlin: block's enabled: matters.
                    if (inKotlinBlock) {
                        String[] kv = splitKey(line.trim());
                        if (kv != null && kv[0].equals("enabled")) {
                            in.cfgKotlin = parseBool(kv[1]);
                        }
                    }
                    continue;
                }
                inKotlinBlock = false;
                String[] kv = splitKey(line.trim());
                if (kv == null) {
                    continue;
                }
                switch (kv[0]) {
                    case "xtend":
                        in.cfgXtend = parseBool(kv[1]);
                        break;
                    case "kotlin":
                        kotlinKeySeen = true;
                        if (kv[1].isEmpty()) {
                            // Block form: a kotlin: map enables
                            // Kotlin unless enabled: false inside.
                            in.cfgKotlin = Boolean.TRUE;
                            inKotlinBlock = true;
                        } else {
                            in.cfgKotlin = parseBool(kv[1]);
                        }
                        break;
                    case "kotlin_version":
                        kotlinVersionSeen = true;
                        break;
                    case "r8":
                        in.cfgR8 = parseBool(kv[1]);
                        break;
                    case "proguard":
                        in.cfgProguard = parseBool(kv[1]);
                        break;
                    case "language":
                        in.languageKey = normaliseLanguage(kv[1]);
                        break;
                    default:
                        break;
                }
            }
        } catch (IOException ignored) {
            // Unreadable config: sources alone decide.
        }
        // A kotlin_version pin implies Kotlin-on when the kotlin:
        // key itself is absent (the CLI reads it the same way).
        if (!kotlinKeySeen && kotlinVersionSeen && in.cfgKotlin == null) {
            in.cfgKotlin = Boolean.TRUE;
        }
    }

    /** "key: value" -> {lower-cased key, raw value}, or null. */
    private static String[] splitKey(String trimmedLine) {
        int colon = trimmedLine.indexOf(':');
        if (colon <= 0) {
            return null;
        }
        String key = trimmedLine.substring(0, colon).trim()
                .toLowerCase(Locale.ROOT);
        String value = trimmedLine.substring(colon + 1).trim();
        return new String[]{key, value};
    }

    /** YAML-ish boolean, or null when the value is neither. */
    private static Boolean parseBool(String raw) {
        String value = cleanValue(raw);
        switch (value) {
            case "true":
            case "yes":
            case "on":
                return Boolean.TRUE;
            case "false":
            case "no":
            case "off":
                return Boolean.FALSE;
            default:
                return null;
        }
    }

    private static String normaliseLanguage(String raw) {
        switch (cleanValue(raw)) {
            case "java": return "java";
            case "kotlin":
            case "kt": return "kotlin";
            case "xtend": return "xtend";
            default: return null;
        }
    }

    /** Strips quotes and a trailing comment, lower-cases. */
    private static String cleanValue(String raw) {
        String value = raw == null ? "" : raw.trim();
        int hash = value.indexOf('#');
        if (hash >= 0) {
            value = value.substring(0, hash).trim();
        }
        if (value.length() >= 2
                && ((value.startsWith("\"") && value.endsWith("\""))
                        || (value.startsWith("'") && value.endsWith("'")))) {
            value = value.substring(1, value.length() - 1).trim();
        }
        return value.toLowerCase(Locale.ROOT);
    }
}
