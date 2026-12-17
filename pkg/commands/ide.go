// VS Code / JetBrains kotlin-lsp editor support.
//
// `aixfy create` already generates IntelliJ .idea/ and Eclipse
// .project/.classpath, refreshed by `aixfy sync`. This file adds the
// same for VS Code (Red Hat Java) and for the free JetBrains kotlin-lsp
// server, driven off the exact classpath javac compiles against.
//
// No R.java stub is generated anywhere here: R cannot compile in
// extension code — the App Inventor build server generates the real R
// at app-build time.

package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// compileClasspath returns the jars the extension compiles against:
// project dependencies in compile/provided scope, plus the Kotlin
// runtime when the project uses Kotlin. This is the shared logic behind
// BuildCommand.buildCompileClasspath; the javac classpath is this list
// plus the annotation processor jar (compileJavaFiles appends it — see
// build.go), which is a build tool, not a compile dependency, so it is
// deliberately not part of the editor classpath. On Kotlin runtime
// resolution failure warn is called if non-nil and compilation continues
// without the runtime jars, mirroring the old build behaviour.
func compileClasspath(lib *services.LibService, cfg *config.Config, warn func(string)) ([]string, error) {
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return nil, err
	}
	return compileClasspathWithDeps(lib, cfg, deps, warn, true)
}

// compileClasspathWithDeps is compileClasspath over an already-resolved
// dependency set (B-IMP-1): refreshIDEFiles resolves once and passes
// the same deps here and to classpathSourcesWithDeps instead of each
// resolving the same ExtensionDependencies(cfg, true, true, true)
// a second and third time.
//
// strict is the build path (compileClasspath): a ClasspathJars error
// fails loudly (D-P2-18), because compiling against a partial
// classpath ships an .aix missing that artifact's classes. The editor
// path (refreshIDEFiles) passes false: editor files are best-effort
// (A-P2-11 pattern), so it warns loudly and keeps the jars that did
// resolve instead of dropping the whole compile classpath.
func compileClasspathWithDeps(lib *services.LibService, cfg *config.Config, deps []resolver.Artifact, warn func(string), strict bool) ([]string, error) {
	closure, closureErr := lib.ExtensionDependencies(cfg, false, false, true)
	return compileClasspathWithDepsAndClosure(lib, cfg, deps, closure, closureErr, warn, strict)
}

// compileClasspathWithDepsAndClosure is compileClasspathWithDeps
// over an already-resolved dependency set AND closure snapshot:
// the build's overlapped IDE refresh (and the build's own
// classpath, via the extDepsMemo) resolves both on the calling
// goroutine, so no dependency resolution happens inside here —
// the stdlib collapse reads the snapshot instead of resolving
// the closure a second time (or, on the refresh goroutine,
// concurrently with the compile).
func compileClasspathWithDepsAndClosure(lib *services.LibService, cfg *config.Config, deps []resolver.Artifact, closure []resolver.Artifact, closureErr error, warn func(string), strict bool) ([]string, error) {
	// Stdlib version collapse (F6): the resolved closure may ship
	// one stdlib version (a Kotlin-written dependency's transitive
	// 1.9.25) while the provided box carries another (2.4.21, synced
	// by a Kotlin project). Both jars would land on the compile
	// classpath, and code could compile against a 2.4.21-only API
	// that the shipped 1.9.25 jar does not have — a runtime
	// NoSuchMethodError. The shipped version wins; the provided
	// copy is dropped, with a warning naming both.
	var closureVer string
	deps, closureVer = collapseStdlibInDepsWithClosure(closure, closureErr, deps, warn)

	var compileClasspath []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range deps {
		idx[deps[i].Coordinate] = &deps[i]
	}

	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeProvided {
			jars, err := art.ClasspathJars(idx)
			if err != nil {
				if strict {
					// FIMP-1: the build path fails loudly
					// (D-P2-18): compiling against a partial
					// classpath would ship an .aix missing
					// this artifact's classes. The error
					// already names the coordinate.
					return nil, fmt.Errorf("failed to resolve the compile classpath: %w", err)
				}
				// Editor files are best-effort (A-P2-11 pattern):
				// warn loudly and keep the jars that did resolve
				// instead of dropping the whole compile classpath.
				if warn != nil {
					warn(fmt.Sprintf("Skipping dependency %s in editor files: %v", art.Coordinate, err))
				}
			}
			for _, jar := range jars {
				if jar == "" || seen[jar] {
					continue
				}
				seen[jar] = true
				// B8R3-01, editor path only (strict is the
				// build: it must keep failing loudly on a
				// bad classpath, never silently compile
				// against a partial one): a stale box entry
				// resolves to a dead path, which must not
				// land in the VS Code include list or
				// workspace.json — skip it, warned, naming
				// the coordinate and the dead path, in
				// create's wording for provided deps.
				if !strict && !checkEditorJar(art.Coordinate, jar, art.Scope == resolver.ScopeProvided, warn) {
					continue
				}
				compileClasspath = append(compileClasspath, jar)
			}
		}
	}

	if cfg.Kotlin.Enabled {
		// The closure already ships a stdlib: never append a
		// second one from the Kotlin runtime — the compiler
		// version may differ from the shipped version, and two
		// stdlibs on one classpath is the same skew as above, in
		// the other direction. The annotations jar (not a stdlib)
		// still appends: it carries only CLASS-retention markers,
		// never loaded at runtime.
		// A dependency can drag in a stdlib too old for the
		// compiler's own generated code (OkHttp 4.10 brings
		// 1.6.20; Kotlin 2.4 enum stubs reference
		// kotlin.enums.EnumEntries, absent before 1.8): the
		// compile then died inside a kapt stub with "package
		// kotlin.enums does not exist", naming no fix. Fail
		// cleanly here instead, with the one-line fix. Build
		// path only (strict): editor files stay best-effort.
		if strict && stdlibTooOldForCompiler(closureVer) {
			return nil, fmt.Errorf("your dependencies bring kotlin-stdlib %s, too old for Kotlin %s code (enums and helper blocks need kotlin.enums.EnumEntries, added in 1.8) — add 'org.jetbrains.kotlin:kotlin-stdlib:%s' to dependencies: in aixfy.yml so the newer stdlib ships instead", closureVer, cfg.Kotlin.CompilerVersion, cfg.Kotlin.CompilerVersion)
		}
		skipRuntimeStdlib := closureVer != "" && closureVer != cfg.Kotlin.CompilerVersion
		if skipRuntimeStdlib && warn != nil {
			warn(fmt.Sprintf("Kotlin compiler version is %s but the extension ships kotlin-stdlib %s — compiling against the shipped version", cfg.Kotlin.CompilerVersion, closureVer))
		}
		ktRuntimeJars, err := lib.KotlinRuntimeJars(cfg.Kotlin.CompilerVersion)
		if err == nil {
			for _, jar := range ktRuntimeJars {
				if skipRuntimeStdlib && strings.HasPrefix(filepath.Base(jar), "kotlin-stdlib") {
					continue
				}
				if !seen[jar] && jar != "" {
					seen[jar] = true
					compileClasspath = append(compileClasspath, jar)
				}
			}
		} else if warn != nil {
			warn(fmt.Sprintf("Failed to resolve Kotlin runtime JARs for compilation: %v", err))
		}
	} else {
		// Java-only projects: the annotation processor reads
		// kotlin.annotation.* (and the analyzer resolves
		// Kotlin-compiled dependency classes), so a classpath
		// with no stdlib at all makes javac warn "unknown enum
		// constant AnnotationRetention.RUNTIME" / "class file
		// for kotlin.annotation.AnnotationRetention not found"
		// on the processor pass. Append the runtime jars only
		// when the resolved closure ships no stdlib (any
		// version already on the classpath resolves the
		// classes). A resolution failure is silent here — the
		// closure may still provide it another way, and a Java
		// project must not gain new noise for a Kotlin
		// toolchain it never asked for.
		//
		// Android used to be excluded from the append entirely
		// (2026-12-09): the stdlib jar on the phone's javac -cp
		// was the only phone-reaching javac change since the
		// last-known-good build (eb22751), and the phone's
		// `aixfy build` aborted inside javac ("Pointer tag was
		// truncated", signal: aborted) where the same phone
		// built fine the day before — so until the exact native
		// mechanism was proven the phone's javac invocation
		// stayed at the eb22751 shape and the 2 kotlin enum
		// warnings returned on phone Java builds. The mechanism
		// is proven now and fixed (22da143: heap pointer
		// tagging disabled in the JVM runner + manifest) — a
		// plain jar on javac's -cp was never a plausible
		// trigger for a tagged-pointer abort, and the abort's
		// fix is in the JVM, not in the classpath — so the
		// exclusion is lifted: the phone's javac gets the
		// bundled stdlib like every other platform, and the
		// warnings go away. The on-demand fetch in
		// BuildCommand.buildCompileClasspath is ungated the
		// same way. Phone verification is still pending (the
		// sandbox cannot show the warnings either way).
		//
		// A jar that does not open as a zip is skipped, not
		// appended: a corrupt stdlib in the box must never
		// reach javac.
		hasStdlib := false
		for _, art := range deps {
			if strings.HasPrefix(art.Coordinate, "org.jetbrains.kotlin:kotlin-stdlib:") {
				hasStdlib = true
				break
			}
		}
		if !hasStdlib {
			if ktRuntimeJars, err := lib.KotlinRuntimeJars(cfg.Kotlin.CompilerVersion); err == nil {
				for _, jar := range ktRuntimeJars {
					if !seen[jar] && jar != "" && validStdlibJar(jar) {
						seen[jar] = true
						compileClasspath = append(compileClasspath, jar)
					}
				}
			}
		}
	}

	// Dedupe once, AFTER the stdlib is appended — not before. The
	// per-class dedup drops a jar only when every class it carries is
	// already covered, so a stdlib jar overlapping another jar must be
	// judged against the full list; deduping first and appending the
	// stdlib after let the editor list and the javac list (this
	// function backs both, via BuildCommand.buildCompileClasspath)
	// diverge on overlapping jars.
	compileClasspath = dedupeClasspathJars(lib, compileClasspath)

	return compileClasspath, nil
}

