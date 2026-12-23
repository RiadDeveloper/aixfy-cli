package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// dexCacheTestKey computes a key for the r8 fixture tree (it
// already carries the D8 jar, android.jar and library jars the
// dex key hashes), failing the test on error.
func dexCacheTestKey(t *testing.T, bc *BuildCommand, jar, d8Jar, androidJar string, libs []string, minSDK int, daemonToolsJar, jdk string) string {
	t.Helper()
	key, err := bc.computeDexCacheKey(jar, minSDK, d8Jar, androidJar, libs, daemonToolsJar, jdk)
	if err != nil {
		t.Fatalf("computeDexCacheKey: %v", err)
	}
	if len(key) != 64 {
		t.Fatalf("key = %q, want 64 hex chars", key)
	}
	return key
}

// fakeDexJar is a minimal sane D8 output: a zip holding a
// non-empty classes.dex.
func fakeDexJar(t *testing.T, dexContent string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	hdr := &zip.FileHeader{Name: "classes.dex", Method: zip.Deflate}
	hdr.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
	entry, err := w.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte(dexContent)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDexCacheKeyDeterministicAndSensitive(t *testing.T) {
	bc, dir, merged, d8Jar, androidJar, libs := r8CacheTestTree(t)
	daemonTools := filepath.Join(dir, "tools", "aixfy-daemon-tools.jar")
	if err := os.WriteFile(daemonTools, []byte("fake daemon tools"), 0644); err != nil {
		t.Fatal(err)
	}
	key := func() string {
		return dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, daemonTools, "jdk-17-test")
	}
	base := key()
	if again := key(); again != base {
		t.Fatalf("same inputs produced different keys: %s vs %s", base, again)
	}

	rewrite := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", path, err)
		}
	}
	// Each case varies exactly one component from the base;
	// rewrites change length so the size+mtime hash cache
	// cannot serve a stale hash.
	cases := []struct {
		name   string
		mutate func()
		reset  func()
		key    func() string
	}{
		{"program jar bytes",
			func() { rewrite(merged, "different program jar bytes, longer") },
			func() { rewrite(merged, "fake merged jar bytes") }, key},
		{"min-api", func() {}, func() {},
			func() string {
				return dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 26, daemonTools, "jdk-17-test")
			}},
		{"d8 jar",
			func() { rewrite(d8Jar, "fake r8 version two") },
			func() { rewrite(d8Jar, "fake r8") }, key},
		{"android.jar",
			func() { rewrite(androidJar, "fake android.jar version two") },
			func() { rewrite(androidJar, "fake android.jar") }, key},
		{"library jar",
			func() { rewrite(libs[1], "fake lib b version two") },
			func() { rewrite(libs[1], "fake lib b") }, key},
		{"library order", func() {}, func() {},
			func() string {
				return dexCacheTestKey(t, bc, merged, d8Jar, androidJar, []string{libs[1], libs[0]}, 24, daemonTools, "jdk-17-test")
			}},
		{"daemon-tools absent", func() {}, func() {},
			func() string {
				return dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, "", "jdk-17-test")
			}},
		{"daemon-tools bytes",
			func() { rewrite(daemonTools, "fake daemon tools version two") },
			func() { rewrite(daemonTools, "fake daemon tools") }, key},
		{"jdk", func() {}, func() {},
			func() string {
				return dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, daemonTools, "jdk-21-test")
			}},
	}
	for _, tc := range cases {
		tc.mutate()
		got := tc.key()
		tc.reset()
		if got == base {
			t.Fatalf("key did not change when %s changed (key %s)", tc.name, base)
		}
		if restored := key(); restored != base {
			t.Fatalf("key did not return to base after resetting %s: %s vs %s", tc.name, restored, base)
		}
	}

	// A missing program jar is an error (cache disabled), never
	// a key.
	if _, err := bc.computeDexCacheKey(filepath.Join(dir, "nope.jar"), 24, d8Jar, androidJar, libs, daemonTools, "jdk-17-test"); err == nil {
		t.Fatal("missing program jar produced a key")
	}
}

