# Aixfy architecture

This is the internal map of the Aixfy CLI: how everything works under the hood and exactly where each subsystem lives. For how to use the tool, see the [README](../README.md); for working notes, see [AGENTS.md](../AGENTS.md).

## Core architecture overview

Aixfy is a hybrid toolchain combining a Go-based orchestration engine (`aixfy-cli-go`) and a custom Kotlin-based annotation processor (`aixfy-annotation-processor`). It completely replaces Ant for App Inventor extension development.

### 1. The Go CLI pipeline (`pkg/`)

The main execution flow is implemented in Go. When `aixfy build` is invoked, the Go engine manages the entire lifecycle.

- `pkg/commands/` — the Cobra CLI entry points (`build`, `create`, `sync`, etc.).
- `pkg/config/` — parses and manages the `aixfy.yml` project configuration.
- `pkg/resolver/` — remote Maven dependency resolution, caching, and downloading (`.jar` / `.aar` extraction).
- `pkg/commands/build.go` — the core orchestration layer. It invokes `javac` and `kotlinc`, passes the source files to the annotation processor, and executes `d8` (D8 dexer) for converting Java bytecode to Dalvik bytecode.
- `pkg/analyzer/` — the static analysis engine. It runs six source-level rules before compiling (`BlockReturnTypeRule`, `UsesAnnotationsRule`, `DuplicateBlockRule`, `MinSdkApiRule`, `NamingConventionRule`, `DispatchEventRule`) and, once the annotation processor has finished, three post-compile rules over the generated `components.json` (`PropertyAlignmentRule`, `AssetIntegrityRule`, `NamespaceConflictRule`). Unrepresentable block types (for example `java.util.List`/`Map` in block signatures) are caught pre-compile by `BlockReturnTypeRule`, not post-compile. Version bumps are not a source rule: the version-bump guard runs after the build, diffing the new `.aix` against the previous one (see the README's "Version-bump guard" section).
- `pkg/blocks/` — the AST and data models for App Inventor components (Methods, Properties, Events) and SVG block generation (`blocks_svg.go`).

### 2. The annotation processor (`aixfy-annotation-processor/`)

Because App Inventor relies heavily on Java annotations (`@SimpleFunction`, `@SimpleEvent`, `@DesignerProperty`), Aixfy bundles a custom annotation processor (plain `javax.annotation.processing`). Kotlin sources compile with AixfyC, Aixfy's own Kotlin compiler driver (KaptCli is only the fallback when the AixfyC jar is absent); Java never uses Kapt. The processor also accepts Aixfy's short aliases for the MIT annotations (`@Component`, `@Designer`, `@Property`, `@Function`, `@Event` — same package, same attributes, same output); both spellings of one annotation on the same element is a build error. The short annotation classes live in the processor sources and are also added to `runtime/annotations.jar`, so they resolve on the extension compile classpath and in the editor exactly like the MIT ones.

- `aixfy-annotation-processor/src/main/kotlin/` — the source code for the custom annotation processor.
- How it works: during the `javac` or `kotlinc` phase, this processor reads the AST of the user's extension code and writes its definitions into `components.json`. Types that crash at runtime (like `java.util.List`/`Map` in block signatures) are caught before compiling by the Go analyzer's `BlockReturnTypeRule`, not by the processor itself.

### 3. The analyzer (linting)

One of the most important architectural improvements in Aixfy is `pkg/analyzer`.

Instead of letting `javac` blindly succeed and producing an `.aix` that crashes in App Inventor at runtime, the analyzer steps in twice. Before compiling, the source rules run: `BlockReturnTypeRule` rejects block signatures using types App Inventor cannot represent (for example `java.util.List` or `java.util.Map`), `DuplicateBlockRule` catches duplicate block names, `UsesAnnotationsRule` checks `@Uses*` annotations (an unknown `@Uses*` name, a `@UsesAssets` file missing under `assets/`, a `@UsesLibraries` name that is not a `.aar`/`.jar` file), `MinSdkApiRule` flags APIs newer than the project's min SDK, `NamingConventionRule` warns when component, block or parameter names break MIT's UpperCamelCase convention, and `DispatchEventRule` fails the build when an event method's `dispatchEvent` call names the wrong event or passes the wrong number of arguments. Version bumps are not checked here: the version-bump guard runs after the build, diffing the new `.aix` against the previous one. After the annotation processor finishes, the post-compile rules run over `components.json`: `PropertyAlignmentRule` (property naming and default values), `AssetIntegrityRule` (icons and declared assets actually exist), and `NamespaceConflictRule` (component name collisions). An ERROR rule aborts the build with a fatal error; WARNING rules only warn.

### 4. Bundled toolchain (the install root)

Aixfy bundles most of its own toolchain instead of relying on system-installed SDKs. It ships the exact versions of the tools it needs — except `javac`, which comes from your own JDK (`JAVA_HOME`/PATH), and `aixfy doctor` likewise needs a JDK installed to check against. (Building the CLI itself from source needs Go.)

- `tools/` — the annotation processor jar, the desugarer, the Jetifier, and the relocator.
- `optimizers/r8/d8.jar` — the modern Android dexer (R8/D8 9.5.33). ProGuard lives separately in `optimizers/proguard/` (`proguard-7.10.0.jar`).
- `compilers/kotlin-compiler/` — the AixfyC Kotlin compiler driver (fat jar wrapping kotlin-compiler-embeddable 2.4.21).
- `compilers/xtend-compiler/` — the AixfyXtend Xtend compiler driver (fat jar driving Eclipse's 2.38.0 engine).
- `platform/` — the bundled compile SDK (`android-36/android.jar`).
- `runtime/` — the App Inventor runtime APIs (e.g., `annotations.jar`, `AndroidRuntime.jar`).
- `javac` comes from the user's own JDK (`JAVA_HOME`/PATH); there is no bundled `javac` or `aapt2`.

## Where the features live

The features in [README](../README.md#features) map onto the
subsystems above like this (one line each — the README has the
user-facing detail):

- `sync build`, `upgrade --to`, the post-sync upgrade checker, `-a`
  alphabetical order and `--yml` config files: the CLI pipeline in
  `pkg/commands/` (`build.go`, `sync.go`, `upgrade.go`).
- Short annotations: the annotation processor (§2 above).
- `default_args`, `xmls:`, `res/` and `app_assets:`: Go-side merge
  steps in `pkg/commands/` (`default_args.go`, `xmls.go`, `res.go`,
  `app_assets.go`, `metadata.go`), writing into `components.json`
  and `component_build_infos.json` after the processor runs.
- `compile_sdk`: the build pipeline (§1) — the SDK the extension
  compiles against.
- `YailProcedure`: the processor (§2) — a procedure parameter
  becomes a block socket.
- `shared_deps`: the build pipeline (§1) — a shared library never
  merges into `AndroidRuntime.jar` and ships whole instead.
- Block images (`build -b`, `components.png`): `pkg/blocks/`.
- `uses-library` / `profileable`: the manifest merge in the build
  pipeline (§1) — see [AGENTS.md](../AGENTS.md#manifest-elements-uses-library-and-profileable).

## How a build works (end-to-end)

1. **Command invoked**: `pkg/commands/build.go` starts the process.
2. **Config read**: `pkg/config/` parses `aixfy.yml`.
3. **Dependency sync**: `pkg/resolver/` ensures all required `.jar` files are present in the local cache.
4. **Compilation**: `pkg/commands/build.go` drives `javac`, the AixfyC Kotlin compiler driver, or the AixfyXtend driver.
5. **Metadata generation**: the `aixfy-annotation-processor` generates `components.json`.
6. **Linting check**: `pkg/analyzer/` reads `components.json` and runs all registered rules. If a rule fails (e.g., `Block Return Type Check`), the build is aborted immediately. (The source-level analyzer rules run even earlier, before compiling; the incremental-build skip runs before that.)
7. **Shrink and strip**: before dexing, `pkg/commands/build.go` rewrites the merged jar — `obfuscateStrings` on the extension's own classes (before the merge), `relocateArtJar` for `relocate:` (after the merge), `stripKotlinMetadata` (before either shrinker), then `execR8` / `execProGuard`, with `stripDebugAttributes` on the R8 output.
8. **Dexing**: if linting passes, the `.class` files are sent to `d8` to be converted to Android DEX format.
9. **Packaging**: the `.dex` files, `components.json`, and any `assets/` are zipped into the final `.aix` file in the `out/` directory.
