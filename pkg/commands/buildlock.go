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
// removed before retrying. A live owner holds the lock, but only up
// to liveLockMaxAge: PIDs are reused, so a lock older than any build
// could run is a stale lock whose PID was recycled, not a running
// build. A lock with neither a parseable PID nor a
// parseable timestamp was never fully written — the owner was killed
// between the create and the write, or the write tore — so it is
// stale too, except for a FRESH empty file (B2-L11): the create and
// the write are separate steps, so an empty file younger than
// staleLockGrace may be a lock whose owner has not written yet, and
// is treated as held until the grace passes. If the lock is
// held by a live process the command fails with a clear error instead
// of waiting — builds are short, and silently queueing behind an
// unknown build hides what is happening.
//
// The lock is held for the whole build/clean (defer the returned
// release function) and removed on release. `aixfy clean` deletes the
// .AIXFY contents but skips build.lock itself; release removes it.

const buildLockFileName = "build.lock"

// buildLockAttempts is how many times acquireBuildLock tries to
// create the lock file. Each attempt either wins the create, finds a
// live holder (fail), finds a stale lock whose content changed since
// the check (retry), or removes a stale lock (retry). Two attempts
// were not enough: a stale lock removed on the 2nd attempt never got
// a 3rd create attempt, so a contended acquire failed even though
// the lock was already gone.
const buildLockAttempts = 3

// staleLockAge is how old a lock must be to count as stale on age
// alone (when the owner's liveness cannot be determined).
const staleLockAge = 24 * time.Hour

// liveLockMaxAge bounds how long a lock held by a provably live
// owner is trusted. PIDs are reused (Windows reuses them aggressively
// on a busy machine), so a lock left by a crashed build whose PID was
// since recycled would otherwise be treated as held forever. No real
// build holds the lock for days — builds are short, and the 24h rule
// already treats anything older than a day as stale when liveness
// cannot be probed — so a live-owned lock older than a week is a
// recycled PID, not a running build. The bound must stay well above
// the 25h-old live lock TestBuildLockLiveNotRemoved pins as held.
const liveLockMaxAge = 7 * 24 * time.Hour

// staleLockGrace is how long an EMPTY lock file is treated as held
// (B2-L11). The owner creates the file (O_CREATE|O_EXCL) and then
// writes "PID\ntimestamp\n" as a separate step, so a second process
// whose create fails in between reads a still-empty file —
// indistinguishable from a torn write left by a killed owner. The
// old rule called every timestamp-less file stale at once, so the
// second process removed the fresh lock, the first process's write
// landed on an unlinked inode, and both believed they held the
// lock. An empty file younger than this grace is therefore held,
// not stale; a genuinely torn lock is still cleared, just seconds
// later. The window only covers the empty shape: a non-empty file
// with no timestamp can only be a partial write, and a writer is
// only ever part-way through its single WriteString when it was
// killed, so those stay immediately stale.
const staleLockGrace = 10 * time.Second

// acquireBuildLock takes the exclusive build lock for the project fs
// points at. It returns a release function (safe to call twice) or an
// error when another live build/clean holds the lock.
func acquireBuildLock(fs *services.FileService) (func(), error) {
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, fmt.Errorf("could not create %s for the build lock: %w", dir, err)
	}
	// B4-L6/B4-L7: register this build globally BEFORE probing for
	// a running clean or upgrade, and remove the registration on
	// every failure path below (the defer) or on release (the
	// success wrapper). The order is the protocol: marker first,
	// then probe — see global_lock.go. A nil fs or an empty home
	// dir skips the global half entirely (the per-project lock
	// below still applies); marker creation is best-effort and
	// never fails the acquire.
	releaseMarker := func() {}
	acquired := false
	defer func() {
		if !acquired {
			releaseMarker()
		}
	}()
	if fs != nil && fs.AIXFYHomeDir != "" {
		releaseMarker = acquireBuildMarker(fs.AIXFYHomeDir)
		for _, g := range []struct {
			path string
			what string
		}{
			{filepath.Join(fs.AIXFYHomeDir, upgradeLockFileName), "upgrade"},
			{filepath.Join(fs.AIXFYHomeDir, storeCleanLockFileName), "deps clean"},
		} {
			if held, owner := globalLockHeldByOther(g.path); held {
				return nil, fmt.Errorf("another aixfy %s is already running (lock %s, owner PID %s); wait for it to finish, or delete %s if that process crashed", g.what, g.path, owner, g.path)
			}
		}
	}
	path := filepath.Join(dir, buildLockFileName)
	content := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	// removedAny / removeErr record what the stale-removal attempts
	// actually did: the old final error claimed a removal happened
	// ("still held after removing a stale lock") while the remove
	// itself was `_ = os.Remove(path)` — a failed or never-attempted
	// removal reported as a success, and named no remedy.
	removedAny := false
	var removeErr error
	for attempt := 0; attempt < buildLockAttempts; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			n, werr := f.WriteString(content)
			cerr := f.Close()
			if werr != nil || n != len(content) || cerr != nil {
				// The lock was never fully written: do not
				// claim it. A half-written lock is exactly
				// the empty/corrupt lock a later build could
				// never clear — and worse, this process would
				// run a build "holding" a lock another process
				// may delete as stale mid-build. Remove it
				// again, but only if it is still our torn
				// write: another process may have replaced
				// it with a fresh lock after judging the
				// empty file stale, and deleting that would
				// let two builds run at once. Our torn write
				// is a prefix of content (possibly empty);
				// anything else is someone else's lock.
				if cur, rerr := os.ReadFile(path); rerr == nil && strings.HasPrefix(content, string(cur)) {
					_ = os.Remove(path)
				}
				if werr != nil {
					return nil, fmt.Errorf("could not write build lock %s: %w", path, werr)
				}
				if cerr != nil {
					return nil, fmt.Errorf("could not close build lock %s: %w", path, cerr)
				}
				return nil, fmt.Errorf("could not write build lock %s: short write (%d of %d bytes)", path, n, len(content))
			}
			released := false
			removeBuildLock := func() {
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
			}
			acquired = true
			return func() {
				releaseMarker()
				removeBuildLock()
			}, nil
		}
		if !os.IsExist(err) {
			// On Windows, opening a directory with O_CREATE|O_EXCL
			// fails with EISDIR ("is a directory"), not EEXIST, so
			// os.IsExist misses it — but something IS at the path,
			// so the stale-lock handling below is the right path.
			// Only report "could not create" when nothing is
			// there at all.
			if _, statErr := os.Stat(path); statErr != nil {
				return nil, fmt.Errorf("could not create build lock %s: %w", path, err)
			}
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
		if err := os.Remove(path); err != nil {
			removeErr = err
		} else {
			removedAny = true
			removeErr = nil
		}
	}
	return nil, lockAcquireExhaustedError("build lock", "aixfy build", path, buildLockAttempts, removedAny, removeErr)
}

