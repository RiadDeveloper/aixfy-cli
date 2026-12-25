package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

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
// resized artifact file restores just that file (other cache
// first, then direct download, size-verified) instead of
// rejecting the whole snapshot. A dynamic version root (1.+,
// ranges, SNAPSHOT — those can move under the same spelling),
// or an explicit --force, still falls through to the real
// resolver, which re-records the snapshot on success.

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

func resolutionSnapshotKeyFor(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) (resolutionSnapshotKey, bool) {
	for _, coord := range append(append([]string(nil), compileCoords...), providedCoords...) {
		if dynamicVersionRoot(coord) {
			return resolutionSnapshotKey{}, false
		}
	}
	resolverName := cfg.Resolver
	if resolverName == "" {
		resolverName = "gradle"
	}
	return resolutionSnapshotKey{
		Version:      resolutionSnapshotVersion,
		Resolver:     resolverName,
		Compile:      compileCoords,
		Provided:     providedCoords,
		Excludes:     cfg.Excludes,
		Repositories: cfg.Repositories,
		NoSources:    noSources,
	}, true
}

func resolutionSnapshotPath(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) (string, bool) {
	key, ok := resolutionSnapshotKeyFor(cfg, providedCoords, compileCoords, noSources)
	if !ok {
		return "", false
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

// applyResolutionSnapshot populates the project box from the
// shared recorded snapshot when one exists for this exact
// resolution. Artifact files still on disk at their recorded
// size are kept as recorded; a missing or resized file no
// longer rejects the whole snapshot (one pruned jar used to
// send the sync back to a full Gradle re-resolution of a set
// the machine already knew exactly) — only the missing files
// are restored, from the other cache on this machine when it
// holds them, else by direct download, size-verified against
// the record (shared snapshots always record sizes). Reports
// whether the snapshot satisfied the sync; any doubt is a miss
// and the real resolver runs.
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
	if !dc.restoreResolutionSnapshot(cfg, snap, noSources, "on this machine") {
		return false
	}
	// Record again so this project also gains the project-local
	// copy (reinstall survival) with the restored paths.
	dc.recordResolutionSnapshot(cfg, providedCoords, compileCoords, noSources)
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
	// The project-local copy survives an app reinstall that
	// wipes the store (see restoreProjectResolution).
	dc.recordProjectSnapshot(cfg, providedCoords, compileCoords, noSources, snap)
	data, err := json.Marshal(snap)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	_ = replaceFileAtomic(path, data)
}

// Project-local resolution snapshot (2026-12-23 evening).
//
// The shared snapshot above lives in the dependency store, which
// on Android is app-private storage: an uninstall/reinstall (the
// way a replace release often gets installed) wipes the store,
// the snapshots and the embedded Gradle home together, while the
// project in shared storage keeps its .AIXFY box + last_sync.json.
// The box then points at artifact files that no longer exist, so
// the first build after reinstall re-ran the whole embedded
// Gradle resolution — distribution re-extract included — just to
// re-derive a resolution the project already knew exactly, then
// re-downloaded the same closure (phone: AdMob, Resolving 1/3..
// 3/3 + "Preparing offline Gradle distribution...").
//
// So the snapshot is also recorded inside the project
// (.AIXFY/resolution-snapshot.json, shared storage, survives
// reinstall), and a sync whose shared snapshot misses restores
// from it before any resolver runs: artifact files still on disk
// are kept, missing ones are downloaded directly by coordinate
// (parallel, same repository filtering as a normal sync — Google
// groups never waste Central round trips), sizes verified against
// the record when known. No Gradle launch, no distribution
// prepare, no metadata re-walk: the exact recorded resolution,
// byte-for-byte. Any doubt (key mismatch, a download failure, a
// size mismatch) is a miss and the real resolver runs untouched.
//
// Projects synced before this existed have no project snapshot
// yet, so the restore also seeds from the existing box when
// last_sync.json still matches the config and every root is in
// the box: the box IS the last resolution. Sizes of files that
// are already gone are unknown then (0) and their downloads are
// trusted after the resolver's own checksum verification.

type projectResolutionSnapshot struct {
	Key      resolutionSnapshotKey `json:"key"`
	Snapshot resolutionSnapshot    `json:"snapshot"`
}

func (dc *DepsCommand) projectSnapshotPath() string {
	return filepath.Join(dc.fs.DotAIXFYDir(), "resolution-snapshot.json")
}

// recordProjectSnapshot writes the project-local copy. Best
// effort, like the shared record.
func (dc *DepsCommand) recordProjectSnapshot(cfg *config.Config, providedCoords, compileCoords []string, noSources bool, snap resolutionSnapshot) {
	key, ok := resolutionSnapshotKeyFor(cfg, providedCoords, compileCoords, noSources)
	if !ok {
		return
	}
	data, err := json.Marshal(projectResolutionSnapshot{Key: key, Snapshot: snap})
	if err != nil {
		return
	}
	if err := os.MkdirAll(dc.fs.DotAIXFYDir(), 0o755); err != nil {
		return
	}
	_ = replaceFileAtomic(dc.projectSnapshotPath(), data)
}

// loadProjectSnapshot returns the recorded project snapshot when
// its key matches this exact resolution, else seeds one from the
// current box when last_sync.json still matches the config.
func (dc *DepsCommand) loadProjectSnapshot(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) (resolutionSnapshot, bool) {
	key, ok := resolutionSnapshotKeyFor(cfg, providedCoords, compileCoords, noSources)
	if !ok || dc.lib.ExtensionDepsBox == nil {
		return resolutionSnapshot{}, false
	}
	if data, err := os.ReadFile(dc.projectSnapshotPath()); err == nil {
		var proj projectResolutionSnapshot
		if err := json.Unmarshal(data, &proj); err == nil &&
			proj.Snapshot.Version == resolutionSnapshotVersion &&
			len(proj.Snapshot.Artifacts) > 0 &&
			snapshotKeysEqual(proj.Key, key) {
			return proj.Snapshot, true
		}
	}
	// Seed from the box: last_sync must still describe this
	// config, and every root must be in the box.
	metaBytes, err := os.ReadFile(filepath.Join(dc.fs.DotAIXFYDir(), "last_sync.json"))
	if err != nil {
		return resolutionSnapshot{}, false
	}
	var meta SyncMetadata
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		return resolutionSnapshot{}, false
	}
	if !slicesEqual(cfg.Dependencies, meta.Dependencies) ||
		!slicesEqual(cfg.SharedDeps, meta.SharedDeps) ||
		!slicesEqual(cfg.ProvidedDependencies, meta.ProvidedDependencies) ||
		!slicesEqual(cfg.CompileTime, meta.CompileTime) ||
		!slicesEqual(cfg.Override, meta.Overrides) ||
		!slicesEqual(cfg.Excludes, meta.Excludes) ||
		!slicesEqual(cfg.Repositories, meta.Repositories) ||
		cfg.Kotlin.Enabled != meta.KotlinEnabled ||
		cfg.Kotlin.CompilerVersion != meta.KotlinVersion ||
		cfg.Xtend != meta.XtendEnabled ||
		cfg.Resolver != meta.Resolver {
		return resolutionSnapshot{}, false
	}
	triples := dc.boxCoordTriples(dc.lib.ExtensionDepsBox)
	for _, coord := range append(append([]string(nil), compileCoords...), providedCoords...) {
		if !dc.boxHasCoordWithTriples(dc.lib.ExtensionDepsBox, coord, triples) {
			return resolutionSnapshot{}, false
		}
	}
	snap := resolutionSnapshot{
		Version:   resolutionSnapshotVersion,
		Artifacts: make(map[string]resolutionSnapshotEntry),
	}
	for _, boxKey := range dc.lib.ExtensionDepsBox.Keys() {
		art, err := dc.lib.ExtensionDepsBox.Get(boxKey)
		if err != nil || art == nil || art.Coordinate != boxKey || art.ArtifactFile == "" {
			return resolutionSnapshot{}, false
		}
		var size int64
		if fi, err := os.Stat(art.ArtifactFile); err == nil && !fi.IsDir() {
			size = fi.Size()
		}
		snap.Artifacts[boxKey] = resolutionSnapshotEntry{Artifact: *art, Size: size}
	}
	if len(snap.Artifacts) == 0 {
		return resolutionSnapshot{}, false
	}
	return snap, true
}

