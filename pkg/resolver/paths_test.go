package resolver

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The resolver keeps its own copy of the data-dir path (it cannot
// import services), so the lowercase spelling and the one-time
// migration are pinned here too — this copy decides where the
// dependency store lives (repository.go), i.e. the cache a rename
// would otherwise orphan.
func TestDefaultAixfyHomeDir(t *testing.T) {
	dir := defaultAixfyHomeDir()
	if dir == "" {
		t.Skip("no config dir determinable here")
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)+"aixfy") {
		t.Errorf("defaultAixfyHomeDir() = %q, want it to end in %q", dir, string(filepath.Separator)+"aixfy")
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
	if got := defaultAixfyHomeDir(); got != want {
		t.Errorf("defaultAixfyHomeDir() = %q, want %q", got, want)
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
	if got := defaultAixfyHomeDir(); got != filepath.Join(cfg, "aixfy") {
		t.Fatalf("defaultAixfyHomeDir() = %q, want %q", got, filepath.Join(cfg, "aixfy"))
	}
	if _, err := os.Stat(filepath.Join(cfg, "aixfy", "repository", "marker.txt")); err != nil {
		t.Errorf("migrated marker missing: %v", err)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Errorf("old dir %q still exists after migration (err=%v)", oldDir, err)
	}
}
