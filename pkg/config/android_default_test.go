package config

import (
	"runtime"
	"testing"
)

// Android default resolver: on GOOS=android the default is Maven
// (pure Go, no JVM), while desktop keeps Gradle. This test pins
// the desktop half on Linux; the Android half is pinned by the
// cross-compiled build (GOOS=android go vet + the android binary
// smoke test) — a Linux test binary cannot observe GOOS=android.
func TestNewDefaultConfigResolverDefault(t *testing.T) {
	cfg := NewDefaultConfig()
	want := "gradle"
	if runtime.GOOS == "android" {
		want = "maven"
	}
	if cfg.Resolver != want {
		t.Fatalf("NewDefaultConfig().Resolver = %q, want %q (GOOS=%s)", cfg.Resolver, want, runtime.GOOS)
	}
}
