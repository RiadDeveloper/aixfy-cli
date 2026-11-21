package resolver

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CacheBox replicates a Hive LazyBox by storing artifacts as a JSON map in a file.
type CacheBox struct {
	mu       sync.RWMutex
	dirPath  string
	name     string
	filepath string
	data     map[string]Artifact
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
	}

	if err := box.load(); err != nil {
		return nil, err
	}

	return box, nil
}

func (b *CacheBox) load() error {
	b.mu.Lock()
	defer b.mu.Unlock()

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
			fmt.Fprintf(os.Stderr, "Warning: dependency cache %s is corrupt (%v) — moved to %s and starting empty; run `aixfy sync` if dependencies go missing.\n", b.filepath, unmarshalErr, badPath)
		} else {
			fmt.Fprintf(os.Stderr, "Warning: dependency cache %s is corrupt (%v) — starting empty; run `aixfy sync` if dependencies go missing.\n", b.filepath, unmarshalErr)
		}
		b.data = make(map[string]Artifact)
		return nil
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
// use (watch mode + a manual build), and that is safe because save()
// writes to a unique temp file (PID + nanosecond timestamp) and
// renames it atomically — two interleaved writers can only lose one
// update, never tear the file. The lock is therefore an optimisation
// that reduces lost updates, not a correctness requirement.
func (b *CacheBox) acquireLock() (release func()) {
	release = func() {}
	deadline := time.Now().Add(10 * time.Second)
	ownPID := strconv.Itoa(os.Getpid())
	for {
		f, err := os.OpenFile(b.lockPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			fmt.Fprintf(f, "%s", ownPID)
			f.Close()
			// Only remove the lock if it is still ours: a slow
			// holder whose lock was stolen as stale must not
			// delete the new holder's lock on release, or two
			// writers proceed at once. The lock file carries
			// the holder's PID, written at acquire time.
			return func() {
				if data, err := os.ReadFile(b.lockPath()); err == nil && strings.TrimSpace(string(data)) == ownPID {
					os.Remove(b.lockPath())
				}
			}
		}
		if fi, err := os.Stat(b.lockPath()); err == nil && time.Since(fi.ModTime()) > 30*time.Second {
			os.Remove(b.lockPath())
			continue
		}
		if time.Now().After(deadline) {
			return release
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (b *CacheBox) save() error {
	bytes, err := json.MarshalIndent(b.data, "", "  ")
	if err != nil {
		return err
	}
	// Atomic write: temp file in the same directory + rename, so a
	// concurrent reader (or a crash mid-write) never sees a torn file.
	// The rename is atomic on Unix and replaces the destination on
	// Windows too.
	release := b.acquireLock()
	defer release()
	// Unique temp name (PID + timestamp): two processes saving at the
	// same time must not share one ".tmp" file and clobber each other.
	tmpFile := fmt.Sprintf("%s.tmp.%d.%d", b.filepath, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmpFile, bytes, 0644); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
	// A failed rename used to leave the temp file behind, littering
	// the cache dir with orphaned .tmp files on every retry.
	if err := os.Rename(tmpFile, b.filepath); err != nil {
		_ = os.Remove(tmpFile)
		return err
	}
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
	return b.save()
}

func (b *CacheBox) PutAll(items map[string]Artifact) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	for k, v := range items {
		b.data[k] = v
	}
	return b.save()
}

// Retain drops every entry whose key parses as a Maven coordinate and is
// not in keep. Keys that are not Maven coordinates (e.g. local files)
// are left alone. Used after a project sync so artifacts that were
// removed from aixfy.yml — or excluded — do not linger in the box and
// keep getting merged into the build.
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
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return b.save()
}

func (b *CacheBox) Clear() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.data = make(map[string]Artifact)
	return b.save()
}
