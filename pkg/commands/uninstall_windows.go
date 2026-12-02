//go:build windows

package commands

import (
	"context"
	"errors"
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
//
// It also strips the shell rc PATH lines install.sh writes under
// Git Bash (~/.bashrc, ~/.bash_profile, ~/.zshrc, fish's
// config.fish, plus the ZDOTDIR .zshrc — see uninstallRcFiles):
// the registry Path is not the whole story on Windows, and those
// lines were never cleaned here before.
func removeInstallDirFromPath(installRoot string) error {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, rc := range uninstallRcFiles(home) {
			if err := stripInstallerPathLines(rc, installRoot); err != nil {
				return err
			}
		}
	}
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
// and the (then empty) root after this process exits. Every entry
// is attempted even when an earlier one fails: a single locked
// entry (AV scan, open editor, concurrent build) must not stop
// the rest, and must not stop the helper — the helper's rmdir /s
// /q was designed exactly for locked files and retries them.
// It reports (selfDeleteScheduled, err): scheduled is true when
// the helper was spawned, meaning the root is NOT gone yet; err
// joins the entries that could not be removed here (the helper
// retries those) plus, when the helper itself could not be
// scheduled, that failure — in which case scheduled is false and
// the entries really are leftovers.
func removeInstallRoot(installRoot, exePath string) (bool, error) {
	entries, err := os.ReadDir(installRoot)
	if err != nil {
		return false, err
	}
	exeName := filepath.Base(exePath)
	var errs []error
	for _, e := range entries {
		if strings.EqualFold(e.Name(), exeName) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(installRoot, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
		}
	}
	if err := scheduleSelfDelete(exePath, installRoot); err != nil {
		errs = append(errs, err)
		return false, errors.Join(errs...)
	}
	if len(errs) > 0 {
		return true, errors.Join(errs...)
	}
	return true, nil
}

// selfDeleteCmd builds the detached cmd that deletes the running
// binary and the install root after this process exits (see
// selfDeleteCmdLine). The command line is passed verbatim through
// SysProcAttr.CmdLine — and it must be: exec.Command("cmd",
// "/C", cmdLine) re-quotes the argument with EscapeArg, which
// turns each inner " into \" — and cmd.exe has no backslash
// escape, so it reads the backslash as a literal and the quote
// as a toggle, mangling every quoted path. That was the real
// cause of the CI run 46821197289 failures: the helper ran with
// mangled paths, `if not exist` on them was trivially true, and
// it exited 0 on the first attempt having deleted nothing —
// while the root survived the 30 s wait. The os/exec docs name
// cmd.exe as exactly the case for SysProcAttr.CmdLine ("you can
// do the quoting yourself and provide the full command line in
// SysProcAttr.CmdLine, leaving Args empty"); when CmdLine is
// non-empty CreateProcess uses it verbatim instead of building
// one from argv.
func selfDeleteCmd(exePath, installRoot string) (*exec.Cmd, error) {
	logPath := filepath.Join(installRoot, selfDeleteLogName)
	cmdLine, err := selfDeleteCmdLine(exePath, installRoot, logPath)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("cmd", "/C")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       "cmd /C " + cmdLine,
		CreationFlags: detachedProcess | createNewProcessGroup,
	}
	return cmd, nil
}

// scheduleSelfDelete spawns a detached cmd that waits ~2 seconds
// (long enough for this process to exit), then deletes the
// running binary and the install root, retrying for a while —
// see selfDeleteCmdLine. Detached, so it outlives this process;
// it shows no window.
func scheduleSelfDelete(exePath, installRoot string) error {
	cmd, err := selfDeleteCmd(exePath, installRoot)
	if err != nil {
		return fmt.Errorf("could not schedule removal of the running binary %s: %v — delete %s by hand after this exits", exePath, err, exePath)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("could not schedule removal of the running binary %s: %v — delete %s by hand after this exits", exePath, err, exePath)
	}
	return nil
}

// gradleStopCmdLine builds the exact command line runGradleStop
// hands to cmd.exe: `call` keeps the batch file's exit code as
// cmd's, so a failed --stop still reports as one. Kept separate
// from the exec call so tests can pin the invocation (script,
// args, quoting) without running a batch file.
func gradleStopCmdLine(script, gradleHome string) (string, error) {
	qScript, err := quoteCmdArg(script)
	if err != nil {
		return "", err
	}
	qHome, err := quoteCmdArg(gradleHome)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`call %s --gradle-user-home %s --stop`, qScript, qHome), nil
}

// gradleStopCmd builds the cmd that runs one Gradle
// distribution's --stop (see gradleStopCmdLine). Same verbatim
// SysProcAttr.CmdLine as selfDeleteCmd, for the same reason:
// exec.Command("cmd", "/C", cmdLine) would re-quote the
// hand-built line and mangle the quoted paths, so the
// daemon-stop silently did nothing on Windows — the a0f37c9
// daemon-stop fix was likely broken in production there too.
func gradleStopCmd(ctx context.Context, script, gradleHome string, env []string) (*exec.Cmd, error) {
	cmdLine, err := gradleStopCmdLine(script, gradleHome)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "cmd", "/C")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: "cmd /C " + cmdLine}
	cmd.Env = env
	return cmd, nil
}

// runGradleStop runs one extracted Gradle distribution's --stop
// for the given Gradle user home. Windows: gradle.bat runs
// through cmd.exe, and Go's own quoting (syscall.EscapeArg)
// only handles spaces and quotes — a path with % & ^ would be
// expanded or split by cmd — so the command line is built by
// hand with quoteCmdArg (see uninstall.go) and handed to cmd.exe
// verbatim through SysProcAttr.CmdLine (see gradleStopCmd).
// `call` keeps the batch file's exit code as cmd's, so a failed
// --stop still reports as one.
func runGradleStop(ctx context.Context, script, gradleHome string, env []string) ([]byte, error) {
	cmd, err := gradleStopCmd(ctx, script, gradleHome, env)
	if err != nil {
		return nil, err
	}
	return cmd.CombinedOutput()
}
