package resolver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// CacheBox replicates a Hive LazyBox by storing artifacts as a JSON map in a file.
type CacheBox struct {
	mu       sync.RWMutex
	dirPath  string
	name     string
	filepath string
	data     map[string]Artifact
	// dirty marks keys this handle wrote since it was opened (or
	// since the last save): only these are merged over the on-disk
	// state by a merged save, so a concurrent Retain in another
	// process is never undone by re-adding keys this handle merely
	// loaded and never touched.
	dirty map[string]bool
	// deleted marks keys this handle removed since it was opened
	// (or since the last save): a merged save applies these
	// deletions to the on-disk state, so Retain/Clear prune what
	// they mean to prune without replacing the file with this
	// handle's stale in-memory map and losing a concurrent
	// writer's keys (D-P2-19). Like dirty, it is cleared on save.
	deleted map[string]bool
	// OnWarn, when set, receives warning messages that used to go
	// straight to stderr as raw "Warning: ..." lines (a corrupt
	// cache file on load). LibService sets it to lgr.Warn, so the
	// warning gets the Logger prefix like every other warning.
	// Nil keeps the old raw stderr line.
	OnWarn func(msg string)
}

// warn routes a warning through OnWarn when set, or to raw stderr
// ("Warning: ...") when not — the old behavior, kept so a box
// used without a Logger still says something instead of swallowing
// the warning.
func (b *CacheBox) warn(msg string) {
	if b.OnWarn != nil {
		b.OnWarn(msg)
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: %s\n", msg)
}

func OpenCacheBox(dirPath string, name string) (*CacheBox, error) {
	if err := os.MkdirAll(dirPath, 0755); err != nil {
		return nil, err
	}

	boxFile := filepath.Join(dirPath, name+".json")
	box := &CacheBox{
		dirPath:  dirPath,
		name:     name,
		filepath: boxFile,
		data:     make(map[string]Artifact),
		dirty:    make(map[string]bool),
		deleted:  make(map[string]bool),
	}

	if err := box.load(); err != nil {
		return nil, err
	}

	return box, nil
}

func (b *CacheBox) load() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.dirty = make(map[string]bool)
	b.deleted = make(map[string]bool)

	if _, err := os.Stat(b.filepath); os.IsNotExist(err) {
		b.data = make(map[string]Artifact)
		return nil
	}

	bytes, err := os.ReadFile(b.filepath)
	if err != nil {
		return err
	}

	if len(bytes) == 0 {
		b.data = make(map[string]Artifact)
		return nil
	}

	var data map[string]Artifact
	if err := json.Unmarshal(bytes, &data); err != nil {
		// Corrupt JSON used to be silently reset to empty, wiping the
		// whole dependency cache (e.g. after a torn write from a
		// concurrent process) and forcing a full resync. Keep the bad
		// file aside for inspection and say so, then start empty.
		// (Capture the error first: the rename below shadows err.)
		unmarshalErr := err
		badPath := b.filepath + ".corrupt"
		if _, err := os.Stat(badPath); err == nil {
			badPath = fmt.Sprintf("%s.corrupt.%d", b.filepath, time.Now().Unix())
		}
		if err := os.Rename(b.filepath, badPath); err == nil {
			b.warn(fmt.Sprintf("dependency cache %s is corrupt (%v) — moved to %s and starting empty; run `aixfy sync` if dependencies go missing.", b.filepath, unmarshalErr, badPath))
		} else {
			b.warn(fmt.Sprintf("dependency cache %s is corrupt (%v) — starting empty; run `aixfy sync` if dependencies go missing.", b.filepath, unmarshalErr))
		}
		b.data = make(map[string]Artifact)
		return nil
	}

	// A file holding JSON null unmarshals to a nil map with no
	// error; the next Put then panicked assigning into it.
	// Normalise like readBoxFileUnlocked already does.
	if data == nil {
		data = make(map[string]Artifact)
	}
	b.data = data
	return nil
}

// lockPath is the cross-process lock file next to the cache JSON.
func (b *CacheBox) lockPath() string {
	return b.filepath + ".lock"
}

