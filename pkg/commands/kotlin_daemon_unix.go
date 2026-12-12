//go:build !windows

package commands

import (
	"errors"
	"os"
	"syscall"
)

// daemonSysProcAttr detaches the daemon JVM from this CLI
// process so it outlives the build: a new session (Setsid), so
// the CLI exiting — or being killed — never takes the daemon
// with it. The daemon still exits by itself on its idle timer.
func daemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// daemonProcessAlive reports whether pid is a live process, for
// breaking a crashed daemon-lock owner's lock (see
// compiler_daemon_lock.go). Signal 0 probes existence without
// delivering a signal; EPERM means the process exists but is not
// ours to signal, which still counts as alive. A zombie counts
// as alive until reaped — the lock's stale bound covers that.
func daemonProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}