// lockAcquireExhaustedError builds the error for a lock that could
// not be acquired after all attempts. It says what actually
// happened to the stale lock instead of claiming a removal, and
// it always names the remedy — the lock file to delete by hand —
// the way the live-holder error already does.
func lockAcquireExhaustedError(lockKind, runningWhat, path string, attempts int, removedAny bool, removeErr error) error {
	remedy := fmt.Sprintf("delete %s by hand if no %s is running", path, runningWhat)
	if removeErr != nil {
		return fmt.Errorf("could not acquire %s %s: could not remove the stale lock file: %v — %s", lockKind, path, removeErr, remedy)
	}
	if removedAny {
		return fmt.Errorf("could not acquire %s %s: still held after removing a stale lock — %s", lockKind, path, remedy)
	}
	return fmt.Errorf("could not acquire %s %s: still held after %d attempts (the lock file kept changing, so no stale lock could be cleared) — %s", lockKind, path, attempts, remedy)
}

// lockIsStale reports whether the lock file at path is stale, and the
// owner's PID as recorded in it ("" when unreadable). It also returns
// the raw file content, so the caller can re-check that the file it
// is about to remove is still the stale one it just inspected.
// A provably dead owner is stale whatever the age; a provably live
// owner holds the lock, but only up to liveLockMaxAge — a PID can be
// recycled after a crash, so a live-owned lock older than any build
// could run is a stale lock with a reused PID, not a running build.
// Only when liveness cannot be determined (a platform where neither
// signal 0 nor a native probe works) does the 24h age rule decide.
func lockIsStale(path string) (bool, string, string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return true, "", ""
	}
	content := string(data)
	lines := strings.Split(content, "\n")
	owner := strings.TrimSpace(lines[0])
	var ts time.Time
	tsOK := false
	if len(lines) > 1 {
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(lines[1])); err == nil {
			ts = parsed
			tsOK = true
		}
	}
	// The timestamp check comes FIRST, before PID liveness: a
	// lock with no parseable timestamp line was never fully
	// written. The writer emits "PID\nRFC3339\n" in one
	// WriteString and removes a torn write, so a file that stops
	// before the timestamp cannot be a lock anyone holds — even
	// when its digits happen to parse as a PID that is alive
	// right now (a torn "99" on a machine where PID 99 is a live
	// process would otherwise block every later build forever,
	// the exact bug this rule exists to prevent). Only a file
	// WITH a parseable timestamp but no PID stays held: a torn
	// write cannot carry a complete timestamp (the PID comes
	// first), so that shape must be foreign/corrupt, and holding
	// is the safe side there. One exception (B2-L11): an EMPTY
	// file may be a lock its owner created a moment ago and has
	// not written yet — the create and the write are separate
	// steps — so a fresh empty file is held for staleLockGrace,
	// and only an empty file older than that is a torn write.
	if !tsOK {
		if content == "" {
			if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) < staleLockGrace {
				return false, owner, content
			}
		}
		return true, owner, content
	}
	pid, pidErr := strconv.Atoi(owner)
	if pidErr == nil && pid > 0 {
		if alive, known := pidLiveness(pid); known {
			// A provably live owner holds the lock — but only
			// up to liveLockMaxAge. PIDs are reused, so a lock
			// older than any build could run, whose PID happens
			// to be live again, is a stale lock from a crashed
			// build, not a running one; trusting liveness alone
			// would block every later build forever. A provably
			// dead owner is stale whatever the age.
			if alive && time.Since(ts) > liveLockMaxAge {
				return true, owner, content
			}
			return !alive, owner, content
		}
	}
	// Liveness unknown: the 24h age rule decides.
	if time.Since(ts) > staleLockAge {
		return true, owner, content
	}
	return false, owner, content
}
