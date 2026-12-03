package config

import (
	"testing"
)

// Review loop 2026-12-03, cycle 5, area B: one targeted test per
// finding, each failing before its fix and passing after.

// B5-M1: `kotlin_version:` silently re-enabled Kotlin after an
// explicit `kotlin: false` / `kotlin: {enabled: false}` — LoadConfig
// forced Enabled=true whenever a pin was present, even when the
// author explicitly switched Kotlin off. The pin may only imply
// "on" when the `kotlin:` key is absent (the create template
// enables Kotlin for Kotlin projects by writing the pin alone).
func TestCycle5B_KotlinVersionPinDoesNotReenableExplicitOff(t *testing.T) {
	// Bool off-switch + pin: off wins, the pin is kept as the
	// version for when Kotlin is turned back on.
	cfg, err := cycle4BLoadConfig(t, "kotlin: false\nkotlin_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: false + kotlin_version loaded as Enabled=true — the pin vetoed the explicit off-switch")
	}
	if cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("kotlin version pin lost: %q, want 2.4.21", cfg.Kotlin.CompilerVersion)
	}

	// Map off-switch + pin: same.
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  enabled: false\nkotlin_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: {enabled: false} + kotlin_version loaded as Enabled=true")
	}

	// Pin alone (no `kotlin:` key): still implies on — the
	// create template relies on this.
	cfg, err = cycle4BLoadConfig(t, "kotlin_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.Kotlin.Enabled || cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("kotlin_version alone loaded as Enabled=%v version=%q, want true/2.4.21", cfg.Kotlin.Enabled, cfg.Kotlin.CompilerVersion)
	}

	// Explicit on + pin: on, as before.
	cfg, err = cycle4BLoadConfig(t, "kotlin: true\nkotlin_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.Kotlin.Enabled {
		t.Fatalf("kotlin: true + kotlin_version loaded as Enabled=false")
	}
}
