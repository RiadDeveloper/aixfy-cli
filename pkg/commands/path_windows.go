//go:build windows

package commands

import (
	"os"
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

// getLongPath expands 8.3 short names to the long form
// (GetLongPathName), the inverse of getShortPath: a PATH entry
// recorded in short form must still match the long install root
// when uninstall filters it out. A path the API cannot expand
// (missing, or a component that was never shortened) comes back
// unchanged — expansion is best-effort, never an error.
//
// GetLongPathName fails outright on a nonexistent path, so a path
// whose last components were never created (an install dir not
// yet on disk, a dir the test never made) would come back
// entirely unexpanded — and a Rel against the expanded home then
// starts with "..\", blocking the $HOME form in installerPathLine.
// Expand the longest existing prefix instead and re-append the
// rest unchanged. Relative paths keep the old whole-path call:
// expanding a relative prefix would silently absolutise it.
func getLongPath(path string) string {
	if !filepath.IsAbs(path) {
		return getLongPathWhole(path)
	}
	path = filepath.Clean(path)
	var rest []string
	cur := path
	for {
		if _, err := os.Stat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return getLongPathWhole(path)
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
	expanded := getLongPathWhole(cur)
	if len(rest) == 0 {
		return expanded
	}
	return filepath.Join(append([]string{expanded}, rest...)...)
}

// getLongPathWhole is the raw GetLongPathName call over the whole
// path: a path the API cannot expand comes back unchanged.
func getLongPathWhole(path string) string {
	utf16Ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return path
	}

	buf := make([]uint16, 512)
	n, err := syscall.GetLongPathName(utf16Ptr, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 {
		return path
	}
	if n > uint32(len(buf)) {
		buf = make([]uint16, n)
		n, err = syscall.GetLongPathName(utf16Ptr, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 {
			return path
		}
	}

	return filepath.Clean(syscall.UTF16ToString(buf[:n]))
}

// maybeWarnLongSourcePath warns (once per path, via the hook set
// by NewBuildCommand) when a source file shortPaths leaves
// unshortened is long enough to risk MAX_PATH failures. Source
// files never go through getShortPath — shortening would break
// their extension — so without this call the warning in
// maybeWarnShortPathNoop would never fire for them at all, and a
// >200-char source path would fail inside javac with no aixfy
// guidance. The length check is the same one
// shortPathNoopNeedsWarning applies to an unshortened path
// (original == shortened), so the threshold and the once-per-path
// dedup stay in one place.
func maybeWarnLongSourcePath(path string) {
	maybeWarnShortPathNoop(path, path)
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
