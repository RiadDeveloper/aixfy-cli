package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeCompileSDKYml(t *testing.T, yml string) *Config {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig(%q) failed: %v", yml, err)
	}
	return cfg
}

// compile_sdk: a valid level parses; absent means 0 (bundled default).
func TestLoadConfigCompileSDKValid(t *testing.T) {
	cfg := writeCompileSDKYml(t, "min_sdk: 7\ncompile_sdk: 34\n")
	if cfg.CompileSDK != 34 {
		t.Fatalf("CompileSDK = %d, want 34", cfg.CompileSDK)
	}
	cfg = writeCompileSDKYml(t, "min_sdk: 7\n")
	if cfg.CompileSDK != 0 {
		t.Fatalf("CompileSDK = %d, want 0 (unset)", cfg.CompileSDK)
	}
}

// compile_sdk: out-of-range levels and a level below min_sdk fail at
// load time, loudly.
func TestLoadConfigCompileSDKInvalid(t *testing.T) {
	cases := []struct {
		name string
		yml  string
		want string
	}{
		{"above range", "min_sdk: 7\ncompile_sdk: 99\n", "compile_sdk 99 is out of range"},
		{"below min_sdk", "min_sdk: 21\ncompile_sdk: 16\n", "compile_sdk 16 is below min_sdk 21"},
		{"negative", "min_sdk: 7\ncompile_sdk: -1\n", "compile_sdk -1 is out of range"},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadConfig(p)
		if err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q should contain %q", tc.name, err.Error(), tc.want)
		}
	}
}

// compile_sdk: a non-integer value (string, float, garbage) is a
// decode error, not a silently ignored key.
func TestLoadConfigCompileSDKNonInteger(t *testing.T) {
	cases := []string{
		"min_sdk: 7\ncompile_sdk: banana\n",
		"min_sdk: 7\ncompile_sdk: \"34\"\n",
		"min_sdk: 7\ncompile_sdk: 34.5\n",
	}
	for _, yml := range cases {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("LoadConfig(%q) should have failed", yml)
		}
	}
}
