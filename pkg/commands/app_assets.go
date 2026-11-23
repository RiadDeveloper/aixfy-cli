package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// AppAsset is one validated `app_assets:` entry: the
// project-relative path as listed in aixfy.yml (e.g.
// "app_assets/logo.png") and the name it stages under (its base
// name — see ValidateAppAssets).
type AppAsset struct {
	Entry string
	Name  string
}

// ValidateAppAssets resolves and validates the `app_assets:`
// entries from aixfy.yml. Each entry is a path relative to the
// project directory; every failure names the file and the problem
// — a missing file, a directory, a duplicate, an absolute path,
// or a path escaping the project directory fails the build loudly
// here, never silently skipped. An empty list returns (nil, nil)
// and changes nothing.
//
// What MIT does with app-level assets (verified against
// appinventor-sources, not assumed):
//
//   - MIT has NO mechanism for an extension to add a top-level
//     app asset. The APK's assets/<name> files come only from the
//     project's own assets/ directory in the .aia (AttachCompAssets
//     copies them verbatim); no build-info key can add one.
//   - What an extension CAN do is declare names in the "assets"
//     array of component_build_infos.json: AttachCompAssets then
//     copies <extCompDir>/assets/<name> — i.e. the .aix's
//     <package>/assets/ directory — into the APK at
//     assets/<package>/<name>, the extension-private area. That is
//     the closest real destination, so `app_assets:` maps onto it:
//     each file is staged in the .aix at <package>/assets/<basename>
//     and its base name is appended to the "assets" arrays of
//     components.json and component_build_infos.json, exactly like
//     an `assets:` entry. At runtime the file is the app's asset
//     under the extension's package directory —
//     assets/<package>/<basename> — not a top-level
//     assets/<basename>.
//   - The staged name is the base name, not the listed path: MIT's
//     AttachCompAssets copies into a flat target directory (Guava
//     Files.copy creates no parent directories), so a nested name
//     would fail the app build. Two entries with the same base
//     name, or a base name already provided by `assets:`, would
//     stage to the same <package>/assets/<name> — both fail loudly here.
func ValidateAppAssets(projectDir string, entries []string, assets []string) ([]AppAsset, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	// The `assets:` names for the collision check below. Basenames,
	// not full paths: every asset stages as assets/<basename>, so a
	// nested entry like img/logo.png collides with app asset logo.png
	// — the full-path form never matched and let the collision through.
	// Keys are case-folded: on Windows/macOS (case-insensitive
	// filesystems) Logo.png and logo.png stage to the same file,
	// so a case-only difference is a collision, not two assets.
	assetNames := make(map[string]bool, len(assets))
	for _, a := range assets {
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(a, "\\", "/")))
		assetNames[strings.ToLower(filepath.Base(rel))] = true
	}
	seenEntry := make(map[string]bool, len(entries))
	seenName := make(map[string]string, len(entries))
	out := make([]AppAsset, 0, len(entries))
	for _, entry := range entries {
		if entry == "" {
			return nil, fmt.Errorf("app_assets: entry must not be empty")
		}
		if filepath.IsAbs(entry) || (len(entry) >= 2 && entry[1] == ':') {
			return nil, fmt.Errorf("app asset %q must be a path relative to the project directory, not absolute", entry)
		}
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(entry, "\\", "/")))
		if strings.HasPrefix(rel, "/") {
			return nil, fmt.Errorf("app asset %q must be a path relative to the project directory, not absolute", entry)
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("app asset %q escapes the project directory", entry)
		}
		if seenEntry[rel] {
			return nil, fmt.Errorf("app asset %q is listed more than once in app_assets", entry)
		}
		seenEntry[rel] = true
		abs := filepath.Join(projectDir, filepath.FromSlash(rel))
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("app asset %q does not exist", entry)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("app asset %q is a directory, not a file", entry)
		}
		// A symlink inside the project could point outside it —
		// Stat follows it silently, so the outside file would
		// ship as assets/<basename>. Resolve and verify it stays
		// inside the project (see resolveInsideProject).
		if _, err := resolveInsideProject(projectDir, abs); err != nil {
			if errors.Is(err, errEscapesProject) {
				return nil, fmt.Errorf("app asset %q escapes the project directory", entry)
			}
			return nil, fmt.Errorf("app asset %q cannot be resolved: %v", entry, err)
		}
		name := filepath.ToSlash(filepath.Base(rel))
		// The staged name is compared case-folded (see assetNames
		// above): Logo.png vs logo.png collide on case-insensitive
		// filesystems even though the listed paths differ.
		foldedName := strings.ToLower(name)
		if prev, ok := seenName[foldedName]; ok {
			return nil, fmt.Errorf("app assets %q and %q would both stage as assets/%s — they differ only by case, so on Windows/macOS the second copy silently overwrites the first while components.json lists both names; give them different file names", prev, entry, name)
		}
		seenName[foldedName] = entry
		if assetNames[foldedName] {
			return nil, fmt.Errorf("app asset %q would stage as assets/%s, which is already provided by assets: (possibly differing only by case) — keep it in one place", entry, name)
		}
		out = append(out, AppAsset{Entry: rel, Name: name})
	}
	return out, nil
}

// AppAssetNames renders validated entries as the names MIT reads:
// the staged base names, in listed order. These go into the
// "assets" arrays of components.json and
// component_build_infos.json, which is what makes the build server
// copy the files into the APK (see ValidateAppAssets).
func AppAssetNames(entries []AppAsset) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name)
	}
	return out
}

// stageAppAssets copies validated `app_assets:` files into the raw
// build directory at assets/<basename> (e.g. assets/logo.png), so
// the .aix carries them at <package>/assets/<basename> — the same
// directory `assets:` stages into, which is the directory MIT's
// AttachCompAssets reads. An empty list stages nothing.
func stageAppAssets(projectDir, rawDir string, entries []AppAsset) error {
	for _, e := range entries {
		src := filepath.Join(projectDir, filepath.FromSlash(e.Entry))
		dest := filepath.Join(rawDir, "assets", filepath.FromSlash(e.Name))
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return err
		}
		if err := copyFile(src, dest); err != nil {
			return err
		}
	}
	return nil
}
