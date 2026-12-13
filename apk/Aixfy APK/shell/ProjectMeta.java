package com.riaddeveloper.aixfy;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileReader;
import java.io.IOException;
import java.io.InputStream;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * Project metadata read off the project directory itself: the
 * extension language and the extension's main logo.
 *
 * <p>Pure Java, no Android classes — unit-testable on a plain JVM
 * (see the harness in /tmp; the Bitmap half lives in
 * {@link ProjectIcon}, which only consumes what this class finds).
 *
 * <h2>Language (redesign item 16)</h2>
 * The old home list read a {@code language:} key out of
 * {@code aixfy.yml}. That key is a legacy compatibility field: the
 * CLI build reads the language from the source file extensions and
 * {@code aixfy create} never writes the key — so every real project
 * showed "Unknown language". Detection now reads the actual sources:
 * the language of the component source (the file carrying
 * {@code @DesignerComponent} / {@code @Component}) is the project's
 * language; a project with several languages shows that main one.
 * With no component source, the language with the most source files
 * wins (ties break Java, then Kotlin, then Xtend). The
 * {@code language:} key is only a last resort, for hand-written
 * configs with no sources at all.
 *
 * <h2>Logo (redesign item 17)</h2>
 * The extension's main logo is the icon the component declares with
 * {@code iconName} — {@code aixfy create} copies the default one to
 * {@code assets/icon.png}. Lookup order: {@code assets/icon.png},
 * then the file the component source names in {@code iconName}
 * (under {@code assets/}, else at the project root), then any other
 * {@code *.png} in {@code assets/}. Nothing here decodes the image:
 * {@link #pngSize(File)} reads the PNG header for dimensions (so the
 * caller can downsample before decoding) and {@link ProjectIcon}
 * does the actual decode, guarded against corrupt/oversized files.
 */
public final class ProjectMeta {

    private ProjectMeta() {}

    /** Directories never searched for sources (caches, VCS, output). */
    private static final Set<String> SKIP_DIRS = new HashSet<>(Arrays.asList(
            ".git", ".AIXFY", "out", "build", ".idea", ".vscode",
            ".gradle", "deps", "node_modules"));

    /** Max files walked per project (home list must stay fast). */
    private static final int MAX_FILES_WALKED = 2000;

    /** Max bytes read from one source file while looking for markers. */
    private static final int MAX_SOURCE_READ_BYTES = 512 * 1024;

    private static final Pattern COMPONENT_ANNOTATION =
            Pattern.compile("@(DesignerComponent|Component)\\b");
    // Semicolon optional: Java requires it, Kotlin and Xtend
    // forbid/omit it ("package com.example.foo" then a newline).
    private static final Pattern PACKAGE_DECL =
            Pattern.compile("^\\s*package\\s+([A-Za-z_][A-Za-z0-9_]*(\\.[A-Za-z_][A-Za-z0-9_]*)*)(?:\\s*;|\\s*(?://[^\\n]*)?$)",
                    Pattern.MULTILINE);
    private static final Pattern ICON_NAME =
            Pattern.compile("iconName\\s*=\\s*\"([^\"]+)\"");
    private static final Pattern LANGUAGE_LINE =
            Pattern.compile("^language\\s*:\\s*\"?([^\"\\s#]+)\"?");

    // ------------------------------------------------------------------
    // Language
    // ------------------------------------------------------------------

    /**
     * The project's main language: "Java", "Kotlin" or "Xtend".
     * Null when the project has no sources and no usable
     * {@code language:} key — the caller then shows "Unknown language".
     */
    public static String detectLanguage(File projectDir) {
        if (projectDir == null || !projectDir.isDirectory()) {
            return null;
        }
        List<File> sources = collectSources(projectDir);
        if (!sources.isEmpty()) {
            File component = findComponentSource(projectDir, sources);
            if (component != null) {
                return displayName(extensionOf(component));
            }
            int java = 0, kotlin = 0, xtend = 0;
            for (File source : sources) {
                switch (extensionOf(source)) {
                    case "java": java++; break;
                    case "kt": kotlin++; break;
                    case "xtend": xtend++; break;
                    default: break;
                }
            }
            // Ties break Java, then Kotlin, then Xtend (fixed order,
            // so the chip never flickers between list refreshes).
            if (java >= kotlin && java >= xtend && java > 0) {
                return "Java";
            }
            if (kotlin >= xtend && kotlin > 0) {
                return "Kotlin";
            }
            if (xtend > 0) {
                return "Xtend";
            }
        }
        return readLanguageKey(projectDir);
    }

