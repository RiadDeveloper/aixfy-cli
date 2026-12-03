package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Review loop 2026-12-03, cycle 4, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

func cycle4BLoadConfig(t *testing.T, yml string) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(p)
}

// B4-M1: `kotlin: {enabled: false}` silently ENABLED Kotlin — the
// map form set Enabled=true for any map and never read the enabled:
// sub-key. The map form must honour it; an absent key still means
// on (the old behaviour), and an unknown sub-key is rejected.
func TestCycle4B_KotlinMapEnabledFalse(t *testing.T) {
	cfg, err := cycle4BLoadConfig(t, "kotlin:\n  enabled: false\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: {enabled: false} loaded as Enabled=true — the map form inverted the off-switch")
	}

	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  enabled: true\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: {enabled: true} loaded as Enabled=false")
	}

	// No enabled: key: a map still means on, as before.
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  compiler_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.Kotlin.Enabled || cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("kotlin: {compiler_version: ...} loaded as Enabled=%v version=%q, want true/2.4.21", cfg.Kotlin.Enabled, cfg.Kotlin.CompilerVersion)
	}

	// enabled: false with a version pin: off wins, the pin is kept.
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  enabled: false\n  compiler_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: {enabled: false, compiler_version: ...} loaded as Enabled=true")
	}
	if cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("kotlin version pin lost: %q", cfg.Kotlin.CompilerVersion)
	}

	// The bool form is unchanged.
	cfg, err = cycle4BLoadConfig(t, "kotlin: false\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: false loaded as Enabled=true")
	}
	cfg, err = cycle4BLoadConfig(t, "kotlin: true\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: true loaded as Enabled=false")
	}

	// Unknown sub-keys inside the map are rejected, like unknown
	// top-level keys.
	if _, err := cycle4BLoadConfig(t, "kotlin:\n  bogus: 1\n"); err == nil {
		t.Fatalf("kotlin: {bogus: 1} loaded without an error, want the strict-decoding promise to hold inside the map")
	} else if !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("kotlin: {bogus: 1} error = %v, want it to name the key", err)
	}
}

// B4-L3: B3-L9 closed the deps/ escape for override: only. A
// `../escape.jar` (or an absolute path) under any of the other four
// lists must fail at load time with the same "must be a file inside
// deps/" rule — not compile against a jar outside deps/, and not
// fail later as a nonsense "deps/<abs-path>" missing file.
func TestCycle4B_LocalDepListsRejectEscape(t *testing.T) {
	invalid := []struct {
		name string
		yml  string
	}{
		{"dependencies traversal", "dependencies:\n  - '../escape.jar'\n"},
		{"shared_deps traversal", "shared_deps:\n  - '../escape.jar'\n"},
		{"provided traversal", "provided_dependencies:\n  - '../escape.jar'\n"},
		{"compile_time traversal", "compile_time:\n  - '../escape.jar'\n"},
		{"dependencies absolute", "dependencies:\n  - '/tmp/evil.jar'\n"},
		{"shared_deps absolute", "shared_deps:\n  - '/tmp/evil.jar'\n"},
		{"windows drive-letter", "dependencies:\n  - 'C:\\\\deps\\\\evil.jar'\n"},
		{"windows UNC", "dependencies:\n  - '\\\\\\\\server\\\\share\\\\evil.jar'\n"},
		{"nested traversal", "dependencies:\n  - 'sub/../evil.jar'\n"},
	}
	for _, tc := range invalid {
		if _, err := cycle4BLoadConfig(t, tc.yml); err == nil {
			t.Errorf("%s: LoadConfig should have failed", tc.name)
		} else if !strings.Contains(err.Error(), "inside deps/") {
			t.Errorf("%s: error = %v, want it to name the deps/ rule", tc.name, err)
		}
	}

	valid := []string{
		"dependencies:\n  - 'my-lib.jar'\n",
		"dependencies:\n  - 'sub/my-lib.jar'\n",
		"shared_deps:\n  - 'my-lib.aar'\n",
		"dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n",
	}
	for _, yml := range valid {
		if _, err := cycle4BLoadConfig(t, yml); err != nil {
			t.Errorf("LoadConfig(%q) failed, want it to pass: %v", yml, err)
		}
	}
}
