package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

func lockTestFS(t *testing.T) *services.FileService {
	t.Helper()
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return fs
}

// TestBuildLockSecondAcquireFails: while one holder owns the lock, a
// second acquire fails instead of waiting or racing.
func TestBuildLockSecondAcquireFails(t *testing.T) {
	fs := lockTestFS(t)
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := acquireBuildLock(fs); err == nil {
		unlock()
		t.Fatalf("second acquire succeeded while the lock was held")
	}
	unlock()
	// After release, acquiring works again.
	unlock2, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	unlock2()
}

// TestBuildLockStaleRemoved: a lock whose owner PID is dead is stale
// and is removed on the next acquire.
func TestBuildLockStaleRemoved(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// PID 999999 does not exist; timestamp is now (age must not matter
	// when the owner is dead).
	stale := fmt.Sprintf("%d\n%s\n", 999999, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(stale), 0644); err != nil {
		t.Fatalf("write stale lock: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over a stale lock: %v", err)
	}
	unlock()
}

// TestBuildLockAncientLiveOwnerIsStale: a lock owned by a live
// process (this test process) is NOT stale at 25h — but a lock
// older than liveLockMaxAge is, even with a live owner. PIDs are
// reused, so an ancient lock naming a live PID is a stale lock from
// a crashed build whose PID was recycled, not a running build; it
// must clear instead of blocking every later build forever.
func TestBuildLockAncientLiveOwnerIsStale(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	ancient := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Add(-(liveLockMaxAge + time.Hour)).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(ancient), 0644); err != nil {
		t.Fatalf("write ancient lock: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over an ancient lock naming a live PID must recover, got: %v", err)
	}
	unlock()
}

// TestBuildLockLiveNotRemoved: a lock owned by a live process (this
// test process) is NOT stale, even with an old timestamp.
func TestBuildLockLiveNotRemoved(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	live := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Add(-25*time.Hour).Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(live), 0644); err != nil {
		t.Fatalf("write live lock: %v", err)
	}
	// 25h old AND live owner: the age rule alone would call it stale,
	// but the live PID wins — the lock must survive.
	if _, err := acquireBuildLock(fs); err == nil {
		t.Fatalf("acquired over a lock owned by a live process")
	}
}

// A fresh lock naming a live PID but a different process start
// time is a reused PID from a dead build. It clears itself; the
// user is never told to delete the lock file.
func TestBuildLockReusedPidIsStale(t *testing.T) {
	if _, _, ok := procStart(os.Getpid()); !ok {
		t.Skip("no /proc start time on this platform")
	}
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	reused := fmt.Sprintf("%d\n%s\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339), "1")
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(reused), 0644); err != nil {
		t.Fatalf("write reused lock: %v", err)
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over a reused-PID lock: %v", err)
	}
	unlock()
}

// A lock naming this process with its real start time is a build
// that is actually running. The error says to wait, and does not
// mention deleting anything.
func TestBuildLockLiveOwnerMessage(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildLockFileName), []byte(lockContent()), 0644); err != nil {
		t.Fatalf("write live lock: %v", err)
	}
	_, err := acquireBuildLock(fs)
	if err == nil {
		t.Fatalf("acquired over a lock owned by a live process")
	}
	if !strings.Contains(err.Error(), "already running") || !strings.Contains(err.Error(), "wait") {
		t.Fatalf("live lock error should say to wait: %q", err.Error())
	}
	if strings.Contains(err.Error(), "delete") {
		t.Fatalf("live lock error must not tell the user to delete: %q", err.Error())
	}
}
