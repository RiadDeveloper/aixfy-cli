// override: — replace a directly declared library (aixfy.yml `override:`).
//
// A directly declared library is one listed under `dependencies:`,
// `shared_deps:`, `provided_dependencies:` or `compile_time:`, plus
// the jars bundled in runtime/. An override entry names
// its replacement — a Maven coordinate (group:artifact:version) or a
// local .jar/.aar file in deps/ — and the replacement takes the
// declared artifact's place in BOTH the compile classpath AND the
// shipped runtime-jar merge, so a library that is also a compile
// dependency is merged at the override version, not the declared
// one. A file entry finds its target by the Maven identity the jar
// declares in its pom.properties (so a local gson-2.15.0.jar
// replaces the provided com.google.code.gson:gson), falling back
// to the file basename for jars with no pom.properties (the bundled
// ones). A coordinate entry finds its target by group:artifact.
//
// Two gates keep this loud instead of silent:
//   - ValidateOverrides (build + sync) resolves every replacement
//     and checks the named declared library exists; a missing
//     target or an unresolvable replacement fails the build.
//   - applyOverrides (lenient) does the actual substitution inside
//     ProvidedDependencies and ExtensionDependencies, so every
//     consumer — javac classpath, D8/R8 library jars, the desugar
//     classpath, the merge, the IDE files — sees the override.
//     It skips entries it cannot resolve: before the first sync the
//     box does not hold the replacement yet, and the strict gate
//     above is what reports that instead of this helper failing
//     every read-only command that lists dependencies.
//
// Gradle caveat: the Gradle resolver puts every coordinate into one
// configuration and keeps the newest version of a library — so the
// sync drops the declared root for an override (D-P2-11, see
// dropOverriddenSyncRoots): with the declared root gone the
// replacement is the only root for its group:artifact and wins in
// both configurations. It still loses when another dependency
// requires a newer version, and the strict gate below reports
// exactly that (naming the version the resolver kept).

package services

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// overridePair is one resolved `override:` entry: the replacement
// artifact plus what it replaces — a group:artifact key for a Maven
// coordinate, or a file basename for a local .jar/.aar.
type overridePair struct {
	entry       string // the aixfy.yml entry, for error messages
	isFile      bool
	coord       resolver.ArtifactCoordinate // coord entries only
	basename    string                      // file entries only
	pomIDs      []mavenID                   // file entries only: the jar's own Maven identity, from its pom.properties
	replacement resolver.Artifact
}

// mavenID is one Maven identity declared inside a jar file
// (META-INF/maven/<group>/<artifact>/pom.properties).
type mavenID struct {
	group    string
	artifact string
	version  string
}

// jarMavenIDs reads the Maven identities a jar file declares about
// itself. A real Maven Central jar carries exactly one
// pom.properties; a hand-built or bundled jar may carry none, in
// which case this returns nil and the caller falls back to matching
// the file by basename alone.
func jarMavenIDs(path string) []mavenID {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var ids []mavenID
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, "META-INF/maven/") || !strings.HasSuffix(f.Name, "/pom.properties") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			continue
		}
		id := mavenID{}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(k) {
			case "groupId":
				id.group = strings.TrimSpace(v)
			case "artifactId":
				id.artifact = strings.TrimSpace(v)
			case "version":
				id.version = strings.TrimSpace(v)
			}
		}
		if id.group != "" && id.artifact != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// pickJarMavenID chooses the jar's own Maven identity out of the
