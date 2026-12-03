package commands

import (
	"strings"
	"testing"
)

// A2-L5: the desugar and R8 argfiles were passed to the JVM as
// "@"+argsFile, unshortened, while the processor and kotlinc
// argfiles go through getShortPath — on Windows a deep project
// path then failed the desugar/R8 step with a MAX_PATH
// file-not-found error. Both sites now build the reference with
// argsFileRef, which shortens the path first. On Linux
// getShortPath is the identity, so this test pins the wiring (the
// "@" prefix plus the getShortPath call) here; the shortening
// itself is covered on Windows by getShortPath's own tests, and
// the live AdMob --r8 build exercises both steps end to end.
func TestArgsFileRef(t *testing.T) {
	for _, path := range []string{
		`C:\work\my-project\.AIXFY\build\files\r8.args`,
		`C:\work\my-project\.AIXFY\build\files\desugar.args`,
		"/home/user/project/.AIXFY/build/files/r8.args",
	} {
		got := argsFileRef(path)
		if got != "@"+getShortPath(path) {
			t.Errorf("argsFileRef(%q) = %q, want %q", path, got, "@"+getShortPath(path))
		}
		if !strings.HasPrefix(got, "@") {
			t.Errorf("argsFileRef(%q) = %q, missing @ prefix", path, got)
		}
	}
}
