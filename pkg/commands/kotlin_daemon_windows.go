//go:build windows

package commands

import "syscall"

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