// classpathHasKotlinStdlib reports whether a compile classpath
// already carries a kotlin-stdlib jar (any version, any variant:
// kotlin-stdlib.jar, kotlin-stdlib-2.4.21.jar,
// kotlin-stdlib-jdk7/8-*.jar). Used by
// BuildCommand.buildCompileClasspath to decide whether the
// on-demand stdlib fetch is needed at all.
func classpathHasKotlinStdlib(cp []string) bool {
	for _, jar := range cp {
		if strings.HasPrefix(filepath.Base(jar), "kotlin-stdlib") {
			return true
		}
	}
	return false
}

// validStdlibJar reports whether a jar path opens as a zip. A
// truncated download in the box must never be handed to javac
// (see the Java-only branch above).
func validStdlibJar(jar string) bool {
	r, err := zip.OpenReader(jar)
	if err != nil {
		return false
	}
	return r.Close() == nil
}

// dedupeClasspathJars mirrors BuildCommand.deduplicateClasspathJars
// (same per-class rule): a jar is dropped only when every one of its
// classes is already covered by an earlier jar — never at a percentage
// overlap, which would silently lose the jar's unique classes. It has
// no logger, so dropped jars are not reported here — the build path
// keeps its own logging version, and a fully-duplicate jar is routine
// in the editor classpath, not something the user can act on. The
// per-jar class lists come from the persistent classpath cache
// (classpath_dedupe_cache.go): listing ~106 jars serially on every
// build was most of the pre-compile classpath step. The dedupe
// decision is order-dependent, so the cross-build result cache
// (result_cache.go) keys on the ordered jar identities — a hit
// skips both the 4 MB class-list cache parse and the set
// operation; any input change recomputes exactly as before.
// A nil lib lists uncached, in parallel.
func dedupeClasspathJars(lib *services.LibService, jarPaths []string) []string {
	var rc *resultCache
	key := ""
	if lib != nil {
		if k, ok := jarListIdentityKey(jarPaths); ok {
			key = k
			rc = resultCacheFor(lib.SharedCacheDir(), "classpath-dedupe-results.json")
			if hit, ok := rc.get(key); ok {
				return hit
			}
		}
	}
	type jarInfo struct {
		path    string
		classes []string
	}

	lists := classpathJarCacheFor(lib).classesFor(jarPaths)
	jars := make([]jarInfo, len(jarPaths))
	for i, path := range jarPaths {
		jars[i] = jarInfo{path: path, classes: lists[i]}
	}

	seenClasses := make(map[string]string)
	var finalJars []string

	for _, jar := range jars {
		if len(jar.classes) == 0 {
			finalJars = append(finalJars, jar.path)
			continue
		}

		dupCount := 0
		for _, cls := range jar.classes {
			if _, exists := seenClasses[cls]; exists {
				dupCount++
			}
		}

		if dupCount == len(jar.classes) {
			continue
		}

		for _, cls := range jar.classes {
			seenClasses[cls] = jar.path
		}
		finalJars = append(finalJars, jar.path)
	}

	if rc != nil && key != "" {
		rc.put(key, finalJars)
	}
	return finalJars
}

// classpathSources maps each compile-classpath jar to its sources jar,
// for the same artifact set compileClasspath uses. An AAR contributes
// its extracted classes.jar (Artifact.ClasspathJars already resolves
// AARs that way), so callers must extract AARs first — refreshIDEFiles
// does, exactly as RunSync does. Only artifacts with a SourcesJar that
// exists on disk are included. A classes-jar failure warns loudly
// (never silently skips) — see compileClasspath above.
func classpathSources(lib *services.LibService, cfg *config.Config, warn func(string)) (map[string]string, error) {
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return nil, err
	}
	return classpathSourcesWithDeps(lib, cfg, deps, warn)
}

// classpathSourcesWithDeps is classpathSources over an already-resolved
// dependency set (B-IMP-1) — see compileClasspathWithDeps.
func classpathSourcesWithDeps(lib *services.LibService, cfg *config.Config, deps []resolver.Artifact, warn func(string)) (map[string]string, error) {
	idx := make(map[string]*resolver.Artifact)
	for i := range deps {
		idx[deps[i].Coordinate] = &deps[i]
	}

	sources := make(map[string]string)
	for _, art := range deps {
		if art.Scope != resolver.ScopeCompile && art.Scope != resolver.ScopeProvided {
			continue
		}
		if art.SourcesJar == "" {
			continue
		}
		// B8R5-01: route the VS Code writer through the same
		// guard the IntelliJ/Eclipse writers use
		// (checkEditorSourcesJar): a dead sources jar is
		// skipped with a warning in create's wording, not
		// silently — a --ide vscode-only run used to drop it
		// with no signal at all, while the other two editors
		// warned once.
		if !checkEditorSourcesJar(art.Coordinate, art.SourcesJar, art.Scope == resolver.ScopeProvided, warn) {
			continue
		}
		jars, err := art.ClasspathJars(idx)
		if err != nil {
			// Editor files are best-effort (A-P2-11 pattern):
			// warn loudly and keep the jars that did resolve.
			if warn != nil {
				warn(fmt.Sprintf("Skipping dependency %s in editor files: %v", art.Coordinate, err))
			}
		}
		for _, jar := range jars {
			if jar == "" {
				continue
			}
			// B8R3-01: the sources map is keyed by the binary
			// jar — a stale binary must not carry its
			// (still on-disk) sources jar into the editor
			// files. The warning names the dead binary; in
			// the refresh run compileClasspathWithDeps
			// already warned the same text, and the copy
			// here is deduped ONLY because the caller passes
			// one shared warnOnce for the whole run (B8R4-01:
			// a fresh warn func per call would print it
			// again — that is exactly what `ide` and
			// `migrate` used to do).
			if !checkEditorJar(art.Coordinate, jar, art.Scope == resolver.ScopeProvided, warn) {
				continue
			}
			sources[jar] = art.SourcesJar
		}
	}
	return sources, nil
}

// readJSONMap reads a JSON object file into a map, returning an empty map
// when the file does not exist. A present but malformed file is an error:
// silently overwriting it would destroy user settings we could not read.
func readJSONMap(path string) (map[string]any, error) {
	m := make(map[string]any)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %v", path, err)
	}
	return m, nil
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0644)
}

// absSlash returns path as an absolute forward-slash path, for settings
// files VS Code reads on every platform.
func absSlash(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.ToSlash(path)
}

// editorRelPath returns the path to write into a generated editor file:
// a project-relative forward-slash path when the file lives inside the
// project (deps/, .AIXFY/), an absolute forward-slash path otherwise
// (tool tree, per-user caches). Editor files are committed, so a
// relative path keeps them working on another machine; a path outside
// the project cannot be made relative, and `aixfy ide` (or a build)
// refreshes it after a fresh clone.
func editorRelPath(projectDir, path string) string {
	abs := path
	if a, err := filepath.Abs(path); err == nil {
		abs = a
	}
	projAbs := projectDir
	if a, err := filepath.Abs(projectDir); err == nil {
		projAbs = a
	}
	if rel, err := filepath.Rel(projAbs, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(abs)
}

// relativizePaths rewrites every entry of paths with editorRelPath.
func relativizePaths(projectDir string, paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, editorRelPath(projectDir, p))
	}
	return out
}

