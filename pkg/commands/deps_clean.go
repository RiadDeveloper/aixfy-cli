package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/resolver"
)

// Dependency-store cleanup (2026-11-27): the box index was pruned
// (Retain after every sync, pruneSupersededDevVersions for the shared
// dev boxes), but nothing ever deleted the artifact FILES from the
// shared Maven-layout store under the install root — every losing
// version a resolution downloaded, and every version a bump
// superseded, stayed on disk forever (the sandbox store held 27
// kotlin-stdlib versions, 5 gson versions, 592 MB total).
// `aixfy deps clean` evicts them. It keeps:
//
//   - every file a box still references (this project's
//     ExtensionDepsBox, plus the two shared dev boxes),
//   - the newest version directory of each group:artifact (a safety
//     net for other projects on this machine, whose boxes this run
//     cannot see),
//   - every .pom file and its checksum sidecars, anywhere in the
//     store: POMs are the resolution graph — the resolver needs a
//     version's POM (plus its parent POM, also a .pom) to walk its
//     transitive dependencies, even when the jar itself is cached.
//     Deleting a kept jar's POM used to break re-resolution of
//     exactly that version (NEW-7, 2026-11-27: `deps clean` pruned
//     kotlin-stdlib 1.9.25 and error_prone_annotations 2.36.0,
//     still pinned by other projects' boxes, and their builds
//     could no longer sync). POMs are a few KB each; the jars are
//     the bulk, so keeping them costs nothing.
//   - the checksum sidecars (.sha1/.md5/.sha256/.sha512) of every kept
//     file: a kept artifact without its checksum forces a
//     re-download or fails verification,
//   - maven-metadata.xml files (tiny, and version listing needs
//     them), and any directory whose name does not look like a
//     version (a version starts with a digit — anything else under
//     an artifact directory is not a version directory and is never
//     treated as one).
//
// Everything else under the store goes, then empty directories are
// removed bottom-up. A removed file is not lost: the next sync
// re-downloads it — but a project pinned to a removed version does
// need the network for that, so the command says so loudly.
// Honest limit: the keep set only sees this project's boxes, so a
// jar pinned by ANOTHER project's box (and not the newest version)
// can still be pruned; its POM survives (rule above), so the next
// sync re-resolves from cache and fetches only the jar.
// Concurrency (B4-L6): the prune itself is serialized against
// builds through the machine-global store-clean lock plus the live
// build-marker scan in RunDepsClean — a build in another project
// that took the build lock makes the clean refuse loudly instead
// of deleting a jar mid-copy. That cover only reaches builds
// sharing this install's AIXFY home dir; a build under a different
// home (a second install) is invisible to it, and the failure then
// is still loud (the build fails on the vanished file and re-runs).
// --dry-run reports the same numbers without deleting anything.
// The store is a cache: only downloaded artifacts live there (the
// tool's own jars are under runtime/, compilers/, tools/), so the
// sweep never touches the tool itself. Gradle's own cache
// (~/.aixfy-gradle) is separate and is NOT touched by this command.
func (dc *DepsCommand) RunDepsClean(dryRun bool) int {
	if dc.lib.ExtensionDepsBox == nil {
		dc.lgr.Err("`aixfy deps clean` prunes the shared dependency store around this project's cache — run it inside an extension project, not outside one")
		return 1
	}
	// B2-L1: take the build lock, like build/clean/test do. The
	// clean deletes store jars a concurrent build may be copying
	// into AndroidRuntime.jar — the box index's own merge lock
	// does not cover the files. A dry run deletes nothing and an
	// empty store has nothing to delete, so neither takes any
	// lock at all (B5-L3, extended to an existing-but-empty store
	// by B6-L2 below): the lock is taken only below, on the
	// real-clean path, after the dry-run / empty-store early
	// returns. Taking it up here made a read-only dry run refuse
	// while a build ran in the same project.
	store := resolver.DefaultLocalRepository().RepositoryPath
	if store == "" {
		dc.lgr.Err("cannot locate the dependency store")
		return 1
	}
	if _, err := os.Stat(store); err != nil {
		dc.lgr.Info("Dependency store is empty — nothing to clean.")
		return 0
	}
	if !dryRun {
		// B6-L2: the early return above only fires when the store
		// directory does not exist at all. A store that exists
		// but holds nothing — the normal state after any sync has
		// created it, and after every previous clean has emptied
		// it — is the same no-op, so it must not take the build
		// lock either: a real clean there refused while a build
		// ran in the same project, removing 0 files.
		if storeIsEmpty(store) {
			dc.lgr.Info("Dependency store is empty — nothing to clean.")
			return 0
		}
		unlock, err := acquireBuildLock(dc.fs)
		if err != nil {
			dc.lgr.Err(err.Error())
			return 1
		}
		defer unlock()
	}
	// B4-L6: the build lock above serializes only against a build
	// in THIS project, but the store is machine-shared — a build
	// in another project can be mid-copy of a jar this clean
	// deletes. Take the machine-global store-clean lock, then scan
	// for live build markers (a build registers its marker before
	// probing for this lock, and this scan runs after the lock is
	// held, so either side sees the other — see global_lock.go)
	// and refuse loudly while any build runs. A dry run deletes
	// nothing, so it needs neither: it stays non-blocking.
	if !dryRun {
		releaseStoreLock, err := acquireStoreCleanLock(dc.fs.AIXFYHomeDir)
		if err != nil {
			dc.lgr.Err(err.Error())
			return 1
		}
		defer releaseStoreLock()
		if err := checkNoLiveBuildMarkers(dc.fs.AIXFYHomeDir, "pruning the dependency store"); err != nil {
			dc.lgr.Err(err.Error())
			return 1
		}
	}
	keep := dc.depStoreKeepFiles(store)
	removed, freed, kept, err := cleanDepStore(store, keep, dryRun)
	if err != nil {
		dc.lgr.Err(fmt.Sprintf("Failed to clean the dependency store: %v", err))
		return 1
	}
	verb := "Removed"
	if dryRun {
		verb = "Would remove"
	}
	dc.lgr.Info(fmt.Sprintf("%s %d %s (%s) from the dependency store; %d %s kept.", verb, removed, pluralize(removed, "file", "files"), formatBytes(freed), kept, pluralize(kept, "file", "files")))
	if removed > 0 {
		dc.lgr.Warn("Removed files re-download on the next sync — a project pinned to a removed version needs the network for that sync.")
	}
	return 0
}

