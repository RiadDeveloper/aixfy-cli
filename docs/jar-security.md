# Jar security — design

**Status:** implemented 2026-11-24 (HEAD: see `git log --oneline -1`). Read this
before touching any of the seven own jars, the manifest, or the signing keys.

## Goal

The tool's own jars must never run outside the aixfy CLI. If someone takes a
jar file, they must not be able to use it. Every own jar carries a signature;
a jar whose signature is missing or tampered must refuse to run. Decompiled
jar code must be unreadable. Everything must keep working exactly as before.

Own jars (scope — only these):

| Jar | Source | Shipped as |
| --- | --- | --- |
| Annotation processor | `aixfy-annotation-processor/` | `tools/aixfy-processor.jar` |
| Desugar core | `aixfy-desugar-core/` | `tools/aixfy-desugar.jar` |
| Relocator | `aixfy-relocator/` | `tools/aixfy-relocator.jar` |
| Gradle launcher | `aixfy-gradle-package/` | `tools/aixfy-gradle-9.9.4.jar` |
| Kotlin driver (AixfyC) | `aixfy-kotlin-compiler/` | `compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar` (driver only, ~17 classes; the JetBrains engine jars ship unsigned in `compilers/kotlin-compiler/engine/`) |
| Xtend driver (AixfyXtend) | `aixfy-xtend-compiler/` | `compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar` (driver only; the Eclipse engine ships unsigned as `compilers/xtend-compiler/xtend-engine-2.38.0.jar`) |
| Category check (diagnostic-only, ungated — see §2) | `aixfy-category-check/` | `tools/aixfy-category-check.jar` |

The six jars above (all but the category-check jar) are the token-gated subset (see §2). The manifest itself covers the whole tool tree: the native `tools/aixfy-jvm-runner` binary (the Android JVM bridge, hash-checked by `VerifyJvmRunner` before every use), the six third-party apk AARs under `tools/apk-aars/`, and the ten precompiled one-shot classes under `tools/deannotate/`, `tools/obfuscate-strings/` and `tools/strip-debug/`.

NOT in scope: third-party engines (JetBrains Kotlin compiler engine, Eclipse
Xtend/Xtext engine — EPL-2.0, redistributed unmodified, attribution kept),
R8/D8, ProGuard, ASM, Jetifier, `desugar_jdk_libs`. Only our own driver /
wrapper code around them is hardened. Never obfuscate, encrypt, or re-sign
a third-party engine.

**Driver/engine split (2026-12-16).** The Kotlin driver used to ship as one
signed fat jar with the whole JetBrains engine merged in. jarsigner-signing
31k engine classes made the JVM verify a SHA-256 digest on every class load
and roughly doubled cold class loading (sandbox daemon cold start + warmup
21.9s → 10.4s after the split). The driver jar now holds only our classes
(signed, obfuscated, token-gated as before); the nine engine jars
(compiler-embeddable, annotation-processing-embeddable, stdlib, reflect,
daemon-embeddable, script-runtime, coroutines, trove4j, annotations) ship
unsigned, byte-identical to upstream, in `compilers/kotlin-compiler/engine/`,
in the old merge order on the classpath. The Go side hash-verifies every
engine jar against the signed manifest (strict: unlisted refuses) before
any JVM spawn — a missing or tampered engine jar fails loudly and never
silently falls back to the stock compiler; only a wholly absent driver jar
keeps the old KaptCli fallback. A legacy fat driver jar (pre-split install)
is still recognised and run as-is. The daemon fingerprint and the compile
cache key hash the driver plus every engine jar. The Xtend driver got the
same split the same day: the driver jar holds only our classes (signed,
obfuscated, token-gated), and the Eclipse engine ships as one unsigned
merged jar (`xtend-engine-2.38.0.jar` — merged, not 42 upstream files,
because the `META-INF/services` concatenation and the `plugin.properties`
key union with its EMF package-path copies are load-bearing), hash-verified
strictly against the signed manifest before any spawn, with the same
missing/tampered-fails-loudly and legacy-fat-jar rules. Sandbox Xtend
daemon cold start + warmup 6.4s → 3.2s after the split.

