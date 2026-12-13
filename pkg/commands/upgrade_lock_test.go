package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2 T1 OS P2-7: two upgrades at once must not swap the binary
// under each other — the second one fails loudly instead.
func TestAcquirePidLockSecondAcquireFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.lock")
	release, err := acquirePidLock(path, "upgrade")
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	defer release()

	if _, err := acquirePidLock(path, "upgrade"); err == nil {
		t.Fatalf("second acquire succeeded while the lock is held")
	} else if !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second acquire error %q does not say another upgrade is running", err.Error())
	}

	release()
	if _, err := acquirePidLock(path, "upgrade"); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
}

// P2 T1 OS P2-7: a lock whose owner is dead is stale and is removed,
// so a crashed upgrade never blocks the next one.
func TestAcquirePidLockRemovesStaleLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.lock")
	// PID 99999999 cannot exist; timestamp is old as well.
	if err := os.WriteFile(path, []byte("99999999\n2000-01-01T00:00:00Z\n"), 0644); err != nil {
		t.Fatalf("write stale lock: %v", err)
	}
	release, err := acquirePidLock(path, "upgrade")
	if err != nil {
		t.Fatalf("acquire with stale lock present: %v", err)
	}
	defer release()
}

// P2 T1 OS P2-7: `aixfy upgrade` takes the lock before any network
// call, so a second upgrade running at the same time fails fast.
func TestUpgradeRunRefusesWhileLocked(t *testing.T) {
	api := newFakeReleaseAPIServer(t)
	api.releases["v9.9.9"] = api.release("v9.9.9", api.server.URL+"/v9.9.9")
	u := newUpgradeTestCommand(t, api)

	home := os.Getenv("AIXFY_HOME")
	release, err := acquirePidLock(filepath.Join(home, "upgrade.lock"), "upgrade")
	if err != nil {
		t.Fatalf("pre-hold the upgrade lock: %v", err)
	}
	defer release()

	var code int
	_, errOut := captureStdoutStderr(t, func() { code = u.Run(false, "", "9.9.9") })
	if code == 0 {
		t.Fatalf("upgrade succeeded while the lock was held")
	}
	if !strings.Contains(errOut, "already running") {
		t.Errorf("locked upgrade did not say another upgrade is running: %q", errOut)
	}
	if len(api.pathsSnapshot()) != 0 {
		t.Errorf("locked upgrade made API calls; paths seen: %v", api.pathsSnapshot())
	}
}

// P2 T1 OS P2-7: a stale <exe>.old left by a previous upgrade is
// removed at startup; the binary itself is never touched.
func TestRemoveStaleOldBinary(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "aixfy")
	if err := os.WriteFile(exe, []byte("new binary"), 0755); err != nil {
		t.Fatalf("write exe: %v", err)
	}
	if err := os.WriteFile(exe+".old", []byte("old binary"), 0755); err != nil {
		t.Fatalf("write .old: %v", err)
	}
	removeStaleOldBinary(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatalf(".old still present after cleanup")
	}
	if _, err := os.Stat(exe); err != nil {
		t.Fatalf("binary itself removed: %v", err)
	}
	// No .old present: a no-op, not an error.
	removeStaleOldBinary(exe)
}
