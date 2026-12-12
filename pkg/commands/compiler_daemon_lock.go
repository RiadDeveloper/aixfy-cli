// Cross-process daemon locks — one starter, everyone else attaches.
//
// The phone Xtend build that took 108s (2026-12-13) was a start
// race, not a slow compiler: the app's launch-time prewarm and the
// build's auto-start both saw "no daemon", both spawned a JVM, the
// state file was last-writer-wins, and the loser waited the full
// 60s daemonStartTimeout for a nonce that would never appear, then
// fell back to a cold compile (~12s on the phone) — 60+12 ≈ the
// 73.9s first Xtend compile. One of the two JVMs was orphaned
// (nothing pointed at it) until its idle timeout. Reproduced in
// the sandbox before this fix: two concurrent `xtend-daemon start`
// calls left two daemon JVMs, one orphaned.
//
// The fix is a portable O_EXCL lockfile per daemon dir (no flock:
// it does not exist on Windows, and the same code must run on
// Linux/Android/macOS/Windows). The lock is held only around the
// check-stop-spawn sequence in ensureRunning (and, separately,
// around start's warmup compile) — never around a build compile,
// so a build never queues behind a lock for longer than a spawn.
//
// A waiter does not just wait for the lock: it polls for a live
// fingerprint-matching daemon and ATTACHES to it the moment one
// appears, without taking the lock at all. That is the common
// race outcome — the other process's spawn succeeds and everyone
// uses that daemon. Only when no daemon appears does the waiter
// take the lock itself and spawn.
//
// The lock can never deadlock a build:
//   - waiting is bounded (daemonStartLockWait /
//     daemonWarmupLockWait); on timeout the caller degrades —
//     compile() falls back to a cold compile, start() reports the
//     error — instead of hanging;
//   - a lock whose owner pid is dead (and which is not brand new)
//     is broken, so a crashed starter cannot wedge later builds;
//   - a lock older than the stale bound is broken regardless of
//     owner, so even a wedged-but-alive holder cannot wedge them
//     forever. Release is token-checked, so a holder whose lock
//     was broken as stale never deletes the new owner's lock; and
//     if both processes somehow spawn anyway, spawnDaemon attaches
//     to the foreign daemon and kills its own duplicate JVM.
//
// Residual race, documented honestly: breaking a stale lock is
// recheck-then-remove, not atomic, so two processes breaking the
// same stale lock in the same microsecond window could both
// believe they hold it. The attach poll + spawnDaemon's
// kill-own-duplicate bound the damage to a briefly duplicated JVM
// that is killed as soon as the winner's state file appears —
// never the old 60s wait, never a lasting orphan.
package commands

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Lock waits and stale bounds. Vars, not consts, so tests can
// lower them.
//
// daemonStartLockWait bounds waiting for another process's spawn:
// that spawn may itself stop a stale daemon first (stopRequest
// 10s + port-close wait 5s) and then wait daemonStartTimeout
// (60s) for its JVM on a slow phone, so 90s covers a legitimate
// holder; the attach poll normally ends the wait far sooner, the
// moment the holder's daemon answers. daemonStartLockStale is
// comfortably above the longest legitimate hold (~75s) so a live
// holder is never broken early — dead-owner breaking is the fast
// path for a crashed holder.
//
// The warmup lock is held for one warmup compile, whose budget is
// daemonCompileTimeoutFirst (5m, a cold Kotlin warmup on a slow
// phone); the wait matches it and the stale bound sits above it.
var (
	daemonStartLockWait   = 90 * time.Second
	daemonStartLockStale  = 180 * time.Second
	daemonWarmupLockWait  = 5 * time.Minute
	daemonWarmupLockStale = 7 * time.Minute
)

// daemonLockOwner is the lockfile content: who holds it. The
// token makes release (and stale-breaking) safe against deleting
// a lock that has since been taken by someone else; the pid lets
// a waiter break a crashed holder's lock without waiting for the
// stale bound.
type daemonLockOwner struct {
	PID             int    `json:"pid"`
	Token           string `json:"token"`
	StartedUnixNano int64  `json:"startedUnixNano"`
	Fingerprint     string `json:"fingerprint,omitempty"`
}

// daemonFileLock is a held lockfile. Release it exactly once.
type daemonFileLock struct {
	path  string
	token string
}

// release removes the lockfile, but only if it is still ours: if
// it was broken as stale and retaken, the file now belongs to the
// new owner and must survive.
func (l *daemonFileLock) release() {
	if l == nil {
		return
	}
	raw, err := os.ReadFile(l.path)
	if err != nil {
		return
	}
	var owner daemonLockOwner
	if err := json.Unmarshal(raw, &owner); err != nil || owner.Token != l.token {
		return
	}
	_ = os.Remove(l.path)
}

