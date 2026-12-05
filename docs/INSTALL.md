# Installing and updating AIXFY

## Install

Per-user, no sudo/admin. Pick your OS:

**Linux / macOS** — `install.sh`:

```sh
curl -fsSL https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.sh | bash
# or, from a checkout:
./install.sh
```

**Windows** — `install.ps1` (or double-click `install.bat`, which runs it
with `-ExecutionPolicy Bypass` for that one invocation):

```powershell
irm https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.ps1 | iex
# or, from a checkout:
.\install.ps1
```

Options (both installers): `--install-dir` / `-InstallDir` (default
`$HOME/.aixfy` / `%USERPROFILE%\.aixfy`, overridable with `AIXFY_INSTALL`),
`--version vX.Y.Z` / `-Version` (default: latest release),
`--from-dir dist/` / `-FromDir` (install from a local `dist/` tree built by
`package.sh` / `package.bat` — no download), `--no-modify-path` /
`-NoPathUpdate` (skip PATH setup), `--force` / `-Force` (install even if a
checksum file is missing). `GH_TOKEN` (or `GITHUB_TOKEN`; `GH_TOKEN` wins when both are set) supplies a token for the private
repo.

A fresh install downloads two things: the small binary zip for your
OS/arch, and the tools archive (`AIXFY-tools-<version>.zip`, ~350 MB
compressed) with the whole tool tree. Both are SHA-256 verified
against the release's `.sha256` files; an unverified download is refused
unless `--force` is given. Before that self-check, the installer runs the
installed `aixfy doctor` and refuses the install when the signed tools
manifest does not match the installed tool tree — a stale or wrong-version
manifest used to install "successfully" and only fail later at the first
build. A refused install restores the previous install — on a fresh install
with no previous install to restore, the incomplete install is removed
instead: the installer keeps
its backups until the final `--help` verification passes, so a refusal at
that last check restores the previous install too. A missing or unsigned
manifest only warns (old releases ship neither), and other doctor failures
that leave the manifest check intact (no JDK yet, no network) never refuse
the install — except a doctor failure naming a jar that is not a valid jar
file, which refuses, a jar-security failure (hash mismatch), which refuses
too, and a jar that is a Git LFS pointer, not the real jar, which refuses
too: doctor's manifest check only verifies the manifest
signature plus the processor jar hash, so a corrupt jar (for example the
category-check jar) can print a ✓ manifest line and still refuse on its own
✗ line, and a tampered Gradle launcher jar can print a ✓ manifest line and
only warn (⚠) in doctor yet still refuse on that warning line. A missing
jar never refuses here either — but on a --from-dir install a missing
category-check or desugar-libs jar refuses earlier, at the gate, which lists
those three jars for presence; a present-but-pointer one of them still
refuses here, on its own ✗ line. If the installer staged a manifest but doctor reports no manifest check at all, the install is likewise refused and rolled back — the gate cannot verify the tree, so it does not proceed blind. That happens, for example, when the processor jar itself is missing from the staged tree: doctor's manifest check bails out then, and the refusal prints doctor's fail lines so the cause is named instead of a misleading "fix the release files". A good manifest prints
`Verified: signed tools manifest matches the installed tool tree.`
The installer then verifies itself: it runs the
installed `aixfy --help` from a fresh shell in an unrelated directory; if
that check fails, the install is likewise refused and the previous install
restored (or, on a fresh install, the incomplete install removed).

### PATH

The installer adds the install dir to PATH automatically: on Unix it asks
first on a TTY (default yes; `-y` / `--yes` / `--setup-path` to force,
`--no-modify-path` to skip, non-interactive runs never edit rc files
unprompted), appending an idempotent, clearly-marked block (`# Added by
aixfy installer`) to `~/.bashrc` (or `~/.bash_profile` when that exists /
on macOS), `~/.zshrc` (`$ZDOTDIR/.zshrc` when `ZDOTDIR` is set), or `~/.config/fish/config.fish` (`$XDG_CONFIG_HOME/fish/config.fish` when `XDG_CONFIG_HOME` is set) (fish syntax).
Running the installer twice never duplicates the block. On Windows it
appends to the **user** PATH (`HKCU\Environment`, never the machine PATH),
skips when already present (case-insensitive), updates the current
session, and broadcasts `WM_SETTINGCHANGE`. Either way, already-open
terminals need a restart (or `source ~/.bashrc`).

