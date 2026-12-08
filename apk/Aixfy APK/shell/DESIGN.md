# Aixfy Android shell — design notes (worker A)

The shell is the native Android UI around the Go CLI. Java only, zero
external Android libraries — everything here compiles with plain
`javac` + `android.jar` + `aapt2`. No Gradle, no androidx, no Material
Components library. That constraint shapes every choice below.

## Why no JNI C launcher, no JVM bridge

The Go CLI binary is shipped inside the APK (under `lib/` per ABI, so
the installer extracts it) and run with `Runtime.exec()` from
`nativeLibraryDir` — that is `CliBridge`'s job (worker B). There is no
C launcher and no JNI bridge because neither is needed:

- **No C launcher:** the CLI is a self-contained Go binary. Android
  already knows how to exec a native binary from the app's own
  `nativeLibraryDir`; a C wrapper would add a build step (NDK),
  a failure mode, and nothing the shell cannot do in ten lines of Java.
- **No JVM bridge:** the CLI never needs to call into a JVM directly.
  The CLI itself shells out to the Termux JDK's real `java` binary
  (javac, kotlinc, R8, the annotation processor) exactly as it does on
  desktop. The Android app is a UI + process supervisor, not a JVM host.
  Keeping the JVM out of the app process also keeps the app small and
  avoids the ART/JVM classloader tangle entirely.

## Look & feel — "very beautiful, very smooth, not heavy"

Material 3 style, recreated in XML only (the M3 library is not
available without androidx/Gradle, and pulling it in would violate
the no-external-libraries rule):

