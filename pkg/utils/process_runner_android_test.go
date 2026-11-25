//go:build android

package utils

import "testing"

// The runner is shipped under a lib*.so name in the app's
// nativeLibraryDir and AIXFY_JVM_RUNNER points at that file
// verbatim, so the --javac translation must not depend on the
// executable's basename: a javac @argsfile call through
// libaixfy_jvm_runner.so must still be translated.
func TestAndroidTranslateArgsRenamedRunner(t *testing.T) {
	args := []string{"@some/javac.args"}
	got := androidTranslateArgs("libaixfy_jvm_runner.so", args)
	if len(got) != 2 || got[0] != "--javac" || got[1] != "@some/javac.args" {
		t.Fatalf("androidTranslateArgs(libaixfy_jvm_runner.so, %v) = %v, want [--javac @some/javac.args]", args, got)
	}
	// A java-shaped call is untouched whatever the exe is called.
	javaArgs := []string{"-cp", "foo.jar", "com.example.Main"}
	got = androidTranslateArgs("libaixfy_jvm_runner.so", javaArgs)
	if len(got) != len(javaArgs) || got[0] != "-cp" {
		t.Fatalf("androidTranslateArgs java call = %v, want unchanged", got)
	}
}
