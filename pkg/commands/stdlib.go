package commands

import (
	"fmt"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Kotlin stdlib bundling and version collapse (F1/F5/F6).
//
// MIT's App Inventor runtime ships no Kotlin anywhere — no stdlib in
// its AndroidRuntime.jar, on its build server, or in the Companion —
// so an extension whose code (or whose dependencies' code) references
// kotlin/* must bundle the stdlib itself, or it crashes at runtime
// with NoClassDefFoundError. The template used to declare the stdlib
// as `compile_time:` ("already provided by the App Inventor runtime"),
// which only puts it on the compile classpath: the merge loop never
// sees it, and the shipped .aix has zero kotlin classes. Both halves
// of the fix live here and in mergeToAndroidRuntimeJar (build.go):
// new projects declare the stdlib under `dependencies:` so it merges
// like any other compile dependency, and the merge step additionally
// bundles KotlinRuntimeJars(CompilerVersion) for Kotlin projects
// whose aixfy.yml still carries the old compile_time shape.

// isKotlinStdlibCoord reports whether a dependency coordinate is the
// Kotlin standard library (kotlin-stdlib and its -jdk7/-jdk8/-common
// variants share the prefix; a runtime file named
// "annotations.jar" does not match — its coordinate is the bare file
// name). This is narrower than isKotlinStdlibProvided (build.go),
// which also matches org.jetbrains:annotations: the annotations jar
// is a different artifact with its own versioning, and collapsing it
// is neither needed (CLASS-retention markers are never loaded at
// runtime) nor safe to guess at.
func isKotlinStdlibCoord(coord string) bool {
	return strings.HasPrefix(coord, "org.jetbrains.kotlin:kotlin-stdlib")
}

// stdlibCoordVersion returns the version of a kotlin-stdlib
// coordinate, or "" when the coordinate is not the stdlib.
func stdlibCoordVersion(coord string) string {
	if !isKotlinStdlibCoord(coord) {
		return ""
	}
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return ""
	}
	return c.Version
}

// stdlibConflictKey returns the group:artifact key of a stdlib
// coordinate (kotlin-stdlib, -jdk7, -jdk8 and -common are four
// different artifacts with versions that move independently), or ""
// when the coordinate is not the stdlib.
func stdlibConflictKey(coord string) string {
	if !isKotlinStdlibCoord(coord) {
		return ""
	}
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return ""
	}
	return c.ConflictKey()
}

// closureStdlibVersion returns the version of the exact
// org.jetbrains.kotlin:kotlin-stdlib artifact in the resolved
// closure, or "" when the closure carries no stdlib. Only the exact
// artifact counts: the -jdk7/-jdk8/-common variants carry their own
// versions (1.9.25 stdlib ships with 1.8.22 jdk7/jdk8), so a max over
// the family would name the wrong version.
func closureStdlibVersion(closure []resolver.Artifact) string {
	for _, art := range closure {
		if c, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil &&
			c.GroupID == "org.jetbrains.kotlin" && c.ArtifactID == "kotlin-stdlib" {
			return c.Version
		}
	}
	return ""
}

// dropSupersededProvidedStdlib drops every kotlin-stdlib artifact in
// provided whose version differs from the version the extension
// actually ships for the same artifact (closure — the resolved
// closure, compile/runtime scope), and warns naming both versions.
// Comparison is per artifact (kotlin-stdlib, -jdk7, -jdk8, -common
// each against its own closure version), and the two lists' provenance
// is what makes an artifact "provided" — NOT the stored Scope field:
// the provided box stores its artifacts with scope "compile" (the dev
// sync fetches them under that scope), so a scope check would never
// match and the collapse would silently do nothing. When the closure
// has no such artifact, or the versions agree, the list is returned
// unchanged.
//
// Why: for a Java project with Kotlin-written dependencies
// (OneSignal), the closure ships stdlib 1.9.25 while the provided
// box carries 2.4.21 (synced by a Kotlin project). Both jars land on
// the compile classpath and in the shrinker library jars, so code
// can compile against a 2.4.21-only API and then fail at runtime
// with NoSuchMethodError — the shipped jar has only 1.9.25. The
// closure's version wins because it is the version that ends up in
// the .aix; the provided copy is only ever a compile-time view of
// the same library.
func dropSupersededProvidedStdlib(closure, provided []resolver.Artifact, warn func(string)) []resolver.Artifact {
	closureVers := make(map[string]string)
	for _, art := range closure {
		key := stdlibConflictKey(art.Coordinate)
		if key == "" {
			continue
		}
		v := stdlibCoordVersion(art.Coordinate)
		if v == "" {
			continue
		}
		if cur, ok := closureVers[key]; !ok || resolver.ParseMavenVersion(v).GreaterThan(resolver.ParseMavenVersion(cur)) {
			closureVers[key] = v
		}
	}
	if len(closureVers) == 0 {
		return provided
	}
	var kept []resolver.Artifact
	var dropped []string
	for _, art := range provided {
		v := stdlibCoordVersion(art.Coordinate)
		if v == "" {
			kept = append(kept, art)
			continue
		}
		if cv, ok := closureVers[stdlibConflictKey(art.Coordinate)]; ok && cv != v {
			dropped = append(dropped, art.Coordinate+" (ships "+cv+")")
			continue
		}
		kept = append(kept, art)
	}
	if len(dropped) > 0 && warn != nil {
		warn(fmt.Sprintf("dropping provided kotlin-stdlib %s so code cannot compile against APIs the shipped version does not have", strings.Join(dropped, ", ")))
	}
	return kept
}

