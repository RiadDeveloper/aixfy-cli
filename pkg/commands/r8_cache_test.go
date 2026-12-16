package commands

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// r8CacheTestTree builds a fake install tree (enough for
// computeR8CacheKey's tool lookups) plus a fake merged jar and two
// fake library jars, and returns the BuildCommand and the paths.
func r8CacheTestTree(t *testing.T) (*BuildCommand, string, string, string, string, []string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	write := func(rel, content string) string {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}
	androidJar := write("platform/android-36/android.jar", "fake android.jar")
	write("tools/asm-9.11.1.jar", "fake asm")
	write("tools/strip-debug/StripDebug.class", "fake strip class")
	write("tools/strip-debug/StripDebug$1.class", "fake strip inner class")
	r8Jar := write("optimizers/r8/d8.jar", "fake r8")
	merged := write("merged.jar", "fake merged jar bytes")
	libs := []string{
		write("libs/a.jar", "fake lib a"),
		write("libs/b.jar", "fake lib b"),
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	// Deferred strip-cache stores must land before TempDir
	// cleanup removes the tree under them.
	t.Cleanup(bc.flushStripStores)
	return bc, dir, merged, r8Jar, androidJar, libs
}

// r8CacheTestKey computes a key for the fixture tree with fixed
// rules + jdk, failing the test on error.
func r8CacheTestKey(t *testing.T, bc *BuildCommand, merged, r8Jar string, libs []string, rules []byte, jdk string, androidJar string) string {
	t.Helper()
	key, err := bc.computeR8CacheKey(merged, rules, r8Jar, androidJar, libs, jdk)
	if err != nil {
		t.Fatalf("computeR8CacheKey: %v", err)
	}
	if len(key) != 64 {
		t.Fatalf("key = %q, want 64 hex chars", key)
	}
	return key
}

func TestR8CacheKeyDeterministic(t *testing.T) {
	bc, _, merged, r8Jar, androidJar, libs := r8CacheTestTree(t)
	rules := []byte("-keep class Foo { *; }")
	first := r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar)
	second := r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar)
	if first != second {
		t.Fatalf("same inputs produced different keys: %s vs %s", first, second)
	}
}

// TestR8CacheKeyChangesWithEachInput: every key component must
// move the key — a component that does not is a stale-hit hole.
func TestR8CacheKeyChangesWithEachInput(t *testing.T) {
	bc, _, merged, r8Jar, androidJar, libs := r8CacheTestTree(t)
	rules := []byte("-keep class Foo { *; }")
	base := r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar)

	rewrite := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", path, err)
		}
	}
	cases := []struct {
		name   string
		mutate func()
		key    func() string
	}{
		{"merged jar bytes", func() { rewrite(merged, "different merged bytes") },
			func() string { return r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar) }},
		{"rules bytes", func() {},
			func() string {
				return r8CacheTestKey(t, bc, merged, r8Jar, libs, []byte("-keep class Bar { *; }"), "jdk-17-test", androidJar)
			}},
		{"r8 jar", func() { rewrite(r8Jar, "fake r8 v2") },
			func() string { return r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar) }},
		{"android.jar", func() { rewrite(androidJar, "fake android.jar v2") },
			func() string { return r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar) }},
		{"library jar", func() { rewrite(libs[1], "fake lib b v2") },
			func() string { return r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar) }},
		{"library order", func() {},
			func() string {
				return r8CacheTestKey(t, bc, merged, r8Jar, []string{libs[1], libs[0]}, rules, "jdk-17-test", androidJar)
			}},
		{"jdk", func() {},
			func() string { return r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-21-test", androidJar) }},
	}
	for _, tc := range cases {
		// Reset the mutated files so each case varies exactly one
		// component from the base.
		rewrite(merged, "fake merged jar bytes")
		rewrite(r8Jar, "fake r8")
		rewrite(androidJar, "fake android.jar")
		rewrite(libs[1], "fake lib b")
		tc.mutate()
		if got := tc.key(); got == base {
			t.Fatalf("key did not change when %s changed (key %s)", tc.name, base)
		}
	}
}

// TestR8CacheKeyStripFallback: with no StripDebug.class the key
// still computes (java-fallback marker) and differs from the
// class-backed key.
func TestR8CacheKeyStripFallback(t *testing.T) {
	bc, dir, merged, r8Jar, androidJar, libs := r8CacheTestTree(t)
	rules := []byte("-keep class Foo { *; }")
	withClasses := r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar)
	classDir := filepath.Join(dir, "tools", "strip-debug")
	if err := os.RemoveAll(classDir); err != nil {
		t.Fatalf("remove strip-debug dir: %v", err)
	}
	fallback := r8CacheTestKey(t, bc, merged, r8Jar, libs, rules, "jdk-17-test", androidJar)
	if fallback == withClasses {
		t.Fatalf("strip fallback key equals the class-backed key — the strip path is not in the key")
	}
}

