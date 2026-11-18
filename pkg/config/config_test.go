package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P1-8: strict config — unknown keys, bad min_sdk, bad resolver fail.
func TestLoadConfigStrict(t *testing.T) {
	cases := []struct {
		name string
		yml  string
	}{
		{"unknown key", "min_skd: 99\n"},
		{"min_sdk out of range", "min_sdk: 99\n"},
		{"bad resolver", "resolver: bogus\n"},
		{"kotlin garbage", "kotlin: \"banana\"\n"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
		}
	}
}

// name/package/language are accepted for compatibility (other builders
// and hand-written configs carry them) but never read by the build.
// Strict decoding used to reject them, which broke ErrTest's fixture
// config — and the rejection was silent in `build` (no error printed).
func TestLoadConfigNamePackageLanguageAccepted(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "name: ErrTest\npackage: com.example.errtest\nauthor: Test\nversion: '1.0'\nlanguage: java\nmin_sdk: 7\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.Name != "ErrTest" || cfg.Package != "com.example.errtest" || cfg.Language != "java" {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// Known-but-ignored keys (shadow_blocks, authors, homepage) must keep
// parsing for back-compat.
func TestLoadConfigKnownIgnoredKeys(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "authors:\n  - 'John: Doe'\nshadow_blocks: false\nhomepage: 'https://example.com'\nmin_sdk: 21\nresolver: maven\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.MinSDK != 21 || cfg.Resolver != "maven" {
		t.Fatalf("cfg = %+v", cfg)
	}
	if len(cfg.Authors) != 1 || cfg.Authors[0] != "John: Doe" {
		t.Fatalf("authors = %v", cfg.Authors)
	}
	if !strings.Contains(cfg.Homepage, "example.com") {
		t.Fatalf("homepage = %q", cfg.Homepage)
	}
}
