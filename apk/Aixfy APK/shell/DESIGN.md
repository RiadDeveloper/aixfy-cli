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

- `MainActivity` — setup, then home. Setup is three steps
  in one scroll: (1) all-files access, (2) notifications,
  (3) projects folder. Home is a project list (name, language chip
  read from `aixfy.yml`, relative modified time) + a `+` FAB that
  opens the create form (name / package / author / language) and
  runs `aixfy create` through `CliBridge`.
- `EditorActivity` — VS Code-style editor (see the editor round
  below): collapsible file tree with rename/duplicate/move/delete,
  multi-file tabs with dirty dots + session restore, syntax
  highlighting, auto-indent + bracket auto-close/matching, an
  extra-keys row, find/replace, quick open, go to line, project
  search, word + snippet completion, undo/redo, and a Problems
  panel fed by `aixfy check` / build output. Auto-save on by
  default, manual Save kept, Build button saves first.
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
28dp corners on a tonal surface). The editor's add-file/folder
prompt was the same kind of offender and now uses it too (fixed
in the editor round below — invalid names keep the dialog open
with the error on the field).

## VS Code-like editor round (2026-12-08, items 3 / 9 / 10 / 11 of
## the 18-item redesign list)

`EditorActivity` is now a real editor, still Java-only with zero
libraries. New files (all in `shell/`): `SyntaxHighlighter.java`,
`CodeEditText.java` (EditText subclass that reports cursor moves),
`EditHistory.java` (undo/redo snapshots), `ProblemParser.java`
(`file:line` diagnostics out of CLI output), `ProblemStore.java`
(the build-output hook, see below), `CompletionHelper.java`
(word completion + MIT-annotation snippets). Layouts
`item_tab.xml` / `item_problem.xml` are new; `activity_editor.xml`
gained the tab strip, action row, find bar, Problems panel and
extra-keys row. Syntax colours are `aixfy_syntax_*` (+ current-line
/ bracket / find-match colours) in both `colors.xml` files.

- **File tree:** tap a folder to expand/collapse (▸/▾), tap a file
  to open it, long-press any entry for Rename / Duplicate / Move
  to folder / New file here / New folder here / Delete (confirm
  dialog). Creating inside a folder works through the selected
  folder, including nested paths (`util/Helper.java`). The
  add-file/folder prompt now uses `Dialogs.showTextInput()` —
  the item-13 leftover is fixed: an invalid name keeps the dialog
  open with the error on the field.
- **Tabs:** one tab per open file, dirty dot, × per tab, tap to
  switch (cursor + scroll + text kept in memory per tab, so
  switching never re-reads disk or loses edits). Open tabs +
  active tab persist in `aixfy_prefs` (`editor_open_tabs|…` /
  `editor_active_tab|…`, keyed by project path) and restore when
  the editor reopens. Closing a dirty tab (or leaving with dirty
  tabs) asks to discard first.
- **Highlighting:** pure-Java spans, debounced 250ms after typing,
  skipped above 150k chars. Java/Kotlin/Xtend share one scanner
  (keywords, strings, char literals, line/block comments, numbers,
  `@annotations`); XML gets tags/attributes/strings/comments;
  YAML gets keys/strings/comments/numbers; `.properties` /
  `.gradle` stay plain. Current-line background + matching-bracket
  highlight run on every cursor move (`CodeEditText` reports it).
- **Typing:** auto-indent copies the previous line's indent (+ one
  tab-size level after `{`); typing `{`/`(`/`[` auto-closes when
  the next char allows it; typing a closer right before an
  auto-inserted one steps over it instead of doubling it. The
  extra-keys row (`{ } ( ) [ ] ; = " ' / \ | < > : , . _`, Tab,
  arrows, Word) inserts at the cursor; Tab inserts tab-size
  spaces; arrows move the cursor a line/char; Word opens word +
  snippet completion. Completion words come from the open file;
  snippets are read from the project's generated
  `.vscode/aixfy.code-snippets` (the CLI's own file — no data
  re-authored) with `${1:default}` placeholders expanded on
  insert. Undo/redo buttons keep up to 50 snapshots (off above
  200k chars).
- **Find / navigation:** find bar with next/previous, Aa
  case-toggle, replace + replace-all (literal, case-aware); quick
  open (filterable file list); go to line; project-wide search
  (plain-text, 200 matches max, tap jumps to file+line).
