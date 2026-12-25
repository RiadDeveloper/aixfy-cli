package com.riaddeveloper.aixfy;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

/**
 * Curated catalogue of every {@code aixfy} command for the in-app
 * Commands page. Pure Java, no Android classes — unit-testable on a
 * plain JVM.
 *
 * <p>Source of truth: the CLI itself — descriptions are the Short
 * texts from {@code aixfy --help} / {@code aixfy &lt;cmd&gt; --help}
 * (verified 2026-12-13 against the repo binary and
 * {@code pkg/commands/runner.go}'s AddCommand list). Flags are the
 * most useful ones per command, examples are real invocations.
 * Nothing here is invented: {@code package-apk} is deliberately
 * absent — it is a hidden internal command, not a user command.</p>
 *
 * <p>Every command listed here runs inside the app —
 * {@code upgrade} through the Android installer,
 * {@code uninstall} through the Android uninstall screen.</p>
 */
public final class CommandCatalog {

    private CommandCatalog() {}

    /** One row on the Commands page. */
    public static final class Entry {
        public final String name;
        public final String group;
        public final String description;
        /** Most useful flags, short form ("" when the command has none). */
        public final String flags;
        /** A real example invocation (without the leading "aixfy"). */
        public final String example;
        public final boolean disabledInApp;
        public final String disabledReason;

        public Entry(String name, String group, String description,
                     String flags, String example) {
            this(name, group, description, flags, example, false, null);
        }

        public Entry(String name, String group, String description,
                     String flags, String example,
                     boolean disabledInApp, String disabledReason) {
            this.name = name;
            this.group = group;
            this.description = description;
            this.flags = flags;
            this.example = example;
            this.disabledInApp = disabledInApp;
            this.disabledReason = disabledReason;
        }

        /** The example as typed in the terminal, e.g. "aixfy build --r8". */
        public String exampleCommand() {
            return "aixfy " + example;
        }
    }

    public static final String GROUP_PROJECT = "Project";
    public static final String GROUP_BUILD = "Build & verify";
    public static final String GROUP_TOOLING = "Project tooling";
    public static final String GROUP_SYSTEM = "System";

    private static final List<Entry> ALL = buildAll();

