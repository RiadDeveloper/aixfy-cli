package commands

import "testing"

// The Gradle launcher's streamed output carries six SLF4J(W) lines
// on every sync (stale slf4j-simple 1.7 binding vs slf4j-api 2.x);
// they are noise, and the filter must drop exactly those lines
// while keeping every real message — including a genuine Gradle
// error that merely mentions SLF4J mid-line.
func TestGradleNoiseLine(t *testing.T) {
	noise := []string{
		"SLF4J(W): No SLF4J providers were found.",
		"SLF4J(W): Defaulting to no-operation (NOP) logger implementation",
		"SLF4J(W): See https://www.slf4j.org/codes.html#noProviders for further details.",
		"SLF4J(W): Class path contains SLF4J bindings targeting slf4j-api versions 1.7.x or earlier.",
		"SLF4J(W): Ignoring binding found at [jar:file:/C:/Users/Riad/.aixfy/tools/aixfy-gradle-9.9.3.jar!/org/slf4j/impl/StaticLoggerBinder.class]",
		"SLF4J(W): See https://www.slf4j.org/codes.html#ignoredBindings for an explanation.",
		"   SLF4J(I): some info line with leading spaces",
	}
	for _, line := range noise {
		if !gradleNoiseLine(line) {
			t.Errorf("gradleNoiseLine(%q) = false, want true (noise must be dropped)", line)
		}
	}
	keep := []string{
		"Aixfy Gradle Launcher: Preparing offline Gradle distribution...",
		"Resolving downloadDependencies (3 direct)...",
		"Resolved 48 artifacts (downloadDependencies)",
		"BUILD SUCCESSFUL in 1m 37s",
		"Execution failed for task ':printDependencyPaths'.",
		"What went wrong: SLF4J binding conflict broke the build",
		"SLF4J configuration error: see the log above",
		"",
		"   ",
	}
	for _, line := range keep {
		if gradleNoiseLine(line) {
			t.Errorf("gradleNoiseLine(%q) = true, want false (real output must be kept)", line)
		}
	}
}
