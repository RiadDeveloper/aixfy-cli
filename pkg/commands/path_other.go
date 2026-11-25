//go:build !windows && !android

package commands

func getShortPath(path string) string {
	return path
}
