package resolver

import (
	"runtime"
	"testing"
)

// TestOsMatchesFamily pins Maven's <os><family> activation per OS:
// mac is its own family, NOT unix (real Maven behaviour — the old
// TestFix_ProfileOsActivation assumed a unix profile applied
// everywhere). osMatches reads runtime.GOOS directly, so a row can
// only execute on its own OS: rows for other OSes skip here and run
// on their OS in CI (macos-latest / windows-latest run go test).
func TestOsMatchesFamily(t *testing.T) {
	rows := []struct {
		goos   string
		family string
		want   bool
	}{
		{"darwin", "unix", false},
		{"darwin", "mac", true},
		{"linux", "unix", true},
		{"linux", "mac", false},
		{"linux", "windows", false},
		{"windows", "unix", false},
		{"windows", "windows", true},
	}
	for _, r := range rows {
		t.Run(r.goos+"+"+r.family, func(t *testing.T) {
			if r.goos != runtime.GOOS {
				t.Skipf("row is for GOOS=%s, running on %s", r.goos, runtime.GOOS)
			}
			if got := osMatches(&ProfileOS{Family: r.family}); got != r.want {
				t.Fatalf("osMatches(family=%q) on %s = %v, want %v", r.family, r.goos, got, r.want)
			}
		})
	}
}
