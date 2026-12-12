//go:build windows

package commands

import (
	"os"
	"syscall"
)

// daemonSysProcAttr detaches the daemon JVM from this CLI
// process so it outlives the build: DETACHED_PROCESS plus a new
// process group, no console window — the same flags the
// uninstall self-delete helper uses. The daemon still exits by
// itself on its idle timer.
func daemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{
		CreationFlags: detachedProcess | createNewProcessGroup | createNoWindow,
	}
}

// daemonProcessAlive reports whether pid is a live process, for
// breaking a crashed daemon-lock owner's lock (see
// compiler_daemon_lock.go). On Windows FindProcess opens a handle
// to the process and fails when no such process exists.
func daemonProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = proc.Release()
	return true
}
