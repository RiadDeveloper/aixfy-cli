package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The lowercase spelling and the one-time migration are pinned here —
// this decides where the dependency store lives
// (resolver/repository.go), i.e. the cache a rename would otherwise
// orphan.
func TestDefaultAixfyHomeDir(t *testing.T) {
	dir := DefaultAixfyHomeDir()
	if dir == "" {
		t.Skip("no config dir determinable here")
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)+"aixfy") {
		t.Errorf("DefaultAixfyHomeDir() = %q, want it to end in %q", dir, string(filepath.Separator)+"aixfy")
	}
}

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
	if _, err := os.Stat(filepath.Join(cfg, "aixfy", "repository", "marker.txt")); err != nil {
		t.Errorf("migrated marker missing: %v", err)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Errorf("old dir %q still exists after migration (err=%v)", oldDir, err)
	}
}

// IsToolTreeDir is the single copy shared by pkg/services (portable
// detection) and pkg/resolver (dependency store location) — the gate
// a candidate root must pass before it counts as a tool tree.
func TestIsToolTreeDir(t *testing.T) {
	mk := func(t *testing.T, entries ...string) string {
		t.Helper()
		root := t.TempDir()
		for _, e := range entries {
			p := filepath.Join(root, e)
			if strings.HasSuffix(e, "/") {
				if err := os.MkdirAll(p, 0755); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
					t.Fatal(err)
				}
			}
		}
		return root
	}
	cases := []struct {
		name    string
		entries []string
		want    bool
	}{
		{"platform dir marks a tree", []string{"platform/"}, true},
		{"runtime dir marks a tree", []string{"runtime/"}, true},
		{"compilers dir marks a tree", []string{"compilers/"}, true},
		{"optimizers dir marks a tree", []string{"optimizers/"}, true},
		{"processor jar under tools marks a tree", []string{"tools/aixfy-processor.jar"}, true},
		{"old lib wrapper marks a tree", []string{"lib/"}, true},
		{"bare tools dir alone does not mark a tree", []string{"tools/"}, false},
		{"user-data dirs never mark a tree", []string{"dependencies/", "cache/"}, false},
		{"empty dir does not mark a tree", nil, false},
		{"processor jar as a directory does not mark a tree", []string{"tools/aixfy-processor.jar/"}, false},
	}
	for _, c := range cases {
		if got := IsToolTreeDir(mk(t, c.entries...)); got != c.want {
			t.Errorf("%s: IsToolTreeDir = %v, want %v", c.name, got, c.want)
		}
	}
}
