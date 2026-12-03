package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Shared dependencies (`shared_deps:` in aixfy.yml) — libraries the
// extension bundles whole, unoptimized, instead of merging into
// AndroidRuntime.jar.
//
// Why this exists: a normal dependency's classes are merged into
// AndroidRuntime.jar (and shrunk by R8/ProGuard when enabled), so when
// two extensions in one app bundle the same library the app build sees
// its classes twice. A shared dependency ships as-is, exactly once per
// app, and stays loadable as-is.
//
// Where each kind lands in the .aix — verified against
// appinventor-sources (master), not assumed:
//   - An AAR goes to <package>/aars/<file>.aar, named in the
//     "libraries" field of component_build_infos.json. MIT's
//     AttachAarLibs task only processes libraries ending in ".aar"
//     and reads them from <extCompDir>/aars/<name> for external
//     components, explodes them once per app, and de-duplicates by
//     package name — so two extensions sharing the same AAR attach
//     it once. This is the same layout resource AARs already use
//     (see aar.go); a shared AAR just takes that path even when it
//     carries no resources, and even with optimize_aars on.
//   - A plain JAR goes to <package>/files/<file>.jar, also named in
//     "libraries". AttachAarLibs skips non-.aar entries, so they stay
//     in libsNeeded — and GenerateClasses then reads each one from
//     <extCompDir>/files/<name> (RUNTIME_FILES_DIR is "/files/"),
//     puts it on the app-build classpath and dexes it into the app.
//     A JAR staged under aars/ would never be picked up, so the two
//     kinds deliberately land in different directories.
//
// What is NOT done to a shared dependency: its classes never enter
// AndroidRuntime.jar (the merge loop skips shared artifacts before
// the resource-AAR and merge branches), so R8/ProGuard — which only
// ever rewrite AndroidRuntime.jar — and the desugarer — which only
// rewrites the extension sources jar (and repacked AARs) — never
// touch it. The staged copy is byte-identical to the resolved
// artifact, except that a shared AAR carrying a bare <id> in a values
// XML goes through the same fixShortIds rewrite as every other
// shipped AAR (see stageShippedAars): MIT's aapt rejects those.

// sharedDepConflictKey identifies a library for duplicate detection:
// group:artifact[:packaging][:classifier]. The packaging is part of
// the key (a jar and an aar variant of the same group:artifact are
// different artifacts), matching resolver.ArtifactCoordinate.
// ConflictKey. A local file entry (deps/foo.aar) has no coordinate,
// so its file name is its own key.
func sharedDepConflictKey(coord string) string {
	c, err := resolver.ParseArtifactCoordinate(coord)
	if err != nil {
		return coord
	}
	return c.ConflictKey()
}

