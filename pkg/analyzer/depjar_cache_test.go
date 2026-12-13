package analyzer

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// Review round 2026-12-13, item 5b: the dep-jar OptionList scan
// caches each jar's parsed class headers persistently
// (path+size+mtime), so a repeat build does not ReadAll+parse
// every class of every classpath jar again. The cross-jar
// interface walk still runs over the cached headers.
func TestDepJarScanCacheHitAndInvalidation(t *testing.T) {
	t.Setenv("AIXFY_DEPENDENCY_CLASSPATH", "")
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "dep3.jar")
	writeJarClasses(t, jarPath, map[string]string{
		"com/dep3/lib/MyOpts.class":       indirectMyOptsClassB64,
		"com/dep3/lib/IndirectEnum.class": indirectEnumClassB64,
	})
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	enums, ifaces := collectDepJarOptionEnums(fs, []string{jarPath})
	if !enums["com.dep3.lib.IndirectEnum"] || !ifaces["com.dep3.lib.MyOpts"] {
		t.Fatalf("first scan missed the indirect enum: enums=%v ifaces=%v", enums, ifaces)
	}
	cacheFile := filepath.Join(fs.SharedCacheDir(), "analyzer-depscan-cache.json")
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("dep-jar cache not written: %v", err)
	}

	// Corrupt the jar in place, preserving size+mtime: the
	// cached headers still answer (the documented metadata
	// hole, same as the fingerprint cache) — proving the
	// second scan did not re-read the jar.
	info, err := os.Stat(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	garbage := make([]byte, info.Size())
	if err := os.WriteFile(jarPath, garbage, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(jarPath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	enums, _ = collectDepJarOptionEnums(fs, []string{jarPath})
	if !enums["com.dep3.lib.IndirectEnum"] {
		t.Fatal("second scan re-read the jar instead of using the cache")
	}

	// A changed mtime invalidates: the garbage jar now scans
	// as empty and the enum is gone.
	later := info.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(jarPath, later, later); err != nil {
		t.Fatal(err)
	}
	enums, _ = collectDepJarOptionEnums(fs, []string{jarPath})
	if enums["com.dep3.lib.IndirectEnum"] {
		t.Fatal("mtime change did not invalidate the cached headers")
	}
}
