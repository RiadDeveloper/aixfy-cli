//go:build windows

package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// The Win32 constants below are stable ABI values; the stdlib
// syscall package does not export them, and defining them here
// avoids pulling in golang.org/x/sys as a direct dependency.
const (
	hkeyCurrentUser       = 0x80000001
	keyRead               = 0x20019
	keySetValue           = 0x0002
	regSZ                 = 1
	regExpandSZ           = 2
	hwndBroadcast         = 0xFFFF
	wmSettingchange       = 0x001A
	smtoAbortifhung       = 0x0002
	detachedProcess       = 0x00000008
	createNewProcessGroup = 0x00000200
)

var (
	advapi32                = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW       = advapi32.NewProc("RegOpenKeyExW")
	procRegQueryValueExW    = advapi32.NewProc("RegQueryValueExW")
	procRegSetValueExW      = advapi32.NewProc("RegSetValueExW")
	procRegCloseKey         = advapi32.NewProc("RegCloseKey")
	user32                  = syscall.NewLazyDLL("user32.dll")
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
)

// removeInstallDirFromPath drops the install root from the USER
// Path (HKCU\Environment — never the machine PATH, no admin),
// the same entry install.ps1 appends. A missing value, or an
// entry that is not there, is a no-op, not an error.
func removeInstallDirFromPath(installRoot string) error {
	subKey, err := syscall.UTF16PtrFromString(`Environment`)
	if err != nil {
		return err
	}
	valueName, err := syscall.UTF16PtrFromString("Path")
	if err != nil {
		return err
	}
	var hKey syscall.Handle
	ret, _, _ := procRegOpenKeyExW.Call(
		uintptr(hkeyCurrentUser),
		uintptr(unsafe.Pointer(subKey)),
		0,
		uintptr(keyRead|keySetValue),
		uintptr(unsafe.Pointer(&hKey)),
	)
	if ret != 0 {
		// No Environment key at all: nothing to remove.
		return nil
	}
	defer procRegCloseKey.Call(uintptr(hKey))

	var valueType uint32
	var size uint32
	ret, _, _ = procRegQueryValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&valueType)),
		0,
		uintptr(unsafe.Pointer(&size)),
	)
	if ret != 0 {
		// No Path value: nothing to remove.
		return nil
	}
	if valueType != regSZ && valueType != regExpandSZ {
		return fmt.Errorf("user Path has unexpected type %d, leaving it alone", valueType)
	}
	buf := make([]uint16, size/2+1)
	ret, _, _ = procRegQueryValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(unsafe.Pointer(&valueType)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if ret != 0 {
		return fmt.Errorf("could not read user Path (error %d)", ret)
	}
	oldPath := syscall.UTF16ToString(buf)
	newPath := filterPathSegments(oldPath, installRoot)
	if newPath == oldPath {
		return nil
	}
	utf16, err := syscall.UTF16FromString(newPath)
	if err != nil {
		return err
	}
	ret, _, _ = procRegSetValueExW.Call(
		uintptr(hKey),
		uintptr(unsafe.Pointer(valueName)),
		0,
		uintptr(valueType),
		uintptr(unsafe.Pointer(&utf16[0])),
		uintptr(len(utf16)*2),
	)
	if ret != 0 {
		return fmt.Errorf("could not update user Path (error %d)", ret)
	}
	// Best effort: tell open windows the environment changed, the
	// way install.ps1 does. New terminals read the registry fresh
	// either way, so a failed broadcast is not an error.
	broadcastEnvironmentChange()
	return nil
}

func broadcastEnvironmentChange() {
	msg, err := syscall.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	var result uintptr
	procSendMessageTimeoutW.Call(
		uintptr(hwndBroadcast),
		uintptr(wmSettingchange),
		0,
		uintptr(unsafe.Pointer(msg)),
		uintptr(smtoAbortifhung),
		5000,
		uintptr(unsafe.Pointer(&result)),
	)
}

// removeInstallRoot deletes every entry of the install root
// except the running binary — Windows cannot delete a running
// exe — and schedules a detached helper that deletes the binary
// and the (then empty) root after this process exits.
func removeInstallRoot(installRoot, exePath string) error {
	entries, err := os.ReadDir(installRoot)
	if err != nil {
		return err
	}
	exeName := filepath.Base(exePath)
	for _, e := range entries {
		if strings.EqualFold(e.Name(), exeName) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(installRoot, e.Name())); err != nil {
			return err
		}
	}
	return scheduleSelfDelete(exePath, installRoot)
}

// scheduleSelfDelete spawns a detached cmd that waits ~2 seconds
// (long enough for this process to exit), then deletes the
// running binary and the install root. Detached, so it outlives
// this process; it shows no window.
func scheduleSelfDelete(exePath, installRoot string) error {
	if strings.Contains(exePath, `"`) || strings.Contains(installRoot, `"`) {
		return fmt.Errorf("could not schedule removal of the running binary %s: the path contains a quote — delete %s by hand after this exits", exePath, exePath)
	}
	// rmdir /s /q on the root as well: anything the removal above
	// could not delete (a file locked by another process) goes
	// with it once the lock clears — the root is being removed
	// wholesale either way.
	cmdLine := fmt.Sprintf(`ping -n 3 127.0.0.1>nul & del /f /q "%s" & rmdir /s /q "%s"`, exePath, installRoot)
	cmd := exec.Command("cmd", "/C", cmdLine)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: detachedProcess | createNewProcessGroup,
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not schedule removal of the running binary %s: %v — delete %s by hand after this exits", exePath, err, exePath)
	}
	return nil
}
