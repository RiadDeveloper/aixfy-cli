package commands

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// P2 fix A2-4 (T2): an empty or corrupt build lock permanently blocked
// every later build/clean until the user hand-deleted
// .AIXFY/build.lock. A build killed between the lock file's O_EXCL
// create and its WriteString (or a disk-full write, whose error was
// ignored) leaves a lock with no parseable PID and no parseable
// timestamp, which lockIsStale could never clear. The 2-attempt loop
// also never retried the create after a stale lock was removed on
// the 2nd attempt.

// TestP2_A2_BuildLockEmptyLockRecoverable: an empty lock file (torn
// write: created but never written) must be treated as stale so the
// next build/clean recovers instead of failing forever.
func TestP2_A2_BuildLockEmptyLockRecoverable(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte{}, 0644); err != nil {
		t.Fatalf("write empty lock: %v", err)
	}
	// B2-L11: a FRESH empty file may be a lock its owner created a
	// moment ago and has not written yet, so only an empty file
	// older than staleLockGrace counts as a torn write — age this
	// one past the grace, or the acquire below must (rightly)
	// refuse it as held.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, buildLockFileName), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over an empty lock must recover, got: %v", err)
	}
	unlock()
}

// TestP2_A2_BuildLockGarbageLockRecoverable: a lock with neither a
// parseable PID nor a parseable timestamp (corrupt content) must be
// treated as stale.
func TestP2_A2_BuildLockGarbageLockRecoverable(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte("not-a-lock\nno-timestamp-here\n"), 0644); err != nil {
		t.Fatalf("write garbage lock: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over a corrupt lock must recover, got: %v", err)
	}
	unlock()
}

// TestP2_A2_BuildLockPartialWriteRecoverable: a lock holding only a
// fragment of a PID (killed mid-write, before the newline) must be
// treated as stale.
func TestP2_A2_BuildLockPartialWriteRecoverable(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte("99"), 0644); err != nil {
		t.Fatalf("write partial lock: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over a partially-written lock must recover, got: %v", err)
	}
	unlock()

	// The same shape with a PID that is provably alive right now
	// (this test process itself, no newline, no timestamp): the
	// file is still a torn write, never a held lock — a held lock
	// always carries its timestamp line. This pins the rule
	// deterministically; the "99" case above only bites when PID
	// 99 happens to be live on the machine (as on the CI runner).
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(strconv.Itoa(os.Getpid())), 0644); err != nil {
		t.Fatalf("write live-PID partial lock: %v", err)
	}
	unlock, err = acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over a partially-written lock naming a live PID must recover, got: %v", err)
	}
	unlock()
}

// Note on the 2-attempt loop: a stale lock removed on the 2nd attempt
// never got a 3rd create attempt. That path needs a concurrent
// replacer to interleave between the stale check and the re-read,
// which cannot be orchestrated deterministically in a unit test, so
// it is covered by inspection (buildLockAttempts = 3) and by the live
// `aixfy clean` runs below, not by a test here. The three tests above
// pin the lockIsStale rule the loop relies on.
