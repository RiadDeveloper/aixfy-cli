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

// default_args: a valid map parses (values keep their YAML types);
// bad keys, empty method maps and empty values fail at load time.
// Whether the named component/method/parameter exists is checked at
// build time against components.json, not here.
func TestLoadConfigDefaultArgs(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	yml := "default_args:\n  PropTest.TriggerEvent:\n    message: 'Hello'\n  PropTest.SetCount:\n    count: 42\n  PropTest.SetFlag:\n    enabled: true\n"
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if cfg.DefaultArgs["PropTest.TriggerEvent"]["message"] != "Hello" {
		t.Fatalf("default_args = %+v", cfg.DefaultArgs)
	}
	if cfg.DefaultArgs["PropTest.SetCount"]["count"] != 42 {
		t.Fatalf("default_args count = %v (%T)", cfg.DefaultArgs["PropTest.SetCount"]["count"], cfg.DefaultArgs["PropTest.SetCount"]["count"])
	}
	if cfg.DefaultArgs["PropTest.SetFlag"]["enabled"] != true {
		t.Fatalf("default_args enabled = %v", cfg.DefaultArgs["PropTest.SetFlag"]["enabled"])
	}
}

func TestLoadConfigDefaultArgsInvalid(t *testing.T) {
	cases := []struct {
		name string
		yml  string
	}{
		{"no dot in key", "default_args:\n  TriggerEvent:\n    message: 'x'\n"},
		{"empty method", "default_args:\n  PropTest.:\n    message: 'x'\n"},
		{"empty component", "default_args:\n  .TriggerEvent:\n    message: 'x'\n"},
		{"two dots in key", "default_args:\n  PropTest.TriggerEvent.Extra:\n    message: 'x'\n"},
		{"no parameters", "default_args:\n  PropTest.TriggerEvent: {}\n"},
		{"empty value", "default_args:\n  PropTest.TriggerEvent:\n    message:\n"},
		{"not a map", "default_args: '-r -b'\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "aixfy.yml")
			if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(p); err == nil {
				t.Errorf("LoadConfig should have failed for %q", tc.yml)
			}
		})
	}
}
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

// override: — a Maven coordinate or a local .jar/.aar file; anything
// else fails at load time, before the build starts.
func TestLoadConfigOverride(t *testing.T) {
	valid := []string{
		"override:\n  - 'com.google.code.gson:gson:2.11.0'\n",
		"override:\n  - 'my-fixed-lib.jar'\n  - 'other.aar'\n",
	}
	for _, yml := range valid {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(p)
		if err != nil {
			t.Errorf("LoadConfig(%q) failed: %v", yml, err)
		} else if len(cfg.Override) == 0 {
			t.Errorf("LoadConfig(%q) lost the override entries", yml)
		}
	}

	invalid := []struct {
		name string
		yml  string
	}{
		{"empty entry", "override:\n  - ''\n"},
		{"bare group", "override:\n  - 'com.google.code.gson'\n"},
		{"empty part", "override:\n  - 'com.google.code.gson::2.11.0'\n"},
		{"absolute file", "override:\n  - '/tmp/evil.jar'\n"},
		{"traversal", "override:\n  - '../evil.jar'\n"},
	}
	for _, tc := range invalid {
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