## Honest limits — read first

No client-side check can make a jar *impossible* to run for a determined,
skilled attacker with time. The jar must be readable on the machine to run at
all, so such an attacker can decompile it, patch the check out, extract a key
from the Go binary, or dump JVM memory. This design stops **casual reuse**
(someone copying a jar and running it) — the 99% case — and makes tampering
detectable. It is not DRM and must never be described as unbreakable. Do not
add a network check, licence server, or online activation to "fix" this limit
— that would change the tool's offline nature and create a new failure mode.

## Three layers

### 1. Signed hash manifest (enforcement — Go side)

The release already ships a tools manifest,
`AIXFY-tools-<version>.manifest.json`, in the format
`{"version": "...", "files": {"tools/x.jar": "<sha256>", ...}}` (see
`scripts/release.sh`). The manifest lists every file in the tool tree, not just the seven jars above. This design adds a
detached Ed25519 signature over the exact manifest bytes, shipped alongside
it, and verified by the Go tool at runtime:

- Release time: sign the manifest with the Ed25519 private key. The signature
  file ships alongside the manifest as a separate release asset, and
  `aixfy upgrade` copies both into the install dir.
- Install time (`aixfy upgrade`): verify the manifest signature before
  trusting the manifest; extracted files are already verified against the
  manifest (existing behaviour).
- Runtime: before invoking any own jar, the Go tool verifies the manifest
  signature with the Ed25519 **public key embedded in the Go binary** (a
  public key is not a secret — it may be committed), then SHA-256-hashes the
  jar on disk and compares it to the manifest. Any missing jar, hash
  mismatch, or bad manifest signature → loud failure, non-zero exit, `java`
  is never invoked.
- The manifest carries a key-id; the binary embeds a small key-id → public
  key map (one entry today). Rotation is NOT yet supported: no
  second-key plumbing exists — both generator scripts emit exactly
  one keypair, and the jars validate tokens against a single kid —
  so a rotated key today would make existing binaries refuse the
  new manifest (`unknown key_id`). A future rotation needs dual-key
  support in the embed scripts, the Go verifier, and the jars'
  token validation, shipped as one transition release that accepts
  old + new before dropping the old key.

Why a signed manifest instead of verifying native `jarsigner` signatures in
Go: Go's stdlib has no PKCS#7 parser, so native verification needs a
third-party library and is easy to get subtly wrong (partial verification,
unsigned entries, expiry). The manifest check is ~100 lines, stdlib-only
(`crypto/ed25519`, `crypto/sha256`), deterministic, and trivially testable.

### 2. Per-spawn token handshake (Go → jar)

Every time the Go tool spawns a child JVM that loads an own jar, it mints a
fresh one-time token and the jar validates it first thing, before any work.
Without a valid token the jar exits non-zero immediately and does nothing.

**Token format** (one token per spawn, not per run — a leak compromises one
spawn, not the whole build):

```
v1.<kid>.<base64url(nonce 32B)>.<unix-exp>.<jar-id>.<base64url(HMAC-SHA256)>
```

- `kid` — key id (rotation, see above).
- `nonce` — 32 random bytes from `crypto/rand`, fresh per spawn.
- `exp` — unix expiry, `now + 300s`. Validation happens at process start,
  so a long build needs no long-lived token.
- `jar-id` — binds the token to one jar/purpose, so a token minted for
  desugar cannot be replayed to the processor. Values: `processor`,
  `desugar`, `relocator`, `gradle-package`, `kotlin-driver`, `xtend-driver`.
- HMAC-SHA256 over the domain-separated string
  `aixfy-v1|<kid>|<nonce-b64>|<exp>|<jar-id>`. Never HMAC the raw nonce alone.