// TestR8CacheRoundTrip: store then load returns the exact bytes
// and metadata.
func TestR8CacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := strings.Repeat("a", 64)
	jarBytes := []byte("shrunk jar bytes")
	mappingBytes := []byte("mapping bytes\n")
	meta := &r8CacheEntry{R8UnmatchedRules: 3, R8MalformedInner: 1}
	if err := storeR8CacheEntry(dir, key, jarBytes, mappingBytes, meta); err != nil {
		t.Fatalf("store: %v", err)
	}
	gotMeta, gotJar, gotMapping, err := loadR8CacheEntry(dir, key)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(gotJar) != string(jarBytes) || string(gotMapping) != string(mappingBytes) {
		t.Fatalf("round trip changed the bytes")
	}
	if gotMeta.R8UnmatchedRules != 3 || gotMeta.R8MalformedInner != 1 {
		t.Fatalf("round trip changed the metadata: %+v", gotMeta)
	}
	if gotMeta.Version != r8CacheVersion || gotMeta.CreatedUnix == 0 {
		t.Fatalf("metadata missing version/created: %+v", gotMeta)
	}
}

// TestR8CacheCorruptNeverFails: every corruption shape is a load
// error (a miss), never a panic and never partial bytes.
func TestR8CacheCorruptNeverFails(t *testing.T) {
	dir := t.TempDir()
	key := strings.Repeat("b", 64)
	jarBytes := []byte("shrunk jar bytes")
	mappingBytes := []byte("mapping bytes\n")
	if err := storeR8CacheEntry(dir, key, jarBytes, mappingBytes, &r8CacheEntry{}); err != nil {
		t.Fatalf("store: %v", err)
	}
	jarPath, mappingPath, metaPath := r8CacheFilePaths(dir, key)

	cases := []struct {
		name    string
		corrupt func()
	}{
		{"missing files", func() {
			os.Remove(jarPath)
			os.Remove(mappingPath)
			os.Remove(metaPath)
		}},
		{"corrupt metadata json", func() {
			os.WriteFile(metaPath, []byte("{broken"), 0644)
		}},
		{"wrong version", func() {
			raw, _ := os.ReadFile(metaPath)
			var m r8CacheEntry
			_ = json.Unmarshal(raw, &m)
			m.Version = "r8-cache-v0"
			raw, _ = json.Marshal(m)
			os.WriteFile(metaPath, raw, 0644)
		}},
		{"truncated jar", func() {
			os.WriteFile(jarPath, []byte("short"), 0644)
		}},
		{"truncated mapping", func() {
			os.WriteFile(mappingPath, []byte("short"), 0644)
		}},
		{"swapped jar hash in metadata", func() {
			raw, _ := os.ReadFile(metaPath)
			var m r8CacheEntry
			_ = json.Unmarshal(raw, &m)
			m.JarSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("something else")))
			raw, _ = json.Marshal(m)
			os.WriteFile(metaPath, raw, 0644)
		}},
	}
	for _, tc := range cases {
		// Restore a good entry, then corrupt exactly one thing.
		_ = os.RemoveAll(dir)
		if err := storeR8CacheEntry(dir, key, jarBytes, mappingBytes, &r8CacheEntry{}); err != nil {
			t.Fatalf("re-store: %v", err)
		}
		tc.corrupt()
		if _, _, _, err := loadR8CacheEntry(dir, key); err == nil {
			t.Fatalf("%s: corrupt entry loaded without error", tc.name)
		}
	}
}

