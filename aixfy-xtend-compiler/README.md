# aixfy-xtend-compiler (AixfyXtend)

Aixfy's own Xtend compiler driver: our package, our JAR, our CLI —
driving Eclipse's Xtend 2.38.0 engine in-process.

- Package: `com.riaddeveloper.aixfy.xtendcompiler`
- Main class: `com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt`
- Version: 1.0.0 — Xtend engine: 2.38.0
- Output: `compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar`
  (fat jar: driver + engine, ~26 MB)

## What is ours, what is Eclipse's

Ours: the driver — CLI parsing, logging, the Guice wiring, and the
failure signal. The driver subclasses `XtendBatchCompiler` and counts
ERROR issues, so a run fails even when the engine's `compile()`
returns true while errors were reported (Eclipse's `Main` exits 0 in
that case — a missing `xbase.lib` logs errors yet exits 0 with no
output). The driver is written deliberately dense (copy-protection
intent), but its behaviour is exactly the engine's for every
supported construct.

Eclipse's: the compiler engine itself — Xtext, Xbase, EMF, Guice,
ANTLR, ECJ and the Xtend core, 42 artifacts, ~26 MB, redistributed
unmodified inside the fat jar under the Eclipse Public License 2.0.
The engine's license/notice files are kept in the jar, and the jar
carries a generated `META-INF/AIXFYXTEND-NOTICE.txt` listing every
bundled component with its license. This is not a from-scratch
compiler and must never be described as one: a full reimplementation
is a multi-year job (see
`~/workspace/aixfy-cli-go-analysis/xtend-compiler-design-2026-11-23.md`).

## Rebuild

On a normal machine (Gradle works there):

```
cd aixfy-xtend-compiler && ./gradlew shadowJar   # or gradle shadowJar
```

In this sandbox Gradle's daemon TCP is blocked, so rebuild by hand
like the Kotlin driver:

```
scripts/rebuild-aixfyxtend-jar.sh
```

It compiles the driver with kotlinc 2.4.21, merges the 42 engine jars
with Python `zipfile` (first-wins on duplicates, `META-INF/services`
concatenated + deduped, signatures + `module-info.class` dropped,
deterministic 1980-01-01 timestamps), and smoke-checks the jar
(`--version`, a good file compiles, a broken file exits 1).

## Use

```
java -jar compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar \
  --cp <project-classpath> --out <gen-dir> <src-dirs>
```

Exit code is 0 only when compilation succeeded with zero ERROR
issues. `--help` prints the full option list.
