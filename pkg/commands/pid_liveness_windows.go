//go:build windows

package commands

import (
	"errors"
	"syscall"
)

// pidLiveness probes whether a process exists on Windows, via
// OpenProcess + GetExitCodeProcess. Signal 0 cannot be used here:
// Go's os.Process.Signal on Windows only implements Kill and returns
// syscall.EWINDOWS for every other signal, so a signal-0 probe
// reports every live process as "unknown" — and the caller then
// falls back to the 24h age rule, which reaps a live owner's lock
// (that is what TestBuildLockLiveNotRemoved caught on
// windows-latest: a 25h-old lock owned by the live test process was
// treated as stale). The two Win32 constants below are stable ABI
// values; the stdlib syscall package does not export them, and
// defining them here avoids pulling in golang.org/x/sys as a direct
// dependency for two numbers.
// pidProbe is pidLiveness plus a foreign flag. Windows cannot
// tell a reused PID from the real owner this way, so foreign is
// always false and the age rule in lockIsStale covers reuse.
func pidProbe(pid int) (alive, known, foreign bool) {
	alive, known = pidLiveness(pid)
	return alive, known, false
}

// procStart has no Windows equivalent here; locks written on
// Windows carry no start time and rely on the age rule.
func procStart(pid int) (start string, zombie, ok bool) {
	return "", false, false
}

func procCmdline(pid int) (string, bool) {
	return "", false
}

func pidLiveness(pid int) (alive, known bool) {
	if pid <= 0 {
		return false, true
	}
	const (
		processQueryLimitedInformation = 0x1000
		stillActive                    = 259
	)
	h, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		if errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			// The process exists but we cannot open it (e.g. a
			// protected process owned by someone else).
			return true, true
		}
		// No such process (ERROR_INVALID_PARAMETER for a dead PID).
		return false, true
	}
	defer syscall.CloseHandle(h)
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false, false
	}
	return code == stillActive, true
}
