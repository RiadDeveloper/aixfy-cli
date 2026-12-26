package com.riaddeveloper.aixfy;

import java.io.BufferedInputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Matcher;
import java.util.regex.Pattern;
import java.util.zip.ZipEntry;
import java.util.zip.ZipInputStream;

/**
 * Migrate — import a project ZIP from the homepage (redesign item 3).
 * Not a command: the homepage Migrate button picks a ZIP with the
 * Android file picker and this class turns it into a project in the
 * projects folder.
 *
 * <p>Pure Java, no Android classes — unit-testable on a plain JVM
 * (the harness round-trips real sample projects from the repo).
 * The activity side (picker, progress dialog, running the CLI's
 * {@code migrate} for Rush/Fast/AI2/template) lives in
 * {@link MainActivity}.
 *
 * <h2>Formats supported — exactly these, nothing else</h2>
 * <ul>
 *   <li><b>Aixfy project</b> — a ZIP of an aixfy project
 *       ({@code aixfy.yml} + sources under {@code src/}): the
 *       round-trip of the editor's Export ZIP, or a project zipped
 *       on a PC. Copied in as-is (minus {@code .git}, {@code .AIXFY},
 *       {@code out}, {@code build}, {@code .gradle}).</li>
 *   <li><b>Plain source tree</b> — a ZIP of {@code .java} / {@code .kt} /
 *       {@code .xtend} files with no {@code aixfy.yml}: one file must
 *       declare an extension component ({@code @DesignerComponent} /
 *       {@code @Component}). The importer scaffolds a minimal aixfy
 *       project around it — sources placed under {@code src/} by
 *       their own {@code package} declaration, plus a generated
 *       {@code aixfy.yml}, {@code src/AndroidManifest.xml},
 *       {@code src/proguard-rules.pro}, {@code README.md},
 *       {@code .gitignore} and {@code deps/.placeholder} — the same
 *       files (same contents, minus the comments) {@code aixfy create}
 *       writes. {@code assets/}, {@code res/} and {@code deps/*.jar|*.aar}
 *       are carried over when present.</li>
 *   <li><b>Rush / Fast / AI2 / template</b> — detected here
 *       ({@code rush.yml}, {@code fast.yml}, or {@code build.xml} +
 *       an {@code .aix}), converted by the CLI itself
 *       ({@code aixfy migrate rush|fast|ai2|template}) from
 *       MainActivity. No migration logic is re-implemented in Java:
 *       the CLI is the only thing that knows those formats.</li>
 * </ul>
 * Anything else is rejected with a plain message, never a crash.
 * A ZIP whose entries all sit under one top-level folder is
 * unwrapped first (the usual "zipped a folder" shape).
 *
 * <h2>Safety</h2>
 * Zip-slip is rejected (every entry's canonical path must stay
 * inside the destination), entries are capped (5,000 entries,
 * 50 MB per file, 200 MB total) so a zip bomb cannot fill the
 * phone, and {@code __MACOSX/} junk is skipped. Import failures
 * leave no half-written project behind (the caller deletes the
 * destination on error).
 */
public final class ProjectImport {

    private ProjectImport() {}

    public enum Format {
        AIXFY, RUSH, FAST, TEMPLATE, AI2, SOURCE_TREE, UNKNOWN
    }

    /** What {@link #detect(File)} found, plus a human reason when unknown. */
    public static final class Detection {
        public final Format format;
        /** Non-null only for UNKNOWN: why this ZIP is not a project. */
        public final String reason;

        Detection(Format format, String reason) {
            this.format = format;
            this.reason = reason;
        }
    }

    /** Config file names the CLI accepts, in its own priority order. */
    static final String[] CONFIG_NAMES =
            {"aixfy.yml", "aixfy.yaml", "AIXFY.yml", "AIXFY.yaml"};

    /** The project's config file under {@code root}, or null. */
    static File configFile(File root) {
        for (String name : CONFIG_NAMES) {
            File f = new File(root, name);
            if (f.isFile()) {
                return f;
            }
        }
        return null;
    }

    /**
     * Drops .nomedia into the project root (and out/ + .AIXFY/
     * when they exist) so Android's media scanner keeps project
     * images and generated block PNGs out of the gallery. The
     * project lives in shared storage; without this every block
     * image shows up there. Files are untouched — a file manager
     * still sees them. Best-effort, never fails an import or the
     * home scan; the CLI does the same on create and every build.
     */
    static void ensureNoMedia(File project) {
        if (project == null || !project.isDirectory()) {
            return;
        }
        writeNoMedia(project);
        writeNoMedia(new File(project, "out"));
        writeNoMedia(new File(project, ".AIXFY"));
    }

