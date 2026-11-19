//go:build !windows

package utils

import "syscall"

// neutralizeUmask sets the process umask to 0 and returns a function
// that restores the previous mask, so a test can compare extracted
// zip modes exactly. Unix only: syscall.Umask does not exist on
// Windows (see umask_windows_test.go for the no-op there).
func neutralizeUmask() func() {
	old := syscall.Umask(0)
	return func() { syscall.Umask(old) }
}