// acquireLock serialises writers across processes (watch mode + a
// manual sync/build running at the same time). It creates the lock file
// exclusively and waits up to ~10s for a holder to finish; a lock older
// than 30s is treated as stale (its process died holding it) and
// stolen. Best-effort by design: if the lock cannot be taken, the
// write still proceeds. Failing here would break legitimate concurrent
// use (watch mode + a manual build), and that is safe because
// saveWithMerge writes to a unique temp file (os.CreateTemp,
// O_EXCL) and renames it atomically — two interleaved writers can
// only lose one update, never tear the file. The lock is therefore
// an optimisation that reduces lost updates, not a correctness
// requirement — and saveMerged goes further, re-reading the file
// under the lock so a concurrent Put/PutAll is merged rather than
// lost (see there).
// cacheLockCounter makes every acquireLock ownership token
// unique within the process: the PID alone cannot tell two
// handles in one process apart, so one handle's release used
// to delete the other's lock.
var cacheLockCounter atomic.Uint64

func (b *CacheBox) acquireLock() (release func()) {
	release = func() {}
	deadline := time.Now().Add(10 * time.Second)
	// Ownership token, not just the PID: release removes the
	// lock only while it still carries THIS token, so a holder
	// whose lock was stolen as stale cannot delete the new
	// holder's lock on the way out.
	token := fmt.Sprintf("%d-%d-%d", os.Getpid(), time.Now().UnixNano(), cacheLockCounter.Add(1))
	for {
		f, err := os.OpenFile(b.lockPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			fmt.Fprintf(f, "%s", token)
			f.Close()
			return func() {
				if data, err := os.ReadFile(b.lockPath()); err == nil && strings.TrimSpace(string(data)) == token {
					os.Remove(b.lockPath())
				}
			}
		}
		if fi, err := os.Stat(b.lockPath()); err == nil && time.Since(fi.ModTime()) > 30*time.Second {
			// Steal by rename, not remove: two stealers racing
			// a plain Remove could both proceed (one removes
			// the stale lock, the other removes the winner's
			// fresh lock). Rename is atomic -- exactly one
			// stealer moves the stale file aside; the loser
			// finds it gone and loops back to waiting.
			stalePath := b.lockPath() + ".stale." + token
			if err := os.Rename(b.lockPath(), stalePath); err == nil {
				os.Remove(stalePath)
			}
			continue
		}
		if time.Now().After(deadline) {
			return release
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// saveMerged writes the box merging this handle's own writes over
// whatever another process saved since this handle was opened:
// under the cross-process lock it re-reads the file, applies this
// handle's deletions, overlays only the dirty keys (see
// CacheBox.dirty), and writes the result, so two concurrent syncs
// (watch mode + a manual build) no longer lose each other's
// Put/PutAll entries — the old save overwrote the file with this
// handle's stale in-memory map and silently dropped the other
// writer's entries. Only dirty keys are overlaid, so keys a
// concurrent Retain deleted stay deleted instead of being
// resurrected from this handle's loaded-but-untouched map, and only
// keys this handle itself deleted (CacheBox.deleted) are removed,
// so a concurrent writer's new keys survive a Retain/Clear
// (D-P2-19). The in-memory map is refreshed to the merged state.
// When the lock cannot be taken (or the on-disk file cannot be
// re-read) it falls back to the plain overwrite, exactly as before.
func (b *CacheBox) saveMerged() error {
	return b.saveWithMerge(true)
}

// readBoxFileUnlocked reads a box JSON file without taking b.mu:
// the caller (saveWithMerge) already holds the write lock.
func readBoxFileUnlocked(path string) (map[string]Artifact, error) {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(bytes) == 0 {
		return make(map[string]Artifact), nil
	}
	var data map[string]Artifact
	if err := json.Unmarshal(bytes, &data); err != nil {
		return nil, err
	}
	if data == nil {
		data = make(map[string]Artifact)
	}
	return data, nil
}

func (b *CacheBox) saveWithMerge(merge bool) error {
	// Atomic write: temp file in the same directory + rename, so a
	// concurrent reader (or a crash mid-write) never sees a torn file.
	// The rename is atomic on Unix and replaces the destination on
	// Windows too.
	release := b.acquireLock()
	defer release()
	data := b.data
	if data == nil {
		data = make(map[string]Artifact)
	}
	// R2-R7: a merged save ALWAYS merges against the on-disk
	// file — not only when this handle has dirty/deleted keys.
	// The old condition skipped the merge when nothing was
	// dirty, so the save overwrote the file with this handle's
	// stale in-memory map and wiped keys a concurrent writer
	// added since this handle opened. Live via PutAll({}) — a
	// sync that resolved zero new artifacts marks nothing dirty
	// and then overwrote the box. With nothing dirty or deleted
	// the merged result is exactly what is on disk, and the
	// in-memory refresh below picks up the concurrent keys.
	if merge {
		if disk, err := readBoxFileUnlocked(b.filepath); err == nil {
			merged := make(map[string]Artifact, len(disk)+len(b.dirty))
			for k, v := range disk {
				merged[k] = v
			}
			// This handle's own deletions first, then its own
			// writes over the top: a key deleted and then
			// re-Put by this handle survives, and a key a
			// concurrent writer added is never in deleted.
			for k := range b.deleted {
				delete(merged, k)
			}
			for k := range b.dirty {
				if v, ok := b.data[k]; ok {
					merged[k] = v
				}
			}
			data = merged
		}
	}
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	// Unpredictable temp name (os.CreateTemp, O_EXCL): the old
	// PID+timestamp name was guessable, and os.WriteFile follows a
	// pre-planted symlink at that name, redirecting the index
	// write elsewhere. Two processes saving at the same time must
	// not share one temp file and clobber each other.
	tmpFile, err := os.CreateTemp(filepath.Dir(b.filepath), ".aixfy-save-*")
	if err != nil {
		return err
	}
	tmpFileName := tmpFile.Name()
	if _, err := tmpFile.Write(bytes); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpFileName)
		return err
	}
	// R2-R6 (FIMP-22 class): flush the content to disk before
	// the rename — without it a crash can leave a zero-length
	// index behind after the rename, even though the write
	// "succeeded".
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpFileName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpFileName)
		return err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed index ends up 0600. Preserve the mode the file
	// already had, or 0644 for a new file.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(b.filepath); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpFileName, mode); err != nil {
		_ = os.Remove(tmpFileName)
		return err
	}
	// A failed rename used to leave the temp file behind, littering
	// the cache dir with orphaned .tmp files on every retry.
	if err := os.Rename(tmpFileName, b.filepath); err != nil {
		_ = os.Remove(tmpFileName)
		return err
	}
	// R2-R6: the rename itself must survive a crash too.
	syncDirBestEffort(filepath.Dir(b.filepath))
	// What is on disk now is what this handle knows: refresh the
	// in-memory map (a merged save may have picked up another
	// process's keys) and clear the dirty and deleted sets.
	b.data = data
	b.dirty = make(map[string]bool)
	b.deleted = make(map[string]bool)
	return nil
}

