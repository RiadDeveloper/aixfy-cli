//go:build !windows

package commands

import (
	"errors"
	"os"
	"syscall"
)

// pidLiveness probes whether a process exists, without delivering a
// signal. It returns (alive, known): known is false when the platform
// cannot answer (signal 0 unsupported), in which case the caller must
// not treat the process as dead — the 24h age rule in lockIsStale
// still reaps locks from crashed holders. Only "no such process"
// proves death.
func pidLiveness(pid int) (alive, known bool) {
	if pid <= 0 {
		return false, true
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, true
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		// Go reports a finished process as os.ErrProcessDone (the
		// raw errno surfaces as ESRCH on Unix): either proves death.
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return false, true
		}
		return false, false
	}
	return true, true
}
