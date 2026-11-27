package resolver

// Maven-style OS detection for profile activation (<os><name/arch/
// version/family>) and for the Java system properties Maven exposes
// (os.name, os.arch, os.version).
//
// The old code derived everything from runtime.GOOS/GOARCH, which
// got three things wrong: GOARCH "arm64" never matched a profile
// asking for "aarch64" (Maven's name for the same architecture),
// GOOS "windows" never matched <os><name>Windows 10</name></os>,
// and the OS version was always "" so a version-gated profile
// could never activate. These helpers report what Maven would see
// on this machine, using only the standard library (no new
// dependencies, no go.mod change): uname on Unix, sw_vers on macOS,
// RtlGetVersion on Windows (osinfo_windows.go).

import (
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// mavenOSName is the OS name Maven reports: "Windows 10" or
// "Windows 11" on Windows (build >= 22000 is 11), "Mac OS X" on
// macOS, "Linux" on Linux — and "Linux" on Android too: Java on
// Android reports os.name "Linux" (D-P2-21), so a profile gated on
// Linux must activate there instead of seeing "android".
func mavenOSName() string {
	return mavenOSNameFor(runtime.GOOS)
}

// mavenOSNameFor maps a GOOS value to the OS name Maven reports.
func mavenOSNameFor(goos string) string {
	switch goos {
	case "windows":
		if _, _, build, ok := windowsOSVersion(); ok {
			if build >= 22000 {
				return "Windows 11"
			}
			return "Windows 10"
		}
		return "Windows"
	case "darwin":
		return "Mac OS X"
	case "linux", "android":
		return "Linux"
	default:
		return goos
	}
}

// mavenOSArch is the architecture name Maven reports: amd64, x86,
// aarch64, arm. runtime.GOARCH uses different spellings for two of
// them (arm64, 386).
func mavenOSArch() string {
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "386":
		return "x86"
	case "arm64":
		return "aarch64"
	case "arm":
		return "arm"
	default:
		return runtime.GOARCH
	}
}

// mavenOSVersion is the OS version Maven reports: "major.minor" on
// Windows (10.0 on both 10 and 11), the product version on macOS
// (sw_vers, e.g. "14.2"), the kernel release on Linux (uname -r,
// e.g. "6.8.0-31-generic") — and on Android the kernel release too
// (D-P2-21: that is what Java reports as os.version there). ""
// when it cannot be determined.
func mavenOSVersion() string {
	return mavenOSVersionFor(runtime.GOOS)
}

// mavenOSVersionFor maps a GOOS value to the OS version Maven reports.
func mavenOSVersionFor(goos string) string {
	switch goos {
	case "windows":
		if major, minor, _, ok := windowsOSVersion(); ok {
			return strconv.Itoa(int(major)) + "." + strconv.Itoa(int(minor))
		}
		return ""
	case "darwin":
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			if v := strings.TrimSpace(string(out)); v != "" {
				return v
			}
		}
		return unameRelease()
	case "linux", "android":
		return unameRelease()
	default:
		return ""
	}
}

// normalizeArch maps architecture spellings to one canonical name
// per architecture, so a profile asking for "aarch64" matches a
// machine Go calls "arm64" (and vice versa), same for amd64/x86_64
// and x86/i386/i686.
func normalizeArch(arch string) string {
	switch strings.ToLower(arch) {
	case "amd64", "x86_64", "x64":
		return "amd64"
	case "x86", "386", "i386", "i686":
		return "x86"
	case "aarch64", "arm64":
		return "aarch64"
	case "arm":
		return "arm"
	default:
		return strings.ToLower(arch)
	}
}

// osArchMatches reports whether a profile's <os><arch> value matches
// this machine's architecture, after normalising aliases, with
// Maven's prefix rule in both directions ("x86" matches "x86_64"
// used to, before normalisation folded it to amd64 — the prefix
// check keeps that working for unlisted spellings).
func osArchMatches(machineArch, want string) bool {
	arch := normalizeArch(machineArch)
	w := normalizeArch(want)
	return arch == w || strings.HasPrefix(arch, w) || strings.HasPrefix(w, arch)
}
