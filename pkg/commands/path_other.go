//go:build !windows && !android

package commands

func getShortPath(path string) string {
	return path
}

// maybeWarnLongSourcePath is a no-op off Windows: there is no
// MAX_PATH limit and no 8.3 shortening there, so a long source
// path needs no warning — getShortPath above is the identity and
// the path reaches the Java tools unchanged by design.
func maybeWarnLongSourcePath(path string) {}
