# aixfy-cli-go — working notes

## Inspect tools: broken entries are errors, shadows apart (2027-01-02)

- Autonomous review found six more inspect holes, all in
  pkg/commands/inspect.go. (1) Malformed embedded
  components.json / component_build_infos.json was skipped,
  so a broken file read as "no extensions" / "adds no
  permissions"; both now error naming the file, and the
  diff/info/report callers no longer swallow that error.
  (2) zipEntries skipped entries it could not open or read,
  so a damaged entry read as empty; it now errors. A name
  repeated with different text contents also errors (zip
  readers disagree which copy wins); identical copies count
  once. (3) `aia diff` compared asset counts only, missing
  a same-count swap; it now lists added/removed asset names.
  (4) `aia info` / `aix info` ignored the Stat error and
  could panic on a nil FileInfo; fileSize returns the error.
  (5) Shadow blocks were not counted at all. They are
  Blockly default-value placeholders, not placed logic, so
  they are counted apart (info/blocks/report/diff show
  "shadow block(s)") instead of inflating the block total.
  (6) Equal block counts printed in map order; ties now
  break by name. No build output change, no
  PipelineLogicVersion bump. Tests:
  TestInspectMalformedJSONIsAnError,
  TestZipEntriesDuplicateAndDamagedEntries,
  TestAssetDiffSeesSameCountSwap, TestShadowBlocksCountedApart,
  TestSortedBlockTypesTieBreaksByName,
  TestFileSizeMissingFileIsAnError. Sandbox proof only;
  phone verdict pending.

## Inspect tools read less, answer honestly (2027-01-01)

- Autonomous review of the new inspect commands found four
  holes. (1) `zipEntries` read EVERY entry up to 32 MB into
  memory — media assets and bundled jars included — though
  only .scm/.bky/.json/.properties are ever read back; a
  project with big assets could exhaust a phone. Now only
  those text entries are read, capped with LimitReader.
  (2) `aix info` paired minSdk by list position; the two
  files do not promise the same component order, so it now
  matches by type. (3) A broken file was reported as "no
  extensions" / "adds no permissions" — `aiaExtensionVersions`
  and `aixBuildInfos` now return the error. (4) `aia diff`
  printed in map order, missed same-count component/block
  swaps and asset changes, and printed nothing when equal;
  now sorted, compares the lists, and says plainly when
  there is no difference. No build output change, no
  PipelineLogicVersion bump. Tests:
  TestInspectBadFileIsAnErrorNotEmpty,
  TestZipEntriesSkipsBinaryAssets; real binary smoke on a
  fixture .aia. Sandbox proof only; phone verdict pending.

## Inspect tools: aia/aix/report (2026-12-31)

- Ten new commands from community/Google/MIT research: the
  recurring walls are an extension update not taking effect
  inside a project, an import failing with "null", and a
  minSdk nobody can see. `aixfy aia info|screens|blocks|
  extensions|diff` reads a project file (screens, component
  tree, block counts, the extension versions really inside
  assets/external_comps, export-to-export changes);
  `aixfy aix info|blocks|permissions|manifest` reads an
  extension file (version, minSdk, every block, permissions
  with plain Play notes, build-info entries); `aixfy report`
  writes a markdown report of either. Pure Go zip/JSON/XML
  reading in pkg/commands/inspect.go, no build output change,
  no PipelineLogicVersion bump. Subcommands must clear the
  proposalCmd group id or cobra panics. Tests:
  TestParseAiaAndExtensions, TestAixBuildInfos; real .aia and
  fixture .aix run by hand. Sandbox proof only; phone verdict
  pending.

## Heal never repoints other refs; publish checks visibility (2026-12-31)

- Autonomous review found two Git safety holes. (1)
  `recoverRefHash` fell back to the HEAD reflog for ANY
  truncated ref, so a cut-short write on another branch, a
  tag or a tracking ref silently repointed it at the current
  commit and orphaned its real tip; and the current branch
  checked the tracking ref before the reflog, rewinding
  unpushed commits to origin. Now: packed-refs, the ref's own
  reflog, the HEAD reflog only for the branch HEAD is on,
  then tracking. A ref with no record of its own is removed,
  never guessed. (2) Publish reuse on 422 never checked the
  existing repository's visibility, so a private project
  could push into a same-named public repository with no
  warning. `githubExistingRepo` now compares `private` with
  what was asked and refuses plainly on a mismatch (nothing
  pushed, origin untouched); unknown visibility is not
  reused either. Tests: TestHealNeverRepointsOtherRefsAtHead,
  TestCreateRepoRefusesVisibilityMismatch. Sandbox proof
  only; phone verdict pending.

## Pull never overwrites local work silently (2026-12-30)

- Autonomous review found two holes in the new pullSafe.
  (1) First pull into a project with no commit yet adopted
  GitHub's branch with plain writes and no check, so a local
  file at the same path was silently overwritten (staged
  work dropped too). `checkAdoptConflicts` now refuses,
  naming the files, when a local file on disk or staged
  differs from GitHub's version; an identical local file
  adopts cleanly and unrelated local files stay.
  (2) A clean merge checked the author only after writing
  the merged files, so a missing author left merged files
  looking uncommitted and the next Sync refused them. The
  author check now runs before anything is written
  (conflict merges still need no author). Tests:
  TestPullSafeAdoptRefusesOverwrite,
  TestPullSafeMergeNoAuthorWritesNothing. Sandbox proof
  only; phone verdict pending.

## Sync merges diverged histories (2026-12-29)

- Phone: push stopped with "both moved in different
  directions, tap Sync first", then Sync could not fix it
  and a raw "reference not found" appeared. go-git's Pull
  only fast-forwards, so diverged branches had nowhere to
  go. `pullSafe` (pkg/commands/git_merge.go) replaces it:
  list the remote first (empty repo / missing branch gets a
  plain "tap Push first", stale tracking ref removed),
  fetchSafe, tracking ref written plain to the real remote
  hash, fast-forward by hand when behind, already-up-to-date
  when ahead, otherwise a three-way merge by hand (merge
  base, per-path ours/theirs/base, plain writes). A clean
  merge becomes a two-parent merge commit, so the push in
  Sync lands. A conflict writes markers into the named
  files, records MERGE_HEAD, and the error names the files
  and the resolve-commit-Sync steps; the commit command
  (and manualCommit) then parents on both histories and
  clears MERGE_HEAD. Uncommitted work on a touched path
  stops the merge before anything is written. gitFail never
  shows raw "reference not found". Tests: diverged merge +
  push, conflict + resolve + push, missing remote branch,
  tracking heal + fast-forward, all against a local bare
  remote. Sandbox proof only; phone verdict pending.

## Theme switch crash + Git only inside a project (2026-12-29)

- Phone: switching to dark mode crashed the app. uiMode was not in
  configChanges, so a system dark/light toggle destroyed every
  screen at once (editor, terminal and all), and the in-app theme
  change called recreate() synchronously inside onResume/dialog
  clicks, then kept touching the dying screen. Now uiMode is in
  configChanges for all 8 activities; onConfigurationChanged
  recreates once, posted to the next frame, only when the night
  bit really changed (AppSettings.onUiModeChanged/safeRecreate,
  guards finishing/destroyed, dismisses the toast first).
  recreateIfThemeChanged returns true and callers stop. A damaged
  theme preference or a failed colour lookup can no longer crash
  launch. Sandbox: aapt2 + shell javac clean; phone verdict pending.
- Git lives inside a project only (user order): bottom nav is Home
  and Settings, no Clone Repo button, no GitHub overflow item, no
  long-press Git on Home; the whole Home clone dialog is deleted.
  Clone/My Repositories stay in the project Git screen overflow,
  account connection in Settings. Project Git screen: project name
  title, repository card (owner/name from the remote, Connected /
  Local only / Not a repository, "Push goes to origin / branch",
  New branch), branch card, changed files, commit/push/pull/sync,
  publish/init when there is no repository. No profile load in
  project mode; fetchAccount runs only on the account screen.
- `git status`/`git branch` now name the unborn branch before the
  first commit (currentBranchName reads the HEAD symbolic ref).
  Whole flow proven in the sandbox against a local bare remote:
  init, status, commit, remote, push, change/delete/new status,
  commit, push, branch-create, push, checkout, clone, pull.
  No real GitHub test repository was created (cannot delete it
  afterwards); publish-to-GitHub itself is unchanged code.

## GitHub API: dropped requests retry quietly (2026-12-27)

- Phone: My Repositories died with the raw
  `Get "https://api.github.com/user/repos?...": unexpected EOF`.
  Every GitHub API call now retries a temporary failure —
  unexpected EOF, connection reset/aborted/refused, timeout,
  temporary DNS, GitHub 500/502/503/504 — three tries in all,
  500 ms then 1.5 s between them (a short Retry-After wins).
  Go side is one helper, `githubRequest`
  (pkg/commands/github_http.go): account/repos GET, create
  repo, OAuth device/poll/refresh, release lookup, and the
  small upgrade downloads. The request is rebuilt each try,
  so bodies are resent whole; a create whose answer was lost
  lands on the 422-reuse path, never a second repository.
  401 still refreshes and retries once with the callers;
  401/403/404/422/429 are never retried here. The sync-time
  upgrade check passes attempts=1 (its shared deadline rule).
  Archive downloads keep their own whole-transfer retry.
