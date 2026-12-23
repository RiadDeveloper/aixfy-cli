package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// Cross-project resolution snapshot cache (2026-12-23).
//
// The dependency box and last_sync.json are per-project
// (.AIXFY/), so a NEW project declaring libraries another
// project already resolved re-ran the whole sync — on Android
// that meant launching embedded Gradle (JVM + Gradle cold
// start, no daemon) purely to re-derive a result the machine
// already knew, even with every artifact cached. The user hit
// exactly that building fresh Kotlin/Xtend projects.
//
// After a successful project sync, the exact resolved artifact
// set (the box contents: coordinates, scopes, edges, files) is
// recorded in the shared dependency store, keyed by everything
// that determines the resolution: the compile/provided roots in
// order, excludes, repositories, the effective resolver and
// the sources flag. A later sync with the same key whose
// artifact files are all still on disk populates the box from
// the snapshot: zero Gradle launch, zero download, byte-for-byte
// the resolution the configured resolver produced last time
// (no resolver switch, so no version/scope drift). A missing or
// resized artifact file, a dynamic version root (1.+, ranges,
// SNAPSHOT — those can move under the same spelling), or an
// explicit --force all fall through to the real resolver, which
// re-records the snapshot on success.

const resolutionSnapshotVersion = 1

type resolutionSnapshotKey struct {
	Version      int      `json:"version"`
	Resolver     string   `json:"resolver"`
	Compile      []string `json:"compile"`
	Provided     []string `json:"provided"`
	Excludes     []string `json:"excludes"`
	Repositories []string `json:"repositories"`
	NoSources    bool     `json:"no_sources"`
}

type resolutionSnapshotEntry struct {
	Artifact resolver.Artifact `json:"artifact"`
	Size     int64             `json:"size"`
}

type resolutionSnapshot struct {
	Version   int                                `json:"version"`
	Artifacts map[string]resolutionSnapshotEntry `json:"artifacts"`
}

// dynamicVersionRoot reports whether a root coordinate can
// resolve differently over time under the same spelling.
func dynamicVersionRoot(coord string) bool {
	c, err := resolver.ParseArtifactCoordinate(strings.TrimSpace(coord))
	if err != nil {
		return true
	}
	v := c.Version
	return strings.ContainsAny(v, "+[]()") ||
		strings.HasSuffix(strings.ToUpper(v), "SNAPSHOT") ||
		strings.EqualFold(v, "latest") ||
		strings.EqualFold(v, "release")
}

func resolutionSnapshotPath(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) (string, bool) {
	for _, coord := range append(append([]string(nil), compileCoords...), providedCoords...) {
		if dynamicVersionRoot(coord) {
			return "", false
		}
	}
	resolverName := cfg.Resolver
	if resolverName == "" {
		resolverName = "gradle"
	}
	key := resolutionSnapshotKey{
		Version:      resolutionSnapshotVersion,
		Resolver:     resolverName,
		Compile:      compileCoords,
		Provided:     providedCoords,
		Excludes:     cfg.Excludes,
		Repositories: cfg.Repositories,
		NoSources:    noSources,
	}
	data, err := json.Marshal(key)
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(data)
	store := resolver.DefaultLocalRepository().RepositoryPath
	if store == "" {
		return "", false
	}
	return filepath.Join(store, ".aixfy-resolutions", hex.EncodeToString(sum[:])+".json"), true
}

// applyResolutionSnapshot populates the project box from a
// recorded snapshot when one exists for this exact resolution
// and every artifact file is still on disk at its recorded
// size. Reports whether the snapshot was applied; any doubt is
// a miss and the real resolver runs.
func (dc *DepsCommand) applyResolutionSnapshot(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) bool {
	path, ok := resolutionSnapshotPath(cfg, providedCoords, compileCoords, noSources)
	if !ok || dc.lib.ExtensionDepsBox == nil {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var snap resolutionSnapshot
	if err := json.Unmarshal(data, &snap); err != nil || snap.Version != resolutionSnapshotVersion || len(snap.Artifacts) == 0 {
		return false
	}
	toPut := make(map[string]resolver.Artifact, len(snap.Artifacts))
	keep := make(map[string]bool, len(snap.Artifacts))
	for key, entry := range snap.Artifacts {
		art := entry.Artifact
		if art.Coordinate != key || art.ArtifactFile == "" {
			return false
		}
		fi, err := os.Stat(art.ArtifactFile)
		if err != nil || fi.IsDir() || fi.Size() == 0 || (entry.Size > 0 && fi.Size() != entry.Size) {
			return false
		}
		if art.SourcesJar != "" {
			if _, err := os.Stat(art.SourcesJar); err != nil {
				art.SourcesJar = ""
			}
		}
		toPut[key] = art
		keep[key] = true
	}
	if err := dc.lib.ExtensionDepsBox.PutAll(toPut); err != nil {
		return false
	}
	if err := dc.lib.ExtensionDepsBox.Retain(keep); err != nil {
		return false
	}
	noun := "artifacts"
	if len(toPut) == 1 {
		noun = "artifact"
	}
	dc.lgr.Info(fmt.Sprintf("Libraries already resolved on this machine — %d %s from cache, no Gradle, no download.", len(toPut), noun))
	return true
}

// recordResolutionSnapshot stores the just-synced box as the
// snapshot for this resolution. Best effort: a failure only
// means the next project re-resolves the slow way.
func (dc *DepsCommand) recordResolutionSnapshot(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) {
	path, ok := resolutionSnapshotPath(cfg, providedCoords, compileCoords, noSources)
	if !ok || dc.lib.ExtensionDepsBox == nil {
		return
	}
	snap := resolutionSnapshot{
		Version:   resolutionSnapshotVersion,
		Artifacts: make(map[string]resolutionSnapshotEntry),
	}
	for _, key := range dc.lib.ExtensionDepsBox.Keys() {
		art, err := dc.lib.ExtensionDepsBox.Get(key)
		if err != nil || art == nil || art.ArtifactFile == "" {
			return
		}
		fi, err := os.Stat(art.ArtifactFile)
		if err != nil || fi.IsDir() || fi.Size() == 0 {
			return
		}
		snap.Artifacts[key] = resolutionSnapshotEntry{Artifact: *art, Size: fi.Size()}
	}
	if len(snap.Artifacts) == 0 {
		return
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = replaceFileAtomic(path, data)
}
