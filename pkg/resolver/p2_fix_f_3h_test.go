//go:build linux || darwin

package resolver

// P2 fix-F repro tests (2026-11-21, T5 3h+3i): osMatches derived
// everything from runtime.GOOS/GOARCH — arm64 never matched
// "aarch64", "Windows" never matched "Windows 10", and the OS
// version was always "" so a version-gated profile could never
// activate. NewJavaSystemProperties had the same gaps (OSName was
// the GOOS string, OSVersion "", JavaVersion only from JAVA_VERSION).
// These tests run on the machine they execute on: the version
// expectations are computed from the live OS version Maven
// reports (sw_vers on macOS, uname -r on Linux) here, not
// hardcoded.

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// testLiveOSVersion reads the OS version Maven reports, in the test
// itself, so the expectation does not depend on the code under
// test. That is the kernel release (uname -r) on Linux — but on
// macOS it is the product version from sw_vers (e.g. "26.2" for
// macOS Tahoe), NOT the Darwin kernel release from uname -r
// ("25.6.0" on the same machine): Maven's os.version is the
// product version there, and a profile asking for the kernel
// release must not match. Falls back to uname -r when sw_vers
// fails, mirroring mavenOSVersionFor.
func testLiveOSVersion(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "darwin" {
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				return v
			}
		}
	}
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		t.Skipf("uname unavailable: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestFixF_OsMatchesVersion(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("version detection under test runs on linux/darwin, not %s", runtime.GOOS)
	}
	rel := testLiveOSVersion(t)
	if rel == "" {
		t.Skip("empty kernel release")
	}
	// A prefix of the real version must match (Maven prefix rule).
	prefix := rel
	if i := strings.Index(rel, "-"); i > 0 {
		prefix = rel[:i]
	}
	if !osMatches(&ProfileOS{Version: prefix}) {
		t.Fatalf("osMatches(version=%q) = false, want true (live version is %q)", prefix, rel)
	}
	if osMatches(&ProfileOS{Version: "99.99"}) {
		t.Fatalf("osMatches(version=%q) = true, want false", "99.99")
	}
	// A profile gated on the live OS version must now activate —
	// before the fix profileActive refused every <os><version>
	// outright with a \"cannot be evaluated\" warning.
	act := &ProfileActivation{OS: &ProfileOS{Version: prefix}}
	if ok, why := profileActive(act, &Pom{}, ""); !ok {
		t.Fatalf("profileActive with <os><version>%s</version> = false (%q), want true", prefix, why)
	}
}

func TestFixF_OsArchAliases(t *testing.T) {
	// Pure alias checks: they must hold on every machine, and they
	// are what osMatches uses. Before the fix only amd64<->x86_64
	// was aliased; arm64<->aarch64 was missing.
	for _, tc := range []struct{ machine, want string }{
		{"arm64", "aarch64"},
		{"aarch64", "arm64"},
		{"amd64", "x86_64"},
		{"x86_64", "amd64"},
		{"386", "x86"},
	} {
		if !osArchMatches(tc.machine, tc.want) {
			t.Fatalf("osArchMatches(%q, %q) = false, want true", tc.machine, tc.want)
		}
	}
	if osArchMatches("amd64", "aarch64") {
		t.Fatalf("osArchMatches(amd64, aarch64) = true, want false")
	}
	// And the live machine's Maven arch spelling must match itself.
	if !osMatches(&ProfileOS{Arch: mavenOSArch()}) {
		t.Fatalf("osMatches(arch=%q) = false on this machine", mavenOSArch())
	}
}

func TestFixF_JavaSystemProperties(t *testing.T) {
	t.Setenv("JAVA_VERSION", "")
	t.Setenv("JAVA_HOME", "/opt/jdk-17.0.9")
	props := NewJavaSystemProperties()
	if props.OSName == "" || props.OSName == runtime.GOOS {
		t.Fatalf("OSName = %q, want the Maven OS name (e.g. Linux), not the GOOS string", props.OSName)
	}
	if props.OSVersion == "" {
		t.Fatalf("OSVersion is empty, want the detected OS version")
	}
	if props.OSArch == "" || props.OSArch == "arm64" {
		t.Fatalf("OSArch = %q, want the Maven arch spelling (arm64 must be aarch64)", props.OSArch)
	}
	// JavaVersion must come from the JAVA_HOME directory name when
	// JAVA_VERSION is unset (jdkVersionForActivation already knew
	// how; NewJavaSystemProperties ignored it).
	if props.JavaVersion != "17.0.9" {
		t.Fatalf("JavaVersion = %q, want %q from JAVA_HOME", props.JavaVersion, "17.0.9")
	}
}
