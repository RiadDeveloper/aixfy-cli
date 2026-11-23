//go:build windows

package commands

import (
	"path/filepath"
	"sync"
	"syscall"
)

// shortPathNoopWarned records paths already warned about, so a
// long path handed to every javac/kotlinc/R8 invocation warns
// once per process instead of once per call.
var (
	shortPathNoopWarnedMu sync.Mutex
	shortPathNoopWarned   = map[string]bool{}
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

	shortened := filepath.Clean(syscall.UTF16ToString(buf[:n]))
	maybeWarnShortPathNoop(path, shortened)
	return shortened
}

// maybeWarnShortPathNoop warns (once per path, via the hook set by
// NewBuildCommand) when GetShortPathName left a long path
// unchanged: on volumes with 8.3 name creation disabled — the
// default on modern Windows 10/11 installs for the system drive,
// and common on fresh NTFS volumes — the MAX_PATH workaround
// silently does nothing, and the path then fails later inside
// javac with a path-too-long error and no aixfy warning at all.
// The warning names the path and suggests a shorter project
// location. A nil hook means no warning (e.g. a caller that never
// wired a logger); the shortening itself is unchanged.
func maybeWarnShortPathNoop(original, shortened string) {
	if warnShortPathNoop == nil || !shortPathNoopNeedsWarning(original, shortened) {
		return
	}
	shortPathNoopWarnedMu.Lock()
	defer shortPathNoopWarnedMu.Unlock()
	if shortPathNoopWarned[original] {
		return
	}
	shortPathNoopWarned[original] = true
	warnShortPathNoop(original)
}