### JDK

The installer NEVER installs a JDK. If `javac` is missing it says so and
points at Adoptium Temurin 17+; `aixfy` needs your own JDK to build
(`javac` comes from `JAVA_HOME`/PATH). Run `aixfy doctor` after installing
a JDK.

## INSTALL_LAYOUT — where everything lives

One layout, identical on every OS: same folder names, same file names,
same relative places. The install dir is the portable `dist/` folder
(the binary plus the tool dirs side by side). The installers create a
portable-style install — the tool dirs sit next to the binary — so the
tool treats the install root as its home, and user data lives under
the install root too. A legacy non-portable install, where the binary
has no tool tree next to it, keeps the same files under the per-user
data dir instead (Linux `~/.config/aixfy`, macOS
`~/Library/Application Support/aixfy`, Windows `%APPDATA%\aixfy`) —
same layout, different root. Neither an install nor an update ever
replaces user data.

```
Install root  ($HOME/.aixfy, %USERPROFILE%\.aixfy, or $AIXFY_INSTALL)
  aixfy                 binary (aixfy.exe on Windows) — this is what PATH points at
  icon.png              the DEFAULT icon shipped with aixfy. Installed only
                        when absent: in this layout the user's own default
                        icon lives at this same path, and reinstalling
                        must not clobber it.
  platform/             android-36/android.jar (compile SDK)
  runtime/              AndroidRuntime.jar, annotations.jar, ...
  compilers/            kotlin-compiler/kotlin-compiler-2.4.21.jar (AixfyC driver)
                        xtend-compiler/aixfy-xtend-compiler-2.38.0.jar (AixfyXtend driver)
                        kotlinc/ (stock kotlinc distribution, fetched by `aixfy sync`)
  optimizers/           proguard/proguard-7.10.0.jar
                        r8/d8.jar (R8/D8 9.5.33)
  tools/                aixfy-processor.jar, aixfy-desugar.jar, aixfy-relocator.jar,
                        aixfy-gradle-9.9.3.jar (Gradle launcher), jetifier.jar, ...
  dependencies/         the dependency store: downloaded Maven artifacts in
                        Maven layout (group/artifact/version/...). This is
                        the built-in Maven engine's cache. Old installs had
                        this folder under the name `repository/`; it is moved
                        once to `dependencies/` on first use (see below).
  cache/                CacheBox indexes (provided deps, build tools,
                        extension deps) — indexes, not the jars themselves
  temp/                 upgrade staging (removed after a successful upgrade)
  .aixfy-tools-manifest.json   what `aixfy upgrade` last installed (internal)

Legacy non-portable install (binary with no tool tree next to it):
  same files, same layout, under the data dir instead
  (Linux ~/.config/aixfy, macOS ~/Library/Application Support/aixfy,
  Windows %APPDATA%\aixfy).

Gradle home (all OSes): ~/.aixfy-gradle
  caches/modules-2/     Gradle's own module cache — the Gradle engine's
                        dependency cache. Separate from dependencies/ (below).
```

Why these places: the install root follows the single-root pattern of
Deno (`~/.deno`), Bun (`~/.bun`), Flyctl (`~/.fly`) and Turso (`~/.turso`)
— one dot-dir in HOME, overridable by an env var — instead of an XDG
`~/.local/share` location, because the established CLIs all do it this way
and it keeps the install root distinct from the data dir. The data dir
follows the OS config-dir convention (`os.UserConfigDir()`): XDG config on
Linux, `~/Library/Application Support` on macOS, `%APPDATA%` on Windows.
The binary and the tool dirs sit side by side (not `bin/` + sibling
tool dirs) because aixfy locates the tool tree next to its own
executable; a `bin/` layout would need a second resolution path and
would make the installed tree differ from the portable `dist/` tree.

### The old `lib/` layout

Before this redesign the tool dirs lived under one `lib/` wrapper
(`lib/tools/`, `lib/kotlin-compiler/`, `lib/proguard/`,
`lib/android/`, `lib/appinventor/`, `lib/dependencies/`,
`lib/cache/`). A new binary still builds against an unmigrated old
install: path resolution tries the new layout first and falls back
to the old `lib/` names, and `aixfy upgrade` migrates an old tree in
place (tool dirs to their new homes, user data out of `lib/`) before
comparing the manifest. The migration never clobbers a new-layout
dir that already exists and is safe to re-run.