// depStoreKeepFiles collects every store file a box still references:
// the artifact file and the sources jar of each entry in this
// project's box and in the two shared dev boxes. Paths are cleaned
// so they compare equal with walked store paths.
//
// A box entry is kept three ways, because the stored path alone
// cannot be trusted (M-1): a box written before the 2026-11-23
// layout redesign records artifacts under the stale old-layout
// path (lib/dependencies/...), which matches no real file —
// keeping only literal paths deleted a jar the build still needed
// (annotations 13.0, pinned by kotlin-stdlib's POM), while the
// build kept working only because every other reader heals the
// path in memory. So each entry contributes:
//
//   - its literal ArtifactFile / SourcesJar (covers snapshots,
//     whose real file is timestamped, and any file whose name does
//     not follow the coordinate),
//   - the same paths after AdjustArtifactPaths rebases them onto
//     the current layout (covers the stale lib/ prefix),
//   - the path derived from the coordinate itself
//     (<store>/<group>/<artifact>/<version>/<artifact>-<version>.<ext>)
//     — the exact path the resolver writes — which does not depend
//     on the stored path at all, so no stale-path shape can hide a
//     referenced jar. The sources jar is derived the same way
//     DownloadSourcesJar derives it.
func (dc *DepsCommand) depStoreKeepFiles(store string) map[string]bool {
	keep := make(map[string]bool)
	add := func(box *resolver.CacheBox) {
		if box == nil {
			return
		}
		for _, k := range box.Keys() {
			art, err := box.Get(k)
			if err != nil || art == nil {
				continue
			}
			if art.ArtifactFile != "" {
				keep[filepath.Clean(art.ArtifactFile)] = true
			}
			if art.SourcesJar != "" {
				keep[filepath.Clean(art.SourcesJar)] = true
			}
			// Healed paths: the same entry rebased onto the
			// current layout. CacheBox.Get returns a copy, so
			// healing here never writes back into the box.
			healed := *art
			dc.lib.AdjustArtifactPaths(&healed)
			if healed.ArtifactFile != "" {
				keep[filepath.Clean(healed.ArtifactFile)] = true
			}
			if healed.SourcesJar != "" {
				keep[filepath.Clean(healed.SourcesJar)] = true
			}
			// Coordinate-derived paths: independent of whatever
			// path the box recorded.
			if coord, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil {
				eff := coord
				if art.Packaging != "" {
					eff.Packaging = art.Packaging
				}
				keep[filepath.Clean(filepath.Join(store, eff.ArtifactFilePath("")))] = true
				sourcesPath := strings.TrimSuffix(coord.ArtifactFilePath("jar"), ".jar") + "-sources.jar"
				keep[filepath.Clean(filepath.Join(store, sourcesPath))] = true
			}
		}
	}
	add(dc.lib.ExtensionDepsBox)
	add(dc.lib.Ai2ProvidedDepsBox)
	add(dc.lib.BuildLibsBox)
	return keep
}

