# How Aixfy compares with Rush and Fast

Aixfy, Rush and Fast all build MIT App Inventor extensions, so they solve
the same problem and share the same vocabulary: `aixfy.yml` / `rush.yml` /
`fast.yml`, `build`, `sync`, `migrate`, `jetify`. The tools themselves are
built very differently. This page states the facts, so nobody has to take
anyone's word for it.

## At a glance

| | Aixfy | Rush 2.1.2 | Fast 8.3.0 |
|---|---|---|---|
| CLI written in | Go | Dart | Java (closed source) |
| License | MIT, free, no license key | GPLv3 | Custom, restrictive; per-device license token for premium |
| Dependency engine | Gradle 9.9.3 **or** built-in Maven (Go client) | Own Dart Maven resolver; no Gradle | Gradle 8.14.7 **or** Maven (premium-gated) |
| Config | `aixfy.yml` | `rush.yml` | `fast.yml` |
| Metadata | `@DesignerComponent` in your code (App Inventor's own annotations) | `rush.yml` + own `@Extension` annotation | `@DesignerComponent` in your code |
| `aixfy doctor` / diagnostics | Yes — `doctor` checks the whole toolchain; build errors come with "what went wrong" + a fix hint | No doctor command | No doctor command |
| Watch mode | Yes — `aixfy build --watch` | No | No |
| Versioned `.aix` output | Yes — `<package>-v<version>.aix` | No | No |
| Per-project JDK (`java_home`) | Yes, free (the Gradle daemon still uses the system JDK) | No — deliberately out of scope | Yes, but premium-only |
| Library relocation | Yes — opt-in per package (`relocate:`), own ASM relocator | Yes — private libraries relocated by default, own Java relocator | Yes — premium-only (Package Relocator, since 7.0.0) |
| AARs with resources | Yes — ship whole under `<package>/aars/`, listed in build infos | Yes — resource AARs repacked and shipped | — |
| Repackaging resource AARs | Yes — `repackage_aars:` renames classes, resources (prefix `<ext-pkg-with-dots-as-underscores>_repacked_`, e.g. `com_example_ext_repacked_`) and manifest under your own package | Yes — private AARs repacked (`<ext-pkg>_repacked_` resources) | — |
| Shared dependencies | Yes — `shared_deps:` ships a library whole (AAR under `<package>/aars/`, plain JAR under `<package>/files/`), so several extensions in one app share one copy | — | Yes — since Fast 8.0.0 |
| Override a dependency version | Yes — `override:` replaces a provided library (compile classpath and merge) | — | Yes — `override:` since Fast 8.0.0 |
| Incremental builds | Yes — unchanged projects skip in ~1s with the built-in Maven resolver, ~3–8s with the Gradle resolver; `--force` rebuilds take ~15–30s (PropTest/DepTest) to ~90s (AdMob) | — | — |
| Unit tests (`aixfy test`) | Yes — JUnit 5 console runner, JUnit 4 tests too, `--init` scaffolds one test file per component | — | — |
| `deps outdated` | Yes — lists newer stable versions, `-u` updates `aixfy.yml` and re-syncs | — | — |
| Source analyzer rules | Yes — duplicate blocks, bad block types, `@Uses*` annotation mistakes, min-SDK API use, naming conventions, dispatchEvent errors, before compiling | — | — |
| Block images | Yes — `build -b` renders per-block PNGs + a combined `blocks.png` per platform + a per-builder `components.png` with the whole extension's blocks | — | Yes — `build -b` renders `blocks.png` + per-builder `components.png` |
| Copy blocks to clipboard | Yes — `aixfy copy` (Blockly XML) | — | Yes — `fast copy` |
| Multi-component projects | Yes — `aixfy add` scaffolds another component in the same project | — | Yes — `fast add` (since 8.3.0) |
| Reproducible builds | Yes — pinned timestamps, `SOURCE_DATE_EPOCH` honoured, checked in CI | — | — |
| CI | GitHub Actions (Linux / Windows; macOS on release tags) | GitHub Actions | — |
| Migration | `aixfy migrate` reads Rush, Fast, template and AI2-source projects | `rush migrate` (Rush 1.x → 2.x) | `fast migrate` reads Rush, template and AI2-source projects |

Versions checked 2026-11-17, Rush and Fast re-checked 2026-12-04: Rush from
[github.com/shreyashsaitwal/rush-cli](https://github.com/shreyashsaitwal/rush-cli)
— 2.1.2 is the version in Rush's main branch, released 2026-10-21
(the latest release; 1.2.5 was the latest of the 1.x line, Dec 2021). Fast from its wiki and
release notes
([github.com/jewelshkjony/fast-cli](https://github.com/jewelshkjony/fast-cli)).
Fast 8.1.1 (12 Nov 2026) updated the Gradle resolver to 8.14.7
(Fast `ReleaseNotes.md`); 8.3.0 is the latest version that could
be verified (Kodular Community topic 275623, post #142, 3 Dec
2026; built 04.12.26.00.22), adding `fast add <component|helper>`
to create a new component or helper enum in a project. Fast 8.2.0
(same post) added Haxe source support (except component classes), a
`fast check <file|url>` command for inspecting extension metadata,
automatic SHA-256 checksums for built extensions, and faster builds;
`@DesignerComponent` `version` is deprecated and `auto_version` was
removed from `fast.yml`. Fast 8.0.0 (same topic, post #555,
29 Oct 2026) added `shared_deps` (the same idea as Aixfy's, above),
`override`, and renamed `filter_mit_classes` to
`omit_provided_classes`.

Build times re-measured 2026-11-19 (binary built from HEAD `c1beb2e`,
Go 1.27.4 / JDK 17, Linux sandbox, 1.5 shared CPUs): skip timed on
unchanged projects, 2–5 runs each — Maven resolver 0.07–0.3s, Gradle
resolver 2.8–7.8s. Re-measured 2026-11-23 (HEAD 8944feb, Linux sandbox, 6 runs, two binaries): the Maven skip now takes ~1.0–1.4s, not 0.07–0.3s — the table above uses the new figure, and the old "~0.1–0.15s" figure no longer holds. With the Gradle resolver the skip costs seconds,
because the pre-skip dependency-sync check goes through Gradle.
`--force` rebuilds with dependencies already cached, 2–5 runs each:
PropTest 13–28s, DepTest 29–34s, AdMob 86–89s. A first build on a
cold dependency cache is dominated by downloads, not compiling
(AdMob took 527s while Maven Central was rate-limiting), and one
DepTest `--force` run failed after 516s in the same rate-limit storm,
so cold-cache times are not in those ranges.

## The parts are not the same parts

- **CLI.** Aixfy is Go (cobra). Rush is Dart. Fast is a Java jar whose
  source is not public. Three languages, three codebases — there is no
  shared code to copy.
- **Annotation processor.** Aixfy's processor is
  `com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor`; Rush's is
  `io.github.shreyashsaitwal.rush.ExtensionProcessor`. The annotations
  themselves (`@DesignerComponent`, `@SimpleFunction`, …) are App
  Inventor's own public API — every builder ships them, the same way
  every Android app ships `androidx` annotations. Using App Inventor's
  API is not using Rush's or Fast's code.
- **Dependency resolution.** Aixfy's Maven engine is a Go client that
  speaks the Maven repository protocol (POM parsing, version ranges,
  checksums). Rush has its own Dart resolver package. Fast uses the
  Apache Maven Artifact Resolver. Different implementations of the same
  public protocol.
- **Gradle.** Aixfy drives Gradle 9.9.3 through the Gradle Tooling API
  from a Kotlin launcher jar. Rush does not use Gradle at all. Fast's
  Gradle side is on the 8.14.x line.
- **Desugarer and compiler driver.** Aixfy's desugarer is a clean-room
  ASM tool written for this project, and AixfyC is its own Kotlin
  compiler driver. Neither exists in Rush or Fast in this form.

## Why the config files look similar

`aixfy.yml`, `rush.yml` and `fast.yml` share key names (`dependencies`,
`repositories`, `excludes`, `desugar_dex`, `kotlin_version`, …) because
they all describe the same thing: an App Inventor extension build. The
keys name App Inventor concepts (min SDK, compile SDK, AARs, manifest
merging), not anyone's invention — and Aixfy deliberately reads the
other formats so `aixfy migrate` can bring an existing Rush or Fast
project over. Reading a format for compatibility is the same thing Fast
itself does with Rush projects, and Rush does with Rush 1.x projects.

## Answers to the questions that come up

**"You copied Rush / Fast."**
The CLI is Go; Rush is Dart, Fast is closed-source Java. The processor,
the resolver, the desugarer and the compiler driver are Aixfy's own
code, in Aixfy's own packages. What is shared is the problem domain:
App Inventor extensions, its public annotation API, and the Maven
repository protocol. Nobody owns those.

**"Then why does it work the same way?"**
Because the job is the same: take Java/Kotlin source, run App
Inventor's annotation processor, compile, dex, and pack a `.aix`.
Any tool that does this job will have `build`, `sync`, `clean`,
`migrate` and `jetify` — the same way every text editor has open,
save and find.

**"Why do you have `migrate rush` / `migrate fast` commands?"**
To help people move *away* from those tools, with their projects
intact. Migration commands name the source format — Fast has the same
command for Rush projects. A migrator is not a copy; it is the
opposite: proof the tools are different enough that moving takes work.

**"Give us credit."**
Aixfy credits what it actually uses: App Inventor (the platform and
its annotation API), Gradle, Maven Central, and the open-source
libraries listed in the project. It does not contain Rush code (GPLv3)
or Fast code (closed source), so there is nothing of theirs to credit.
The MIT license in this repo is Aixfy's own.

**"Your config keys match Fast's."**
Some do, because Aixfy reads `fast.yml` files when migrating them —
the aliases are marked in the code (`// fast-cli alias`). The rest of
the config is Aixfy's own, and the template documents every key.

## If someone challenges Aixfy

Don't argue, don't admit anything, don't delete anything. One short,
factual reply is enough — paste-ready:

> Aixfy is written in Go from scratch — different language, different
> code, different packages from Rush (Dart) and Fast (closed-source
> Java). What looks the same is the App Inventor extension format
> itself: every builder produces the same project layout and the same
> .aix package, because that's what App Inventor requires. The full
> comparison is in docs/COMPARISON.md in the repo.

If a claim ever goes formal (a DMCA notice, a moderator complaint),
it has to name specific copied code — and there is none. The evidence
is in this repo's history and in `~/workspace/aixfy-cli-go-analysis/`
(the Rush and Fast research reports and the overlap analysis).
