//go:build windows

package resolver

// windowsOSVersion reports the real Windows version via
// RtlGetVersion (ntdll): (major, minor, build, true). GetVersionEx
// lies without a manifest (it reports 6.2 for Windows 10/11), and
// the registry key is not reliable either; RtlGetVersion is the
// documented way to get the true build number. A build >= 22000 is
// Windows 11, below that Windows 10; major.minor is 10.0 on both.

import (
	"syscall"
	"unsafe"
)

type rtlOSVersionInfo struct {
	size     uint32
	major    uint32
	minor    uint32
	build    uint32
	platform uint32
	csd      [128]uint16
}

func windowsOSVersion() (major, minor, build uint32, ok bool) {
	ntdll := syscall.NewLazyDLL("ntdll.dll")
	proc := ntdll.NewProc("RtlGetVersion")
	var info rtlOSVersionInfo
	info.size = uint32(unsafe.Sizeof(info))
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(&info)))
	if r != 0 {
		return 0, 0, 0, false
	}
	return info.major, info.minor, info.build, true
}

// unameRelease is Unix only (syscall.Uname does not exist here);
// the darwin/linux branches of mavenOSVersion never run on
// Windows, but they still compile, so this stub must exist.
func unameRelease() string {
	return ""
}