    /** File extension without the dot, lower-cased ("java", "kt", "xtend", ""). */
    static String extensionOf(File file) {
        String name = file.getName();
        int dot = name.lastIndexOf('.');
        if (dot < 0 || dot == name.length() - 1) {
            return "";
        }
        return name.substring(dot + 1).toLowerCase(Locale.ROOT);
    }

    /** "java" -> "Java", "kt" -> "Kotlin", "xtend" -> "Xtend", else null. */
    static String displayName(String extension) {
        switch (extension) {
            case "java": return "Java";
            case "kt": return "Kotlin";
            case "xtend": return "Xtend";
            default: return null;
        }
    }

    /**
     * All .java/.kt/.xtend files under the project (src/ first when
     * present, else the whole tree), skipping cache/VCS/output dirs,
     * in path order so results are deterministic.
     */
    static List<File> collectSources(File projectDir) {
        List<File> out = new ArrayList<>();
        File src = new File(projectDir, "src");
        File root = src.isDirectory() ? src : projectDir;
        walkSources(root, out);
        out.sort((a, b) -> a.getAbsolutePath().compareTo(b.getAbsolutePath()));
        return out;
    }

    private static void walkSources(File dir, List<File> out) {
        if (out.size() >= MAX_FILES_WALKED) {
            return;
        }
        File[] children = dir.listFiles();
        if (children == null) {
            return;
        }
        Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
        for (File child : children) {
            if (out.size() >= MAX_FILES_WALKED) {
                return;
            }
            if (child.isDirectory()) {
                if (!SKIP_DIRS.contains(child.getName())) {
                    walkSources(child, out);
                }
            } else {
                String ext = extensionOf(child);
                if ("java".equals(ext) || "kt".equals(ext) || "xtend".equals(ext)) {
                    out.add(child);
                }
            }
        }
    }

    /**
     * The component source: the file carrying
     * {@code @DesignerComponent} or {@code @Component}. With several,
     * the one named after the project wins (the main component —
     * {@code aixfy create} names it after the project); otherwise the
     * first in path order, so the choice never flickers.
     */
    static File findComponentSource(List<File> sources, String projectName) {
        File first = null;
        for (File source : sources) {
            String text = readHead(source);
            if (text != null && COMPONENT_ANNOTATION.matcher(text).find()) {
                if (first == null) {
                    first = source;
                }
                if (projectName != null) {
                    String base = source.getName();
                    int dot = base.lastIndexOf('.');
                    if (dot > 0) {
                        base = base.substring(0, dot);
                    }
                    if (base.equalsIgnoreCase(projectName)) {
                        return source;
                    }
                }
            }
        }
        return first;
    }

    /** The component source of a project (see {@link #findComponentSource}). */
    static File findComponentSource(File projectDir, List<File> sources) {
        return findComponentSource(sources,
                projectDir == null ? null : projectDir.getName());
    }

    /** First {@link #MAX_SOURCE_READ_BYTES} of a file as text, or null when unreadable. */
    static String readHead(File file) {
        if (file == null || !file.isFile() || file.length() > 64L * 1024 * 1024) {
            return null;
        }
        try (InputStream in = new FileInputStream(file)) {
            byte[] buf = new byte[(int) Math.min(file.length(), MAX_SOURCE_READ_BYTES)];
            int read = 0;
            while (read < buf.length) {
                int n = in.read(buf, read, buf.length - read);
                if (n < 0) {
                    break;
                }
                read += n;
            }
            return new String(buf, 0, read, "UTF-8");
        } catch (IOException e) {
            return null;
        }
    }

    /** The package declaration of a source file (Java/Kotlin/Xtend), or "" when none. */
    static String packageOf(File source) {
        String text = readHead(source);
        if (text == null) {
            return "";
        }
        Matcher m = PACKAGE_DECL.matcher(text);
        return m.find() ? m.group(1) : "";
    }

    /** The {@code iconName = "..."} value of a source file, or null when none. */
    static String iconNameOf(File source) {
        String text = readHead(source);
        if (text == null) {
            return null;
        }
        Matcher m = ICON_NAME.matcher(text);
        return m.find() ? m.group(1) : null;
    }