// TestR8CacheHitInstallsJarAndMapping: a hit replaces the merged
// jar with the cached shrunk jar, installs the mapping, and
// restores the diagnostic counts.
func TestR8CacheHitInstallsJarAndMapping(t *testing.T) {
	bc, _, merged, _, _, _ := r8CacheTestTree(t)
	dir := r8CacheDir(bc.fs)
	if dir == "" {
		t.Fatalf("r8CacheDir is empty")
	}
	key := strings.Repeat("c", 64)
	jarBytes := []byte("shrunk jar bytes")
	mappingBytes := []byte("a.a mapping\n")
	if err := storeR8CacheEntry(dir, key, jarBytes, mappingBytes, &r8CacheEntry{R8UnmatchedRules: 2, R8MalformedInner: 5}); err != nil {
		t.Fatalf("store: %v", err)
	}
	mappingPath := filepath.Join(t.TempDir(), "mapping.txt")
	if !bc.tryR8CacheHit(key, merged, mappingPath) {
		t.Fatalf("expected a cache hit")
	}
	gotJar, err := os.ReadFile(merged)
	if err != nil {
		t.Fatalf("read installed jar: %v", err)
	}
	if string(gotJar) != string(jarBytes) {
		t.Fatalf("installed jar is not the cached bytes")
	}
	gotMapping, err := os.ReadFile(mappingPath)
	if err != nil {
		t.Fatalf("read installed mapping: %v", err)
	}
	if string(gotMapping) != string(mappingBytes) {
		t.Fatalf("installed mapping is not the cached bytes")
	}
	if bc.shrinkMapping != mappingPath {
		t.Fatalf("shrinkMapping = %q, want %q", bc.shrinkMapping, mappingPath)
	}
	if bc.r8UnmatchedRules != 2 || bc.r8MalformedInner != 5 {
		t.Fatalf("diagnostic counts not restored: %d / %d", bc.r8UnmatchedRules, bc.r8MalformedInner)
	}
}

// TestR8CacheMissLeavesInputUntouched: a miss (and a corrupt
// entry) returns false and leaves the merged jar byte-identical.
func TestR8CacheMissLeavesInputUntouched(t *testing.T) {
	bc, _, merged, _, _, _ := r8CacheTestTree(t)
	dir := r8CacheDir(bc.fs)
	key := strings.Repeat("d", 64)
	mappingPath := filepath.Join(t.TempDir(), "mapping.txt")
	before, err := os.ReadFile(merged)
	if err != nil {
		t.Fatalf("read merged: %v", err)
	}
	if bc.tryR8CacheHit(key, merged, mappingPath) {
		t.Fatalf("empty cache reported a hit")
	}
	// Corrupt entry: stored, then the jar truncated.
	if err := storeR8CacheEntry(dir, key, []byte("shrunk"), []byte("mapping"), &r8CacheEntry{}); err != nil {
		t.Fatalf("store: %v", err)
	}
	jarPath, _, _ := r8CacheFilePaths(dir, key)
	if err := os.WriteFile(jarPath, []byte("torn"), 0644); err != nil {
		t.Fatalf("corrupt the jar: %v", err)
	}
	if bc.tryR8CacheHit(key, merged, mappingPath) {
		t.Fatalf("corrupt entry reported a hit")
	}
	after, err := os.ReadFile(merged)
	if err != nil {
		t.Fatalf("read merged: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("a miss changed the merged jar")
	}
}

// TestR8CachePrunesOldest: beyond the entry cap the oldest
// entries are removed, newest kept.
func TestR8CachePrunesOldest(t *testing.T) {
	dir := t.TempDir()
	writeEntry := func(key string, created int64) {
		jarPath, mappingPath, metaPath := r8CacheFilePaths(dir, key)
		meta := &r8CacheEntry{Version: r8CacheVersion, CreatedUnix: created}
		jarBytes := []byte("jar-" + key)
		mappingBytes := []byte("mapping-" + key)
		meta.JarSHA256 = fmt.Sprintf("%x", sha256.Sum256(jarBytes))
		meta.MappingSHA256 = fmt.Sprintf("%x", sha256.Sum256(mappingBytes))
		raw, err := json.Marshal(meta)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if err := os.WriteFile(jarPath, jarBytes, 0644); err != nil {
			t.Fatalf("write jar: %v", err)
		}
		if err := os.WriteFile(mappingPath, mappingBytes, 0644); err != nil {
			t.Fatalf("write mapping: %v", err)
		}
		if err := os.WriteFile(metaPath, raw, 0644); err != nil {
			t.Fatalf("write meta: %v", err)
		}
	}
	for i := 0; i < maxR8CacheEntries+3; i++ {
		writeEntry(fmt.Sprintf("key-%02d", i), int64(1000+i))
	}
	pruneR8Cache(dir)
	for i := 0; i < 3; i++ {
		jarPath, _, _ := r8CacheFilePaths(dir, fmt.Sprintf("key-%02d", i))
		if _, err := os.Stat(jarPath); err == nil {
			t.Fatalf("oldest entry key-%02d was not pruned", i)
		}
	}
	for i := 3; i < maxR8CacheEntries+3; i++ {
		jarPath, _, _ := r8CacheFilePaths(dir, fmt.Sprintf("key-%02d", i))
		if _, err := os.Stat(jarPath); err != nil {
			t.Fatalf("newest entry key-%02d was pruned: %v", i, err)
		}
	}
}