- **Problems panel:** `ProblemParser` understands javac
  (`file:line[:col]: error:`), kotlinc (`e: file: (line, col):`),
  plain `file:line:` and project-level (`- …`, `ERROR: …`) lines,
  ANSI codes stripped. The editor's Check button runs
  `aixfy check` on the built .aix in `out/` and shows its output
  there; tapping a file entry opens it at that line. **Hook for
  the terminal worker:** there is no source-check CLI command,
  so live build diagnostics reach the panel through
  `ProblemStore` — `TerminalActivity` should call
  `ProblemStore.publish(workDir,
  ProblemParser.parse(collectedOutput, workDir))` when a
  build/check command exits (see `ProblemStore`'s javadoc); the
  editor subscribes in `onResume` and shows the panel. Until
  that call lands, the panel is fed by Check only.
- **Settings wired:** font size (editor + gutter), tab size (Tab
  key + auto-indent level), line numbers (gutter visibility),
  word wrap (horizontal scrolling off = wrap), theme (the same
  `attachBaseContext` override as MainActivity + recreate on
  change). Auto-save uses `AutosaveHelper` exactly per its
  javadoc: constructed in `onCreate`, `attach()` in `onCreate`,
  `markSaved()` after a manual save (and after every programmatic
  `setText`, or the helper would re-save just-loaded text),
  `saveNow()` in `onPause`, `detach()` in `onDestroy`. Default
  ON; the manual Save button stays. Build saves dirty edits
  first, so it always builds what is on screen.
- **Also in this round:** ZIP export writes
  `<parent>/<project>.zip` (hidden dirs skipped) as the backup
  path off the phone — no FileProvider, so no share sheet yet.
- **NOT done, deliberately:** full LSP / debugger / AI / minimap
  / split-screen / plugins / cloud sync (research report's OUT
  list); git UI, command palette, real code formatting (all
  later rounds, none cheap inside the editor); the extra-keys row
  in the terminal (terminal worker's file); build-result actions
  (.aix size/share — the terminal owns the build exit).
- **Not verifiable in the sandbox:** anything on a real phone —
  typing feel, highlight speed on large files, tab restore across
  process death, the Check button against a real built .aix, the
  Problems panel fed by a real build. What was verified instead:
  `aapt2 compile` + `aapt2 link` (all resources resolve), `javac`
  over every shell + termux source against android-36, `go build
  ./...`, and a JVM harness for the pure-Java helpers
  (`ProblemParser` on javac/kotlinc/check/ANSI samples,
  `CompletionHelper` against a real generated snippets file,
  `EditHistory` undo/redo) — all passing.

## VS Code-like terminal round (2026-12-08, items 4 / 6 / 7 of the
## 18-item redesign list)

`TerminalActivity` + `TerminalView` rebuilt; the old bottom
command-suggestion buttons are GONE on purpose (item 6 — the user
explicitly did not want them). New files (all in `shell/`):
`AnsiParser.java`, `NaturalLanguage.java`, `CommandCatalog.java`,
`CommandsActivity.java`. Manifest gains `CommandsActivity`; six new
strings in `strings.xml` (`terminal_*`, `commands_*`).

- **Look & feel:** the terminal surface is always dark (VS Code's
  `#1E1E1E`, input `#252526`) in both app themes. The input row is a
  prompt + input line: `~/projects/MyExt $` when under the projects
  folder, otherwise the last two path segments. The EditText cursor
  blinks natively. Echoed commands print with the prompt, e.g.
  `~/MyExt $ aixfy build`.
- **ANSI colours (`AnsiParser.java`, pure Java):** SGR colours
  (30–37 / 90–97, `38;5;n`, `38;2;r;g;b`), bold, reset; every other
  escape is stripped. Lines without ANSI keep the old keyword
  colours (error/warning/success). Progress lines that rewrite
  themselves via `\r` keep only the text after the last `\r`.
- **History / completion / keys:** per-project history (50, in
  `aixfy_prefs` under `terminal_history|<path>`), ↑/↓ recall via
  hardware keys AND the extra-keys row; Tab completes the word at
  the cursor (command names for the first word, project files after
  that — several matches complete the shared prefix and list the
  candidates). Extra-keys row mirrors the editor's
  (`Tab ↑ ↓ ← → Ctrl+C | / \ " ' ; = - _ ~ $`), haptics via Settings.
- **Stop:** toolbar Stop button + `Ctrl+C` key destroy the running
  process; the exit-code line is skipped and "Command cancelled."
  prints instead. `running` blocks a second command ("tap Stop to
  cancel it").
- **Build results:** exit prints `Exit code: N (12.3s)`. A successful
  build prints the newest `out/*.aix` with its size (4 MB warning
  when over). Build/check output is published to the editor's
  Problems panel on exit — `ProblemStore.publish(workDir,
  ProblemParser.parse(collectedOutput, workDir))`, exactly the hook
  `ProblemStore` documents; a clean run publishes an empty list.
- **Settings wired:** terminal font size (log + prompt + input),
  haptics, verbosity (verbose adds `-v`; quiet is a DISPLAY filter
  only — there is no `--quiet` CLI flag, so quiet shows error/warning
  lines live while the full output still feeds the Problems panel),
  resolver (gradle adds `--gradle` to build/sync/jetify; maven adds
  nothing — it is the default), theme (`attachBaseContext` override
  + recreate on change, like MainActivity).
- **Commands page (`CommandsActivity` + `CommandCatalog.java`):**
  all 24 visible commands in CLI help order, grouped (Project /
  Build & verify / Project tooling / System / Not available in the
  app), each with its description, most useful flags and a real
  example; searchable filter at the top. Tapping one inserts it into
  the terminal input (result back to the terminal, or pre-filled
  when opened standalone). Disabled commands (`upgrade`,
  `uninstall`, `ide`) are listed greyed with the reason. Data is
  curated from the CLI's own help text — verified against
  `aixfy --help`, `__complete` output and `runner.go`'s AddCommand
  list; the hidden `package-apk` command is deliberately absent.
- **Natural language (`NaturalLanguage.java`, pure Java, no AI, no
  network):** filler-stripped keyword phrases, most specific first.
  Prose only fires on input that is NOT a plausible CLI invocation
  (a command word followed by flags / bare args stays literal;
  "build this extension" and "check my setup" read as prose because
  of the plain-English word in the rest). Matched commands show as
  a preview (`→ aixfy build`) and run only on confirm (Run button
  or Enter on an empty line). Intents: create (+ name after
  called/named), add (+ name), build, apk, check, size, diff,
  retrace, clean, sync, doctor, test, version, help, classes, copy,
  deps tree, ci, jetify, migrate (+ rush/fast/ai2/template),
  completion, upgrade (disabled message). Bengali: বিল্ড/কম্পাইল,
  এপিকে, চেক, সাইজ, নতুন প্রজেক্ট/এক্সটেনশন, পরিষ্কার, ভার্সন,
  সাহায্য/হেল্প, আপডেট; mixed phrasing works when the keyword is
  present. No match → literal command, never guessed.
- **NOT a real PTY — the honest gap:** no interactive prompts (a
  command waiting on stdin hangs until stopped), no true cursor
  addressing (cursor moves / erase-line are stripped, `\r` is
  approximated), no job control (Ctrl+C destroys the process
  instead of SIGINT to a process group), no multi-session tabs, no
  shell (each line is one `aixfy` invocation, not a shell — `cd`,
  pipes and `&&` do not work). A real PTY needs the Termux
  terminal-view/emulator AARs, which need a Gradle build — that is
  a separate decision for the user, not taken here. Nothing above
  pretends otherwise.

## Migrate + language + logo + app-vs-desktop round (2026-12-08,
## items 3 / 16 / 17 / 12 / 9 / 18 of the 18-item redesign list)

New files (all in `shell/`): `ProjectMeta.java`, `ProjectIcon.java`,
`ProjectImport.java`. `MainActivity` gains the Migrate button +
import flow and the logo in the project row; `CliBridge` gains one
behaviour change (stdin closed, below); `CommandCatalog` gains one
example fix. `TerminalActivity` / `EditorActivity` untouched.

### Migrate — homepage ZIP import (item 3)

Home has a "Migrate a project" button under the projects-folder
pill. Tap → `ACTION_OPEN_DOCUMENT` (`application/zip`) → the ZIP is
copied to the cache, unzipped with zip-slip guards (canonical-path
check, 5,000 entries / 50 MB per file / 200 MB total caps,
`__MACOSX/` skipped), unwrapped when everything sits under one
top-level folder, detected, and imported. A failed import leaves
no half-written project (the destination is deleted; the ZIP is
untouched) and says why in a dialog, never a crash.

Formats supported — exactly these (see `ProjectImport`'s javadoc,
which is the contract):
- **Aixfy project** (`aixfy.yml` + sources under `src/`): the
  round-trip of the editor's Export ZIP, or a project zipped on a
  PC. Copied in as-is, minus `.git`, `.AIXFY`, `out`, `build`,
  `.gradle`. A project with no sources under `src/` is rejected.
- **Plain source tree** (`.java` / `.kt` / `.xtend` files, no
  `aixfy.yml`): one file must declare an extension component
  (`@DesignerComponent` / `@Component`). The importer scaffolds a
  minimal aixfy project — sources placed under `src/` by their own
  `package` declaration, plus a generated `aixfy.yml`
  (`author: 'Migrated'`, create's effective defaults),
  `src/AndroidManifest.xml`, `src/proguard-rules.pro`, `README.md`,
  `.gitignore`, `deps/.placeholder` (same contents `aixfy create`
  writes, minus the comments). `assets/`, `res/` and
  `deps/*.jar|*.aar` carry over; a lone `icon.png` at the zip root
  lands in `assets/`; non-logo assets are listed under `assets:` in
  the generated yml so the build ships them.
- **Rush / Fast / AI2 / template** (`rush.yml`, `fast.yml`, or
  `build.xml` + an `.aix` — the template/AI2 split is the CLI's own
  `pickMigrateTarget` rule): detected here, converted by the CLI
  itself — MainActivity stages the tree as the project and runs
  `aixfy migrate rush|fast|ai2|template` in place through
  `CliBridge`. No migration logic is re-implemented in Java. On a
  failed migrate the staged project is deleted and the CLI's last
  lines are shown. Nothing else is claimed: a ZIP with none of the
  above is rejected with a message naming what was found.
- Name: the component class for a source tree, else the folder name
  the ZIP unwrapped to, sanitised to a valid project name; an
  existing name gets `-2`, `-3`, …

Verified (JVM harness, 51 checks, real sample projects): aixfy
round-trip (KtBasic ZIP, wrapped and unwrapped), source-tree
scaffold, bad-ZIP rejection, zip-slip rejection, all four
legacy detections — and the real CLI builds both imported projects
(`com.example.myext-v1.0.aix`, 34.1 KB; `com.riaddeveloper.ktbasic-
v1.0.aix`, 52.3 KB), the icon ships in the `.aix`, and `aixfy check`
passes. Not verified without a phone: the picker itself, and a
Rush/Fast/AI2/template migration end to end (only a marker dir was
tested for detection — a real Rush/Fast project ZIP still needs a
phone run).

### "Unknown language" (item 16) — root cause

The old list read a `language:` key out of `aixfy.yml`. That key is
a legacy compatibility field: the build reads the language from the
source file extensions and `aixfy create` never writes the key, so
every real project showed "Unknown language". `ProjectMeta.
detectLanguage` now reads the actual sources: the language of the
component source wins (with several components, the one named after
the project, else the first in path order); with no component, the
language with the most source files wins (ties break Java, then
Kotlin, then Xtend); the `language:` key survives only as a last
resort for hand-written configs with no sources (accepting
`java` / `kotlin` / `kt` / `xtend`). Verified against PropTest
(Java), KtBasic (Kotlin), XtendTest (Xtend), MixedKtJava (two
components — Java), XtendJavaMix (Xtend), a dir named after its
Kotlin component, a yml-only config, and an empty project. Cost:
`loadProjects` walks each project's `src/` on the UI thread,
capped at 2,000 files and 512 KB read per file — fine at project
sizes, but a pathological tree would want the walk moved off the
UI thread.

### Project icon = the extension's main logo (item 17)

The logo is the icon the component declares with `iconName` —
`aixfy create` copies the default to `assets/icon.png` (verified in
`pkg/commands/create.go` and in KtBasic/PropTest). Lookup order in
`ProjectMeta.findIconFile`: `assets/icon.png`, then the file the
component source names in `iconName` (under `assets/`, else at the
project root), then any other `*.png` in `assets/`. The row shows
it as a circular bitmap in the avatar slot (`ProjectIcon.
loadCircular` — header-based downsample to the avatar size, 10 MB
cap, corrupt/truncated/non-PNG input returns null); the initial
avatar stays as the fallback, and decoded logos are cached per
project (path + modified time, 32 entries) so scrolling never
re-decodes. A corrupt `icon.png` was verified to fall back cleanly
in the harness; the circular crop itself is Android-only and was
verified by `javac` + `aapt2 link` only, not on a device.

### App vs desktop (item 12) — the full list

- **Migrate** is homepage UI, not a command (above). The CLI's
  `migrate` command still works from the terminal for an on-disk
  legacy project — it is a different entry point to the same
  conversion, not a duplicate.
- **Disabled in the app only:** `upgrade`, `uninstall`, `ide`
  (see `CliBridge.DISABLED_COMMANDS`). The terminal prints the
  in-app reason instead of running them (both the typed line and
  the natural-language preview path), and the Commands page lists
  them greyed with the reason and refuses the tap. `update` is not
  a CLI command at all — there is nothing to disable; `install`
  is the same (the tool is installed by the APK, not by a command).
- **Gradle → Maven:** the Settings summary used to say "Gradle
  falls back to Maven on Android" — overstated. The CLI falls back
  only when the Gradle launcher jar is missing/unusable; a failed
  Gradle sync does NOT silently fall back (see repo `AGENTS.md`).
  The summary now says exactly that, and the terminal keeps adding
  `--gradle` to build/sync/jetify when Gradle is chosen, so the
  CLI's own fallback warning is what the user sees.
- **No PTY, no stdin (the fix this round):** the terminal cannot
  answer interactive prompts, and until now a command that reads
  stdin hung until Stop — `retrace` with no trace file spools stdin
  to a temp file, `copy` without `--component`/`--type` asks
  "Choose a number:", and bare `aixfy` opens the interactive menu.
  `CliBridge.runCli` now closes the child's stdin right after
  start, so every one of those gets EOF at once: retrace ends with
  an empty trace instead of hanging, copy prints "Cancelled.",
  the menu prints "Input closed — exiting." `create` never reads
  stdin off a TTY (it fails loudly asking for `--package` /
  `--author`), and no in-app command pipes anything into stdin
  (there are no shell pipes), so closing it loses nothing. The one
  in-app consequence to know: `retrace` needs a trace file in the
  app — the Commands page example already shows
  `retrace crash.txt`.
- **Everything else runs the same binary the same way:** `build`,
  `check`, `apk`, `test`, `size`, `diff`, `classes`, `clean`,
  `sync`, `deps`, `ci`, `doctor`, `jetify`, `copy`, `version`,
  `completion`, `help`, `create`, `add`, `migrate` — no app-side
  differences were found in the audit. `aixfy apk` needs aapt2,
  which the app resolves via `AIXFY_AAPT2` (earlier round).

### Audit fixes (items 9 + 18, app side)

- The Commands page `create` example was `create MyExtension
  --package …` with no `--author`: typed in the terminal it failed
  (off a TTY the CLI errors asking for the author instead of
  prompting). The example now includes `--author YourName`.
- The full command list was re-verified against the real binary's
  `--help` (24 commands + `help`): the catalog matches, no dead
  entries, no missing ones. `package-apk` stays deliberately
  absent (hidden internal command).
- **CLI-side gaps found (for the CLI worker/coordinator — no Go
  code touched):** none new. The two known ones stay open and
  unchanged: (1) the Xtend build stuck at Processing and the slow
  compile (items 14/15) are CLI-side investigations, not app
  work; (2) `retrace` with no trace file reads stdin to EOF by
  design on desktop (`resolveRetraceTrace` / `spoolTraceStdin`) —
  the app now closes stdin so it cannot hang, but a genuinely
  piped trace (`adb logcat | aixfy retrace`) has no in-app
  equivalent; that would need a `--trace-file` style UI, not a
  CLI change.

### Not verifiable in the sandbox

Anything on a real phone — the picker, the Migrate button, the
logo rendering in the list, the circular crop, theme behaviour.
What was verified instead: `aapt2 compile` + `aapt2 link
--auto-add-overlay` (all resources resolve, incl. the 9 new
strings), `javac` over every shell + termux source against
android-36, `go build ./...`, and the JVM harness (51 checks) plus
two real CLI builds of imported projects — all passing.
- **Not verifiable in the sandbox:** anything on a real phone —
  typing feel, prompt/haptics, Stop killing a real build, the
  Problems panel fed by a real build, Commands tap → terminal
  prefill, theme recreate. What was verified instead:
  `aapt2 compile` + `aapt2 link --auto-add-overlay` (all resources
  resolve, incl. the 6 new strings), `javac` over every shell +
  termux source against android-36, `go build ./...`, and a JVM
  harness for the pure-Java helpers (115 checks: ANSI parsing incl.
  a real `aixfy --color doctor` sample captured under a pty,
  the intent table incl. the literal-guard cases, the catalog
  against the CLI's own command list) — all passing.

## Git integration + build result actions (2026-12-08, research
## second pass, ADD 9 + ADD 14 remainder)

New files (all in `shell/`): `GitBridge.java`, `GitActivity.java`,
`BuildStatus.java`. `MainActivity` gains a long-press menu on each
project row (Git / Terminal) and the last-build line;
`TerminalActivity` gains a Share button and records every build
result; `AndroidManifest.xml` gains `GitActivity`; 30 new strings
in `strings.xml` (`git_*`, `share_*`, `home_git`,
`home_terminal`); `item_project.xml` gains the `txt_project_build`
line. No new libraries, no new images, no FileProvider.

### Git view (ADD 9)

`GitActivity` (opened from a project's long-press menu) shows the
current branch, the changed files (`git status --porcelain`), and
the last 20 commits (`git log --oneline`), with Refresh / Commit /
Push / Pull buttons, plus Clone and Init. Commit asks for the
message through `Dialogs.showTextInput`, then runs `git add -A`
and `git commit -m`. Clone asks for the URL, derives the folder
name from it, and clones next to the project (into the projects
folder); an existing folder name is refused, and a successful
clone closes the view (home refreshes on resume).

`GitBridge` runs the `git` binary in the Termux prefix
(`<filesDir>/usr/bin/git`) -- which the phone can never install:
prefix exec is blocked on Android 10+, so there is no apt and no
git on the phone until a native-lib seam ships one the way aapt2
got one. Until then the Git view says git is unavailable. Same
shape as `CliBridge` when git IS there: Termux env,
stdin closed at once (no PTY, nothing can answer a prompt), both
streams pumped on their own threads, listener form + a blocking
`runGitSync` (waits on a lock for onExit, like
MainActivity's `runCliMigrate`). When git is missing or the
project is not a repo, the view says so plainly and keeps Init /
Clone available — never a crash. No diff viewer, no conflict
resolution (later round, as specified).

Credentials: the app never stores any. Push/pull run with
`GIT_TERMINAL_PROMPT=0`, so git fails fast instead of hanging on
a password prompt it can never answer; an auth failure
(`Authentication failed`, `terminal prompts disabled`,
`Permission denied (publickey)`, … — see
`GitBridge.isAuthFailure`) shows a dialog telling the user to put
a personal access token in the remote URL from the terminal
(`git remote set-url origin https://<token>@github.com/user/repo.git`)
and Push again. No credential helper is configured, no token is
ever written to disk by the app. The user's own git config
(name/email/remote) is left alone — only the prompt is disabled.

### Build result actions + last-build status (ADD 14 remainder)

- **Last-build status (`BuildStatus.java`):** one
  SharedPreferences entry per project in the shared `aixfy_prefs`
  file, `last_build|<absolute path>` =
  `ok|<millis>|<aix name>|<bytes>` or `fail|<millis>`. The
  terminal records it when a build exits (success with the .aix,
  failure otherwise; a cancelled build records nothing, so the
  previous result stays). Home reads it in `loadProjects` and
  shows the line under the project name — `Built 12:04 ✓ · 52.3 KB`
  in green, `Build failed · 12:04` in red, hidden when the project
  never built in-app. Parsing/formatting are pure Java.
- **Share:** the terminal has a Share .aix button next to Build,
  enabled once a built .aix exists — from this session's build, or
  from a previous session's record when the file is still in
  `out/`. There is no FileProvider in the app (adding one would
  mean a new manifest provider), and a raw `file://` URI cannot be
  handed to another app on Android 7+, so Share copies the .aix to
  `Downloads/Aixfy/<name>.aix` and shows a dialog with the path
  and a Copy-path button; the user shares it from any Files app.
  The project's `out/` copy is never moved or deleted. When the
  recorded file is gone (cleaned, renamed), Share re-finds the
  newest `out/*.aix` instead of failing.

### Not verifiable in the sandbox

Anything on a real phone — the Git view against a real repo, a
real push/pull (incl. the auth-failure dialog), clone over the
network, the Share copy landing in Downloads, the build line on
the home list. What was verified instead: `aapt2 compile` +
`aapt2 link --auto-add-overlay` (all resources resolve, incl. the
30 new strings), `javac` over every shell + termux source against
android-36, `go build ./...`, and a JVM harness (42 checks:
porcelain/log parsing incl. real `git status`/`git log` output
from a scratch repo, auth-failure detection, clone-name
derivation, `isRepo` incl. nested dirs, build-status
parse/format/byte formatting) — all passing.