// cleanDepStore evicts unreferenced files from a Maven-layout store
// at storePath, keeping the files in keepFiles, the newest version
// directory of each group:artifact, every .pom file and its checksum
// sidecars, the checksum sidecars of every kept file,
// maven-metadata files, and any file outside a version directory.
// With dryRun set it only counts. It returns the files removed, the
// bytes freed, and the files kept.
func cleanDepStore(storePath string, keepFiles map[string]bool, dryRun bool) (removed int, freed int64, kept int, err error) {
	var files []string
	if err := filepath.WalkDir(storePath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		return 0, 0, 0, err
	}

	// Version directories: a directory that directly holds files and
	// whose name starts with a digit is a version directory
	// (group/artifact dirs hold only dirs, and maven-metadata.xml
	// lives directly under the artifact dir). Anything else is kept
	// whole — never delete what does not look like a version.
	versionDirs := make(map[string]bool) // dir -> is a version dir
	artifactVersions := make(map[string]map[string]bool)
	for _, f := range files {
		dir := filepath.Dir(f)
		if filepath.Base(f) == "maven-metadata.xml" || strings.HasPrefix(filepath.Base(f), "maven-metadata-") {
			continue
		}
		if !looksLikeVersion(filepath.Base(dir)) {
			continue
		}
		versionDirs[dir] = true
		artifactDir := filepath.Dir(dir)
		if artifactVersions[artifactDir] == nil {
			artifactVersions[artifactDir] = make(map[string]bool)
		}
		artifactVersions[artifactDir][filepath.Base(dir)] = true
	}
	// Newest version per artifact (Maven ordering).
	newest := make(map[string]string)
	for artifactDir, versions := range artifactVersions {
		var best string
		var bestVer resolver.MavenVersion
		for v := range versions {
			pv := resolver.ParseMavenVersion(v)
			if best == "" || pv.GreaterThan(bestVer) {
				best, bestVer = v, pv
			}
		}
		if best != "" {
			newest[artifactDir] = best
		}
	}

	isNewestDir := func(dir string) bool {
		if !versionDirs[dir] {
			return false
		}
		return newest[filepath.Dir(dir)] == filepath.Base(dir)
	}

	for _, f := range files {
		base := filepath.Base(f)
		if keepFiles[filepath.Clean(f)] || strings.HasPrefix(base, "maven-metadata") {
			kept++
			continue
		}
		// NEW-7: POMs are the resolution graph and are never
		// deleted — a version's POM (and its parent POM, also a
		// .pom) is what the resolver walks to find transitive
		// dependencies, even when the jar is already cached.
		// Checksum sidecars of POMs go with them.
		if isPomFile(base) {
			kept++
			continue
		}
		// A checksum sidecar of a kept file is kept with it.
		if isChecksumSidecar(base) {
			if keepFiles[filepath.Clean(strings.TrimSuffix(f, checksumSuffix(base)))] {
				kept++
				continue
			}
		}
		dir := filepath.Dir(f)
		// A file outside a version directory is metadata or an
		// unknown layout entry: keep it. A missing-sources
		// marker (*.aixfy-missing) is the exception: it is a
		// derived record, not content, so cleaning the store
		// must re-probe it even for the newest version —
		// otherwise `deps clean` leaves the record behind and
		// the next sync keeps trusting it.
		if (!versionDirs[dir] || isNewestDir(dir)) && !strings.HasSuffix(base, ".aixfy-missing") {
			kept++
			continue
		}
		info, statErr := os.Stat(f)
		if statErr != nil {
			continue
		}
		if !dryRun {
			if rmErr := os.Remove(f); rmErr != nil {
				return removed, freed, kept, rmErr
			}
		}
		removed++
		freed += info.Size()
	}

	if !dryRun && removed > 0 {
		removeEmptyDirs(storePath)
	}
	return removed, freed, kept, nil
}

