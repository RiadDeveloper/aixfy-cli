package blocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/utils"
)

// png_cache.go — per-block PNG content cache (speed round
// 2026-12-16).
//
// The docs/blocks whole-output cache in pkg/commands keys on the
// entire components.json, so ANY metadata edit — a description
// typo fix, a version bump — re-renders every block PNG even
// though the block images themselves did not change: AdMob
// renders 1,124 PNGs in ~8s standalone (PNG encode is half of
// it), overlapped with packaging but stealing CPU from R8/D8 on
// every core-count that matters, phone included. A block PNG is
// a pure function of its SVG text plus the loaded font and the
// rasterizer, and a description edit changes no SVG at all.
//
// This cache stores each rendered PNG under
// sha256(version, font identity, GOOS/GOARCH, svg). A hit writes
// the stored bytes instead of rasterizing + encoding. Combined
// images (blocks.png / components.png) are cached the same way,
// keyed on the ordered hashes of their input PNGs, so a hit
// skips decode + stack + encode of the big stacked image too.
//
// Safety: the stored file name carries the PNG's own SHA-256
// (<key>.<png-sha256>.png) and a hit re-hashes the bytes before
// serving them, so a corrupt or tampered entry is a miss that
// re-renders, never a wrong image. Stores are temp-file + rename
// (a killed build leaves no partial entry). Every cache failure
// is a miss; the cache never fails a build and never changes a
// byte of output — a hit serves exactly the bytes the render
// would have produced, because the key covers every input that
// determines them. blockPNGCacheVersion MUST be bumped when the
// rasterizer, the combined stacking, or PNG encoding changes
// output bytes for the same input (SVG changes need no bump:
// the SVG is in the key; font changes need none either: the
// font identity is in the key).
//
// Bounds: at most maxBlockPNGCacheFiles files /
// maxBlockPNGCacheBytes total, pruned oldest-first (by mtime)
// when a store pushes past either cap — several projects' full
// block sets fit, a phone's storage stays bounded.

const blockPNGCacheVersion = "block-png-v1"

const (
	maxBlockPNGCacheFiles = 16384
	maxBlockPNGCacheBytes = 256 << 20
)

type pngCache struct {
	dir    string
	fontID string

	mu      sync.Mutex
	index   map[string]string // key -> file name (base name)
	scanned bool
	files   int
	bytes   int64
}

// newPNGCache returns a cache rooted at dir, or nil when dir is
// empty (caching disabled — the historical render-everything
// path, byte-identical).
func newPNGCache(dir string) *pngCache {
	if dir == "" {
		return nil
	}
	return &pngCache{dir: dir, fontID: FontIdentity()}
}

