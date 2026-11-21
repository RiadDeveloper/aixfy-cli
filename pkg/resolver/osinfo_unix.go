//go:build !windows

package resolver

import (
	"os/exec"
	"strings"
)

// windowsOSVersion on non-Windows platforms: no Windows version to
// report. (The real implementation lives in osinfo_windows.go.)
func windowsOSVersion() (major, minor, build uint32, ok bool) {
	return 0, 0, 0, false
}

// unameRelease returns the kernel release (uname -r), "" when
// unavailable. It shells out to uname: the stdlib syscall package
// has Uname on Linux but not on Darwin, and adding an x/sys
// dependency for one call is not worth a go.mod change. This runs
// at most a few times per build (profile activation, system
// properties), never in a hot loop.
func unameRelease() string {
	out, err := exec.Command("uname", "-r").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