    private static void writeNoMedia(File dir) {
        try {
            if (dir.isDirectory()) {
                File marker = new File(dir, ".nomedia");
                if (!marker.exists()) {
                    new FileOutputStream(marker).close();
                }
            }
        } catch (IOException | RuntimeException ignored) {
            // Gallery hiding must never break anything else.
        }
    }

    private static final int MAX_ENTRIES = 5000;
    private static final long MAX_TOTAL_BYTES = 200L * 1024 * 1024;
    private static final long MAX_FILE_BYTES = 50L * 1024 * 1024;
    private static final int COPY_BUFFER = 8192;

    /** Top-level dirs never carried into an imported aixfy project. */
    private static final Set<String> SKIP_TOP_DIRS = new HashSet<>(Arrays.asList(
            ".git", ".AIXFY", "out", "build", ".gradle"));

    /** Dirs never walked when hunting for sources. */
    private static final Set<String> SKIP_SOURCE_DIRS = new HashSet<>(Arrays.asList(
            ".git", ".AIXFY", "out", "build", ".idea", ".vscode", ".gradle", "deps"));


    // ------------------------------------------------------------------
    // Unzip + unwrap
    // ------------------------------------------------------------------

    /**
     * Extracts {@code zipFile} into {@code destDir} (created when
     * missing). Zip-slip entries, oversized entries and zip bombs are
     * rejected with an IOException; nothing is written past the cap.
     */
    public static void unzip(File zipFile, File destDir) throws IOException {
        if (!destDir.isDirectory() && !destDir.mkdirs()) {
            throw new IOException("Could not create " + destDir.getAbsolutePath());
        }
        String destCanon = destDir.getCanonicalPath() + File.separator;
        long totalBytes = 0;
        int entries = 0;
        try (ZipInputStream in = new ZipInputStream(
                new BufferedInputStream(new FileInputStream(zipFile)))) {
            ZipEntry entry;
            while ((entry = in.getNextEntry()) != null) {
                if (++entries > MAX_ENTRIES) {
                    throw new IOException("ZIP has too many entries (over " + MAX_ENTRIES + ")");
                }
                String name = entry.getName();
                if (name.startsWith("__MACOSX/") || name.endsWith("/.DS_Store")) {
                    continue;
                }
                File out = new File(destDir, name);
                String outCanon = out.getCanonicalPath();
                if (!outCanon.startsWith(destCanon)) {
                    throw new IOException("Unsafe entry in ZIP: " + name);
                }
                if (entry.isDirectory()) {
                    if (!out.isDirectory() && !out.mkdirs()) {
                        throw new IOException("Could not create " + out.getAbsolutePath());
                    }
                    continue;
                }
                File parent = out.getParentFile();
                if (parent != null && !parent.isDirectory() && !parent.mkdirs()) {
                    throw new IOException("Could not create " + parent.getAbsolutePath());
                }
                long fileBytes = 0;
                try (OutputStream fileOut = new FileOutputStream(out)) {
                    byte[] buf = new byte[COPY_BUFFER];
                    int n;
                    while ((n = in.read(buf)) > 0) {
                        fileBytes += n;
                        totalBytes += n;
                        if (fileBytes > MAX_FILE_BYTES) {
                            throw new IOException("File too big in ZIP: " + name);
                        }
                        if (totalBytes > MAX_TOTAL_BYTES) {
                            throw new IOException("ZIP is too big (over 200 MB)");
                        }
                        fileOut.write(buf, 0, n);
                    }
                }
            }
        }
    }

    /**
     * Unwraps the usual "zipped a folder" shape: when {@code dir}
     * holds exactly one directory and nothing else, returns it
     * (up to 3 levels). Otherwise returns {@code dir} unchanged.
     */
    public static File unwrapSingleTopDir(File dir) {
        File current = dir;
        for (int i = 0; i < 3; i++) {
            File[] children = current.listFiles();
            if (children == null || children.length != 1 || !children[0].isDirectory()) {
                return current;
            }
            current = children[0];
        }
        return current;
    }

    // ------------------------------------------------------------------
    // Detection
    // ------------------------------------------------------------------

