<p align="center">
  <img src="assets/aixfy-logo-4k.png" alt="Aixfy logo" width="320">
</p>

# Aixfy

Aixfy is a fast, feature-rich CLI for building MIT App Inventor extensions, written in Go. It replaces Ant for extension development: create a project, write your component in Java, Kotlin, or Xtend, and `aixfy build` hands you a `.aix` ready to import into the App Inventor Designer.

## Install

Per-user, no sudo or admin. Pick your OS:

**Linux / macOS**

```sh
curl -fsSL https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.sh | bash
```

**Windows** (PowerShell)

```powershell
irm https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.ps1 | iex
```

The installer puts the binary and its tool files in `~/.aixfy` (or `%USERPROFILE%\.aixfy`), adds that folder to your PATH, and verifies itself from a fresh shell. It never installs a JDK — Aixfy needs your own JDK 17+ to build (`javac` comes from `JAVA_HOME`/PATH). Full details, options and updating: [docs/INSTALL.md](docs/INSTALL.md).

**Termux (Android, arm64)** — Aixfy ships an `AIXFY-arm64-android.zip` release asset (`GOOS=android GOARCH=arm64`) for phones:

```sh
pkg install openjdk-17
# download AIXFY-arm64-android.zip from the releases page, unzip it,
# and put the `aixfy` binary on your PATH
aixfy doctor   # tells you if the JDK is missing, in Termux terms
```

In the Aixfy Android app, `aixfy upgrade` downloads the new app APK and opens the Android installer; in plain Termux it refuses — install the new release by hand there.

Honest limit: **Termux was never live-tested** — the binary is cross-compiled from Linux and only verified to build and (for the Linux target) run; if it misbehaves on your phone, report the exact error. No Termux-specific feature limits are claimed: the same build runs, with the same JDK 17+ requirement.

Building from source instead: clone the repo, run `git lfs pull` (the Gradle launcher jar, ~140 MB, is stored with Git LFS), then generate the key file and build. Building the CLI itself needs Go 1.26.12.

A fresh clone cannot `go build` straight away: `pkg/jarsecurity/keys.go` is generated, never committed, and a build without it fails at compile time by design. Generate it first with `go generate ./pkg/jarsecurity` — that needs the signing-key directory, which lives outside the repo (see [docs/jar-security.md](docs/jar-security.md), "Keys"). Without those keys there is no way to build a working binary from source; the release binaries and CI (which generates the file from repository secrets) are the only working paths.

## Quick start

```sh
aixfy create MyExt -p com.example -l Java
cd MyExt
aixfy build
```

Import the `.aix` from `out/` into the App Inventor Designer (Palette → Extension → Import extension).

## Commands

