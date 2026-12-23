package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestProguardCacheKey: deterministic for the same inputs, the
// dictionary path is normalized out (same content at another
// path is the same key — the path is per-project noise), and
// every real input moves the key.
func TestProguardCacheKey(t *testing.T) {
	bc, dir, merged, _, androidJar, libs := r8CacheTestTree(t)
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
	pgJar := write("optimizers/proguard/proguard.jar", "fake proguard")
	dictA := write("proj-a/dict.txt", "a\nb\nc\n")
	dictB := write("proj-b/dict.txt", "a\nb\nc\n")
	libraryJars := append([]string{androidJar}, libs...)
	rulesFor := func(dict string) []string {
		return []string{"-keep class Foo { *; }", "-classobfuscationdictionary " + getShortPath(dict)}
	}
	key := func(rules []string, dict string, pg, libs []string) string {
		k, err := bc.computeProguardCacheKey(merged, rules, dict, pg, libs, "jdk-17-test")
		if err != nil {
			t.Fatalf("computeProguardCacheKey: %v", err)
		}
		if len(k) != 64 {
			t.Fatalf("key = %q, want 64 hex chars", k)
		}
		return k
	}

	base := key(rulesFor(dictA), dictA, []string{pgJar}, libraryJars)
	if again := key(rulesFor(dictA), dictA, []string{pgJar}, libraryJars); again != base {
		t.Fatalf("same inputs produced different keys: %s vs %s", base, again)
	}
	if moved := key(rulesFor(dictB), dictB, []string{pgJar}, libraryJars); moved != base {
		t.Fatalf("dictionary path leaked into the key: %s vs %s", base, moved)
	}
	if got := key([]string{"-keep class Bar { *; }"}, dictA, []string{pgJar}, libraryJars); got == base {
		t.Fatal("key did not change when the rules changed")
	}
	write("optimizers/proguard/proguard.jar", "fake proguard v2")
	if got := key(rulesFor(dictA), dictA, []string{pgJar}, libraryJars); got == base {
		t.Fatal("key did not change when the ProGuard jar changed")
	}
	write("proj-a/dict.txt", "a\nb\nd\n")
	if got := key(rulesFor(dictA), dictA, []string{pgJar}, libraryJars); got == base {
		t.Fatal("key did not change when the dictionary content changed")
	}
}

// TestProguardCacheHitInstalls: a stored entry installs the jar
// and mapping and sets shrinkMapping; a missing entry is a
// miss that leaves the merged jar untouched.
func TestProguardCacheHitInstalls(t *testing.T) {
	bc, dir, merged, _, _, _ := r8CacheTestTree(t)
	mappingPath := filepath.Join(dir, "mapping.txt")
	key := strings.Repeat("b", 64)

	if bc.tryProguardCacheHit(key, merged, mappingPath) {
		t.Fatal("hit on an empty cache")
	}
	if raw, err := os.ReadFile(merged); err != nil || string(raw) != "fake merged jar bytes" {
		t.Fatalf("miss touched the merged jar: %q, %v", raw, err)
	}

	shrunk := filepath.Join(dir, "shrunk.jar")
	if err := os.WriteFile(shrunk, []byte("shrunk bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mappingPath, []byte("mapping bytes\n"), 0644); err != nil {
		t.Fatal(err)
	}
	bc.storeProguardCacheResult(key, shrunk, mappingPath)
	if err := os.Remove(mappingPath); err != nil {
		t.Fatal(err)
	}
	if !bc.tryProguardCacheHit(key, merged, mappingPath) {
		t.Fatal("miss on a stored entry")
	}
	if raw, _ := os.ReadFile(merged); string(raw) != "shrunk bytes" {
		t.Fatalf("installed jar = %q, want the cached bytes", raw)
	}
	if raw, _ := os.ReadFile(mappingPath); string(raw) != "mapping bytes\n" {
		t.Fatalf("installed mapping = %q, want the cached bytes", raw)
	}
	if bc.shrinkMapping != mappingPath {
		t.Fatalf("shrinkMapping = %q, want %q", bc.shrinkMapping, mappingPath)
	}
}