func (c *pngCache) blockKey(svg string) string {
	h := sha256.New()
	h.Write([]byte(blockPNGCacheVersion))
	h.Write([]byte{0})
	h.Write([]byte(c.fontID))
	h.Write([]byte{0})
	h.Write([]byte(runtime.GOOS + "/" + runtime.GOARCH))
	h.Write([]byte{0})
	h.Write([]byte(svg))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *pngCache) combinedKey(kind string, inputHashes []string) string {
	h := sha256.New()
	h.Write([]byte(blockPNGCacheVersion))
	h.Write([]byte{0})
	h.Write([]byte("combined"))
	h.Write([]byte{0})
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write([]byte(runtime.GOOS + "/" + runtime.GOARCH))
	for _, ih := range inputHashes {
		h.Write([]byte{0})
		h.Write([]byte(ih))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// scanLocked builds the key -> file index once per generation.
// Entries live in two-hex-char shard dirs so no directory holds
// tens of thousands of files.
func (c *pngCache) scanLocked() {
	if c.scanned {
		return
	}
	c.scanned = true
	c.index = make(map[string]string)
	shards, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, shard := range shards {
		if !shard.IsDir() || len(shard.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(c.dir, shard.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			key, _, ok := strings.Cut(name, ".")
			if !ok || len(key) != 64 || !strings.HasSuffix(name, ".png") {
				continue
			}
			if _, dup := c.index[key]; dup {
				continue
			}
			c.index[key] = filepath.Join(shard.Name(), name)
			c.files++
			if fi, err := e.Info(); err == nil {
				c.bytes += fi.Size()
			}
		}
	}
}

// get returns the verified PNG bytes for key.
func (c *pngCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	c.scanLocked()
	rel, ok := c.index[key]
	c.mu.Unlock()
	if !ok {
		return nil, false
	}
	data, err := os.ReadFile(filepath.Join(c.dir, rel))
	if err != nil {
		return nil, false
	}
	// The file name is <key>.<png-sha256>.png: re-hash before
	// serving so corruption is a miss, never a wrong image.
	base := filepath.Base(rel)
	parts := strings.Split(base, ".")
	if len(parts) != 3 {
		return nil, false
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != parts[1] {
		return nil, false
	}
	return data, true
}

// put stores pngBytes under key (best-effort: any failure just
// means the next build re-renders) and prunes past the caps.
func (c *pngCache) put(key string, pngBytes []byte) {
	sum := sha256.Sum256(pngBytes)
	name := key + "." + hex.EncodeToString(sum[:]) + ".png"
	shard := filepath.Join(c.dir, key[:2])
	if err := os.MkdirAll(shard, 0755); err != nil {
		return
	}
	// Cached block PNGs must not reach the gallery either.
	utils.EnsureNoMedia(c.dir)
	tmp, err := os.CreateTemp(shard, ".tmp-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(pngBytes); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0644)
	if err := os.Rename(tmpName, filepath.Join(shard, name)); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	c.mu.Lock()
	c.scanLocked()
	if _, exists := c.index[key]; !exists {
		c.files++
		c.bytes += int64(len(pngBytes))
	}
	c.index[key] = filepath.Join(key[:2], name)
	over := c.files > maxBlockPNGCacheFiles || c.bytes > maxBlockPNGCacheBytes
	c.mu.Unlock()
	if over {
		c.prune()
	}
}

// prune deletes oldest entries until both caps hold again. It
// runs rarely (only when a store crosses a cap) and deletes
// down to 90% of the caps so it does not run on every store
// after that.
func (c *pngCache) prune() {
	type entry struct {
		path  string
		size  int64
		mtime time.Time
	}
	var entries []entry
	shards, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, shard := range shards {
		if !shard.IsDir() || len(shard.Name()) != 2 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(c.dir, shard.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".png") {
				continue
			}
			fi, err := f.Info()
			if err != nil {
				continue
			}
			entries = append(entries, entry{
				path:  filepath.Join(c.dir, shard.Name(), f.Name()),
				size:  fi.Size(),
				mtime: fi.ModTime(),
			})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].mtime.Before(entries[j].mtime) })
	files := len(entries)
	var bytes int64
	for _, e := range entries {
		bytes += e.size
	}
	targetFiles := maxBlockPNGCacheFiles * 9 / 10
	targetBytes := int64(maxBlockPNGCacheBytes) * 9 / 10
	for _, e := range entries {
		if files <= targetFiles && bytes <= targetBytes {
			break
		}
		if err := os.Remove(e.path); err == nil {
			files--
			bytes -= e.size
		}
	}
	c.mu.Lock()
	c.scanned = false
	c.index = nil
	c.files = 0
	c.bytes = 0
	c.mu.Unlock()
}

// writeBlockPNGCached writes one block PNG to destPath (the .svg
// path, as WriteBlockPNG takes), serving verified cached bytes
// when the SVG is unchanged and rendering + storing otherwise.
func writeBlockPNGCached(destPath, svg string, cache *pngCache) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	pngPath := strings.TrimSuffix(destPath, ".svg") + ".png"
	if cache == nil {
		return RasterizeSVGToPNG([]byte(svg), pngPath)
	}
	key := cache.blockKey(svg)
	if data, ok := cache.get(key); ok {
		return writeBytesAtomic(dir, filepath.Base(pngPath), data)
	}
	img, err := rasterizeSVG([]byte(svg))
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	cache.put(key, buf.Bytes())
	return writeBytesAtomic(dir, filepath.Base(pngPath), buf.Bytes())
}

// writeBytesAtomic writes data to dir/name via temp file + rename,
// preserving an existing file's mode (0644 for a new file) — the
// writePNGAtomic discipline for pre-encoded bytes.
func writeBytesAtomic(dir, name string, data []byte) error {
	tmpFile, err := os.CreateTemp(dir, "blocks-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	dest := filepath.Join(dir, name)
	mode := os.FileMode(0644)
	if fi, err := os.Stat(dest); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
