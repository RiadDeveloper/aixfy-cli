package resolver

import (
	"testing"
)

// P2-2 (audit 2026-11-23 cross-platform): NewJavaSystemProperties
// derived Maven user.home from $HOME first, which under Git
// Bash/MSYS2 on Windows is a Unix-style path (/c/Users/name) a
// JVM process cannot use. It now goes through resolveUserHome,
// which prefers %USERPROFILE% on Windows (exactly what
// os.UserHomeDir returns there). The GOOS parameter lets the
// Windows branch be exercised on Linux.
//
// Before: HOME=/c/Users/riad (+ USERPROFILE=C:\Users\riad) gave
// user.home=/c/Users/riad. After: C:\Users\riad.

func TestResolveUserHomeWindowsIgnoresMsysHome(t *testing.T) {
	t.Setenv("HOME", "/c/Users/riad")
	t.Setenv("USERPROFILE", `C:\Users\riad`)
	if got := resolveUserHome("windows"); got != `C:\Users\riad` {
		t.Fatalf("resolveUserHome(windows) with MSYS2 HOME = %q, want C:\\Users\\riad", got)
	}
}

func TestResolveUserHomeWindowsFallsBackWhenNoUserProfile(t *testing.T) {
	t.Setenv("HOME", "/c/Users/riad")
	t.Setenv("USERPROFILE", "")
	// No USERPROFILE: the env fallback (os.UserHomeDir, then
	// $HOME) is all there is — still a usable value, never empty.
	if got := resolveUserHome("windows"); got == "" {
		t.Fatal("resolveUserHome(windows) with no USERPROFILE must still return a home, got empty")
	}
}

func TestResolveUserHomeUnixUsesHome(t *testing.T) {
	t.Setenv("HOME", "/home/riad")
	t.Setenv("USERPROFILE", `C:\Users\riad`)
	if got := resolveUserHome("linux"); got != "/home/riad" {
		t.Fatalf("resolveUserHome(linux) = %q, want /home/riad", got)
	}
}

func TestNewJavaSystemPropertiesUserHomeOnLinux(t *testing.T) {
	// Wiring check: on Linux the property still comes from $HOME
	// (unchanged behaviour — the fix only changes Windows).
	// The parameterised form is used so the Linux branch is
	// exercised on any host: the plain constructor reads
	// runtime.GOOS, so on Windows it legitimately returns the
	// runner's USERPROFILE instead of $HOME.
	t.Setenv("HOME", "/home/riad")
	props := NewJavaSystemPropertiesFor("linux")
	if props.UserHome != "/home/riad" {
		t.Fatalf("NewJavaSystemPropertiesFor(linux).UserHome = %q, want /home/riad", props.UserHome)
	}
	if got := props.GetProperty("user.home"); got != "/home/riad" {
		t.Fatalf("GetProperty(user.home) = %q, want /home/riad", got)
	}
}