    /** Detects what kind of project {@code root} (already unwrapped) holds. */
    public static Detection detect(File root) {
        if (root == null || !root.isDirectory()) {
            return new Detection(Format.UNKNOWN, "Nothing to import.");
        }
        if (configFile(root) != null) {
            return new Detection(Format.AIXFY, null);
        }
        if (new File(root, "rush.yml").isFile()) {
            return new Detection(Format.RUSH, null);
        }
        if (new File(root, "fast.yml").isFile()) {
            return new Detection(Format.FAST, null);
        }
        String[] pair = findTemplatePair(root);
        if (pair != null) {
            // Same split as the CLI's pickMigrateTarget: a legacy
            // template has lib/appinventor but no components/build.xml
            // and no src/META-INF/services; anything else is an AI2 tree.
            boolean hasLib = new File(root, "lib/appinventor").exists();
            boolean hasCompBuild = new File(root, "components/build.xml").exists();
            boolean hasMetaInf = new File(root, "src/META-INF/services").exists();
            Format format = (hasLib && !hasCompBuild && !hasMetaInf)
                    ? Format.TEMPLATE : Format.AI2;
            return new Detection(format, null);
        }
        if (!collectSources(root).isEmpty()) {
            return new Detection(Format.SOURCE_TREE, null);
        }
        return new Detection(Format.UNKNOWN,
                "This ZIP doesn't look like an extension project — no aixfy.yml, "
                + "rush.yml, fast.yml, build.xml or source files found. "
                + "Found: " + topLevelNames(root));
    }

    /**
     * The {build.xml path, .aix path} pair for template/AI2
     * migration, or null when the root has no build.xml + .aix.
     */
    static String[] findTemplatePair(File root) {
        File buildXml = new File(root, "build.xml");
        if (!buildXml.isFile()) {
            return null;
        }
        File[] children = root.listFiles();
        if (children == null) {
            return null;
        }
        Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
        for (File child : children) {
            if (child.isFile() && child.getName().toLowerCase(Locale.ROOT).endsWith(".aix")) {
                return new String[]{buildXml.getAbsolutePath(), child.getAbsolutePath()};
            }
        }
        return null;
    }

