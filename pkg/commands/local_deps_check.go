package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Local deps/ files vs aixfy.yml (C4, audit 2026-11-23).
//
// A file under deps/ enters the build ONLY when aixfy.yml names it
// (under dependencies:, shared_deps:, provided_dependencies:,
// compile_time: or override:) — auto-including every file in deps/
// is NOT safe: a stale jar left after being removed from the yml
// would silently re-enter the build, two versions of one library
// could not be disambiguated, and a filename cannot say which scope
// (ship / provided / shared / override) the file belongs to. So the
// yml stays the source of truth, and the gap this closes is the
// silent one: an unlisted file used to be ignored with no word at
// all, and a listed-but-missing file surfaced only later as a
// javac/zip error.
//
// checkLocalDeps is called at sync and at build start (both go
// through the same helper): it warns LOUDLY about every deps/*.jar
// / deps/*.aar file named in none of the five lists, and FAILS on
// the first listed-but-missing local file, naming the entry and the
// list it came from — the same up-front validation xmls:/assets:/
// app_assets:/native.jni_libs already get.

func listedLocalDepEntries(cfg *config.Config) map[string]string {
	// normalised deps/-relative path -> "list name: entry as written"
	out := make(map[string]string)
	lists := []struct {
		name    string
		entries []string
	}{
		{"dependencies:", cfg.Dependencies},
		{"shared_deps:", cfg.SharedDeps},
		{"provided_dependencies:", cfg.ProvidedDependencies},
		{"compile_time:", cfg.CompileTime},
		{"override:", cfg.Override},
	}
	for _, l := range lists {
		for _, e := range l.entries {
			if services.HasExtFold(e, ".jar") || services.HasExtFold(e, ".aar") {
				norm := filepath.ToSlash(filepath.Clean(e))
				if _, ok := out[norm]; !ok {
					out[norm] = l.name + " " + e
				}
			}
		}
	}
	return out
}

func unlistedLocalDepFiles(fs *services.FileService, listed map[string]bool) []string {
	localDir := fs.LocalDepsDir()
	var unlisted []string
	_ = filepath.WalkDir(localDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !services.HasExtFold(path, ".jar") && !services.HasExtFold(path, ".aar") {
			return nil
		}
		rel, err := filepath.Rel(localDir, path)
		if err != nil {
			return nil
		}
		if !listed[filepath.ToSlash(rel)] {
			unlisted = append(unlisted, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(unlisted)
	return unlisted
}

func checkLocalDeps(fs *services.FileService, cfg *config.Config, warn func(string)) error {
	if cfg == nil {
		return nil
	}
	listed := listedLocalDepEntries(cfg)

	// Listed-but-missing fails up front, with the entry and the
	// list named — like xmls:/assets: before it.
	var missing []string
	for norm, where := range listed {
		if _, err := os.Stat(filepath.Join(fs.LocalDepsDir(), filepath.FromSlash(norm))); err != nil {
			missing = append(missing, fmt.Sprintf("%s (listed under %s but %s does not exist)", norm, where, filepath.Join("deps", norm)))
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("local dependency file(s) listed in aixfy.yml but missing from deps/: %s — add the file(s) to deps/ or remove the listing(s)", strings.Join(missing, "; "))
	}

	// Unlisted files are ignored by the build — say so loudly,
	// once, naming every file.
	listedSet := make(map[string]bool, len(listed))
	for norm := range listed {
		listedSet[norm] = true
	}
	if unlisted := unlistedLocalDepFiles(fs, listedSet); len(unlisted) > 0 {
		if warn != nil {
			warn(fmt.Sprintf("deps/ file(s) ignored — not listed in aixfy.yml, so the build will not use them: %s — add each under dependencies: (or shared_deps:/provided_dependencies:/compile_time:/override:) or delete it", strings.Join(unlisted, ", ")))
		}
	}
	return nil
}