    /**
     * Legacy fallback: the {@code language:} key of aixfy.yml,
     * normalised to a display name. Accepts "java", "kotlin"/"kt"
     * and "xtend" (any case). Null when absent or unknown.
     */
    static String readLanguageKey(File projectDir) {
        File yml = new File(projectDir, "aixfy.yml");
        if (!yml.isFile()) {
            return null;
        }
        try (BufferedReader reader = new BufferedReader(new FileReader(yml))) {
            String line;
            while ((line = reader.readLine()) != null) {
                Matcher m = LANGUAGE_LINE.matcher(line.trim());
                if (m.find()) {
                    return displayLanguageName(m.group(1));
                }
            }
        } catch (IOException ignored) {
            // Unreadable config: no language to show.
        }
        return null;
    }

    /** "java" -> "Java", "kotlin"/"kt" -> "Kotlin", "xtend" -> "Xtend", else null. */
    static String displayLanguageName(String raw) {
        if (raw == null) {
            return null;
        }
        switch (raw.toLowerCase(Locale.ROOT)) {
            case "java": return "Java";
            case "kotlin":
            case "kt": return "Kotlin";
            case "xtend": return "Xtend";
            default: return null;
        }
    }

    // ------------------------------------------------------------------
    // Logo
    // ------------------------------------------------------------------

    /**
     * The extension's main logo file, or null when the project has
     * none. Order: {@code assets/icon.png}; the file the component
     * source names in {@code iconName}; any other {@code *.png} in
     * {@code assets/}.
     */
    public static File findIconFile(File projectDir) {
        if (projectDir == null || !projectDir.isDirectory()) {
            return null;
        }
        File assets = new File(projectDir, "assets");
        File icon = new File(assets, "icon.png");
        if (icon.isFile()) {
            return icon;
        }
        List<File> sources = collectSources(projectDir);
        File component = findComponentSource(projectDir, sources);
        if (component != null) {
            String named = iconNameOf(component);
            if (named != null && !named.isEmpty() && !named.contains("..")) {
                File candidate = new File(assets, named);
                if (candidate.isFile()) {
                    return candidate;
                }
                candidate = new File(projectDir, named);
                if (candidate.isFile()) {
                    return candidate;
                }
                candidate = new File(assets, new File(named).getName());
                if (candidate.isFile()) {
                    return candidate;
                }
            }
        }
        if (assets.isDirectory()) {
            File[] children = assets.listFiles();
            if (children != null) {
                Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
                for (File child : children) {
                    if (child.isFile()
                            && "png".equals(extensionOf(child))) {
                        return child;
                    }
                }
            }
        }
        return null;
    }

    /**
     * PNG dimensions ({width, height}) read from the IHDR chunk —
     * no decode, so it is safe on huge files. Null when the file is
     * not a PNG or its header is unreadable (corrupt/truncated).
     */
    public static int[] pngSize(File png) {
        if (png == null || !png.isFile() || png.length() < 24) {
            return null;
        }
        try (InputStream in = new FileInputStream(png)) {
            byte[] head = new byte[24];
            int read = 0;
            while (read < head.length) {
                int n = in.read(head, read, head.length - read);
                if (n < 0) {
                    return null;
                }
                read += n;
            }
            // PNG signature + "IHDR" at offset 12.
            byte[] sig = {(byte) 0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A};
            for (int i = 0; i < sig.length; i++) {
                if (head[i] != sig[i]) {
                    return null;
                }
            }
            if (head[12] != 'I' || head[13] != 'H' || head[14] != 'D' || head[15] != 'R') {
                return null;
            }
            int w = be32(head, 16);
            int h = be32(head, 20);
            if (w <= 0 || h <= 0 || w > 100000 || h > 100000) {
                return null;
            }
            return new int[]{w, h};
        } catch (IOException e) {
            return null;
        }
    }

    private static int be32(byte[] buf, int off) {
        return ((buf[off] & 0xFF) << 24) | ((buf[off + 1] & 0xFF) << 16)
                | ((buf[off + 2] & 0xFF) << 8) | (buf[off + 3] & 0xFF);
    }

    /**
     * BitmapFactory inSampleSize (power of two): the largest sample
     * that still decodes both dimensions at or above {@code maxPx}
     * (the standard calculation — the caller scales to the exact
     * size afterwards). 1 when already small.
     */
    public static int sampleSizeFor(int width, int height, int maxPx) {
        if (maxPx <= 0) {
            return 1;
        }
        int sample = 1;
        while (width / (sample * 2) >= maxPx && height / (sample * 2) >= maxPx) {
            sample *= 2;
        }
        return sample;
    }
}
