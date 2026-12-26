//go:build !windows

package commands

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// pidProbe checks whether a process exists, without delivering a
// signal. foreign means it exists but belongs to another user
// (signal 0 said EPERM). On Android that can never be an aixfy
// process, since aixfy always runs as the app user, so a foreign
// owner PID is a reused PID from a dead build.
func pidProbe(pid int) (alive, known, foreign bool) {
	if pid <= 0 {
		return false, true, false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, true, false
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return false, true, false
		}
		if errors.Is(err, syscall.EPERM) {
			return true, true, true
		}
		return false, false, false
	}
	return true, true, false
}

func pidLiveness(pid int) (alive, known bool) {
	alive, known, _ = pidProbe(pid)
	return alive, known
}

// procStart reads the process start time from /proc. It stays the
// same for the life of the process, so a lock naming a PID whose
// start time differs is a reused PID, not the build that wrote it.
// ok is false when /proc cannot answer (no procfs, or Android
// hiding another app's process). A zombie counts as dead.
func procStart(pid int) (start string, zombie, ok bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, false
	}
	// Field 2 (comm) is in parens and may hold spaces or parens,
	// so split after the last ')'. The rest starts at field 3,
	// which puts starttime (field 22) at index 19.
	rest := string(data)
	i := strings.LastIndex(rest, ")")
	if i < 0 {
		return "", false, false
	}
	fields := strings.Fields(rest[i+1:])
	if len(fields) <= 19 {
		return "", false, false
	}
	return fields[19], fields[0] == "Z", true
}

// procCmdline reads the process command line from /proc, with the
// NUL separators turned into spaces.
func procCmdline(pid int) (string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || len(data) == 0 {
		return "", false
	}
	return strings.ReplaceAll(string(data), "\x00", " "), true
}