func TestDexCacheRoundTripHitInstallsAndReplays(t *testing.T) {
	bc, dir, merged, d8Jar, androidJar, libs := r8CacheTestTree(t)
	key := dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, "", "jdk-17-test")
	output := filepath.Join(dir, "classes.jar")

	// Miss before anything is stored; no output is created.
	if bc.tryDexCacheHit(key, output) {
		t.Fatal("hit before store")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("miss created the output: %v", err)
	}

	dexed := fakeDexJar(t, "dex bytes v1")
	if err := os.WriteFile(output, dexed, 0644); err != nil {
		t.Fatal(err)
	}
	lines := []string{"Warning in com.example.Foo: something worth replaying"}
	bc.storeDexCacheResult(key, output, lines)

	// The stored entry carries the log lines for replay.
	meta, stored, err := loadDexCacheEntry(dexCacheDir(bc.fs), key)
	if err != nil {
		t.Fatalf("loadDexCacheEntry: %v", err)
	}
	if !bytes.Equal(stored, dexed) {
		t.Fatal("stored jar differs from the dex output")
	}
	if len(meta.LogLines) != 1 || meta.LogLines[0] != lines[0] {
		t.Fatalf("stored log lines = %q, want %q", meta.LogLines, lines)
	}

	// A hit installs the exact bytes over whatever was there.
	if err := os.WriteFile(output, []byte("stale output"), 0644); err != nil {
		t.Fatal(err)
	}
	if !bc.tryDexCacheHit(key, output) {
		t.Fatal("miss after store")
	}
	got, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, dexed) {
		t.Fatal("installed classes.jar differs from the cached bytes")
	}
}

func TestDexCacheCorruptEntryIsMiss(t *testing.T) {
	bc, dir, merged, d8Jar, androidJar, libs := r8CacheTestTree(t)
	key := dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, "", "jdk-17-test")
	output := filepath.Join(dir, "classes.jar")
	if err := os.WriteFile(output, fakeDexJar(t, "dex bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	bc.storeDexCacheResult(key, output, nil)
	_ = dexCacheDir(bc.fs) // entries live in shared + project mirror (phaseCacheDirs)

	assertMiss := func(what string) {
		t.Helper()
		before := []byte("previous output")
		if err := os.WriteFile(output, before, 0644); err != nil {
			t.Fatal(err)
		}
		if bc.tryDexCacheHit(key, output) {
			t.Fatalf("%s reported as hit", what)
		}
		after, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatalf("%s modified the output", what)
		}
	}

	// Tampered jar bytes (hash mismatch).
	for _, d := range phaseCacheDirs(bc.fs, dexCacheDir(bc.fs)) {
		jarPath, _ := dexCacheFilePaths(d, key)
		if err := os.WriteFile(jarPath, fakeDexJar(t, "tampered dex bytes"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	assertMiss("tampered jar")

	// Corrupt metadata.
	bc.storeDexCacheResult(key, output, nil)
	for _, d := range phaseCacheDirs(bc.fs, dexCacheDir(bc.fs)) {
		_, metaPath := dexCacheFilePaths(d, key)
		if err := os.WriteFile(metaPath, []byte("{not json"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	assertMiss("corrupt metadata")

	// Missing jar (partial entry).
	bc.storeDexCacheResult(key, output, nil)
	for _, d := range phaseCacheDirs(bc.fs, dexCacheDir(bc.fs)) {
		jarPath, _ := dexCacheFilePaths(d, key)
		if err := os.Remove(jarPath); err != nil {
			t.Fatal(err)
		}
	}
	assertMiss("missing jar")

	// A hash-consistent entry whose jar holds no classes.dex
	// (stored directly, bypassing storeDexCacheResult's sanity
	// gate) is still a miss on load.
	insane := []byte("not a zip at all")
	for _, d := range phaseCacheDirs(bc.fs, dexCacheDir(bc.fs)) {
		if err := storeDexCacheEntry(d, key, insane, &dexCacheEntry{}); err != nil {
			t.Fatal(err)
		}
	}
	assertMiss("insane jar")
}

func TestDexCacheStoreRefusesInsaneOutput(t *testing.T) {
	bc, dir, merged, d8Jar, androidJar, libs := r8CacheTestTree(t)
	key := dexCacheTestKey(t, bc, merged, d8Jar, androidJar, libs, 24, "", "jdk-17-test")
	output := filepath.Join(dir, "classes.jar")
	if err := os.WriteFile(output, []byte("D8 wrote garbage"), 0644); err != nil {
		t.Fatal(err)
	}
	bc.storeDexCacheResult(key, output, nil)
	if bc.tryDexCacheHit(key, output) {
		t.Fatal("insane output was cached and served")
	}
}

func TestDexJarSane(t *testing.T) {
	if dexJarSane(nil) || dexJarSane([]byte("nope")) {
		t.Fatal("garbage reported sane")
	}
	if !dexJarSane(fakeDexJar(t, "dex")) {
		t.Fatal("real dex jar reported insane")
	}
	// A zip without classes.dex, and one with an empty
	// classes.dex, are both insane.
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	entry, err := w.Create("classes2.dex")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("dex")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if dexJarSane(buf.Bytes()) {
		t.Fatal("zip without classes.dex reported sane")
	}
	if dexJarSane(fakeDexJar(t, "")) {
		t.Fatal("empty classes.dex reported sane")
	}
}