func snapshotKeysEqual(a, b resolutionSnapshotKey) bool {
	return a.Version == b.Version && a.Resolver == b.Resolver &&
		a.NoSources == b.NoSources &&
		slicesEqual(a.Compile, b.Compile) &&
		slicesEqual(a.Provided, b.Provided) &&
		slicesEqual(a.Excludes, b.Excludes) &&
		slicesEqual(a.Repositories, b.Repositories)
}

// restoreProjectResolution repopulates the store + box from the
// project snapshot: present files kept, missing files restored
// (see restoreResolutionSnapshot). Reports whether the restore
// satisfied the sync; any failure leaves the box untouched and
// the real resolver runs.
func (dc *DepsCommand) restoreProjectResolution(cfg *config.Config, providedCoords, compileCoords []string, noSources bool) bool {
	snap, ok := dc.loadProjectSnapshot(cfg, providedCoords, compileCoords, noSources)
	if !ok {
		return false
	}
	if !dc.restoreResolutionSnapshot(cfg, snap, noSources, "for this project") {
		return false
	}
	dc.recordResolutionSnapshot(cfg, providedCoords, compileCoords, noSources)
	return true
}

// restoreResolutionSnapshot satisfies a sync from one recorded
// snapshot, shared or project-local: files present at their
// recorded size are kept, missing files are restored one by
// one — first from the other cache on this machine (the
// dependency store or Gradle's module cache, whichever holds
// the exact recorded size), else by direct parallel download
// with the recorded size verified. The recorded resolution
// itself is never re-derived: no Gradle launch, no metadata
// re-walk. Any failure leaves the box untouched. origin names
// where the resolution was recorded, for the log line ("on
// this machine" / "for this project").
func (dc *DepsCommand) restoreResolutionSnapshot(cfg *config.Config, snap resolutionSnapshot, noSources bool, origin string) bool {
	type job struct {
		key   string
		entry resolutionSnapshotEntry
	}
	var missing []job
	restored := make(map[string]resolver.Artifact, len(snap.Artifacts))
	for key, entry := range snap.Artifacts {
		art := entry.Artifact
		if art.Coordinate != key || art.ArtifactFile == "" {
			return false
		}
		if fi, err := os.Stat(art.ArtifactFile); err == nil && !fi.IsDir() && fi.Size() > 0 &&
			(entry.Size == 0 || fi.Size() == entry.Size) {
			if art.SourcesJar != "" {
				if _, err := os.Stat(art.SourcesJar); err != nil {
					art.SourcesJar = ""
				}
			}
			restored[key] = art
			continue
		}
		// The recorded path is gone or resized, but the other
		// cache on this machine may hold the exact file (the
		// box pointed into Gradle's module cache and that was
		// cleared, while the store mirror survived — or the
		// reverse). Reuse it before downloading anything.
		if coord, err := resolver.ParseArtifactCoordinate(art.Coordinate); err == nil {
			if cached := findCachedArtifactFile(coord, art.Packaging, entry.Size); cached != "" {
				art.ArtifactFile = cached
				if art.SourcesJar != "" {
					if _, err := os.Stat(art.SourcesJar); err != nil {
						art.SourcesJar = ""
					}
				}
				restored[key] = art
				continue
			}
		}
		missing = append(missing, job{key: key, entry: entry})
	}
	if len(missing) > 0 {
		sort.Slice(missing, func(i, j int) bool { return missing[i].key < missing[j].key })
		var totalBytes int64
		for _, j := range missing {
			totalBytes += j.entry.Size
		}
		if totalBytes > 0 {
			dc.lgr.Info(fmt.Sprintf("Libraries were already resolved %s — restoring %d missing file%s (%s), no Gradle.", origin, len(missing), plural(len(missing)), formatBytes(totalBytes)))
		} else {
			dc.lgr.Info(fmt.Sprintf("Libraries were already resolved %s — restoring %d missing file%s, no Gradle.", origin, len(missing), plural(len(missing))))
		}
		res := resolver.NewArtifactResolver(cfg.Repositories)
		wireResolverWarn(res, dc.lgr)
		defer res.CloseHttpConn()
		tracker := newDownloadTracker(dc.lgr, len(missing), false).withEntryCap(len(missing))
		res.OnDownloadProgress = tracker.progress
		res.OnDownload = tracker.downloaded
		type result struct {
			key string
			art resolver.Artifact
			err error
		}
		jobs := make(chan job)
		results := make(chan result, len(missing))
		var wg sync.WaitGroup
		for i := 0; i < parallelDownloadWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobs {
					art := j.entry.Artifact
					path, err := res.DownloadArtifact(art)
					if err != nil {
						results <- result{key: j.key, err: err}
						continue
					}
					if j.entry.Size > 0 {
						fi, err := os.Stat(path)
						if err != nil || fi.Size() != j.entry.Size {
							results <- result{key: j.key, err: fmt.Errorf("restored %s has a different size than recorded", j.key)}
							continue
						}
					}
					art.ArtifactFile = path
					if !noSources && art.Packaging != "pom" && art.SourcesJar != "" {
						if srcPath, err := res.DownloadSourcesJar(art); err == nil && srcPath != "" {
							art.SourcesJar = srcPath
						} else {
							art.SourcesJar = ""
						}
					} else if art.SourcesJar != "" {
						if _, err := os.Stat(art.SourcesJar); err != nil {
							art.SourcesJar = ""
						}
					}
					results <- result{key: j.key, art: art}
				}
			}()
		}
		for _, j := range missing {
			jobs <- j
		}
		close(jobs)
		wg.Wait()
		close(results)
		res.OnDownloadProgress = nil
		res.OnDownload = nil
		tracker.finish()
		for r := range results {
			if r.err != nil {
				dc.lgr.Warn(fmt.Sprintf("Could not restore %s directly (%v) — resolving the normal way instead.", r.key, r.err))
				return false
			}
			restored[r.key] = r.art
		}
	}
	keep := make(map[string]bool, len(restored))
	for key := range restored {
		keep[key] = true
	}
	if err := dc.lib.ExtensionDepsBox.PutAll(restored); err != nil {
		return false
	}
	if err := dc.lib.ExtensionDepsBox.Retain(keep); err != nil {
		return false
	}
	if len(missing) == 0 {
		noun := "artifacts"
		if len(restored) == 1 {
			noun = "artifact"
		}
		dc.lgr.Info(fmt.Sprintf("Libraries already resolved %s — %d %s from cache, no Gradle, no download.", origin, len(restored), noun))
	}
	return true
}
