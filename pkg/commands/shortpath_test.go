package commands

import "testing"

// Fix 2026-12-01: on Windows, getShortPath turned a source file's
// extension into its 8.3 form (".java" -> ".JAV") and javac rejected
// the shortened path with "invalid flag", failing every build on
// Windows. Source files are therefore never shortened (see
// shortpath.go); the decision lives in isSourceFile and is
// unit-tested here on every platform, since on Linux getShortPath
// is the identity and a shortPaths test would pass vacuously. The
// Windows-only wiring (a real .java file must come back unchanged)
// is covered by TestShortPathsLeavesSourcesUnchanged in
// path_windows_test.go.
func TestIsSourceFile(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{`C:\work\src\Foo.java`, true},
		{`C:/work/src/Foo.java`, true},
		{`src/com/example/Bar.kt`, true},
		{`src/com/example/Baz.kts`, true},
		// .aidl is a source file too (R-01, review 2026-12-02):
		// aidl only accepts the exact ".aidl" suffix, so an
		// 8.3-shortened ".AID" is rejected just like ".JAV"
		// was for javac.
		{`src/com/example/IMyService.aidl`, true},
		{`C:\work\src\IMyService.AIDL`, true},
		// Case-insensitive: an already-uppercase extension is
		// still a source file, and must still not be shortened.
		{`C:\work\src\Foo.JAVA`, true},
		{`C:\work\src\Foo.KT`, true},
		{`C:\work\src\Foo.KTS`, true},
		// Everything else still shortens.
		{`C:\work\lib\foo.jar`, false},
		{`C:\work\lib\foo.JAR`, false},
		{`C:\work\classes\Foo.class`, false},
		{`C:\work\args.txt`, false},
		{`C:\work\src`, false},
		{`C:\work\src\Foo.java.bak`, false},
		{`C:\work\src\IMyService.aidl.bak`, false},
		{`C:\work\src\Foo`, false},
	}
	for _, tc := range cases {
		if got := isSourceFile(tc.path); got != tc.want {
			t.Errorf("isSourceFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}
