//go:build android

package commands

// getShortPath is the identity function on Android, exactly like
// the other non-Windows platforms (path_other.go): only Windows
// needs the 8.3 short-path form for @argfile paths.
func getShortPath(path string) string {
	return path
}

// getLongPath is the identity on Android, as on the other
// non-Windows platforms (path_other.go): no 8.3 short names.
func getLongPath(path string) string {
	return path
}

// maybeWarnLongSourcePath is a no-op on Android, as on the other
// non-Windows platforms (path_other.go): no MAX_PATH limit, no
// 8.3 shortening, so a long source path needs no warning.
func maybeWarnLongSourcePath(path string) {}
