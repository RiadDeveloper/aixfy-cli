package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHasExtFold(t *testing.T) {
	cases := []struct {
		path, ext string
		want      bool
	}{
		{"Foo.java", ".java", true},
		{"Foo.JAVA", ".java", true},
		{"Foo.Java", ".java", true},
		{"lib.AAR", ".aar", true},
		{"lib.aar", ".aar", true},
		{"lib.jar", ".aar", false},
		{"Foo.java", ".kt", false},
		{"x", ".java", false},
	}
	for _, c := range cases {
		if got := HasExtFold(c.path, c.ext); got != c.want {
			t.Errorf("HasExtFold(%q, %q) = %v, want %v", c.path, c.ext, got, c.want)
		}
	}
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	if got := ExpandHome("~"); got != home {
		t.Errorf("ExpandHome(~) = %q, want %q", got, home)
	}
	want := filepath.Join(home, "proj")
	if got := ExpandHome("~/proj"); got != want {
		t.Errorf("ExpandHome(~/proj) = %q, want %q", got, want)
	}
	if got := ExpandHome("/abs/path"); got != "/abs/path" {
		t.Errorf("ExpandHome(/abs/path) = %q, want unchanged", got)
	}
	if got := ExpandHome("rel/path"); got != "rel/path" {
		t.Errorf("ExpandHome(rel/path) = %q, want unchanged", got)
	}
}

func TestDefaultAixfyHomeDir(t *testing.T) {
	dir := DefaultAixfyHomeDir()
	if dir == "" {
		t.Skip("no config dir determinable here")
	}
	if !strings.HasSuffix(dir, "Aixfy") && !strings.HasSuffix(dir, "aixfy") {
		t.Errorf("DefaultAixfyHomeDir() = %q, want it to end in Aixfy/aixfy", dir)
	}
}
