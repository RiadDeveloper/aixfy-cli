//go:build windows

package utils

// neutralizeUmask is a no-op on Windows: there is no process umask
// and no Unix permission bits, so there is nothing to neutralize.
// (The Unix implementation lives in umask_unix_test.go.)
func neutralizeUmask() func() { return func() {} }
