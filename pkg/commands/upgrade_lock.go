package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Upgrade lock (P2 OS P2-7).
//
// `aixfy upgrade` renames the running binary and copies a new one
// into place, so two upgrades at once race on the same files. The
// lock is a file in the AIXFY home dir holding the owner's PID and a
// timestamp — the same shape as the per-project build lock, so the
// staleness rules match: a lock whose owner is dead (or older than
// 24h where liveness cannot be probed) is stale and removed before
// retrying, and a lock that was never fully written is stale too —
// except a fresh empty file, which may be a lock whose owner has not
// written yet (B2-L11, staleLockGrace in buildlock.go).
// A live holder makes the upgrade fail loudly instead of queueing.
//
// The lock lives in the AIXFY home dir rather than next to the
// binary: two installs sharing one home also share the temp dir the
// upgrade downloads into, so one lock serializes both.

const upgradeLockFileName = "upgrade.lock"

// upgradeLockAttempts mirrors buildLockAttempts: one create attempt
// per removed stale lock, plus the final create.
const upgradeLockAttempts = 3

// acquirePidLock takes the exclusive lock at path. It returns a
// release function (safe to call twice) or an error when another
// live process holds the lock. display names the lock for the
// refusal messages ("upgrade", "deps clean") — the lock is shared
// by the upgrade and the store-clean lock, and a hardcoded
// "upgrade" told a second concurrent `deps clean` that an upgrade
// was running when none was (B5-L2).
func acquirePidLock(path, display string) (func(), error) {
	content := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	// See acquireBuildLock: record what the stale-removal attempts
	// actually did, so the final error reports a failed removal
	// instead of claiming one happened.
	removedAny := false
	var removeErr error
	for attempt := 0; attempt < upgradeLockAttempts; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			n, werr := f.WriteString(content)
			cerr := f.Close()
			if werr != nil || n != len(content) || cerr != nil {
				// Never claim a half-written lock: remove it
				// again, but only if it is still our torn
				// write (another process may have replaced it
				// with a fresh lock after judging it stale).
				if cur, rerr := os.ReadFile(path); rerr == nil && strings.HasPrefix(content, string(cur)) {
					_ = os.Remove(path)
				}
				if werr != nil {
					return nil, fmt.Errorf("could not write %s lock %s: %w", display, path, werr)
				}
				if cerr != nil {
					return nil, fmt.Errorf("could not close %s lock %s: %w", display, path, cerr)
				}
				return nil, fmt.Errorf("could not write %s lock %s: short write (%d of %d bytes)", display, path, n, len(content))
			}
			released := false
			return func() {
				if released {
					return
				}
				released = true
				// Only remove the lock if it is still ours.
				if cur, err := os.ReadFile(path); err == nil && string(cur) != content {
					return
				}
				_ = os.Remove(path)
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
				return nil, fmt.Errorf("could not create %s lock %s: %w", display, path, err)
			}
		}
		stale, owner, seen := lockIsStale(path)
		if !stale {
			return nil, fmt.Errorf("another aixfy %s is already running (lock %s, owner PID %s); wait for it to finish, or delete %s if that process crashed", display, path, owner, path)
		}
		// Stale lock: re-read it immediately before removing, and
		// only remove the exact content just checked.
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
	return nil, lockAcquireExhaustedError(display+" lock", "aixfy "+display, path, upgradeLockAttempts, removedAny, removeErr)
}

// acquireUpgradeLock takes the upgrade lock for this install's
// AIXFY home dir.
func (u *UpgradeCommand) acquireUpgradeLock() (func(), error) {
	if err := os.MkdirAll(u.fs.AIXFYHomeDir, 0755); err != nil {
		return nil, fmt.Errorf("could not create %s for the upgrade lock: %w", u.fs.AIXFYHomeDir, err)
	}
	return acquirePidLock(filepath.Join(u.fs.AIXFYHomeDir, upgradeLockFileName), "upgrade")
}

// removeStaleOldBinary deletes the <exe>.old a previous upgrade
// left behind. On Windows the running binary cannot be deleted, so
// a successful upgrade leaves its predecessor as <exe>.old until
// the next run — cleaning it at startup keeps it from piling up.
// Best effort throughout: a leftover that cannot be removed is not
// worth failing a command over.
func removeStaleOldBinary(exePath string) {
	_ = os.Remove(exePath + ".old")
}