// relativizePathMap rewrites every key and value of m with
// editorRelPath, for maps keyed by jar path (sources maps).
func relativizePathMap(projectDir string, m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[editorRelPath(projectDir, k)] = editorRelPath(projectDir, v)
	}
	return out
}

// jdkMajorVersionCache memoizes jdkMajorVersion successes per JDK
// home for the process: editor-file regeneration asks for the same
// JDK's major at least twice per sync (the VS Code runtimes entry
// and the kotlin-lsp workspace SDK — the two plain `java -version`
// spawns the S10 strace left unattributed, T6), and the answer
// cannot change mid-run. Failures are not cached: a JDK that
// appears or is fixed between calls is re-probed, as before.
var jdkMajorVersionCache = struct {
	sync.Mutex
	byHome map[string]int
}{byHome: make(map[string]int)}

// jdkMajorVersion returns the JDK's major version (17 for
// "17.0.21", 8 for "1.8.x"). It reads <jdkHome>/release first —
// every real JDK ships one, and reading it spawns no JVM (the same
// source publishKnownJDKVersion uses). Only a JDK with no usable
// release file falls back to running <jdkHome>/bin/java -version;
// that probe is bounded (B-P2-25): a hung java used to hang
// `aixfy ide` with no timeout.
func jdkMajorVersion(jdkHome string) (int, error) {
	jdkMajorVersionCache.Lock()
	major, ok := jdkMajorVersionCache.byHome[jdkHome]
	jdkMajorVersionCache.Unlock()
	if ok {
		return major, nil
	}
	major, err := jdkMajorVersionUncached(jdkHome)
	if err == nil {
		jdkMajorVersionCache.Lock()
		jdkMajorVersionCache.byHome[jdkHome] = major
		jdkMajorVersionCache.Unlock()
	}
	return major, err
}

func jdkMajorVersionUncached(jdkHome string) (int, error) {
	if v, err := readJDKReleaseVersion(jdkHome); err == nil && v != "" {
		if major, err := parseJavaMajorVersion(fmt.Sprintf("version %q", v), jdkHome); err == nil {
			return major, nil
		}
	}
	javaExe := filepath.Join(jdkHome, "bin", "java")
	if runtime.GOOS == "windows" {
		javaExe += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), javaVersionProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, javaExe, "-version")
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return 0, err
	}
	output := out.String()
	idx := strings.Index(output, "version \"")
	if idx == -1 {
		return 0, fmt.Errorf("no version in java -version output")
	}
	start := idx + len("version \"")
	end := strings.Index(output[start:], "\"")
	if end == -1 {
		return 0, fmt.Errorf("no version in java -version output")
	}
	verStr := output[start : start+end]
	if strings.HasPrefix(verStr, "1.") {
		parts := strings.Split(verStr, ".")
		if len(parts) > 1 {
			if v, err := leadingMajor(parts[1]); err == nil {
				return v, nil
			}
		}
	} else {
		parts := strings.Split(verStr, ".")
		if len(parts) > 0 {
			if v, err := leadingMajor(parts[0]); err == nil {
				return v, nil
			}
		}
	}
	return 0, fmt.Errorf("unparsable java version %q", verStr)
}

// javaRuntimeName returns the "JavaSE-<major>" runtime name for a JDK
// home, falling back to the home directory's base name when the version
// cannot be run (e.g. a JDK that is not installed on this machine).
func javaRuntimeName(jdkHome string) string {
	if major, err := jdkMajorVersion(jdkHome); err == nil && major > 0 {
		return fmt.Sprintf("JavaSE-%d", major)
	}
	base := filepath.Base(filepath.Clean(jdkHome))
	// "jdk-17" / "jdk17" / "java-21-openjdk" -> just the number.
	// A legacy "1.8" layout ("jdk1.8.0_391") is JDK 8, not JDK 1:
	// the 1.x -> x rule applies here too.
	for i := 0; i < len(base); i++ {
		if base[i] >= '0' && base[i] <= '9' {
			j := i
			for j < len(base) && base[j] >= '0' && base[j] <= '9' {
				j++
			}
			num := base[i:j]
			if num == "1" && j < len(base) && base[j] == '.' {
				k := j + 1
				m := k
				for m < len(base) && base[m] >= '0' && base[m] <= '9' {
					m++
				}
				if m > k {
					return fmt.Sprintf("JavaSE-%s", base[k:m])
				}
			}
			return fmt.Sprintf("JavaSE-%s", num)
		}
	}
	return "JavaSE-" + base
}

// updateVSCodeSettings writes/merges .vscode/settings.json. Only the
// aixfy-owned keys are written; every other user key is preserved.
// java.completion.filteredTypes is merged with the user's list and
// editor.tabCompletion is set only when absent, so a user's own
// values for those two are never clobbered.
// Sources jars are never listed as binary libraries: they go in
// referencedLibraries.sources and .exclude instead.
func updateVSCodeSettings(projectDir string, jars []string, sources map[string]string, jdkHome string) error {
	vscodeDir := filepath.Join(projectDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		return err
	}
	settingsPath := filepath.Join(vscodeDir, "settings.json")
	settings, err := readJSONMap(settingsPath)
	if err != nil {
		return err
	}

	// Sources are keyed by absolute binary jar path (as
	// classpathSources returns them); look them up on the absolute
	// form and emit the editor-relative form for both key and value.
	srcByBin := make(map[string]string, len(sources))
	for bin, src := range sources {
		srcByBin[filepath.Clean(bin)] = src
	}
	sourceSet := make(map[string]bool)
	for _, src := range sources {
		sourceSet[editorRelPath(projectDir, src)] = true
	}

	var include []string
	seen := make(map[string]bool)
	for _, jar := range jars {
		p := editorRelPath(projectDir, jar)
		if p == "" || seen[p] || sourceSet[p] {
			continue
		}
		seen[p] = true
		include = append(include, p)
	}
	if include == nil {
		include = []string{}
	}

	var exclude []string
	seenExclude := make(map[string]bool)
	sourcesMap := make(map[string]string)
	for _, jar := range include {
		absJar := jar
		if !filepath.IsAbs(absJar) {
			absJar = filepath.Join(projectDir, absJar)
		}
		if src, ok := srcByBin[filepath.Clean(absJar)]; ok {
			s := editorRelPath(projectDir, src)
			sourcesMap[jar] = s
			if !seenExclude[s] {
				seenExclude[s] = true
				exclude = append(exclude, s)
			}
		}
	}
	if exclude == nil {
		exclude = []string{}
	}

	settings["java.project.referencedLibraries"] = map[string]any{
		"include": include,
		"exclude": exclude,
		"sources": sourcesMap,
	}
	// Merge source paths: keep the user's existing entries, ensure
	// "src" is present, and add "test" when the project has one —
	// the old code overwrote the list with ["src"], so test/ was
	// never a JDT source path.
	var sourcePaths []string
	seenPaths := make(map[string]bool)
	if existing, ok := settings["java.project.sourcePaths"].([]any); ok {
		for _, v := range existing {
			if str, ok := v.(string); ok && str != "" && !seenPaths[str] {
				seenPaths[str] = true
				sourcePaths = append(sourcePaths, str)
			}
		}
	}
	ensurePath := func(p string) {
		if !seenPaths[p] {
			seenPaths[p] = true
			sourcePaths = append(sourcePaths, p)
		}
	}
	ensurePath("src")
	if _, err := os.Stat(filepath.Join(projectDir, "test")); err == nil {
		ensurePath("test")
	}
	settings["java.project.sourcePaths"] = sourcePaths
	settings["java.project.outputPath"] = ".AIXFY/build/classes"
	// java.configuration.runtimes is MERGED, never replaced (B-IMP-4):
	// the old code wrote aixfy's single entry over the whole list
	// when a JDK was configured, and deleted the whole list when
	// none was — either way the user's hand-added runtimes vanished.
	// mergeJavaRuntimes (below) only ever removes entries aixfy
	// itself manages, and only when they are stale.
	if merged := mergeJavaRuntimes(settings["java.configuration.runtimes"], jdkHome); merged == nil {
		delete(settings, "java.configuration.runtimes")
	} else {
		settings["java.configuration.runtimes"] = merged
	}
	// java.awt has no place in an App Inventor extension: hide it from
	// completion so it never gets imported by accident. The user's
	// own list wins: merge "java.awt.*" into it instead of replacing
	// it, and leave a non-list value alone.
	if existing, ok := settings["java.completion.filteredTypes"]; !ok {
		settings["java.completion.filteredTypes"] = []string{"java.awt.*"}
	} else if list, ok := existing.([]any); ok {
		merged := []string{}
		seen := map[string]bool{}
		for _, v := range list {
			if s, ok := v.(string); ok && s != "" && !seen[s] {
				seen[s] = true
				merged = append(merged, s)
			}
		}
		if !seen["java.awt.*"] {
			merged = append(merged, "java.awt.*")
		}
		settings["java.completion.filteredTypes"] = merged
	}
	// Snippet acceptance by Tab: VS Code defaults tabCompletion to
	// off, so a snippet offered after typing `@` could only be
	// accepted with Enter — turn it on so Tab works too. Only when
	// the user has not chosen their own value: a deliberate "off"
	// (or "onlySnippets") used to be silently overwritten here on
	// every `aixfy ide`/sync.
	if _, ok := settings["editor.tabCompletion"]; !ok {
		settings["editor.tabCompletion"] = "on"
	}

	return writeJSONFile(settingsPath, settings)
}

