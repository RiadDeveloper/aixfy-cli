//go:build android

package commands

// getShortPath is the identity function on Android, exactly like
// the other non-Windows platforms (path_other.go): only Windows
// needs the 8.3 short-path form for @argfile paths.
func getShortPath(path string) string {
	return path
}