// errStoreNonEmpty stops the storeIsEmpty walk at the first file.
var errStoreNonEmpty = errors.New("store holds a file")

// storeIsEmpty reports whether the dependency store holds no files
// at all. Empty directories alone do not count as content:
// cleanDepStore would remove nothing from them either, so a clean
// there is a no-op (B6-L2).
func storeIsEmpty(store string) bool {
	empty := true
	_ = filepath.WalkDir(store, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			empty = false
			return errStoreNonEmpty
		}
		return nil
	})
	return empty
}

// looksLikeVersion reports whether a directory name looks like a
// Maven version: it starts with a digit.
func looksLikeVersion(name string) bool {
	return len(name) > 0 && name[0] >= '0' && name[0] <= '9'
}

// isPomFile reports whether a store file is a Maven POM or a
// checksum sidecar of one. POMs are never deleted by clean: they
// are the resolution graph (a version's own POM plus its parent
// POMs), and they are tiny next to the jars.
func isPomFile(base string) bool {
	if strings.HasSuffix(base, ".pom") {
		return true
	}
	for _, suffix := range []string{".pom.sha1", ".pom.md5", ".pom.sha256", ".pom.sha512"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}

// checksumSuffix returns the checksum suffix of a sidecar file name
// (".sha1", ".md5", ".sha256" or ".sha512"), or "" when it is not a
// sidecar. The set must match what the resolver writes and verifies
// (pkg/resolver/repository.go caches .sha1/.sha256/.sha512 and
// verifyCached tries them): a missing suffix here deletes the
// sidecar of a kept file (B2-L2 — .sha512 was the missing one).
func checksumSuffix(base string) string {
	for _, suffix := range []string{".sha1", ".md5", ".sha256", ".sha512"} {
		if strings.HasSuffix(base, suffix) {
			return suffix
		}
	}
	return ""
}

// isChecksumSidecar reports whether a store file is a checksum
// sidecar (.sha1/.md5/.sha256/.sha512) of some artifact file.
func isChecksumSidecar(base string) bool {
	return checksumSuffix(base) != ""
}

// removeEmptyDirs deletes empty directories under root, deepest
// first, never root itself. Errors are ignored: a directory that
// cannot be removed (not empty, no permission) simply stays.
func removeEmptyDirs(root string) {
	var dirs []string
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != root {
			dirs = append(dirs, path)
		}
		return nil
	})
	sort.Slice(dirs, func(i, j int) bool {
		return strings.Count(dirs[i], string(os.PathSeparator)) > strings.Count(dirs[j], string(os.PathSeparator))
	})
	for _, d := range dirs {
		_ = os.Remove(d) // only succeeds when empty
	}
}