// pom.properties it declares. A fat jar can carry several (its own
// plus shaded dependencies'), and zip order is arbitrary, so
// pomIDs[0] was a coin flip: the replacement coordinate could name
// a shaded dependency instead of the jar itself. The identity
// whose artifact matches the file name's stem (gson-2.15.0.jar
// → gson) is the jar's own; otherwise the first in sorted
// group:artifact:version order wins, so the choice is
// deterministic either way.
func pickJarMavenID(ids []mavenID, basename string) (mavenID, bool) {
	if len(ids) == 0 {
		return mavenID{}, false
	}
	sorted := make([]mavenID, len(ids))
	copy(sorted, ids)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].group != sorted[j].group {
			return sorted[i].group < sorted[j].group
		}
		if sorted[i].artifact != sorted[j].artifact {
			return sorted[i].artifact < sorted[j].artifact
		}
		return sorted[i].version < sorted[j].version
	})
	stem := strings.TrimSuffix(basename, filepath.Ext(basename))
	// Every dash followed by a digit starts a possible
	// "<artifact>-<version>" split; the longest stem that matches
	// a declared artifact wins (so "my-lib-2.0" prefers "my-lib"
	// over "my", and "log4j-2-api-1.0" prefers "log4j-2-api").
	best := ""
	for i := 0; i+1 < len(stem); i++ {
		if stem[i] != '-' || stem[i+1] < '0' || stem[i+1] > '9' {
			continue
		}
		candidate := stem[:i]
		for _, id := range sorted {
			if id.artifact == candidate && len(candidate) > len(best) {
				best = candidate
			}
		}
	}
	if best != "" {
		for _, id := range sorted {
			if id.artifact == best {
				return id, true
			}
		}
	}
	return sorted[0], true
}

// isOverrideFile reports whether an `override:` entry names a local
// file (ends .jar/.aar) rather than a Maven coordinate.
func isOverrideFile(entry string) bool {
	return HasExtFold(entry, ".jar") || HasExtFold(entry, ".aar")
}

// resolveOverrideReplacements resolves every `override:` entry to
// its replacement artifact. A remote coordinate must already be in
// the extension dependency box (a sync downloads it — `override:`
// coordinates are sync roots, see DepsCommand.RunSync); a local file
// must exist in deps/. The error names the entry and says what to
// do — it never silently falls back to the un-overridden library.
func (ls *LibService) resolveOverrideReplacements(cfg *config.Config) ([]overridePair, error) {
	var pairs []overridePair
	for _, entry := range cfg.Override {
		if isOverrideFile(entry) {
			path := filepath.Join(ls.fs.LocalDepsDir(), entry)
			if _, err := os.Stat(path); err != nil {
				return nil, fmt.Errorf("override: replacement file %q not found in deps/ (%s)", entry, path)
			}
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(entry), "."))
			// A file replacement names the provided library it
			// replaces by the Maven identity the jar declares
			// about itself (its pom.properties): a gson-2.15.0.jar
			// replaces the provided com.google.code.gson:gson,
			// whatever version was declared. Without that, a file
			// could only ever replace a provided file with the
			// identical basename — a coordinate-provided library
			// could never be overridden by a local file at all
			// (J16). A jar with no pom.properties keeps the old
			// basename-only behaviour (e.g. the bundled
			// annotations.jar), and its coordinate stays the file
			// name.
			pomIDs := jarMavenIDs(path)
			coord := entry
			// D-P2-10: the replacement coordinate used to come
			// from pomIDs[0] — zip order, so a fat jar carrying
			// several pom.properties named a shaded dependency
			// instead of itself. pickJarMavenID takes the jar's
			// own identity (file-stem match, else first sorted),
			// and the pair keeps the ids sorted so validation
			// below is deterministic too.
			if id, ok := pickJarMavenID(pomIDs, entry); ok && id.version != "" {
				coord = id.group + ":" + id.artifact + ":" + id.version
			}
			sort.Slice(pomIDs, func(i, j int) bool {
				if pomIDs[i].group != pomIDs[j].group {
					return pomIDs[i].group < pomIDs[j].group
				}
				if pomIDs[i].artifact != pomIDs[j].artifact {
					return pomIDs[i].artifact < pomIDs[j].artifact
				}
				return pomIDs[i].version < pomIDs[j].version
			})
			pairs = append(pairs, overridePair{
				entry:    entry,
				isFile:   true,
				basename: filepath.Base(entry),
				pomIDs:   pomIDs,
				replacement: resolver.Artifact{
					Coordinate:   coord,
					Scope:        resolver.ScopeProvided,
					ArtifactFile: path,
					Packaging:    ext,
				},
			})
			continue
		}
		coord, err := resolver.ParseArtifactCoordinate(entry)
		if err != nil {
			return nil, fmt.Errorf("override: %q is not a valid Maven coordinate: %v", entry, err)
		}
		if ls.ExtensionDepsBox == nil {
			return nil, fmt.Errorf("override: %q has not been downloaded yet — run `aixfy sync`", entry)
		}
		art := ls.findBoxArtifactByCoord(entry)
		if art == nil {
			// The resolver may have kept a different version of
			// the same library instead: another dependency (or its
			// transitive) requires a newer version, so the
			// replacement never reaches the box — the sync drops
			// the declared root for an override (D-P2-11), so a
			// newer version in the box can only come from the rest
			// of the tree. Say which version won, instead of a
			// bare "not found".
			if winner := ls.findBoxArtifact(coord.GroupID, coord.ArtifactID); winner != nil {
				return nil, fmt.Errorf("override: %q was not downloaded — the resolver kept %s instead (another dependency requires that version; an override cannot pin an older version while the tree resolves a newer one)", entry, winner.Coordinate)
			}
			return nil, fmt.Errorf("override: %q has not been downloaded yet — run `aixfy sync`", entry)
		}
		ls.adjustArtifactPaths(art)
		pairs = append(pairs, overridePair{
			entry:       entry,
			coord:       coord,
			replacement: *art,
		})
	}
	return pairs, nil
}

