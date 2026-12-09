//go:build !windows

package commands

import "syscall"

// daemonSysProcAttr detaches the daemon JVM from this CLI
// process so it outlives the build: a new session (Setsid), so
// the CLI exiting — or being killed — never takes the daemon
// with it. The daemon still exits by itself on its idle timer.
func daemonSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}
