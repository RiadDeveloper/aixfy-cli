// Package paths holds the small home-directory / path helpers shared by
// pkg/services and pkg/resolver. The resolver cannot import services
// (services imports resolver), so the implementations live here — a
// single copy both sides use — instead of being mirrored in two files
// that can drift apart (OS P2-8).
package paths

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
)

// DefaultAixfyHomeDir returns the per-user Aixfy data directory — the
// default AIXFY_HOME when no portable lib/ sits next to the executable
// and AIXFY_HOME is unset. It is always user-writable, unlike the
// executable's directory, so a system-wide install (C:\Program Files,
// /usr/local/bin, /opt) still works:
//
//	Windows: %APPDATA%\aixfy
//	macOS:   ~/Library/Application Support/aixfy
//	Linux:   ~/.config/aixfy (or $XDG_CONFIG_HOME/aixfy)
//
// The name is lowercase "aixfy" on every OS. It was briefly "Aixfy"
// (capital A) in the UserConfigDir branch while the doc comment and the
// fallback branch already said lowercase, so on case-sensitive Linux
// the tool looked in ~/.config/Aixfy while users following the docs
// put things (e.g. the default icon.png for `aixfy create`) in
// ~/.config/aixfy — and the lookup missed. On case-insensitive
// Windows/macOS the spelling is a no-op: the same directory is found
// either way.
//
// First run after the rename migrates a pre-existing "Aixfy"
// directory once: if the new lowercase dir does not exist yet and the
// old capital one does, it is renamed in place (cache and dependency
// store move with it, so nothing is re-downloaded). If both exist
// the old one is left alone — never clobber user data. A failed rename
// is ignored: the caller just uses the new dir and re-downloads what
// it needs.
//
// Returns "" when no home/config directory can be determined; callers
// must fall back to something else in that case.
func DefaultAixfyHomeDir() string {
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return migrateAixfyHomeDir(dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return migrateAixfyHomeDir(filepath.Join(home, ".config"))
	}
	return ""
}

// migrateAixfyHomeDir returns base/"aixfy", moving a pre-existing
// base/"Aixfy" there first when the new dir does not exist yet.
// Best effort: any failure leaves the new path as the answer.
// On case-insensitive filesystems the Stat of the new name already
// succeeds when the old dir exists, so the rename never fires there.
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

// ExpandHome expands a leading "~" (or "~/" / "~\") in a user-supplied
// path to the user's home directory, and a leading "~user" (or
// "~user/" / "~user\") to that user's home directory via the OS
// user database (C1-L5). An unknown user leaves the path as-is —
// the caller must not use it as a relative path: NewFileService
// refuses a non-absolute AIXFY_HOME loudly instead. Anything else
// is returned as-is.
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
		return path
	}
	if strings.HasPrefix(path, "~") {
		rest := path[1:]
		name, tail := rest, ""
		if i := strings.IndexAny(rest, `/\`); i >= 0 {
			name, tail = rest[:i], rest[i:]
		}
		if name != "" {
			if u, err := user.Lookup(name); err == nil && u.HomeDir != "" {
				if tail == "" {
					return u.HomeDir
				}
				return filepath.Join(u.HomeDir, tail)
			}
		}
	}
	return path
}

// IsToolTreeDir reports whether dir holds (part of) an aixfy tool
// tree: any of the new-layout tool dirs (platform/, runtime/,
// compilers/, optimizers/), the processor jar under tools/ (a bare
// tools/ dir alone is NOT a marker — too generic a name), or the
// old-layout lib/ wrapper. A partial tree still counts: the marker
// only says "look here", every resolution still stats the exact
// file it wants. User-data dirs (dependencies/, cache/) never mark
// a tree — without that gate, ~/.aixfy would shadow a project's own
// lib/ tree for those same names. Single copy shared by
// pkg/services (portable detection) and pkg/resolver (dependency
// store location); the resolver cannot import services, so it
// lives here.
func IsToolTreeDir(dir string) bool {
	for _, sub := range []string{"platform", "runtime", "compilers", "optimizers"} {
		if fi, err := os.Stat(filepath.Join(dir, sub)); err == nil && fi.IsDir() {
			return true
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "tools", "aixfy-processor.jar")); err == nil && !fi.IsDir() {
		return true
	}
	if fi, err := os.Stat(filepath.Join(dir, "lib")); err == nil && fi.IsDir() {
		return true
	}
	return false
}

// HasExtFold reports whether s ends with ext, ignoring case — so a
// file named Foo.JAVA or lib.AAR is recognised on case-insensitive
// filesystems (Windows, default macOS) instead of being silently
// skipped. ext must include the leading dot, e.g. ".jar".
func HasExtFold(s, ext string) bool {
	return strings.HasSuffix(strings.ToLower(s), strings.ToLower(ext))
}
