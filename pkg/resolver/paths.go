package resolver

import (
	"os"
	"path/filepath"
	"strings"
)

// defaultAixfyHomeDir mirrors services.DefaultAixfyHomeDir for the
// resolver, which cannot import the services package (services imports
// resolver). See services/paths.go for the per-OS layout — including
// the one-time migration of a pre-existing capital-"Aixfy" dir to the
// lowercase "aixfy" dir, mirrored here so the dependency store path
// moves with the rest of the data dir.
func defaultAixfyHomeDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return migrateAixfyHomeDir(dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return migrateAixfyHomeDir(filepath.Join(home, ".config"))
	}
	return ""
}

// migrateAixfyHomeDir mirrors services.migrateAixfyHomeDir (same
// reason as above): return base/"aixfy", moving a pre-existing
// base/"Aixfy" there first when the new dir does not exist yet.
func migrateAixfyHomeDir(base string) string {
	newDir := filepath.Join(base, "aixfy")
	if _, err := os.Stat(newDir); err == nil {
		return newDir
	}
	oldDir := filepath.Join(base, "Aixfy")
	if fi, err := os.Stat(oldDir); err == nil && fi.IsDir() {
		_ = os.Rename(oldDir, newDir)
	}
	return newDir
}

// expandHome mirrors services.ExpandHome (same reason as above).
func expandHome(path string) string {
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return path
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	return path
}

// hasExtFold mirrors services.HasExtFold (same reason as above).
func hasExtFold(s, ext string) bool {
	return strings.HasSuffix(strings.ToLower(s), strings.ToLower(ext))
}
