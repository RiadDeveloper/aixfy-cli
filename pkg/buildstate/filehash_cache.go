package buildstate

import (
	"aixfy/pkg/services"
)

// FileHashCache is a read-only view of the shared fingerprint cache
// (S8: <install>/cache/fingerprint-cache.json). It answers "what is
// the SHA-256 of this file" without re-hashing when the fingerprint
// pass already hashed the file this build (same (size, mtime) still
// matches) — the R8 output cache (T1) keys on ~80 tool/library jars
// plus the R8 jar and android.jar, and hashing those ~90 MB from
// scratch on every R8 build would cost ~1s sandbox, more on the
// phone, for a key that is almost always a cache lookup.
//
// A miss hashes the file directly (HashFile) and does NOT save: the
// cache file belongs to ComputeFingerprint, which loads, populates
// and saves it once per build. A corrupt or missing cache file just
// means every lookup hashes directly — never an error, never a
// build failure. The validation hole is the fingerprint cache's own:
// a file whose content changed while keeping size+mtime serves its
// old hash — the same hole the incremental-build skip already has,
// so the R8 cache is never weaker than the skip decision.
type FileHashCache struct {
	fc *fingerprintCache
}

// LoadFileHashCache loads the shared fingerprint cache once for
// repeated Hash lookups. fs may be nil (tests): the cache is then
// empty and every lookup hashes directly.
func LoadFileHashCache(fs *services.FileService) *FileHashCache {
	if fs == nil {
		return &FileHashCache{fc: &fingerprintCache{files: make(map[string]cacheEntry)}}
	}
	return &FileHashCache{fc: loadFingerprintCache(fs)}
}

// Hash returns the SHA-256 hex of path: the cached hash when the
// cached (size, mtime) still matches the file on disk, a fresh hash
// otherwise. Any failure (missing file, unreadable file, hash error)
// is an error — the caller decides whether that disables its cache
// or fails loudly; Hash itself never fails the build.
func (c *FileHashCache) Hash(path string) (string, error) {
	if c == nil || c.fc == nil {
		_, sha, err := HashFile(path)
		return sha, err
	}
	_, sha, err := c.fc.hashFile(path)
	return sha, err
}