// findBoxArtifactByCoord returns the box artifact for an `override:`
// coordinate entry: the exact key first, then — only for a bare
// g:a:v entry (the aixfy.yml form, no packaging spelled) — the
// group:artifact:version triple. A bare entry parses as packaging
// "jar", so its key never matches a resolved AAR (g:a:aar:v) or a
// classified variant, and the old raw Get missed it and blamed the
// version instead ("the resolver kept g:a:aar:1.6.1") when the
// resolver had kept exactly the version asked for, under its real
// packaging — the same bare-coordinate seed-miss as J12. An
// explicitly packaged entry never takes the triple fallback. Box
// keys are scanned in sorted order so the match is deterministic
// when two variants share one triple.
func (ls *LibService) findBoxArtifactByCoord(entry string) *resolver.Artifact {
	if ls.ExtensionDepsBox == nil {
		return nil
	}
	if art, err := ls.ExtensionDepsBox.Get(entry); err == nil && art != nil {
		return art
	}
	coord, err := resolver.ParseArtifactCoordinate(entry)
	if err != nil || len(strings.Split(entry, ":")) != 3 {
		return nil
	}
	keys := ls.ExtensionDepsBox.Keys()
	sort.Strings(keys)
	for _, key := range keys {
		art, err := ls.ExtensionDepsBox.Get(key)
		if err != nil || art == nil {
			continue
		}
		if c, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil &&
			c.GroupID == coord.GroupID && c.ArtifactID == coord.ArtifactID && c.Version == coord.Version {
			return art
		}
	}
	return nil
}

// findBoxArtifact returns the box artifact with the given
// group:artifact (any version), or nil. Only the exact-coordinate
// lookup above may pick a replacement; this is just for the
// "a different version won" error. Box keys are scanned in sorted
// order (D-P2-10): Keys() is map order, so the old loop could name
// a different winning version on every run.
func (ls *LibService) findBoxArtifact(groupID, artifactID string) *resolver.Artifact {
	if ls.ExtensionDepsBox == nil {
		return nil
	}
	keys := ls.ExtensionDepsBox.Keys()
	sort.Strings(keys)
	for _, key := range keys {
		art, err := ls.ExtensionDepsBox.Get(key)
		if err != nil || art == nil {
			continue
		}
		if c, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil && c.GroupID == groupID && c.ArtifactID == artifactID {
			return art
		}
	}
	return nil
}

// overrideTargetKeys lists what an override may replace: the
// group:artifact of every remote entry directly declared under
// dependencies:/shared_deps:/provided_dependencies:/compile_time:,
// and the basename of every local file directly declared under
// those lists (plus the bundled runtime/ jars). Only
// directly declared libraries are targets — a library that only
// arrives transitively is still rejected, so a typo fails loudly
// instead of silently overriding nothing.
func (ls *LibService) overrideTargetKeys(cfg *config.Config) (coords map[string]bool, basenames map[string]bool) {
	coords = make(map[string]bool)
	basenames = make(map[string]bool)
	for _, dep := range append(append(append(append([]string(nil), cfg.Dependencies...), cfg.SharedDeps...), cfg.ProvidedDependencies...), cfg.CompileTime...) {
		if isOverrideFile(dep) {
			basenames[filepath.Base(dep)] = true
			continue
		}
		if c, err := resolver.ParseArtifactCoordinate(dep); err == nil {
			coords[c.GroupID+":"+c.ArtifactID] = true
		}
	}
	// The bundled provided jars: runtime/*.jar|aar. New-layout
	// name first, old appinventor/ name as fallback — a bare
	// "appinventor" lookup used to be here, which resolved to
	// nothing on a new-layout install, so override: entries
	// naming a bundled runtime jar were never recognised as
	// valid targets there.
	runtimeDir := ""
	if dir, err := ls.fs.ResolveFilePath("runtime"); err == nil {
		runtimeDir = dir
	} else if dir, err := ls.fs.ResolveFilePath("appinventor"); err == nil {
		runtimeDir = dir
	}
	if runtimeDir != "" {
		if entries, err := os.ReadDir(runtimeDir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext == ".jar" || ext == ".aar" {
					basenames[e.Name()] = true
				}
			}
		}
	}
	return coords, basenames
}

