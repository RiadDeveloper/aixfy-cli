package services

import (
	"os"
	"path/filepath"
	"runtime"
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
	// Pin the canonical spelling: lowercase "aixfy" on every OS. The
	// old test accepted either case, which masked the Linux mismatch
	// (code said "Aixfy", the doc comment said "aixfy").
	if !strings.HasSuffix(dir, string(filepath.Separator)+"aixfy") {
		t.Errorf("DefaultAixfyHomeDir() = %q, want it to end in %q", dir, string(filepath.Separator)+"aixfy")
	}
}

// testConfigDir returns a scratch config dir and pins it via
// XDG_CONFIG_HOME, which os.UserConfigDir honours on Linux. The
// XDG-based tests only run on Linux: on Windows/macOS UserConfigDir
// reads %APPDATA% / $HOME instead, and the suffix test above pins
// the spelling there.
func testConfigDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("XDG_CONFIG_HOME only pins UserConfigDir on Linux")
	}
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	return cfg
}

func TestDefaultAixfyHomeDirLinuxLowercase(t *testing.T) {
	cfg := testConfigDir(t)
	want := filepath.Join(cfg, "aixfy")
	if got := DefaultAixfyHomeDir(); got != want {
		t.Errorf("DefaultAixfyHomeDir() = %q, want %q", got, want)
	}
}

func TestDefaultAixfyHomeDirMigratesOldCapitalDir(t *testing.T) {
	cfg := testConfigDir(t)
	oldDir := filepath.Join(cfg, "Aixfy")
	marker := filepath.Join(oldDir, "repository", "marker.txt")
	if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("kept"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultAixfyHomeDir(); got != filepath.Join(cfg, "aixfy") {
		t.Fatalf("DefaultAixfyHomeDir() = %q, want %q", got, filepath.Join(cfg, "aixfy"))
	}
	// The old dir (and its contents, e.g. the Maven repository) moved.
	if _, err := os.Stat(filepath.Join(cfg, "aixfy", "repository", "marker.txt")); err != nil {
		t.Errorf("migrated marker missing: %v", err)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Errorf("old dir %q still exists after migration (err=%v)", oldDir, err)
	}
}

func TestDefaultAixfyHomeDirKeepsExistingNewDir(t *testing.T) {
	cfg := testConfigDir(t)
	oldDir := filepath.Join(cfg, "Aixfy")
	newDir := filepath.Join(cfg, "aixfy")
	for _, d := range []string{oldDir, newDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(newDir, "new.txt"), []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "old.txt"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultAixfyHomeDir(); got != newDir {
		t.Fatalf("DefaultAixfyHomeDir() = %q, want %q", got, newDir)
	}
	// Both dirs exist: nothing is moved or clobbered.
	if _, err := os.Stat(filepath.Join(newDir, "new.txt")); err != nil {
		t.Errorf("new dir content lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(oldDir, "old.txt")); err != nil {
		t.Errorf("old dir must be left alone when the new dir exists: %v", err)
	}
}

func TestDefaultAixfyHomeDirIconLookup(t *testing.T) {
	// The regression behind this fix: `aixfy create` reads
	// filepath.Join(AIXFYHomeDir, "icon.png"), so an icon placed in
	// the documented lowercase dir must be found there.
	cfg := testConfigDir(t)
	home := DefaultAixfyHomeDir()
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	icon := filepath.Join(home, "icon.png")
	if err := os.WriteFile(icon, []byte("PNG"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(icon); err != nil {
		t.Errorf("icon.png placed in %q not found: %v", home, err)
	}
	if got := filepath.Dir(icon); got != filepath.Join(cfg, "aixfy") {
		t.Errorf("icon dir = %q, want %q", got, filepath.Join(cfg, "aixfy"))
	}
}