- After the retries the user sees one clean sentence ("could
  not reach GitHub…", "GitHub is having trouble right now…"),
  never the raw transport error; gitFail maps EOF/reset/
  timeout the same way and no longer prints Detail for
  network or certificate failures.
- App side mirrors it: GitActivity apiGet/PATCH retry the
  same way with clean messages (401 says sign in again),
  My Repositories keeps its Retry button (now also over a
  stale list after a failed refresh), and the editor's
  repository picker (GitBridge) stays open with a clean
  error + Retry instead of dismissing into the raw CLI error.
- Tests: hijack-dropped connections (EOF), timeout, 5xx,
  final-status no-retry, body resend + 422 reuse, cert
  no-retry; shell javac clean. Sandbox proof only; phone
  verdict pending.

## Push landed but reported failed: tracking-ref flock (2026-12-27)

- Phone: publish created RiadDeveloper/Fast, Initial commit
  and every file were on GitHub, yet the app showed
  "repository created and connected, but push failed:
  function not implemented". Root cause: go-git sends the
  pack first, then updates refs/remotes/origin/<branch>
  under flock, which shared-storage FUSE refuses (ENOSYS).
  The push had succeeded; only the local tracking ref died.
- `pushSafe` (pkg/commands/git_push.go) now owns every push:
  on a storage refusal it asks the remote whether the branch
  already points at HEAD — if yes, write the tracking ref
  plain and report success; if no, push from a temp copy of
  .git (flock works app-private) and write the tracking ref
  back plain. Already-up-to-date also heals a missing
  tracking ref. `fetchSafe` does the same for fetch/pull
  (tracking refs written plain only when the commit objects
  really arrived).
- Publish retry never creates a second repository: origin
  already pointing at <user>/<name> is reused
  (reusableOrigin), and a 422 from create falls back to
  GET /repos/<user>/<name> and connects to the existing
  repo. setOriginRemote/setRemotePlain finish config writes
  by hand. finishSwitchByHand writes HEAD/branch refs plain
  instead of SetReference (same flock).
- Follow-up same day: next push died with raw
  "non-fast-forward update refs/heads/main". pushSafe now
  checks the remote branch before pushing
  (checkRemoteBeforePush): equal heals tracking and says up
  to date; remote ahead/diverged fetches its objects, writes
  tracking plain to the real remote hash, and stops with the
  Sync (Pull + Push) path in plain words; a raw
  non-fast-forward from the push itself is translated the
  same way. Every successful push also writes tracking +
  branch upstream plain (ensureTracking), so a first publish
  leaves the branch properly connected.
- Tests fake the refusal via gitPushOnce/gitFetchOnce seams
  against a local bare remote: refusal after landing,
  refusal before landing (temp-copy retry), repeat push
  healing, behind, diverged, raw-NFF translation, fetch
  refusal, 422 reuse, origin reuse. Sandbox proof only;
  phone verdict pending.

## GitHub token expiry: refresh token kept (2026-12-27)

- Phone: signed in, next day Create repository died with
  "GitHub API error 401". Root cause: new OAuth apps issue
  access tokens that expire after eight hours, and the device
  login discarded the refresh token GitHub returned. Scope was
  never the problem (`repo` is right; missing scope is 403).
- Login now asks `repo offline_access` and prints a REFRESH
  line after TOKEN; the app stores the refresh token
  Keystore-encrypted beside the access token plus its expiry.
  `currentGitToken` (git_refresh.go) refreshes proactively at
  expiry; create-repo and the API GET refresh-and-retry once
  on 401. Rotated pairs print on TOKEN/REFRESH lines only with
  AIXFY_GIT_TOKEN_CAPTURE=1 (app git runs; CliBridge intercepts
  and stores, never displays). Terminal and build box strip the
  capture flag so tokens never reach the screen; there the
  refresh is in-process only.
- A saved sign-in that still cannot refresh (pre-refresh token,
  revoked) prints an AUTH-EXPIRED marker; the Git page turns it
  into a sign-in dialog instead of the raw error. The user's
  current phone token is such an old one: one fresh sign-in
  after this release, then it stays connected.

## Shrink safety net + step speed (2026-12-27)

- Consumer keep rules are collected BY DEFAULT now
  (collect_rules default true; explicit false opts out):
  AAR proguard.txt plus plain-jar META-INF/proguard/*.pro
  for compile/runtime scope. Before, collect_rules defaulted
  off, so Gson/OkHttp-style reflection keeps never arrived.
- Generic safety keeps in gatherProguardRules
  (pkg/commands/shrink_safety.go): native methods,
  Serializable members, Parcelable CREATOR, View
  (Context, AttributeSet) constructors, JavascriptInterface,
  Gson/Jackson/Moshi field annotations when present,
  Signature/InnerClasses/EnclosingMethod only when a
  reflection-heavy library is merged, ServiceLoader
  providers kept exact.
- META-INF/services was dropped by the merge entirely
  (ServiceLoader found nothing even unshrunk). Now merged
  across jars (unique providers, sorted), author
  src/META-INF/services packed into sources.jar, snapshot +
  restore across both shrinkers.
- Post-shrink verification: every exactly-kept class that
  went in must come out under its original name, else the
  build fails naming them (verifyShrunkJar). Cache hits skip
  it (verified when stored).
- ProGuard gets the R8 classpath trim too (DepCold sandbox:
  proguard 12.65s -> 10.31s). R8 JVM flags re-measured on a
  big jar: TieredStopAtLevel=1 + SerialGC still fastest
  (20.0s vs ParallelGC 21.3s, default tiered 67.1s);
  --pg-compat vs full mode 20.0 vs 19.2s, kept pg-compat
  for output stability. PipelineLogicVersion 1 -> 2.
- Plain-build pins unchanged (KtBasic 792631e7, XtendTest
  568cd1b3, PropTest ab9a96fe); shrink builds keep more
  classes where consumer/safety rules apply (DepTest R8
  64 -> 238 classes, .aix 512 -> 643 KB) — the accuracy
  trade the user ordered. Sandbox numbers, not phone proof.

## Git healing + VS Code publish flow (2026-12-26)

- Phone toasts "ref file is empty" and "function not
  implemented" on Home. `healGitDir` (pkg/commands/git_heal.go)
  runs on every gitOpen: empty/garbage loose refs are restored
  from packed-refs, origin tracking or reflog (else removed),
  empty HEAD points at main, missing HEAD branch ref restored,
  stale ref locks cleared. Status/add/commit/pull/unstage/
  discard/init/branch-create all fall back to plain-write
  by-hand paths on storage refusal; gitFail never shows the
  raw ENOSYS/empty-ref text.
- Publish is one tap like VS Code: no .git means init, no
  commit or dirty work means stage-all + commit automatically
  (ensurePublishReady, .gitignore defaults written), then
  create repo (name + private/public in the app) and push.
  Changed summary shows changed/new/deleted counts; Discard
  is labelled Replace / Revert and always in the file menu,
  deleted files come back. Real-GitHub test repo was NOT
  created: gh token lacks delete_repo scope, so cleanup could
  not be guaranteed; flow proven against a local bare remote.

## Delete, branch switch, change marks (2026-12-26)

- Big-project delete froze the app and Android killed it: the
  editor deleted on the UI thread, and Home's recursive delete
  resolved the canonical path of every file on shared storage.
  Now `FileIo.deleteTreeFast`: iterative walk (only folders pay
  the symlink check), parallel file delete, folders deepest
  first, live done/total progress, cancel between items. Home
  and editor first rename the target to a hidden
  `.aixfy-deleting-…` sibling (instant, leaves the list/tree,
  cancel renames the rest back); Home finishes leftovers from
  a killed delete quietly on scan.
- Branch switch died with "function not implemented" on shared
  storage (go-git chmod/symlink refused by FUSE, HEAD already
  moved). `switchBranch` (pkg/commands/git_checkout.go)
  pre-checks dirty conflicts, tries go-git, and on a storage
  refusal or go-git's blanket unstaged-changes refusal finishes
  by hand: plain writes/deletes, rebuilt index (staged work
  that rides along survives), HEAD symbolic. Remote-only
  branches are created locally.
- Change visibility: explorer files carry M/A/D/U in colour,
  folders show a changed count, branch line shows the total;
  Home cards show uncommitted count or "All changes
  committed"; Source Control rows show file name over folder.
  Untracked is U (info), not A.

## Phone fixes: repacked jars, downloads, typing (2026-12-26)

- Repacked bundled jars (solid XZ payload) have different bytes
  than the published jar, so their shipped .sha1 sidecars fail
  verification and offline Xtend builds died. Setup rewrites the
  sidecars after extraction (BundleExtract.fixChecksumSidecars)
  and the resolver repairs them on sight for a valid bundled zip
  (repairRepackedSidecars), which also heals already-installed
  phones. Do not remove either half.
- Downloads: 16 workers, google-only groups skip Central in the
  POM/artifact/sources walks too (remoteReposFor), checksum memo
  seeded .sha1 for Central/Google. Resolving prints no per-root
  lines; the tracker line carries library i/N.
- Terminal input is TYPE_NULL raw keys; composing text is
  buffered and only committed text reaches the PTY. Forwarding
  composing diffs garbled typing on OEM keyboards. Editor:
  word wrap default on, gutter mirrors visual (wrapped) lines,
  visible-password input type against autocorrect, undo
  snapshots coalesced per typing burst.

## Build lock: stale clears itself (2026-12-26)

- Phone: build refused with "delete .AIXFY/build.lock if that
  process crashed". The owner was dead but its PID had been
  reused; on Android the new owner is usually another app, so
  signal 0 answers EPERM, which pidLiveness used to report as
  unknown and the 24h age rule kept the lock held. Now every
  pid lock (build, upgrade, store-clean, build markers) writes
  a third line with the owner's /proc start time
  (`lockContent`); `lockIsStale` treats a live PID with a
  different start time, a zombie, a foreign (EPERM) owner on
  Android, or an old-format lock whose PID now belongs to a
  non-CLI process on Android as stale and removes it itself.
  A truly live owner still refuses, with a wait message; the
  user is never told to delete a lock file.

## Install layout (redesigned 2026-11-23, Phase 2)

The install root holds the tool tree at its top level — no `lib/`
wrapper anymore. Same layout on every OS, and the repo mirrors the
installed tree exactly:

- `platform/android-36/android.jar` — the bundled compile SDK
  (Android 35 was removed the same round; an explicit
  `compile_sdk: 35` fails loudly naming 36 as the fix).
- `runtime/` — the 82 MIT jars (`AndroidRuntime.jar`,
  `annotations.jar`, ...).
- `compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar` (AixfyC
  driver only, signed) + `compilers/kotlin-compiler/engine/*.jar`
  (the nine unsigned upstream JetBrains engine jars),
  `compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar`
  (AixfyXtend driver only, signed) +
  `compilers/xtend-compiler/xtend-engine-2.38.0.jar` (unsigned
  merged Eclipse engine) — split 2026-12-16, see
  docs/jar-security.md; `compilers/kotlinc/2.4.21/lib/kotlin-stdlib.jar`
  (the Kotlin runtime, bundled since item 8 of the 2026-12-10
  speed round so no build ever downloads the stdlib — the stock
  compiler jars themselves are still NOT in the repo; a
  runtime-only lib dir must never count as a compiler, see
  `kotlinLibDirHasCompiler` in `pkg/services/lib_service.go`).
- Cross-project resolution snapshot cache (2026-12-23,
  `pkg/commands/resolution_cache.go`): the box + last_sync.json
  are per-project, so a new project with already-resolved
  libraries used to re-launch embedded Gradle just to re-derive
  the same result. After a successful project sync the exact
  resolved set is recorded under
  `dependencies/.aixfy-resolutions/<sha256>.json`, keyed by
  roots+scopes, excludes, repositories, resolver, noSources.
  A later sync with the same key and every artifact file still
  on disk at its recorded size populates the box from the
  snapshot — no Gradle, no download, no resolver switch.
  Dynamic roots (1.+, ranges, SNAPSHOT) and `--force` always
  re-resolve for real.
- `compilers/common-runtime/` (2026-12-23) — same read-only
  Maven-layout bundled closure for the common libraries most
  projects declare: okhttp 4.12.0 (+ okio 3.6.0, kotlin-stdlib
  jdk7/jdk8/common at BOTH 1.8.21 and 1.9.10 — the resolver
  walks every POM version before dedup, so a missing superseded
  POM breaks the offline walk) and gson 2.10.1 (+ gson-parent
  POM). Roots in `bundledRootCoords` (`pkg/commands/deps.go`);
  a project whose roots are only bundled coordinates (e.g.
  kotlin-stdlib + okhttp, the phone report that prompted this)
  syncs offline with no Gradle launch and no download. Any
  other version keeps the configured resolver. Ships
  automatically: packaging copies the whole `compilers/` tree.
- `compilers/xtend-runtime/` + `compilers/kotlin-runtime/` —
  read-only Maven-layout bundled closures (Xtend runtime pair
  + transitives; kotlin-stdlib at the bundled version +
  org.jetbrains:annotations 13.0, jar/pom/sha1 copied from
  the store, byte-identical to Central). A sync whose roots
  are ONLY bundled coordinates (`onlyBundledRoots` in
  `pkg/commands/deps.go` — default Xtend project, or a Kotlin
  project still declaring the bundled stdlib by hand, compile
  or provided scope) resolves offline through the built-in
  Maven engine: no Gradle spawn, no download, broken bundle
  fails loudly as an incomplete install. Mixed projects
  verify the bundle first (`verifyBundledClosure`) and the
  Gradle script lists both trees as file repos before any
  remote. Resolver side: `bundledRepos` list in
  `pkg/resolver/resolver.go` (probe by store parent, or
  `AddBundledRepository` from the file service).
- `optimizers/proguard/proguard-7.10.0.jar`,
  `optimizers/r8/d8.jar` (R8/D8 9.5.33).
- `tools/` — processor, desugar, relocator, Gradle launcher,
  jetifier, asm, rt, desugar libs.
- `dependencies/` (Maven store, user data), `cache/` (CacheBox
  indexes, user data), `temp/`, `.aixfy-tools-manifest.json` — also
  at the install root. Portable and legacy non-portable installs
  now have the SAME layout (the old lib/ split is gone).

Backward compat, all in `pkg/services/file_service.go`
(`legacyToolSubpath`, `ResolveLibPath`/`ResolveFilePath`,
`toolRoot`, `isToolTreeDir`): the new layout resolves first, the
old `lib/` layout is a fallback, so a new binary still builds
against an unmigrated old install. Two resolver rules that bit
during the redesign — do not re-break them:
- A candidate root only counts when it actually holds a tool tree
  (`isToolTreeDir`): any of `platform/`/`runtime/`/`compilers/`/
  `optimizers/`, the processor jar under `tools/` (a bare `tools/`
  dir alone is NOT a marker), or the old `lib/` wrapper. Without
  the gate, a user-data dir under the data dir
  (`~/.aixfy/cache`) shadows the project's own `lib/` tree for
  the same names. User-data dirs (`dependencies/`, `cache/`) never
  mark a tree.
- Callers pass slash-joined single strings
  (`"platform/android-36/android.jar"`); `ResolveLibPath`
  flattens them into segments BEFORE the layout translation
  switches on the first segment, or the fallback never matches.
`pkg/services/lib_service.go` `adjustArtifactPaths` translates
old CacheBox index segments to new names (incl. `tools/d8.jar` →
`optimizers/r8/`); `pkg/resolver/repository.go`
`DefaultLocalRepository` mirrors the new/old detection for the
store. `pkg/commands/upgrade_tools.go`: `managedToolDirs` is the
five new dirs; `migrateOldLayout` moves an old tree in place
before the manifest comparison (never clobbers an existing new
home, idempotent, user data moves out of `lib/` too, `lib/`
removed when empty). Honest limit (documented in INSTALL.md):
the OLD binary (v1.0.0) cannot upgrade to a new-layout release —
its upgrader rejects manifest paths outside its old managed dirs;
that upgrade means reinstalling with the new installer.
`pkg/commands/upgrade.go` recomputes the lib root after the
migration. Tests: `TestResolveLibPathNewLayout`,
`TestResolveLibPathNewLayoutWinsOverOld` (services),
`TestMigrateOldLayout` + legacy-top-level + never-clobbers
(commands). Fixtures that still pin the OLD layout on purpose:
`fakeKotlincLib` (`lib/compilers/kotlinc/`), the desugar test's
`lib/tools` symlink, `TestResolveLibPath`/`TestAdjustArtifactPaths`
(`tmpDir/lib`), `TestInstallLibRoot` (cwd `lib/`), the
aarrename fixture (`lib/appinventor/`).

## Pipeline logic version, not binary hash (2026-12-23)

The build fingerprint and every phase-output cache (R8,
ProGuard, dex, strip, classpath trim, trim-refs, kotlin-ref)
key on `buildstate.PipelineLogicVersion`, NOT the aixfy
binary's hash. Binary-hash keying meant every replace release
invalidated everything: an unchanged project's first build
after an app update re-ran all phases and re-shrank
byte-identical inputs (phone: compile cache reused, then
Shrink "Still working (45s elapsed)"). Now that build is a
fingerprint skip, or a phase-cache hit when the .aix is gone.
**Bump PipelineLogicVersion whenever a Go change can alter
build output or a cached phase result** (merge/relocation,
keep rules, shrinker/dex flags, strip/restore, trim,
packaging); when in doubt bump — it costs one full rebuild.
ProGuard got its output cache the same round
(`pkg/commands/proguard_cache.go`, R8-cache machinery shared).

## Reinstall survival: project-local mirrors (2026-12-23 evening)

The dependency store, resolution snapshots, embedded Gradle
home and every phase cache live in app-private storage on
Android. Update-over preserves them; uninstall/reinstall (how
a replace release often gets installed) wipes them all, while
the project in shared storage keeps `.AIXFY/`. Phone proof:
AdMob first build after reinstall re-ran embedded Gradle
(distribution re-extract + 116 files re-downloaded) and Shrink
53.46s on byte-identical inputs. Fixes, do not regress:
- Project-local resolution snapshot
  (`.AIXFY/resolution-snapshot.json`, recorded on every
  successful sync; seeded from box + last_sync match for
  projects synced before it existed). A sync whose shared
  snapshot misses restores the exact recorded artifact set by
  direct parallel download — no Gradle launch, no distribution
  prepare, no metadata re-walk (`restoreProjectResolution`).
- Phase caches (R8, ProGuard, dex, compile, classpath trim)
  store + look up in BOTH the shared cache and a project
  mirror `.AIXFY/cache/<name>` (`phaseCacheDirs`). Keys are
  content hashes, so a mirror hit is as sound as a shared hit.
- Legacy binary-keyed cache entries carry no input record in
  their metadata, so they cannot be migrated/matched — that
  one transition rerun was unavoidable; logic-version keys +
  project mirrors make every later update/reinstall a
  fingerprint skip or cache hit for an unchanged project.

## Dependency reuse + cache management seam (2026-12-25)

The Maven store (`dependencies/`) and Gradle's module cache
used to be blind to each other: sync with one resolver, then
the other, and everything downloaded twice. Now both
directions reuse: `gradleRepositoriesBlock` lists the store
as a file repository right after the bundled trees (before
custom/public repos, matching the Maven path's
store-before-remotes order), and after a Gradle sync
`mirrorGradleArtifacts` (`pkg/commands/dep_store_mirror.go`)
hardlinks/copies each resolved artifact + its POM (when
Gradle's cache holds one) + a `.sha1` sidecar into the store.
The mirror is box-neutral — the box keeps pointing at the
files Gradle named, fingerprint hashes contents by
coordinate — so no PipelineLogicVersion bump. Missing local
`deps/` heal checks the store before any network
(`healFromDependencyStore`, unambiguous content only). A
shared resolution snapshot with a missing/resized file now
restores just that file (other cache first via
`findCachedArtifactFile`, then direct download,
size-verified) through the same
`restoreResolutionSnapshot` the project snapshot uses,
instead of rejecting the whole snapshot.

`aixfy cache` is the management seam
(`pkg/commands/cache_manage.go`), JSON is the contract for
the app's storage screen (Java never resolves cache paths):
`cache list`, `cache deps`, `cache clear
<dependencies|build|index|gradle|project|temp>`, `cache deps
remove <g:a:v>`, `cache deps prune [--dry-run]` (deps-clean
keep set + `cleanDepStore` rules). Clear takes the build
lock + store-clean lock + live-marker scan for shared
categories, refuses temp while a warm daemon runs, and never
targets the tool tree, keystores, tokens, project `deps/`,
the dev boxes, or Gradle `init.d`/`gradle.properties`.
Dependency remove deletes the store + Gradle version dirs
and invalidates snapshots referencing the coordinate;
`usedBy` only ever names the current project (other
projects' boxes are not registered anywhere).

## Gradle resolver in this sandbox (C5, audit 2026-11-23)

In this sandbox, `aixfy sync` with the Gradle resolver only works for
artifacts already in the on-disk stores (`dependencies`,
`~/workspace/maven-cache`). The Gradle home's init scripts redirect
repository access to a local caching proxy on
`http://127.0.0.1:18080` (`~/workspace/tools/maven-proxy/proxy.py`),
and two things break that path here: the proxy is not started
automatically (nothing listens on 18080 — start it with
`python3 ~/workspace/tools/maven-proxy/proxy.py 18080`), and even
with it running, Java processes in this sandbox cannot reach
localhost TCP services (Gradle fails with `Could not GET
'http://127.0.0.1:18080/…'` / `ClientProtocolException` while `curl`
to the same URL returns 200) — the runtime intercepts Java's
localhost connections. This is a sandbox limitation, not an aixfy
bug: on a normal machine Gradle reaches the real repositories
directly. Workaround in this sandbox: `aixfy sync --maven` /
`aixfy build --maven` (the built-in Maven engine is unaffected), or
keep every dependency pre-cached. A Gradle sync that needs a new
artifact fails loudly; it does not fall back to Maven automatically
(the fallback covers only a missing/unusable Gradle launcher jar
on desktop — see `syncProjectDeps` in `pkg/commands/deps.go`).
Gradle is also slow here (~60 s warm, ~150–240 s cold for a
2-coordinate sync: every invocation cold-starts a JVM and a daemon
on a 1.5-CPU sandbox); that is not a defect either.

## Gradle on Android: embedded, no daemon (2026-12-17)

Gradle resolution works in the Android app like desktop. The
daemon path cannot (it spawns `<java.home>/bin/java`, which
Android refuses to exec from app data), so in the app environment
(`gradleEmbeddedMode`: GOOS android OR `AIXFY_TERMUX_ENV=1`) the
launcher jar runs Gradle **embedded in its own JVM** — the
jvm-runner JVM that already started it — via `--embedded`.
Public `GradleConnector` has no `embedded()` in 9.9.4 (javap
verified); it is on the internal `DefaultGradleConnector` the
pinned tooling-api jar already ships, so a Gradle bump that
removes it fails at launcher compile time, never on a phone.
Desktop argv/behaviour is byte-identical (daemon). Default
resolver is Gradle on every platform; bundled-only/empty syncs
still never spawn Gradle. Embedded specifics, all proven in the
sandbox with `AIXFY_TERMUX_ENV=1` + a throwaway HOME:

- Own Gradle user home `~/.aixfy-gradle-embedded`, never the
  daemon's `~/.aixfy-gradle`: an idle daemon holds the journal
  cache lock there and a sharing embedded run died on
  `LockTimeoutException` after 60 s. Distribution extracts there
  on first real-dependency sync (~149 MB, accepted).
- `-Dorg.gradle.native=false` (Go argv + launcher property) and
  `-Dorg.gradle.vfs.watch=false`: the distribution's
  native-platform `.so` files are glibc builds bionic refuses;
  the resolver needs no native services. Heap is `-Xmx` on the
  launcher JVM (`AIXFY_GRADLE_MAX_HEAP`, default 2g, same
  validation as the daemon heap) — there is no daemon JVM.
- The launcher `exitProcess(0)`s after an embedded build: the
  JVM otherwise hangs on non-daemon threads after BUILD
  SUCCESSFUL (proven; the rebuild script's embedded smoke pins
  the clean exit and the absence of a daemon dir).
- No Maven fallback in embedded mode, not even for an unusable
  launcher jar (that rescue is desktop fresh-clone only); a
  resolution failure fails loudly with Gradle's error.
- Sandbox numbers: embedded sync gson+commons-lang3 cold
  (fresh extraction) 43 s, warm 19 s; artifact set/scopes/edges
  identical to Maven and to desktop-daemon Gradle. Only a phone
  can prove: bionic/JVM-bridge classloading of the full Gradle
  distribution, real-network downloads, and memory on device.

## C/C++ on Android: bundled clang, direct compile (2026-12-17)

C/C++ compiles on the phone like desktop. No CMake/Ninja/NDK
on-device: Termux arm64 clang/lld/llvm-strip 21.1.8-3 ship as
APK native libraries (`libaixfy_clang.so` / `libaixfy_lld.so` /
`libaixfy_llvm_strip.so`, from `tools/native-*`, exec'd from
nativeLibraryDir — the aapt2 seam), and their DT_NEEDED closure
(libclang-cpp, libLLVM, libc++_shared, libffi, libz.so.1,
libzstd.so.1, libxml2.so.16, libiconv, libandroid-glob) +
clang resource headers + a trimmed NDK r28c sysroot (all
headers, debug-stripped libc++_static/libc++abi, API 21–35
stubs/crt, arm64+v7a+x86_64, compiler-rt builtins) ship in
`native-toolchain/toolchain.zip` (83,342,684 B; APK delta
≈ +89.7 MB, accepted), extracted by setup into
`<filesDir>/usr/lib/native-toolchain/` under the
`nativetoolchain` content identity. Re-fetch/regenerate with
`scripts/fetch-native-toolchain.sh <native-toolchain-dir> tools`
(pinned .deb SHA-256s, closure + 16 KB alignment verified,
deterministic zip; needs a local NDK r28c for the sysroot).
Licenses inside the zip under `LICENSES/` (LLVM Apache-2.0 +
exception, NDK NOTICEs, package copyrights).

Go side (`pkg/commands/native_direct.go`): when the shell's
`AIXFY_CLANG` + `AIXFY_NATIVE_TOOLCHAIN` pair is set (also
`AIXFY_LLD`/`AIXFY_LLVM_STRIP`), `compileCppNative` drives
clang directly — documented CMakeLists subset parser
(add_library SHARED/MODULE/STATIC/OBJECT with static-merge,
target_* commands, set/find_library/file(GLOB), if(ANDROID);
generator expressions/add_subdirectory/find_package/custom
commands fail loudly; relative include/link dirs and -I options
resolve against cpp/ like CMake — storing them raw broke
SoundTouch/SodiumCrypto on-device with header "not found",
2026-12-23), flags identical to desktop CMake
(-Oz -flto, section GC, hidden visibility, c++_static, 16 KB
page flags every ABI), per-source parallel + depfile
incremental under `.AIXFY/build/native/<abi>/direct/`, link
by driving ld.lld directly. Load-bearing details, all proven
in the sandbox: a renamed lld refuses its flavor from argv[0]
(clang's own linker spawn therefore cannot work), so Go sets
argv[0] (`clang`/`clang++`/`ld.lld`/`llvm-strip`, via
`ProcessRunner.Argv0`) and passes `-flavor gnu`; `--rtlib=
compiler-rt` is required (Termux clang defaults to libgcc);
`-nostdlib++` + explicit libc++ archives pin c++_static.
`native.platform` > 35 fails loudly on-device (sysroot tops
at 35). Desktop without the env pair is the unchanged CMake
path; setting the pair on desktop is the sandbox simulation
route (host clang + packaged sysroot). Fingerprint records
the toolchain identity in place of NDK/CMake/strip versions;
strip uses the bundled llvm-strip. Doctor reports the bundled
compiler. Sandbox proof: NativeCppTest via simulation builds
14,372 B .aix, stripped .so sizes byte-equal to desktop
(2,452/3,640/3,656), 16 KB LOADs, JNI exported; a
libc++ (string/vector/exception) fixture builds all 3 ABIs
(782.5 KB .aix vs 839.0 KB desktop CMake); pins KtBasic
792631e7…/PropTest ab9a96fe… unchanged; a debug APK build
verified (541,815,397 B with the then-current bundle,
identity includes nativetoolchain=16f35024…). Only a phone
can prove: bionic loading of libLLVM/libclang-cpp from the
extracted tree, exec of the renamed binaries from
nativeLibraryDir, and on-device compile time/memory.

## App commands: ide / upgrade / uninstall on Android (2026-12-17)

Every CLI command runs in the Android app except the hidden
APK-packaging command (the app cannot rebuild itself on-device —
the one entry left in `appDisabledCommands`, `pkg/commands/app_env.go`,
and the shell's `CliBridge.DISABLED_COMMANDS`; both refuse on the
resolved command word, so a global flag in front cannot bypass).
`ide` needed no code: it only writes editor files into the
project. `upgrade` and `uninstall` go through the app request
seam (`pkg/commands/app_request.go`): the CLI is a child process
with no Android APIs, so it writes one JSON request to
`<filesDir>/.aixfy-app-requests/request.json` (shell passes
`AIXFY_APP_REQUEST_DIR`, clears any stale request before each CLI
run) and exits; the shell consumes it after the process ends
(`CliBridge.consumeAppRequests`, called by TerminalActivity and
the listener form of runCli — never on a cancelled run) and
fires the intent. Upgrade (`pkg/commands/upgrade_app.go`) reads
the same releases as desktop (mirror `RiadDeveloper/aixfy-cli`
first, source fallback), downloads `aixfy-android-<tag>.apk`
with the desktop progress/retry/stall handling, verifies the
release `.sha256` (no checksum + no `--force` refuses, like
desktop), keeps the verified APK in `<filesDir>/updates/` so
the unknown-sources permission detour re-runs without a second
download, and the shell opens the installer via
`ApkFileProvider` (framework-only minimal ContentProvider,
read-only, serves only `updates/`; manifest declares
REQUEST_INSTALL_PACKAGES; when `canRequestPackageInstalls` is
false the shell opens the allow screen and tells the user to
re-run). Version semantics mirror desktop exactly: bare upgrade
on latest is a no-op exit 0, `--to` the running version refuses
without `--force` — `--force` is how a same-version (1.0.0)
replace release is picked up. Uninstall deletes nothing itself:
`--dry-run` explains, otherwise the shell opens
`ACTION_DELETE` for the app package (that screen is the
confirmation; `--force` changes nothing in the app). Plain
Termux (Android, no app env) still refuses both loudly. The
sync-time upgrade check stays off in the app. Sandbox proof:
fake-release tests (download+verify+request, already-latest
downloads nothing, checksum mismatch fails clean, missing APK
asset, kept-APK reuse, uninstall request + dry-run) and a debug
APK-packaging build (shell compiles, provider in dex,
541,821,143 B). Only a phone can prove: installer intent flow,
unknown-sources UX, uninstall screen.

## Editor terminal panel: real bash on a PTY (2026-12-25)

The editor's collapsible panel is a real terminal, not the old
build-output text: bash on a PTY, Termux-style, fully in-app
(user order by voice 2026-12-25; the play-icon build box is
separate and unchanged). Exec'd binaries ship as native
libraries (Android 10+ execs only from nativeLibraryDir):
`libaixfy_bash.so` + `libaixfy_busybox.so` (Termux bash 5.3.20 /
busybox 1.38.0-1, `tools/native-bash|native-busybox`, fetched by
`scripts/fetch-terminal.sh`, pinned .deb SHA-256s) and
`libaixfy_pty.so` (our PTY relay, `aixfy-pty/pty_runner.c`,
`scripts/build-pty.sh`, release.sh builds it like the JVM
runner). Their DT_NEEDED closure ships in
`apk/Aixfy APK/terminal-libs/` (assets `termux/terminal-libs/`,
identity key `terminallibs`), copied by setup to
`<filesDir>/usr/lib/terminal`, first on the shell's
LD_LIBRARY_PATH. `ShellSession` forks relay->bash -i with a
generated rcfile: busybox applets, `aixfy` and `git` (pure-Go
`aixfy git`) as shell functions (prefix exec is blocked, so
applet symlinks cannot work); package-manager/OS commands
(apt/pkg/dpkg/pip/su/mount/mkfs/reboot/...) are functions that
refuse with a clear message — heavy installs would break the
tool tree. `TerminalPanel`: up to 4 sessions. The surface is
a real terminal grid (2026-12-25 rewrite after the user's
phone report: typing jumped around, Enter did nothing):
`TerminalEmulator` is a pure-Java cell grid with scrollback,
cursor addressing, colours, alternate screen and bracketed
paste; `TerminalSurface` is a custom View (not an EditText —
the old EditText buffer destroyed cursor/composing on every
output chunk) that draws the grid, forwards keystrokes,
composing diffs, backspace and editor-action Enter to the
PTY, and scrolls back on drag. The surface measures its own
cols/rows and resizes the PTY through the relay (an
`ESC] aixfy-resize;cols;rows BEL` control sequence the relay
intercepts into TIOCSWINSZ, so bash gets SIGWINCH and the
grid always matches the phone width — the old fixed 100x30
was half the bug). Resize does not reflow old lines; Bengali
conjuncts do not join in the cell grid; no mouse reporting. Both bottom panels (terminal,
Problems) drag-resize by a top pill, height remembered in
`aixfy_editor` prefs, capped at 85% of the editor column.
Closing the terminal panel only hides the view: sessions keep
running, output keeps buffering, re-opening scrolls to the
bottom of the same session. Problems panel (same round): red
badge + count in the title bar whenever problems exist (tap
opens/closes — a closed panel is never lost; restoring the
last list on resume does not re-open a dismissed panel), tap
a problem opens its file at the exact line/column (afterOpen
callback — the old code ran goToLine before the async open
finished, landing in the wrong file), long-press copies that
problem and starts multi-selection (All + copy-selected;
header copy copies all when not selecting).
Sandbox proof: host PTY relay test (prompt/tty/Ctrl+C), shell
javac (aapt2 res link + javac all shell sources), package-apk
tests, debug APK verified with the three native libs +
closure + terminallibs identity inside. Only a phone can
prove: bash/busybox dlopen with the closure, PTY job control,
panel feel, keyboard behaviour per OEM keyboard.

## AixfyXtend driver (Phase 1, 2026-11-23)

Xtend no longer needs a sync fetch: the compiler ships bundled as
`compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar` (signed
driver only since the 2026-12-16 split; the unsigned merged engine
is `xtend-engine-2.38.0.jar` beside it) — our own
driver (`com.riaddeveloper.aixfy.xtendcompiler`, project
`aixfy-xtend-compiler/`) whose main class subclasses Eclipse's
`XtendBatchCompiler` and counts ERROR issues itself, exiting 1 on
any ERROR even when `compile()` returns true (Eclipse's own Main
does not do that). Honest line: the ENGINE is still Eclipse's
2.38.0 code (EPL-2.0), redistributed unmodified inside the
unsigned merged engine jar; only the driver is ours. A from-scratch Xtend compiler was
researched first and judged not feasible (Xtext/Xbase/EMF/Guice
stack, two-phase JVM model inference, active-annotation macros —
multi-year work; design doc
`~/workspace/aixfy-cli-go-analysis/xtend-compiler-design-2026-11-23.md`).
Rebuild the jar by hand with `scripts/rebuild-aixfyxtend-jar.sh`
(Gradle daemon TCP is blocked in this sandbox, same as the
processor jar): it merges the 42 engine jars (list in
`~/workspace/aixfy-cli-go-analysis/xtend-compiler-jars-2.38.0.txt`)
plus kotlin-stdlib 2.4.21, first-wins, META-INF/services
concatenated+deduped, signatures and module-info dropped,
deterministic 1980-01-01 timestamps, and a generated
`META-INF/AIXFYXTEND-NOTICE.txt` listing every component. LICENSE
and NOTICE files are KEPT (unlike aixfyc, which strips them).
Driver gotchas, all proven live: call the public setters
explicitly — Kotlin property syntax resolves to the protected
fields; `getSourcePathDirectories()` returns a FRESH list each
call, so set the source path with `setSourcePath(dirs.joinToString
(File.pathSeparator))` exactly like Eclipse's Main; the JVM does
NOT expand `@arg-files` after the main class, so the driver
expands them itself (one arg per line, outer quotes stripped),
mirroring AixfyC. The Go side (`pkg/commands/xtend.go`,
`pkg/services/lib_service.go` `AixfyXtendJar()`) tries the driver
first and falls back to the sync-box jars (Eclipse Main) when the
bundled jar is missing — the fallback was verified byte-identical
on XtendTest. `aixfy sync` and the C7 self-heal skip the Xtend
compiler fetch whenever the bundled jar exists (see
`TestDevDepsNeedSyncXtendBundledJar`); the two small runtime libs
(xtend.lib, xbase.lib) still resolve as project dependencies.
The engine used to log noisy `MissingResourceException:
'_UI_DiagnosticRoot_diagnostic'` ERROR lines during validate()
because the shadow merge kept only one bundle's root
`plugin.properties`. The rebuild script now merges all 19 as a
key union (302 keys) at the jar root AND copies it to the two
EMF package paths `DelegatingResourceLocator` looks up
package-relatively (`org/eclipse/emf/ecore/plugin/`,
`org/eclipse/emf/common/`) — the root copy alone depended on
its jar-root URL trim, which the Android JVM bridge apparently
breaks; the smoke gate asserts all three copies plus a clean
good-file log and a loud broken-file error. If the note ever
reappears on the phone, suspect a stale extracted bundle first:
setup freshness is content-identity based since 2026-12-13
(item D), not versionCode (frozen at 2 across replace
releases — that froze the phone tree at whatever was first
extracted). Verification pins: XtendTest `--maven`
9,064 B / SHA `568cd1b32fc6e4398…` (driver, fallback, and baseline
all byte-identical); YamlTools 206,729 B / `91059a93…`, HtmlReport
23,071 B / `dfda126e…` (byte-identical to the shipped .aix files).

## Processor jar rebuild (no Gradle)
Gradle 7.4.2 cannot run in this sandbox: the runtime blocks Java
localhost TCP, so the Gradle daemon handshake fails ("Unexpected type
tag 109"). Rebuild `tools/aixfy-processor.jar` by hand instead:
`scripts/rebuild-processor-jar.sh` — kotlinc 2.4.21 (embeddable, from
the Gradle cache) with the serialization plugin, then a manual shadow
jar, then ProGuard 7.4.2 + proguard-core 9.1.1 (that is the version
proguard-base 7.4.2 actually depends on) with its log4j/gson deps.
Verify the rebuilt jar by building a real project and checking
`component_build_infos.json`.

## Processor rewrite (Phase 3, 2026-11-23)
The annotation processor was rewritten from scratch (old 11 files →
`core/Engine.kt`, `emit/Docs.kt` + `emit/BuildInfo.kt` +
`emit/YamlCfg.kt`, `uses/Reader.kt` + `uses/Collect.kt` +
`uses/Model.kt`, `helper/Helpers.kt` + `helper/Options.kt` +
`helper/Loader.kt`, `block/Base.kt` + `block/Events.kt` +
`block/Funcs.kt` + `block/Designer.kt` + `block/Props.kt`,
`model/Model.kt`, `util/ShortForms.kt` + `util/Types.kt` +
`util/Names.kt`; `MetadataGenerator.kt` is a thin facade).
MIT annotation/common files copied verbatim. New jar 570,181 B;
all 14 fixture pins byte-identical (AdMob --r8 1,642,869 B,
OneSignal --proguard 3,973,597 B, XtendTest --r8 9,077 B).
Lesson: unqualified `Deprecated` in Kotlin means
`kotlin.Deprecated` — the Java check needs an explicit
`import java.lang.Deprecated` (block/Base.kt); a missing one
silently dropped the flag on Java `@Deprecated` methods.

The desugar core was rewritten the same way (single 1,433-line
`Desugar.kt` → 12 files: `Desugar.kt` now only `fail()` + `main`,
plus `core/` `model/` `visit/`; terse internal names, contract
comments kept). Guava dependency kept (unused, for jar stability);
`$$Lambda$` numbering still iterates the HashMap (sorted iteration
was proven to change output). New jar 180,814 B (was 160,495 B);
ASM stays repackaged under `desugarcore.internal.*`, zero `j$`;
all 14 fixture pins byte-identical. (The old latent limitation — a
lambda capturing `this` yielding a `VerifyError` on JVM 17 — was
fixed in 814d919, Phase 4: the desugarer now emits invokevirtual
instead of invokespecial when the lambda impl lives in the enclosing
class itself, same as D8 does; the Cap fixture runs on JVM 17/21/25.)

## Native libraries (NDK phase 1 — prebuilt .so, 2026-11-21)

- `@UsesNativeLibraries` (MIT's annotation, copied field-for-field)
  lives in `aixfy-annotation-processor/.../annotations/UsesNativeLibraries.kt`,
  is compiled into both `tools/aixfy-processor.jar` (rebuild with
  `scripts/rebuild-processor-jar.sh`) and `runtime/annotations.jar`
  (compile the one file with kotlinc 2.4.21 and add the class with a
  1980-01-01 timestamp — there is no script for annotations.jar).
  The processor reads it via annotation mirrors (plus superclasses,
  like MIT) and emits the `"native"` key in
  `component_build_infos.json` — file name plus `-v7a`/`-v8a`/`-x8a`,
  unsuffixed for `libraries()`. The old `"nativeLibs": []` key was
  wrong (MIT never reads it) and is gone; every project's build infos
  changed by exactly that rename.
- `native:` in aixfy.yml (`jni_libs:` paths with the ABI as parent
  dir, `target_abis:` default arm64-v8a + armeabi-v7a (decided
  2026-11-27, was all four), `strip:` default true).
  Go validates up front (exists, `.so`, known ABI dir, ELF machine
  matches the ABI dir) and cross-checks staged files against the
  processor's `"native"` arrays after compile; both fail loudly.
  Staging is to `files/<abi>/<name>.so`, STORED (see `aixZipMethod`
  / `writeStoredZipEntry` — Go's zip writer needs CRC + sizes up
  front for Store), exactly once per ABI. Staged copies are stripped
  with the NDK's llvm-strip when one is found (`findStripTool`:
  NDK first, then PATH); no strip tool is a loud warning, not a
  failure — phase 1 must work with no NDK installed. `aixfy doctor`
  reports the NDK version (detection only).
- Size control: the build prints a per-.so before/after-strip
  breakdown, and **every** build (native or not) warns LOUDLY when
  the finished .aix exceeds 4 MB, naming the biggest zip entries
  with the native payload itemised. Oversize is a warning, never a
  failure (2026-11-23 rule): the build succeeds and the .aix is
  published — the Designer refuses extensions over 4 MB, so the
  author decides whether to shrink further (ProGuard/R8). The
  warning is emitted by the post-assemble check in Run
  (aixSizeWarning) and again on the fingerprint-skip path; the
  publish step itself no longer gates on size. The R8 path runs
  an ASM post-pass over the shrunk jar
  (`stripDebugAttributes`) stripping
  `SourceFile`/`SourceDebugExtension`
  (SMAP)/`LineNumberTable`/`LocalVariableTable`/`LocalVariableTypeTable`
  (ProGuard strips those by default already). Before either
  shrinker runs, a metadata-only ASM pass
  (`stripKotlinMetadata`, NEW-13, 2026-11-27) drops the
  `kotlin.Metadata` annotation from every class except
  `@Serializable` ones — and not at all when kotlin-reflect is
  in the jar: A-P2-1's metadata keep cost OneSignal ~700 KB of
  constant-pool strings plus ~50 extra Kotlin runtime classes
  the shrinkers kept alive through the metadata, and pushed it
  over the 4 MB limit; stripping before shrinking brings it
  back under on both shrinkers, with nothing at runtime reading
  the dropped annotations — OneSignal `--r8` 4,133,682 →
  3,868,521 B, `--proguard` 4,668,321 → 3,993,236 B; AdMob
  `--r8` 1,642,927 → 1,642,024 B. Shipped stack traces lose
  file/line info; the shrinker's mapping file is saved next to
  the `.aix` and retraced with `aixfy retrace` (feature 7,
  2026-11-29).
  The fixture `~/workspace/aixfy-test-projects/NativeTest/` (real
  ELF .so per ABI, built with NDK r28c `-g -Oz`) builds to 14,247 B
  stripped vs 70,175 B with `strip: false`.
- Unlisted staged .so (Phase 4 fix, 2026-11-23): a .so file sitting
  in a staging ABI directory (`jni/<abi>/`) but missing from
  `native.jni_libs` used to be silently ignored — never validated,
  never staged, never cross-checked — so the N04 mutation (c)
  built successfully. `checkNoUnlistedStagedLibs` (called by `ValidateNativeLibs`)
  scans every ABI directory under each staging root and fails
  loudly naming the file and ABI. The roots are the staging root
  of each listed entry, plus always the conventional `jni/` root,
  plus always the project root (`.`), plus every top-level
  directory holding a known ABI directory — only the top level
  is probed, and dot-dirs are skipped. Non-.so files and directories named `*.so` do not trip
  it. This was pre-existing, never a regression: the
  `validateNativeBuildInfos` undeclared check only ever saw the
  listed entries.
- Honest limits: no armeabi (ARMv5) .so can be built with NDK r28c
  (support removed in r17) — the fixture covers 3 ABIs, like MIT's
  PhoneStatus; the armeabi path is unit-tested only. Fast's public
  topic/wiki document no NDK size control at all, so aixfy's
  stripping / 4 MB warning is its own, from NDK best practice.
  Native libs are APK/AAB-only (no Companion path) — never
  `System.loadLibrary` from a static initializer.

## Native libraries (NDK phase 2 — compile C/C++, 2026-11-21)

- **CMake ONLY, built fresh from MIT source + Google docs.**
  Google has NOT deprecated ndk-build (verified from the NDK
  revision history r17–r29 and developer.android.com/ndk/guides:
  CMake is the default/recommended tool for NEW native libraries,
  ndk-build stays supported for existing projects). What Google
  did remove: ndkCompile, GCC, GNU binutils, GDB, RenderScript,
  armeabi/MIPS ABIs. Never write that ndk-build is deprecated.
  Nothing in the phase-2 code comes from any other CLI tool's NDK
  implementation — no code, no design, no packaging method; the
  only public reference is Fast v7.4.0's layout
  (cpp/CMakeLists.txt, jni_libs, target_abis, topic 129103 post
  551). Full deprecation research:
  `~/workspace/aixfy-cli-go-analysis/ndk-deprecation-research-2026-11-21.md`.
- `native.compile` (`*bool`): true forces on, false forces off,
  absent means on exactly when cpp/CMakeLists.txt exists.
  `native.ndk_path` (explicit NDK dir, checked first; an invalid
  one fails loudly, never silently falls through),
  `native.platform` (int, 21–37, default max(21, min_sdk)).
  `NativeCompileABIs()` is the compile ABI list: explicit
  target_abis minus armeabi, or the three buildable ABIs by
  default — the NDK cannot build armeabi, so it can only arrive
  prebuilt. The build warns when target_abis asks for armeabi
  with no prebuilt file listed. CMakeLists targets are parsed
  for `add_library(<name> SHARED|MODULE ...)` (comments
  stripped first); the built lib<name>.so per ABI feeds the
  phase-1 staging path — one code path, not two. A compiled .so
  and a prebuilt .so for the same (ABI, name) fail loudly.
- Flags (configure, per ABI): `-DCMAKE_TOOLCHAIN_FILE=<ndk>/
  build/cmake/android.toolchain.cmake -DANDROID_ABI=<abi>
  -DANDROID_PLATFORM=android-<platform> -DANDROID_STL=c++_static
  -DCMAKE_BUILD_TYPE=Release`, C/CXX Release flags
  `-Oz -flto -ffunction-sections -fdata-sections
  -fvisibility=hidden -DNDEBUG`, shared linker flags
  `-flto -Wl,--gc-sections -Wl,-z,max-page-size=16384
  -Wl,-z,common-page-size=16384`. The 16 KB linker flags are
  passed for EVERY ABI on purpose: r28c aligns 64-bit by
  default but 32-bit still defaults to 4 KB (verified live:
  a v7a .so without them came out 0x1000). No `-s` /
  CMAKE_STRIP: stripping happens once at staging (llvm-strip
  --strip-all) so the before/after sizes stay recorded.
  Generator: Ninja when found (SDK cmake bundles it — pass
  -DCMAKE_MAKE_PROGRAM explicitly, cmake does not look next to
  its own binary), else "Unix Makefiles" on Unix; Windows
  without ninja fails loudly instead of guessing MSVC.
- **16 KB ELF alignment is a hard check on EVERY shipped .so**
  (prebuilt and compiled, in checkELFMatchesABI): ET_DYN, at
  least one PT_LOAD, every LOAD p_align >= 0x4000 — verified
  with llvm-readelf -lW on the fixtures. 16 KB *zip* alignment
  is NOT checked and NOT required for MIT apps (server extracts
  with ZipInputStream, APK re-packs .so DEFLATED, MIT never sets
  extractNativeLibs=false — the libs are extracted at install,
  never mmap'd from the APK). Do NOT claim STORED is required:
  phase 1 shipped STORED and that stays as-is; the
  STORED-vs-DEFLATE decision belongs to the phase-7 re-audit.
  The 16 KB check caught a real bug on first live build: the
  phase-1 fixture's armeabi-v7a .so was 0x1000 (built with plain
  clang, no page-size flags) — all three fixture .so files were
  rebuilt with the flags and the commands in
  NativeTest/cpp/nativetest.c updated; the phase-1 .aix is still
  14,247 B stripped.
- Discovery order (findNDKWithPath): ndk_path → ANDROID_NDK_HOME
  → ANDROID_HOME/ANDROID_SDK_ROOT + ndk/<highest> → ~/workspace/
  tools/android-sdk/ndk/* (aixfy's bundled-SDK location) →
  ~/.aixfy/ndk → ~/Android/Sdk/ndk/<highest> → on Windows only,
  %LOCALAPPDATA%\Android\Sdk\ndk/<highest> (the Android Studio
  default — a stock Studio install sets no ANDROID_HOME) → on
  macOS only, ~/Library/Android/sdk/ndk/<highest> (the Android
  Studio default).
  findAidlTool probes the same default SDK root's build-tools/
  on Windows and macOS. NDK r28c (clang
  19.0.1) + SDK cmake 3.22.1 is sufficient — r30 (738 MB) was
  NOT downloaded. `aixfy doctor` reports the NDK version, its
  directory, and llvm-strip + cmake presence; ndk-build is
  deliberately not reported (never invoked).
- Build outputs live under .AIXFY/build/native/<abi>/ with a
  `.aixfy-configure-args` stamp: reconfigure only when the
  configure inputs change (cmake does not re-run on changed -D
  args), otherwise ninja rebuilds incrementally. The cpp/ tree
  is hashed into the build fingerprint, so editing C/C++ or the
  CMakeLists invalidates the incremental-build skip. The
  project's own cpp/ tree is never written to.
- Fixture `~/workspace/aixfy-test-projects/NativeCppTest/` (real
  JNI: computeValue(a, b) = a*1000+b): builds to 14,372 B
  (SHA-256 910b6cb0…b1ba09dc82b75); .so 5,304/7,064/6,464 B
  unstripped → 2,452/3,640/3,656 B stripped; strip:false build
  is 23,456 B. `"native"` in component_build_infos.json is
  ["libnativecpp.so-v7a", "libnativecpp.so-v8a",
  "libnativecpp.so-x8a"] (x86_64 is -x8a, never -x86_64).
- Loud failures (all verified live): compile:true with no
  CMakeLists.txt; CMakeLists present but zero sources; no
  SHARED target; invalid ndk_path; no NDK anywhere (with
  install instructions); no cmake; failed configure/build
  (last 40 lines of cmake output in the error); missing .so
  for a target/ABI; wrong-ABI or misaligned .so.
- DECIDED 2026-11-27 (fix-all round): the default target_abis is
  arm64-v8a + armeabi-v7a, for shipping AND compiling
  (`NativeTargetABIs` / `NativeCompileABIs` in pkg/config). Play
  requires arm64, v7a still covers a large share of real 32-bit
  devices, x86_64 is emulator/Chromebook-only (and native libs never
  work in the Companion/emulator anyway), armeabi cannot be built at
  all. x86_64 stays opt-in via an explicit target_abis. The old
  all-four / three-buildable defaults are gone; the two fixtures
  (NativeTest, NativeCppTest) list their three ABIs explicitly, so
  their builds are unchanged.

## Manifest components must survive shrinking
Two bugs (fixed 2026-11-18) silently dropped every AAR-declared
manifest component from built apps:
1. The merger writes `<android:application>` (namespaced); the
   processor compared the parent name against unprefixed
   `"application"`, so every application element stringified to `""`
   in `component_build_infos.json` "activities". Fixed in
   the processor's build-info emitter (`emit/BuildInfo.kt`,
   compare local names).
2. Manifest classes were only kept with `-m/--keep-manifest`
   (default off), so ProGuard/R8 renamed or removed them. Now
   `gatherProguardRules` always keeps the merged manifest's
   components (build.go). The `-m` flag stays for compatibility.
Without both fixes, push receivers, AdActivity, WorkManager
services, etc. never reached the built app's manifest.

## Manifest elements: uses-library and profileable
`<uses-library>` (a `<manifest>` child) and `<profileable>` (an
`<application>` child) declared in `src/AndroidManifest.xml` or in a
dependency AAR's manifest survive the merge with attributes intact
and are deduped by name (merger tests pin this): when the
`android:required` values agree the main manifest's entry wins and
only one entry survives. When the same `<uses-library
android:name>` appears with DIFFERENT `android:required` values the
merge FAILS LOUDLY (Gradle fails on such conflicts; MIT has no
uses-library dedup at all, so silently picking one value would
change whether the app installs on devices without the library).
Absent `android:required` counts as `"true"`. Keeping both entries
is not done — it would change the output shape. The processor emits
both into `component_build_infos.json` under `"activities"`: MIT has
no build-info key for either element (checked against
appinventor-sources — no such key in
ComponentDescriptorConstants, LoadComponentInfo never reads one),
but CreateManifest writes every "activities" string verbatim inside
`<application>`, exactly where MIT writes its own hardcoded
`org.apache.http.legacy` uses-library. Do NOT invent a new
build-info key for them — MIT would never read it. The old code
mapped uses-library to "activities" but stringified it against
parent "application", so it always came out "" and was filtered out;
uses-library must be stringified against parent "manifest" (or
"application" if the author wrote it there). The app-manifest
effect was verified only against MIT's source, never against the
live MIT build server.

## Helper blocks (dropdowns and assets)
Fixed 2026-11-18 against MIT's official helper-block PDFs. The
rules a future change must not break:
- @Options/@Asset are TYPE_USE annotations. On a return type
  (`public @Options(X.class) String foo()`) they live on the return
  type, not the method — read them via annotation mirrors
  (`helper/Helpers.kt` `tryFrom`), never plain getAnnotation(). The
  getter helper comes from the method element (block/Props.kt), not
  from returnType.asElement().
- Option `deprecated` in components.json MUST be the string
  "true"/"false" — the Designer filters on `option.deprecated ==
  "true"` and a JSON boolean is never equal to that string in JS.
- Java puts TYPE_USE annotations in the type string, so strip them
  with `ctn()` (util/Types.kt) before YAIL conversion, or a
  getter and its setter convert to different types.
- The analyzer is regex-based: stripAnnotations() must run before
  the method regex sees a declaration line, or @Options/@Asset
  break param parsing (parens, commas, braces).
- The processor's helper classloader gets the extension's
  dependency jars through the AIXFY_DEPENDENCY_CLASSPATH env var
  (set by build.go); without it, an OptionList enum from a
  dependency jar fails to load. Test projects:
  ~/workspace/helper-test/HelperTest2 (upgrade + native paths,
  @Asset, @Deprecated, OptionList<Integer>) and HelperTest3
  (multiple @Default, dep-jar enum).

`@Options` with a project-defined Kotlin enum WORKS since 2026-11-23
(fix-audit-hard): kapt runs stubs-only (`aptMode=stubs`, never
`stubsAndApt`) and the annotation processor runs once afterwards, as
a single deferred `javac -proc:only` pass over the Java sources plus
the kapt stubs (`BuildCommand.runProcessorPass`, `javac_proc.args`),
with the compiled classes on its `-cp` — so the enum class exists
when `OptionListData` loads it. The old K05 analyzer ERROR
diagnostic (`KotlinOptionsEnumRule`) was deleted with the fix: its
premise is false now. That one pass also repairs the old mixed
Java+Kotlin clobbering (the processor overwrites `components.json`
per invocation, so the old kapt-run-then-javac-pass shape silently
dropped the Kotlin components). Two things the implementer must not
break: `apclasspath` must stay passed in stubs mode (without it the
stubs run exits 0 and writes nothing, silently), and there must be
exactly ONE processor invocation per build. The KaptCli fallback
needs its own stage 2 (a plain kotlinc run after the stubs run):
unlike AixfyC it has no in-process second stage, and in stubs mode
the CLI kotlinc writes NO class files at all — the fallback was
proven broken without it (verified live 2026-11-23). A Kotlin enum
from a dependency jar works (already compiled).

K05 residual FIXED 2026-11-27 (was bounded, verified live
2026-11-23): a getter-only Kotlin property whose `@Options` lives
only on the return type now ships WITH a helper. kapt still drops the
return-type `@Options` from the stub and kotlinc still emits no
`RuntimeVisibleTypeAnnotations` for it in the class file — but kotlinc
DOES record the annotation in the compiled class's `kotlin.Metadata`,
and the processor recovers the enum from there with JetBrains'
kotlinx-metadata-jvm 0.9.0 (readLenient + the return type's JVM
extension annotations — `helper/KotlinMetadata.kt`, wired through
`HTp`/`Hlp.tryFrom` with `Elements`; the v1 hand-rolled d2-pool scan
was WRONG in principle — d2 is a string pool, not a per-member record
— and was replaced). The class bytes are read through the helper
classloader; the class itself is never loaded. The old workarounds (a
setter, or returning the enum type directly) still work but are no
longer needed. ProGuard gotchas, all proven live 2026-11-27 — and all about the
PROCESSOR-jar build only (`scripts/rebuild-processor-jar.sh`,
ProGuard 7.4.2 + kotlinx-metadata 0.6.0 on its classpath), NOT
the shrinker path: (1) `kotlin.Metadata` method names must
survive (`-keepnames`, NOT `-keep` — `-keep` arms ProGuard's
Kotlin metadata support, which cannot read Kotlin 2.4 metadata
at all, in that 7.4.2 invocation); (2) kotlinx-metadata's
ServiceLoader lookup needs its interface + implementation class
names kept; (3) ProGuard's own classpath must carry
kotlinx-metadata-jvm 0.6.0 (its declared dependency — 0.9.0 removed
the getAnnotationData() it calls), and `.kotlin_module` files must
be excluded from its input (0.9.0 refuses Kotlin 2.4.0 module
files). See `scripts/rebuild-processor-jar.sh` + `proguard-rules.pro`.
The shrinker path is different: it bundles ProGuard 7.10.0, which
rewrites @Metadata d1/d2 live (cycle 6 proved it drops removed
accessors and renames a constructor parameter), so -keep on
@Metadata classes there does NOT arm a metadata reader that
cannot read Kotlin 2.4 metadata — A6-M2 uses -keep for
non-stdlib @Metadata classes on both shrinker paths.
Same ordering reason breaks positional
`@Asset([".png", ".jpg"])` in Kotlin: `AndroidRuntime.jar` (MIT's Java
`Asset`, `@Target(PARAMETER)` only) leads the classpath and shadows
`annotations.jar`'s Kotlin `Asset`; the named form
`@Asset(value = [...])` compiles. Changing the classpath order would
re-resolve every MIT annotation class — do not do it casually.

## Editor support (IDE files)

`aixfy create --ide` writes the editor files for a new project;
`aixfy ide` regenerates them for an existing one from the
dependencies as resolved right now. Both take
`intellij|eclipse|vscode|all` (default `all`).

- Generators: VS Code files (`.vscode/settings.json`,
  `.vscode/extensions.json`, `.vscode/aixfy.code-snippets`) and
  `workspace.json` at the project root live in
  `pkg/commands/ide.go`. IntelliJ (`.idea/`, `*.iml`,
  `.idea/libraries/*.xml`) and Eclipse (`.project`, `.classpath`)
  generation lives in `pkg/commands/create.go` (templates +
  initial write) and `pkg/commands/deps.go`
  (`updateEclipseClasspath`, `updateIntellijLibIndex` — re-run on
  sync; `ensureEditorFiles` creates the whole IntelliJ/Eclipse set
  when it is missing, so `aixfy ide` and `aixfy sync` never
  silently skip a project that never had them). The `.iml`
  references the `local-deps` library by that exact name — the old
  `deps` name named no library.
- Paths in the editor files are project-relative when the jar lives
  inside the project (`deps/`, `.AIXFY/`), absolute otherwise
  (tool tree, per-user caches). Per format, all verified live
  2026-11-18: VS Code relative entries resolve from the workspace
  root (JDT LS 1.64.0 re-proof: all 6 probes pass on a regenerated
  project, gson resolving through relative `deps/gson-2.10.1.jar`);
  kotlin-lsp accepts relative library and content-root paths too
  (re-proof: all 5 probes pass on a generated `workspace.json`);
  `.classpath` lib entries are project-relative by format.
  Per-jar roots in IntelliJ `.idea/libraries/*.xml` deliberately
  stay absolute: `$PROJECT_DIR$`-relative roots were never
  verified against a real IntelliJ import, so they are not
  guessed at — only the `local-deps` directory entry uses
  `$PROJECT_DIR$/deps`.
- `.vscode/` and `workspace.json` are meant to be committed (the
  create template's `.gitignore` does not ignore them, same
  convention as the already-committed `.idea/`/`.classpath`).
  A fresh clone runs `aixfy ide` once to refresh the
  machine-specific absolute paths; sync regenerates the files
  (and a build does so when it syncs), so staleness self-heals
  after a sync. `aixfy ide` regenerates from the last synced
  resolution, NOT from `aixfy.yml` as edited — a dependency added
  to or removed from the yml is invisible to it until the next
  sync (the cached box is the source, and the Gradle-shaped branch
  of `ExtensionDependencies` collects the whole box, so a removed
  dep stays listed). `ide` warns loudly when the yml lists differ
  from `.AIXFY/last_sync.json` (`ideSyncDrift` in
  `pkg/commands/ide_cmd.go`, final-ide round 2026-11-23) instead
  of silently writing stale files; the warning names the added /
  removed coords and points at `aixfy sync`.
- `workspace.json` format (JetBrains kotlin-lsp, proven live
  against server 271.2085.0 — evidence in
  `~/workspace/aixfy-ide-check/kotlin-lsp-proof/REPORT.md` and
  the `genfix-run1` re-proof): dependency scope is lowercase
  `"compile"`; every library carries `"type": null`; every SDK
  carries `"version": null` and `"additionalData": ""`;
  `kotlinSettings` is `[]`, not `{}`; source-root type is
  `"java-source"`, not `"JAVA_SOURCE"` — the old value parsed
  fine but put the file in no source root, so Kotlin analysis
  silently never ran. Changing any one of these re-breaks import
  or silently kills analysis. `aixfy create` writes
  `workspace.json` for Java projects too (not just Kotlin), so
  create matches what `aixfy ide` writes.
- `.vscode/aixfy.code-snippets` is fully generated (overwritten
  on every `aixfy ide`/sync). It covers only the MIT annotations
  that actually ship in the bundled jars, verified with javap:
  `annotations.jar` has Asset, DesignerProperty, Extension,
  Options, SimpleEvent, SimpleFunction, SimpleProperty, plus
  (since 2026-11-21) the full @Uses* set — UsesPermissions,
  UsesLibraries, UsesAssets, UsesActivities,
  UsesApplicationMetadata, UsesActivityMetadata,
  UsesBroadcastReceivers, UsesQueries, UsesServices,
  UsesContentProviders, UsesXmls, UsesFeatures, UsesNativeLibraries
  — and the deprecated SimpleBroadcastReceiver;
  `@DesignerComponent` lives in `AndroidRuntime.jar`. Array
  members are `{...}` in the Java snippets and `[...]` in the
  Kotlin ones, so those entries are split per language.
  Prefixes start with `@` (a bare prefix leaves the typed `@` in
  place and the body inserts a second one, `@@...`); every entry
  carries a `scope` (`java`, `kotlin`, or `java,kotlin`) so Java
  bodies never leak into Kotlin files and vice versa; the
  `@DesignerProperty` body references
  `PropertyTypeConstants.<NAME>` unquoted. `editor.tabCompletion`
  is `"on"` in settings.json so snippets accept with Tab.
- No Gradle build file is generated, deliberately (evidence:
  `~/workspace/aixfy-ide-check/gradle-test/REPORT.md`): the
  free kotlin-lsp cannot see a nested Gradle build (root only);
  a root build.gradle would force a manual build-system chooser
  (a regression from zero-click import); JDT LS Gradle support
  is partial/Java-only; a `.aixfy/editor` location would collide
  with `.AIXFY` on case-insensitive filesystems and `aixfy
  clean` would wipe it. Same classpath, slower import, no
  demonstrated benefit — do not add one.
- Not covered, honestly: Android Studio is Gradle-only, so our
  files do not apply there; Eclipse has no maintained Kotlin
  plugin (Java-only there); Neovim/Emacs/Zed get working
  servers but no generated glue config.
- Invariants a future change must not break:
  - VS Code `java.project.referencedLibraries.include` IS the exact
    javac compile classpath (`buildCompileClasspath` in build.go:
    `android.jar` + all `runtime/` jars + resolved
    dependencies + Kotlin stdlib when enabled). The editor must
    never suggest something the build cannot compile, or miss
    something it can.
  - IntelliJ/Eclipse lists are a superset of that exact classpath:
    they keep fully class-covered duplicate jars the per-class
    dedup drops from VS Code / javac / kotlinc (kawa,
    mpandroidchart, osmdroid, physicaloid, webrtc — same classes,
    completion unaffected).
  - Sources jars are attached through `java.project.referencedLibraries.sources`
    (VS Code), `<SOURCES>` roots (IntelliJ), and `sourcepath`
    attributes (Eclipse) — NEVER as separate entries in the
    libraries list. A sources jar in the include list breaks
    completion and fails the check script.
  - Stale `.idea/libraries/*.xml` files are pruned on sync, so a
    removed dependency stops showing up in completion.
  - `workspace.json` (project root) is a fully-generated file in the
    undocumented JetBrains kotlin-lsp format — regenerate it whole,
    do not hand-edit its structure. The server's JSON importer reads
    it from the workspace root, not from `.vscode/`.
  - No `R.java` is ever generated. There is no `R` class for the
    extension or for the App Inventor runtime at
    extension-compile time: `runtime/AndroidRuntime.jar`
    contains no `R.class` at all (verified 2026-11-18), and
    `com/google/appinventor/components/runtime/R.class` does not
    exist. The real `R` is generated by the App Inventor build
    server at app-build time from the merged resources, so an
    editor-only stub would suggest code the build rejects.
    Library `R` classes that ARE on the classpath
    (`android.R` from `android-33.jar`, `androidx.*.R` /
    `org.osmdroid.library.R` / `edu.mit.appinventor.aicompanion3.R`
    from `testing-support-R-classes.jar`) surface in completion
    automatically — that is correct and expected.
- VS Code needs Hybrid/Standard mode, not LightWeight mode
  (LightWeight never starts the Java language server, so there is
  no dependency completion). Required extensions: Red Hat
  `redhat.java` + Java Extension Pack
  (`vscjava.vscode-java-pack`); Kotlin needs the free
  `JetBrains.kotlin-server` — NOT the deprecated `fwcd`
  kotlin-language-server or the paid `JetBrains.intellij-server`.
- Verification: `~/workspace/aixfy-ide-check/check_classpath.sh
  <project-dir>` cross-checks the VS Code include list against
  `.classpath` and `.idea/libraries/*.xml` and fails on missing
  jars, duplicates, or sources jars in the include list. It
  resolves relative entries against the project dir, and when
  `.AIXFY/build/files/javac.args` exists it also requires the
  javac `-cp` set (minus `aixfy-processor.jar`) to EQUAL the
  editor include set exactly (AdMob: 106 == 106); when
  `kotlinc.args` exists it requires the same of the kotlinc
  `--cp` set.
  Test projects: `~/workspace/aixfy-test-projects/` (PropTest,
  DepTest, KtDeps, MultiTest, ...).

## @Uses\* annotations (2026-11-21)

Full MIT @Uses* support, built from MIT's own annotation sources
(appinventor-sources @ 006ad27) and `ComponentProcessor` /
`ComponentListGenerator` / `LoadComponentInfo`, never from any
other CLI. The mapping table in
`~/workspace/aixfy-cli-go-analysis/ndk-full-round-research-mit.md`
§4 was re-verified against the clone first — and the report was
wrong in places; the code follows the source, not the report:

- `UsesQueries` has NO `@Retention`/`@Target` in MIT (default
  CLASS retention). Aixfy deliberately gives it RUNTIME +
  CLASS/FUNCTION targets (documented in `UsesQueries.kt`).
- MIT's conditional `permissionConstraints` code is buggy
  (keyed lookup that can NPE, whole per-block map replaced per
  constraint so only the last survives). Aixfy accumulates
  correctly.
- MIT dedups features per-annotation only; parent + child with
  different `required` both land in the set. Aixfy dedups
  globally by name, preferring `required=true`.
- MIT's `elementAttributesToString` iterates
  `getDeclaredMethods()` (unspecified order); aixfy uses
  declaration order (deterministic).
- `SimpleBroadcastReceiver` IS still honoured by MIT's processor
  — included, deprecated.
- `components.json` conditionals: key omitted when empty, object
  when present, never includes `permissionConstraints`; build-info
  conditionals include all six keys whenever any exist, even
  empty ones. Aixfy mirrors each shape separately.
- MIT's `SUPPORTED_ANNOTATION_TYPES` lists a nonexistent singular
  `UsesFeature` and omits UsesFeatures/UsesApplicationMetadata/
  UsesActivityMetadata — aixfy lists only real names.

Layout: Kotlin annotation classes (MIT field-for-field, in
`aixfy-annotation-processor/.../annotations/` + `.../annotations/
androidmanifest/`), the reader in `uses/Reader.kt` +
`uses/Collect.kt` (mirror-based only, never regex, never
`getAnnotation()`; walks the superclass chain parent-first,
child wins), merging in `emit/BuildInfo.kt`, Go consumption in
`pkg/commands/uses_annotations.go` + `pkg/commands/aar.go`
(`updateBuildInfosLibraries` preserves annotation `"libraries"`
entries and appends shipped names after) + `pkg/commands/build.go`.

Merge rule — **annotation wins for the build-info key; the
manifest stays authoritative for the merged manifest**:
permissions/queries/xmls/libraries/assets deduped by exact string
(xmls: same dir/name with different content fails loudly);
activities/services/receivers/providers/metadata deduped by
`android:name` (relative names resolved against each side's
package); features deduped by name, annotation wins outright.
`permissionConstraints` emitted only when non-empty. Conditionals
exist ONLY for permissions/receivers/queries/services/providers
(MIT's five); conditional `permissionNames()` is ignored like
MIT; getter+setter conditionals are UNIONED (MIT overwrites).

Go-side loud failures: `@UsesLibraries` naming a file with no
staged `.aar` (raw `aars/`) or `.jar` (raw `files/`) behind it;
`@UsesAssets` naming a missing file, or a nested/absolute/
escaping path, under `assets/`. `@UsesAssets` splits its
`fileNames` string on commas — the comma is the separator, so a
comma in a file name is unsupported (MIT does not split; aixfy's
comma shorthand is load-bearing — the UsesTest fixture itself
declares two files in one string — so the behaviour stays and the
limit is documented in README instead). Annotation-declared classes
(including conditional + legacy-receiver ones) are merged into
the ProGuard/R8 keep rules by `getBuildInfoClasses` — verified
live with an R8 build of the fixture: all 9 classes survive.
One fixture lesson: a shared jar's class must never be called
from extension code in a way R8 can see — the shared jar is
never merged, so R8 fails with "Missing class"; the fixture's
`LibHello()` was removed for exactly that reason.

Jars: `tools/aixfy-processor.jar` rebuilt with
`scripts/rebuild-processor-jar.sh`; `runtime/
annotations.jar` gained the 27 new classes (kotlinc 1.9.24,
1980-01-01 timestamps, existing entries untouched, javap-verified
against MIT's signatures).

Fixture: `~/workspace/aixfy-test-projects/UsesTest/` uses EVERY
@Uses* annotation plus manifest overlaps plus conditionals;
`verify_build_infos.py <built-.aix>` diffs
`component_build_infos.json` + `components.json` key-by-key
against the MIT mapping (28 checks). Go tests:
`pkg/commands/uses_annotations_test.go` (10 tests). Snippets in
`pkg/commands/ide.go` (25 @Uses* entries — the 13 annotations,
plus a second `@UsesPermissions (conditional)` form showing
`constraints` / `@PermissionConstraint`, each split Java/Kotlin —
prefixes start with
`@`, Java `{...}` vs Kotlin `[...]`). The `@UsesQueries` bodies
show all three members (`packageNames`, `intents`,
`providers`) and `@UsesNativeLibraries` shows all four
(`libraries`, `v7aLibraries`, `v8aLibraries`,
`x86_64Libraries`); the nested member annotations
(`@PermissionConstraint`, `@IntentFilterElement`,
`@ActionElement`, …) have no standalone snippets — they only
make sense nested inside their parent annotation's member.

## Custom XML (`xmls:` in aixfy.yml)

MIT's `xmls` is content, not files: `ComponentProcessor` emits one
`"dir/name:content"` string per `@XmlElement` into
`component_build_infos.json`, and the build server
(`LoadComponentInfo` → `XmlConfig.createXmls`) splits each string on
the first `:`, checks the path against
`^(?:(layout|values|drawable|mipmap|xml|color|menu|animator|anim)[a-zA-Z0-9-+_]*/)?[a-z][a-zA-Z0-9-+_]*\.xml$`,
and writes the content to `res/<dir>/<name>`. No XML file is ever
read out of the `.aix` by MIT. Aixfy mirrors that: `xmls:` entries
are project-relative paths (e.g. `xml/my_layout.xml`, NOT under
`assets/` — the old `copyXmls` read them from `assets/`, changed
2026-11-21), validated up front in Go
(`pkg/commands/xmls.go`: exists, well-formed UTF-8 XML, `.xml`
suffix, MIT res-path rule, no duplicates/absolute/traversal), the
processor (`emit/BuildInfo.kt`, `xmlsStrs`) embeds
each as `"dir/name:content"` in every component's `"xmls"` array,
and `copyXmls` also stages a raw copy into the `.aix` at
`<package>/<path>`. The Go validator and the Kotlin backstop share
the same regex — keep them in sync. The fingerprint hashes the xmls
files' contents (`pkg/buildstate`), or editing one would be missed
by the incremental-build skip.

## `res/` directory + `app_assets:` (added 2026-11-21)

What MIT actually does with extension files, verified against
appinventor-sources (not assumed) — the whole feature is mapped
onto these three reads, and nothing else:
- The Designer imports an `.aix` by extracting the whole zip into
  `assets/external_comps/<package>/` (`ComponentServiceImpl`,
  `extractContents` + `importToProject` — every top-level entry
  is preserved, nothing is filtered).
- The build server reads `files/component_build_infos.json` from
  there (`ReadBuildInfo`); `LoadComponentInfo` pulls the `assets`
  and `xmls` arrays out of it (combined simple + ext build info).
  `AttachCompAssets` copies each listed asset from
  `<extCompDir>/assets/<name>` into the APK at
  `assets/<package>/<name>` (extension-private area), and
  `XmlConfig.createXmls` writes each `"dir/name:content"` xmls
  string to the app's `res/<dir>/<name>`. `MergeResources` merges
  only exploded AAR resources. There is NO `resources` target in
  `ComponentDescriptorConstants`, nothing ever reads an
  extension's `res/` directory, and no build-info key can add a
  top-level `assets/<name>` file (those come only from the
  project's own assets/ dir in the .aia). aapt2 is handed only
  the merged build/assets dir, so a raw `.aix` file outside
  `assets/`/`files/` never reaches the APK at all.
- `res/`: every file must satisfy MIT's res-path rule (same
  directory set as xmls, any extension — `resFilePathPattern` in
  `pkg/commands/res.go`); `*.xml` files are validated
  well-formed and embedded into every component's `"xmls"` array
  by Go (`mergeResXmls` → `appendToMetadataArrays` in
  `metadata.go`) — the Kotlin processor never sees res/ (it
  renders `yaml.xmls` only), so no processor-jar rebuild was
  needed. A res/ file also listed in `xmls:` fails loudly (same
  string twice). Non-XML files stage raw at
  `<package>/res/<path>` and the build warns once that MIT never
  merges them into the app. A symlink inside res/ escaping the
  project fails.
- `app_assets:`: a list of project-relative paths in aixfy.yml
  (`AppAssets` in `pkg/config`, `ValidateAppAssets` in
  `pkg/commands/app_assets.go`), staged at
  `<package>/assets/<basename>` in the .aix, base names appended to the
  `"assets"` arrays of BOTH components.json and
  component_build_infos.json (the processor writes `yaml.assets`
  into both; Go appends the app_assets names after it, before
  the analyzer reads the files). Base name, not the listed path:
  MIT copies into a flat target dir (Guava Files.copy creates
  no parent dirs), so a nested name would fail the app build.
  Same base name twice, or a base name already in `assets:`,
  fails loudly. The honest limit is documented in README and in
  the code: the file lands at `assets/<package>/<basename>`,
  never top-level `assets/<basename>`.
- Both are optional: with neither, the metadata JSONs are left
  byte-identical (the merge helper no-ops on an empty list) and
  the fingerprint is unchanged. The fingerprint hashes the whole
  `res/` tree (`hashDir`) and the app_assets file contents
  (`pkg/buildstate`), mirroring the xmls block. The merge helper
  writes JSON with HTML escaping off, so `<` in xmls contents
  stays literal like the processor's output.

## `shared_deps:` — bundle a library whole (added 2026-11-21)

A dependency listed under `shared_deps:` resolves through the
existing resolver (it is a sync root like `dependencies:`, and a
change to it triggers a re-sync via `last_sync.json`), but its
classes never merge into `AndroidRuntime.jar` and R8/ProGuard
never shrink it — it ships as-is, so several extensions in one
app can share one copy of the same library without duplicate
classes. Where it lands in the .aix depends on its packaging,
verified against appinventor-sources (master), not assumed:
- AAR → `<package>/aars/<file>.aar` + `"libraries"` in
  `component_build_infos.json`. MIT's `AttachAarLibs` only
  processes `.aar` entries and reads them from
  `<extCompDir>/aars/<name>`, exploding each once per app and
  de-duplicating by package name. Same layout as resource AARs
  (aar.go); a shared AAR takes it even with no resources, and
  even with `optimize_aars` on (shared AARs skip the strip —
  `sharedAarPaths` in `stageShippedAars`; the flag is carried
  across the `repackageAars` swap).
- Plain JAR → `<package>/files/<file>.jar` + `"libraries"`.
  `AttachAarLibs` skips non-`.aar` entries, so they stay in
  `libsNeeded`, and `GenerateClasses` reads each from
  `<extCompDir>/files/<name>` (`RUNTIME_FILES_DIR` is
  `"/files/"`) onto the app-build classpath and dexes it in. A
  JAR staged under `aars/` would never be picked up — do not
  "simplify" the two paths into one directory.
- The merge loop (`mergeToAndroidRuntimeJar`) checks the shared
  set first and `continue`s: a shared artifact never reaches
  the resource-AAR branch or the merge. Its transitive deps
  still merge normally (only the listed artifact ships whole).
- Failures are loud: an unresolvable entry, an invalid
  coordinate, two shared entries for the same `group:artifact`
  (any version), or a second version of a library already
  shipping whole (`recordShippedDepKey`, same `group:artifact`
  incl. packaging) all fail the build with the entry named —
  checked up front in `Run` (`validateSharedDeps`, after the
  sync) and again in the merge loop. A shared dep that is also
  in `dependencies:` is the same artifact, not a duplicate.
- The fingerprint needs no new code: it hashes the whole
  `aixfy.yml` plus `last_sync.json`, and `shared_deps:` is in
  both (SyncMetadata + `doProjectDepsNeedSync`).
- Honest limit (also in README): sharing only avoids the
  duplicate when every extension in the app shares the same
  library; if another extension merges its own copy into its
  `AndroidRuntime.jar`, only `relocate:` fixes that side.

## Config keys the build parses but ignores

`aixfy.yml` is strictly decoded (unknown keys are an error), but two
keys are parsed and deliberately never used by the build — they stay
accepted so old configs keep loading:
- `authors` (list) and `homepage` (string): accepted for Fast/Rush
  compatibility; the build does not read them. `aixfy create` no
  longer writes either key into new projects' templates.
- `name`, `package`, `language`: accepted for compatibility (other
  builders and hand-written configs carry them); the build reads the
  name/package from the source files and the language from the source
  file extensions, never from these keys. Strict decoding used to
  reject them, which broke ErrTest (whose fixture `aixfy.yml` carries
  all three) — and the rejection was silent, because `build.go` logged
  nothing on a `LoadConfig` error. Both are fixed: the keys are known
  fields now, and a config-load failure prints
  `Invalid aixfy.yml: …` before the build stops.
(The `authors`/`homepage` fields in `pkg/utils/migrate_rush_util.go`
are the *Rush* config's own keys, read only while migrating a Rush
project.) Do not document these two keys as working build options.

## `shadow_blocks` — implemented, PNG-only (decision round 2026-11-21)

`shadow_blocks` (bool) IS read by the build: `generateBlocklyImages`
(build.go) passes `cfg.ShadowBlocks` to `GenerateBlocksImages`
(`pkg/blocks/blocks_generator.go`), and the SVG renderer draws shadow
blocks (default-value sockets) when it is on (`pkg/blocks/blocks_svg.go`,
`pkg/blocks/shadow_blocks_test.go`). PNG-only: MIT components.json has
no Designer shadow support, and block PNGs are not shipped in the
`.aix` (docs only), so the flag changes generated docs images, never
the `.aix` bytes — verified live by the K12 matrix project 2026-11-22
(shadow on/off PNGs differ, `.aix` SHA identical). Flag off = all PNGs
byte-identical to before. The old note in "Config keys the build
parses but ignores" claiming it was never implemented predated the
decision round and was wrong.

## Jetifier (`aixfy jetify`, tools/jetifier.jar)

`tools/jetifier.jar` is a fat jar rebuilt from Google's official
Jetifier 1.0.0-beta10 standalone distribution — NOT the jar as Google
ships it: see `scripts/rebuild-jetifier-jar.sh` (it downloads the
official zip + ASM 9.11.1 from Maven Central, verifies hashes, and merges
them with `Main-Class:
com.android.tools.build.jetifier.standalone.Main`, so `java -jar
tools/jetifier.jar -i -o` keeps working). Re-run that script to
rebuild the jar; never hand-edit the jar.

Why ASM 9.11.1 instead of the ASM 8.0.1 beta10 ships: Jetifier is frozen
at beta10 (Sep 2020, no newer release), and ASM 8 caps at Java 14
(class major 58). The jar shipped before 2026-11-19 was older still —
ASM 6, cap Java 9 (major 53) — and Jetifier walks every nested archive
including `lint.jar` inside an AAR, so `aixfy jetify` crashed on stock
DepTest: `IllegalArgumentException` at
`org.objectweb.asm.ClassReader.<init>(ClassReader.java:160)`, because
`androidx.activity:activity:1.6.0` ships lint classes compiled to Java
11 (major 55). ASM 9.11.1 parses class files up to at least major 71 (majors
69–71 verified stripped live, 2026-11-23; majors 75 and 100 are
copied through with a warning, never failing the build); it replaced
ASM 9.7 (cap Java 23, major 67) in Batch B (2026-11-22), alongside
`tools/asm-9.6.jar` → `asm-9.11.1.jar` (the jar `obfuscate_strings`
and `deannotate` run on), because ASM <9.11 carries CVE-2026-110263 /
CVE-2026-110258 (local-only exposure: ASM parses class files from the
developer's own builds). The swap is safe:
the processor only uses the stable ASM surface (ClassReader,
ClassWriter, ClassVisitor, commons ClassRemapper), unchanged between
ASM 8 and 9. Regression test: `TestJetifierReadsModernClassFiles` in
`pkg/commands/jetify_fix_test.go` runs the bundled jar over an embedded
Java 17 class file — it fails with the old jar's exact exception, so if
it goes red the jar has regressed to an old ASM again.

## The 4 MB Designer limit is observed behaviour, not MIT source

The 4 MB extension-size limit is what the live Designer enforces
when an extension is imported — it is NOT stated anywhere in the MIT
App Inventor source. Do not write in docs that MIT's source imposes
it, and do not cite a source file for it. (Related: `classes.jar`
still ships inside the `.aix` even though the *build server* never
reads it — the server builds APKs from `files/AndroidRuntime.jar`
only. But `classes.jar` is the DEX the MIT AI2 Companion loads for
live testing: `ReplForm.loadComponents` throws "Extension does not
exist" without it, and `AssetFetcher` special-cases
`.../external_comps/.../classes.jar`. The two jars are not
duplicates — `classes.jar` holds only `classes.dex`, while
`AndroidRuntime.jar` holds the `.class` files — so removing
`classes.jar` would break Companion testing to save ~19% of a small
.aix. Verified 2026-11-19 against appinventor-sources; see the
comment on the D8 `--output` in `pkg/commands/build.go`.)

## Unmaintained Go dependencies (gg + freetype + oksvg + rasterx) — accepted risk, do not swap blindly

`go.mod` pins four unmaintained libraries, all used only by the
block-image renderer (`pkg/blocks`):

- `github.com/fogleman/gg v1.3.0` (last release 2019) — the 2D drawing
  context in `blocks_rasterizer.go`: `NewContextForImage`,
  `DrawCircle`, path ops (`MoveTo`/`LineTo`/`ClosePath`/`Fill`),
  `SetHexColor`, `SetFontFace`, `DrawString`. It also depends on
  freetype itself (`freetype/raster` for path filling,
  `freetype/truetype` in util.go), so freetype stays in the module
  graph as long as gg does.
- `github.com/golang/freetype v0.0.0-20170609003504-e2365dfdc4a0`
  (2017) — only `truetype.Parse` / `truetype.NewFace`, in
  `blocks_svg.go` (`loadFont`, the face behind `MeasureTextWidth`)
  and `blocks_rasterizer.go` (`getFontFace`). The faces are created
  with no `Hinting` set, which freetype treats as `HintingNone`.
- `github.com/srwiley/oksvg v0.0.0-20221011165216-be6e8873101c`
  (2022) and `github.com/srwiley/rasterx
  v0.0.0-20220730225603-2ab79fcdd4ef` (2022) — the SVG parser and
  rasterizer in `blocks_rasterizer.go`: `oksvg.ReadIconStream` parses
  the generated block SVG, `rasterx.NewScannerGV`/`NewDasher` draw
  it into the PNG. Same exposure class as gg/freetype below: small,
  stable, pure Go, and they only ever parse the project's own
  locally generated `components.json` SVGs and draw block PNGs — no
  network, no untrusted input — so they are accepted risk on the
  same terms, not a call to swap them.

Evaluated 2026-11-19 (pre-release round) and rejected — do not redo
any of these without new evidence:

1. `github.com/gogpu/gg` (active fork, MIT, v0.52.x by Nov 2026) —
   NOT a drop-in: `SetFontFace` does not exist on its Context,
   `DrawString` is not a Context method, it pulls a whole GPU
   ecosystem (`gogpu/wgpu`, `naga`, `go-text/typesetting`) into a CLI
   that draws a few PNGs, it is pre-1.0 with an explicitly
   still-evolving API, and its Vello-inspired rasterizer would change
   every block PNG. Checked against v0.27.1 source in the module
   cache.
2. `golang.org/x/image/font/opentype` (maintained, BSD, already a
   dependency via x/image v0.43.0) in place of `freetype/truetype` —
   the API is near-identical (`opentype.Parse` /
   `opentype.NewFace` with `FaceOptions{Size, DPI, Hinting}`), and a
   swapped build compiles and passes `go vet` / `go test`, BUT it is
   NOT pixel-compatible. Measured on the real AdMob + HelperTest2
   `components.json` files (636 PNGs across the 4 platforms): ALL 636
   changed — 60 changed dimensions (blocks 2–3 px narrower, because
   opentype advances differ from freetype's) and the other 576 differ
   in 5–16% of pixels (max channel delta up to 217: different glyph
   antialiasing). Block widths come from `MeasureTextWidth`, so
   geometry as well as rendering changes, and every committed docs
   image (AdMob 139, OneSignal 80) would need regenerating and
   re-checking by eye. The user already reverted one block-rendering
   change (the 2026-11-18 SVG rework) for visual mismatch — do not
   ship a silent re-render.
3. Vendoring gg + freetype — rejected: the same unmaintained code,
   just copied in. It buys nothing (the pins + `go.sum` already pin
   the exact bytes) and adds a maintenance surface nobody owns.

Why keeping them is safe enough for now: all four libraries are small,
stable, pure Go, and only ever parse a local system font file or the
project's own locally generated `components.json` SVGs and draw block
PNGs — no network, no untrusted input. `govulncheck ./...` on 2026-11-19 (Go 1.27.4):
0 vulnerabilities affecting this code; the advisories it does list
are in x/net, x/text, x/image and x/sys — none of them gg or
freetype, and none of them called by this code.

Revisit when ANY of these happens: a CVE / Go advisory names gg,
freetype, oksvg, or rasterx (re-run `govulncheck`); a Go release stops compiling them;
a maintained fork appears that is API-identical AND regenerates the
AdMob + HelperTest2 block PNGs byte-identically; or the block
renderer is rewritten for another reason anyway. The verification
bar for any future swap: `go vet ./...` clean,
`go test -count=1 ./...` green, and block PNGs byte-identical for
AdMob and HelperTest2 (regenerate with a small harness calling
`blocks.GenerateBlocksImages` on their `components.json` files and
compare against the PNGs in the AdMob / OneSignal working copies —
the baseline harness reproduces AdMob's generated PNGs
byte-identically, so any diff is the swap's fault, not the harness).

## Dependency sync: skip when empty, stream when busy (UX round item 4, 2026-12-02)

A fresh zero-dependency build used to spawn the Gradle launcher JVM +
daemon (distribution extract, first daemon, repo metadata fetches) for
an empty dependency list and sit silent for minutes — the captured
output only surfaced on failure. Two fixes, both in `pkg/commands/deps.go`
(+ `pkg/utils/process_runner.go`, `pkg/resolver/resolver.go`):

- Skip: `projectSyncCoords(cfg)` collects the remote roots
  (`dependencies:` + `shared_deps:` as compile, `provided_dependencies:`
  + `compile_time:` + `override:` as provided, local `.jar`/`.aar`
  entries excluded — they resolve from `deps/` directly — plus the two
  Xtend runtime libs when `xtend: true`, so an Xtend project always has
  something to sync). When both lists are empty, RunSyncWithOptions
  spawns neither resolver: it only prunes the per-project
  ExtensionDepsBox to the empty set (`Retain(nil)` — a removed
  dependency's artifacts must not linger and get merged) and saves
  `last_sync.json` as usual, so the next build knows the empty set is
  current. A later `aixfy.yml` edit that ADDS a dependency changes the
  recorded lists, so `doProjectDepsNeedSync` fires again and the sync
  runs — "no deps" is never cached as a fact, only as a last-sync
  snapshot. The empty "Syncing dev-dependencies" / "Syncing project
  dependencies" task lines are gone too: no task line when there is
  nothing to sync.
- Stream: `runCombined` (`process_runner.go`, `captureOutput`) forwards
  each line to `LogCallback` live while still returning the whole
  output — the Gradle site sets it to `ParseAndLog`, so task headers
  and BUILD SUCCESSFUL stream as they happen and the full log is still
  in the error on failure. The generated resolver script's
  `printDependencyPaths` task also printlns per configuration
  ("Resolving downloadDependencies (N direct)..." /
  "Resolved N artifact(s) ..."), because the Tooling API reports
  download progress through its own listener, not through the stdout
  this tool captures — without those lines a cold sync would still be
  silent inside the task. The Maven path logs "Resolving <coord>" per
  declared root plus "Downloaded <coord>" per file that actually comes
  over the network (`ArtifactResolver.OnDownload`, fired in
  `DownloadArtifact`/`DownloadSourcesJar` only on a remote fetch, never
  on a local-store hit), via `syncArtifacts`.
- Launcher flag trap (found live 2026-12-02): the Gradle launcher jar
  (`aixfy-gradle-package`, a Tooling API client) accepts only a small
  flag set and FAILS LOUDLY on anything else — `--console=plain` broke
  every Gradle sync with "unknown flag". It also accepts-but-ignores
  `-q`/`--parallel`/`--no-problems-report`, so `-q` never quieted
  anything; the silence was the capture, not the flag. Do not re-add
  console/quiet flags; the flags are pinned by `TestGradleResolverArgs`.

## Fast/Rush migration completeness (2026-12-23, LabelView)

A real Fast project (LabelView) failed its first migrated
build three ways; all fixed, do not regress:
- fast.yml settings were dropped/flipped: R8, gen_docs,
  shadow_blocks, auto_version, filter_mit_classes, desugar_dex
  never carried over, deannonate:true became false. FastConfig
  now parses them as *bool and ScaffoldExtras carries them
  (declared false stays false). Fast allows proguard+R8 both
  true; migration keeps R8 only, with a note.
- Fast's own template proguard-rules.pro contains the typo
  -dontskipnonpubliclibraryclassmember (missing s).
  utils.FixProguardRuleTypos corrects known typos at migration
  (file rewritten, note printed) and at build time (gathered
  rules corrected in memory, warning; author's file untouched).
  The Fast %packageName% placeholder in rules resolves to the
  project manifest package in gatherProguardRules.
- Fast positional annotations @SimpleFunction("desc") and
  @IsColor("white") do not compile against MIT annotations.
  utils.RewriteFastStyleAnnotations rewrites them
  (description = ..., @IsColor @Shadow("white")) at migration
  and at build pre-compile checks with a warning, so projects
  migrated by older Aixfy also build.
- runtime/annotations.jar was missing Shadow, DefaultValue,
  ShadowType, DefaultValueType entirely — @Shadow never
  compiled. Added from the processor build classes (1980
  timestamps); regenerate the tools manifest after jar edits.

## APK payloads are solid XZ (2026-12-25)

The three setup payloads (CLI bundle, bootstrap, native
toolchain) ship as `*.tar.xz` assets, not zips: one solid XZ
stream over a tar, so repeated class bytes across jars are
paid once. APK 557 MB -> about 311 MB, nothing dropped, no
first-use download. Big jars inside ride in stored-entry form
(pax header `aixfy.repack=zip`, nested zips too) so the XZ
dictionary sees through them; setup (`BundleExtract`)
streams the tar to disk and repacks those jars deflated on
the way. Stored entries must carry preset sizes, never data
descriptors — Java's ZipInputStream refuses those. Without
an `xz` encoder on the packaging machine the old plain zip
assets ship and setup reads either form. Conversion results
cache by source hash in `~/.cache/aixfy/payloads` (preset 6
takes minutes on the bundle). `cli/aixfy-payload.info`
carries uncompressed totals + bundle entry sizes for space
checks and delta planning; `cli/bundle-manifest.json` is the
next manifest, read before streaming. Because a repacked jar
is not byte-identical to the shipped one, jar security and
the bundle manifest hash zip-like files canonically (entry
names + contents, recursively — `pkg/jarsecurity/canonical.go`,
`scripts/canonical_hash.py`); `VerifyJar` accepts the plain
file hash or the canonical one, and the desktop tools
manifest keeps plain hashes so older binaries still upgrade.
The XZ decoder is XZ for Java 1.9 (public domain) in
`apk/Aixfy APK/shell/libs/xz.jar`, on the shell javac
classpath and in the D8 inputs. Small APK assets deflate;
payload archives and native libs stay stored.
