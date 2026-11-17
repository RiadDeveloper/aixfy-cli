package services

import (
	"os"
	"path/filepath"
	"strings"
)

// DefaultAixfyHomeDir returns the per-user Aixfy data directory — the
// default AIXFY_HOME when no portable lib/ sits next to the executable
// and AIXFY_HOME is unset. It is always user-writable, unlike the
// executable's directory, so a system-wide install (C:\Program Files,
// /usr/local/bin, /opt) still works:
//
//	Windows: %APPDATA%\Aixfy
//	macOS:   ~/Library/Application Support/Aixfy
//	Linux:   ~/.config/aixfy (or $XDG_CONFIG_HOME/aixfy)
//
// Returns "" when no home/config directory can be determined; callers
// must fall back to something else in that case.
func DefaultAixfyHomeDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "Aixfy")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "aixfy")
	}
	return ""
}

// ExpandHome expands a leading "~" (or "~/" / "~\") in a user-supplied
// path to the user's home directory. Anything else is returned as-is.
func ExpandHome(path string) string {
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

// HasExtFold reports whether s ends with ext, ignoring case — so a
// file named Foo.JAVA or lib.AAR is recognised on case-insensitive
// filesystems (Windows, default macOS) instead of being silently
// skipped. ext must include the leading dot, e.g. ".jar".
func HasExtFold(s, ext string) bool {
	return strings.HasSuffix(strings.ToLower(s), strings.ToLower(ext))
}
