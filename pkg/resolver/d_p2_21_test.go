package resolver

import (
	"os/exec"
	"runtime"
	"testing"
)

// D-P2-21: on Android (GOOS=android) mavenOSName() fell through to
// the default branch and returned "android" — but Java on Android
// reports os.name "Linux" (Android runs on the Linux kernel), so a
// profile gated on <os><name>Linux</name> never activated, and
// ${os.name} interpolated to "android". The name — and the version,
// which Java reports as the kernel release — must match Java.
func TestDP2_21_AndroidReportsLinux(t *testing.T) {
	if got := mavenOSNameFor("android"); got != "Linux" {
		t.Errorf("mavenOSNameFor(android) = %q, want %q (Java on Android reports os.name Linux)", got, "Linux")
	}
	// Neighbours unchanged: the mapping is per-GOOS, not "everything
	// is Linux". On a real Windows machine mavenOSNameFor returns
	// "Windows 10"/"Windows 11" (from the build number); the bare
	// "Windows" only comes back when the version cannot be read —
	// so accept any of them here.
	cases := map[string][]string{
		"linux":   {"Linux"},
		"darwin":  {"Mac OS X"},
		"windows": {"Windows", "Windows 10", "Windows 11"},
	}
	for goos, wants := range cases {
		got := mavenOSNameFor(goos)
		ok := false
		for _, want := range wants {
			if got == want {
				ok = true
			}
		}
		if !ok {
			t.Errorf("mavenOSNameFor(%q) = %q, want one of %q", goos, got, wants)
		}
	}
	// os.version on Android is the kernel release (uname -r), like
	// Java's os.version there — never empty when uname works. On
	// Windows the code never runs uname at all (osinfo_windows.go
	// stubs unameRelease to "" — syscall.Uname does not exist
	// there), so there is nothing to assert on that host; and
	// where uname is not on PATH there is nothing to read either.
	if runtime.GOOS != "windows" {
		if _, err := exec.LookPath("uname"); err == nil {
			if got := mavenOSVersionFor("android"); got == "" {
				t.Errorf("mavenOSVersionFor(android) = empty, want the kernel release (Java's os.version on Android)")
			}
		}
	}
}