**Validation (Java, first thing at startup, before any work):**

1. Parse strictly; malformed / missing / empty token → exit non-zero
   immediately, generic error, **never echo the token** in logs or stderr.
2. `kid` known, `jar-id` matches this jar, `exp` in the future and not more
   than 360 s ahead (300 s lifetime + 60 s clock-skew allowance).
3. Recompute the HMAC and compare with `MessageDigest.isEqual`
   (constant-time). Never `String.equals` — it short-circuits and leaks the
   match prefix via timing.
4. On success, zero the token bytes after validation; don't keep it in a
   field that survives into heap dumps.

**Channel:** anonymous pipe on extra FD 3 on Linux — Go `os.Pipe()` +
`cmd.ExtraFiles`, Java reads one line from `/proc/self/fd/3`. Not in the
command line, not in the environment, not on disk. Env-var fallback
(`AIXFY_TOKEN`) on Windows and macOS, where FD inheritance for `java.exe` /
`javac.exe` is not reliable — same token format, documented as the weaker
path. Never pass the token as a command-line argument or a `-D` property
on a process command line (both are visible via `ps`). The processor reads
the token inside the `javac` JVM (in `AixfyProcessor.init()`); `javac`
itself is not expected to pass anything through.

**In-JVM handoff (kapt):** AixfyC and the processor run in ONE JVM (kapt
runs in-process inside the aixfyc JVM), and one spawn carries one
`kotlin-driver` token. The driver validates the token from FD 3, then
hands it to the in-JVM processor via the `aixfy.token` system property
set at runtime (`System.setProperty` — NOT a `-D` command-line flag, so
it never appears in `ps`). The processor fully re-validates the token
from the property (HMAC, expiry, jar-id) exactly as if it came from FD
or env — the property is a *channel*, not a trust flag, and a forged
value fails the HMAC. A consumer that validated FROM the property clears
it, so it is single-use inside the JVM. The processor accepts a valid
`processor` OR `kotlin-driver` token (dual jar-id acceptance — the
honest fix for the shared JVM; the token is still per-spawn and
time-bound). The daemon-tools jar likewise accepts three jar-ids
(`javac-daemon`, `d8-daemon` OR `r8-daemon`): it ships all three
daemon mains in one jar, so a token minted for one daemon cannot
drive another. Every other jar accepts only its own jar-id. Only the
kotlin-driver ever *sets* the property: every other jar validates
its token and forgets it (FIMP-17) — a standalone jar has no
in-JVM consumer, so leaving a live token in a JVM-global property
would be pure exposure.

**Channel fall-through:** the Java reader tries FD → env → property in
order, and a candidate that fails validation falls through to the next
channel (FD 3 may be open to unrelated data in some environments — a
present-but-invalid candidate must not mask a valid token on another
channel). Acceptance always requires a fully valid token, so falling
through is sound. Token lines are capped at 4 KB (a token is ~112
chars; longer input is unrelated data).

**Shared secret:** embedded in the Go binary and in each jar, XOR-obscured
(never a plaintext literal — `strings` recovers those in minutes). Treat it
as **obscured, not secret**: a skilled attacker can extract it (Go string
recovery tooling exists; a debugger breakpoint after de-obscuring works too).
The secret alone is not enough — the attacker must also patch or bypass the
jar-side check. Never commit the secret or the key files; they are injected
at build time (see "Keys" below). A missing key at build time is a hard
failure, never a silent bypass or a committed test key.

**Replay:** a token captured within its 5-minute window *can* be replayed by
a same-UID attacker who already has ptrace/memory access. Accepted residual
risk, mitigated by the short window, the FD-3 channel, and per-spawn /
per-jar binding.