// checkOverrideBoxHasNoNewerVersion is the D-P2-11 loud backstop
// for the silent-substitution path: for each coordinate override,
// the box must not ALSO hold a strictly newer version of the same
// conflict key (same group:artifact:packaging[:classifier]) than
// the replacement. An older loser alongside the replacement is
// harmless — DeduplicateVersions collapses to the replacement's
// closure anyway — but a newer version alongside it means the
// build's flat list is the newer version's closure, and
// substituting the replacement into it ships the wrong transitive
// deps. File overrides are skipped: a local jar has no resolvable
// closure, so there is no newer-version comparison to make, and
// the J16 local-file workflow is unaffected.
func (ls *LibService) checkOverrideBoxHasNoNewerVersion(pairs []overridePair) error {
	if ls.ExtensionDepsBox == nil {
		return nil
	}
	keys := ls.ExtensionDepsBox.Keys()
	sort.Strings(keys)
	for _, p := range pairs {
		if p.isFile {
			continue
		}
		replVer := resolver.ParseMavenVersion(p.coord.Version)
		for _, key := range keys {
			art, err := ls.ExtensionDepsBox.Get(key)
			if err != nil || art == nil {
				continue
			}
			c, err := resolver.ParseArtifactCoordinate(art.Coordinate)
			if err != nil {
				continue
			}
			if c.ConflictKey() != p.coord.ConflictKey() {
				continue
			}
			if resolver.ParseMavenVersion(c.Version).GreaterThan(replVer) {
				return fmt.Errorf("override: %q cannot win — the box also holds %s, a newer version of the same library (a stale box, or another dependency requires it) — re-run `aixfy sync` so the override's own closure is resolved; if the error persists, another dependency needs the newer version", p.entry, art.Coordinate)
			}
		}
	}
	return nil
}

// ValidateOverrides is the loud gate for `override:`: every entry
// must resolve to a downloadable replacement, and the declared
// library it names must exist. Called by the build (after sync) and
// by `aixfy sync` (after the project sync), so a bad override fails
// before anything compiles. A project with no `override:` entries
// returns nil without touching the box.
func (ls *LibService) ValidateOverrides(cfg *config.Config) error {
	if cfg == nil || len(cfg.Override) == 0 {
		return nil
	}
	pairs, err := ls.resolveOverrideReplacements(cfg)
	if err != nil {
		return err
	}
	// D-P2-11 backstop: a box that holds a NEWER version of an
	// overridden library next to the replacement means the flat
	// list the build substitutes into is still the newer
	// version's closure — substituting the replacement into it
	// would ship the wrong transitive deps silently. A fresh sync
	// cannot produce that state (dropOverriddenSyncRoots resolves
	// the replacement's own closure), so it only arises from a
	// stale pre-fix box, a resolver switch, or a hand edit — or
	// from another dependency requiring the newer version, in
	// which case no sync can satisfy the override. Fail loudly
	// either way instead of substituting silently.
	if err := ls.checkOverrideBoxHasNoNewerVersion(pairs); err != nil {
		return err
	}
	coordTargets, fileTargets := ls.overrideTargetKeys(cfg)
	seen := make(map[string]bool)
	for _, p := range pairs {
		var key string
		if p.isFile {
			// A file replacement names its target by basename
			// (a bundled jar, or a directly declared file)
			// or — when the jar declares a Maven identity — by
			// that identity (a coordinate-provided library).
			if fileTargets[p.basename] {
				key = "file:" + p.basename
			} else {
				matched := false
				for _, id := range p.pomIDs {
					if coordTargets[id.group+":"+id.artifact] {
						key = "coord:" + id.group + ":" + id.artifact
						matched = true
						break
					}
				}
				if !matched {
					return fmt.Errorf("override: %q names no provided library — no bundled jar and no dependencies:/shared_deps:/provided_dependencies:/compile_time: file is called %q (declare the library under dependencies: or provided_dependencies: first, or check the file name)", p.entry, p.basename)
				}
			}
		} else {
			key = "coord:" + p.coord.GroupID + ":" + p.coord.ArtifactID
			if !coordTargets[p.coord.GroupID+":"+p.coord.ArtifactID] {
				return fmt.Errorf("override: %q names no provided library — no dependencies:/shared_deps:/provided_dependencies:/compile_time: entry is %s:%s (declare the library under dependencies: or provided_dependencies: first, or check the group and artifact)", p.entry, p.coord.GroupID, p.coord.ArtifactID)
			}
		}
		if seen[key] {
			return fmt.Errorf("override: %q and another entry replace the same declared library (%s) — list each library once", p.entry, key)
		}
		seen[key] = true
	}
	return nil
}