// collapseProvidedStdlib drops superseded stdlib artifacts from a
// provided-side list (ProvidedDependencies, or the IntelliJ/Eclipse
// editor lists): the closure is resolved here, so callers never have
// to guess which list an artifact came from. On resolution failure
// the list is returned unchanged — no collapse is safer than a
// collapse computed from a half-resolved closure.
func collapseProvidedStdlib(lib *services.LibService, cfg *config.Config, provided []resolver.Artifact, warn func(string)) []resolver.Artifact {
	closure, err := lib.ExtensionDependencies(cfg, false, false, true)
	return collapseProvidedStdlibWithClosure(closure, err, provided, warn)
}

// collapseProvidedStdlibWithClosure is collapseProvidedStdlib
// over an already-resolved closure (and its resolution error):
// the build's overlapped IDE refresh resolves the closure on the
// sync goroutine and hands the snapshot over, so the refresh
// goroutine never resolves dependencies concurrently with the
// compile. A resolution error returns the list unchanged, same
// as the resolving form.
func collapseProvidedStdlibWithClosure(closure []resolver.Artifact, closureErr error, provided []resolver.Artifact, warn func(string)) []resolver.Artifact {
	if closureErr != nil {
		return provided
	}
	return dropSupersededProvidedStdlib(closure, provided, warn)
}

// collapseStdlibInDeps drops superseded stdlib artifacts from a
// mixed dependency list (ExtensionDependencies with the provided box
// included, as compileClasspath uses) and returns the filtered list
// plus the closure's stdlib version ("" when the closure ships none).
// Membership in the closure — by coordinate — is what marks an
// artifact as shipped; everything else in the list came from the
// provided side and is collapse-eligible.
func collapseStdlibInDeps(lib *services.LibService, cfg *config.Config, deps []resolver.Artifact, warn func(string)) ([]resolver.Artifact, string) {
	closure, err := lib.ExtensionDependencies(cfg, false, false, true)
	return collapseStdlibInDepsWithClosure(closure, err, deps, warn)
}

// collapseStdlibInDepsWithClosure is collapseStdlibInDeps over
// an already-resolved closure — see
// collapseProvidedStdlibWithClosure for why the snapshot form
// exists.
func collapseStdlibInDepsWithClosure(closure []resolver.Artifact, closureErr error, deps []resolver.Artifact, warn func(string)) ([]resolver.Artifact, string) {
	if closureErr != nil {
		return deps, ""
	}
	closureCoords := make(map[string]bool, len(closure))
	for _, art := range closure {
		closureCoords[art.Coordinate] = true
	}
	var providedSide []resolver.Artifact
	for _, art := range deps {
		if !closureCoords[art.Coordinate] {
			providedSide = append(providedSide, art)
		}
	}
	keptProvided := dropSupersededProvidedStdlib(closure, providedSide, warn)
	keptSet := make(map[string]bool, len(keptProvided))
	for _, art := range keptProvided {
		keptSet[art.Coordinate] = true
	}
	var out []resolver.Artifact
	for _, art := range deps {
		if closureCoords[art.Coordinate] || keptSet[art.Coordinate] {
			out = append(out, art)
		}
	}
	return out, closureStdlibVersion(closure)
}

// stdlibTooOldForCompiler reports whether a closure stdlib
// version predates kotlin.enums.EnumEntries (1.8): Kotlin 2.4
// generates enum stubs and classes referencing it, so compiling
// a Kotlin project against an older shipped stdlib (OkHttp 4.10
// drags in 1.6.20) cannot work. An empty or unparseable version
// is not "too old" — no closure stdlib means the bundled one
// ships, and a version we cannot read must not block a build.
func stdlibTooOldForCompiler(closureVer string) bool {
	major, minor, _, ok := parseKotlinVersionFull(closureVer)
	if !ok {
		return false
	}
	return major < 1 || (major == 1 && minor < 8)
}