**The category-check jar is ungated on purpose.** `tools/aixfy-category-check.jar`
is a tiny diagnostic-only annotation processor the editors run at typing time
(see `pkg/commands/apt.go`): it reports a wrong `@DesignerComponent` category
with the same wording as the build error, and nothing else. It does NOT call
the token gate — the editors run annotation processors themselves (VS Code /
Eclipse through the factory path, IntelliJ through its annotation-processing
profile) and cannot mint a per-spawn token, so a gated jar could never run at
typing time. The gate is safe to skip here because the jar can do nothing but
report a diagnostic: it writes no files, reads no environment, loads no
classes, and only inspects annotation mirrors. It is hash-checked against
the signed tools manifest — but ONLY when the Go side writes the editor
files: `aixfy ide` / `sync` resolves it through
`LibService.CategoryCheckJar` (which verifies it) and wires the path into
`.factorypath` / `.idea/compiler.xml`. The editors themselves load that jar
directly on every keystroke with no hash check of their own, so a refused
or tampered jar is NOT stopped at typing time — instead, when the jar fails
verification, the Go side strips the stale wiring out of both editor files
with a loud warning (see `resolveCategoryCheckJar` and
`stripStaleFactorypathWiring` in `pkg/commands/deps.go`, and
`stripCategoryCheckFromCompilerXml` in `pkg/commands/apt.go`). It is
still jarsigner-signed for provenance. The full processor stays token-gated
and remains the build-time enforcement — never point an editor at it instead.

### 3. Obfuscation (ProGuard — own code only, except the check jar)

ProGuard renames/shrinks our classes so decompiled output is unreadable.
Rules per jar type:

- **Common:** keep entry points, `META-INF/services` files, and anything
  resolved by name at runtime (`ServiceLoader`, `Class.forName`,
  reflection, manifest `Main-Class`, annotation string values). Keep the
  mapping file (`-printmapping`) private, **never shipped** — it undoes the
  obfuscation. ProGuard does **not** encrypt string constants; secret
  material needs separate literal handling (see above).
- **Annotation processor (highest risk):** keep the processor class fully
  unrenamed (its FQCN is in `META-INF/services/javax.annotation.processing.Processor`);
  keep every annotation type the processor reads, including member names
  (matched by name via `getAnnotation()`); keep anything reached via
  `javax.lang.model` / `com.sun.source` reflectively. Since JDK 23, `javac`
  no longer auto-runs processors found on the classpath — they must be named
  explicitly; passing `-processor <fqcn>` is both the robust invocation and
  the obfuscation-safe one.
- **Jars run via `java -cp` with a `main` (desugar, relocator,
  gradle-package):** keep the main class FQCN + `main(String[])`, and the
  manifest `Main-Class` when launched via `java -jar`.
- **Driver jars (Kotlin, Xtend):** `-injars` = our driver classes only;
  `-libraryjars` = the engine jars + JDK. Never put engine jars in
  `-injars` — ProGuard would rename/shrink engine internals, break the
  engines, and (for EPL-licensed Xtend code) create redistribution problems.
  Keep the driver entry point and every method the engine calls back into.
- **Category-check jar: NOT obfuscated.** It is one tiny class whose whole
  logic is a single category comparison — renaming it would hide nothing,
  and the `META-INF/services` file must name its processor class anyway.
  Its protection is the manifest hash check at wiring time (see §2), not
  obfuscation.
- Processor + desugar were already obfuscated before this round; this round
  extends the same pattern to relocator, gradle-package (own classes only —
  the jar is ~140 MB of Gradle tooling API), and the two driver classes.

### jarsigner (provenance, not enforcement)