// applyOverrides substitutes resolved overrides into an artifact
// list, preserving each replaced artifact's scope (a provided
// library stays provided, a compile dependency stays compile). It
// is lenient by design: an entry whose replacement cannot be
// resolved yet (no sync yet, box missing) is skipped, and the
// strict ValidateOverrides gate — not this helper — is what fails
// the build loudly in that case.
func (ls *LibService) applyOverrides(cfg *config.Config, arts []resolver.Artifact) []resolver.Artifact {
	if cfg == nil || len(cfg.Override) == 0 || len(arts) == 0 {
		return arts
	}
	pairs, err := ls.resolveOverrideReplacements(cfg)
	if err != nil {
		return arts
	}
	// A local .aar replacement must be extracted before anything
	// reads its classes.jar (Artifact.ClassesJar points at the
	// extraction dir). Extraction is best-effort here: a failure
	// surfaces loudly later, at compile/merge time, when the
	// classes jar is missing.
	for _, p := range pairs {
		if p.isFile && strings.EqualFold(filepath.Ext(p.replacement.ArtifactFile), ".aar") {
			_, _ = ls.ExtractAars([]string{p.replacement.ArtifactFile})
		}
	}
	return substituteOverrides(arts, pairs)
}

// substituteOverrides is the pure substitution: every artifact
// whose group:artifact (coordinate entries) or file basename (file
// entries) matches an override pair is replaced by that pair's
// replacement, keeping the original scope. It takes no service
// state, so unit tests can exercise it directly.
func substituteOverrides(arts []resolver.Artifact, pairs []overridePair) []resolver.Artifact {
	if len(pairs) == 0 {
		return arts
	}
	out := make([]resolver.Artifact, len(arts))
	copy(out, arts)
	for i, art := range out {
		for _, p := range pairs {
			if p.matches(art) {
				repl := p.replacement
				repl.Scope = art.Scope
				out[i] = repl
				break
			}
		}
	}
	return out
}

// matches reports whether art is the provided library this override
// pair replaces: same group:artifact for a coordinate entry, same
// file basename for a file entry — or, when the replacement jar
// declares a Maven identity, the same group:artifact as that
// identity, so a local gson-2.15.0.jar replaces the provided
// com.google.code.gson:gson whatever version was declared (J16).
func (p overridePair) matches(art resolver.Artifact) bool {
	if p.isFile {
		base := filepath.Base(art.ArtifactFile)
		if base == "" || base == "." {
			base = filepath.Base(art.Coordinate)
		}
		if base == p.basename || filepath.Base(art.Coordinate) == p.basename {
			return true
		}
		if len(p.pomIDs) > 0 {
			if c, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil {
				for _, id := range p.pomIDs {
					if c.GroupID == id.group && c.ArtifactID == id.artifact {
						return true
					}
				}
			}
		}
		return false
	}
	c, err := resolver.ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return false
	}
	return c.GroupID == p.coord.GroupID && c.ArtifactID == p.coord.ArtifactID
}
