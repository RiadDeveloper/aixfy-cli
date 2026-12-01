package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// errEscapesProject marks a resolved path that lands outside the
// project directory. Callers wrap it with the entry and the kind of
// file ("xml file", "app asset", ...) so the error names the file.
var errEscapesProject = errors.New("escapes the project directory")

// pathInsideDirFold reports whether path is dir itself or lives
// under it. With fold=true the comparison is case-insensitive,
// which is what a case-insensitive filesystem (Windows, macOS)
// needs: a resolved path that differs from the project directory
// only by case is still inside it, and a case-sensitive prefix
// check would wrongly cry "escapes" there (audit B2 F9). A plain
// prefix match is not enough — "/tmp/Proj2/..." must not count as
// inside "/tmp/Proj" — so the match requires the separator (or an
// exact match) after the directory.
func pathInsideDirFold(dir, path string, fold bool) bool {
	if fold {
		dir = strings.ToLower(dir)
		path = strings.ToLower(path)
	}
	// Clean both sides first: a path written with forward slashes
	// (as aixfy.yml entries usually are) must compare equal to
	// the same path with the OS separator — on Windows the
	// prefix check below uses `\`, so an uncleaned `/tmp/proj/...`
	// would never match its dir.
	dir = filepath.Clean(dir)
	path = filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, dir+string(os.PathSeparator))
}

// pathInsideDir is pathInsideDirFold with the fold decided by the
// OS: Windows and macOS have case-insensitive filesystems by
// default, Linux does not.
func pathInsideDir(dir, path string) bool {
	return pathInsideDirFold(dir, path, runtime.GOOS == "windows" || runtime.GOOS == "darwin")
}

// resolveInsideProject resolves abs through every symlink and
// verifies the result stays inside projectDir. Both sides are
// resolved first — the project directory itself may sit under a
// symlinked parent (e.g. /var -> /private/var on macOS), and
// comparing an unresolved project dir against a resolved target
// would wrongly report an escape. It returns the resolved path, or
// errEscapesProject (wrappable with errors.Is) when the target
// lands outside the project, or another error when the path cannot
// be resolved at all.
func resolveInsideProject(projectDir, abs string) (string, error) {
	projAbs, err := filepath.Abs(projectDir)
	if err != nil {
		return "", fmt.Errorf("cannot resolve the project directory: %v", err)
	}
	projAbs, err = filepath.EvalSymlinks(projAbs)
	if err != nil {
		return "", fmt.Errorf("cannot resolve the project directory: %v", err)
	}
	projAbs = filepath.Clean(projAbs)
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	resolved = filepath.Clean(resolved)
	if !pathInsideDir(projAbs, resolved) {
		return "", errEscapesProject
	}
	return resolved, nil
}
