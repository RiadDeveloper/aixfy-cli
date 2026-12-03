package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Cross-command exclusion for machine-shared state (B4-L6, B4-L7).
//
// The per-project build lock serializes commands inside one project,
// but two pieces of state are machine-global: the dependency store
// (one install-root `dependencies/` tree shared by every project,
// pruned by `deps clean`) and the tool tree (swapped file-by-file by
// `aixfy upgrade` while any project's build shells out to its jars).
// Neither was visible to the other side's lock, so a clean in one
// project could delete a jar another project's build was mid-copy
// of, and an upgrade could swap jars under a running build.
//
// The rendezvous is the AIXFY home dir (where upgrade.lock already
// lives), with a two-phase protocol that needs no shared/exclusive
// lock primitive — only the existing O_EXCL pid-lock files:
//
//   - A build registers itself FIRST, by creating a marker file
//     `aixfy-build-<pid>.lock` in the home dir, and only then
//     probes for a store-clean lock or an upgrade lock. A marker
//     is a registration, not an exclusive lock: many builds in
//     different projects hold markers at once.
//   - `deps clean` and `upgrade` take their exclusive lock FIRST
//     and only then scan for live build markers, refusing loudly
//     when any is present.
//
// Either order of the two steps is safe: if the build's marker is
// down before the clean/upgrade scans, it is seen and the mutator
// refuses; if the mutator's lock is down before the build probes,
// the build sees it and refuses. A build that starts after the
// mutator's scan but before its first delete still probes the
// mutator's lock (already held) and refuses; a mutator that starts
// after the build's probe still sees the build's marker (already
// down) and refuses. The only hole left is a build that never
// takes the build lock — every build/sync/test/clean path does,
// so there is none on the CLI paths.
//
// Markers are best-effort: a marker that cannot be created (home
// dir unwritable, a stale file in the way) never fails a build —
// the build proceeds unregistered, and the clean/upgrade side
// degrades to its old behaviour for that build only. Probes are
// fail-loud, never waits: a build refused by a running clean or
// upgrade says so and exits, like a held build lock. Read-only
// commands take no build lock, so they never probe and never
// block on any of this.
//
// A marker whose owner is dead is stale (lockIsStale: dead PID,
// or older than liveLockMaxAge even with a live PID, which covers
// PID reuse) and is ignored by the scan; the next acquire
// reclaims its filename.

const storeCleanLockFileName = "store-clean.lock"

const buildMarkerPrefix = "aixfy-build-"
const buildMarkerSuffix = ".lock"

// globalLockHeldByOther reports whether the pid lock at path is held
// by a live process. A missing or stale lock is not held. The owner
// PID is reported as-is — even when it is this process's own PID, a
// lock this process already holds (an upgrade or clean running in
// this process) still means the protected work is in progress, and
// a build starting under it would race it.
func globalLockHeldByOther(path string) (bool, string) {
	stale, owner, _ := lockIsStale(path)
	if stale || owner == "" {
		return false, ""
	}
	return true, owner
}

// acquireBuildMarker registers this process as a running build in
// homeDir. It returns an idempotent release function (safe to call
// twice, and safe to call when nothing was registered). On any
// failure it returns a no-op: registration is best-effort and must
// never fail a build.
func acquireBuildMarker(homeDir string) func() {
	noop := func() {}
	if homeDir == "" {
		return noop
	}
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		return noop
	}
	path := filepath.Join(homeDir, buildMarkerPrefix+strconv.Itoa(os.Getpid())+buildMarkerSuffix)
	content := fmt.Sprintf("%d\n%s\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	for attempt := 0; attempt < buildLockAttempts; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			n, werr := f.WriteString(content)
			cerr := f.Close()
			if werr != nil || n != len(content) || cerr != nil {
				if cur, rerr := os.ReadFile(path); rerr == nil && strings.HasPrefix(content, string(cur)) {
					_ = os.Remove(path)
				}
				return noop
			}
			released := false
			return func() {
				if released {
					return
				}
				released = true
				// Only remove the marker if it is still ours.
				if cur, err := os.ReadFile(path); err == nil && string(cur) != content {
					return
				}
				_ = os.Remove(path)
			}
		}
		if !os.IsExist(err) {
			if _, statErr := os.Stat(path); statErr != nil {
				return noop
			}
		}
		stale, owner, seen := lockIsStale(path)
		if !stale {
			// Held: either our own marker from a nested acquire
			// in this process (nothing to remove on release) or
			// a live marker for this PID filename left by a
			// reused PID — either way, proceed unregistered
			// rather than failing the build.
			_ = owner
			return noop
		}
		if cur, err := os.ReadFile(path); err == nil && string(cur) != seen {
			continue
		}
		_ = os.Remove(path)
	}
	return noop
}

// liveBuildMarkers returns the owner PIDs of live build markers in
// homeDir, excluding this process. Stale markers (dead owner) are
// ignored. Sorted, so error messages are deterministic.
func liveBuildMarkers(homeDir string) []string {
	if homeDir == "" {
		return nil
	}
	entries, err := os.ReadDir(homeDir)
	if err != nil {
		return nil
	}
	me := strconv.Itoa(os.Getpid())
	var live []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, buildMarkerPrefix) || !strings.HasSuffix(name, buildMarkerSuffix) {
			continue
		}
		stale, owner, _ := lockIsStale(filepath.Join(homeDir, name))
		if stale || owner == "" || owner == me {
			continue
		}
		live = append(live, owner)
	}
	sort.Strings(live)
	return live
}

// checkNoLiveBuildMarkers fails loudly when a build is running in
// any project. action names what the caller is about to do
// ("prune the dependency store", "upgrade the tool tree"), so the
// refusal says what to wait for. The marker files are named so the
// user can clear a stale one by hand if the owning process crashed
// and its PID was since reused.
func checkNoLiveBuildMarkers(homeDir, action string) error {
	live := liveBuildMarkers(homeDir)
	if len(live) == 0 {
		return nil
	}
	var files []string
	for _, pid := range live {
		files = append(files, filepath.Join(homeDir, buildMarkerPrefix+pid+buildMarkerSuffix))
	}
	return fmt.Errorf("another aixfy build is already running (owner PID %s); wait for it to finish before %s, or delete %s if that process crashed", strings.Join(live, ", "), action, strings.Join(files, ", "))
}

// acquireStoreCleanLock takes the machine-global lock serializing
// `deps clean` runs against each other (and, via the build-side
// probe in acquireBuildLock, against builds). It does NOT by itself
// exclude builds in other projects — that is the marker scan in
// RunDepsClean, which runs after this lock is held.
func acquireStoreCleanLock(homeDir string) (func(), error) {
	if homeDir == "" {
		return nil, fmt.Errorf("cannot locate the AIXFY home directory for the store-clean lock")
	}
	if err := os.MkdirAll(homeDir, 0755); err != nil {
		return nil, fmt.Errorf("could not create %s for the store-clean lock: %w", homeDir, err)
	}
	return acquirePidLock(filepath.Join(homeDir, storeCleanLockFileName), "deps clean")
}