- **Palette** (`res/values/colors.xml`, dark in `values-night/`):
  built from the official logo's lavender (`#D6C9FB`).
  Light: primary deep violet `#5B3DF5`, primary container lavender
  `#E4DBFF`, surface near-white `#FDFBFF`, on-surface `#1D1B20`,
  secondary violet `#7C6CF0`, tertiary teal `#00B8A9` (used for the
  Build action's success states), error `#B3261E`, success `#1B7A3D`.
  Dark: same brand, surfaces `#141218`, primary lifts to `#D0BCFF`,
  containers deepen to `#4F378B` — M3 dark-theme inversion.
- **Shape:** cards and text fields 16dp corners, buttons 24dp
  (fully rounded), chips fully round. Shape drawables in
  `res/drawable/bg_*` — no nine-patches, no images.
- **Spacing:** 4dp base unit (`space_1` … `space_12` in `dimens.xml`).
  Screen padding 24dp, card padding 16dp, rows 12dp apart, list
  padding 16dp sides. One scale, used everywhere.
- **Type:** system sans-serif only (no bundled fonts — keeps the APK
  light). Headline 28sp medium, title 20sp medium, body 15sp with
  1.35 line spacing, label 13sp medium. Editor is 14sp monospace.
- **Motion:** one shared transition — `res/transition/fade_slide.xml`,
  220ms fade + slight rise on activity enter/exit
  (`windowEnterTransition` / `windowExitTransition` in the theme).
  No per-view animators, no shared-element choreography: the app must
  feel instant on low-end phones, and 220ms is below the threshold
  where a transition reads as a wait.
- **Elevation:** flat. Cards are distinguished by the lavender
  container colour, not shadows — cheaper to render, and it matches
  the M3 tonal-surface look. The only real elevation is the FAB.
- **Icon:** the repo-root `icon.png` (official Aixfy logo, 120×120)
  copied verbatim to `res/drawable/ic_launcher.png`; adaptive icon
  XML (`mipmap-anydpi-v26/ic_launcher.xml`) puts it on the lavender
  primary-container background. The source PNG is small; a larger
  master should replace it before release if one exists.

## Structure

- `MainActivity` — first-run setup, then home. Setup is three steps
  in one scroll: (1) all-files access, (2) notifications,
  (3) projects folder. Home is a project list (name, language chip
  read from `aixfy.yml`, relative modified time) + a `+` FAB that
  opens the create form (name / package / author / language) and
  runs `aixfy create` through `CliBridge`.
- `EditorActivity` — file tree (recursive, dirs first, `.git` /
  `.AIXFY` / `build` hidden) above a monospace editor with a
  line-number gutter kept in sync by scroll position. Save, add
  file/folder, delete (with confirm), Build button.
- `AixfyBuildService` — foreground service holding a low-importance
  "Building …" notification so Android 12+ does not kill long
  builds. It does no work itself; the terminal owns the CLI process.
- `TerminalActivity` — declared in the manifest, written by worker B.

## Deliberate deviations (read before "fixing" them)

- **ListView, not RecyclerView.** RecyclerView lives in androidx,
  which is an external library and is banned for this shell.
  Both lists (projects, file tree) are `ListView` + `BaseAdapter`
  with view recycling — fine at this list size. If androidx is ever
  allowed in, swapping the adapters to RecyclerView is mechanical.
- **Platform Material theme, not Material 3.** `Theme.Material.Light`
  + the palette and shapes above. The M3 *look* is reproduced; the
  M3 *library* is not used.
- **No `android:requestLegacyExternalStorage`, no SAF for work.**
  The projects folder must resolve to a real POSIX path
  (`ACTION_OPEN_DOCUMENT_TREE` + `DocumentsContract` mapping for
  primary storage, plus a manual path-entry fallback). SAF URIs
  cannot be passed to git or the CLI, so a tree the app cannot map
  to a path falls back to manual entry instead of silently breaking
  builds.
- **Editor caps at 1 MB and refuses binary files** (NUL sniff).
  Editing is for sources; large/generated files stay out of the
  editor rather than freezing the UI thread on load.

## Contracts with worker B (verified against the real files)

Worker B's `CliBridge.java` / `TerminalActivity.java` landed while this
shell was being written, so the call sites were checked against the
real code (not just the task text) and now compile against it:

```java
// CliBridge (worker B, real) — two forms. The listener form is the
// one MainActivity uses; the Process form is what TerminalActivity
// uses (its own file had the same `null` ambiguity — worker B fixed
// it with an explicit `(Map<String, String>) null` cast).
void CliBridge.runCli(Context ctx, String[] args, File workDir,
                      CliBridge.CliListener listener);  // fire-and-forget

interface CliBridge.CliListener {
    void onOutput(String line);  // one line, no trailing \n; background thread
    void onExit(int code);       // 0 = success; 1 if the CLI could not start
}

Process CliBridge.runCli(Context ctx, String[] args, File workDir,
                         Map<String, String> extraEnv) throws IOException;
```

```java
// TerminalActivity (worker B, real) — matches the task text exactly.
TerminalActivity.start(Context ctx, File workDir, String[] initialArgs);
// e.g. TerminalActivity.start(ctx, projectDir, new String[]{"build"});
```

`MainActivity` calls the listener form of `runCli` with
`{"create", name, "--package", pkg, "--author", author, "--language", lang}`,
`projectsDir` as the working directory. The binary must be present as
`libaixfy.so` in the native library directory, and `runCli` forces
the Termux env (`AIXFY_TERMUX_ENV=1`, `HOME`/`AIXFY_HOME` under the
app files dir). `EditorActivity` calls
`TerminalActivity.start` with `new String[]{"build"}` and starts
`AixfyBuildService` first (`AixfyBuildService.start(ctx, projectName)`).
**Open item:** nothing stops the service — `TerminalActivity` never
calls `AixfyBuildService.stop(ctx)`, so the "Building …" notification
would linger after the build exits. That call belongs in worker B's
`TerminalActivity` (when its process exits / on destroy); it is
flagged here rather than patched into another worker's file.

## Verification

- `aapt2 compile` over `res/` (proves resources + manifest references).
- `javac` against `platforms/android-36/android.jar` with the real
  `R.java` from `aapt2` — and, since worker B's files landed, against
  the real `CliBridge.java` / `TerminalActivity.java` (no stubs).
  **Always pass `-encoding UTF-8`**: this sandbox's javac defaults
  to US-ASCII and chokes on the em-dash / bullet characters in the
  source comments and the `▸`/`•` file-tree glyphs.
- Not verifiable in the sandbox: install on a device, the Settings
  all-files-access round-trip, the SAF tree → path mapping on real
  storage, notification-permission behaviour on Android 13+, the
  `libaixfy.so` CLI binary actually being present and runnable, and
  the end-to-end create → edit → build flow.

## Design + Settings round (2026-12-08, items 2 / 5 / 9 / 13 of the
## 18-item redesign list)

The demo look is now the real one: cards carry a hairline outline
instead of relying on shadow, buttons/FAB deepen while pressed
(`bg_button_primary` / `bg_button_tonal` / `bg_fab` are selectors
now), project rows show a lavender avatar with the project's
initial, the folder path is a pill, the empty state shows the logo
faded above the hint, and the home title is larger. New colours are
`aixfy_surface_container_low` and `aixfy_success_container` (both
themes); new type styles are `Text.Aixfy.HeadlineSmall`,
`Text.Aixfy.Caption` and `Text.Aixfy.SectionHeader`. Nothing new
is bundled — still zero libraries, zero images beyond the logo.

### Settings (`AppSettings.java` + `SettingsActivity.java`)

One SharedPreferences file (`aixfy_prefs`, shared with MainActivity's
projects folder). Settings and defaults:

| Setting | Default |
|---|---|
| Theme (system / light / dark) | system |
| Editor font size | 14sp (10–24) |
| Terminal font size | 13sp (10–20) |
| Tab size | 4 (2–8) |
| Auto-save | on |
| Auto-save delay | 1000ms (500–3000, 250 steps) |
| Show line numbers | on |
| Word wrap | off |
| Haptics on keys | on |
| Build output verbosity (quiet / normal / verbose) | normal |
| Default resolver (Maven / Gradle) | Maven — Gradle falls back to Maven on Android anyway |
| Projects folder | shown read-only (changed from home) |
| About | app 1.0.0, bundled CLI 1.0.0 (see `packaging/version.txt`) |

Theme is applied without AppCompat: every activity overrides
`attachBaseContext` and passes its base through
`AppSettings.wrapContext()`, which flips the night-mode bit of the
configuration for an explicit light/dark choice — the `values-night`
palette then resolves exactly as if the OS were in dark mode.
MainActivity and SettingsActivity already do this; EditorActivity
and TerminalActivity need the same one-line override (copy
MainActivity's) when their workers touch them. Theme changes
recreate the activity (SettingsActivity recreates at once;
MainActivity recreates in `onResume` when the stored theme changed).
Editor/terminal settings are read through the `AppSettings` getters
by the editor/terminal workers — the getters exist now, the
call sites belong to those rounds.

### Auto-save (`AutosaveHelper.java`)

Debounce helper, not editor logic: the editor worker creates one in
`EditorActivity.onCreate` with the code `EditText`, the
`txt_save_status` pill already in `activity_editor.xml`, and a
`Saver` that writes the file (see the hook comment at the top of
`AutosaveHelper.java` — full wiring: `attach()` in onCreate,
`markSaved()` after a manual save, `saveNow()` in `onPause`,
`detach()` in `onDestroy`). While typing it re-schedules after the
Settings delay; on success the pill shows "Saved ✓" for 1.5s, on
failure it shows the save-failed text. Disabled in Settings it is
inert — edits only mark the file dirty, exactly like today.

### Dialogs (`Dialogs.java`, item 13)

All text-input prompts go through `Dialogs.showTextInput()`: the
keyboard opens on the field, the OK button validates first and the
dialog stays open with the error on the field until the input is
good — no dismiss-then-Toast. MainActivity's manual-folder dialog
was the offender and now uses it; the create-project dialog already
validated without dismissing and now also opens the keyboard,
clears stale field errors on each attempt, and uses imeOptions
(actionNext / actionDone). All dialogs use the rounded
`Theme.Aixfy.Dialog` (`android:alertDialogTheme` in both themes,
28dp corners on a tonal surface). Known leftover, NOT mine to fix
here: EditorActivity's add-file/folder prompt still silently
swallows an invalid name (`if (name.isEmpty() || ...) return;` with
the dialog already dismissed) — the editor worker should swap it
for one `Dialogs.showTextInput` call; the helper is ready.