    private static String topLevelNames(File root) {
        File[] children = root.listFiles();
        if (children == null || children.length == 0) {
            return "(empty)";
        }
        Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < Math.min(children.length, 8); i++) {
            if (i > 0) {
                out.append(", ");
            }
            out.append(children[i].getName());
        }
        if (children.length > 8) {
            out.append(", …");
        }
        return out.toString();
    }

    // ------------------------------------------------------------------
    // Aixfy project import
    // ------------------------------------------------------------------

    /**
     * Copies an aixfy project tree into {@code destDir} (must not
     * exist yet). Returns null on success, else a human error.
     */
    public static String importAixfy(File srcRoot, File destDir) {
        if (configFile(srcRoot) == null) {
            return "No aixfy.yml in this ZIP.";
        }
        List<File> sources = new ArrayList<>();
        File src = new File(srcRoot, "src");
        if (src.isDirectory()) {
            walkSources(src, sources);
        }
        if (sources.isEmpty()) {
            return "aixfy.yml found, but no source files under src/ — not a complete project.";
        }
        if (!destDir.mkdirs() && !destDir.isDirectory()) {
            return "Could not create the project folder.";
        }
        try {
            copyTreeSkipping(srcRoot, destDir, SKIP_TOP_DIRS);
        } catch (IOException e) {
            return "Could not copy the project: " + e.getMessage();
        }
        ensureNoMedia(destDir);
        return null;
    }

    // ------------------------------------------------------------------
    // Plain source-tree import
    // ------------------------------------------------------------------

    /**
     * Scaffolds a minimal aixfy project around a plain source tree.
     * Returns null on success, else a human error. {@code projectName}
     * must already be a valid project name (see
     * {@link MainActivity#isValidProjectName}).
     */
    public static String importSourceTree(File srcRoot, File destDir, String projectName) {
        List<File> sources = collectSources(srcRoot);
        if (sources.isEmpty()) {
            return "No .java, .kt or .xtend source files in this ZIP.";
        }
        List<File> components = new ArrayList<>();
        for (File source : sources) {
            String text = ProjectMeta.readHead(source);
            if (text != null && (text.contains("@DesignerComponent")
                    || text.contains("@Component"))) {
                components.add(source);
            }
        }
        if (components.isEmpty()) {
            return "No extension component found — no source file declares "
                    + "@DesignerComponent or @Component.";
        }
        File main = components.get(0);
        String ext = ProjectMeta.extensionOf(main);
        String language = ProjectMeta.displayName(ext);
        String pkg = ProjectMeta.packageOf(main);
        if (pkg.isEmpty()) {
            pkg = "com.example." + projectName.toLowerCase(Locale.ROOT);
        }

        if (!destDir.mkdirs() && !destDir.isDirectory()) {
            return "Could not create the project folder.";
        }
        try {
            // Sources, each placed under src/ by its own package.
            Set<String> targets = new HashSet<>();
            for (File source : sources) {
                String sourcePkg = ProjectMeta.packageOf(source);
                File targetDir = sourcePkg.isEmpty()
                        ? new File(destDir, "src")
                        : new File(new File(destDir, "src"),
                                sourcePkg.replace('.', File.separatorChar));
                File target = new File(targetDir, source.getName());
                String key = target.getAbsolutePath();
                if (!targets.add(key)) {
                    return "Two source files would land at the same place: "
                            + source.getName() + ".";
                }
                copyFile(source, target);
            }
            // Carried over FIRST, before the yml is written:
            // scaffoldYml lists the carried assets, so they must
            // already be in destDir when it looks.
            copyDirIfPresent(new File(srcRoot, "assets"), new File(destDir, "assets"));
            copyDirIfPresent(new File(srcRoot, "res"), new File(destDir, "res"));
            copyDepsIfPresent(new File(srcRoot, "deps"), new File(destDir, "deps"));
            // A lone icon.png at the zip root belongs in assets/.
            File rootIcon = new File(srcRoot, "icon.png");
            if (rootIcon.isFile() && !new File(destDir, "assets/icon.png").isFile()) {
                copyFile(rootIcon, new File(new File(destDir, "assets"), "icon.png"));
            }
            boolean hasXtend = false;
            for (File source : sources) {
                if ("xtend".equals(ProjectMeta.extensionOf(source))) {
                    hasXtend = true;
                    break;
                }
            }
            // Scaffold files — same contents aixfy create writes
            // (minus the comment block), so the project builds as usual.
            writeText(new File(new File(destDir, "src"), "AndroidManifest.xml"),
                    androidManifestXml(pkg));
            writeText(new File(new File(destDir, "src"), "proguard-rules.pro"),
                    proguardRules(pkg));
            writeText(new File(destDir, "aixfy.yml"),
                    scaffoldYml(language, destDir, hasXtend));
            writeText(new File(destDir, "README.md"),
                    "# " + projectName + "\n\nImported into Aixfy from a source-tree ZIP.\n");
            writeText(new File(destDir, ".gitignore"), "/out\n/.AIXFY\n/.nomedia\n");
            writeText(new File(new File(destDir, "deps"), ".placeholder"),
                    "This directory stores your extension's local dependencies.");
        } catch (IOException e) {
            return "Could not write the project: " + e.getMessage();
        }
        ensureNoMedia(destDir);
        return null;
    }

    /** Minimal aixfy.yml for a scaffolded project (create's effective values). */
    static String scaffoldYml(String language, File destDir, boolean hasXtend) {
        boolean kotlin = "Kotlin".equals(language);
        StringBuilder yml = new StringBuilder();
        yml.append("# aixfy.yml — imported into Aixfy from a source-tree ZIP.\n");
        yml.append("# Created by Migrate; edit freely — every key is optional.\n\n");
        yml.append("author: 'Migrated'\n\n");
        yml.append("version: '1.0'\n\n");
        yml.append("min_sdk: 7\n\n");
        yml.append("R8: false\n\n");
        yml.append("proguard: false\n\n");
        if (kotlin) {
            yml.append("desugar_dex: true\n\n");
        } else {
            yml.append("# desugar_dex: true\n\n");
        }
        yml.append("deannonate: false\n\n");
        yml.append("filter_mit_classes: false\n\n");
        yml.append("gen_docs: true\n\n");
        yml.append("auto_version: false\n\n");
        yml.append("versioned_aix: true\n\n");
        if (hasXtend) {
            // Without this the build refuses .xtend sources.
            yml.append("xtend: true\n\n");
        }
        if (kotlin) {
            yml.append("dependencies:\n");
            yml.append("  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'\n\n");
            yml.append("kotlin_version: '2.4.21'\n\n");
        }
        // Extension assets carried over from the zip (other than the
        // logo, which the component names via iconName) must be listed
        // or the build will not ship them.
        List<String> assets = carriedAssetNames(destDir);
        if (!assets.isEmpty()) {
            yml.append("assets:\n");
            for (String name : assets) {
                yml.append("  - '").append(name.replace("'", "''")).append("'\n");
            }
            yml.append("\n");
        }
        return yml.toString();
    }

    /** Asset file names (relative to assets/) now in the new project, minus icon.png. */
    private static List<String> carriedAssetNames(File destDir) {
        List<String> out = new ArrayList<>();
        File assets = new File(destDir, "assets");
        File[] children = assets.listFiles();
        if (children == null) {
            return out;
        }
        Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
        for (File child : children) {
            if (child.isFile() && !"icon.png".equals(child.getName())) {
                out.add(child.getName());
            }
        }
        return out;
    }

    /** Same manifest template {@code aixfy create} writes. */
    static String androidManifestXml(String org) {
        return "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n"
                + "<manifest xmlns:android=\"http://schemas.android.com/apk/res/android\" package=\"" + org + "\">\n"
                + "\n"
                + "    <application>\n"
                + "        <!-- You can use any manifest tag that goes inside the <application> tag -->\n"
                + "        <!-- <service android:name=\"com.example.MyService\"> ... </service> -->\n"
                + "    </application>\n"
                + "\n"
                + "    <!-- Other than <application> level tags, you can use <uses-permission> & <queries> tags -->\n"
                + "    <!-- <uses-permission android:name=\"android.permission.SEND_SMS\"/> -->\n"
                + "    <!-- <queries> ... </queries> -->\n"
                + "\n"
                + "</manifest>\n";
    }

    /** Same ProGuard rules {@code aixfy create} writes. */
    static String proguardRules(String org) {
        return "# Prevents extension classes (annotated with @DesignerComponent or its short alias @Component) from being removed, renamed or repackged.\n"
                + "-keep @com.google.appinventor.components.annotations.DesignerComponent public class * {\n"
                + "  public *;\n"
                + "}\n"
                + "-keep @com.google.appinventor.components.annotations.Component public class * {\n"
                + "  public *;\n"
                + "}\n"
                + "\n"
                + "# Prevents helper classes from being removed, renamed or repackaged\n"
                + "-keepnames class * implements com.google.appinventor.components.common.OptionList {\n"
                + "  *;\n"
                + "}\n"
                + "\n"
                + "# ProGuard sometimes (randomly) renames references to the following classes in \n"
                + "# the extensions, this rule prevents that from happening. Keep this rule even\n"
                + "# if you don't use these classes in your extension.\n"
                + "-keeppackagenames gnu.kawa**, gnu.expr**\n"
                + "\n"
                + "# Repackages all the optimized classes into `" + org + ".repacked package in resulting\n"
                + "# AIX. Repackaging is necessary to avoid clashes with the other extensions that\n"
                + "# might be using same libraries as you.\n"
                + "-repackageclasses " + org + ".repacked\n";
    }

    // ------------------------------------------------------------------
    // Naming / moving
    // ------------------------------------------------------------------

    /**
     * Suggested project folder name for an import: the component class
     * name for a source tree, else the folder name the ZIP unwrapped
     * to — sanitised to a valid project name, "ImportedProject" when
     * nothing usable is left.
     */
    public static String suggestName(File root, Format format) {
        String base = null;
        if (format == Format.SOURCE_TREE) {
            List<File> components = new ArrayList<>();
            for (File source : collectSources(root)) {
                String text = ProjectMeta.readHead(source);
                if (text != null && (text.contains("@DesignerComponent")
                        || text.contains("@Component"))) {
                    components.add(source);
                }
            }
            if (!components.isEmpty()) {
                String name = components.get(0).getName();
                int dot = name.lastIndexOf('.');
                base = dot > 0 ? name.substring(0, dot) : name;
            }
        }
        if (base == null || base.isEmpty()) {
            base = root.getName();
        }
        return sanitizeProjectName(base);
    }

    /** Keeps letters/digits/underscore, starting with a letter; "ImportedProject" fallback. */
    static String sanitizeProjectName(String raw) {
        if (raw == null) {
            return "ImportedProject";
        }
        StringBuilder out = new StringBuilder();
        for (int i = 0; i < raw.length(); i++) {
            char c = raw.charAt(i);
            if ((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
                    || (c >= '0' && c <= '9') || c == '_') {
                out.append(c);
            } else if (c == '-' || c == ' ' || c == '.') {
                out.append('_');
            }
        }
        String name = out.toString();
        while (name.startsWith("_")) {
            name = name.substring(1);
        }
        if (name.isEmpty() || !Character.isLetter(name.charAt(0))) {
            return "ImportedProject";
        }
        return name;
    }

    /** A non-existing folder under {@code parent}: {@code base}, else base-2, base-3, … */
    public static File uniqueDir(File parent, String base) {
        File dir = new File(parent, base);
        int n = 2;
        while (dir.exists()) {
            dir = new File(parent, base + "-" + n);
            n++;
        }
        return dir;
    }

    /** Moves a directory: rename when possible, else copy + delete. */
    public static boolean moveDir(File src, File dest) {
        if (src.renameTo(dest)) {
            return true;
        }
        try {
            copyTreeSkipping(src, dest, new HashSet<String>());
            deleteTree(src);
            return true;
        } catch (IOException e) {
            return false;
        }
    }

    /**
     * Deletes a tree (best effort — failures are swallowed),
     * never following symlinks: a link inside the tree is
     * unlinked itself, its target is never emptied.
     */
    public static void deleteTree(File dir) {
        FileIo.deleteTreeNoFollow(dir);
    }

    // ------------------------------------------------------------------
    // File helpers
    // ------------------------------------------------------------------

    /** All .java/.kt/.xtend files under {@code root}, path order. */
    static List<File> collectSources(File root) {
        List<File> out = new ArrayList<>();
        walkSources(root, out);
        out.sort((a, b) -> a.getAbsolutePath().compareTo(b.getAbsolutePath()));
        return out;
    }

    private static void walkSources(File dir, List<File> out) {
        File[] children = dir.listFiles();
        if (children == null) {
            return;
        }
        Arrays.sort(children, (a, b) -> a.getName().compareTo(b.getName()));
        for (File child : children) {
            if (child.isDirectory()) {
                if (!SKIP_SOURCE_DIRS.contains(child.getName())) {
                    walkSources(child, out);
                }
            } else {
                String ext = ProjectMeta.extensionOf(child);
                if ("java".equals(ext) || "kt".equals(ext) || "xtend".equals(ext)) {
                    out.add(child);
                }
            }
        }
    }

    private static void copyTreeSkipping(File src, File dest, Set<String> skipTopNames)
            throws IOException {
        if (!dest.isDirectory() && !dest.mkdirs()) {
            throw new IOException("Could not create " + dest.getAbsolutePath());
        }
        File[] children = src.listFiles();
        if (children == null) {
            return;
        }
        for (File child : children) {
            if (src.equals(child.getParentFile()) && skipTopNames.contains(child.getName())) {
                continue;
            }
            File target = new File(dest, child.getName());
            if (child.isDirectory()) {
                copyTreeSkipping(child, target, new HashSet<String>());
            } else {
                copyFile(child, target);
            }
        }
    }

    private static void copyDirIfPresent(File src, File dest) throws IOException {
        if (src.isDirectory()) {
            copyTreeSkipping(src, dest, new HashSet<String>());
        }
    }

    /** Copies deps/*.jar and *.aar only — nothing else from a deps/ dir. */
    private static void copyDepsIfPresent(File src, File dest) throws IOException {
        if (!src.isDirectory()) {
            return;
        }
        File[] children = src.listFiles();
        if (children == null) {
            return;
        }
        for (File child : children) {
            if (child.isFile()) {
                String lower = child.getName().toLowerCase(Locale.ROOT);
                if (lower.endsWith(".jar") || lower.endsWith(".aar")) {
                    copyFile(child, new File(dest, child.getName()));
                }
            }
        }
    }

    static void copyFile(File src, File dest) throws IOException {
        File parent = dest.getParentFile();
        if (parent != null && !parent.isDirectory() && !parent.mkdirs()) {
            throw new IOException("Could not create " + parent.getAbsolutePath());
        }
        try (InputStream in = new FileInputStream(src);
             OutputStream out = new FileOutputStream(dest)) {
            byte[] buf = new byte[COPY_BUFFER];
            int n;
            while ((n = in.read(buf)) > 0) {
                out.write(buf, 0, n);
            }
        }
    }

    private static void writeText(File dest, String text) throws IOException {
        File parent = dest.getParentFile();
        if (parent != null && !parent.isDirectory() && !parent.mkdirs()) {
            throw new IOException("Could not create " + parent.getAbsolutePath());
        }
        try (OutputStream out = new FileOutputStream(dest)) {
            out.write(text.getBytes("UTF-8"));
        }
    }
}