// isStaleRuntimePath reports whether a runtimes entry's path no
// longer points at a JDK home directory — the entry is stale.
func isStaleRuntimePath(path string) bool {
	fi, err := os.Stat(path)
	return err != nil || !fi.IsDir()
}

// isAixfyManagedRuntime reports whether a runtimes entry is shaped
// exactly like one aixfy writes: default:true, and a name equal to
// the name aixfy would generate for its path (javaRuntimeName).
// Callers only ask about stale entries: for a stale path the probe
// inside javaRuntimeName fails fast and the base-name fallback
// applies, so this costs no java invocation. A hand-written entry
// that happens to carry the same name for the same path is
// indistinguishable from aixfy's own and is treated the same way —
// but only when its path is gone; a live entry is never removed
// on this evidence alone.
func isAixfyManagedRuntime(entry map[string]any, path string) bool {
	name, _ := entry["name"].(string)
	def, _ := entry["default"].(bool)
	return name != "" && def && name == javaRuntimeName(path)
}

// mergeJavaRuntimes merges aixfy's JDK runtime into the existing
// java.configuration.runtimes list (B-IMP-4). The user's entries
// are kept verbatim: the only entries ever removed are
// aixfy-managed ones whose path is gone (the stale-entry cleanup
// the old delete-the-whole-list was for), plus an entry for the
// very JDK being (re)written, which the fresh entry replaces.
// When jdkHome is empty nothing is added and only stale
// aixfy-managed entries are dropped. When it is set, the fresh
// aixfy entry (default:true) is appended; another entry's
// default:true is left alone, so a default the user chose keeps
// working. A non-list value, or a list entry that is not an
// object, is left untouched. Returns nil when the merged list is
// empty (the caller deletes the key instead of writing []).
func mergeJavaRuntimes(existing any, jdkHome string) []any {
	var kept []any
	if list, ok := existing.([]any); ok {
		for _, e := range list {
			entry, ok := e.(map[string]any)
			if !ok {
				kept = append(kept, e)
				continue
			}
			path, _ := entry["path"].(string)
			if path == "" {
				kept = append(kept, e)
				continue
			}
			if jdkHome != "" && filepath.ToSlash(filepath.Clean(path)) == filepath.ToSlash(filepath.Clean(jdkHome)) {
				continue // replaced by the fresh entry below
			}
			if isStaleRuntimePath(path) && isAixfyManagedRuntime(entry, path) {
				continue // stale aixfy entry: drop it
			}
			kept = append(kept, e)
		}
	}
	if jdkHome != "" {
		kept = append(kept, map[string]any{
			"name":    javaRuntimeName(jdkHome),
			"path":    absSlash(jdkHome),
			"default": true,
		})
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// updateVSCodeExtensions writes/merges .vscode/extensions.json, keeping
// existing recommendations and any other keys. The Kotlin recommendation
// is the free JetBrains kotlin-lsp server — not the deprecated
// fwcd kotlin-language-server, and not the paid JetBrains intellij-server.
func updateVSCodeExtensions(projectDir string, kotlin bool) error {
	vscodeDir := filepath.Join(projectDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		return err
	}
	extPath := filepath.Join(vscodeDir, "extensions.json")
	ext, err := readJSONMap(extPath)
	if err != nil {
		return err
	}

	want := []string{"redhat.java", "vscjava.vscode-java-pack"}
	if kotlin {
		want = append(want, "JetBrains.kotlin-server")
	}

	var recs []string
	seen := make(map[string]bool)
	if existing, ok := ext["recommendations"].([]any); ok {
		for _, r := range existing {
			if str, ok := r.(string); ok && str != "" && !seen[str] {
				// Kotlin turned off: drop the stale server
				// recommendation instead of merging it forever.
				if str == "JetBrains.kotlin-server" && !kotlin {
					continue
				}
				seen[str] = true
				recs = append(recs, str)
			}
		}
	}
	for _, r := range want {
		if !seen[r] {
			seen[r] = true
			recs = append(recs, r)
		}
	}
	ext["recommendations"] = recs

	return writeJSONFile(extPath, ext)
}

// vscodeSnippet is one entry of a .code-snippets file. Scope limits
// the snippet to the listed languages ("java", "kotlin", or both):
// without it VS Code offers the snippet in every language, and the
// Java bodies are not valid Kotlin (and vice versa).
type vscodeSnippet struct {
	Prefix      string   `json:"prefix"`
	Scope       string   `json:"scope,omitempty"`
	Body        []string `json:"body"`
	Description string   `json:"description"`
}

// aixfySnippets is the content of .vscode/aixfy.code-snippets: VS Code
// snippets for the MIT annotations that actually ship in the bundled
// jars, verified with javap against runtime/annotations.jar
// (Asset, DesignerProperty, Extension, Options, SimpleEvent,
// SimpleFunction, SimpleProperty, UsesNativeLibraries, and since
// 2026-11-21 the full @Uses* set — UsesPermissions, UsesLibraries,
// UsesAssets, UsesActivities, UsesApplicationMetadata,
// UsesActivityMetadata, UsesBroadcastReceivers, UsesQueries,
// UsesServices, UsesContentProviders, UsesXmls, UsesFeatures — plus
// the deprecated SimpleBroadcastReceiver, which MIT's processor
// still honours; plus the short aliases Component, Designer,
// Property, Function, Event, which ship in the same jar)
// and AndroidRuntime.jar (@DesignerComponent). The file is fully
// generated: overwritten on every `aixfy ide` / sync, like the
// other VS Code files. The @Uses* snippets use the exact member
// names from MIT's annotation sources; array members are `{...}` in
// Java and `[...]` in Kotlin, so those entries are split per
// language, while single-string members are one entry scoped
// "java,kotlin".
//
// Prefixes start with `@`: VS Code only offers a snippet once a word
// character is typed, and the typed `@` is part of the replace range
// only when the prefix itself starts with it — a bare prefix leaves
// the typed `@` in place and the body (which starts with `@`) inserts
// a second one (`@@SimpleFunction...`). The Java and Kotlin forms are
// separate entries scoped to their language: the annotation line is
// identical in both, so @DesignerComponent, @DesignerProperty,
// @Options and @Asset are single entries scoped "java,kotlin", while
// the method bodies differ and are split. The Kotlin bodies follow
// the real Kotlin extension in the test projects (KtDeps.kt: `fun
// SumAll(...): Int`, class `X(container) :
// AndroidNonvisibleComponent(container.` + "`$form`" + `())`, same
// `EventDispatcher.dispatchEvent(this, "...")` call). No Kotlin
// extension in the workspace uses @SimpleProperty yet, so the Kotlin
// property snippets are minimal but valid: annotation + `fun`
// signature only, no `public`, no semicolons.
var aixfySnippets = map[string]vscodeSnippet{
	"DesignerComponent annotation": {
		Prefix: "@DesignerComponent",
		Scope:  "java,kotlin",
		Body: []string{
			"@DesignerComponent(",
			"    version = ${1:1},",
			"    description = \"${2:What this extension does}\",",
			"    category = ComponentCategory.${3:EXTENSION},",
			"    nonVisible = ${4:true},",
			"    iconName = \"${5:icon.png}\")",
		},
		Description: "MIT @DesignerComponent annotation for an extension class (component name, version, category).",
	},
	"Component annotation": {
		Prefix: "@Component",
		Scope:  "java,kotlin",
		Body: []string{
			"@Component(",
			"    version = ${1:1},",
			"    description = \"${2:What this extension does}\",",
			"    category = ComponentCategory.${3:EXTENSION},",
			"    nonVisible = ${4:true},",
			"    iconName = \"${5:icon.png}\")",
		},
		Description: "Short @Component: alias for @DesignerComponent, same attributes, for an extension class.",
	},
	"Extension": {
		Prefix: "@Extension",
		Scope:  "java,kotlin",
		Body: []string{
			"@Extension(description = \"${1:What this extension does}\", icon = \"${2:icon.png}\")",
		},
		Description: "MIT @Extension annotation for an extension class (description and icon).",
	},
	"SimpleFunction": {
		Prefix: "@SimpleFunction",
		Scope:  "java",
		Body: []string{
			"@SimpleFunction(description = \"${1:What this block does}\")",
			"public ${2:void} ${3:DoSomething}(${4}) {",
			"\t${0}",
			"}",
		},
		Description: "MIT @SimpleFunction: a block that runs when called.",
	},
	"Function": {
		Prefix: "@Function",
		Scope:  "java",
		Body: []string{
			"@Function(description = \"${1:What this block does}\")",
			"public ${2:void} ${3:DoSomething}(${4}) {",
			"\t${0}",
			"}",
		},
		Description: "Short @Function: alias for @SimpleFunction, a block that runs when called.",
	},
	"SimpleFunction (Kotlin)": {
		Prefix: "@SimpleFunction",
		Scope:  "kotlin",
		Body: []string{
			"@SimpleFunction(description = \"${1:What this block does}\")",
			"fun ${2:DoSomething}(${3}): ${4:Unit} {",
			"\t${0}",
			"}",
		},
		Description: "MIT @SimpleFunction: a block that runs when called (Kotlin).",
	},
	"Function (Kotlin)": {
		Prefix: "@Function",
		Scope:  "kotlin",
		Body: []string{
			"@Function(description = \"${1:What this block does}\")",
			"fun ${2:DoSomething}(${3}): ${4:Unit} {",
			"\t${0}",
			"}",
		},
		Description: "Short @Function: alias for @SimpleFunction, a block that runs when called (Kotlin).",
	},
	"UsesNativeLibraries": {
		Prefix: "@UsesNativeLibraries",
		Scope:  "java,kotlin",
		Body: []string{
			"@UsesNativeLibraries(",
			"    libraries = \"${1:libfoo.so}\",",
			"    v7aLibraries = \"${1:libfoo.so}\",",
			"    v8aLibraries = \"${1:libfoo.so}\",",
			"    x86_64Libraries = \"${1:libfoo.so}\")",
		},
		Description: "MIT @UsesNativeLibraries: declare the .so files a component needs, one per ABI — the files themselves ship via native.jni_libs in aixfy.yml and land in the .aix at files/<abi>/<name>.so.",
	},
	"UsesPermissions": {
		Prefix: "@UsesPermissions",
		Scope:  "java",
		Body: []string{
			"@UsesPermissions(value = {\"${1:android.permission.CAMERA}\"})",
		},
		Description: "MIT @UsesPermissions: permissions this component (or, on a block, that block) needs — merged into the build-info \"permissions\" key; a permission also in src/AndroidManifest.xml is emitted once.",
	},
	"UsesPermissions (Kotlin)": {
		Prefix: "@UsesPermissions",
		Scope:  "kotlin",
		Body: []string{
			"@UsesPermissions(value = [\"${1:android.permission.CAMERA}\"])",
		},
		Description: "MIT @UsesPermissions: permissions this component (or, on a block, that block) needs — merged into the build-info \"permissions\" key; a permission also in src/AndroidManifest.xml is emitted once (Kotlin).",
	},
	"UsesPermissions (conditional)": {
		Prefix: "@UsesPermissions",
		Scope:  "java",
		Body: []string{
			"@UsesPermissions(",
			"    value = {\"${1:android.permission.CAMERA}\"},",
			"    constraints = {",
			"        @PermissionConstraint(name = \"${2:android.permission.WRITE_EXTERNAL_STORAGE}\", maxSdkVersion = ${3:28})",
			"    })",
		},
		Description: "MIT @UsesPermissions with a @PermissionConstraint: a permission that only applies below a max SDK version — merged into the build-info \"permissionConstraints\" key.",
	},
	"UsesPermissions (conditional) (Kotlin)": {
		Prefix: "@UsesPermissions",
		Scope:  "kotlin",
		Body: []string{
			"@UsesPermissions(",
			"    value = [\"${1:android.permission.CAMERA}\"],",
			"    constraints = [",
			"        @PermissionConstraint(name = \"${2:android.permission.WRITE_EXTERNAL_STORAGE}\", maxSdkVersion = ${3:28})",
			"    ])",
		},
		Description: "MIT @UsesPermissions with a @PermissionConstraint: a permission that only applies below a max SDK version — merged into the build-info \"permissionConstraints\" key (Kotlin).",
	},
	"UsesLibraries": {
		Prefix: "@UsesLibraries",
		Scope:  "java,kotlin",
		Body: []string{
			"@UsesLibraries(libraries = \"${1:libname.jar}\")",
		},
		Description: "MIT @UsesLibraries: name a .aar/.jar that ships whole in the .aix (via shared_deps:) — the build fails loudly if the file is not staged.",
	},
	"UsesAssets": {
		Prefix: "@UsesAssets",
		Scope:  "java,kotlin",
		Body: []string{
			"@UsesAssets(fileNames = \"${1:asset.txt}\")",
		},
		Description: "MIT @UsesAssets: comma-separated names of files under the project's assets/ dir, copied into the .aix at assets/ and listed in the build-info \"assets\" key — the build fails loudly if a file is missing.",
	},
	"UsesActivities": {
		Prefix: "@UsesActivities",
		Scope:  "java",
		Body: []string{
			"@UsesActivities(activities = {",
			"    @ActivityElement(name = \"${1:.MyActivity}\", exported = \"true\")",
			"})",
		},
		Description: "MIT @UsesActivities: declare activities in the build-info \"activities\" key — an activity also in src/AndroidManifest.xml is emitted once, the annotation winning.",
	},
	"UsesActivities (Kotlin)": {
		Prefix: "@UsesActivities",
		Scope:  "kotlin",
		Body: []string{
			"@UsesActivities(activities = [",
			"    @ActivityElement(name = \"${1:.MyActivity}\", exported = \"true\")",
			"])",
		},
		Description: "MIT @UsesActivities: declare activities in the build-info \"activities\" key — an activity also in src/AndroidManifest.xml is emitted once, the annotation winning (Kotlin).",
	},
	"UsesApplicationMetadata": {
		Prefix: "@UsesApplicationMetadata",
		Scope:  "java",
		Body: []string{
			"@UsesApplicationMetadata(metaDataElements = {",
			"    @MetaDataElement(name = \"${1:com.example.KEY}\", value = \"${2:value}\")",
			"})",
		},
		Description: "MIT @UsesApplicationMetadata: <meta-data> entries for the app manifest, in the build-info \"metadata\" key.",
	},
	"UsesApplicationMetadata (Kotlin)": {
		Prefix: "@UsesApplicationMetadata",
		Scope:  "kotlin",
		Body: []string{
			"@UsesApplicationMetadata(metaDataElements = [",
			"    @MetaDataElement(name = \"${1:com.example.KEY}\", value = \"${2:value}\")",
			"])",
		},
		Description: "MIT @UsesApplicationMetadata: <meta-data> entries for the app manifest, in the build-info \"metadata\" key (Kotlin).",
	},
	"UsesActivityMetadata": {
		Prefix: "@UsesActivityMetadata",
		Scope:  "java",
		Body: []string{
			"@UsesActivityMetadata(metaDataElements = {",
			"    @MetaDataElement(name = \"${1:com.example.KEY}\", value = \"${2:value}\")",
			"})",
		},
		Description: "MIT @UsesActivityMetadata: <meta-data> entries for an activity, in the build-info \"activityMetadata\" key.",
	},
	"UsesActivityMetadata (Kotlin)": {
		Prefix: "@UsesActivityMetadata",
		Scope:  "kotlin",
		Body: []string{
			"@UsesActivityMetadata(metaDataElements = [",
			"    @MetaDataElement(name = \"${1:com.example.KEY}\", value = \"${2:value}\")",
			"])",
		},
		Description: "MIT @UsesActivityMetadata: <meta-data> entries for an activity, in the build-info \"activityMetadata\" key (Kotlin).",
	},
	"UsesBroadcastReceivers": {
		Prefix: "@UsesBroadcastReceivers",
		Scope:  "java",
		Body: []string{
			"@UsesBroadcastReceivers(receivers = {",
			"    @ReceiverElement(name = \"${1:.MyReceiver}\", exported = \"true\")",
			"})",
		},
		Description: "MIT @UsesBroadcastReceivers: declare broadcast receivers in the build-info \"broadcastReceivers\" key.",
	},
	"UsesBroadcastReceivers (Kotlin)": {
		Prefix: "@UsesBroadcastReceivers",
		Scope:  "kotlin",
		Body: []string{
			"@UsesBroadcastReceivers(receivers = [",
			"    @ReceiverElement(name = \"${1:.MyReceiver}\", exported = \"true\")",
			"])",
		},
		Description: "MIT @UsesBroadcastReceivers: declare broadcast receivers in the build-info \"broadcastReceivers\" key (Kotlin).",
	},
	"UsesQueries": {
		Prefix: "@UsesQueries",
		Scope:  "java",
		Body: []string{
			"@UsesQueries(",
			"    packageNames = {\"${1:com.example.other}\"},",
			"    intents = {@IntentFilterElement(actionElements = {@ActionElement(name = \"${2:android.intent.action.VIEW}\")})},",
			"    providers = {@ProviderElement(name = \"${3:.MyProvider}\", authorities = \"${4:com.example.provider}\")})",
		},
		Description: "MIT @UsesQueries: <queries> entries (packages, intents, providers) for the app manifest — merged into the build-info \"queries\" key.",
	},
	"UsesQueries (Kotlin)": {
		Prefix: "@UsesQueries",
		Scope:  "kotlin",
		Body: []string{
			"@UsesQueries(",
			"    packageNames = [\"${1:com.example.other}\"],",
			"    intents = [@IntentFilterElement(actionElements = [@ActionElement(name = \"${2:android.intent.action.VIEW}\")])],",
			"    providers = [@ProviderElement(name = \"${3:.MyProvider}\", authorities = \"${4:com.example.provider}\")])",
		},
		Description: "MIT @UsesQueries: <queries> entries (packages, intents, providers) for the app manifest — merged into the build-info \"queries\" key (Kotlin).",
	},
	"UsesServices": {
		Prefix: "@UsesServices",
		Scope:  "java",
		Body: []string{
			"@UsesServices(services = {",
			"    @ServiceElement(name = \"${1:.MyService}\", exported = \"false\")",
			"})",
		},
		Description: "MIT @UsesServices: declare services in the build-info \"services\" key.",
	},
	"UsesServices (Kotlin)": {
		Prefix: "@UsesServices",
		Scope:  "kotlin",
		Body: []string{
			"@UsesServices(services = [",
			"    @ServiceElement(name = \"${1:.MyService}\", exported = \"false\")",
			"])",
		},
		Description: "MIT @UsesServices: declare services in the build-info \"services\" key (Kotlin).",
	},
	"UsesContentProviders": {
		Prefix: "@UsesContentProviders",
		Scope:  "java",
		Body: []string{
			"@UsesContentProviders(providers = {",
			"    @ProviderElement(name = \"${1:.MyProvider}\", authorities = \"${2:com.example.provider}\", exported = \"false\")",
			"})",
		},
		Description: "MIT @UsesContentProviders: declare content providers in the build-info \"contentProviders\" key.",
	},
	"UsesContentProviders (Kotlin)": {
		Prefix: "@UsesContentProviders",
		Scope:  "kotlin",
		Body: []string{
			"@UsesContentProviders(providers = [",
			"    @ProviderElement(name = \"${1:.MyProvider}\", authorities = \"${2:com.example.provider}\", exported = \"false\")",
			"])",
		},
		Description: "MIT @UsesContentProviders: declare content providers in the build-info \"contentProviders\" key (Kotlin).",
	},
	"UsesXmls": {
		Prefix: "@UsesXmls",
		Scope:  "java",
		Body: []string{
			"@UsesXmls(xmls = {",
			"    @XmlElement(dir = \"xml\", name = \"${1:layout.xml}\", content = \"${2:<?xml version=\\\"1.0\\\" encoding=\\\"utf-8\\\"?>\\\\n<LinearLayout />}\")",
			"})",
		},
		Description: "MIT @UsesXmls: XML content for the app's res/ (dir/name:content in the build-info \"xmls\" key) — same dir/name with different content in xmls: fails the build loudly.",
	},
	"UsesXmls (Kotlin)": {
		Prefix: "@UsesXmls",
		Scope:  "kotlin",
		Body: []string{
			"@UsesXmls(xmls = [",
			"    @XmlElement(dir = \"xml\", name = \"${1:layout.xml}\", content = \"${2:<?xml version=\\\"1.0\\\" encoding=\\\"utf-8\\\"?>\\\\n<LinearLayout />}\")",
			"])",
		},
		Description: "MIT @UsesXmls: XML content for the app's res/ (dir/name:content in the build-info \"xmls\" key) — same dir/name with different content in xmls: fails the build loudly (Kotlin).",
	},
	"UsesFeatures": {
		Prefix: "@UsesFeatures",
		Scope:  "java",
		Body: []string{
			"@UsesFeatures(features = {",
			"    @FeatureElement(name = \"${1:android.hardware.camera}\", required = ${2:true})",
			"})",
		},
		Description: "MIT @UsesFeatures: <uses-feature> entries in the build-info \"features\" key — deduped by name, preferring required=true.",
	},
	"UsesFeatures (Kotlin)": {
		Prefix: "@UsesFeatures",
		Scope:  "kotlin",
		Body: []string{
			"@UsesFeatures(features = [",
			"    @FeatureElement(name = \"${1:android.hardware.camera}\", required = ${2:true})",
			"])",
		},
		Description: "MIT @UsesFeatures: <uses-feature> entries in the build-info \"features\" key — deduped by name, preferring required=true (Kotlin).",
	},
	"SimpleBroadcastReceiver": {
		Prefix: "@SimpleBroadcastReceiver",
		Scope:  "java,kotlin",
		Body: []string{
			"@SimpleBroadcastReceiver(className = \"${1:.MyReceiver}\", actions = \"${2:android.intent.action.BOOT_COMPLETED}\")",
		},
		Description: "MIT @SimpleBroadcastReceiver (deprecated — use @UsesBroadcastReceivers): one receiver as \"ClassName,action1,action2\" in the build-info \"broadcastReceiver\" key.",
	},
	"SimpleProperty getter": {
		Prefix: "@SimpleProperty",
		Scope:  "java",
		Body: []string{
			"@SimpleProperty(description = \"${1:What this property is}\")",
			"public ${2:String} ${3:Value}() {",
			"\treturn ${4:this.value};",
			"}",
		},
		Description: "MIT @SimpleProperty getter: a readable property block.",
	},
	"Property getter": {
		Prefix: "@Property",
		Scope:  "java",
		Body: []string{
			"@Property(description = \"${1:What this property is}\")",
			"public ${2:String} ${3:Value}() {",
			"\treturn ${4:this.value};",
			"}",
		},
		Description: "Short @Property getter: alias for @SimpleProperty, a readable property block.",
	},
	"SimpleProperty getter (Kotlin)": {
		Prefix: "@SimpleProperty",
		Scope:  "kotlin",
		Body: []string{
			"@SimpleProperty(description = \"${1:What this property is}\")",
			"fun ${2:Value}(): ${3:String} {",
			"\treturn ${4:this.value}",
			"}",
		},
		Description: "MIT @SimpleProperty getter: a readable property block (Kotlin).",
	},
	"Property getter (Kotlin)": {
		Prefix: "@Property",
		Scope:  "kotlin",
		Body: []string{
			"@Property(description = \"${1:What this property is}\")",
			"fun ${2:Value}(): ${3:String} {",
			"\treturn ${4:this.value}",
			"}",
		},
		Description: "Short @Property getter: alias for @SimpleProperty, a readable property block (Kotlin).",
	},
	"SimpleProperty setter": {
		Prefix: "@SimpleProperty setter",
		Scope:  "java",
		Body: []string{
			"@SimpleProperty(description = \"${1:What this property is}\")",
			"public void ${2:Value}(${3:String} value) {",
			"\t${0}",
			"}",
		},
		Description: "MIT @SimpleProperty setter: a writable property block (same name as the getter).",
	},
	"Property setter": {
		Prefix: "@Property setter",
		Scope:  "java",
		Body: []string{
			"@Property(description = \"${1:What this property is}\")",
			"public void ${2:Value}(${3:String} value) {",
			"\t${0}",
			"}",
		},
		Description: "Short @Property setter: alias for @SimpleProperty, a writable property block (same name as the getter).",
	},
	"SimpleProperty setter (Kotlin)": {
		Prefix: "@SimpleProperty setter",
		Scope:  "kotlin",
		Body: []string{
			"@SimpleProperty(description = \"${1:What this property is}\")",
			"fun ${2:Value}(value: ${3:String}) {",
			"\t${0}",
			"}",
		},
		Description: "MIT @SimpleProperty setter: a writable property block (same name as the getter) (Kotlin).",
	},
	"Property setter (Kotlin)": {
		Prefix: "@Property setter",
		Scope:  "kotlin",
		Body: []string{
			"@Property(description = \"${1:What this property is}\")",
			"fun ${2:Value}(value: ${3:String}) {",
			"\t${0}",
			"}",
		},
		Description: "Short @Property setter: alias for @SimpleProperty, a writable property block (same name as the getter) (Kotlin).",
	},
	"SimpleEvent": {
		Prefix: "@SimpleEvent",
		Scope:  "java",
		Body: []string{
			"@SimpleEvent(description = \"${1:When this happens}\")",
			"public void ${2:SomethingHappened}() {",
			"\tEventDispatcher.dispatchEvent(this, \"${2:SomethingHappened}\");",
			"}",
		},
		Description: "MIT @SimpleEvent: an event block, fired with EventDispatcher.",
	},
	"Event": {
		Prefix: "@Event",
		Scope:  "java",
		Body: []string{
			"@Event(description = \"${1:When this happens}\")",
			"public void ${2:SomethingHappened}() {",
			"\tEventDispatcher.dispatchEvent(this, \"${2:SomethingHappened}\");",
			"}",
		},
		Description: "Short @Event: alias for @SimpleEvent, an event block, fired with EventDispatcher.",
	},
	"SimpleEvent (Kotlin)": {
		Prefix: "@SimpleEvent",
		Scope:  "kotlin",
		Body: []string{
			"@SimpleEvent(description = \"${1:When this happens}\")",
			"fun ${2:SomethingHappened}() {",
			"\tEventDispatcher.dispatchEvent(this, \"${2:SomethingHappened}\")",
			"}",
		},
		Description: "MIT @SimpleEvent: an event block, fired with EventDispatcher (Kotlin).",
	},
	"Event (Kotlin)": {
		Prefix: "@Event",
		Scope:  "kotlin",
		Body: []string{
			"@Event(description = \"${1:When this happens}\")",
			"fun ${2:SomethingHappened}() {",
			"\tEventDispatcher.dispatchEvent(this, \"${2:SomethingHappened}\")",
			"}",
		},
		Description: "Short @Event: alias for @SimpleEvent, an event block, fired with EventDispatcher (Kotlin).",
	},
	"DesignerProperty": {
		Prefix: "@DesignerProperty",
		Scope:  "java,kotlin",
		Body: []string{
			"@DesignerProperty(editorType = PropertyTypeConstants.${1:PROPERTY_TYPE_STRING}, defaultValue = \"${2:}\")",
		},
		Description: "MIT @DesignerProperty: a property settable in the Designer (editor type + default value).",
	},
	"Designer": {
		Prefix: "@Designer",
		Scope:  "java,kotlin",
		Body: []string{
			"@Designer(editorType = PropertyTypeConstants.${1:PROPERTY_TYPE_STRING}, defaultValue = \"${2:}\")",
		},
		Description: "Short @Designer: alias for @DesignerProperty, a property settable in the Designer (editor type + default value).",
	},
	"Options": {
		Prefix: "@Options",
		Scope:  "java",
		Body: []string{
			"@Options(${1:MyOptions}.class)",
		},
		Description: "MIT @Options: restrict a String property/function to an OptionList enum.",
	},
	"Options (Kotlin)": {
		Prefix: "@Options",
		Scope:  "kotlin",
		Body: []string{
			"@Options(${1:MyOptions}::class)",
		},
		Description: "MIT @Options: restrict a String property/function to an OptionList enum (Kotlin).",
	},
	"Asset": {
		Prefix: "@Asset",
		Scope:  "java,kotlin",
		Body: []string{
			"@Asset(\"${1:…}\")",
		},
		Description: "MIT @Asset: a parameter that takes an asset file.",
	},
	"Component class skeleton": {
		Prefix: "aixfy-component",
		Scope:  "java",
		Body: []string{
			"package ${1:com.example}.${2:myext};",
			"",
			"import com.google.appinventor.components.annotations.DesignerComponent;",
			"import com.google.appinventor.components.annotations.SimpleFunction;",
			"import com.google.appinventor.components.common.ComponentCategory;",
			"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;",
			"import com.google.appinventor.components.runtime.ComponentContainer;",
			"",
			"@DesignerComponent(",
			"    version = 1,",
			"    description = \"${3:What this extension does}\",",
			"    category = ComponentCategory.EXTENSION,",
			"    nonVisible = true,",
			"    iconName = \"icon.png\")",
			"public class ${4:MyExt} extends AndroidNonvisibleComponent {",
			"",
			"  public ${4:MyExt}(ComponentContainer container) {",
			"    super(container.$form());",
			"  }",
			"",
			"  @SimpleFunction(description = \"${5:What this block does}\")",
			"  public void ${6:DoSomething}() {",
			"    ${0}",
			"  }",
			"}",
		},
		Description: "Skeleton of a non-visible MIT App Inventor extension component class.",
	},
	"Component class skeleton (Kotlin)": {
		Prefix: "aixfy-component",
		Scope:  "kotlin",
		Body: []string{
			"package ${1:com.example}.${2:myext}",
			"",
			"import com.google.appinventor.components.annotations.DesignerComponent",
			"import com.google.appinventor.components.annotations.SimpleFunction",
			"import com.google.appinventor.components.common.ComponentCategory",
			"import com.google.appinventor.components.runtime.AndroidNonvisibleComponent",
			"import com.google.appinventor.components.runtime.ComponentContainer",
			"",
			"@DesignerComponent(",
			"    version = 1,",
			"    description = \"${3:What this extension does}\",",
			"    category = ComponentCategory.EXTENSION,",
			"    nonVisible = true,",
			"    iconName = \"icon.png\")",
			"class ${4:MyExt}(",
			"    private val container: ComponentContainer",
			") : AndroidNonvisibleComponent(container.`$form`()) {",
			"",
			"  @SimpleFunction(description = \"${5:What this block does}\")",
			"  fun ${6:DoSomething}() {",
			"    ${0}",
			"  }",
			"}",
		},
		Description: "Skeleton of a non-visible MIT App Inventor extension component class (Kotlin).",
	},
}

// updateVSCodeSnippets writes .vscode/aixfy.code-snippets. Fully
// generated: overwritten on every call.
func updateVSCodeSnippets(projectDir string) error {
	vscodeDir := filepath.Join(projectDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		return err
	}
	return writeJSONFile(filepath.Join(vscodeDir, "aixfy.code-snippets"), aixfySnippets)
}

// kotlin workspace.json types (JetBrains kotlin-lsp, undocumented format,
// community-proven). The file is fully generated — it is overwritten on
// every call, so no user edits survive a sync.
type kotlinWorkspace struct {
	Modules        []kotlinModule  `json:"modules"`
	Libraries      []kotlinLibrary `json:"libraries"`
	SDKs           []kotlinSDK     `json:"sdks"`
	KotlinSettings []any           `json:"kotlinSettings"`
}

type kotlinModule struct {
	Name         string              `json:"name"`
	Type         string              `json:"type"`
	Dependencies []kotlinDependency  `json:"dependencies"`
	ContentRoots []kotlinContentRoot `json:"contentRoots"`
}

type kotlinDependency struct {
	Type  string `json:"type"`
	Name  string `json:"name,omitempty"`
	Scope string `json:"scope,omitempty"`
}

type kotlinContentRoot struct {
	Path        string             `json:"path"`
	SourceRoots []kotlinSourceRoot `json:"sourceRoots"`
}

type kotlinSourceRoot struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

type kotlinLibrary struct {
	Name  string       `json:"name"`
	Type  *string      `json:"type"`
	Roots []kotlinRoot `json:"roots"`
}

type kotlinRoot struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

type kotlinSDK struct {
	Name           string  `json:"name"`
	Type           string  `json:"type"`
	HomePath       string  `json:"homePath"`
	Roots          []any   `json:"roots"`
	Version        *string `json:"version"`
	AdditionalData string  `json:"additionalData"`
}

// libraryName is the jar file name minus ".jar". Every AAR's
// classes jar is literally <dir>/classes.jar, so naming it "classes"
// collides as soon as a project has two AARs: an extracted AAR's
// classes.jar is named after its AAR directory instead
// (e.g. "appcompat-1.6.1-classes").
func libraryName(jarPath string) string {
	base := filepath.Base(jarPath)
	if base == "classes.jar" {
		parent := filepath.Base(filepath.Dir(jarPath))
		if parent != "" && parent != "." && parent != "/" {
			return parent + "-classes"
		}
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

// updateKotlinWorkspace writes workspace.json at the project root for the
// JetBrains kotlin-lsp server (its JSON importer reads workspace.json from
// the workspace root). Fully generated: overwritten on every call.
//
// Format notes, all proven live against kotlin-lsp 271.2085.0 (see
// ~/workspace/aixfy-ide-check/kotlin-lsp-proof/REPORT.md): dependency
// scope is lowercase "compile" (the server's DependencyDataScope enum
// has lowercase @SerialName values); every library carries
// "type": null (LibraryData.type is required); every SDK carries
// "version": null and "additionalData": "" (both required);
// kotlinSettings is a list, not an object ([] suffices); source-root
// type is "java-source" — the old "JAVA_SOURCE" parsed fine but put
// the file in no source root, so Kotlin analysis silently never ran.
// Library and content-root paths are project-relative when the file
// lives inside the project (the server resolves them against the
// workspace root — proven live), absolute otherwise.
func updateKotlinWorkspace(projectDir string, jars []string, sources map[string]string, jdkHome string) error {
	// No JDK: the module declares inheritedSdk, so writing sdks: []
	// leaves a dangling SDK reference. Fail instead of writing a
	// workspace the server cannot use; callers report the error.
	if jdkHome == "" {
		return fmt.Errorf("no JDK found — workspace.json needs a JDK (set JAVA_HOME or java_home in aixfy.yml)")
	}
	srcDir := editorRelPath(projectDir, filepath.Join(projectDir, "src"))

	// Sources are keyed by absolute binary jar path (as
	// classpathSources returns them); look them up on the absolute
	// form and emit the editor-relative form.
	srcByBin := make(map[string]string, len(sources))
	for bin, src := range sources {
		srcByBin[filepath.Clean(bin)] = src
	}

	var deps []kotlinDependency
	var libs []kotlinLibrary
	seen := make(map[string]bool)
	seenNames := make(map[string]int)
	for _, jar := range jars {
		p := editorRelPath(projectDir, jar)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		name := libraryName(p)
		// Disambiguate any remaining basename collision (two jars
		// with the same file name from different directories).
		if n, ok := seenNames[name]; ok {
			seenNames[name] = n + 1
			name = fmt.Sprintf("%s-%d", name, n+1)
		} else {
			seenNames[name] = 1
		}
		deps = append(deps, kotlinDependency{Type: "library", Name: name, Scope: "compile"})
		roots := []kotlinRoot{{Path: p, Type: "CLASSES"}}
		absJar := jar
		if !filepath.IsAbs(absJar) {
			absJar = filepath.Join(projectDir, absJar)
		}
		if src, ok := srcByBin[filepath.Clean(absJar)]; ok {
			roots = append(roots, kotlinRoot{Path: editorRelPath(projectDir, src), Type: "SOURCES"})
		}
		libs = append(libs, kotlinLibrary{Name: name, Type: nil, Roots: roots})
	}
	if deps == nil {
		deps = []kotlinDependency{}
	}
	if libs == nil {
		libs = []kotlinLibrary{}
	}
	deps = append(deps, kotlinDependency{Type: "inheritedSdk"})

	sdks := []kotlinSDK{}
	if jdkHome != "" {
		sdks = append(sdks, kotlinSDK{
			Name:           javaRuntimeName(jdkHome),
			Type:           "JDK",
			HomePath:       editorRelPath(projectDir, jdkHome),
			Roots:          []any{},
			Version:        nil,
			AdditionalData: "",
		})
	}

	ws := kotlinWorkspace{
		Modules: []kotlinModule{{
			Name:         filepath.Base(filepath.Clean(projectDir)),
			Type:         "JAVA_MODULE",
			Dependencies: deps,
			ContentRoots: []kotlinContentRoot{{
				Path:        srcDir,
				SourceRoots: []kotlinSourceRoot{{Path: srcDir, Type: "java-source"}},
			}},
		}},
		Libraries:      libs,
		SDKs:           sdks,
		KotlinSettings: []any{},
	}

	return writeJSONFile(filepath.Join(projectDir, "workspace.json"), ws)
}

// errIDEFileWrite marks a refreshIDEFiles failure that happened
// while writing the editor files themselves (B3-L5): the
// dependencies resolved fine, only the VS Code / kotlin-lsp files
// could not be written (e.g. a read-only .vscode/). Callers that
// treat the editor files as optional extras (`aixfy sync`, like
// `aixfy create`) test for it with errors.Is and warn instead of
// failing; callers for whom the files are the whole point
// (`aixfy ide`) fail on any error, sentinel or not. Resolution
// failures (unresolvable deps, AAR extraction, classpath) are
// returned plain and still fail every caller.
var errIDEFileWrite = errors.New("failed to write IDE files")

// refreshIDEFiles is the sync-path entry point for the IDE files: extract
// project AARs (idempotent), compute the compile classpath + sources,
// resolve the JDK, and rewrite the VS Code / kotlin-lsp files for
// fs.Cwd. Called from RunSync and `aixfy ide` (wiring done by the
// caller). Returns the first error encountered.
func refreshIDEFiles(fs *services.FileService, lib *services.LibService, cfg *config.Config, warn func(string)) error {
	return refreshIDEFilesResolved(fs, lib, cfg, warn, nil, nil, nil, false)
}

// refreshIDEFilesResolved is refreshIDEFiles with the dependency
// resolution optionally done by the caller: when resolved is
// true, deps/closure are the caller's snapshots and the AAR
// extraction is skipped (the caller — the build's auto-sync —
// already extracted the provided and project AARs before
// deferring this refresh to overlap the compile; re-extracting
// on the refresh goroutine would race the compile reading the
// extracted classes.jars). The writers below only read jars and
// write editor files, which is what makes the overlap safe.
func refreshIDEFilesResolved(fs *services.FileService, lib *services.LibService, cfg *config.Config, warn func(string), deps []resolver.Artifact, closure []resolver.Artifact, closureErr error, resolved bool) error {
	// warn is the caller's deduped warning channel (A3-L4): the
	// stdlib collapse inside compileClasspathWithDeps is the same
	// fact the caller may already have warned about from its own
	// collapse call, so the caller passes its warnOnce here.
	// A nil warn keeps the old direct behaviour.
	if warn == nil {
		warn = func(msg string) { fs.Warn(msg) }
	}
	// AARs must be extracted before ClasspathJars can resolve them to
	// their classes.jar — ExtensionDependencies already extracts local
	// AARs, but provided AARs are only extracted by sync, so do it here
	// too. ExtractAars skips AARs whose destination already exists.
	if !resolved {
		var err error
		deps, err = lib.ExtensionDependencies(cfg, true, true, true)
		if err != nil {
			return err
		}
		var aars []string
		for _, art := range deps {
			if services.HasExtFold(art.ArtifactFile, ".aar") {
				aars = append(aars, art.ArtifactFile)
			}
		}
		if len(aars) > 0 {
			if _, err := lib.ExtractAars(aars); err != nil {
				return err
			}
		}
		closure, closureErr = lib.ExtensionDependencies(cfg, false, false, true)
	}

	jars, err := compileClasspathWithDepsAndClosure(lib, cfg, deps, closure, closureErr, warn, false)
	if err != nil {
		return err
	}
	sources, err := classpathSourcesWithDeps(lib, cfg, deps, warn)
	if err != nil {
		return err
	}

	jdkHome, err := fs.JavaHomeDir()
	if err != nil {
		jdkHome = ""
	}

	// The Kotlin-server recommendation and the Kotlin stdlib on the
	// compile classpath must use the same condition
	// (cfg.Kotlin.Enabled): the old `|| hasKotlinSources` recommended
	// the server for a project whose stdlib the build never added.
	kotlin := cfg.Kotlin.Enabled

	projectDir := fs.Cwd
	if err := updateVSCodeSettings(projectDir, jars, sources, jdkHome); err != nil {
		return fmt.Errorf("%w: %v", errIDEFileWrite, err)
	}
	if err := updateVSCodeExtensions(projectDir, kotlin); err != nil {
		return fmt.Errorf("%w: %v", errIDEFileWrite, err)
	}
	if err := updateVSCodeSnippets(projectDir); err != nil {
		return fmt.Errorf("%w: %v", errIDEFileWrite, err)
	}
	if jdkHome == "" {
		// No JDK: do not write an SDK-less workspace.json (its
		// module declares inheritedSdk but no SDK exists). Warn
		// and keep the VS Code files, which are still valid.
		warn("No JDK found — skipping workspace.json (set JAVA_HOME or java_home in aixfy.yml to generate it).")
		return nil
	}
	if err := updateKotlinWorkspace(projectDir, jars, sources, jdkHome); err != nil {
		return fmt.Errorf("%w: %v", errIDEFileWrite, err)
	}
	return nil
}
