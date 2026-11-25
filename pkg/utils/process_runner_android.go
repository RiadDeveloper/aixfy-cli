//go:build android

package utils

import (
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
//
// The translation keys on the ARG SHAPE, not the executable's
// basename: the runner reaches the CLI under whatever name the
// app ships it as (nativeLibraryDir requires lib*.so names, e.g.
// libaixfy_jvm_runner.so, and AIXFY_JVM_RUNNER points at that
// file verbatim), so a basename gate silently skips the
// translation exactly when the app runs the runner under its
// real name — and the untranslated `@argsfile` then reaches the
// runner as a main-class name and fails cryptically. A leading
// `@file` first argument can only be a javac invocation on
// Android: the other executables the CLI spawns there (strip,
// git, …) never take an @file first argument.
func androidTranslateArgs(exe string, args []string) []string {
	_ = exe // the exe name is deliberately ignored: see above.
	if len(args) > 0 && strings.HasPrefix(args[0], "@") {
		out := make([]string, 0, len(args)+1)
		out = append(out, "--javac")
		out = append(out, args...)
		return out
	}
	return args
}
