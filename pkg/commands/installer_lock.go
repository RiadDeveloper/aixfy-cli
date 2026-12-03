package commands

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// installerLockHeld reports whether the installer's lock next to
// installRoot (<root>.lock, a directory holding the owner's pid)
// is held by a live install, and the owner's pid when one was
// recorded. It mirrors the Go pid-lock rules (buildlock.go) that
// the shell installers mirror too (C5-M1):
//   - a pid file with a live pid holds the lock — unless the lock
//     dir is older than liveLockMaxAge (7 d), when the pid is a
//     recycled one from a crashed install, not a running one;
//   - a missing, empty, or unparseable pid file holds the lock
//     while the lock dir is younger than staleLockGrace (10 s):
//     the holder mkdir'd the dir but has not written its pid
//     yet, and the create and the write are separate steps;
//   - anything else (dead pid, old empty lock) is stale.
//
// A lock whose liveness cannot be probed is held: failing open
// would let an uninstall delete a tree an install is writing.
func installerLockHeld(installRoot string) (bool, string) {
	lockDir := installRoot + ".lock"
	fi, err := os.Stat(lockDir)
	if err != nil || !fi.IsDir() {
		return false, ""
	}
	age := time.Since(fi.ModTime())
	data, err := os.ReadFile(filepath.Join(lockDir, "pid"))
	if err != nil {
		// No pid file at all: held while the dir is fresh (the
		// holder has not written yet), stale once it is old.
		return age < staleLockGrace, ""
	}
	owner := ""
	if lines := strings.Split(string(data), "\n"); len(lines) > 0 {
		owner = strings.TrimSpace(lines[0])
	}
	pid, pidErr := strconv.Atoi(owner)
	if pidErr != nil || pid <= 0 {
		// Empty or unparseable pid: same grace as a missing one.
		return age < staleLockGrace, owner
	}
	alive, known := pidLiveness(pid)
	if !known {
		return true, owner
	}
	if alive && age > liveLockMaxAge {
		return false, owner
	}
	return alive, owner
}
