package resolver

import (
	"os"
	"path/filepath"
	"strings"
)

// defaultAixfyHomeDir mirrors services.DefaultAixfyHomeDir for the
// resolver, which cannot import the services package (services imports
// resolver). See services/paths.go for the per-OS layout.
func defaultAixfyHomeDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "Aixfy")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "aixfy")
	}
	return ""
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
