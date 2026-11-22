package config

import (
	"strings"
	"testing"
)

// Batch A5 (audit 2026-11-22, NDK + CLI slices): Validate
// regressions — a target_abis typo, a kotlin_version pin newer
// than the bundled engine, and the API-level caps.

// P2-1: a target_abis typo is rejected at load time with the known
// list named — it used to be silently ignored (the prebuilt path
// simply shipped nothing for it).
func TestBatchA5_TargetABIsTypoRejected(t *testing.T) {
	cfg := &Config{MinSDK: 21, Native: &NativeConfig{TargetABIs: []string{"arm64-v8a", "bogus-abi"}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "bogus-abi") {
		t.Fatalf("Validate(bogus-abi) = %v, want an error naming the typo", err)
	} else if !strings.Contains(err.Error(), "armeabi-v7a") || !strings.Contains(err.Error(), "x86_64") {
		t.Fatalf("Validate(bogus-abi) = %v, want the known ABI list named", err)
	}
	// Every known ABI still passes, including armeabi (prebuilt only).
	cfg.Native.TargetABIs = []string{"armeabi", "armeabi-v7a", "arm64-v8a", "x86_64"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate(all four known ABIs) = %v, want nil", err)
	}
	// Normalisation still applies: case/whitespace are folded
	// before the membership check.
	cfg.Native.TargetABIs = []string{" ARM64-V8A "}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate(\" ARM64-V8A \") = %v, want nil (normalised)", err)
	}
	if cfg.Native.TargetABIs[0] != "arm64-v8a" {
		t.Fatalf("target_abis was not normalised, got %q", cfg.Native.TargetABIs[0])
	}
}

// P2-4: a kotlin_version pin newer than the bundled engine
// (2.4.21) is rejected at load time with the reason named — it
// used to warn-and-clamp in the compiler driver, so a newer-only
// API failed later as an unresolved reference.
func TestBatchA5_KotlinPinNewerThanEngineRejected(t *testing.T) {
	for _, pin := range []string{"2.5.0", "2.4.22", "3.0.0"} {
		cfg := &Config{MinSDK: 21, KotlinVersion: pin}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), pin) {
			t.Fatalf("Validate(kotlin_version %s) = %v, want an error naming the pin", pin, err)
		} else if !strings.Contains(err.Error(), "2.4.21") {
			t.Fatalf("Validate(kotlin_version %s) = %v, want the bundled engine version named", pin, err)
		}
	}
	// The engine version itself, and anything older than it, pass.
	for _, pin := range []string{"2.4.21", "2.4.0", "2.0.0"} {
		cfg := &Config{MinSDK: 21, KotlinVersion: pin}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate(kotlin_version %s) = %v, want nil", pin, err)
		}
	}
	// The kotlin.compiler_version key is checked the same way.
	cfg := &Config{MinSDK: 21, Kotlin: KotlinConfig{Enabled: true, CompilerVersion: "2.5.0"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "2.5.0") {
		t.Fatalf("Validate(compiler_version 2.5.0) = %v, want an error naming the pin", err)
	}
}

// P2-12: the API-level caps are 37 (Android 17, stable June
// 2026) — the default stays 36, only the cap moves.
func TestBatchA5_APILevel37Accepted(t *testing.T) {
	cfg := &Config{MinSDK: 37, CompileSDK: 37, Native: &NativeConfig{Platform: 37}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate(API 37) = %v, want nil", err)
	}
	cfg = &Config{MinSDK: 38}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "1-37") {
		t.Fatalf("Validate(min_sdk 38) = %v, want an error naming the 1-37 range", err)
	}
	cfg = &Config{MinSDK: 21, CompileSDK: 38}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "1-37") {
		t.Fatalf("Validate(compile_sdk 38) = %v, want an error naming the 1-37 range", err)
	}
	cfg = &Config{MinSDK: 21, Native: &NativeConfig{Platform: 38}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "21-37") {
		t.Fatalf("Validate(native.platform 38) = %v, want an error naming the 21-37 range", err)
	}
}
