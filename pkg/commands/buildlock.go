package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
				// Only remove the lock if it is still ours: a
				// stale-removal by another process (or a clean)
				// may have replaced it with a fresh lock since we
				// acquired it, and deleting that would let two
				// builds run at once. A missing file is already
				// gone, so Remove stays a no-op then.
				if cur, err := os.ReadFile(path); err == nil && string(cur) != content {
					return
				}
				_ = os.Remove(path)
			}, nil
		}
		if !os.IsExist(err) {
			return nil, fmt.Errorf("could not create build lock %s: %w", path, err)
		}
		stale, owner, seen := lockIsStale(path)
		if !stale {
			return nil, fmt.Errorf("another aixfy build or clean is already running (lock %s, owner PID %s); wait for it to finish, or delete %s if that process crashed", path, owner, path)
		}
		// Stale lock: re-read it immediately before removing, and
		// only remove the exact content just checked. Another
		// process may have replaced the stale lock with a fresh one
		// between the check and the remove — deleting that would
		// let two builds run at once. If the content changed, retry
		// the acquire (the next attempt re-checks staleness).
		if cur, err := os.ReadFile(path); err == nil && string(cur) != seen {
			continue
		}
		_ = os.Remove(path)
	}
	return nil, fmt.Errorf("could not acquire build lock %s: still held after removing a stale lock", path)
}

// lockIsStale reports whether the lock file at path is stale, and the
// owner's PID as recorded in it ("" when unreadable). It also returns
// the raw file content, so the caller can re-check that the file it
// is about to remove is still the stale one it just inspected.
// A provably dead owner is stale whatever the age; a provably live
// owner is never stale, however old the lock is. Only when liveness
// cannot be determined (a platform where neither signal 0 nor a
// native probe works) does the 24h age rule decide.
func lockIsStale(path string) (bool, string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", ""
	}
	content := string(data)
	lines := strings.Split(content, "\n")
	owner := strings.TrimSpace(lines[0])
	pid, _ := strconv.Atoi(owner)
	if pid > 0 {
		if alive, known := pidLiveness(pid); known {
			return !alive, owner, content
		}
	}
	if len(lines) > 1 {
		if ts, err := time.Parse(time.RFC3339, strings.TrimSpace(lines[1])); err == nil {
			if time.Since(ts) > staleLockAge {
				return true, owner, content
			}
		}
	}
	return false, owner, content
}
