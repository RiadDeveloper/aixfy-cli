package resolver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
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
		// If corrupted, initialize empty
		b.data = make(map[string]Artifact)
		return nil
	}

	b.data = data
	return nil
}

func (b *CacheBox) save() error {
	bytes, err := json.MarshalIndent(b.data, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(b.filepath, bytes, 0644)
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