Every final shaded jar is also signed with `jarsigner` **after** shading and
obfuscation (shade first, sign last — shading breaks signatures; the rebuild
scripts already drop incoming signatures, which stays correct). RSA 3072,
`SHA256withRSA`. The rebuild scripts try a TSA timestamp first; when both
timestamp servers are unreachable (an offline sandbox blocks Java TCP),
they sign WITHOUT a timestamp and say so loudly — never a silent skip.
An untimestamped signature is still valid, but only until the
certificate expires (2051-11-18 for the Aixfy cert).
Verification is against the PINNED cert, not the default trust store:
the Aixfy cert is self-signed, so plain `jarsigner -verify -strict`
always fails with a PKIX chain error ("jar verified, with signer
errors", exit 4) — a TSA timestamp would not change that, because the
failure is the untrusted chain, not the timestamp. The gate is
`jarsigner -verify -strict -keystore <aixfy-signing.p12>` (see
`jarsec_verify_jar` in `scripts/jar-security-keys.sh`); the keystore
is `signing/jar-sign-keystore/aixfy-signing.p12` and the signer
cert fingerprint is
`61:EC:F7:FD:FB:71:29:20:32:89:08:E5:5C:91:DC:BC:56:28:7B:1C:E2:EE:BC:CF:D7:09:4D:71:D2:90:B5:62`
(CN=Aixfy, O=Riad Developer, C=BD).

This is provenance, not enforcement: the JVM does not refuse unsigned or
tampered jars by default, and the old `SecurityManager` enforcement is gone
(deprecated Java 17, removed JDK 24). The Go-side manifest check (§1) is the
enforcement point. Signing is still worth doing — tampering becomes
detectable by standard tools and by the JVM's lazy class-load check.

### Encryption — verdict: NOT done

Encrypted-at-rest jars were researched and deliberately **not** implemented:

- `javac` loads the processor through its own classloader from a real jar
  path — there is no hook to inject in-memory decrypted classes into
  javac's processor loader. The only workarounds are decrypting to a temp
  file (the plaintext jar is then on disk for the whole run — defeats the
  purpose) or reimplementing the compile via `javax.tools.JavaCompiler`
  in-process (a rewrite of the javac invocation that risks changing
  diagnostics, `-proc:only` behaviour, and classpath handling).
- A custom classloader for the other jars needs a bootstrap that holds the
  key (same extraction problem), plaintext bytecode exists in JVM memory
  (dumpable via `jmap` / heap dump / JVMTI agent), and it loses the
  `JarFile` signature verification a normal loader gives for free.
- The key lives on the same machine as the ciphertext, so a determined
  attacker extracts the key and decrypts offline anyway.

Obfuscation + handshake + Go-side hash check is the right trade: it stops
casual reuse without new launchers, new failure modes, or behaviour risk.

## Keys

Three pieces of key material, all created once, **never committed**,
backed up encrypted offline in at least two places (same rule as the
Android release keystore — losing them means new jars can never be
signed with the same identity, and already-shipped binaries will
reject jars signed with a replacement key unless they also pin the
new key):

1. **Ed25519 keypair** — signs the tools manifest. Private key used only at
   release time; public key embedded in the Go binary at build time
   (generated, never committed).
   Stored **outside the repo** in a protected directory on the build
   machine (0700, files 0600).
2. **HMAC token secret** (32 random bytes) + key-id — shared by the Go
   binary and all six jars; injected at build time, XOR-obscured, never a
   plaintext literal. Rotation via `kid` is NOT yet supported
   (see §1): the binary and the jars validate against a single
   kid, so a rotated secret today would make existing binaries
   refuse the new tokens. A future rotation needs dual-key
   support in the embed scripts, the Go verifier, and the jars'
   token validation, shipped as one transition release that
   accepts old + new before dropping the old key. Stored **outside the repo** with the
   Ed25519 keypair.
3. **RSA keystore (PKCS12, 3072-bit, 25-year validity)** — `jarsigner`
   code signing. It lives IN the repo at
   `signing/jar-sign-keystore/aixfy-signing.p12` (alias `aixfy`,
   `CN=Aixfy, O=Riad Developer, C=BD`, valid 2026-11-24 to
   2051-11-18) — but the `.p12` itself is gitignored and NEVER
   committed (see that directory's README.md). Keystore password
   is the user's chosen word (storepass and keypass), read from the
   `keystore-pass` file next to the keystore, never on a command
   line (visible in process lists) and never hardcoded in a
   script. Signer cert SHA-256 fingerprint:
   `61:EC:F7:FD:FB:71:29:20:32:89:08:E5:5C:91:DC:BC:56:28:7B:1C:E2:EE:BC:CF:D7:09:4D:71:D2:90:B5:62`.

The build-time plumbing lives in `scripts/jar-security-keys.sh` (resolves the
keys directory, generates the Go embed file, injects the secret into jar
builds). Builds fail loudly if the key material is missing. The exact
location is recorded there, not in this doc — do not copy key paths into
docs, issues, or release notes.

### CI

GitHub Actions has no key directory, so a fresh checkout cannot
compile (`pkg/jarsecurity/keys.go` is generated, never committed).
The workflow generates it from two **repository secrets** before
any `go build` step (`scripts/gen-jarsecurity-embed-ci.sh`):

- `AIXFY_JARSECURITY_PUBKEY_B64` — the Ed25519 manifest public key
  (public; stored as a secret only so the value is never
  transcribed by hand).
- `AIXFY_JARSECURITY_HMAC_OBSCURED_B64` — the XOR-obscured HMAC
  token secret. It MUST be the secret the shipped jars were built
  with: the jars verify per-spawn tokens against it, so a
  throwaway value would make every real build in CI fail at the
  token gate.

The Ed25519 PRIVATE key and the jarsigner keystore NEVER go into
CI as secrets: the release dry-run signs its manifest with
throwaway keys it generates itself. Key rotation must update both
secrets (regenerate the embed file locally, then set the secrets
from the same values); a rotated secret without updated jars
breaks every CI build at the token gate, and vice versa.

## Where the checks live (Go)

- **Manifest + hash verification** in the jar resolvers
  (`pkg/services/lib_service.go`: `ProcessorJar`, `DesugarJar`,
  `RelocatorJar`, `AixfycJar`, `XtendCompilerJars`, `CategoryCheckJar`,
  and the Gradle launcher lookup) — verify after resolving, before
  returning, so every caller gets a verified path. Verify the manifest
  signature once per process, then SHA-256 per jar. Cost is tens of ms.
  (`CategoryCheckJar` verifies only at wiring time — `aixfy ide` /
  `sync` writing the editor files — not on every keystroke; the
  editors run the jar themselves. See §2.)
- **Box fallbacks:** if the bundled jar is absent, the resolvers fall back
  to a cache-box artifact (existing behaviour, Maven checksum-verified).
  Those jars are outside the signed manifest — log a warning, do not fail.
  An attacker who can delete the bundled jar *and* plant a box artifact
  was already outside this design's threat model.
- **Token minting:** one token per child spawn, at each invocation site
  (`build.go` javac/desugar/aixfyc, `xtend.go`, `relocate.go`,
  `aarrename.go`, `deps.go` Gradle launcher, `test.go` Kotlin tests).
  The token rides FD 3 (Linux) or `AIXFY_TOKEN` (Windows/macOS).

### Go implementation notes (2026-11-24, HEAD: see `git log --oneline -1`)

All in `pkg/jarsecurity` (stdlib only), `pkg/utils/process_runner.go`
(`RunExecutableWithToken`), the resolvers, and the upgrade flow.
No behaviour change besides the security checks.

- **Key embed:** `pkg/jarsecurity/keys.go` is generated by
  `scripts/gen-jarsecurity-embed.sh` (`go generate
  ./pkg/jarsecurity`), sourcing `scripts/jar-security-keys.sh`. It
  holds the Ed25519 public key (base64), the kid (`k1`), the
  XOR-obscured HMAC secret, and the XOR key constant. The file is
  gitignored and never committed; a build without it fails at
  compile time. The public key is a single-entry key-id → key map
  (`embeddedPublicKeys`); rotation is not yet supported (see §1) —
  adding a second const pair alone would not work, because the
  token side still validates against a single kid.
- **Manifest field:** the manifest gains `"key_id"` (optional).
  A manifest without one verifies against the single embedded key.
- **VerifyJar policy** (`pkg/jarsecurity.VerifyJar`, cached verified
  manifest per process per install root): hash mismatch or bad
  manifest signature → hard error, the jar never runs. Three
  no-manifest cases only warn once per process and proceed — no
  manifest file (`ErrNoManifest`), manifest present but its `.sig`
  absent (`ErrNoManifestSignature`, hash still checked), jar not
  listed (`ErrNoManifestEntry`, e.g. the unversioned compiler
  fallback or a CacheBox artifact). Rationale: developer checkouts
  and pre-signing installs have no manifest; failing them would
  break every build that predates signing. Deleting the manifest
  to bypass the check is outside the threat model, same as
  planting a box artifact.
- **Upgrade policy:** the release's `<manifest>.sig` asset is
  downloaded and verified over the exact manifest bytes *before*
  the manifest is trusted; a bad signature refuses the upgrade.
  No `.sig` in the release → loud warning, proceed (jars are still
  hash-checked against the manifest, download checksum-verified).
  The `.sig` is stored next to the installed manifest
  (`.aixfy-tools-manifest.json.sig`); a stale one is removed when
  a release ships none. `applyToolUpdate` keeps its old signature
  for existing callers; `applyToolUpdateWithSig` carries the sig.
- **Token channel:** `TokenChildSetup` — Linux: `os.Pipe`, token +
  `"\n"` written, write end closed, read end in `ExtraFiles`
  (FD 3), env `AIXFY_TOKEN_FD=3`; parent read end closed right
  after `Start`. Windows/macOS: env `AIXFY_TOKEN`. Never a
  command-line argument or `-D` property. `VerifyToken` is the Go
  mirror of the Java validation (constant-time HMAC compare);
  the Java side is the enforcement point.
- **One token, two jars:** AixfyC and the processor run in ONE
  JVM (processor via kapt), so one spawn carries one token bound
  to `kotlin-driver`. The Java side resolves that by handing the
  token VALUE on, not a trust verdict: the driver passes it to
  the processor via the `aixfy.token` system property, and the
  processor fully re-validates it there (HMAC, expiry, jar-id —
  see `TokenGate.kt`), exactly like a token from FD or env. It
  never trusts the driver's validation; a forged property value
  fails the HMAC and is refused. The KaptCli fallback mints
  `processor` instead (the stock kotlinc engine validates
  nothing). Same shape in `test.go`.
- **Verified but tokenless:** `deannotateSources` hash-checks the
  desugar jar but mints no token — it runs the precompiled
  `Deannotate` class (hash-checked itself, like the StripDebug
  and ObfuscateStrings classes), not the desugar jar's code.
- **Deliberately skipped (no own-jar code runs there):** ProGuard /
  R8 / D8 and the R8 `--version` probe, the stock kotlinc/kapt
  fallback, the Eclipse Xtend-engine fallback, Jetifier, the ASM
  one-shot tools' source-launch fallback (`obfuscate_strings`,
  `strip_debug`, `deannotate` — the precompiled classes ARE
  hash-checked before they run), the JUnit console runner, `compileJavaTests`
  (`-proc:none`), and the `java -version` probes. `XtendCompilerJars`
  (sync-box Eclipse engine) is not manifest-verified either.

## Verification (must pass before any commit touching this)

- `gofmt` + `go vet` clean; full `go test ./...` green (15 pkgs).
- Byte-identical rebuild pins: AdMob --r8 1,653,870 B / `94f7c4f3…`,
  OneSignal --r8 3,882,100 B / `3a4ddc4e…`, OneSignal --proguard
  4,009,035 B / `b62aa5a7…`, XtendTest 9,064 B / `568cd1b3…`,
  PropTest --r8 6,040 B / `e994f4d4…`. (`--maven` resolver; sandbox Gradle is broken
  environmentally. `TMPDIR=~/workspace/.tmp`,
  `JAVA_HOME=~/workspace/tools/jdk-17`.)
- Negative tests, all must hold: (a) running an own jar directly with
  `java -jar` / `java -cp` without a token fails loudly and does nothing;
  (b) a tampered jar (one byte changed) is refused by the tool; (c) a jar
  with the signature stripped is refused; (d) decompiled output of an
  obfuscated jar is unreadable (spot-check with `javap` / a decompiler —
  names scrambled).
- Real-key fixture (`pkg/jarsecurity/testdata/real-key`,
  `TestVerifyJarRealEmbeddedKey`): a manifest signed with the real
  Ed25519 key, verified against the embedded public key with no
  test-key swap — so CI fails if the embedded key and the signing
  key ever disagree (a rotation slip or a typo in the CI secret).
  The private key never enters CI; only the public-safe signature
  is committed.
- 50-project matrix subset covering Java, Kotlin, Xtend, Native and
  Lifecycle (full matrix if time allows). Windows/macOS compile-check only,
  never claim run-tested.
- If any piece cannot be done safely without breaking behaviour, leave it
  out and say so honestly — never force it.

## Integration notes (2026-11-24)

- **Signing without a TSA timestamp (2026-11-24):** the jars in the
  tree ARE signed with `jarsigner` (RSA 3072, `SHA256withRSA`) from
  the keystore at `signing/jar-sign-keystore/aixfy-signing.p12`
  (password read from `keystore-pass`, alias `aixfy`), but WITHOUT a TSA
  timestamp: Java TCP is blocked in this sandbox, so
  both timestamp servers are unreachable from Java (curl reaches
  them fine). The rebuild scripts try the TSA first and fall back
  to no-TSA signing with a loud warning — never a silent skip.
  The signatures are valid until the certificate expires
  (2051-11-18). Plain `jarsigner -verify -strict` still fails for
  these jars (PKIX chain error, exit 4) because the cert is
  self-signed — a TSA timestamp would NOT fix that; verification
  is against the pinned cert (`jarsec_verify_jar`). A rebuild on
  a normal machine re-runs the same scripts and gets a TSA
  timestamp automatically when the servers are reachable. The
  manifest check (§1) is the runtime enforcement and does not
  depend on jarsigner; jarsigner is provenance only.
- **Manifest is install state, not source:** the signed manifest +
  `.sig` are installed by `aixfy upgrade` (or generated locally for a
  developer checkout) and live at the install root as
  `.aixfy-tools-manifest.json` / `.aixfy-tools-manifest.json.sig`. They
  are NOT committed — a developer checkout has no manifest and the tool
  warns once and proceeds (hash-checking is skipped, not faked). The
  enforcement activates when a signed manifest is installed, i.e. at
  the next release. Regenerate the manifest whenever a jar changes, or
  the tool refuses to run the changed jar (hash mismatch) — that is the
  check working, not a bug.
- **Gradle launcher rebuild is a bump:** `scripts/rebuild-gradle-launcher-jar.sh`
  uses the currently shipped jar (`tools/aixfy-gradle-9.9.4.jar`) as its
  base and swaps in the new version's tooling-api payload and embedded
  distribution. To bump Gradle again, set PREV_VERSION to the shipped
  version and GRADLE_VERSION to the new one. (A same-version rebuild
  would set both to the shipped version; then the swaps are no-ops
  and only the module's own classes change.)
- **Gradle `shadowJar` wiring for the three driver-obfuscation tasks**
  is in place in the build files but unverified (Gradle cannot run in
  this sandbox); the rebuild scripts are the tested path.