// acquireDaemonLock takes the named lock ("start.lock",
// "warmup.lock") in the daemon dir, waiting up to wait for a
// current holder. poll, when non-nil, is checked while waiting:
// if it reports true the wait ends early with attached=true and
// no lock held — the thing the caller wanted (a live daemon, a
// warm daemon) already exists, provided by whoever holds the
// lock. fingerprint is recorded in the lockfile for diagnosis
// only. A timeout or filesystem failure returns an error; the
// caller degrades (cold compile / reported start failure) rather
// than hanging.
func (c *compilerDaemonClient) acquireDaemonLock(name string, wait, stale time.Duration, fingerprint string, poll func() bool) (lock *daemonFileLock, attached bool, err error) {
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return nil, false, fmt.Errorf("cannot create the %s daemon directory %s: %w", c.tool.Name, c.dir(), err)
	}
	path := filepath.Join(c.dir(), name)
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, false, fmt.Errorf("cannot mint the %s daemon lock token: %w", c.tool.Name, err)
	}
	token := hex.EncodeToString(tokenBytes)
	deadline := time.Now().Add(wait)
	for {
		f, openErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if openErr == nil {
			owner := daemonLockOwner{PID: os.Getpid(), Token: token, StartedUnixNano: time.Now().UnixNano(), Fingerprint: fingerprint}
			raw, _ := json.Marshal(owner)
			if _, writeErr := f.Write(raw); writeErr != nil {
				f.Close()
				_ = os.Remove(path)
				return nil, false, fmt.Errorf("cannot write the %s daemon lock %s: %w", c.tool.Name, path, writeErr)
			}
			f.Close()
			return &daemonFileLock{path: path, token: token}, false, nil
		}
		if !os.IsExist(openErr) {
			return nil, false, fmt.Errorf("cannot create the %s daemon lock %s: %w", c.tool.Name, path, openErr)
		}
		// Someone holds it. Attach if what we came for already
		// exists; break the lock if its owner is gone or it is
		// far older than any legitimate hold.
		if poll != nil && poll() {
			return nil, true, nil
		}
		c.breakStaleDaemonLock(path, stale)
		if time.Now().After(deadline) {
			// One last attach check before giving up: the
			// holder may have finished in the final interval.
			if poll != nil && poll() {
				return nil, true, nil
			}
			return nil, false, fmt.Errorf("another process is starting the %s daemon and it did not come up within %s (lock %s)", c.tool.Name, wait, path)
		}
		time.Sleep(75 * time.Millisecond)
	}
}

// breakStaleDaemonLock removes the lockfile at path when it is
// provably abandoned: older than stale, or owned by a dead pid
// (with a small age floor so a just-created lock whose owner
// record is still being written is never mistaken for a dead
// owner's), or unparseable and not brand new (a crash between
// create and write). The owner is re-read immediately before
// removal and must be unchanged, narrowing the race with a fresh
// owner to a microsecond window (see the file header).
func (c *compilerDaemonClient) breakStaleDaemonLock(path string, stale time.Duration) {
	stat, err := os.Stat(path)
	if err != nil {
		return
	}
	age := time.Since(stat.ModTime())
	raw, readErr := os.ReadFile(path)
	var owner daemonLockOwner
	parseErr := error(nil)
	if readErr == nil {
		parseErr = json.Unmarshal(raw, &owner)
	}
	abandoned := false
	switch {
	case age > stale:
		abandoned = true
	case readErr != nil || parseErr != nil || owner.Token == "":
		abandoned = age > 5*time.Second
	case owner.PID > 0 && owner.PID != os.Getpid() && age > 2*time.Second && !daemonProcessAlive(owner.PID):
		abandoned = true
	}
	if !abandoned {
		return
	}
	// Re-check identity right before removing: if the file
	// changed since we judged it abandoned, it is someone else's
	// fresh lock now.
	stat2, err := os.Stat(path)
	if err != nil || !stat2.ModTime().Equal(stat.ModTime()) || stat2.Size() != stat.Size() {
		return
	}
	if owner.Token != "" {
		raw2, err := os.ReadFile(path)
		if err != nil {
			return
		}
		var owner2 daemonLockOwner
		if json.Unmarshal(raw2, &owner2) != nil || owner2.Token != owner.Token {
			return
		}
	}
	c.debugf("%s daemon lock %s was abandoned (age %s) — breaking it", c.tool.Name, path, age.Round(time.Second))
	_ = os.Remove(path)
}
