package commands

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
