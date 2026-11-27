package commands

import (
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
	store := resolver.DefaultLocalRepository().RepositoryPath
	if store == "" {
		dc.lgr.Err("cannot locate the dependency store")
		return 1
	}
	if _, err := os.Stat(store); err != nil {
		dc.lgr.Info("Dependency store is empty — nothing to clean.")
		return 0
	}
	keep := dc.depStoreKeepFiles()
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
func (dc *DepsCommand) depStoreKeepFiles() map[string]bool {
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
		}
	}
	add(dc.lib.ExtensionDepsBox)
	add(dc.lib.Ai2ProvidedDepsBox)
	add(dc.lib.BuildLibsBox)
	return keep
}

// cleanDepStore evicts unreferenced files from a Maven-layout store
// at storePath, keeping the files in keepFiles, the newest version
// directory of each group:artifact, maven-metadata files, and any
// file outside a version directory. With dryRun set it only counts.
// It returns the files removed, the bytes freed, and the files kept.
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
		dir := filepath.Dir(f)
		// A file outside a version directory is metadata or an
		// unknown layout entry: keep it.
		if !versionDirs[dir] || isNewestDir(dir) {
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

// looksLikeVersion reports whether a directory name looks like a
// Maven version: it starts with a digit.
func looksLikeVersion(name string) bool {
	return len(name) > 0 && name[0] >= '0' && name[0] <= '9'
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
