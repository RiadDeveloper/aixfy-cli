package resolver

import "testing"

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
	// is Linux".
	cases := map[string]string{
		"linux":   "Linux",
		"darwin":  "Mac OS X",
		"windows": "Windows",
	}
	for goos, want := range cases {
		if got := mavenOSNameFor(goos); got != want {
			t.Errorf("mavenOSNameFor(%q) = %q, want %q", goos, got, want)
		}
	}
	// os.version on Android is the kernel release (uname -r), like
	// Java's os.version there — never empty when uname works.
	if got := mavenOSVersionFor("android"); got == "" {
		t.Errorf("mavenOSVersionFor(android) = empty, want the kernel release (Java's os.version on Android)")
	}
}
