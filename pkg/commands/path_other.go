//go:build !windows && !android

package commands

func getShortPath(path string) string {
	return path
}

// getLongPath is the identity off Windows: there are no 8.3 short
// names to expand, so PATH filtering compares the segments
// exactly as before.
func getLongPath(path string) string {
	return path
}

// maybeWarnLongSourcePath is a no-op off Windows: there is no
// MAX_PATH limit and no 8.3 shortening there, so a long source
// path needs no warning — getShortPath above is the identity and
// the path reaches the Java tools unchanged by design.
func maybeWarnLongSourcePath(path string) {}
