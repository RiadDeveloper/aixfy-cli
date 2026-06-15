//go:build windows

package commands

import (
	"path/filepath"
	"syscall"
)

func getShortPath(path string) string {
	utf16Ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return path
	}

	buf := make([]uint16, 512)
	n, err := syscall.GetShortPathName(utf16Ptr, &buf[0], uint32(len(buf)))
	if err != nil {
		return path
	}
	if n > uint32(len(buf)) {
		buf = make([]uint16, n)
		n, err = syscall.GetShortPathName(utf16Ptr, &buf[0], uint32(len(buf)))
		if err != nil {
			return path
		}
	}

	return filepath.Clean(syscall.UTF16ToString(buf[:n]))
}
