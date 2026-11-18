package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"aixfy/pkg/services"
)

// Cross-process build lock (P2-20).
//
// `aixfy build` and `aixfy clean` touch the same per-project state
// (.AIXFY/build, out/), so two of them running at once race on the
// same dirs and .aix file. The lock is a file in the project's .AIXFY
// directory holding the owner's PID and a timestamp:
//
//	.AIXFY/build.lock	"<pid>\n<rfc3339 timestamp>\n"
//
// Acquire uses O_CREATE|O_EXCL, so exactly one process wins. A lock
// whose owner is dead (or whose timestamp is older than 24h, which
// covers platforms where liveness cannot be probed) is stale and is
// removed before retrying. If the lock is held by a live process the
// command fails with a clear error instead of waiting — builds are
// short, and silently queueing behind an unknown build hides what is
// happening.
//
// The lock is held for the whole build/clean (defer the returned
// release function) and removed on release. `aixfy clean` deletes the
// .AIXFY contents but skips build.lock itself; release removes it.

const buildLockFileName = "build.lock"

// staleLockAge is how old a lock must be to count as stale on age
// alone (when the owner's liveness cannot be determined).
const staleLockAge = 24 * time.Hour

// acquireBuildLock takes the exclusive build lock for the project fs
// points at. It returns a release function (safe to call twice) or an
// error when another live build/clean holds the lock.
func acquireBuildLock(fs *services.FileService) (func(), error) {
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("could not create %s for the build lock: %w", dir, err)
	}
	path := filepath.Join(dir, buildLockFileName)
	content := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			_, _ = f.WriteString(content)
			_ = f.Close()
			released := false
			return func() {
				if released {
					return
				}
				released = true
				// Only remove our own lock: another process may have
				// taken it after we released... (release is called
				// once, at the end of our run, so the file is still
				// ours unless clean deleted .AIXFY under us — in
				// which case it is already gone and Remove is a
				// no-op.)
				_ = os.Remove(path)
			}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("could not create build lock %s: %w", path, err)
		}
		stale, owner := lockIsStale(path)
		if !stale {
			return nil, fmt.Errorf("another aixfy build or clean is already running (lock %s, owner PID %s); wait for it to finish, or delete %s if that process crashed", path, owner, path)
		}
		// Stale lock: remove it and retry once.
		_ = os.Remove(path)
	}
	return nil, fmt.Errorf("could not acquire build lock %s: still held after removing a stale lock", path)
}

// lockIsStale reports whether the lock file at path is stale, and the
// owner's PID as recorded in it ("" when unreadable). A provably dead
// owner is stale whatever the age; a provably live owner is never
// stale, however old the lock is. Only when liveness cannot be
// determined (a platform where signal 0 is not supported) does the
// 24h age rule decide.
func lockIsStale(path string) (bool, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, ""
	}
	lines := strings.Split(string(data), "\n")
	owner := strings.TrimSpace(lines[0])
	pid, _ := strconv.Atoi(owner)
	if pid > 0 {
		if alive, known := pidLiveness(pid); known {
			return !alive, owner
		}
	}
	if len(lines) > 1 {
		if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(lines[1])); err == nil {
			if time.Since(ts) > staleLockAge {
				return true, owner
			}
		}
	}
	return false, owner
}

// pidLiveness probes whether a process exists, without delivering a
// signal. It returns (alive, known): known is false when the platform
// cannot answer (signal 0 unsupported), in which case the caller must
// not treat the process as dead — the 24h age rule in lockIsStale
// still reaps locks from crashed holders. Only "no such process"
// proves death.
func pidLiveness(pid int) (alive, known bool) {
	if pid <= 0 {
		return false, true
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false, true
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		// Go reports a finished process as os.ErrProcessDone (the
		// raw errno surfaces as ESRCH on Unix): either proves death.
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return false, true
		}
		return false, false
	}
	return true, true
}
