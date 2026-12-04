package config

import (
	"strings"
	"testing"
)

// Review loop 2026-12-03, cycle 7, area B (sync / deps / jetify /
// kotlin): one targeted test per finding, each failing before its
// fix and passing after.

// B7-L2: B6-L4 residual — a `kotlin_version:` pin was never trimmed
// at load, so a padded pin loaded untrimmed (poisoning the
// getKotlinLibDir path join), false-conflicted with the identical
// map version, and false-conflicted when Kotlin was disabled. The
// pin and the map version are normalised at load, and the conflict
// check is skipped when Kotlin is disabled.
func TestCycle7B_KotlinPinTrimmedAtLoad(t *testing.T) {
	// A padded pin loads trimmed.
	cfg, err := cycle4BLoadConfig(t, "kotlin_version: ' 2.4.21'\n")
	if err != nil {
		t.Fatalf("padded pin failed to load: %v", err)
	}
	if cfg.KotlinVersion != "2.4.21" {
		t.Fatalf("padded pin loaded as KotlinVersion=%q, want 2.4.21", cfg.KotlinVersion)
	}
	if cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("padded pin loaded as CompilerVersion=%q, want 2.4.21", cfg.Kotlin.CompilerVersion)
	}

	// The same version, padded pin + map, is the same version
	// twice — not a conflict.
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  compiler_version: '2.4.21'\nkotlin_version: ' 2.4.21'\n")
	if err != nil {
		t.Fatalf("padded pin + identical map version failed to load: %v", err)
	}
	if cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("padded pin + map version loaded as CompilerVersion=%q, want 2.4.21", cfg.Kotlin.CompilerVersion)
	}

	// A padded map-only version loads trimmed too.
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  compiler_version: ' 2.4.0'\n")
	if err != nil {
		t.Fatalf("padded map version failed to load: %v", err)
	}
	if cfg.Kotlin.CompilerVersion != "2.4.0" {
		t.Fatalf("padded map version loaded as CompilerVersion=%q, want 2.4.0", cfg.Kotlin.CompilerVersion)
	}

	// Kotlin disabled: neither version is used, so differing
	// versions must not veto the config.
	if _, err := cycle4BLoadConfig(t, "kotlin:\n  enabled: false\n  compiler_version: '2.4.0'\nkotlin_version: '2.4.21'\n"); err != nil {
		t.Fatalf("disabled Kotlin + differing versions failed to load: %v", err)
	}

	// Control: Kotlin enabled with genuinely different versions
	// (one padded) still conflicts, naming both trimmed values.
	_, err = cycle4BLoadConfig(t, "kotlin:\n  enabled: true\n  compiler_version: '2.4.0'\nkotlin_version: ' 2.4.21'\n")
	if err == nil {
		t.Fatal("enabled Kotlin + differing versions loaded, want a loud conflict error")
	}
	if !strings.Contains(err.Error(), `"2.4.21"`) || !strings.Contains(err.Error(), `"2.4.0"`) {
		t.Fatalf("conflict error = %v, want it to name both trimmed versions", err)
	}
	if strings.Contains(err.Error(), " 2.4.21") {
		t.Fatalf("conflict error = %v, must not carry the untrimmed pin", err)
	}
}

// B7-L3: `Validate` mislabelled a `kotlin.compiler_version:`
// error as `kotlin_version:` — the error must name the key the
// user actually wrote.
func TestCycle7B_KotlinMapVersionErrorNamesMapKey(t *testing.T) {
	for _, tc := range []struct {
		ver  string
		want string
	}{
		{"1.9.0", "no longer supported"},
		{"2.5.0", "newer than the bundled"},
		{"abc", "not a version"},
	} {
		_, err := cycle4BLoadConfig(t, "kotlin:\n  enabled: true\n  compiler_version: '"+tc.ver+"'\n")
		if err == nil {
			t.Fatalf("map compiler_version %q loaded, want a loud error", tc.ver)
		}
		if !strings.Contains(err.Error(), "kotlin.compiler_version") {
			t.Fatalf("map compiler_version %q error = %v, want it to name kotlin.compiler_version", tc.ver, err)
		}
		if strings.Contains(err.Error(), "kotlin_version") {
			t.Fatalf("map compiler_version %q error = %v, must not name kotlin_version (a key the user never wrote)", tc.ver, err)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("map compiler_version %q error = %v, want it to say %q", tc.ver, err, tc.want)
		}
	}

	// Control: a pin-only error still names kotlin_version.
	_, err := cycle4BLoadConfig(t, "kotlin_version: '1.9.0'\n")
	if err == nil {
		t.Fatal("pin 1.9.0 loaded, want a loud error")
	}
	if !strings.Contains(err.Error(), "kotlin_version") || strings.Contains(err.Error(), "kotlin.compiler_version") {
		t.Fatalf("pin 1.9.0 error = %v, want it to name kotlin_version only", err)
	}
}
