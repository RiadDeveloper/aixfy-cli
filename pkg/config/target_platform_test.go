package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// target_platform (decision round 2026-11-21, §9e): the builder the
// docs are written for. Valid values are appinventor, kodular,
// niotron and androidbuilder; anything else fails loudly at load
// time, and an absent or empty value means appinventor.
func TestTargetPlatformValid(t *testing.T) {
	for _, p := range ValidTargetPlatforms {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(cfgPath, []byte("target_platform: "+p+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(cfgPath)
		if err != nil {
			t.Errorf("target_platform %q must load, got: %v", p, err)
			continue
		}
		if cfg.TargetPlatform != p {
			t.Errorf("TargetPlatform = %q, want %q", cfg.TargetPlatform, p)
		}
	}
}

func TestTargetPlatformDefaultAndCase(t *testing.T) {
	// Absent key: the default.
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte("min_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.TargetPlatform != "appinventor" {
		t.Errorf("absent target_platform = %q, want appinventor", cfg.TargetPlatform)
	}

	// Mixed case is normalized, not rejected.
	p2 := filepath.Join(dir, "aixfy2.yml")
	if err := os.WriteFile(p2, []byte("target_platform: Kodular\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := LoadConfig(p2)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg2.TargetPlatform != "kodular" {
		t.Errorf("target_platform Kodular = %q, want kodular", cfg2.TargetPlatform)
	}
	if got := TargetPlatformDisplayName(cfg2.TargetPlatform); got != "Kodular" {
		t.Errorf("display name = %q, want Kodular", got)
	}
}

func TestTargetPlatformUnknownFailsLoudly(t *testing.T) {
	for _, bad := range []string{"kodularr", "mit", "app inventor", "thunkable"} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte("target_platform: "+bad+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Errorf("target_platform %q must fail loudly", bad)
		} else if !strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "appinventor") {
			t.Errorf("target_platform %q error must name the value and the allowed values, got: %v", bad, err)
		}
	}
}