    private static List<Entry> buildAll() {
        List<Entry> out = new ArrayList<>();
        out.add(new Entry("create", GROUP_PROJECT,
                "Scaffolds a new extension project in the current working directory.",
                "--package, --author, --language, --ide, --case-sensitive, --all",
                "create MyExtension --package com.example.myextension --author YourName"));
        out.add(new Entry("add", GROUP_PROJECT,
                "Adds a new component to this project, in the same package and language as the existing one.",
                "",
                "add MyComponent"));
        out.add(new Entry("build", GROUP_BUILD,
                "Builds the extension project in current working directory.",
                "--r8, --proguard, --optimize, --blocks, --force, --maven / --gradle, --minSdk, --kt, --no-daemon, --debug, --yml",
                "build --r8"));
        out.add(new Entry("check", GROUP_BUILD,
                "Validates a built .aix the way the Designer would — descriptor, build info, classes, size — before you upload it.",
                "",
                "check"));
        out.add(new Entry("apk", GROUP_BUILD,
                "Builds a signed test APK for the extension, so you can install it on a phone without opening the Designer.",
                "--build, --output",
                "apk --build"));
        out.add(new Entry("test", GROUP_BUILD,
                "Runs the project's JUnit tests on a plain JVM — no phone needed.",
                "--filter, --list, --init, --no-build",
                "test"));
        out.add(new Entry("size", GROUP_BUILD,
                "Shows where a built .aix spends its bytes — groups and biggest classes against the 4 MB Designer limit.",
                "",
                "size"));
        out.add(new Entry("retrace", GROUP_BUILD,
                "Maps an obfuscated stack trace back to the original class and method names, using the mapping a shrunk build saved next to the .aix.",
                "--mapping",
                "retrace crash.txt"));
        out.add(new Entry("diff", GROUP_BUILD,
                "Compares two built .aix files — components, blocks, classes, sizes — and prints a readable summary.",
                "",
                "diff old.aix new.aix"));
        out.add(new Entry("classes", GROUP_BUILD,
                "Lists the classes inside a jar, AAR or built .aix — the exact names a manifest may declare.",
                "",
                "classes out/com.example.myext.aix"));
        out.add(new Entry("clean", GROUP_BUILD,
                "Deletes old build files and caches.",
                "--all",
                "clean --all"));
        out.add(new Entry("sync", GROUP_TOOLING,
                "Syncs dev and project dependencies. Subcommand: sync build (sync, then build).",
                "--force, --maven / --gradle, --project-deps, --dev-deps, --self, --manifest, --no-sources, --del-remote, --del-local, --yml (subcommand sync build takes the build flags too)",
                "sync --force"));
        out.add(new Entry("deps", GROUP_TOOLING,
                "Work with project dependencies. Subcommands: tree, outdated, clean.",
                "tree --yml; outdated --update, --yml; clean --dry-run, --yml",
                "deps tree"));
        out.add(new Entry("ide", GROUP_TOOLING,
                "Regenerate the IntelliJ, Eclipse and VS Code editor files for this project.",
                "--ide, --yml",
                "ide"));
        out.add(new Entry("ci", GROUP_TOOLING,
                "Generates a GitHub Actions workflow (.github/workflows/build.yml) that builds this extension in CI.",
                "--dry-run, --force",
                "ci"));
        out.add(new Entry("doctor", GROUP_TOOLING,
                "Checks your setup (JDK, jars, config, network) and reports problems with fixes.",
                "",
                "doctor"));
        out.add(new Entry("jetify", GROUP_TOOLING,
                "Migrates support libraries in dependencies to AndroidX.",
                "--maven / --gradle",
                "jetify"));
        out.add(new Entry("migrate", GROUP_TOOLING,
                "Migrates a legacy extension project to the AIXFY layout. Subcommands: rush, fast, ai2, template.",
                "--in-place, --min-sdk",
                "migrate rush"));
        out.add(new Entry("copy", GROUP_TOOLING,
                "Copies a component's blocks to the clipboard as Blockly XML, ready to paste into the Blocks editor.",
                "--component, --type, --print",
                "copy --print"));
        out.add(new Entry("git", GROUP_TOOLING,
                "Source control: clone, status, commit, push, pull, branches (built in, no git binary needed). Subcommands: status, add, unstage, discard, commit, push, pull, clone, branch, checkout, diff, log, init, remote, publish.",
                "commit -m, publish --name, publish --private",
                "git status"));
        out.add(new Entry("daemon", GROUP_SYSTEM,
                "Turn the warm build daemons on or off for every build on this machine. Subcommands: enable, disable, status.",
                "enable / disable / status (no flags)",
                "daemon status"));
        out.add(new Entry("kotlin-daemon", GROUP_SYSTEM,
                "Manage the warm Kotlin compiler daemon. Subcommands: start, stop, status.",
                "start / stop / status (no flags)",
                "kotlin-daemon status"));
        out.add(new Entry("xtend-daemon", GROUP_SYSTEM,
                "Manage the warm Xtend compiler daemon. Subcommands: start, stop, status.",
                "start / stop / status (no flags)",
                "xtend-daemon status"));
        out.add(new Entry("javac-daemon", GROUP_SYSTEM,
                "Manage the warm javac compiler daemon. Subcommands: start, stop, status.",
                "start / stop / status (no flags)",
                "javac-daemon status"));
        out.add(new Entry("d8-daemon", GROUP_SYSTEM,
                "Manage the warm D8 dexer daemon. Subcommands: start, stop, status.",
                "start / stop / status (no flags)",
                "d8-daemon status"));
        out.add(new Entry("r8-daemon", GROUP_SYSTEM,
                "Manage the warm R8 shrinker daemon. Subcommands: start, stop, status.",
                "start / stop / status (no flags)",
                "r8-daemon status"));
        out.add(new Entry("upgrade", GROUP_SYSTEM,
                "Upgrade AIXFY to the latest available version, or to a specific version with --to.",
                "--to, --force, --access-token",
                "upgrade"));
        out.add(new Entry("uninstall", GROUP_SYSTEM,
                "Remove the entire Aixfy installation.",
                "--force, --dry-run",
                "uninstall"));
        out.add(new Entry("version", GROUP_SYSTEM,
                "Prints the current version name.",
                "",
                "version"));
        out.add(new Entry("completion", GROUP_SYSTEM,
                "Generate the autocompletion script for the specified shell (bash, zsh, fish, powershell).",
                "",
                "completion bash"));
        out.add(new Entry("help", GROUP_SYSTEM,
                "Help about any command.",
                "",
                "help build"));
        return Collections.unmodifiableList(out);
    }

    /** How many commands the catalogue lists (the page count). */
    public static int count() {
        return ALL.size();
    }

    /** All entries in CLI help order, disabled ones last. */
    public static List<Entry> all() {
        return ALL;
    }

    /** Entry by command name, or null. */
    public static Entry byName(String name) {
        if (name == null) {
            return null;
        }
        for (Entry e : ALL) {
            if (e.name.equals(name)) {
                return e;
            }
        }
        return null;
    }

    /** Names of the enabled commands, in order. */
    public static List<String> enabledNames() {
        List<String> out = new ArrayList<>();
        for (Entry e : ALL) {
            if (!e.disabledInApp) {
                out.add(e.name);
            }
        }
        return out;
    }
}
