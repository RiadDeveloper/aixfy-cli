package resolver

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"aixfy/pkg/paths"
)

type Scope string

const (
	ScopeCompile  Scope = "compile"
	ScopeRuntime  Scope = "runtime"
	ScopeProvided Scope = "provided"
	ScopeTest     Scope = "test"
	ScopeSystem   Scope = "system"
	ScopeImport   Scope = "import"
)

// Artifact represents a downloaded library or coordinate in the cache database.
type Artifact struct {
	Coordinate   string   `json:"coordinate"`
	Scope        Scope    `json:"scope"`
	ArtifactFile string   `json:"artifactFile"`
	SourcesJar   string   `json:"sourcesJar"`
	Dependencies []string `json:"dependencies"`
	Packaging    string   `json:"packaging"`
}

func (a *Artifact) GroupId() string {
	parts := strings.Split(a.Coordinate, ":")
	if len(parts) > 0 {
		return parts[0]
	}
	return ""
}

func (a *Artifact) ArtifactId() string {
	parts := strings.Split(a.Coordinate, ":")
	if len(parts) > 1 {
		return parts[1]
	}
	return ""
}

func (a *Artifact) VersionStr() string {
	// Coordinates are g:a:v, g:a:packaging:v or
	// g:a:packaging:classifier:v — the version is always the LAST
	// segment, never parts[2] (that is the packaging for 4/5-part
	// coordinates).
	coord, err := ParseArtifactCoordinate(a.Coordinate)
	if err != nil {
		return ""
	}
	return coord.Version
}

// LocalAarExtractName returns the directory name under
// .AIXFY/build/extracted-aars for a local AAR, given its path
// relative to the project's deps/ directory. A top-level AAR keeps
// its plain stem; an AAR in a sub-directory gets the stem plus a
// disambiguator derived from the parent path and a short hash of the
// full relative path — the same flattened-identity-plus-hash pattern
// as the D8 repack disambiguator — so two AARs sharing a basename
// (deps/a/foo.aar vs deps/b/foo.aar) never extract into each other.
// The name is a pure function of the relative path, so ExtractAars,
// extractedAarDir and ClassesJar all agree without shared state.
func LocalAarExtractName(rel string) string {
	stem := strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel))
	parent := filepath.Dir(rel)
	if parent == "." {
		return stem
	}
	flat := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, filepath.ToSlash(parent))
	sum := sha256.Sum256([]byte(filepath.ToSlash(rel)))
	return stem + "-" + flat + "-" + hex.EncodeToString(sum[:4])
}

// localAarExtractDir returns the extraction directory for a local
// AAR artifact — one whose coordinate is its deps/-relative file
// path (as LibService builds local artifacts) — and whether this
// artifact is one. Remote artifacts (Maven coordinates) return
// false and keep the sibling-directory layout.
func (a *Artifact) localAarExtractDir() (string, bool) {
	if a.Packaging != "aar" && !paths.HasExtFold(a.ArtifactFile, ".aar") {
		return "", false
	}
	rel := filepath.ToSlash(filepath.Clean(a.Coordinate))
	if !strings.HasSuffix(strings.ToLower(rel), ".aar") {
		return "", false
	}
	file := filepath.ToSlash(a.ArtifactFile)
	if !strings.HasSuffix(file, "/"+rel) {
		return "", false
	}
	// file is <project>/deps/<rel>: strip the relative path to get
	// <project>/deps, then step up to the project root.
	depsDir := strings.TrimSuffix(file, "/"+rel)
	projectRoot := filepath.Dir(depsDir)
	return filepath.Join(projectRoot, ".AIXFY", "build", "extracted-aars", LocalAarExtractName(rel)), true
}

// ClassesJar returns the path to the JAR file containing the compiled bytecode.
// For AAR files, it refers to the classes.jar inside the extracted folder.
func (a *Artifact) ClassesJar() (string, error) {
	if a.Packaging == "jar" || paths.HasExtFold(a.ArtifactFile, ".jar") {
		return a.ArtifactFile, nil
	}
	if a.Packaging == "aar" || paths.HasExtFold(a.ArtifactFile, ".aar") {
		// Local AARs extract under .AIXFY/build/extracted-aars,
		// not next to the AAR file under deps/ — the old
		// sibling-directory computation pointed at a
		// classes.jar that never exists for them, so their
		// classes never reached the .aix.
		if dir, ok := a.localAarExtractDir(); ok {
			return filepath.Join(dir, "classes.jar"), nil
		}
		dir := filepath.Dir(a.ArtifactFile)
		nameWithoutExt := strings.TrimSuffix(filepath.Base(a.ArtifactFile), filepath.Ext(a.ArtifactFile))
		extractedDir := filepath.Join(dir, nameWithoutExt)
		return filepath.Join(extractedDir, "classes.jar"), nil
	}
	return "", fmt.Errorf("unexpected packaging (%s) for %s", a.Packaging, a.Coordinate)
}

// ClasspathJars returns the unique paths to the classes jars of this artifact and its dependencies recursively.
// A pom-packaged artifact is skipped outright (NEW-20): it has no
// classes by design, and the real classes ship in its -jvm variant,
// which is also in the closure — so there is no error to surface.
// A ClassesJar() failure on any other artifact no longer silently drops
// that artifact's whole subtree: the walk still descends into its
// dependencies (their jars are known and usable) and the first
// error is returned alongside the jars collected, so callers can
// surface it instead of compiling against a partial classpath
// with no word about the missing jars. Build-critical callers
// fail on the error; editor-file callers warn and continue.
func (a *Artifact) ClasspathJars(artifactIndex map[string]*Artifact) ([]string, error) {
	visited := make(map[string]bool)
	var firstErr error
	var collect func(*Artifact) []string
	collect = func(art *Artifact) []string {
		if visited[art.Coordinate] {
			return nil
		}
		visited[art.Coordinate] = true

		var res []string
		if art.Packaging == "pom" {
			// NEW-20: a pom-packaged artifact has no classes by
			// design — Kotlin-multiplatform root artifacts
			// (e.g. kotlinx-coroutines-core, atomicfu) declare
			// <packaging>pom</packaging> and the real classes
			// ship in the -jvm variant, which is also in the
			// closure. Skipping it here (same field check as
			// collectEditorJars' C1 pom marker) keeps the
			// strict callers failing loudly on every other
			// ClassesJar error — missing jar, wrong packaging
			// with classes — while a pom root no longer fails
			// the build. Still descend below: the subtree's
			// jars (the -jvm variant) are known and usable.
		} else if cJar, err := art.ClassesJar(); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("cannot resolve classes jar for %s: %w", art.Coordinate, err)
			}
			// Still descend: the subtree's jars are usable even
			// when this artifact's own jar path is unknown.
		} else {
			res = []string{cJar}
		}

		for _, depCoord := range art.Dependencies {
			if depArt, exists := artifactIndex[depCoord]; exists {
				res = append(res, collect(depArt)...)
			}
		}
		return res
	}

	rawResult := collect(a)
	// Deduplicate
	seen := make(map[string]bool)
	var unique []string
	for _, path := range rawResult {
		if !seen[path] && path != "" {
			seen[path] = true
			unique = append(unique, path)
		}
	}
	return unique, firstErr
}
