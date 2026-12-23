package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/services"
)

// ProGuard output cache — the R8 output cache's twin
// (r8_cache.go), added 2026-12-23: R8 builds reused the shrunk
// jar on unchanged inputs, ProGuard builds re-ran the whole
// shrink every time the fingerprint missed (deleted .aix, app
// update, unrelated config touch), which on a phone is the
// same "Still working" wait the R8 cache exists to remove.
//
// Same contract as R8: keyed by everything that can change the
// shrunk bytes, a hit installs the exact final jar + mapping a
// full run produced, any key/store/load failure is a miss and
// never a build failure, -f bypasses. The entry format and
// store/load/prune machinery are shared with the R8 cache
// (tryShrinkCacheHit / storeShrinkCacheResult); only the dir,
// version and key domain differ, so the two shrinkers can never
// serve each other's output.

const proguardCacheVersion = "proguard-cache-v1"

func proguardCacheDir(fs *services.FileService) string {
	if fs == nil {
		return ""
	}
	return filepath.Join(buildstate.SharedCacheDir(fs), "proguard-cache")
}

// computeProguardCacheKey hashes the ProGuard inputs: the
// merged jar as ProGuard sees it (after the split-class strip),
// the effective rules bytes with the class-obfuscation
// dictionary's path normalized out (the path is per-project
// noise; the dictionary CONTENT is hashed separately), the
// ProGuard jars and every -libraryjars entry in order
// (android.jar first, as execProGuard passes them), the
// pipeline logic version, and the JDK. Tool/library hashes come
// from the fingerprint cache.
func (bc *BuildCommand) computeProguardCacheKey(mergedJarPath string, rules []string, dictPath string, pgJars, libraryJars []string, jdk string) (string, error) {
	h := sha256.New()
	line := func(format string, args ...any) {
		fmt.Fprintf(h, format+"\n", args...)
	}
	line(proguardCacheVersion)

	mergedSHA, err := sha256File(mergedJarPath)
	if err != nil {
		return "", fmt.Errorf("hashing the merged jar for the ProGuard cache key: %w", err)
	}
	line("merged:%s", mergedSHA)

	rulesText := strings.Join(rules, "\n")
	if dictPath != "" {
		rulesText = strings.ReplaceAll(rulesText, getShortPath(dictPath), "<class-dictionary>")
		dictSHA, err := sha256File(dictPath)
		if err != nil {
			return "", fmt.Errorf("hashing the class dictionary for the ProGuard cache key: %w", err)
		}
		line("dict:%s", dictSHA)
	}
	line("rules:%x", sha256.Sum256([]byte(rulesText)))

	hc := bc.fileHashCache()
	hashList := func(label string, jars []string) error {
		var shas []string
		for _, jar := range jars {
			sha, err := hc.Hash(jar)
			if err != nil {
				return fmt.Errorf("hashing %s %s for the ProGuard cache key: %w", label, jar, err)
			}
			shas = append(shas, sha)
		}
		line("%s:%s", label, strings.Join(shas, ","))
		return nil
	}
	if err := hashList("pg", pgJars); err != nil {
		return "", err
	}
	if err := hashList("libs", libraryJars); err != nil {
		return "", err
	}

	line("logic:%d", buildstate.PipelineLogicVersion)
	line("jdk:%s", jdk)
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (bc *BuildCommand) tryProguardCacheHit(key, artJarPath, mappingPath string) bool {
	return bc.tryShrinkCacheHit("ProGuard", proguardCacheDir(bc.fs), proguardCacheVersion, key, artJarPath, mappingPath)
}

func (bc *BuildCommand) storeProguardCacheResult(key, artJarPath, mappingPath string) {
	bc.storeShrinkCacheResult("ProGuard", proguardCacheDir(bc.fs), proguardCacheVersion, key, artJarPath, mappingPath)
}