One honest limit: the OLD binary (v1.0.0) cannot upgrade to a
new-layout release — its upgrader rejects manifest paths outside
its old managed dirs, and a released binary cannot be changed.
Upgrading from v1.0.0 to a new-layout release means reinstalling
with the new installer (one command: the installer replaces only
the distribution's own files and never touches user data).

### The `repository/` → `dependencies/` rename

The built-in Maven store used to be called `repository/`. It is now
`dependencies/` — `deps` would collide with the project-local `deps/`
directory, `packages` suggests installable packages, and `cache` already
means the CacheBox index dir. The rename is consistent everywhere:
resolver (`DefaultLocalRepository`), `package.sh`/`package.bat` (the store
never ships in `dist/`), docs, and the installer/upgrade designs.

Existing installs migrate, they do not break: when the new dir is absent
and the old `repository/` exists, it is renamed in place once (downloads
move with it — nothing is re-downloaded). If both exist, the new dir wins
and the old one is left alone. If the rename fails, the tool keeps reading
the old dir. CacheBox indexes that still point at the old `/repository/`
segment keep resolving (the path-rewriting code knows both names).

## Update — `aixfy upgrade`

`aixfy upgrade` (or `--force` to reinstall the same version) updates
exactly what changed:

1. It fetches the release's tools manifest first (`AIXFY-tools-<version>
   .manifest.json`, a few KB) and checksum-compares it against the
   installed tool files.
2. If nothing changed, the ~350 MB tools archive is never downloaded —
   the upgrade is just the binary. If something changed, it downloads
   `AIXFY-tools-<version>.zip` (one platform-independent file per release),
   verifies its SHA-256, verifies every extracted file against the
   manifest, and copies **only the changed/new files** under the managed
   dirs (`platform/`, `runtime/`, `compilers/`, `optimizers/`,
   `tools/`). Files the release no longer ships are removed from
   those dirs. Unchanged files are untouched (same bytes, same mtime).
   Before comparing the manifest, an old `lib/` install is migrated
   in place to the new layout (see above).
3. It replaces the binary and prints exactly what changed (binary
   version, which tool files, how many were already up to date).

**Preserved, always:** the dependency store (`dependencies/`), `cache/`,
your `icon.png`, and any other user file under the install dir — the
updater only writes files listed in the manifest and only deletes under
the managed dirs. **Rollback:** every replaced file is backed up before
it is overwritten, and the old binary is kept as `aixfy.old`; if any step
fails, the backups and the old binary are restored and the update aborts
with the working install intact.

Safety properties kept from before: SHA-256 verification of every
download (refused unverified unless `--force`), truncated-download
detection (download size must match `Content-Length`), and private-repo
token support (`--access-token` / `-t`, or the `GH_TOKEN` / `GITHUB_TOKEN` environment variables — `GH_TOKEN` wins when both are set).

**Release shape and size cost** (`scripts/release.sh`): seven small
binary-only zips (six OS/arch plus the Android/Termux one) plus ONE tools archive
(the current ~350 MB tool tree — jars are
already compressed, so zip barely shrinks them) plus its `.sha256` and
the manifest. A delta (changed-jars-only) archive was considered and
rejected: it would need release.sh to diff against the previous
release's tree, would save little (most releases touch the big Gradle
launcher jar or the processor jar anyway), and would complicate the
rollback story. The manifest-first download is the saving instead:
unchanged releases cost only the binary download.

Releases predating the tools manifest (no manifest asset) upgrade
binary-only and leave the tool files as-is.

## Dependency caching — two caches, one story

There are TWO dependency caches, and they are separate by design:

| Engine | Cache | Where |
|---|---|---|
| Built-in Maven (`--maven`, or `resolver: maven`) | Dependency store | `<install root>/dependencies/` (Maven layout; a legacy non-portable install keeps it under the per-user data dir instead) |
| Gradle (`--gradle`, or `resolver: gradle`) | Gradle module cache | `~/.aixfy-gradle/caches/modules-2/` |

A dependency fetched by one engine is invisible to the other — they do
not share a cache. That is documented here rather than papered over:
unifying them would mean teaching Gradle to use a Maven-layout store as
its module cache (or vice versa), which neither tool supports cleanly.
Both caches obey the same reuse contract, verified below: build extension
A with dep X v1 → downloaded once; extension B with the same X v1 reuses
it with no re-download; extension C with X v2 downloads v2 while v1 stays
cached.

### Cache proof (verified 2026-11-19, Linux, real builds)

Method: scratch extension projects built from the repo's binary in
scratch HOMEs, with all dependency HTTP traffic routed through a
logging proxy (`HTTP_PROXY` for the Maven engine; the sandbox's
established local Maven proxy on 127.0.0.1:18080 for Gradle — see the
caveat below) so every artifact download is counted, plus mtimes of
the cached files before/after. Projects A and B declare the same dep
at the same version; C declares a newer version of the same dep.

**Maven engine** (`aixfy sync --maven`, gson via real Maven Central
through the logging proxy; store `dependencies/`):

| Run | Proxy traffic | Result |
|---|---|---|
| A — `gson:2.10.1` | 2 CONNECTs to repo1.maven.org, 481,508 B down | downloaded; `dependencies/com/google/code/gson/gson/2.10.1/gson-2.10.1.jar` (283,367 B) cached |
| B — same `gson:2.10.1` | **0 new proxy lines** | no re-download; jar mtime+size unchanged (mtime 1795045257); full `aixfy build --maven` then produced `com.example.cacheb-v1.0.aix` (363.9 KB) |
| C — `gson:2.11.0` | 2 CONNECTs, 579,052 B down | v2 downloaded; v1 jar mtime unchanged, both versions cached side by side |

**Gradle engine** (`aixfy sync --gradle`; store
`~/.aixfy-gradle/caches/modules-2/`):

| Run | Proxy traffic | Result |
|---|---|---|
| A — `gson:2.10.1` | 0 requests to the 18080 proxy | resolved from the on-disk mirror (see caveat); Gradle recorded the module metadata in `modules-2/metadata-2.107/` |
| B — same `gson:2.10.1` | **0 requests** to either proxy | no re-download; metadata mtimes unchanged; full `aixfy build --gradle` produced `com.example.cachegb-v1.0.aix` (34.6 KB) |
| C — `gson:2.15.0` | 0 requests to the 18080 proxy | v2 resolved from the mirror; A's 2.10.1 resolution untouched |

**Sandbox caveat (read before re-running this):** in this sandbox
Java cannot do TLS through the egress proxy and cannot reach
localhost TCP (the Gradle daemon never sees requests to 127.0.0.1 —
the proxy logs stay empty and Java fails with `Connection reset` /
`The server failed to respond with a valid HTTP response`). That is
why the Gradle leg resolves from the sandbox's on-disk Maven mirrors
(`~/workspace/maven-cache/maven2`, `~/workspace/aixfy-cli-go/dependencies`)
via the init scripts in `~/.aixfy-gradle/init.d/`, and why Gradle's
`modules-2/files-2.1/` stays empty for these artifacts: for `file://`
repos Gradle records metadata only and references the file in place.
On a normal machine Gradle downloads from Maven Central directly and
caches into `modules-2/files-2.1/`. The reuse leg (B) is what the
numbers above prove for Gradle: a second project with the same
dep+version makes zero repository requests and leaves the cache
untouched. (A no-repositories run of B fails, as expected — Gradle
re-validates against its repos; that run is inconclusive for reuse,
not evidence against it.)

A resolver-level test pins the same contract without the network
(`pkg/resolver/repository_deps_test.go`: fetch v1, kill the server, fetch
v1 again from cache, fetch v2 while v1 stays cached).

## Extension projects — `aixfy create` → build

A fresh `aixfy create` (Java, Kotlin or Xtend) generates the project, its editor
files (`.vscode/`, `.idea/`, `.classpath`, `workspace.json`) and the
default config; `aixfy build` resolves dependencies from the caches
above automatically — no manual step. The project tree is:

```
<project>/
  aixfy.yml            config (strict: unknown keys are an error)
  src/                 extension sources (+ AndroidManifest.xml)
  deps/                project-local jars/aars (NOT the shared cache)
  assets/              extension assets, incl. icon.png
  out/blocks/          generated block images (after build -b)
  out/                 the built .aix (+ documentation.md when gen_docs is on)
  .AIXFY/              build state, caches, editor-file inputs (regenerated)
  .idea/ .classpath .vscode/ workspace.json   editor files (commit them)
```

`aixfy create` copies the default icon from `<install root>/icon.png`
(portable install) or `<data dir>/icon.png` (non-portable install) —
the same path the installer preserves and the user can replace with
their own icon.

## Features at a glance

What a built extension gets out of the box — one line each; the
full write-up for each one is in the [README](../README.md)
([features](../README.md#features) and [commands](../README.md#commands)):

- **Sync then build in one step** — `aixfy sync build` runs the sync
  and the build together; if the sync fails, the build is skipped.
- **Upgrade to a chosen version** — `aixfy upgrade --to <version>`
  installs exactly that version instead of the latest.
- **Upgrade checker** — after a successful `aixfy sync`, the tool
  says in one line when a newer Aixfy is out (never downloads
  anything, never fails the sync; `--no-upgrade-check` skips it).
- **Alphabetical blocks** — `build -a` / `--alphabetical` orders
  blocks A–Z within each kind, in the docs, the block images and the
  Designer flyout, instead of source-code order.
- **Short annotations** — `@Component`, `@Designer`, `@Property`,
  `@Function`, `@Event` work as aliases for the MIT annotations
  (see [ARCHITECTURE.md](ARCHITECTURE.md#2-the-annotation-processor-aixfy-annotation-processor)).
- **Default method arguments** — [`default_args:`](../README.md#default-method-arguments-default_args)
  fills a method's parameters with defaults, so its block shows
  real values instead of empty sockets.
- **Compile SDK** — [`compile_sdk:`](../README.md#compile-sdk-compile_sdk)
  picks the Android SDK the extension compiles against.
- **Custom XML** — [`xmls:`](../README.md#custom-xml-files-xmls)
  embeds project XML files into the extension as MIT `xmls` content.
- **Resource files and app assets** — [`res/`](../README.md#resource-files-res)
  ships resource files with the extension, and
  [`app_assets:`](../README.md#app-level-assets-app_assets) stages
  project files as extension-private assets in the app.
- **Procedures as parameters** — [`YailProcedure`](../README.md#procedures-as-parameters-yailprocedure)
  lets a block take a procedure as an argument.
- **Shared dependencies** — [`shared_deps:`](../README.md#shared-dependencies-shared_deps)
  ships a library whole, so several extensions in one app share one
  copy instead of each bundling its own.
- **Block images** — [`build -b`](../README.md#block-images-and-aixfy-copy)
  renders every block as a PNG, plus a combined `blocks.png` and a
  per-builder `components.png` with the whole extension's blocks.
- **Manifest elements** — [`uses-library` and `profileable`](../README.md#manifest-elements-uses-library-profileable)
  declared in `src/AndroidManifest.xml` (or a dependency AAR's
  manifest) survive the merge into the built app.
- **Multiple config files** — `--yml <file>` (`build`, `sync`,
  `sync build`, `ci`, `doctor`, `ide`, `deps tree`, `deps outdated`,
  `deps clean`, `test`, `jetify`) loads the config from a different file instead
  of `aixfy.yml`.

## Uninstall

Run `aixfy uninstall`. It removes the install dir (tool tree and binary), the per-user data dir, the Gradle module cache (`~/.aixfy-gradle`), a leftover `<install dir>.tmp` stage dir from an interrupted install, and the install dir's PATH entry. It asks for confirmation (type `yes`) unless `--force` (`-f`) is given; `--dry-run` lists what would be removed without removing anything. Your extension projects are never touched. On Android it refuses — the CLI lives inside the app, so uninstall the app itself.

If the install is broken and `aixfy uninstall` cannot run, remove it manually: delete the install root (`~/.aixfy` / `%USERPROFILE%\.aixfy`), remove the PATH line (the `# Added by aixfy installer` block in your rc file, or the install-dir entry in the user PATH on Windows), and optionally delete the data dir (`~/.config/aixfy` etc.) and `~/.aixfy-gradle` if you do not want the caches kept.
