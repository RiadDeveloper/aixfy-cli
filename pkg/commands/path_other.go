//go:build !windows

package commands

func getShortPath(path string) string {
	return path
}
