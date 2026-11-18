package commands

import (
	"fmt"
	"os"
	"path/filepath"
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
