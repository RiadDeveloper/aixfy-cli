package services

import (
	"aixfy/pkg/paths"
)

// The home-directory / path helpers live in pkg/paths now — a single
// shared copy pkg/resolver uses too (it cannot import this package).
// These wrappers keep the existing services API in place for the
// callers that already use it; see pkg/paths for the behaviour.

// DefaultAixfyHomeDir returns the per-user Aixfy data directory.
// See paths.DefaultAixfyHomeDir for the per-OS layout and the
// one-time migration of a pre-existing capital-"Aixfy" dir.
func DefaultAixfyHomeDir() string {
	return paths.DefaultAixfyHomeDir()
}

// ExpandHome expands a leading "~" (or "~/" / "~\") in a
// user-supplied path to the user's home directory.
// See paths.ExpandHome.
func ExpandHome(path string) string {
	return paths.ExpandHome(path)
}

// HasExtFold reports whether s ends with ext, ignoring case.
// See paths.HasExtFold.
func HasExtFold(s, ext string) bool {
	return paths.HasExtFold(s, ext)
}
