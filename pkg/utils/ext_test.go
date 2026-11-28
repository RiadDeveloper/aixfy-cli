package utils

import "testing"

// D-IMP-3: hasExtFold is the single shared helper now (delegates to
// paths.HasExtFold). Pins the case-insensitive matching every call
// site relies on, for the extensions actually passed (".jar",
// ".aar", ".kt", ".java").
func TestHasExtFold(t *testing.T) {
	cases := []struct {
		path, ext string
		want      bool
	}{
		{"lib.jar", ".jar", true},
		{"lib.JAR", ".jar", true},
		{"Lib.Jar", ".jar", true},
		{"foo.aar", ".aar", true},
		{"foo.AAR", ".aar", true},
		{"Foo.KT", ".kt", true},
		{"a.java", ".java", true},
		{"a.JAVA", ".java", true},
		{"x.jar.bak", ".jar", false},
		{"noext", ".jar", false},
		{"dir.jar/file", ".jar", false},
		{"lib.jar", ".aar", false},
		{"", ".jar", false},
	}
	for _, c := range cases {
		if got := hasExtFold(c.path, c.ext); got != c.want {
			t.Errorf("hasExtFold(%q, %q) = %v, want %v", c.path, c.ext, got, c.want)
		}
	}
}
