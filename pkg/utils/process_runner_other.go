//go:build !android

package utils

// androidTranslateArgs is a no-op off Android: only the Android
// build rewrites spawns for the JVM bridge (see
// process_runner_android.go).
func androidTranslateArgs(exe string, args []string) []string {
	return args
}
