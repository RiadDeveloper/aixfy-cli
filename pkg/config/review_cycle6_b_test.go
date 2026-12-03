package config

import (
	"fmt"
	"strings"
	"testing"
)

// Review loop 2026-12-03, cycle 6, area B (create / sync / deps /
// IDE / NDK / locks): one targeted test per finding, each failing
// before its fix and passing after.

// B6-L3 (load-time half): an empty segment in an `excludes:` entry
// matches nothing under Maven but would widen to a whole group or
// module under Gradle, so it must fail at load time on both
// resolvers, naming the entry.
func TestCycle6B_ExcludesEmptySegmentRejectedAtLoad(t *testing.T) {
	for _, bad := range []string{"com.example:", ":foo:1.0", "com.example::1.0", "com.example:foo:", ""} {
		for _, resolver := range []string{"gradle", "maven"} {
			yml := fmt.Sprintf("resolver: %s\nexcludes:\n  - %q\n", resolver, bad)
			if _, err := cycle4BLoadConfig(t, yml); err == nil {
				t.Fatalf("LoadConfig(%s excludes %q) succeeded, want a loud error (an empty segment matches nothing under Maven)", resolver, bad)
			} else if !strings.Contains(err.Error(), bad) && bad != "" {
				t.Fatalf("LoadConfig(%s excludes %q) error = %v, want it to name the entry", resolver, bad, err)
			}
		}
	}

	// Controls: a versioned entry is a real Maven exclusion and
	// still loads (only the Gradle render rejects it, B6-M1), and
	// the unversioned forms load on both resolvers.
	for _, good := range []string{"com.example:foo:1.0", "com.example:foo", "com.example"} {
		if _, err := cycle4BLoadConfig(t, fmt.Sprintf("excludes:\n  - %q\n", good)); err != nil {
			t.Fatalf("LoadConfig(excludes %q) = error %v, want it to load", good, err)
		}
	}
}

// B6-L4: `kotlin_version:` silently overwrote an explicit
// `kotlin.compiler_version:` when both were set — the map value was
// discarded without a word. Two different author-chosen versions
// must fail loudly, naming both.
func TestCycle6B_KotlinPinConflictsWithMapVersion(t *testing.T) {
	_, err := cycle4BLoadConfig(t, "kotlin:\n  compiler_version: '2.4.0'\nkotlin_version: '2.4.21'\n")
	if err == nil {
		t.Fatal("kotlin_version 2.4.21 + kotlin.compiler_version 2.4.0 loaded, want a loud conflict error")
	}
	if !strings.Contains(err.Error(), "2.4.21") || !strings.Contains(err.Error(), "2.4.0") {
		t.Fatalf("conflict error = %v, want it to name both versions", err)
	}
	if !strings.Contains(err.Error(), "kotlin_version") || !strings.Contains(err.Error(), "compiler_version") {
		t.Fatalf("conflict error = %v, want it to name both keys", err)
	}

	// Equal values are the same version twice: loads fine.
	cfg, err := cycle4BLoadConfig(t, "kotlin:\n  compiler_version: '2.4.21'\nkotlin_version: '2.4.21'\n")
	if err != nil {
		t.Fatalf("equal pin + map version failed to load: %v", err)
	}
	if cfg.Kotlin.CompilerVersion != "2.4.21" {
		t.Fatalf("equal pin + map version loaded as CompilerVersion=%q, want 2.4.21", cfg.Kotlin.CompilerVersion)
	}

	// Map version alone (no pin) still loads, and a pin alone
	// still implies Kotlin-on (B5-M1).
	cfg, err = cycle4BLoadConfig(t, "kotlin:\n  compiler_version: '2.4.0'\n")
	if err != nil {
		t.Fatalf("map version alone failed to load: %v", err)
	}
	if cfg.Kotlin.CompilerVersion != "2.4.0" {
		t.Fatalf("map version alone loaded as CompilerVersion=%q, want 2.4.0", cfg.Kotlin.CompilerVersion)
	}
}