// resolveSharedDeps matches every `shared_deps:` entry against the
// resolved dependency artifacts and returns the matched artifacts,
// keyed by artifact coordinate (the key the merge loop looks them up
// by). It fails loudly when:
//   - an entry is not a valid coordinate (and not a local .jar/.aar
//     file name),
//   - an entry was not resolved (not downloaded/synced — usually
//     because `aixfy sync` never ran for it, or the coordinate does
//     not exist),
//   - two entries name the same library (same group:artifact, even
//     at different versions — only one version of a library can ship
//     in an extension),
//   - an entry resolves to a pom-packaged marker (a
//     Kotlin-multiplatform aggregator or a relocation marker),
//     which ships no classes of its own.
//
// An entry that is also in `dependencies:` is fine: it matches the
// same artifact and is simply shipped whole instead of merged.
func resolveSharedDeps(cfg *config.Config, deps []resolver.Artifact) (map[string]resolver.Artifact, error) {
	matched := make(map[string]resolver.Artifact, len(cfg.SharedDeps))
	seenKeys := make(map[string]string, len(cfg.SharedDeps))
	for _, entry := range cfg.SharedDeps {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		var art *resolver.Artifact
		if services.HasExtFold(entry, ".jar") || services.HasExtFold(entry, ".aar") {
			// Local file, same form as a `dependencies:` entry:
			// ExtensionDependencies carries it with the file name
			// as its coordinate.
			for i := range deps {
				if deps[i].Coordinate == entry {
					art = &deps[i]
					break
				}
			}
			if art == nil {
				return nil, fmt.Errorf("shared_deps: local file %q was not resolved (is it in deps/ and listed under dependencies: or shared_deps:?)", entry)
			}
		} else {
			coord, err := resolver.ParseArtifactCoordinate(entry)
			if err != nil {
				return nil, fmt.Errorf("shared_deps: %q is not a valid dependency coordinate (want group:artifact:version): %v", entry, err)
			}
			key := coord.ConflictKey()
			if prev, dup := seenKeys[key]; dup {
				return nil, fmt.Errorf("shared_deps: %q duplicates %q (same library %s — only one version of a library can be shared)", entry, prev, key)
			}
			seenKeys[key] = entry
			// Exact coordinate first; otherwise the highest-version
			// artifact with the same group:artifact — the same
			// fallback ExtensionDependencies uses when conflict
			// resolution replaced the requested version.
			for i := range deps {
				if deps[i].Coordinate == entry {
					art = &deps[i]
					break
				}
			}
			if art == nil {
				for i := range deps {
					if sharedDepConflictKey(deps[i].Coordinate) == key {
						art = &deps[i]
						break
					}
				}
			}
			if art == nil {
				// Same group:artifact regardless of packaging: a
				// 3-part entry (group:artifact:version) parses with
				// packaging "jar", but the artifact it names is
				// often an AAR (androidx.appcompat:appcompat:1.6.1
				// is the usual spelling). The conflict-key match
				// above already preferred an exact-packaging hit.
				for i := range deps {
					if dc, err := resolver.ParseArtifactCoordinate(deps[i].Coordinate); err == nil && dc.GroupID == coord.GroupID && dc.ArtifactID == coord.ArtifactID && dc.Classifier == coord.Classifier {
						art = &deps[i]
						break
					}
				}
			}
			if art == nil {
				return nil, fmt.Errorf("shared_deps: dependency %q could not be resolved (no artifact was downloaded for it) — check the coordinate and run `aixfy sync`", entry)
			}
		}
		// A pom-packaged match (a Kotlin-multiplatform aggregator
		// marker, or a relocation marker) ships no classes of its
		// own — sharing it whole is meaningless, and the merge
		// loop used to fail on it only after minutes of compiling
		// ("unexpected packaging"). Fail here, up front, naming
		// the artifact that carries the classes instead.
		if art.Packaging == "pom" {
			return nil, fmt.Errorf("shared_deps: %q is pom-packaged and ships no classes of its own — only AAR/JAR artifacts can be shared whole (share the artifact that carries the classes, e.g. the -jvm variant of a Kotlin multiplatform library)", entry)
		}
		// Local entries go through the same duplicate check, keyed
		// by file name (their conflict key).
		key := sharedDepConflictKey(art.Coordinate)
		if prev, dup := seenKeys[key]; dup && prev != entry {
			return nil, fmt.Errorf("shared_deps: %q duplicates %q (same library %s — only one version of a library can be shared)", entry, prev, key)
		}
		seenKeys[key] = entry
		matched[art.Coordinate] = *art
	}
	return matched, nil
}

// validateSharedDeps resolves `shared_deps:` up front in the build —
// right after the sync step, before compilation — so an entry that
// cannot be resolved or that duplicates another shared entry fails
// the build here with the entry named, instead of dying halfway
// through the merge after minutes of compiling.
func (bc *BuildCommand) validateSharedDeps(cfg *config.Config) error {
	if len(cfg.SharedDeps) == 0 {
		return nil
	}
	deps, err := bc.lib.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		return fmt.Errorf("shared_deps: could not list resolved dependencies: %w", err)
	}
	if _, err := resolveSharedDeps(cfg, deps); err != nil {
		return err
	}
	return nil
}

