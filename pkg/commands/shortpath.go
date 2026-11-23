package commands

import "strings"

// shortPaths shortens each path for the OS path limit before it is handed
// to a Java tool. On Windows it maps to 8.3 short names (via
// getShortPath); elsewhere it returns the input unchanged. A path that
// does not exist yet (an output file) is returned unchanged —
// shortening is best-effort, and the tools still get a valid path.
func shortPaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = getShortPath(p)
	}
	return out
}

// shortPathWarnThreshold is the length above which a path
// GetShortPathName could not shorten is worth warning about:
// Windows MAX_PATH is 260, and javac/kotlinc append file names to
// the paths they are handed, so a 200+ character path that stays
// long is likely to fail inside the Java tool with a
// path-too-long error instead.
const shortPathWarnThreshold = 200

// warnShortPathNoop, when set, is called with a path that
// getShortPath could not shorten although it is long enough to
// risk MAX_PATH failures (Windows only — see path_windows.go).
// NewBuildCommand wires it to the build logger; nil disables the
// warning. getShortPath itself stays a pure path function, and on
// non-Windows it is never called at all.
var warnShortPathNoop func(path string)

// shortPathNoopNeedsWarning reports whether a path
// GetShortPathName left unchanged is long enough that the Java
// tools it is handed to may still hit MAX_PATH. The comparison is
// case-insensitive: a shortening that only changed letter case
// shortened nothing.
func shortPathNoopNeedsWarning(original, shortened string) bool {
	return len(original) > shortPathWarnThreshold && strings.EqualFold(original, shortened)
}
