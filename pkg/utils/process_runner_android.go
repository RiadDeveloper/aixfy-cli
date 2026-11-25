//go:build android

package utils

import (
	"path/filepath"
	"strings"
)

// androidTranslateArgs adapts a spawn for the JVM bridge
// (aixfy-jvm-runner) on Android. The runner speaks the `java`
// launcher's argv shape, except for javac: the CLI invokes javac
// as `<javacExe> @<argsfile>`, and a bare `@file` first argument
// is not a `java` shape, so the runner needs to be told it is a
// javac invocation. The marker is explicit — `--javac` — never a
// heuristic in the runner: every `java` invocation the CLI makes
// starts with a dash flag (`-cp`, `-jar`, `-D…`, `-version`),
// never with `@file`, so the two shapes cannot be confused.
// Non-runner executables (aidl, strip, cmake — all disabled or
// native on Android anyway) pass through untouched.
func androidTranslateArgs(exe string, args []string) []string {
	base := filepath.Base(exe)
	if base != "aixfy-jvm-runner" && base != "aixfy-javac-runner" {
		return args
	}
	if len(args) > 0 && strings.HasPrefix(args[0], "@") {
		out := make([]string, 0, len(args)+1)
		out = append(out, "--javac")
		out = append(out, args...)
		return out
	}
	return args
}