// recordShippedDepKey records the library behind one shipped AAR/JAR
// under its conflict key, and fails when a different artifact with
// the same group:artifact is already shipping — that would stage two
// versions of one library in the .aix. The same artifact shipping
// through both paths (a shared dep that is also a resource AAR, for
// example) is the same coordinate, so it passes: it is recorded once.
func (bc *BuildCommand) recordShippedDepKey(art resolver.Artifact) error {
	if bc.shippedDepKeys == nil {
		bc.shippedDepKeys = make(map[string]string)
	}
	key := sharedDepConflictKey(art.Coordinate)
	if prev, ok := bc.shippedDepKeys[key]; ok && prev != art.Coordinate {
		return fmt.Errorf("shared_deps: %q duplicates already-shipped %q (same library %s with a different version — only one version of a library can ship in an extension)", art.Coordinate, prev, key)
	}
	bc.shippedDepKeys[key] = art.Coordinate
	return nil
}

// shipSharedDep records one shared dependency for whole shipping and
// logs it. AARs join shippedAars (staged under aars/ by
// stageShippedAars, whole even with optimize_aars — see
// sharedAarPaths); plain JARs join sharedJarArts (staged under
// files/ by stageSharedJars). Either way the merge loop must `continue`
// after this call: no classes from this artifact may enter
// AndroidRuntime.jar.
func (bc *BuildCommand) shipSharedDep(art resolver.Artifact) error {
	if err := bc.recordShippedDepKey(art); err != nil {
		return err
	}
	if art.Packaging == "aar" || services.HasExtFold(art.ArtifactFile, ".aar") {
		bc.shippedAars = append(bc.shippedAars, art.ArtifactFile)
		bc.shippedAarArts = append(bc.shippedAarArts, art)
		if bc.sharedAarPaths == nil {
			bc.sharedAarPaths = make(map[string]bool)
		}
		bc.sharedAarPaths[art.ArtifactFile] = true
		bc.lgr.Info(fmt.Sprintf("Shipping shared dependency whole (not merged into AndroidRuntime.jar): %s", filepath.Base(art.ArtifactFile)))
		return nil
	}
	if art.Packaging == "jar" || services.HasExtFold(art.ArtifactFile, ".jar") {
		bc.sharedJarArts = append(bc.sharedJarArts, art)
		bc.lgr.Info(fmt.Sprintf("Shipping shared dependency whole (not merged into AndroidRuntime.jar): %s", filepath.Base(art.ArtifactFile)))
		return nil
	}
	return fmt.Errorf("shared_deps: %q has unexpected packaging %q (want an AAR or a JAR)", art.Coordinate, art.Packaging)
}

// stageSharedJars copies the shared plain-JAR dependencies into the
// raw build directory's files/ folder, so the .aix packager writes
// them as <package>/files/<file>.jar — where MIT's GenerateClasses
// reads non-AAR "libraries" entries from (see the package comment).
// The copies are byte-identical to the resolved artifacts. A shared
// JAR named AndroidRuntime.jar would overwrite the extension's own
// runtime jar, so it fails loudly instead.
func (bc *BuildCommand) stageSharedJars() error {
	if len(bc.sharedJarArts) == 0 {
		return nil
	}
	filesDir := filepath.Join(bc.fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		return err
	}
	staged := make(map[string]bool, len(bc.sharedJarArts))
	for _, art := range bc.sharedJarArts {
		base := filepath.Base(art.ArtifactFile)
		// The guard is case-insensitive: on a case-insensitive
		// filesystem androidruntime.jar IS AndroidRuntime.jar
		// and would overwrite the extension's own runtime jar.
		if strings.EqualFold(base, "AndroidRuntime.jar") {
			return fmt.Errorf("shared_deps: %q resolves to a file named AndroidRuntime.jar, which would overwrite the extension's own runtime jar", art.Coordinate)
		}
		// The key is lowercased: on a case-insensitive
		// filesystem Foo-1.0.jar and foo-1.0.jar are the same
		// staged file (same rule as stageShippedAars).
		if staged[strings.ToLower(base)] {
			return fmt.Errorf("shared_deps: two shared dependencies resolve to the same file name %q — only one version of a library can be shared", base)
		}
		staged[strings.ToLower(base)] = true
		dest := filepath.Join(filesDir, base)
		if err := copyFile(art.ArtifactFile, dest); err != nil {
			return fmt.Errorf("failed to stage shared dependency %s: %w", art.Coordinate, err)
		}
		bc.sharedJarNames = append(bc.sharedJarNames, base)
	}
	return nil
}