func (b *CacheBox) Keys() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()

	var keys []string
	for k := range b.data {
		keys = append(keys, k)
	}
	return keys
}

func (b *CacheBox) Get(key string) (*Artifact, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()

	art, ok := b.data[key]
	if !ok {
		return nil, nil
	}
	return &art, nil
}

func (b *CacheBox) Put(key string, art Artifact) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.data[key] = art
	b.dirty[key] = true
	return b.saveMerged()
}

func (b *CacheBox) PutAll(items map[string]Artifact) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	for k, v := range items {
		b.data[k] = v
		b.dirty[k] = true
	}
	return b.saveMerged()
}

// Retain drops every entry whose key parses as a Maven coordinate and is
// not in keep. Keys that are not Maven coordinates (e.g. local files)
// are left alone. Used after a project sync so artifacts that were
// removed from aixfy.yml — or excluded — do not linger in the box and
// keep getting merged into the build. The save is merged (D-P2-19):
// the deletions are applied to the on-disk state under the lock, so
// a key another process wrote concurrently survives instead of
// being lost to this handle's stale in-memory map.
func (b *CacheBox) Retain(keep map[string]bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	changed := false
	for k := range b.data {
		if _, err := ParseArtifactCoordinate(k); err != nil {
			continue
		}
		if !keep[k] {
			delete(b.data, k)
			b.deleted[k] = true
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return b.saveMerged()
}

func (b *CacheBox) Clear() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	// Wipe every key this handle knows; keys another process wrote
	// concurrently survive the merged save (same rule as Retain).
	for k := range b.data {
		b.deleted[k] = true
	}
	b.data = make(map[string]Artifact)
	return b.saveMerged()
}