| Command | Description |
| :--- | :--- |
| **`aixfy build`** | Compiles the extension project in the current directory. A plain `aixfy build` is minimal: it writes only the `.aix` into `out/` — no documentation, no block images. Add `--docs` when you want them (`aixfy build --docs` writes `out/documentation.md` plus the block images), or `-b` for the block images alone (`aixfy build -b`). Set `gen_docs: true` in `aixfy.yml` to generate them on every build, and `--docs=false` to skip them for one build.<br><br>To make the `.aix` smaller: `-s` shrinks and obfuscates with R8, `-r` does the same with ProGuard (the two cannot be combined), and `-o` squeezes hardest — best zip compression, plus dropping entries nothing reads at runtime (Kotlin metadata files when kotlin-reflect is absent, `module-info`). They combine freely: `aixfy build -s -o --docs` is a normal release build. A shrunk build also saves its mapping file next to the `.aix`, for `aixfy retrace`. Kotlin and Xtend projects always shrink with R8, because their runtimes are too large to ship unshrunk — pass `-r` to use ProGuard instead.<br><br>Add `--versioned-aix` to name the output `<package>-v<version>.aix` instead of `<package>.aix` (`--versioned-aix=false` overrides `versioned_aix: true` for one build).<br><br>Pass `--alphabetical` (`-a`) to order blocks A–Z within each kind (methods, events, properties) instead of source-code order — in the docs, the block images and the Designer flyout.<br><br>Every build runs the version-bump guard: it diffs the new build's blocks against the previous `.aix` and warns loudly when blocks changed without a `@DesignerComponent` version bump (see [Version-bump guard](#version-bump-guard)). Pass `--against <file.aix>` to compare against a specific previous `.aix` instead of the last built one.<br><br>Every build also warns once about blocks with no description (see [Empty-description warnings](#empty-description-warnings)).<br><br>Every build also audits permissions: it compares the Android API calls in the extension's own source against the declared permissions and warns about missing ones (a runtime `SecurityException` waiting to happen) and declared-but-unused ones (see [Permission audit](#permission-audit)).<br><br>Pass `--yml <file>` (e.g. `--yml alt.yml`) to load the build config from a different file instead of `aixfy.yml` — a missing file fails the build with the path named.<br><br>Also: `--debug` (`-d`) keeps the intermediate files (sources.jar, desugar output) and compiles Java with debug info; `--kt` treats the project as Kotlin (bundles the Kotlin standard library, keeps its metadata, shrinks with R8); `--minSdk <n>` overrides the minimum API level (1–37), descriptor included; `--gradle` / `--maven` picks the resolver — the default is Gradle, Maven is the built-in engine; `--no-daemon` runs every tool in a fresh JVM instead of the warm daemons. The old `--dx` / `-x` spellings still work as deprecated aliases of `-s`, and `-m` is accepted as a no-op (manifest classes are always kept).<br><br>Rebuilds are incremental: if nothing changed since the last build, it finishes in about a second with the Maven resolver (a few seconds with the default Gradle resolver); pass `--force` to rebuild anyway. |
| **`aixfy test`** | Runs the extension's unit tests from `test/` with JUnit 5 (JUnit 4 tests work too). Run `aixfy test --init` once to scaffold a test file for each component, then write plain JUnit tests against your component — no phone or emulator needed. `--filter` runs the tests whose class name contains the given text (it can match more than one class), `--list` lists the tests without running them.<br><br>`--no-build` skips compiling the extension and uses the classes from the last build; a positional filter argument works like `--filter`. `--robolectric` is not in this version yet and fails loudly — tests that touch `android.*` cannot run on a plain JVM.<br><br>`--yml <file>` loads the config from a different file instead of `aixfy.yml`. |
| **`aixfy check [file.aix]`** | Validates a built `.aix` the way the Designer would — descriptor, build info, classes, libraries, assets, size — before you upload it. With no argument it checks the `.aix` in `out/`. A real defect fails loudly naming the exact problem; an oversize `.aix` warns loudly but still passes, same as the build. |
| **`aixfy apk [file.aix]`** | Builds a signed test APK for the extension, so you can install it on a phone and see the component actually load without opening the Designer. With no argument it packages the `.aix` in `out/` (building the extension first if there is none); `--build` rebuilds even when one is there, `-o` picks the output path. The APK is verified before it is reported — signature, zipalign, badging, and a dex read proving every component class is inside. |
| **`aixfy size [file.aix]`** | Shows where a built `.aix` spends its bytes — a per-group breakdown and the biggest classes in each jar, against the 4 MB Designer limit. Read-only; it never modifies the `.aix`. With no argument it sizes the `.aix` in `out/`; `--verbose` (`-v`) lists every entry, largest first. |
| **`aixfy retrace [trace-file]`** | Maps an obfuscated stack trace back to the original class and method names, using the mapping file a shrunk build saves next to the `.aix`. With no trace file the trace is read from stdin (piped); `--mapping` picks a mapping file when `out/` holds several. Stdout carries only the retraced trace, so it stays pipeable. |
| **`aixfy diff <old.aix> <new.aix>`** | Compares two built `.aix` files — components, blocks, classes, sizes — and prints a readable summary, grouped the way release notes are. Read-only; it never modifies either `.aix`. Identical files print "No differences" and exit 0. |
| **`aixfy classes <file> [filter]`** | Lists the classes inside a jar, AAR or built `.aix` — the exact class names a manifest may declare. Pass a filter word to list only the classes whose name contains it. Read-only; it never modifies the file. |
| **`aixfy create [name]`** | Scaffolds a brand new extension project in Java, Kotlin or Xtend (e.g., `aixfy create MyExt -p com.test -l Java` creates the package `com.test.myext` — the extension name is appended to the package you give). Language must be Java, Kotlin or Xtend; anything else is rejected.<br><br>On a terminal it asks for the project name (when not given), the package name (showing `com.example.<name>` as the default — type your own package to use it instead) and the author name (showing your git `user.name` as the default); an invalid answer explains why and asks again. Pass `-p`/`-a`/`-l` to skip a question. Scripts (no terminal) need `-p` only when the name cannot become a valid package, and `-a` only when no git `user.name` is configured (`-l` defaults to Java); otherwise both are derived, and a scripted create fails naming exactly the flag still missing. New projects have versioned output on by default.<br><br>Add `--ide intellij|eclipse|vscode|all` (default `all`) to pick which editor files get generated.<br><br>`--case-sensitive` keeps the typed case in the project and package names instead of normalising them (validity checks still apply).<br><br>`--all` writes the full `aixfy.yml` key set with defaults instead of the starter set — aixfy's own key set, since Fast's `-all` output is not public. |
| **`aixfy ide`** | Regenerates the IntelliJ, Eclipse, and VS Code editor files for the project in the current directory, from the dependencies as resolved by the last sync. Run it after `aixfy sync` — editing `aixfy.yml` alone does not change what the editor sees until the new resolution is synced (a build syncs when it needs to, so building refreshes them too).<br><br>If the yml changed since the last sync, `aixfy ide` warns and names the added/removed dependencies.<br><br>The IntelliJ and Eclipse files also wire in the category check: a wrong category in `@DesignerComponent` is flagged as you type in Eclipse and VS Code, and at IntelliJ's compile step, with the same error the build reports (see [Editor support](#editor-support)).<br><br>Same `--ide` flag as `create` to pick one editor.<br><br>`--yml <file>` loads the config from a different file instead of `aixfy.yml`. |
| **`aixfy ci`** | Generates a GitHub Actions workflow (`.github/workflows/build.yml`) that builds this extension on push to main, pull requests, or manual dispatch (ubuntu-latest, checkout → Temurin JDK → install aixfy → `aixfy sync` → `aixfy build` → upload `out/*.aix`) (+ an NDK + CMake install step for native projects).<br><br>The JDK version follows the project's `java_home` when set (floored at 17), else 17.<br><br>Opt-in only (never written by `create`); an existing workflow is not overwritten without `--force`; `--dry-run` prints it instead of writing.<br><br>Note: aixfy itself lives in a private repo, so the install step needs a token with read access to it — see the comment at the top of the generated file.<br><br>`--yml <file>` loads the config from a different file instead of `aixfy.yml`. |
| **`aixfy doctor`** | Checks the whole toolchain and tells you what is broken: JDK version, every bundled tool jar, the Gradle launcher, your `aixfy.yml`, Git LFS, network access to Maven Central / GitHub, and whether the working directory is writable. Exits non-zero only when something actually fails — warnings (like a missing Gradle jar, which falls back to Maven) do not fail the check.<br><br>`--yml <file>` loads the config from a different file instead of `aixfy.yml`. |
| **`aixfy clean`** | Clears the `.AIXFY/` build cache (including the remembered incremental-build state). `aixfy clean --all` (`-x`) also deletes `out/`. |
| **`aixfy uninstall`** | Removes the whole Aixfy installation — the install dir (tool tree and binary), the per-user data dir, the Gradle module cache (`~/.aixfy-gradle`), a leftover `<install dir>.tmp` stage dir from an interrupted install, and the install dir's PATH entry. Asks for confirmation (type `yes`) unless `--force` (`-f`) is given; `--dry-run` lists what would be removed without removing anything. Your extension projects are never touched. In the Aixfy Android app it opens the Android uninstall screen for the app — Android removes the app and its data, and projects on shared storage stay. |
| **`aixfy deps`** | Manages dependencies. Subcommands: <br> • `aixfy deps tree`: Prints the full dependency graph of your project. <br> • `aixfy deps outdated`: Lists the project's dependencies that have a newer stable version available. Add `-u` to update `aixfy.yml` to the newest versions and re-sync. <br> • `aixfy deps clean`: Prunes unreferenced files from the shared dependency store. <br><br>`--yml <file>` works on `deps tree`, `deps outdated` and `deps clean` too (with `--update`, that file is the one rewritten). |
| **`aixfy sync`** | Syncs dev and project dependencies. Top-level command (not `deps sync`): `aixfy sync --gradle` / `--maven` picks the resolver, `--dev-deps` / `--project-deps` sync one side only, `--force` re-syncs everything.<br><br>Pass `--yml <file>` (e.g. `--yml alt.yml`) to sync from a different config file instead of `aixfy.yml` — a missing file fails the sync with the path named.<br><br>Outside a project, sync fails naming the missing `aixfy.yml` unless `--self` is given (syncs only the tool's own jars, no project needed).<br><br>Cache flags: `--manifest` merges the manifests at sync time, `--del-remote` drops the project's remote deps from the resolver cache and stops, `--del-local` drops the parsed local AARs from the cache and stops, `--no-sources` skips downloading `-sources.jar` files.<br><br>The newer-version check after a sync is off by default; opt in with `AIXFY_UPGRADE_CHECK=1` and it says so in one line when a newer AIXFY is out (it never downloads anything and never fails the sync).<br><br>If the Gradle launcher jar is missing or unusable, sync falls back to the built-in Maven resolver with a warning; a Gradle *resolution* failure does not fall back — it fails loudly with Gradle's error, so retry with `--maven` (the two engines store different box shapes, so a mid-sync switch is not safe). |
| **`aixfy sync build`** | Runs `aixfy sync` followed by `aixfy build` in one invocation — if the sync fails, the build is skipped.<br><br>Takes the build command's flags (same names, e.g. `-r` for ProGuard, `-s` for R8, `-o` to optimize, `--docs` for documentation and block images, `-b` for block images alone, `-a` to order blocks A–Z, `--force` to force both steps) — so `aixfy sync build -s -o --docs` syncs, then makes a shrunk release build with docs.<br><br>It also takes the sync step's `--manifest` and `--no-sources` flags, and `--dev-deps` / `--project-deps` to scope the sync step to one side only. The build step honours the same scope: if the skipped side still needs syncing, the build fails loudly instead of re-syncing it — drop the flag or run a plain `aixfy sync` first.<br><br>`--self`, `--del-remote` and `--del-local` are not supported here — the build that follows would undo them (re-syncing what was just deleted or skipped) — run plain `aixfy sync` for those.<br><br>`--yml <file>` works here too, for both the sync and the build. It also takes `--no-upgrade-check` to skip the newer-version notice after the sync step. |
| **`aixfy jetify`** | Migrates legacy Android Support dependencies to the newer AndroidX ecosystem using the Jetifier tool. `--maven` / `--gradle` picks the resolver for the project dependencies, `--yml <file>` loads the config from a different file instead of `aixfy.yml`. |
| **`aixfy migrate`** | Migrates a project to the Aixfy layout. Subcommands: `rush`, `fast`, `template` and `ai2` (legacy template / App Inventor source projects); run bare, it auto-detects a `rush.yml` or `fast.yml` in the current directory.<br><br>`--in-place` (the default) migrates inside the source dir for all four forms, backing the originals up into `<Form>-LegacySource` first; pass `--in-place=false` to migrate out of place instead.<br><br>An explicit argument that matches no form fails loudly instead of migrating whatever happens to sit in the current directory.<br><br>`--min-sdk <n>` (1–37) overrides the minimum API level of the migrated project. |
| **`aixfy upgrade`** | Upgrades the CLI to the latest available version on GitHub. Add `--to <version>` (e.g. `--to 1.0.1` or `--to v1.0.1`) to install a specific version instead — a version with no release fails without changing anything — and `--force` to reinstall the version you already have.<br><br>Pass `--access-token <token>` (`-t`) to use a GitHub token — needed when the releases live in a private repo. Setting `GH_TOKEN` (or `GITHUB_TOKEN`) in the environment works the same way, with no flag.<br><br>In the Aixfy Android app, `aixfy upgrade` downloads the new app APK from the same release, verifies its SHA-256, and opens the Android installer (allow installs from Aixfy when Android asks, then run it again — the download is kept). `aixfy ide` also runs in the app, writing the editor files into the project. |
| **`aixfy copy`** | Copies a component's blocks to the clipboard as Blockly XML, ready to paste into the Blocks editor (`aixfy copy --component MyExt -t all`, or run it bare and pick from a list; `-p` prints the XML instead). If no clipboard tool is installed (xclip/xsel/wl-copy on Linux, pbcopy on macOS, clip on Windows), it prints the XML so you can copy it by hand. |
| **`aixfy add <Name>`** | Adds another component to the current project, in the same package and language as the existing one. Run it from the project folder as `aixfy add <Name>`. No config change needed — the new component ships in the same `.aix`. |
| **`aixfy version`** | Prints the current version (`aixfy --version` / `-V` print the same string). |
| **`aixfy completion [bash\|zsh\|fish\|powershell]`** | Prints the shell completion script for the named shell, so tab-completion works for every command and flag (e.g. `aixfy completion bash`). |

Two flags work on every command: `--dir <path>` runs the command against another project directory instead of the current one, and `--format json` switches the output to one JSON object per log line — `check`, `size`, `diff` and `version` print a single JSON object instead of human-readable text.

## How a build works

1. `aixfy build` starts, `aixfy.yml` is read.
2. Dependencies are synced into the local cache.
3. `javac` (or the AixfyC Kotlin compiler driver, or the AixfyXtend driver) compiles the sources; the bundled annotation processor writes `components.json`.
4. The analyzer lints `components.json` and your sources (bad block types, duplicate block names, `@Uses*` annotation mistakes, min-SDK API use, naming conventions, dispatchEvent checks) and aborts the build on an error rule — warnings only warn. Version bumps are not an analyzer rule: they are checked after the build by the version-bump guard (see [Version-bump guard](#version-bump-guard)).
5. The jar is rewritten before dexing: `obfuscate_strings` runs on your own classes first (before the merge), `relocate:` renames private libraries after the merge, unneeded Kotlin metadata is stripped, then R8 (`-s`) or ProGuard (`-r`) shrinks the jar — and the R8 output has its debug attributes stripped too.
6. `d8` converts the classes to DEX.
7. Everything is zipped into the `.aix` in `out/`.

An extension's category is always `Extension`. Leave `category` out of `@DesignerComponent` and it defaults to `ComponentCategory.EXTENSION`, so the component lands in the Extension palette. Writing any other category (like `LAYOUT` or `STORAGE`) is a build error — an extension belongs in the Extension palette, and anywhere else it would be invisible or impossible to find.

## Editor support

Open the project folder itself in your editor — not a parent folder — so it picks up the generated files. `aixfy create` writes them for you, and `aixfy ide` regenerates them when dependencies change.

A wrong category in `@DesignerComponent` is flagged as you type in Eclipse and VS Code, and at IntelliJ's compile step: the IntelliJ files (`.idea/compiler.xml`) and the Eclipse files (`.factorypath` plus the annotation-processing preferences) point the editor's annotation processing at a tiny check that reports the same error the build reports, on the exact spot. VS Code gets it through the same Eclipse files, which its Java language server reads. Leave the category out or set it to `Extension` and there is nothing to flag. Kotlin sources have no typing-time check — the build still catches a wrong category there.

In VS Code, open the folder in Hybrid or Standard mode, not LightWeight mode: LightWeight mode never starts the Java language server, so there is no dependency completion at all.

You need the Red Hat Java extension and the Java Extension Pack (`vscjava.vscode-java-pack`); for Kotlin, install the free JetBrains Kotlin extension (`JetBrains.kotlin-server`) — not the deprecated `fwcd` server, and not the paid JetBrains IntelliJ server.

The VS Code referenced libraries are exactly the compile classpath: `android.jar`, the App Inventor runtime jars, every resolved dependency, and the Kotlin standard library when the project uses Kotlin. What the editor suggests is what `aixfy build` compiles — nothing extra, nothing missing.

Paths in the editor files are project-relative when the jar lives inside the project (`deps/`, `.AIXFY/`), and absolute otherwise (the aixfy tool library, per-user caches). That means `.vscode/` and `workspace.json` are safe to commit, just like `.idea/` and `.classpath` — the project-relative entries work as checked in, and the machine-specific absolute paths are refreshed by running `aixfy ide` once after a fresh clone. (A build refreshes them too, but only when it needs to sync dependencies — it does not regenerate deleted editor files on an up-to-date project.)

VS Code also gets `.vscode/aixfy.code-snippets` — snippets for the MIT annotations that actually ship in the bundled jars:

- `@DesignerComponent`, `@SimpleFunction`, `@SimpleProperty` (getter and setter), `@SimpleEvent`, `@DesignerProperty`
- their short aliases `@Component`, `@Function`, `@Property`, `@Event`, `@Designer`
- the full `@Uses*` set (`@UsesNativeLibraries`, `@UsesPermissions`, `@UsesLibraries`, `@UsesAssets`, `@UsesActivities`, `@UsesApplicationMetadata`, `@UsesActivityMetadata`, `@UsesBroadcastReceivers`, `@UsesQueries`, `@UsesServices`, `@UsesContentProviders`, `@UsesXmls`, `@UsesFeatures`, and the deprecated `@SimpleBroadcastReceiver`)
- `@Options`, `@Asset` and `@Extension`
- a component class skeleton

All of them live in `runtime/annotations.jar` — except `@DesignerComponent`, which lives in `runtime/AndroidRuntime.jar` — and both jars are on the compile classpath, so what the editor suggests is what the build compiles.

Short annotations are exact aliases for the long MIT ones, in the same package (`com.google.appinventor.components.annotations`) — same attributes, same `components.json` output, same validation:

- `@Component` is `@DesignerComponent`
- `@Designer` is `@DesignerProperty`
- `@Property` is `@SimpleProperty`
- `@Function` is `@SimpleFunction`
- `@Event` is `@SimpleEvent`

Short and long forms mix freely in one file, but putting both spellings of the same annotation on one element is a build error: use one or the other.

One thing is deliberately not suggested: `R`. There is no `R` class for your extension or for the App Inventor runtime at extension-compile time — `AndroidRuntime.jar` contains no `R.class` at all, and the real `R` is only generated by the App Inventor build server when it builds the app, from the merged resources.

(Library `R` classes that do exist on the classpath, like `android.R` and the `androidx.*.R` classes, still show up in completion as normal.) No `R.java` stub is generated either — it would suggest code the build rejects.

What is not covered: Android Studio is Gradle-only, so these files do not apply there; Eclipse has no maintained Kotlin plugin, so Kotlin files get no completion in Eclipse (Java works). No Gradle build file is generated on purpose — it would force a manual build-system chooser on import, and the free Kotlin language server cannot see a nested Gradle build anyway. See `AGENTS.md` for the full reasoning.

## Features

### Better error messages

When a build fails, Aixfy prints a short **"What went wrong"** summary after the raw log: the file and line of each error plus a hint on how to fix it — for example, a missing package tells you to add the library to `dependencies:` and run `aixfy sync`, and a missing `icon.png` tells you to put one in `assets/`. The raw compiler output is still shown above for the full detail.

### Versioned output

Set `versioned_aix: true` in `aixfy.yml` (on by default for new projects) or pass `--versioned-aix` to `aixfy build`, and the output becomes `<package>-v<version>.aix` (for example `com.example.myext-v2.3.aix`). The version comes from the `version:` key in `aixfy.yml`.

### Library relocation

Two extensions shipping the same library (say Gson) clash at app build time — App Inventor sees the same class twice. Aixfy can move a library under your own package so it never collides with anyone else's copy. It is opt-in, one package at a time, in `aixfy.yml`:

```yaml
relocate:
  - 'com.google.gson'
```

Every class of a listed package is rewritten to `<your-package>.repacked.<original-package>` at build time — class names, string constants that name those classes, and `META-INF/services` entries — by Aixfy's own ASM relocator.

It runs before R8/ProGuard/D8, so it composes with `-r` (ProGuard) and `-s` (R8). AARs that ship whole (see below) are not relocated.

Write keep rules in `src/proguard-rules.pro` with the **original** class names — the build rewrites them through the relocation map before the shrinker runs, so `-keep class com.google.gson.JsonParser` keeps the relocated class. Every rewritten rule is logged, and a rule naming no class in the merged jar at all is warned about (usually a typo or a stale name) — the shrinker would otherwise ignore it silently.

### AARs with resources

A plain JAR, or an AAR with no resources, merges into `AndroidRuntime.jar` like before. An AAR that carries resources (`res/`, `assets/`, `jni/`, `libs/`, or a non-empty `R.txt`) cannot be merged — its resources would be lost — so it ships whole inside the `.aix` at `<package>/aars/<file>.aar`, and its file name is added to the `libraries` field of `component_build_infos.json`, which is how App Inventor knows to attach it at app build time.

That is the same mechanism App Inventor's own build server uses.

### `@Uses*` annotations

MIT's `@Uses*` annotations declare what an extension needs — permissions, activities, services, receivers, providers, queries, metadata, features, XML resources, assets, libraries — and Aixfy reads them straight from the compiled classes (annotation mirrors, never regex over source) into the right `component_build_infos.json` keys, the way MIT's own `ComponentProcessor` does:

```java
@UsesPermissions(value = {"android.permission.CAMERA"})
@UsesActivities(activities = {
    @ActivityElement(name = ".MyActivity", exported = "true")
})
@UsesQueries(packageNames = {"com.example.other"})
public class MyExt extends AndroidNonvisibleComponent { ... }
```

Both paths work and never double-emit: if the same permission or activity is also in `src/AndroidManifest.xml`, it appears once — the annotation wins for the build-info key, while the manifest stays authoritative for the merged manifest.

A few rules worth knowing:

- **Libraries must ship.** `@UsesLibraries(libraries = "foo.jar")` only names the file — the jar or AAR itself has to reach the `.aix` (usually via `shared_deps:`). The build fails loudly, naming the file, if it is not staged.
- **Assets must exist.** `@UsesAssets(fileNames = "data.txt")` reads from the project's `assets/` dir and stages the file into the `.aix` at `assets/`. A missing file fails the build loudly. Multiple files go in one comma-separated string (`fileNames = "a.txt, b.txt"`) — the comma is the separator, so a comma in a file name is unsupported: name the file without one.
- **Same XML, different content, fails.** If `xmls:` in `aixfy.yml` and `@UsesXmls` declare the same `dir/name` with different content, the build stops rather than guessing which one the app should get. Identical content merges fine.
- **Conditionals are per-block, and only for five kinds.** Put `@UsesPermissions`, `@UsesBroadcastReceivers`, `@UsesQueries`, `@UsesServices` or `@UsesContentProviders` on a `@SimpleFunction` or `@SimpleEvent` and the entry lands under that block's name in the `conditionals` map — MIT only supports conditionals for those five, so there is no conditional native library and no conditional anything else. A conditional `@UsesPermissions` reads only its `value()` (plus constraints); `permissionNames()` is ignored there, exactly as MIT does it.
- **`@SimpleBroadcastReceiver` is deprecated** (MIT still honours it — it writes the `ClassName,action1,action2` string into the singular `broadcastReceiver` key). Prefer `@UsesBroadcastReceivers`.
- **Shrinking keeps annotation classes.** Activities, services, receivers and providers named by annotations — including conditional ones and the legacy receiver — get keep rules, so R8/ProGuard never strip a class the app manifest will name.

Two honest divergences from MIT's processor, both deliberate: MIT dedups `<uses-feature>` entries per annotation only, so a parent and child declaring the same feature with different `required` both land in the list — Aixfy dedups by name, preferring `required=true`.

And MIT's conditional `permissionConstraints` code is buggy (it looks up block names in a map keyed by block name and replaces the whole per-block map per constraint, so only the last constraint per block survives) — Aixfy accumulates them correctly.

Everything else follows MIT's mapping exactly, verified key-by-key against `appinventor-sources` in the `UsesTest` fixture (`~/workspace/aixfy-test-projects/UsesTest/`, with `verify_build_infos.py`).

### Shared dependencies (`shared_deps`)

Relocation (above) solves the same-library clash by renaming one copy. The other way is to not bundle a second copy at all: list the library under `shared_deps:` and Aixfy ships it whole, unoptimized, with the extension, so the app build sees it exactly once no matter how many extensions in the app use it:

```yaml
shared_deps:
  - 'com.google.code.gson:gson:2.10.1'
```

An AAR ships whole at `<package>/aars/<file>.aar`; a plain JAR ships whole at `<package>/files/<file>.jar`. Both file names go into the `libraries` field of `component_build_infos.json` — that split is what MIT's build server actually reads: its `AttachAarLibs` task only handles `.aar` entries (from `<package>/aars/`), while `GenerateClasses` reads the remaining `libraries` entries from `<package>/files/` onto the app-build classpath.

The shared library's classes never merge into `AndroidRuntime.jar`, so R8/ProGuard shrinking never touches them, and `optimize_aars` never strips a shared AAR's classes either. A dependency listed in both `dependencies:` and `shared_deps:` is the same dep, just shipped whole.

An entry that cannot be resolved, or that duplicates another shared entry or an already-shipped AAR (same `group:artifact`, even at a different version), fails the build loudly with the entry named.

One honest limit: sharing only avoids the duplicate when every extension in the app shares the *same* library — if another extension merges its own copy into its `AndroidRuntime.jar`, the clash is back, and only relocation fixes that side.

### String obfuscation (`obfuscate_strings`)

String constants in your extension — API keys, endpoint URLs, secret markers — sit in plain text in the shipped DEX, readable with `strings`.

Opt in and an ASM pass after compiling replaces every LDC string constant in your own classes with a decryptor call (char-level XOR, key per class from the class name) and injects a tiny decryptor helper into the merged jar, so the values only exist decrypted at runtime:

```yaml
obfuscate_strings: true
```

Only your own classes are touched — the pass runs on the sources jar before the merge, so dependencies are never obfuscated, and annotation values are untouched (they live in annotations, not method code). The keys are deterministic, so two builds of the same sources are byte-identical.

Honest limits:

- Reflection on a string class name (`Class.forName("com.foo.Bar")`) breaks, because the literal is no longer in the constant pool.
- A `static final String` constant keeps its value in the field's `ConstantValue` attribute (its use sites are still hidden, but the field declaration itself is not).
- With `java_version: 11+`, string concatenation compiles to `invokedynamic` and the literal parts live in the bootstrap recipe, not an LDC — those stay visible (the plain LDC strings still hide).

This is obfuscation, not encryption: anyone who reads the decryptor can reverse it — it stops casual inspection, not a determined reader.

### JDK library desugaring (`desugar_jdk_libs`)

On old devices the platform itself lacks `java.time`, `List.of`, streams and friends — `java.time` needs API 26, streams need API 24 — and the analyzer stops the build if you use them below that.

This flag does **not** change that (Batch B2, verified live 2026-11-22): D8 with `--desugared-lib` rewrites those calls to `j$.*` but bundles no `j$` implementations, and the `j$` classes cannot be bundled into `AndroidRuntime.jar` — D8 refuses to merge a dex containing `j$.*` classes with ordinary program classes, and MIT's build server dexes the jar with no `--desugared-lib` and no L8 step at all (zero hits for "desugar"/"j$" in the MIT buildserver source).

So a desugar-built extension still needs API 26+ for `java.time` (API 24+ for streams, `Optional`, `java.util.function`) at runtime, and below that it throws `NoClassDefFoundError`. The flag is kept so old `aixfy.yml` files still load; the build warns when it is on below API 26, and the analyzer flags the APIs below their level whether the flag is on or not.

Measured cost is zero — the flag changes the output not at all (a fixture using `java.time` + streams builds byte-identically with it on or off: 9,547 B, same SHA). To support old devices, raise `min_sdk`, avoid those APIs, or use a repackaged backport (e.g. ThreeTenABP's `org.threeten.bp`).

```yaml
min_sdk: 26
desugar_jdk_libs: true
```

It wires `com.android.tools:desugar_jdk_libs:2.1.5` — the version is deliberate, not stale: 2.x's config uses format version 200, which the old bundled R8 3.3.75 could not parse — that blocker is gone with the R8 9.1.31 upgrade (bundled R8 is now 9.5.33).

Two honest limits: only `java.time`, `java.util.stream`, `java.util.function` and `java.util.Optional` are in the desugar config at all — `java.nio.file`, `java.lang.invoke`, `java.util.Base64` and `CompletableFuture` are not in the config, so the analyzer still stops the build for those below their API level; and even the covered ones are not bundled, as above.

### Java version (`java_version`)

The default never changes: extensions compile as Java 1.8 unless you ask for more. When you need newer language features or APIs, opt in:

```yaml
java_version: 17
```

Allowed values are `11`, `17` and `21`. It wires `javac --release <v>` (which also pins the bootclasspath to that release, so you cannot accidentally use APIs the device does not have) and Kotlin `--jvm-target <v>`. Anything else — `8` (just omit the key), `25`, a float like `17.5` — fails at config load with the allowed list named.

Two honest limits: `java_version: 21` needs a JDK 21+ to compile, and it needs R8 8.x or newer to dex — the bundled R8 is 9.5.33 since the second-pass round, so Java 21 dexes with it (proved in Phase 3 on 8.13.25 and re-proved on 9.1.31 and 9.5.33); with an older R8 a 21 build fails fast with that reason named instead of dying in D8.

`11` and `17` work with the bundled R8 today.

### Overriding a declared library (`override`)

A *directly declared* library is one listed under `dependencies:`, `shared_deps:`, `provided_dependencies:` or `compile_time:` — plus the jars bundled in `runtime/`. When the runtime ships an old version and you need a newer one, list the replacement under `override:`:

```yaml
provided_dependencies:
  - 'com.google.code.gson:gson:2.10.1'
override:
  - 'com.google.code.gson:gson:2.11.0'
```

Each entry is a Maven coordinate (`group:artifact:version`) or a local `.jar` / `.aar` file in `deps/`. The replacement takes the declared library's place in both the compile classpath *and* the shipped runtime-jar merge — so a library that is also listed under `dependencies:` is merged at the override version, not the declared one.

Two loud failures instead of silent surprises: the build stops if the named declared library does not exist (declare it under `dependencies:` or `provided_dependencies:` first), or if the replacement cannot be resolved (run `aixfy sync` for a remote coordinate, or put the file in `deps/`).

A library that only arrives transitively cannot be overridden — declare it directly first.

One honest limit, from how the Gradle resolver works: it keeps the newest version of a library, so an override to an *older* version than the declared one can never win there — the build fails loudly and names the version that won. Pick a newer version, or switch that project to the Maven resolver.

### Repackaging resource AARs (`repackage_aars`)

Two extensions shipping different versions of the same resource AAR clash at app build time — App Inventor attaches AARs by package name, first one wins. To make an extension self-contained, Aixfy can repackage a resource AAR under your own package so it never collides with anyone else's copy:

```yaml
repackage_aars:
  - 'androidx.appcompat:appcompat'
```

The AAR's classes move to `<your-package>.repacked.<original-package>`, its resource names get a `<your-package-with-dots-as-underscores>_repacked_` prefix (for example `com_example_myext_repacked_`, in `R.txt`, in `res/` file names, and in every XML reference — including style parents and custom-view tags in layouts), its manifest package becomes `<your-package>.repacked.<original-package>`, and it ships as `<package>/aars/<your-package>.repacked.<file>.aar`.

`@+id/` resources are never renamed, and references between two repackaged AARs (appcompat calling into appcompat-resources, for example) move together.

Two hard limits, both reported as errors with the fix: an AAR with `assets/` or `libs/` cannot be repackaged (its contents keep their original paths), and an AAR whose native code calls Java by name needs those packages listed under `original_names:` so the native calls keep working:

```yaml
original_names:
  - 'com.example.somelib'
```

### Incremental builds

`aixfy build` remembers the last build's fingerprint — your `aixfy.yml`, sources, assets, dependencies, flags and the CLI binary itself. If nothing changed, it skips the whole build and reports the existing `.aix` in about a second with the Maven resolver (a few seconds with the default Gradle resolver). Any change rebuilds fully. `aixfy clean` clears the remembered state, and `aixfy build --force` rebuilds no matter what.

### `aixfy test`

Extensions are plain Java/Kotlin classes on the JVM, so they can be unit-tested without a phone: `aixfy test --init` scaffolds one test file per component (a stub `ComponentContainer` is provided, so the component constructs on a plain JVM), and `aixfy test` compiles and runs everything in `test/` with the JUnit 5 console runner — JUnit 4 tests run too. A failing test fails the command with a non-zero exit code. Tests that touch `android.*` classes fail with a hint that Robolectric support is planned, not included yet.

### `aixfy check`

`aixfy check` validates a built `.aix` the way the MIT Designer and build server would read it — before you upload it, so an import-time failure shows up here with the file and the field named instead of as a bare "import failed" in the Designer. With no argument it checks the `.aix` in `out/` (exactly one must be there); pass a path to check a specific file:

```
aixfy check
aixfy check out/com.example.myext-v1.0.aix
```

It checks that the file is a readable, non-empty `.aix` zip; that `components.json` (or legacy `component.json`) is present, parses as one JSON object or an array of them, and every descriptor has a non-empty `type` and `name`; that no two components declare the same type; that `files/component_build_infos.json` is present with a `type` on every entry and an entry for every declared component; that `classes.jar` is present and every declared type exists as a class in it (the classes live in `classes.dex` inside the jar, as both aixfy and MIT ship it — the check parses the dex) and in `files/AndroidRuntime.jar` (what the app build compiles against); that every `libraries` entry names a file shipped under `aars/` (`.aar` entries) or `files/` (`.jar` entries), and every `assets` entry exists at `<package>/assets/<name>`; and that the file fits the 4 MB Designer limit. A real defect fails loudly (non-zero exit, one line per problem, naming the exact file, field and value). An oversize `.aix` is a loud warning, not a failure — same rule as the build: it still builds and publishes, and `check` mirrors that. A passing run prints a short summary:

```
PASS: out/com.example.myext-v1.0.aix (9.1 KB, 1 component)
  MyExt — com.example.myext.MyExt (v1)
Designer import checks passed: descriptor, build info, classes, libraries, assets all good.
```

Every check follows what MIT's own code does on import and at app-build time (`ComponentServiceImpl`, `ReadBuildInfo`, `LoadComponentInfo`, `AttachCompAssets`, `GenerateClasses`) — nothing MIT doesn't perform is checked.

### `aixfy apk`

`aixfy apk` builds a signed test APK for the extension, so you can install it on a phone and see the component actually load — without opening the Designer:

```
aixfy apk
aixfy apk out/com.example.myext-v1.0.aix
aixfy apk --build
aixfy apk -o ~/Downloads/myext-test.apk
```

With no argument it packages the `.aix` in `out/` (exactly one must be there); with no `.aix` there at all it builds the extension first, and `--build` rebuilds even when one is there. The output is `out/<project>-test.apk`, signed with a debug keystore that lives under `.AIXFY/apk/` (reused, so reinstalls keep the same signature) and zipaligned.

The APK is a real App Inventor app, built the way MIT's build server builds one: the manifest comes from the extension's `component_build_infos.json` (permissions, activities, receivers, providers, services, metadata, features, queries), the extension's AAR resources are merged in, and everything — the App Inventor runtime, kawa, the support libraries, the extension and its libraries — is dexed with D8. The one screen, `Screen1`, is a test harness, not a Designer screen: it creates one instance of every component in the extension and shows one line per component saying whether it loaded. A component whose constructor throws does not kill the app — the failure shows on screen and the rest still load.

The manifest also carries `android:theme="@style/AppTheme"`, the way MIT's build server writes it — without an AppCompat theme the app crashed on launch, the delegate throwing before the screen drew. The theme's parent resolves from the appcompat AARs the command attaches itself (appcompat, appcompat-resources and core, at the versions appcompat 1.6.1 declares); an extension that already ships one of those AARs uses its own copy instead.

Before reporting success the command verifies the finished APK four ways — `apksigner verify`, `zipalign -c`, `aapt2 dump badging` (package, SDK versions, launchable activity), and a dex read proving the screen and every component class are inside. If any of those fail, no APK is claimed: the file is removed from `out/` again and the failure is printed.

What it needs: a JDK (javac, java, keytool) and the Android SDK build-tools (`aapt2`, `zipalign`, `apksigner` — `ANDROID_HOME` or `ANDROID_SDK_ROOT`, the Android Studio default SDK location (`~/Android/Sdk`, `%LOCALAPPDATA%\Android\Sdk` on Windows, `~/Library/Android/sdk` on macOS), or the tools on PATH). A missing tool fails loudly naming the tool and how to install it (`sdkmanager "build-tools;36.0.0"`), never with a fake success. The `.aix` is also validated with `aixfy check` first — an `.aix` the Designer would refuse is refused here too.

Two honest limits: installing and launching on a phone cannot be checked from here, so that part stays unverified until you install it — the screen tells you what loaded. And the screen instantiates components but runs no blocks, so a component that only fails when a block runs is not caught here.

### `aixfy size`

`aixfy size` shows where a built `.aix` spends its bytes — so when the file is big (or over the 4 MB Designer limit) you can see what to shrink, instead of guessing from `ls -l`:

```
aixfy size
aixfy size out/com.example.myext-v1.0.aix
aixfy size --verbose
```

With no argument it sizes the `.aix` in `out/` (exactly one must be there); pass a path to size a specific file. It is read-only — it never modifies the `.aix` or the project — and a missing or unreadable `.aix` fails loudly. What it prints, for AdMob:

```
Size: out/com.riaddeveloper.admob-v1.0.0.aix — 1653870 B (1.58 MB)
Designer limit: 4.00 MB (4194304 B) — 2540434 B (2.42 MB) headroom

Breakdown (uncompressed sizes, largest first):
  files/AndroidRuntime.jar     1242295 B   1.18 MB   59.6%  (1 entry)
  classes.jar                   355592 B  347.26 KB   17.1%  (1 entry)
  aars/                         300558 B  293.51 KB   14.4%  (18 entries)
  components.json               105907 B  103.42 KB    5.1%  (1 entry)
  files/                         76784 B   74.98 KB    3.7%  (1 entry)
  aiwebres/                       1540 B    1.50 KB    0.1%  (1 entry)
  Total (uncompressed)         2082676 B   1.99 MB  100.0%
File on disk: 1653870 B (1.58 MB) — compression saves 428806 B (418.76 KB)

Largest classes in files/AndroidRuntime.jar:
  com.google.android.gms.internal.ads.b0               65079 B  63.55 KB
  com.google.android.gms.internal.consent_sdk.pe       31410 B  30.67 KB
  ...
```

Two numbers are kept apart on purpose, because conflating them makes the breakdown not add up: the groups are UNCOMPRESSED entry sizes — what is inside the `.aix`, what `unzip -l` reports, and what the table sums to — while the Designer limit counts the FILE on disk, which is smaller because the zip is deflated. So the headroom line is computed from the file size, and the line under the table reconciles the two (entries total vs file on disk, and what compression saved). An oversize `.aix` prints how much it is over the limit, but still exits 0 — `size` reports, it never fails a build.

Below the groups, the 10 biggest classes in each jar are listed. For `files/AndroidRuntime.jar` — a plain jar — each `.class` entry's size is read straight from the zip, so the numbers match `unzip -l` on the jar exactly. For `classes.jar` the classes live in `classes.dex`, not as `.class` files, so the dex is parsed and each class is sized by its own code (its class-data plus its methods' code items). That is an estimate, and it says so: a dex stores no per-class size, the shared string/type pools belong to no single class, so the per-class sizes sum to less than the dex itself — the section names the dex's own uncompressed size so the gap is visible. A class with no code sizes 0.

`--verbose` (`-v`, the global flag) lists every entry in the `.aix`, largest first, between the groups table and the top classes; the default stays compact — groups and top 10 classes only. A jar inside the `.aix` that cannot be read — or a code jar that is absent entirely — warns loudly on stderr naming the jar, but still prints the breakdown, since the group sizes come from the outer zip and are unaffected.

### `aixfy retrace`

R8 and ProGuard obfuscate names, so a crash report from a shipped extension reads like `at a.a(Unknown Source)` — useless on its own. Every shrunk build therefore saves its mapping file next to the `.aix` in `out/`, named after the build it belongs to — `out/com.example.myext-v1.0.aix` pairs with `out/com.example.myext-v1.0.mapping.txt` — and `aixfy retrace` maps the obfuscated names in a stack trace back to the originals:

```
aixfy retrace crash.txt
adb logcat -d | aixfy retrace
aixfy retrace crash.txt --mapping out/com.example.myext-v1.0.mapping.txt
```

With no trace file the trace is read from stdin (piped — running it with a terminal stdin and no file fails loudly instead of hanging). With no `--mapping` the single `*.mapping.txt` in `out/` is used; when several are there, the one that pairs with the single `.aix` in `out/` wins, otherwise pass `--mapping` explicitly. The retraced trace goes to stdout and nothing else does, so it stays pipeable (`aixfy retrace crash.txt > fixed.txt`); the "which mapping" note goes to stderr. Lines the mapping cannot resolve — framework frames, `Caused by:` headers, `... 3 more` — pass through unchanged.

A mapping is only ever valid for the exact build that produced it, and the build treats it that way: every shrunk build overwrites the mapping in `out/` with its own, so a stale mapping can never sit beside a newer `.aix`. A build without `--r8`/`--proguard` removes a mapping an earlier shrunk build left behind — the `.aix` on disk is unshrunk, so that mapping belongs to a build that no longer exists and retracing with it would map names that were never obfuscated. Keep the mapping with the `.aix` it pairs with: without it, a crash report from that build can never be retraced. (A fingerprint-skipped build — "nothing changed" — touches neither file, since the `.aix` on disk is still the last build's; `aixfy build --force` re-saves the mapping now.)

The mapping itself is the tool's own work: R8 writes it with `--pg-map-output`, ProGuard with `-printmapping`, and it lives only in `out/` — never inside the `.aix`, which would cost Designer bytes for a file MIT never reads. Retracing runs R8's own Retrace (the `com.android.tools.r8.retrace.Retrace` main in the bundled R8 jar), which reads the ProGuard-format mapping both shrinkers write; it disambiguates overloaded methods by line number where the trace has one and expands inlined frames. One honest limit: the build strips file names and line numbers from shipped classes, so a retraced trace restores class and method names but not the line numbers — it points at the right method, not the right line. And where the trace carries no line number and two original methods share one obfuscated name, Retrace picks one candidate — for an overloaded method that pick may not be the overload that actually ran.

### `aixfy diff`

`aixfy diff` compares two built `.aix` files and prints what changed between them, grouped the way release notes are — so before you ship a new build you can see exactly what your users will get. Run it from the extension project folder, with the **old** file first and the **new** file second:

```
aixfy diff out/com.example.myext-v1.0.aix out/com.example.myext-v1.1.aix
```

The two arguments are just file paths, so full paths work from anywhere too. The first file is the old build, the second is the new one, and everything in the output reads old -> new — `+` means added in the new build, `-` means removed.

It is read-only — it never modifies either `.aix` or the project — and it takes exactly two paths: missing/extra arguments, a missing file, or a file that is not a readable `.aix` zip all fail loudly with usage. What it prints, for a build that added one block:

```
Diff: out/com.example.props.proptest-v1.0.aix -> out/com.example.props.proptest-v1.1.aix
Size: 6040 B (5.90 KB) -> 6186 B (6.04 KB) (+146 B)

Blocks:
  + PropTest method DiffCheckDouble(value: number): number

Size by group (uncompressed):
  components.json: 2892 B -> 3198 B (+306 B)
  classes.jar: 1201 B -> 1258 B (+57 B)
  files/AndroidRuntime.jar: 1652 B -> 1693 B (+41 B)
  Total (uncompressed): 8006 B -> 8410 B (+404 B)
```

The sections, in order: **Components** — components added or removed (with their block counts), renamed, or version-changed (`version 1 -> 2`); **Blocks** — methods, events and block properties added, removed, or signature-changed, one line each, naming the component and the signature (`Changed(a: number): void -> Changed(a: number, b: text): void`); **Classes** — classes added or removed in `classes.jar` and in `files/AndroidRuntime.jar`, compared separately, because the two jars hold different sets; **Size by group** — the uncompressed size delta per entry group (same grouping as `aixfy size`), largest absolute change first, plus the uncompressed total. The header line compares the two files on disk — what the Designer limit counts — while the groups are uncompressed, so the total line reconciles the two the same way `aixfy size` does.

Blocks and versions use the version-bump guard's own comparison, so the two commands agree: a block is a method, event or block property, "changed" means its signature changed, and a description-only edit is not a block change and stays silent. A version counts as changed only when it compares different by the guard's dotted comparison (`1.10` > `1.9`, `1` == `1.0`). Identical files print `No differences` and exit 0 — diffing a file against itself, or two byte-identical builds, is a successful comparison with an empty result, not an error.

Two honest limits: each section lists at most 20 items, then an `... and N more` line — diffing two unrelated extensions lists every block and class of both, and without the cap the summary would be a wall of names instead of release notes. And a shrunk build renames classes, so diffing two R8/ProGuard builds of the same source lists the renamed obfuscated classes as added and removed (the blocks, which are what users see, are unaffected) — the class lists are most useful between unshrunk builds, or for spotting a class that really vanished. A code jar that cannot be read is not treated as empty — that would report every class on the other side as added or removed — so that jar's class comparison is skipped, with a loud warning naming the jar.

### Version-bump guard

Every build diffs the new build's blocks against the previous `.aix` and warns loudly when blocks changed but the component version did not bump — because that is exactly how a new block goes missing for existing users. The Designer only upgrades a component in an old project when the version in the new `components.json` is higher than the `$Version` the project stored for it (MIT's `YoungAndroidFormUpgrader` compares the two); add a block without bumping `@DesignerComponent(version)` and old projects importing the new `.aix` never see it — no error, the block just is not there.

The guard compares per component type, by block name and signature: methods by name, parameters and return type, events by name and parameters, block properties by name, type and read/write mode. A description-only edit is not a block change and stays silent. What it prints:

```
⚠ warn  VERSION BUMP NEEDED: GmsVersion (com.riaddeveloper.admob.GmsVersion) changed but its
@DesignerComponent version is still 1 — old projects that already use GmsVersion will never see
the new blocks. MIT only upgrades a component when its version rises [...], so bump
@DesignerComponent(version = 2, ...) on GmsVersion and rebuild. Changes since
com.riaddeveloper.admob-v1.0.0.aix:
  + method TestGuard(): void (added)
```

It is a warning only, never a build failure — the build succeeds and the `.aix` is published either way. A version bumped with no block changes prints a one-line note, and a brand-new component (no previous version to bump) prints a note too, not a warning. Removing a whole component warns as well, naming the component and its blocks, because old projects using it break. With no previous `.aix` — a first build, or after `aixfy clean` — there is nothing to compare against and the guard stays silent.

By default the previous `.aix` is the last built one (the file recorded in `.AIXFY/build/last-build.json`, or the newest `.aix` in `out/` when that record is gone). Pass `--against` to compare against a specific file instead — for example, the `.aix` you actually shipped last time:

```
aixfy build --maven --against out/com.example.myext-v1.0.aix
```

One honest limit: the guard reads the version from `components.json`, which the processor writes from `@DesignerComponent(version)` — it does not read `version:` in `aixfy.yml`, which is the package version used for the output file name, not what the Designer upgrades on. Bumping the yml version alone never satisfies the guard; bump the annotation on the component that changed.

### Empty-description warnings

Every build lists, in one warning block, every method, event, block property and component in the build that has no description — because a block with no description shows no help text in the Designer. MIT's own processor fills in a useless placeholder instead (`Method for Foo`, `Property for Bar` — `Feature.setDescription` in `ComponentProcessor.java`), so a missing description is never harmless, just invisible until someone opens the block.

A description counts as empty the way MIT resolves it: the annotation's `description="..."` when it is non-empty, else the Javadoc comment above the member. So either of these describes a block — a Javadoc alone is enough, and a property described on only one side of a getter/setter pair counts as described. What it prints:

```
⚠ warn  MISSING DESCRIPTIONS: 3 blocks/components have no description, so the Designer shows no help text for them — MIT fills in a useless "Method for Foo" placeholder when a description is empty. Add description="..." to the annotation, or a Javadoc comment above the member, and rebuild:
  - MyExt (component)
  - MyExt.DoThing (method)
  - MyExt.Enabled (property)
```

It is a warning only, never a build failure — the build succeeds and the `.aix` is published either way. A fully described extension stays silent. A Javadoc that is only `@param` tags also warns: MIT strips everything from the first block tag onward before displaying the text, so that Javadoc displays as nothing at all.

One honest limit: the check reads the fresh build's `components.json`, which carries no component-level `description` key — only `helpString` (from `designerHelpDescription`, else the `@DesignerComponent` description). So a component warns when both are empty; a component with help text but no description does not warn from this check (its help pane is filled, even though its palette tooltip is empty). Designer-only properties are not blocks and are not warned about.

### Permission audit

Every build compares the Android API calls in the extension's own source against the permissions it declares, and warns in two directions — because `@UsesPermissions` is only a declaration. MIT never checks either direction: the processor copies the declared names into `component_build_infos.json`, the build server writes them verbatim into the app manifest, and nothing compares them with what the code actually calls. A missing permission is only found at runtime, as a `SecurityException` thrown from the block that made the call. What it prints:

```
⚠ warn  MISSING PERMISSIONS: 1 API call needs a permission that is not declared — at runtime the block throws a SecurityException when it runs. Add the permission to @UsesPermissions (or src/AndroidManifest.xml) and rebuild:
  - android.permission.ACCESS_FINE_LOCATION or ACCESS_COARSE_LOCATION needs: getLastKnownLocation() in src/com/example/myext/MyExt.java:42 — Location loc = lm.getLastKnownLocation(LocationManager.GPS_PROVIDER);
⚠ warn  UNUSED PERMISSIONS: 1 declared permission has no matching API call in the extension's own source — remove it unless a library needs it. [...]:
  - CAMERA (no Camera.open(), openCamera(), android.hardware.Camera or CameraDevice call found)
```

It is a warning only, never a build failure — the build succeeds and the `.aix` is published either way.

What counts as declared is the fresh build's `component_build_infos.json` — the same data MIT's build server reads. The processor already merged both ways of declaring a permission into it, so the audit never re-parses the annotation or the manifest: `@UsesPermissions` (`permissionNames()`, `value()`, and every `@PermissionConstraint` name, walked up the superclass chain) and `src/AndroidManifest.xml` `<uses-permission>` (plus the `-sdk-23`/`-sdk-m` variants, and the same elements from dependency AAR manifests, read off the merged manifest). A conditional `@UsesPermissions` on a block counts as declared for the missing direction — MIT only grants it when the block is used — but is never flagged as unused, since the audit does not track which block a call-site lives in.

What counts as needed is a small mapping table from API call-sites to permissions, matched against the extension's own `.java`/`.kt`/`.xtend` sources under `src/` (comments, strings and imports stripped first, so a `Camera.open()` in a comment or a log message never counts). The table covers the common cases:

| API call | Permission |
| --- | --- |
| Location requests (`requestLocationUpdates`, `getLastKnownLocation`, `getLastLocation`, `getCurrentLocation`, `requestSingleUpdate`, `addProximityAlert`, `getAllCellInfo`, `FusedLocationProviderClient`), wifi scan results (`getScanResults`) | `ACCESS_FINE_LOCATION` or `ACCESS_COARSE_LOCATION` (either satisfies) |
| `Camera.open()`, `openCamera()`, `android.hardware.Camera`, `CameraDevice` | `CAMERA` |
| `getDeviceId()`, `getImei()`, `getMeid()`, `getLine1Number()`, `getSubscriberId()`, `getSimSerialNumber()` (plus the Kotlin property forms) | `READ_PHONE_STATE` |
| `ContactsContract` / `CalendarContract` provider access | `READ_CONTACTS` / `READ_CALENDAR` |
| `ContactsContract` / `CalendarContract` provider writes | `WRITE_CONTACTS` / `WRITE_CALENDAR` (warned as "possibly needs") |
| `MediaStore` provider collections, `Environment.getExternalStorageDirectory()` | `READ_EXTERNAL_STORAGE` (or any `READ_MEDIA_*` on Android 13+) |
| `setAudioSource()`, `AudioRecord()`, `SpeechRecognizer`, `MediaRecorder.AudioSource` | `RECORD_AUDIO` |
| `getBondedDevices()`, `startDiscovery()`, `cancelDiscovery()`, `createBond()` | `BLUETOOTH_CONNECT` |
| `BluetoothLeScanner` | `BLUETOOTH_SCAN` |
| `getConnectionInfo()`, `getDhcpInfo()`, `isWifiEnabled()`, `getWifiState()` | `ACCESS_WIFI_STATE` |
| `setWifiEnabled()` | `CHANGE_WIFI_STATE` |
| `SmsManager` send methods | `SEND_SMS` |
| `HttpURLConnection`, `Socket()`, `openConnection()`, `OkHttpClient`, `Retrofit`, `loadUrl()` | `INTERNET` |
| `ConnectivityManager`, `getActiveNetworkInfo()` | `ACCESS_NETWORK_STATE` |
| `NotificationManager.notify()` | `POST_NOTIFICATIONS` (warned as "possibly needs" — on Android 13+ the notification is silently dropped, not a crash) |
| `Intent.ACTION_CALL` | `CALL_PHONE` |
| `CallLog` | `READ_CALL_LOG` |
| `getAccounts()` | `GET_ACCOUNTS` |
| `Sensor.TYPE_HEART_RATE` | `BODY_SENSORS` |

Three rules keep the audit quiet rather than noisy. First, a type name alone never counts: a `LocationManager` field, a `BluetoothAdapter.getDefaultAdapter()` with no further call, or a `MediaRecorder` that never sets an audio source warns about nothing — and lookalikes are excluded (`ACTION_DIAL` needs no permission, only `ACTION_CALL`; a `MediaStore.ACTION_IMAGE_CAPTURE` intent delegates to the camera app; a `CalendarContract.EXTRA_EVENT_BEGIN_TIME` intent extra needs nothing; `startScan()` is not matched at all, since it is ambiguous between `WifiManager` and `BluetoothLeScanner`). Second, where the call leaves a real choice, any of the permissions satisfies it. Third, the unused direction only ever flags permissions the table can map to an API call — `INTERNET`, `ACCESS_NETWORK_STATE`, the wifi-state permissions, `POST_NOTIFICATIONS` and the storage group are never flagged as unused, because a library or a manifest component can need those with no call-site in the extension's own source. The audit only reads the extension's own source, so a permission used only by a library is flagged as unused when it is in the mappable set — check before removing it.

Honest limits: the table does not try to map all of Android — `VIBRATE`, `NFC`, `USE_BIOMETRIC`, `FOREGROUND_SERVICE` and permissions only a manifest component (receiver, service) can need are out of scope, and dependency code is never scanned. A permission nothing in the table maps to is never flagged as missing either: if the extension's network use lives entirely inside a library, the audit stays silent about `INTERNET`. An Xtend `'''...'''` rich string is blanked whole, so a real API call inside a `«...»` interpolation in one is missed — the audit would rather stay quiet than warn about template text.

### Analyzer rules

Besides the post-compile checks, the analyzer reads your sources before compiling and catches six mistakes that only show up at runtime otherwise:

- a duplicate block name in one component
- a block returning or taking a type App Inventor cannot represent (with the fix — for example `HashMap` → `YailDictionary`)
- a `@Uses*` annotation mistake — an unknown `@Uses*` name (warning), a `@UsesAssets` file that does not exist under `assets/`, or a `@UsesLibraries` name that is not a `.aar`/`.jar` file
- a Java API call that needs a higher `min_sdk` than the project sets (for example `java.time.*` below SDK 26)
- a component, block or parameter name that breaks MIT's UpperCamelCase naming convention (warning)
- an event method whose `dispatchEvent` call names the wrong event or passes the wrong number of arguments (error — this one fails the build)

Version bumps are not one of the six: the version-bump warning comes from the separate post-build version-bump guard ([Version-bump guard](#version-bump-guard)), which diffs the new `.aix` against the previous one.

### Procedures as parameters (`YailProcedure`)

A method can take a blocks procedure as a callback: declare the parameter as `com.google.appinventor.components.runtime.util.YailProcedure` and invoke it with `procedure.call(...)` (the result is never null — a procedure with no return gives `false`). In `components.json` the parameter has the YAIL type `procedure`, so the Designer shows a procedure socket for it. One honest note: MIT's own `ComponentProcessor` has a `YailProcedure` → `procedure` branch, but it compares the type object with a string, so it never fires there and MIT's processor rejects the parameter — Aixfy implements the mapping MIT intended, by comparing the type name. That mapping is verified in Aixfy's own builds, but not yet verified in a live MIT Designer/app build.

```java
import com.google.appinventor.components.runtime.util.YailProcedure;

@SimpleFunction(description = "Calls the procedure once for each count.")
public void Repeat(int times, YailProcedure callback) {
  for (int i = 0; i < times; i++) {
    callback.call(i);
  }
}
```

### Compile SDK (`compile_sdk`)

By default the extension compiles against the bundled `android.jar` (`platform/android-*/android.jar` — API 36 in this install). Set `compile_sdk:` in `aixfy.yml` to compile against another Android API level instead:

```yaml
min_sdk: 7
compile_sdk: 36
```

The level must be a real API level (1–37) and at least `min_sdk`, or the build fails at load time with the reason named.

Only `android-36` is bundled — Android 35 was removed (API 36 is the cumulative superset of 35's APIs, and Play requires target 36 since 2026-08-31), so an explicit `compile_sdk: 35` fails loudly telling you to set 36; 37 passes validation but has no jar to resolve against — it fails at resolve unless you copy that platform's `android.jar` into `platform/android-37/` first (see the limit below).

A level with a bundled jar uses that jar; otherwise Aixfy tries `com.google.android:android` for the level through the normal Maven resolver (same repositories, same checksum verification, cached in the per-user dependency store) — but Google only ever published that artifact up to API 16, so for API 17+ the download cannot succeed (see the limit below).

One honest limit: Google only ever published that artifact for old Android releases (up to 4.1.1.4, API 16), so API 17+ has no downloadable `android.jar` on Maven Central or the Google Maven repo — a level with no bundled jar and no published artifact fails the build loudly, listing the levels that are available. To use such a level, copy that platform's `android.jar` from an Android SDK into `platform/android-<level>/android.jar`.

The build logs the level it used (`compile_sdk: 36`), and the same jar flows into the editor classpath, so `aixfy ide` and `aixfy sync` suggest exactly what the build compiles against.

### Per-project JDK (`java_home`)

By default the build uses `JAVA_HOME` or the JDK on `PATH`. Set `java_home:` in `aixfy.yml` to pin the JDK that compiles this project — `javac`, `kotlinc`, desugar and D8/R8 all use it:

```yaml
java_home: '/usr/lib/jvm/java-17-openjdk-amd64'
```

The path may be absolute or relative to the project directory (a leading `~` expands to your home directory). It is validated when a build starts and fails loudly before any compile work when it is not a directory, has no `bin/java`, or has no `bin/javac` — a JRE is not a JDK, so pointing at one is an error, not a silent fallback to whatever `java` happens to be on `PATH`.

One exception, by design: the Gradle daemon that resolves dependencies always uses the system JDK (it needs 17+), so `java_home` never breaks dependency sync.

### Target builder (`target_platform`)

Set `target_platform:` in `aixfy.yml` to say which builder the extension targets — `appinventor` (default), `kodular`, `niotron` or `androidbuilder`:

```yaml
target_platform: kodular
```

It selects which builder the generated docs are written for: the per-block images embedded inline come from that builder's block renders, its combined image is listed first, and the docs header names it. Block images are still rendered for all four builders, so the other builders' combined images stay linked in the docs. An unknown value fails the build loudly at config load time. One honest limit: the key does **not** switch the compile classpath — Kodular/Niotron/AndroidBuilder runtime jars are not publicly downloadable from a stable source, so the extension still compiles against the bundled MIT App Inventor runtime classes and its blocks are the MIT ones.

### Block images and `aixfy copy`

`aixfy build --blocks` (or `-b`) renders your extension's own blocks as PNGs into `out/blocks/<platform>/<Component>/…`, one image per block, plus a combined `blocks.png` per platform and component (one for each of `appinventor`, `kodular`, `niotron` and `androidbuilder`) with all its blocks stacked in order, and a `components.png` per platform (`out/blocks/<platform>/components.png`) with the whole extension's blocks — every component, in `components.json` order — stacked in a single image. `aixfy copy` puts a component's blocks on the clipboard as Blockly XML, so you can paste them straight into the Blocks editor with Ctrl+V.

### Shadow blocks (`shadow_blocks`)

```yaml
shadow_blocks: true
```

Off by default. When on, every method-parameter and setter socket in the generated block images gets a value drawn into it: the parameter's existing default when it has one (`@DesignerProperty defaultValue` / `default_args`), otherwise a placeholder for the parameter's type — sample text for text, `0` for numbers, `true` for booleans, a colour swatch for colours, and the empty list / empty dictionary makers for those types. Sockets that already draw something — helper dropdowns for `@Options` / `@Asset` parameters, for example — are left alone, and event blocks are unchanged (their parameters are outputs, not inputs).

PNG-only: MIT's `components.json` has no way to carry Designer shadows — the Designer never pre-fills an extension method's sockets — so the flag changes the block images, not the Designer. With the flag off the images are byte-identical to before.

### Default method arguments (`default_args`)

Give a method's parameters default values in `aixfy.yml`, keyed by `Component.Method`:

```yaml
default_args:
  PropTest.TriggerEvent:
    message: "Hello"
```

At build time each entry is checked against the real method signature — an unknown component, method or parameter, or a value of the wrong type for the parameter (a string where the method takes a number, for example), fails the build with the method and parameter named.

Supported types are `text`, `number`, `boolean`, `list` and `dictionary` (plus option-list and asset parameters, where the value must be one of the options or an asset path). The defaults are written into `components.json` as the parameter's `defaultValue` — the same field MIT's own processor writes for a parameter annotated with `@DefaultValue` — so they show up in the generated block images (the default sits in the socket) and in `documentation.md` next to the parameter.

One honest limit: App Inventor has no "call with fewer arguments", and the live Designer does not pre-fill an extension method's sockets from `components.json` (MIT hardcodes socket defaults for its built-in components only), so the default is documentation for the person using the block, not a runtime fallback — the Java method still receives whatever the blocks pass.

### Manifest elements (`uses-library`, `profileable`)

Declare them in `src/AndroidManifest.xml` (or let a dependency AAR declare them — the merger keeps them either way):

```xml
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="...">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <application>
        <profileable android:shell="true" />
    </application>
</manifest>
```

Both survive the merge with their attributes intact and are deduplicated by name (a library repeating the extension's own entry does not duplicate it).

The processor emits both into `component_build_infos.json` under `"activities"` — that is the key MIT's build server reads and writes verbatim inside `<application>` in the built app's manifest (`CreateManifest.java`), which is exactly where MIT writes its own hardcoded `org.apache.http.legacy` `<uses-library>`.

Two honest limits, verified against MIT's source (`appinventor-sources`) rather than assumed: **MIT has no dedicated build-info key for either element** — no `uses-library` or `profileable` key exists in `ComponentDescriptorConstants`, and `LoadComponentInfo` never reads one — so they travel through `"activities"` because that is the only key MIT writes verbatim into `<application>`; and the effect on a real app manifest could not be verified against MIT's live build server here, only the mechanism in its source.

### Custom XML files (`xmls`)

Some libraries need an XML file in the app's resources — a layout, a `values` file, a `xml/` preferences file. List them in `aixfy.yml` as paths relative to the project directory:

```yaml
xmls:
  - 'xml/my_layout.xml'
  - 'xml/prefs.xml'
```

Each entry doubles as the Android resource path, so it must satisfy MIT's own rule for such paths (the same rule App Inventor's build server enforces): the directory must be one of `layout`, `values`, `drawable`, `mipmap`, `xml`, `color`, `menu`, `animator`, `anim` (with an optional qualifier such as `values-v21`), and the file name must start with a lowercase letter and contain only letters, digits, `-`, `+` and `_`, ending in `.xml`.

The file must exist and be well-formed UTF-8 XML — a missing file, a non-`.xml` file, a malformed file, a duplicate entry, an absolute path, or a path escaping the project directory fails the build loudly with the file named.

This is the same mechanism as MIT's `@UsesXmls` annotation: the build writes each file's contents into `component_build_infos.json` as a `"dir/name:content"` string, and App Inventor's build server writes the content to `res/<dir>/<name>` at app-build time. A copy of each file is also staged into the `.aix` at `<package>/<path>`. An empty or absent `xmls:` key changes nothing.

### Resource files (`res/`)

Put Android resource files in a `res/` directory at the project root, laid out like an Android `res/` tree:

```
res/
  layout/main.xml
  values/strings.xml
  drawable/icon.png
```

Every file must sit under one of MIT's resource directories (`layout`, `values`, `drawable`, `mipmap`, `xml`, `color`, `menu`, `animator`, `anim`, with an optional qualifier such as `values-v21`) with a file name starting with a lowercase letter — anything else fails the build with the file named. One honest limit, verified against MIT's source rather than assumed: **MIT has no way for an extension to contribute resources to an app except the `xmls` mechanism above** — there is no `resources` entry in the build info, nothing ever reads an extension's `res/` directory, and the build server merges resources only from AAR libraries. So `res/` maps onto what the build server actually reads:

- Every `*.xml` file under `res/` is embedded in `component_build_infos.json` as a `"dir/name:content"` string, exactly like an `xmls:` entry — `res/layout/main.xml` really becomes the app's `res/layout/main.xml` at app-build time. A file that is also listed in `xmls:` fails the build (it would be embedded twice); keep it in one place.
- Every non-XML file (a drawable PNG, say) is staged into the `.aix` at `<package>/res/<path>` for reference, and the build warns that it never reaches the app's `res/` or assets — there is no honest way to make a non-XML extension resource an app resource; the only MIT-blessed route for those is a resource-bearing AAR. A project with no `res/` directory builds byte-identically to before.

### App-level assets (`app_assets`)

Files that should land in the app's APK assets — not the extension's private asset area — are listed in `aixfy.yml` as paths relative to the project directory:

```yaml
app_assets:
  - 'app_assets/logo.png'
  - 'media/config.json'
```

Each entry must exist and be a file; a missing file, a directory, a duplicate entry, an absolute path, or a path escaping the project directory fails the build loudly with the file named.

One honest limit, verified against MIT's source: **MIT has no mechanism for an extension to add a top-level app asset** — the APK's `assets/<name>` files come only from the project's own `assets/` directory in the `.aia`.

What an extension *can* do is declare names in the `"assets"` array of `component_build_infos.json`, and the build server then copies the `.aix`'s `<package>/assets/<name>` into the APK at `assets/<package>/<name>`. So `app_assets:` maps onto that: each file is staged in the `.aix` at `<package>/assets/<basename>` and its base name is appended to the `"assets"` arrays of `components.json` and `component_build_infos.json`, exactly like an `assets:` entry — at runtime the file is the app's asset under the extension's package directory, `assets/<package>/<basename>`, not a top-level `assets/<basename>`.

The staged name is the base name because MIT copies extension assets into a flat directory; two entries with the same base name, or a base name already provided by `assets:`, fail the build (they would stage to the same `<package>/assets/<name>`). An empty or absent `app_assets:` key changes nothing.

### Native libraries (NDK)

Extensions can ship prebuilt native libraries (`.so` files) — for JNI code, or a vendor SDK that only ships as a `.so`. Two parts, both required:

1. **Declare them** on the component class with MIT's `@UsesNativeLibraries` annotation (it ships in the bundled `annotations.jar`, with a VS Code snippet):

```java
@UsesNativeLibraries(
    v7aLibraries = "libnativetest.so",
    v8aLibraries = "libnativetest.so",
    x86_64Libraries = "libnativetest.so")
```

Each field is a comma-separated list of `.so` file names. The annotation is MIT's own — the processor reads it and writes the file name plus an ABI suffix into the `"native"` array of `component_build_infos.json` (`-v7a`, `-v8a`, `-x8a` appended after `.so`; `libraries()` stays unsuffixed and maps to `armeabi/`). There is no x86 (32-bit) field.

2. **List the files** in `aixfy.yml`, with the ABI as the parent directory:

```yaml
native:
  jni_libs:
    - 'jni/armeabi-v7a/libnativetest.so'
    - 'jni/arm64-v8a/libnativetest.so'
    - 'jni/x86_64/libnativetest.so'
  target_abis: ['armeabi-v7a', 'arm64-v8a', 'x86_64']  # optional, default is arm64-v8a + armeabi-v7a
```

Each file is staged into the `.aix` at `files/<abi>/<name>.so` — exactly once per ABI, **STORED (uncompressed)** — which is the layout MIT's build server reads (`AttachNativeLibs` copies them into the APK's `lib/<abi>/`).

#### Validation

MIT validates nothing — a missing `.so` fails the whole app build with a generic error, and partial ABI coverage is silently accepted until `System.loadLibrary` crashes on a device. Aixfy fails the build before packaging when:

- a listed `.so` is missing, not a file, or not a `.so`
- its parent directory is not a known ABI
- its ELF machine does not match its ABI directory (an arm64 binary in `armeabi-v7a/`)
- a staged `.so` is not declared by any component's annotation for that ABI
- a declared (ABI, `.so`) has no staged file

A missing `arm64-v8a` library while other ABIs exist is a loud warning — Google Play requires 64-bit support, so an app built without it is rejected by Play.

#### Size control

A 1 MB `.so` shipped for three ABIs costs 3 MB of the 4 MB Designer limit, so native libraries are the fastest way to blow the limit. The build controls that three ways:

- only the ABIs in `target_abis` ship
- every staged `.so` is stripped (`llvm-strip --strip-all`) when a strip tool can be found — unstripped `.so` files carry debug symbols that inflate them 2–5x, and the NDK does not strip automatically on Windows, so aixfy strips explicitly on every OS (set `strip: false` under `native:` to skip it)
- the build prints a size breakdown (each `.so` per ABI before/after stripping, native total, `.aix` total against the 4 MB limit)

**The 4 MB limit applies to every extension, NDK or not**: an oversize build warns loudly naming the biggest contributors, with the native payload itemised — but the build still succeeds and the `.aix` is published, because a developer may legitimately use many libraries and end up at 5–6 MB; the Designer refuses to import an oversize extension, so the warning tells the author to shrink further if they want to import it. (Honest note: Fast's public topic/wiki document no size-control step for NDK — no stripping, no limit handling — so this is aixfy's own, built from standard NDK practice, not a copy of Fast's. The Java side can be shrunk the usual way with `R8: true`.)

#### R8 strips debug attributes

On the R8 path only (`-s`), the build runs an ASM post-pass over the shrunk jar that drops exactly `SourceFile`, `SourceDebugExtension` (SMAP), `LineNumberTable`, `LocalVariableTable` and `LocalVariableTypeTable` — R8 itself cannot be told to drop them (its `-keepattributes` exclusions are no-ops for line numbers), and the ProGuard path needs no strip (ProGuard drops them by default) and is untouched.

Measured on AdMob: `--r8` went from 2,021,862 B to 1,653,870 B.

The deliberate tradeoff: stack traces from the shipped extension lose file names and line numbers (class and method still report). The shrinker's mapping file is saved next to the `.aix` in `out/` (`out/com.example.myext-v1.0.mapping.txt` pairs with `out/com.example.myext-v1.0.aix`), so a shipped trace can be retraced with [`aixfy retrace`](#aixfy-retrace).

#### Limits, verified against MIT's source

Native libraries work in **APK/AAB builds only — there is no Companion/live-test path**: the Companion is a prebuilt APK and nothing injects extension `.so` files into it, so a component must never `System.loadLibrary` where the Companion would run it (a `static` initializer that loads the library breaks live testing).

Load by the library name without the `lib` prefix or `.so` suffix — `System.loadLibrary("nativetest")` loads `libnativetest.so` — and only call the native methods from code paths that run in the built app.

The NDK itself is **not bundled** with aixfy: install it once (`sdkmanager "ndk;30.0.16248370"`, or Android Studio's SDK Manager) and aixfy finds it via `ANDROID_NDK_HOME`, `ANDROID_HOME`/`ANDROID_SDK_ROOT`, `~/Android/Sdk`, or a stock Android Studio install (`%LOCALAPPDATA%\Android\Sdk` on Windows, `~/Library/Android/sdk` on macOS) — `aixfy doctor` reports the NDK version it found (or that none is installed) and whether `llvm-strip` and `cmake` are present. Test project: `NativeTest` (`~/workspace/aixfy-test-projects/NativeTest/`), with a real ELF `.so` per ABI built with the NDK.

### Compiling C/C++ with CMake (NDK phase 2)

Instead of shipping prebuilt `.so` files, aixfy can compile your C/C++ sources with **CMake** — the tool Google recommends for new native libraries ("if you are creating a new native library, you should use CMake"; ndk-build stays supported for existing projects but is not used here — aixfy never invokes ndk-build, never generates `Android.mk`/`Application.mk`, and never falls back to it when cmake is missing). The layout mirrors Fast's public one (`cpp/CMakeLists.txt` + sources under `cpp/`):

```yaml
native:
  compile: true          # or leave out: on exactly when cpp/CMakeLists.txt exists; false turns it off
  target_abis: ['armeabi-v7a', 'arm64-v8a', 'x86_64']  # optional, default is arm64-v8a + armeabi-v7a
  # ndk_path: '/opt/android-ndk'   # optional: an explicit NDK directory for this project
  # platform: 24                  # optional: -DANDROID_PLATFORM level (default: max(21, min_sdk))
```

```cmake
# cpp/CMakeLists.txt — minimal example
cmake_minimum_required(VERSION 3.10)
project(nativecpp)
add_library(nativecpp SHARED nativecpp.cpp)
```

Each `add_library(<name> SHARED ...)` target is built once per ABI with the NDK's `android.toolchain.cmake`, `-DANDROID_PLATFORM=android-<platform>`, `c++_static` STL, Release build, and `-Oz -flto -ffunction-sections -fdata-sections -fvisibility=hidden -Wl,--gc-sections`. The built `.so` files feed the same staging path as prebuilt ones (above): `files/<abi>/<name>.so`, stripped, size breakdown, 4 MB loud warning, and the same `@UsesNativeLibraries` cross-check. Stripping is done once at staging (`llvm-strip --strip-all`, with before/after sizes recorded) rather than at link time, so the numbers stay visible.

**16 KB ELF alignment is verified for every shipped `.so`** (compiled or prebuilt): every `PT_LOAD` segment must have `p_align >= 0x4000`, or the build fails loudly — a misaligned `.so` segfaults on 16 KB page-size devices, and Play blocks updates targeting API 35+ without 16 KB support from 1 Feb 2027.

NDK r28+ aligns 64-bit ABIs by default, but 32-bit `armeabi-v7a` still defaults to 4 KB, so aixfy passes `-Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384` explicitly for every ABI (verified live: a v7a build without them came out 0x1000 and was rejected). `armeabi` (ARMv5) can never be compiled — the NDK removed it in r17 — so it can only arrive prebuilt via `jni_libs:`.

#### Toolchain discovery, in order

`ndk_path:` in `aixfy.yml` → `ANDROID_NDK_HOME` → `ANDROID_HOME`/`ANDROID_SDK_ROOT` + `ndk/<highest version>` → aixfy's bundled-SDK location (`~/workspace/tools/android-sdk/ndk/*`) → `~/.aixfy/ndk` → `~/Android/Sdk/ndk/<highest version>` → on Windows only, `%LOCALAPPDATA%\Android\Sdk\ndk/<highest version>` (the Android Studio default) → on macOS only, `~/Library/Android/sdk/ndk/<highest version>` (the Android Studio default). **Aixfy does not bundle an NDK** (738 MB–2.2 GB per OS is not shippable in a CLI release zip) — install it once and aixfy finds it:

- Linux/macOS: `sdkmanager "ndk;30.0.16248370" "cmake;3.22.1"` (or Android Studio: SDK Manager → SDK Tools → NDK (Side by side) + CMake), then set `ANDROID_NDK_HOME` to the NDK directory, e.g. `$ANDROID_HOME/ndk/30.0.16248370`.
- Windows: same `sdkmanager` command (or Android Studio's SDK Manager), then set `ANDROID_NDK_HOME` to e.g. `%LOCALAPPDATA%\Android\Sdk\ndk\30.0.16248370`.
- Direct download (no sdkmanager): `https://dl.google.com/android/repository/android-ndk-r30-linux.zip` (`-windows.zip` / `-darwin.zip` for the other OSes); unzip it and set `ANDROID_NDK_HOME` to the extracted directory, or pass `ndk_path:` in `aixfy.yml`.

NDK r30 (30.0.16248370, the current LTS) with SDK cmake 3.22.1 is the install target. CMake needs to be 3.6+ (the NDK toolchain file's minimum); the SDK's cmake package bundles ninja, which aixfy uses as the generator (on Windows without ninja the build fails loudly instead of guessing a Visual Studio generator).

#### Validation

`compile: true` with no `cpp/CMakeLists.txt`, a `cpp/` with zero C/C++ sources, a `CMakeLists.txt` with no `add_library(<name> SHARED ...)` target, a missing NDK or cmake, a failed configure/build step, a missing `.so` for a target/ABI, or a `.so` built for the wrong ABI or misaligned — each fails the whole build with the cause named, never a silent success. A compiled `.so` and a prebuilt `.so` for the same (ABI, name) also fail loudly (list it in one place only).

#### Size control, measured on the fixture

`NativeCppTest` (`~/workspace/aixfy-test-projects/NativeCppTest/`, a real JNI extension — `computeValue(a, b)` returns `a * 1000 + b` from C++) builds to a 14,372 B `.aix` (SHA-256 `910b6cb0…b1ba09dc82b75`); its `.so` files are 5,304 / 7,064 / 6,464 B unstripped and 2,452 / 3,640 / 3,656 B after strip (native total 9,748 B, was 18,832 B); with `strip: false` the same build is 23,456 B.

#### On the phone (Android app)

The Aixfy Android app compiles C/C++ on-device: it bundles an arm64 clang/lld/llvm-strip (as native libraries, the only place Android lets an app exec from) plus a trimmed sysroot, and the CLI drives clang directly — no CMake, Ninja or NDK on the phone. Same flags as desktop (`-Oz -flto`, section GC, hidden visibility, `c++_static`, 16 KB page-size flags), same ABIs (arm64-v8a + armeabi-v7a by default, x86_64 opt-in), same staging/strip/size report. The CMakeLists subset it understands: `add_library` (SHARED/MODULE/STATIC/OBJECT), `target_sources` / `target_include_directories` / `target_compile_definitions` / `target_compile_options` / `target_link_libraries` / `target_link_options`, `include_directories`, `add_definitions`, `find_library`, `file(GLOB…)`, `set()` variables and `if(ANDROID)` blocks. Anything outside that subset (generator expressions, `add_subdirectory`, `find_package`, custom commands…) fails loudly naming the construct — build such a project on desktop, where full CMake runs. `native.platform` above 35 also needs desktop (the bundled sysroot tops out at API 35).

### AIDL sources (`.aidl` under `src/`)

Put an Android Interface Definition Language file under `src/`, next to the Java sources, with its package matching its directory — `src/com/example/myext/IMyService.aidl` with `package com.example.myext;`.

At build time Aixfy compiles it with the `aidl` tool from the Android SDK build-tools (`--lang=java`) to generated Java, which then goes through the normal javac pipeline — pre-compile pass, annotation processor, D8 — exactly like a hand-written `.java` file. The generated stub is called the usual way:

```java
IMyService service = new IMyService.Stub() {
    @Override public String greet(String name) {
        return "Hello, " + name;
    }
};
```

The generated Java lives in `.AIXFY/build/gen/aidl/` (a build intermediate, never in `src/`), and editing a `.aidl` file triggers a rebuild — the fingerprint hashes the whole `src/` tree. A broken `.aidl` file, or a missing `aidl` tool, fails the build loudly with the file named.

The tool is **not bundled** with Aixfy: install the Android SDK build-tools (`sdkmanager "build-tools;36.0.0"`, or Android Studio's SDK Manager) — aixfy finds them via `ANDROID_HOME`/`ANDROID_SDK_ROOT`, the Android Studio default SDK location (`~/Android/Sdk`, `%LOCALAPPDATA%\Android\Sdk` on Windows, `~/Library/Android/sdk` on macOS), or `aidl` on PATH. MIT's own build server has no AIDL step — this is Aixfy's own support, matching what Fast and Bolt advertise. Test project: `AidlTest` (`~/workspace/aixfy-test-projects/AidlTest/`).

### Xtend sources (`.xtend` under `src/`, `xtend: true`)

Write the component in [Xtend](https://eclipse.dev/Xtend/) — a Java dialect with type inference, string templates (`'''Hello «name»'''`), collection literals (`#["one", "two"]`), and extension methods — and set `xtend: true` in `aixfy.yml`.

No sync step is needed for the compiler: it ships bundled as the AixfyXtend driver jar (`compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar`, our own entry point — `com.riaddeveloper.aixfy.xtendcompiler` — driving Eclipse's 2.38.0 engine, rebuilt with `scripts/rebuild-aixfyxtend-jar.sh`), so an Xtend project builds offline straight after install.

A `.xtend` file under `src/`, next to the Java sources, compiles with that driver to generated Java, which then goes through the normal javac pipeline — pre-compile pass, annotation processor, D8 — exactly like a hand-written `.java` file. The generated Java keeps the source annotations (`@DesignerComponent`, `@SimpleFunction`, …), so the processor sees the component exactly as if it had been written in Java:

```xtend
package com.example.myext

import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer

@DesignerComponent(version=1, description="Greets, written in Xtend.", iconName="icon.png")
class MyExt extends AndroidNonvisibleComponent {
  new(ComponentContainer container) {
    super(container.$form())
  }

  @SimpleFunction(description="Greets a name, through Xtend.")
  def String greet(String name) {
    '''Hello «name»'''
  }
}
```

Why 2.38.0: a deliberate pin, not a hard ceiling — 2.40.0 and later moved the core artifact to groupId `org.eclipse.xtext` (Maven relocation), so a newer compiler jar exists under the new coordinates; 2.38.0 is the newest under the old `org.eclipse.xtend` coordinates, and the version aixfy is verified against. A newer Xtend needs a deliberate change, not a silent drift. The two small runtime libraries the generated code may need (`org.eclipse.xtend.lib`, `org.eclipse.xtext.xbase.lib`) resolve as ordinary compile-scope project dependencies, so they land on the compile classpath and merge into `AndroidRuntime.jar` — MIT's runtime provides neither them nor the Kotlin stdlib (the build bundles the stdlib itself). If the bundled driver jar is ever missing (a hand-trimmed install), the build falls back to the old path — the 42 Eclipse compiler jars from Maven Central, fetched once by `aixfy sync` — and `aixfy sync` skips that fetch whenever the bundled jar is present.

Two things the build does for you, because the Xtend runtime tree is heavy: **shrinking is forced on** — an unshrunk `.aix` blows past the 4 MB Designer limit (measured 4.17 MB for a two-method probe), so with `xtend: true` the build runs R8 unless you already shrink with ProGuard, and says so in the log.

Separately, on any build below API 26 the merge drops Guava's two `MethodHandle.invokeExact` hashing classes, which D8 refuses below API 26 — each drop is logged, and neither class can run below API 26 anyway. That filter lives in the general merge loop, so it applies to every build below API 26, not only Xtend ones; at API 26 and up nothing is dropped.

The generated Java lives in `.AIXFY/build/gen/xtend/` (a build intermediate, never in `src/`), and editing a `.xtend` file or toggling the flag triggers a rebuild. A `.xtend` file without `xtend: true`, a missing compiler (bundled jar gone and no sync-box jars — run `aixfy sync` first), or a broken `.xtend` file all fail the build loudly with the file named.

Honest limits: the static analyzer only reads `.java`/`.kt` sources, so its pre-build diagnostics do not apply to Xtend components (the processor still generates the real metadata from the compiled classes), and `aixfy ide` writes no Xtend editor glue — editors see neither the `.xtend` sources nor the generated Java (`.AIXFY/build/gen/xtend/` is not on any editor source path). Test project: `XtendTest` (`~/workspace/aixfy-test-projects/XtendTest/`).

### Reproducible builds

The same project builds to the same `.aix` byte for byte: timestamps inside the archive, `components.json`, and the merged jar are all pinned (to `SOURCE_DATE_EPOCH` when it is set, otherwise to 1980-01-01). Rebuild twice and the SHA-256 matches. CI checks this on every run.

## Architecture

Aixfy is a Go orchestration engine driving a custom Kotlin annotation processor, a static analyzer, and the Android toolchain (javac/kotlinc, D8, R8/ProGuard, Jetifier, desugarer). The full map — where each subsystem lives and how they fit together — is in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md). Working notes for contributors are in [AGENTS.md](AGENTS.md).

## Releasing a new version

`scripts/release.sh` builds the CLI for Windows, Linux and macOS on both x86_64 and arm64, plus an `AIXFY-arm64-android.zip` for Termux on Android phones. It names the archives exactly the way `aixfy upgrade` expects them, each with a `.sha256` file:

- `AIXFY-x86_64-windows.zip`
- `AIXFY-x86_64-linux.zip`
- `AIXFY-x86_64-apple-darwin.zip`
- `AIXFY-arm64-windows.zip`
- `AIXFY-arm64-linux.zip`
- `AIXFY-arm64-apple-darwin.zip`
- `AIXFY-arm64-android.zip`

Plus one platform-independent tools archive (`AIXFY-tools-<version>.zip` + `.sha256` + `.manifest.json`) holding the tool tree that `aixfy upgrade` updates. The script smoke-tests the zipped archives (unzips each one and runs `--version` on the Linux binary), and publishes a GitHub release.

Run `./scripts/release.sh --dry-run` first to check the archives without publishing; `--yes` skips the confirmation prompts for scripted use.

## Continuous integration

`.github/workflows/ci.yml` runs on every push and pull request to `main` (Ubuntu, Windows; macOS on release tags). It covers:

- Go build, vet and tests
- `aixfy doctor`
- a real Java extension build
- a versioned-output build
- a Kotlin extension build
- a reproducible-builds check (builds the same extension twice and compares SHA-256)
- a broken-extension build that asserts the "What went wrong" summary appears

Every `.aix` is also checked for integrity (`unzip -t`) and for a `component_build_infos.json` with a `libraries` key. The installer jobs install from `dist/` twice and build a project with the installed binary, and a `no-lfs` job proves a clone without LFS fails with a clear `git lfs pull` message.

On Ubuntu it additionally covers:

- `aixfy test` (with `--init`)
- `deps outdated`
- `aixfy add`
- `aixfy copy`
- the incremental-build skip
- `--maven` and `--gradle` builds with a real Maven Central dependency
- library relocation
- AAR repackaging
- ProGuard (`-r`) and block-image (`-b`) builds
- a per-project `java_home` build

---

## 📄 License
This project is licensed under the MIT License.

## 🙏 Acknowledgements

Aixfy stands on the work of the platforms and open-source projects it
actually uses:

- **MIT App Inventor** — the platform this tool builds for, including
  its extension format and its public annotation API
  (`@DesignerComponent`, `@SimpleFunction`, …).
- **Gradle** — dependency resolution through the Gradle Tooling API.
- **Maven Central and Google Maven** — the public repositories
  dependencies are fetched from.
- **R8 / D8, ProGuard, ASM and Kotlin** — the open-source tools that
  compile, shrink and desugar extensions.

Aixfy is written from scratch in Go. It contains no code from any
other extension builder. See [docs/COMPARISON.md](docs/COMPARISON.md)
for how it differs from the other tools in this space.
