package resolver

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ArtifactResolver struct {
	repos     []Repository
	localRepo *LocalRepository
	// bundledRepos are read-only Maven-layout directories shipped
	// inside the tool tree holding the closures a default project
	// resolves: compilers/xtend-runtime (the empty-Xtend-project
	// closure: 10 runtime jars + the 17 POMs their resolution
	// walks) and compilers/kotlin-runtime (kotlin-stdlib at the
	// bundled Kotlin version + org.jetbrains:annotations, for a
	// project that declares the stdlib explicitly — the old
	// template shape — instead of relying on the build merging
	// the bundled jar). Each is a second local cache, NOT a
	// remote repository: a hit here is served exactly like a
	// local-store hit — IsCached counts it, DownloadArtifact
	// returns it without firing OnDownload, and resolvePomChain
	// reads its POMs without touching the network — so a fresh
	// install's default build downloads zero files.
	// Version-specific Maven paths mean an override to another
	// version misses here and falls through to the remotes as
	// before; an absent bundled dir (old installs, tests) leaves
	// the list shorter and changes nothing. The bundled files are
	// byte-identical to what Maven Central serves (copied from
	// the store with Central-verified .sha1 sidecars), so pins
	// stay identical. Set by NewArtifactResolver from the store's
	// home dir, or directly by SetBundledRepository /
	// AddBundledRepository.
	bundledRepos []*LocalRepository
	// Offline, when set, forbids every remote repository fetch:
	// resolution and downloads serve only from the local store
	// and the bundled tree, and a miss fails loudly instead of
	// downloading. The commands layer sets it for a default
	// (no user-declared dependency) Xtend project, whose whole
	// closure ships bundled — a gap in that bundle is a broken
	// install, never a reason to silently download from Central
	// (zero-download fresh setup, 2026-12-14). Explicit commands
	// that exist to touch the network (deps outdated) never set
	// it, and a sync with real user dependencies leaves it off.
	Offline bool
	// OnDownload, when set, is called with the coordinate of every
	// artifact file actually fetched from a remote repository — a
	// local-store hit does not call it — so a sync can show live
	// download progress instead of minutes of silence while the
	// resolver works. Called after the download completes, so the
	// line is honest about what landed; sources jars report as
	// "<coordinate> (sources)".
	OnDownload func(coordinate string)
	// OnWarn, when set, receives warning messages that used to go
	// straight to stderr as raw "Warning: ..." lines — mid-build,
	// mid-sync, with no Logger prefix, and even in --format=json
	// mode. The commands layer sets it to lgr.Warn, so warnings
	// get the "⚠ warn" prefix, the task indent, and JSON-mode
	// handling like every other warning. Nil keeps the old raw
	// stderr line, so library-style uses and tests that never set
	// it behave exactly as before. The remote repositories' own
	// hook is wired to this one by NewArtifactResolver (see
	// below); the Pom parser reports through ParseWarnings on the
	// Pom instead (it has no resolver to call).
	OnWarn func(msg string)
	// OnDownloadProgress, when set, is called while an artifact
	// file downloads: (coordinate — "<coordinate> (sources)" for
	// a sources jar — file name, bytes read so far, total bytes
	// from Content-Length, or -1 when the server sends none). It
	// fires only for artifact/source files the resolver is
	// downloading, never for POMs, metadata or checksum sidecars,
	// and never for a local-store hit — the per-file progress
	// behind the sync's live summary line. Throttled upstream
	// (~100ms) plus a final call at EOF.
	OnDownloadProgress func(coordinate, fileName string, downloaded, total int64)
	// OnPomResolved, when set, is called with the coordinate of
	// every artifact whose POM the resolver just resolved — once
	// per graph node, in walk order, so a sync can show resolution
	// progress instead of minutes of silence while the transitive
	// graph is walked. A node already resolved in this run does
	// not call it again (the memoised early return skips the
	// fetch), and a POM served from the local store still calls
	// it: the event means "this node is resolved now", not "this
	// POM was downloaded". Nil keeps the old silence, so
	// library-style uses and tests that never set it behave
	// exactly as before.
	OnPomResolved func(coordinate string)
	// IgnoreMissingSourcesMarkers, when set, makes
	// DownloadSourcesJar re-probe the repositories for a
	// -sources.jar a previous sync recorded as absent (see the
	// missing-sources marker below) instead of trusting that
	// record. The commands layer sets it on a forced sync
	// (`aixfy sync --force`): a sources jar published after the
	// first check is found again, and a jar that is still absent
	// re-records the marker. A plain sync leaves it false, so a
	// warm sync never pays a round-trip for a jar already known
	// not to exist.
	IgnoreMissingSourcesMarkers bool
	// fetchProgressPaths maps a repo-relative fetch path to the
	// display coordinate of the artifact file being downloaded
	// there (or "<coordinate> (sources)" for a sources jar).
	// Download workers register before fetching and unregister
	// after, so a fetch event for a path in the map is a genuine
	// artifact download and anything else (POMs, metadata,
	// checksums) is ignored. Guarded by fetchProgressMu:
	// downloads run in parallel.
	fetchProgressPaths map[string]string
	fetchProgressMu    sync.Mutex
	alreadyResolved    map[string]bool
	// inProgress tracks the coordinates on the current ResolveArtifact
	// recursion stack. alreadyResolved is only set after the recursive
	// calls return, so without this a dependency cycle (a -> b -> a)
	// recursed until the process died with a stack overflow.
	inProgress map[string]bool
}

func NewArtifactResolver(userRepos []string) *ArtifactResolver {
	local := DefaultLocalRepository()

	var repos []Repository
	for _, repoURL := range userRepos {
		repos = append(repos, NewRemoteRepository(repoURL, "custom", local))
	}

	// Default repos. Google's Maven Central mirror is last: Central stays
	// primary, but when it rate-limits the shared CI egress IP (HTTP 429
	// from both repo1 and repo.maven.apache.org), the build still succeeds
	// through the mirror instead of failing outright.
	defaultRepos := []string{
		"https://repo1.maven.org/maven2",
		"https://dl.google.com/dl/android/maven2",
		"https://repo.maven.apache.org/maven2",
		"https://maven-central.storage-download.googleapis.com/maven2",
	}
	for _, dRepo := range defaultRepos {
		repos = append(repos, NewRemoteRepository(dRepo, "default", local))
	}

	ar := &ArtifactResolver{
		repos:              repos,
		localRepo:          local,
		alreadyResolved:    make(map[string]bool),
		inProgress:         make(map[string]bool),
		fetchProgressPaths: make(map[string]string),
	}
	// The bundled Xtend runtime lives next to the store, under the
	// same install root: <home>/compilers/xtend-runtime (old layout:
	// <home>/lib/compilers/xtend-runtime). The store itself is
	// <home>/dependencies (or the old <home>/repository), so its
	// parent IS the install root — no env re-reading, no second
	// tool-tree probe. A per-user store (~/.aixfy/dependencies)
	// has no bundled dir next to it, so the probe simply finds
	// nothing there and the resolver behaves as before.
	ar.AddBundledRepository(bundledRuntimeDir(local.RepositoryPath, "xtend-runtime"))
	ar.AddBundledRepository(bundledRuntimeDir(local.RepositoryPath, "kotlin-runtime"))
	ar.AddBundledRepository(bundledRuntimeDir(local.RepositoryPath, "common-runtime"))
	// Forward each remote repo's fetch progress into the resolver's
	// own progress hook: the repo reports by path, the resolver
	// translates the path to the downloading artifact's coordinate
	// (reportFetchProgress) and drops everything it did not
	// register — POMs, metadata, checksum sidecars. The repo's
	// warnings take the same road: rr.OnWarn forwards to ar.warn,
	// which reads ar.OnWarn at call time, so a hook set later by
	// the commands layer still catches repo warnings.
	for _, repo := range ar.repos {
		if rr, ok := repo.(*RemoteRepository); ok {
			rr.OnFetchProgress = ar.reportFetchProgress
			rr.OnWarn = ar.warn
		}
	}
	return ar
}

// SetBundledRepository replaces the resolver's bundled
// repositories with the single read-only Maven-layout directory
// dir (see the bundledRepos field). An empty dir or a dir that
// does not exist clears the list, so a missing bundled tree is
// plain downloads as today. Tests call it directly with a
// fixture dir; production code adds the install tree's bundled
// dirs with AddBundledRepository.
func (ar *ArtifactResolver) SetBundledRepository(dir string) {
	ar.bundledRepos = nil
	ar.AddBundledRepository(dir)
}

// AddBundledRepository appends one read-only Maven-layout
// bundled directory to the resolver (see the bundledRepos
// field). An empty or missing dir is skipped: a partial install
// simply has one bundled closure fewer, and the commands layer
// names the broken install when a default project needs it.
func (ar *ArtifactResolver) AddBundledRepository(dir string) {
	if dir == "" {
		return
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	ar.bundledRepos = append(ar.bundledRepos, NewLocalRepository(dir, "bundled"))
}

// bundledHas reports whether any bundled repository holds the
// repo-relative path.
func (ar *ArtifactResolver) bundledHas(path string) bool {
	for _, repo := range ar.bundledRepos {
		if repo.Has(path) {
			return true
		}
	}
	return false
}

// remoteRepos is the remote repository list a fetch may consult:
// empty when Offline is set, so every fetch site that ranges over
// it becomes local-only without each one re-checking the flag.
func (ar *ArtifactResolver) remoteRepos() []Repository {
	if ar.Offline {
		return nil
	}
	return ar.repos
}

// remoteReposFor is remoteRepos minus the repositories that
// never carry this group (Central for androidx, play-services,
// Firebase and friends). Asking them first is a guaranteed 404
// round trip per file on a slow phone link. Custom repositories
// are never skipped.
func (ar *ArtifactResolver) remoteReposFor(group string) []Repository {
	repos := ar.remoteRepos()
	if !googleOnlyGroup(group) {
		return repos
	}
	var out []Repository
	for _, repo := range repos {
		if !skipRepoForGroup(repo, group) {
			out = append(out, repo)
		}
	}
	return out
}

// bundledRuntimeDir finds a bundled runtime closure
// (compilers/<name>: xtend-runtime, kotlin-runtime) under an
// install root: <storeParent>/compilers/<name> in the new
// layout, <storeParent>/lib/compilers/<name> in the old one.
// storePath is the local store's path (<home>/dependencies or
// <home>/repository), so its parent is the install root. ""
// when neither layout exists.
func bundledRuntimeDir(storePath, name string) string {
	home := filepath.Dir(storePath)
	for _, cand := range []string{
		filepath.Join(home, "compilers", name),
		filepath.Join(home, "lib", "compilers", name),
	} {
		if fi, err := os.Stat(cand); err == nil && fi.IsDir() {
			return cand
		}
	}
	return ""
}

// warn routes a warning through OnWarn when set, or to raw stderr
// ("Warning: ...") when not — the old behavior, kept so a resolver
// used without a Logger still says something instead of swallowing
// the warning.
func (ar *ArtifactResolver) warn(msg string) {
	if ar.OnWarn != nil {
		ar.OnWarn(msg)
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: %s\n", msg)
}

// registerFetchProgress records that the artifact file at path is
// being downloaded under display coordinate coord, so fetch
// progress events for that path reach OnDownloadProgress. The map
// is created lazily: tests build ArtifactResolver literals
// directly, without NewArtifactResolver's initialization.
func (ar *ArtifactResolver) registerFetchProgress(path, coord string) {
	ar.fetchProgressMu.Lock()
	if ar.fetchProgressPaths == nil {
		ar.fetchProgressPaths = make(map[string]string)
	}
	ar.fetchProgressPaths[path] = coord
	ar.fetchProgressMu.Unlock()
}

// unregisterFetchProgress drops a path registered by
// registerFetchProgress. Safe on a nil map.
func (ar *ArtifactResolver) unregisterFetchProgress(path string) {
	ar.fetchProgressMu.Lock()
	delete(ar.fetchProgressPaths, path)
	ar.fetchProgressMu.Unlock()
}

// ArtifactPath returns the repo-relative fetch path of an
// artifact's file (timestamp-resolved for snapshots) — the same
// path DownloadArtifact fetches. The sync uses it for its
// up-front cache probe without downloading anything.
func (ar *ArtifactResolver) ArtifactPath(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}
	path, err := ar.resolveSnapshotPath(coord, art.Packaging)
	if err != nil {
		if !errors.Is(err, errSnapshotMetadataMissing) {
			return "", err
		}
		path = coord.ArtifactFilePath(art.Packaging)
	}
	return path, nil
}

// ArtifactSourcesPath returns the repo-relative fetch path of an
// artifact's sources jar — the same path DownloadSourcesJar
// fetches.
func (ar *ArtifactResolver) ArtifactSourcesPath(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}
	return ar.artifactSourcesPath(coord)
}

// artifactSourcesPath is the path computation behind
// ArtifactSourcesPath, factored out of DownloadSourcesJar so the
// probe and the download agree on the path.
func (ar *ArtifactResolver) artifactSourcesPath(coord ArtifactCoordinate) (string, error) {
	path := coord.ArtifactFilePath("jar")
	// Replace suffix with -sources.jar
	sourcesPath := strings.TrimSuffix(path, ".jar") + "-sources.jar"
	if coord.IsSnapshot() {
		// FP2-8: a snapshot's sources publish under the timestamped
		// name, never the literal -SNAPSHOT name — resolve it like
		// DownloadArtifact does, with the sources classifier
		// ("sources", or "<classifier>-sources" for a classified
		// artifact). The literal path above 404d on every snapshot
		// and the failure was swallowed in both callers, so the
		// artifact kept pointing at a nonexistent literal file.
		// Only "no metadata here" falls back to the literal path;
		// a real metadata error propagates, like DownloadArtifact.
		sourcesCoord := coord
		if sourcesCoord.Classifier == "" {
			sourcesCoord.Classifier = "sources"
		} else {
			sourcesCoord.Classifier += "-sources"
		}
		if resolved, err := ar.resolveSnapshotPath(sourcesCoord, "jar"); err == nil {
			sourcesPath = resolved
		} else if !errors.Is(err, errSnapshotMetadataMissing) {
			return "", err
		}
	}
	return sourcesPath, nil
}

// reportFetchProgress is the sink for RemoteRepository fetch
// events: it translates a repo-relative path into the display
// coordinate of the artifact file being downloaded there and
// forwards the event to OnDownloadProgress. Paths that no
// download registered (POMs, metadata, checksum sidecars) are
// ignored, so a progress listener only ever sees artifact files.
func (ar *ArtifactResolver) reportFetchProgress(path string, downloaded, total int64) {
	ar.fetchProgressMu.Lock()
	coord, ok := ar.fetchProgressPaths[path]
	ar.fetchProgressMu.Unlock()
	if !ok || ar.OnDownloadProgress == nil {
		return
	}
	fileName := path
	if i := strings.LastIndex(path, "/"); i >= 0 {
		fileName = path[i+1:]
	}
	ar.OnDownloadProgress(coord, fileName, downloaded, total)
}

// IsCached reports whether the artifact's file is already in the
// local store (present, non-empty, under the fetch limit). A
// checksum-failed cache entry still counts here — the download
// re-fetches it and reports it as downloaded.
// fetchRawFromCache tries one local cache (the store, then the
// bundled tree) for a raw path, verifying the bytes against its
// checksum sidecar first (F2). Returns (nil, nil) on a plain miss;
// on a checksum mismatch it warns and returns the mismatch as the
// error, so the caller falls through to the next cache or the
// remotes. label is "cached" for the store, "bundled" for the
// bundled tree, so the warning names where the bad file came from.
func (ar *ArtifactResolver) fetchRawFromCache(repo *LocalRepository, path, label string) (*FetchResult, error) {
	res, err := repo.FetchRaw(path)
	if err != nil || res == nil {
		return nil, err
	}
	if verr := repo.verifyCached(path, res.Content); verr != nil {
		// A bundled jar is repacked at setup (stored entries in
		// the APK, deflated back on the phone), so its bytes
		// differ from the published jar while every entry is
		// identical. The .sha1 sidecar still names the published
		// bytes, so the check fails on a good jar and an offline
		// build dies. A valid zip from the bundled tree is the
		// setup-verified content: rewrite its sidecars to match
		// and serve it. Anything else keeps the old behaviour.
		if label == "bundled" && repairRepackedSidecars(repo, path, res.Content) {
			return res, nil
		}
		if ar.Offline {
			ar.warn(fmt.Sprintf("%s %s failed checksum (%v) — offline, so it is not re-downloaded.", label, path, verr))
		} else {
			ar.warn(fmt.Sprintf("%s %s failed checksum (%v) — re-downloading.", label, path, verr))
		}
		return nil, verr
	}
	return res, nil
}

// repairRepackedSidecars rewrites the checksum sidecars next to
// a bundled zip-like file so they match the repacked bytes on
// disk. Reports false when the content is not a readable zip,
// so a genuinely corrupt bundled file still fails loudly.
func repairRepackedSidecars(repo *LocalRepository, path string, content []byte) bool {
	lower := strings.ToLower(path)
	if !strings.HasSuffix(lower, ".jar") && !strings.HasSuffix(lower, ".zip") && !strings.HasSuffix(lower, ".aar") {
		return false
	}
	if _, err := zip.NewReader(bytes.NewReader(content), int64(len(content))); err != nil {
		return false
	}
	sums := map[string]string{
		".sha256": computeSHA256(content),
		".sha512": computeSHA512(content),
		".sha1":   computeSHA1(content),
		".md5":    computeMD5(content),
	}
	for ext, sum := range sums {
		sidecar := filepath.Join(repo.RepositoryPath, path+ext)
		if _, err := os.Stat(sidecar); err == nil {
			_ = os.WriteFile(sidecar, []byte(sum+"\n"), 0644)
		}
	}
	return true
}

// fetchPomFromCache is fetchRawFromCache for a coordinate's POM.
func (ar *ArtifactResolver) fetchPomFromCache(repo *LocalRepository, coord ArtifactCoordinate, label string) (*FetchResult, error) {
	res, err := repo.FetchPom(coord)
	if err != nil || res == nil {
		return nil, err
	}
	if verr := repo.verifyCached(coord.PomPath(), res.Content); verr != nil {
		if ar.Offline {
			ar.warn(fmt.Sprintf("%s %s failed checksum (%v) — offline, so it is not re-downloaded.", label, coord.PomPath(), verr))
		} else {
			ar.warn(fmt.Sprintf("%s %s failed checksum (%v) — re-downloading.", label, coord.PomPath(), verr))
		}
		return nil, verr
	}
	return res, nil
}

func (ar *ArtifactResolver) IsCached(art Artifact) bool {
	path, err := ar.ArtifactPath(art)
	if err != nil {
		return false
	}
	if ar.localRepo.Has(path) {
		return true
	}
	// A bundled artifact counts as cached: the sync totals line
	// reads "10 cached, 0 to download" on a fresh install instead
	// of promising 10 downloads that never happen.
	return ar.bundledHas(path)
}

// IsBundledArtifact reports whether the artifact file itself
// ships in the bundled tree (compilers/xtend-runtime). Its
// sources jar is not bundled and is never downloaded: the
// bundled closure is build machinery, not a project dependency
// the editor attaches sources for, and a plain sync used to
// fetch (or 404-probe) a -sources.jar for every bundled jar on
// a fresh install — the exact downloads the bundle exists to
// prevent. DownloadSourcesJar enforces the skip; the sync
// totals use this to count the skipped sources honestly.
func (ar *ArtifactResolver) IsBundledArtifact(art Artifact) bool {
	path, err := ar.ArtifactPath(art)
	if err != nil {
		return false
	}
	return ar.bundledHas(path)
}

// VerifyBundledClosure proves the bundled tree alone can resolve
// the given roots: every POM in the walk and every artifact file
// in the closure must be present in the bundled repository. The
// probe resolver's local store is an empty temp dir and it is
// Offline, so neither the user's store nor the network can mask a
// gap in the bundle. The commands layer runs this before a sync
// that includes the bundled Xtend runtime roots alongside real
// user dependencies: the Gradle/Maven script lists remote
// repositories after the bundled file repo, so without this check
// a missing bundled jar would silently download from Central
// instead of naming the broken install. Nothing is downloaded or
// written to the real store.
func (ar *ArtifactResolver) VerifyBundledClosure(coords []string) error {
	if len(ar.bundledRepos) == 0 {
		return fmt.Errorf("no bundled repository (compilers/xtend-runtime, compilers/kotlin-runtime, compilers/common-runtime) was found in the install tree")
	}
	empty, err := os.MkdirTemp("", "aixfy-bundled-verify-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(empty)
	probe := &ArtifactResolver{
		localRepo:       NewLocalRepository(empty, "verify"),
		bundledRepos:    ar.bundledRepos,
		Offline:         true,
		alreadyResolved: make(map[string]bool),
		inProgress:      make(map[string]bool),
	}
	for _, coord := range coords {
		arts, err := probe.ResolveArtifact(coord, ScopeCompile, nil)
		if err != nil {
			return err
		}
		for _, art := range arts {
			if art.Packaging == "pom" {
				continue
			}
			if !probe.IsBundledArtifact(art) {
				return fmt.Errorf("bundled artifact %s is missing from the bundled runtime trees (compilers/xtend-runtime, compilers/kotlin-runtime, compilers/common-runtime)", art.Coordinate)
			}
		}
	}
	return nil
}

// IsSourcesCached is IsCached for the sources jar.
func (ar *ArtifactResolver) IsSourcesCached(art Artifact) bool {
	path, err := ar.ArtifactSourcesPath(art)
	if err != nil {
		return false
	}
	if ar.localRepo.Has(path) {
		return true
	}
	return ar.bundledHas(path)
}

func (ar *ArtifactResolver) CloseHttpConn() {
	for _, repo := range ar.repos {
		repo.Close()
	}
}

// ListVersions returns all known versions of an artifact, ascending,
// merged across the configured repositories (custom + defaults). Used
// by `aixfy deps outdated`.
func (ar *ArtifactResolver) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	composite := NewCompositeRepository(ar.repos, "outdated")
	return composite.ListVersions(groupId, artifactId)
}

// maxParentDepth bounds parent-POM recursion (a cycle used to recurse
// forever until the stack ran out), and maxRelocations bounds
// distributionManagement relocation hops.
const (
	maxParentDepth = 50
	maxRelocations = 5
)

func (ar *ArtifactResolver) resolvePomAndParents(coordinate string) ([]Pom, error) {
	return ar.resolvePomChain(coordinate, make(map[string]bool), 0, 0)
}

// localAttempt describes a failed local-cache lookup in one line.
func localAttempt(err error) string {
	if err != nil {
		return "local: " + err.Error()
	}
	return "local: not found"
}

// repoAttempt describes one failed repository fetch in one line: where
// it looked and why it failed (a miss is a 404; anything else carries
// the fetch error). The location is sanitized so a repo URL carrying
// credentials never lands in an error message.
func repoAttempt(repo Repository, err error) string {
	loc := strings.TrimSuffix(sanitizeURL(repo.Location()), "/")
	if err != nil {
		return loc + ": " + err.Error()
	}
	return loc + ": not found (404)"
}

// resolvePomChain resolves one POM plus its parent chain. visited tracks
// every coordinate already on this chain (a repeated coordinate is a
// parent cycle); depth bounds the chain length.
func (ar *ArtifactResolver) resolvePomChain(coordinate string, visited map[string]bool, depth, relocations int) ([]Pom, error) {
	if depth > maxParentDepth {
		return nil, fmt.Errorf("parent POM chain for %s is too deep (>%d) — likely a cycle", coordinate, maxParentDepth)
	}
	if visited[coordinate] {
		return nil, fmt.Errorf("parent POM cycle detected at %s", coordinate)
	}
	visited[coordinate] = true

	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return nil, err
	}

	var pomFileContent []byte
	localPomPath := ""
	var attempts []string
	// Try local repo first. A local hit is verified against its
	// checksum sidecar first (F2): a corrupt or half-written POM
	// in the local store used to be served unchecked, because
	// verifyCached only ran on the remote path. On mismatch the
	// hit is discarded and the remote fetch below re-downloads
	// it. Files with no checksum sidecar stay trusted, as before.
	// A bundled POM is the same shape (second local cache): a
	// corrupt store POM is rescued by the bundled copy, and a
	// corrupt bundled POM falls through to the remotes. On a
	// bundled hit localPomPath points into the bundled tree — it
	// is only ever used as the on-disk POM path for profile
	// activation and relative-path parent lookup.
	res, err := ar.fetchPomFromCache(ar.localRepo, coord, "cached")
	for _, bundled := range ar.bundledRepos {
		if err == nil && res != nil {
			break
		}
		res, err = ar.fetchPomFromCache(bundled, coord, "bundled")
	}
	if err == nil && res != nil {
		pomFileContent = res.Content
		localPomPath = res.CachedFile
	} else {
		// Record why every attempt failed: the old bare "in any
		// repository" hid whether a repo 404'd, 429'd or was
		// unreachable — exactly the detail a CI failure needs.
		attempts = append(attempts, localAttempt(err))
		// Try remote repos, capping stall walks (maxRepoStalls):
		// a stalled repo already retried once, so burning a
		// stall window on every repository only multiplies
		// the silence.
		stalls := 0
		if ar.Offline {
			attempts = append(attempts, "offline: remote repositories are disabled for this resolution (bundled/local only)")
		}
		for _, repo := range ar.remoteReposFor(coord.GroupID) {
			res, err = repo.FetchPom(coord)
			if err == nil && res != nil {
				pomFileContent = res.Content
				break
			}
			attempts = append(attempts, repoAttempt(repo, err))
			if IsDownloadStall(err) {
				stalls++
				if stalls >= maxRepoStalls {
					break
				}
			}
		}
	}

	if len(pomFileContent) == 0 {
		return nil, fmt.Errorf("unable to find POM file for %s in any repository: %s", coordinate, strings.Join(attempts, "; "))
	}

	pom, err := ParsePom(pomFileContent)
	if err != nil {
		return nil, fmt.Errorf("error parsing POM for %s: %v", coordinate, err)
	}

	if pom.GroupID == "" {
		pom.GroupID = coord.GroupID
	}
	if pom.Version == "" {
		pom.Version = coord.Version
	}

	return ar.resolvePomChainForPom(pom, localPomPath, visited, depth, relocations)
}

// resolvePomChainForPom finishes resolving a POM that is already parsed:
// profiles, relocation, the parent chain and BOM imports.
func (ar *ArtifactResolver) resolvePomChainForPom(pom *Pom, pomPath string, visited map[string]bool, depth, relocations int) ([]Pom, error) {
	// Profile-activated dependencies/properties (JDK/OS/property/file).
	basedir := ""
	if pomPath != "" {
		basedir = filepath.Dir(pomPath)
	}
	pom.applyActivatedProfiles(basedir)
	// Warnings the profile pass collected (a profile skipped
	// because its activation cannot be evaluated, ...) go out
	// through the resolver's hook, like every other warning —
	// the parser only records them, it never prints.
	for _, w := range pom.ParseWarnings {
		ar.warn(w)
	}

	// <distributionManagement><relocation>: the artifact moved — the
	// old coordinates have no jar. Re-resolve at the new coordinates
	// (fields the relocation leaves empty keep their current value),
	// with a hop limit so a relocation loop fails loudly.
	if pom.DistributionManagement != nil && pom.DistributionManagement.Relocation != nil {
		rel := pom.DistributionManagement.Relocation
		if relocations >= maxRelocations {
			return nil, fmt.Errorf("too many relocations resolving %s:%s:%s — likely a relocation loop", pom.GroupID, pom.ArtifactID, pom.Version)
		}
		// R2-R2: interpolate the relocation coordinates against
		// this POM's properties before lookup — a CI-friendly
		// ${revision} relocation otherwise looks up the literal
		// placeholder name and fails.
		relGroup, relArtifact, relVersion := interpolateCoordinateValues(pom, rel.GroupID, rel.ArtifactID, rel.Version)
		groupID, artifactID, version := pom.GroupID, pom.ArtifactID, pom.Version
		if relGroup != "" {
			groupID = relGroup
		}
		if relArtifact != "" {
			artifactID = relArtifact
		}
		if relVersion != "" {
			version = relVersion
		}
		newCoord := groupID + ":" + artifactID + ":" + version
		if newCoord == pom.GroupID+":"+pom.ArtifactID+":"+pom.Version {
			return nil, fmt.Errorf("relocation of %s:%s:%s points at itself", pom.GroupID, pom.ArtifactID, pom.Version)
		}
		return ar.resolvePomChain(newCoord, visited, depth, relocations+1)
	}

	var parentChain []Pom
	if pom.Parent != nil {
		// R2-R2: interpolate the parent coordinates against this
		// POM's properties before lookup — a CI-friendly
		// ${revision} parent otherwise looks up the literal
		// placeholder name and fails.
		parentGroup, parentArtifact, parentVersion := interpolateCoordinateValues(pom, pom.Parent.GroupID, pom.Parent.ArtifactID, pom.Parent.Version)
		parentCoord := parentGroup + ":" + parentArtifact + ":" + parentVersion
		chain, err := ar.resolveParentPom(pom, parentCoord, pomPath, visited, depth, relocations)
		if err != nil {
			// Fail or warn? We propagate the error.
			return nil, err
		}
		parentChain = chain
	}

	// Handle imports (BOMs) in dependencyManagement
	interpolator := NewPomInterpolator()
	bomProps := interpolator.buildPropertyMap(pom, parentChain, nil)
	bomCtx := &ProjectContext{Pom: pom, ParentChain: parentChain}
	var finalMgmt []Dependency
	var importedMgmt []Dependency
	for _, dep := range pom.DependencyManagement {
		// NEW-18: a BOM import's own groupId/artifactId/type/
		// placeholders were never interpolated — D-P2-14 covered
		// regular deps, not the import entry itself, and
		// resolveCoordVersion only interpolates the version, so
		// the BOM lookup failed on the literal placeholder name.
		// Interpolate before the IsBomImport check, so a
		// placeholder <type>pom</type> is recognised too.
		dep = interpolator.interpolateDependency(dep, bomProps, bomCtx)
		if dep.IsBomImport() {
			// Resolve BOM version first. R2-R3: carry the
			// import's real type through the lookup — a 3-part
			// coordinate defaults to jar, so its ConflictKey
			// (g:a:jar) can never match the parent-managed BOM
			// entry (g:a:pom).
			bomCoord := dep.GroupID + ":" + dep.ArtifactID + ":" + dep.Version
			if dep.Type != "" {
				bomCoord = dep.GroupID + ":" + dep.ArtifactID + ":" + dep.Type + ":" + dep.Version
			}
			resolvedVer, err := ar.resolveCoordVersion(bomCoord, pom, parentChain)
			if err != nil {
				return nil, err
			}
			dep.Version = resolvedVer

			// R2-R11: keep the import entry itself (with its
			// resolved version) in the flattened management too.
			// The BOM's contents land in importedMgmt, but the
			// entry is the version record a child re-importing
			// the same BOM version-less looks up in its parent
			// chain (resolveCoordVersion): consuming it outright
			// left the child with nothing to find, while a plain
			// pom-type parent entry survives and works (R2-R3).
			// It stays an import entry, so buildDependencyManagement
			// still filters it out of BOM flattening — it serves
			// version lookups only, never dependency defaults
			// (the applier skips import-scoped entries).
			finalMgmt = append(finalMgmt, dep)

			bomChain, err := ar.resolvePomChain(dep.GroupID+":"+dep.ArtifactID+":"+dep.Version, make(map[string]bool), depth+1, relocations)
			if err != nil {
				// A BOM that cannot be resolved used to be silently
				// dropped, leaving managed versions unresolved and
				// the build to fail later with a confusing error.
				return nil, fmt.Errorf("unable to resolve imported BOM %s:%s:%s: %w", dep.GroupID, dep.ArtifactID, dep.Version, err)
			}
			if len(bomChain) > 0 {
				effectiveBom := interpolator.Interpolate(&bomChain[0], bomChain[1:], nil, "")
				importedMgmt = append(importedMgmt, effectiveBom.DependencyManagement...)
			}
		} else {
			finalMgmt = append(finalMgmt, dep)
		}
	}
	// FP2-6: Maven is first-wins for dependencyManagement — a POM's
	// own entry beats any import regardless of position, and among
	// imports the first wins — so the flattened list puts the own
	// entries first and the imported entries after them, in file
	// order. Appending in file order used to let a later import
	// replace an earlier own entry for the same key.
	pom.DependencyManagement = append(finalMgmt, importedMgmt...)

	return append([]Pom{*pom}, parentChain...), nil
}

// resolveParentPom resolves a parent POM through the
// repositories. The parent's <relativePath> is deliberately NOT
// honoured here: every POM this resolver reads came from a
// repository, the local store, or the bundled tree — never from
// a project checkout — and Maven likewise only applies
// relativePath inside a reactor/local build. Honouring it for a
// store-cached remote POM let the POM name an arbitrary local
// file (an absolute relativePath, or ../pom.xml landing on
// whatever sits above the store entry) and have it trusted as
// the parent, properties and dependencyManagement included.
// The parent coordinate always resolves through the same
// verified repository path as every other POM.
func (ar *ArtifactResolver) resolveParentPom(pom *Pom, parentCoord, pomPath string, visited map[string]bool, depth, relocations int) ([]Pom, error) {
	return ar.resolvePomChain(parentCoord, visited, depth+1, relocations)
}

func (ar *ArtifactResolver) resolveCoordVersion(coordinate string, dependentPom *Pom, parentsOfDepPom []Pom) (string, error) {
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		return "", err
	}

	version := coord.Version
	if version == "" || version == "null" {
		// Look up in dependencyManagement of dependent POM.
		// The match is the full ConflictKey (group:artifact:
		// type:classifier), not just group:artifact: a managed
		// aar entry must not supply the version for a jar
		// dependency (and vice versa) — Maven matches on all
		// four parts, with an absent type defaulting to jar.
		found := false
		if dependentPom != nil {
			for _, m := range dependentPom.DependencyManagement {
				// R2-R3: a matching entry with no version
				// provides nothing — the import entry itself
				// matches here with an empty version, and it
				// must not shadow a versioned entry further up
				// the chain. Skip it and keep looking.
				if m.Version == "" || m.Version == "null" {
					continue
				}
				if m.ConflictKey() == coord.ConflictKey() {
					version = m.Version
					found = true
					break
				}
			}
		}

		if !found {
			// Look up in parents
			for _, parent := range parentsOfDepPom {
				for _, m := range parent.DependencyManagement {
					if m.Version == "" || m.Version == "null" {
						continue
					}
					if m.ConflictKey() == coord.ConflictKey() {
						version = m.Version
						found = true
						break
					}
				}
				if found {
					break
				}
			}
		}

		if version == "" {
			return "", fmt.Errorf("could not resolve version for coordinate: %s in dependencyManagement of %s", coordinate, artifactIDOf(dependentPom))
		}
	}

	// Gradle-style dynamic version: "1.+" means the newest 1.x.
	if strings.HasSuffix(version, "+") {
		vr, err := plusVersionToRange(version)
		if err != nil {
			return "", fmt.Errorf("invalid dynamic version %q for %s: %v", version, coordinate, err)
		}
		return ar.resolveRangeVersion(coord, vr)
	}

	// Version range resolution
	if strings.Contains(version, "[") || strings.Contains(version, "(") {
		vr, err := ParseVersionRange(version)
		if err == nil {
			// Fast path: an exact range like [2.5.1] names one version —
			// no metadata lookup is needed. (AndroidX POMs use this
			// form a lot, e.g. lifecycle-common [2.5.1].)
			if hr, ok := vr.(HardRequirement); ok {
				r := hr.Restr
				if r.LowerBound != nil && r.UpperBound != nil &&
					r.LowerBound.Canonical == r.UpperBound.Canonical &&
					r.LowerInclusive && r.UpperInclusive {
					return r.LowerBound.String(), nil
				}
			}

			return ar.resolveRangeVersion(coord, vr)
		}
		// An unparseable range is an error, not a literal version:
		// returning the range string itself used to surface only
		// later as a confusing "unable to find POM for …:[1.0,2.0)".
		return "", fmt.Errorf("invalid version range %q for %s: %w", version, coordinate, err)
	}

	// Property interpolation: exact "${x}" and embedded forms such as
	// "1.0-${rev}" and "${foo:-default}".
	if strings.Contains(version, "${") {
		return ar.interpolateVersion(version, dependentPom, parentsOfDepPom)
	}

	return version, nil
}

// exclusionMatches reports whether an exclusion entry excludes the
// given coordinate. An entry may be "g:a" (every version), a full
// coordinate ("g:a:v", "g:a:jar:1.0", "g:a:jar:classifier:1.0"), or a
// classifier form ("g:a:classifier"); each segment matches literally
// except "*" which matches any value in that segment.
func exclusionMatches(ex, coordinate string) bool {
	// B7-L1: trim each segment, not just the entry's outer
	// whitespace — "com.example :foo" must exclude like
	// "com.example:foo". The Gradle render (gradleExcludeRules)
	// already trims per segment, and a Maven exclusion that
	// silently matches nothing is worse than a trimmed one.
	ex = strings.TrimSpace(ex)
	coord, err := ParseArtifactCoordinate(coordinate)
	if err != nil {
		// Unparseable coordinate: fall back to the old plain
		// equality/prefix check.
		return ex == coordinate || strings.HasPrefix(coordinate, ex+":")
	}
	rawSegs := strings.Split(ex, ":")
	segs := make([]string, len(rawSegs))
	for i, s := range rawSegs {
		segs[i] = strings.TrimSpace(s)
	}
	seg := func(pattern, value string) bool {
		return pattern == "*" || pattern == value
	}
	if len(segs) == 0 || !seg(segs[0], coord.GroupID) {
		return false
	}
	if len(segs) == 1 {
		return true
	}
	if !seg(segs[1], coord.ArtifactID) {
		return false
	}
	switch len(segs) {
	case 2:
		return true
	case 3:
		// Third segment is a version ("g:a:1.0") or a classifier
		// ("g:a:sources"); "*" matches either.
		return seg(segs[2], coord.Version) ||
			(coord.Classifier != "" && seg(segs[2], coord.Classifier))
	case 4:
		// Either packaging+version ("g:a:jar:1.0") or
		// classifier+version ("g:a:sources:1.0").
		return (seg(segs[2], coord.Packaging) && seg(segs[3], coord.Version)) ||
			(coord.Classifier != "" && seg(segs[2], coord.Classifier) && seg(segs[3], coord.Version))
	case 5:
		return seg(segs[2], coord.Packaging) && seg(segs[3], coord.Classifier) && seg(segs[4], coord.Version)
	default:
		return ex == coordinate || strings.HasPrefix(coordinate, ex+":")
	}
}

// sortedExclude returns a sorted copy of an exclusion list with
// entries trimmed, for deterministic memo keys.
func sortedExclude(exclude []string) []string {
	out := make([]string, 0, len(exclude))
	for _, ex := range exclude {
		out = append(out, strings.TrimSpace(ex))
	}
	sort.Strings(out)
	return out
}

func artifactIDOf(pom *Pom) string {
	if pom == nil {
		return "<unknown>"
	}
	return pom.ArtifactID
}

// resolveRangeVersion picks the newest version in range across the
// local cache AND every remote repository. Versions are collected from
// all of them first and SelectBest runs once over the union —
// returning the first repo's best could return a stale local 2.5.0
// while a remote has 2.5.1. When no version matches anywhere it is an
// error: returning the range string itself as the "version" used to
// surface only later as a confusing "unable to find POM for …:[1.0,2.0)".
func (ar *ArtifactResolver) resolveRangeVersion(coord ArtifactCoordinate, vr VersionRange) (string, error) {
	var all []MavenVersion
	// D-P2-12: per-repo errors used to be swallowed — a repo that
	// timed out or 429'd looked exactly like a repo that 404'd,
	// and the final error never said which. A failing repo still
	// does not fail the resolution while another repo answers
	// (that leniency stays); but when nothing matches anywhere,
	// the error now names every repo that errored and why.
	var attempts []string
	if ar.localRepo != nil {
		versions, err := ar.localRepo.ListVersions(coord.GroupID, coord.ArtifactID)
		if err != nil {
			attempts = append(attempts, localAttempt(err))
		} else if len(versions) > 0 {
			all = append(all, versions...)
		}
	}
	for _, bundled := range ar.bundledRepos {
		if versions, err := bundled.ListVersions(coord.GroupID, coord.ArtifactID); err == nil {
			all = append(all, versions...)
		}
	}
	for _, repo := range ar.remoteRepos() {
		remoteVersions, err := repo.ListVersions(coord.GroupID, coord.ArtifactID)
		if err != nil {
			attempts = append(attempts, repoAttempt(repo, err))
			continue
		}
		if len(remoteVersions) == 0 {
			continue
		}
		all = append(all, remoteVersions...)
	}
	if best := vr.SelectBest(all); best != nil {
		return best.String(), nil
	}
	if len(attempts) > 0 {
		return "", fmt.Errorf("no version of %s:%s matches %s (%s)", coord.GroupID, coord.ArtifactID, vr.String(), strings.Join(attempts, "; "))
	}
	return "", fmt.Errorf("no version of %s:%s matches %s", coord.GroupID, coord.ArtifactID, vr.String())
}

// plusVersionToRange converts a Gradle-style dynamic version ("1.+",
// "1.2.+") into the equivalent half-open range ("[1.0,2.0)",
// "[1.2,1.3)").
func plusVersionToRange(version string) (VersionRange, error) {
	prefix := strings.TrimSuffix(version, "+")
	prefix = strings.TrimSuffix(prefix, ".")
	if prefix == "" {
		return nil, fmt.Errorf("empty version prefix")
	}
	parts := strings.Split(prefix, ".")
	for _, p := range parts {
		if p == "" {
			return nil, fmt.Errorf("empty version segment")
		}
		for _, c := range p {
			if c < '0' || c > '9' {
				return nil, fmt.Errorf("non-numeric segment %q", p)
			}
		}
	}
	upperParts := make([]string, len(parts))
	copy(upperParts, parts)
	last := upperParts[len(upperParts)-1]
	// Parse the last segment with bounds checking: the old loop
	// (n = n*10 + digit) wrapped silently on huge segments like
	// "99999999999999999999", producing a nonsense (possibly
	// negative) upper bound instead of an error.
	n, err := strconv.ParseInt(last, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("version segment %q is too large", last)
	}
	if n == math.MaxInt64 {
		return nil, fmt.Errorf("version segment %q is too large", last)
	}
	upperParts[len(upperParts)-1] = strconv.FormatInt(n+1, 10)
	lower := ParseMavenVersion(prefix)
	upper := ParseMavenVersion(strings.Join(upperParts, "."))
	return HardRequirement{Restr: Restriction{
		LowerBound:     &lower,
		LowerInclusive: true,
		UpperBound:     &upper,
		UpperInclusive: false,
	}}, nil
}

// interpolateCoordinateValues interpolates each coordinate segment
// against the POM's own properties (R2-R2): a parent or relocation
// coordinate may be a CI-friendly placeholder such as ${revision},
// which is defined in the child's own <properties> — the parent
// chain is not known yet, so only the POM's own properties (plus
// project.* aliases) can resolve it. A placeholder with no
// definition is left as-is, exactly as the interpolator does.
func interpolateCoordinateValues(pom *Pom, groupID, artifactID, version string) (string, string, string) {
	interp := NewPomInterpolator()
	props := interp.buildPropertyMap(pom, nil, nil)
	ctx := &ProjectContext{Pom: pom}
	return interp.interpolateValue(groupID, props, ctx),
		interp.interpolateValue(artifactID, props, ctx),
		interp.interpolateValue(version, props, ctx)
}

// interpolateVersion resolves "${...}" placeholders inside a version
// string. It handles the exact form ("${rev}"), embedded forms
// ("1.0-${rev}") and defaults ("${foo:-default}"). Placeholders are
// resolved in passes, so a property value that itself contains a
// placeholder also works. Nested placeholders ("${a${b}}") resolve
// innermost-first, like PomInterpolator: interpolateVersionPass
// finds the matching "}" by brace-counting and resolves the inner
// name before lookup. A placeholder that cannot be resolved after
// the passes is an error, as before.
func (ar *ArtifactResolver) interpolateVersion(version string, dependentPom *Pom, parentsOfDepPom []Pom) (string, error) {
	props := make(map[string]string)
	// parentsOfDepPom is nearest-first (poms[1:] of
	// resolvePomAndParents), so iterate farthest-first: a nearer
	// definition must win, and later writes overwrite. The old
	// order let the farthest ancestor win — the exact inverse of
	// Maven's nearest-definition-wins rule.
	for i := len(parentsOfDepPom) - 1; i >= 0; i-- {
		for k, v := range parentsOfDepPom[i].Properties {
			props[k] = v
		}
	}
	if dependentPom != nil {
		for k, v := range dependentPom.Properties {
			props[k] = v
		}
	}

	result := version
	for pass := 0; pass < 5; pass++ {
		if !strings.Contains(result, "${") {
			return result, nil
		}
		next, err := interpolateVersionPass(result, props, dependentPom, parentsOfDepPom)
		if err != nil {
			return "", err
		}
		if next == result {
			break
		}
		result = next
	}
	if strings.Contains(result, "${") {
		return "", fmt.Errorf("could not resolve version %q (unresolved placeholder remains)", version)
	}
	return result, nil
}

// interpolateVersionPass resolves every ${...} in one left-to-right pass.
func interpolateVersionPass(value string, props map[string]string, dependentPom *Pom, parentsOfDepPom []Pom) (string, error) {
	var out strings.Builder
	rest := value
	for {
		start := strings.Index(rest, "${")
		if start < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		out.WriteString(rest[:start])
		// Find the matching close brace, counting nested ${...}
		// so "${a${b}}" parses whole (name "a${b}") instead of
		// stopping at the inner "}".
		end := -1
		nest := 0
		for i := start; i < len(rest); i++ {
			if strings.HasPrefix(rest[i:], "${") {
				nest++
				i++
				continue
			}
			if rest[i] == '}' {
				nest--
				if nest == 0 {
					end = i
					break
				}
			}
		}
		if end < 0 {
			return "", fmt.Errorf("unclosed placeholder in version %q", value)
		}
		inner := rest[start+2 : end]
		name, def, hasDefault := inner, "", false
		if idx := strings.Index(inner, ":-"); idx >= 0 {
			name, def, hasDefault = inner[:idx], inner[idx+2:], true
		}
		// A property name may itself contain a placeholder
		// ("${a${b}}"): resolve the inner one first, as Maven
		// does. Repeat in passes (a value can itself hold a
		// placeholder); capped so a self-referential value
		// cannot loop forever — the lookup below then fails
		// with the usual "could not resolve" error.
		for strings.Contains(name, "${") {
			resolvedName, err := interpolateVersionPass(name, props, dependentPom, parentsOfDepPom)
			if err != nil {
				return "", err
			}
			if resolvedName == name {
				break
			}
			name = resolvedName
		}
		resolved, ok := lookupVersionProperty(name, props, dependentPom, parentsOfDepPom)
		if !ok {
			if hasDefault {
				resolved, ok = def, true
			} else {
				return "", fmt.Errorf("could not resolve property variable ${%s} for version in %s", name, value)
			}
		} else if resolved == "" && hasDefault {
			// FP2-5(a): Maven's ":-" default applies when the value
			// is unset OR empty — an explicitly-empty property
			// (<empty></empty>) used to swallow the default and
			// resolve "${empty:-2.0}" to "". Matches
			// PomInterpolator.resolveProperty (D-P2-15).
			resolved = def
		}
		out.WriteString(resolved)
		rest = rest[end+1:]
	}
}

func lookupVersionProperty(name string, props map[string]string, dependentPom *Pom, parentsOfDepPom []Pom) (string, bool) {
	switch name {
	case "project.version", "pom.version", "version":
		if dependentPom != nil && dependentPom.Version != "" {
			return dependentPom.Version, true
		}
		for _, parent := range parentsOfDepPom {
			if parent.Version != "" {
				return parent.Version, true
			}
		}
		return "", false
	case "project.groupId", "pom.groupId", "groupId":
		if dependentPom != nil && dependentPom.GroupID != "" {
			return dependentPom.GroupID, true
		}
	case "project.artifactId", "pom.artifactId", "artifactId":
		if dependentPom != nil && dependentPom.ArtifactID != "" {
			return dependentPom.ArtifactID, true
		}
	}
	if val, exists := props[name]; exists {
		return val, true
	}
	// FP2-5(c): Java system properties (${java.version},
	// ${os.name}, ...) — the interpolator resolves these in
	// groupId/artifactId (PomInterpolator.resolveProperty step 4),
	// but versions never consulted them. Only a non-empty value
	// counts as resolved, like the interpolator.
	if val := NewJavaSystemProperties().GetProperty(name); val != "" {
		return val, true
	}
	// FP2-5(b): environment properties (${env.FOO}) — same gap:
	// the interpolator resolves them (step 5) but versions errored.
	// Set-but-empty is resolved-empty, as for a user property; an
	// unset variable is unresolved, so the caller's default (or
	// error) applies.
	if strings.HasPrefix(name, "env.") {
		if val, ok := os.LookupEnv(name[4:]); ok {
			return val, true
		}
		return "", false
	}
	return "", false
}

// supplementMissingDeps adds dependencies a POM fails to declare but
// the artifact really needs (NEW-8). Only one such gap is known
// today: kotlinx-coroutines-core-jvm references kotlinx.atomicfu.*
// classes, yet no coroutines POM declares atomicfu — the dependency
// lives only in the Gradle module metadata (.module). The returned
// dependencies are synthetic edges, so the existing
// recursion resolves them exactly like POM-declared ones (including
// the atomicfu -> atomicfu-jvm pom chain). Nothing is added when
// the POM already declares atomicfu, or when the atomicfu version
// cannot be determined — a missing edge is warned about, never
// guessed at with a wrong version.
//
// R2-R5: the synthetic edge inherits the scope of the artifact it
// supplements (the scope of this resolve frame): a provided-only
// coroutines root used to gain a compile-scoped atomicfu edge, so
// the atomicfu classes shipped into the .aix while the coroutines
// classes they belong to did not. A compile/runtime root keeps a
// compile/runtime edge; a test root gets a test edge. Any other
// frame scope (system, import, empty) keeps the old compile edge:
// those have no well-defined transitive scope here, and the
// classes must stay available rather than vanish.
func (ar *ArtifactResolver) supplementMissingDeps(pom *Pom, existing []Dependency, scope Scope) []Dependency {
	if pom.GroupID != "org.jetbrains.kotlinx" || pom.ArtifactID != "kotlinx-coroutines-core-jvm" {
		return nil
	}
	for _, dep := range existing {
		if dep.GroupID == "org.jetbrains.kotlinx" && (dep.ArtifactID == "atomicfu" || dep.ArtifactID == "atomicfu-jvm") {
			return nil
		}
	}
	artifact, version := ar.coroutinesAtomicfuVersion(pom.Version)
	if version == "" {
		ar.warn(fmt.Sprintf("cannot determine the kotlinx-atomicfu version for kotlinx-coroutines-core-jvm %s — the Gradle module metadata is unavailable and the version is not in the known table, so atomicfu is not added to the closure and ProGuard may fail on unresolved kotlinx.atomicfu.* references.", pom.Version))
		return nil
	}
	if !ar.atomicfuPomAvailable(artifact, version) {
		// The edge is only added when the atomicfu POM can
		// actually be fetched: without this probe, a store that
		// never had atomicfu (a unit-test fixture, an offline
		// machine) would turn a previously fine resolution into
		// a hard "unable to find POM" failure. The build then
		// behaves exactly as before the fix.
		ar.warn(fmt.Sprintf("kotlinx-atomicfu %s is not available in any configured repository, so it is not added to the kotlinx-coroutines-core-jvm %s closure and ProGuard may fail on unresolved kotlinx.atomicfu.* references.", version, pom.Version))
		return nil
	}
	edgeScope := ScopeCompileMediated
	switch scope {
	case ScopeRuntime:
		edgeScope = ScopeRuntimeMediated
	case ScopeProvided:
		edgeScope = ScopeProvidedMediated
	case ScopeTest:
		edgeScope = ScopeTestMediated
	}
	return []Dependency{{
		GroupID:    "org.jetbrains.kotlinx",
		ArtifactID: artifact,
		Version:    version,
		Scope:      edgeScope,
	}}
}

// atomicfuPomAvailable probes whether an atomicfu POM can be fetched
// (local store, then the configured repositories) before the
// synthetic NEW-8 edge is added.
func (ar *ArtifactResolver) atomicfuPomAvailable(artifact, version string) bool {
	coord, err := ParseArtifactCoordinate("org.jetbrains.kotlinx:" + artifact + ":" + version)
	if err != nil {
		return false
	}
	if ar.localRepo != nil {
		if res, err := ar.localRepo.FetchPom(coord); err == nil && res != nil {
			return true
		}
	}
	for _, bundled := range ar.bundledRepos {
		if res, err := bundled.FetchPom(coord); err == nil && res != nil {
			return true
		}
	}
	if len(ar.remoteRepos()) == 0 {
		return false
	}
	res, err := NewCompositeRepository(ar.remoteRepos(), "atomicfu-probe").FetchPom(coord)
	return err == nil && res != nil
}

// coroutinesAtomicfuVersion finds the atomicfu version a given
// kotlinx-coroutines-core-jvm version was built against. First
// choice is the artifact's own Gradle module metadata (.module),
// fetched like a POM (local store first, then the configured
// repositories): its variants declare the atomicfu dependency with
// the exact version, so no table is needed for any published
// version. Only when the metadata is unavailable (no network, a
// repository that does not publish .module files) does it fall back
// to the small table of versions from the coroutines release notes.
func (ar *ArtifactResolver) coroutinesAtomicfuVersion(coroutinesVersion string) (artifact, version string) {
	coord, err := ParseArtifactCoordinate("org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:" + coroutinesVersion)
	if err == nil {
		modulePath := coord.ArtifactPath() + "/" + coord.BaseFilename() + ".module"
		var content []byte
		if ar.localRepo != nil {
			if res, err := ar.localRepo.FetchRaw(modulePath); err == nil && res != nil {
				content = res.Content
			}
		}
		if len(content) == 0 && len(ar.remoteRepos()) > 0 {
			// Any fetch error (404, 403, unreachable repo) is not
			// a resolution failure: the table below is the
			// fallback, so a missing .module must not fail the
			// build here.
			if res, err := NewCompositeRepository(ar.remoteRepos(), "module-metadata").FetchRaw(modulePath); err == nil && res != nil {
				content = res.Content
				// R2-R4: a .module fetched over the network used
				// to be used once and thrown away, so the next
				// offline sync had nothing to read and fell back
				// to the version table — which ends at 1.9.0, so
				// coroutines >= 1.10 lost the atomicfu edge
				// offline. Cache it best-effort in the local
				// store (same shape as the FP2-7
				// snapshot-metadata cache), so a later offline
				// resolution finds it via localRepo.FetchRaw
				// above. A save failure is not a resolution
				// failure: the content is already in hand.
				if ar.localRepo != nil {
					_, _ = ar.localRepo.Save(modulePath, res.Content)
				}
			}
		}
		if len(content) > 0 {
			if artifact, version := parseGradleModuleAtomicfu(content); version != "" {
				return artifact, version
			}
		}
	}
	if v, ok := coroutinesAtomicfuVersions[coroutinesVersion]; ok {
		return "atomicfu", v
	}
	return "", ""
}

// coroutinesAtomicfuVersions maps kotlinx-coroutines-core-jvm
// versions to the atomicfu version they were built against, per the
// coroutines release notes ("Atomicfu version is updated to …").
// Fallback only — the .module file is consulted first.
//
// R2-R4: the table stopped at 1.9.0, and no published
// kotlinx-coroutines-core-jvm .module file (1.7.3–1.11.0, checked
// against Maven Central) declares atomicfu at all — since 1.10 the
// .module only depends on kotlinx-coroutines-bom — so the .module
// path can never supply the version for >= 1.10 and the table is
// the only source. The 1.10.x/1.11.0 rows come from the coroutines
// repo's own gradle.properties (atomicfu_version) at each release
// tag, bounded by Central's publish dates: 0.26.1 (28 Nov 2024)
// is the newest atomicfu that existed when 1.10.0/1.10.1 shipped
// (Dec 2024), and the 1.10.2 tag and the 1.10.2-SNAPSHOT tree agree
// on it; 0.32.1 (23 Mar 2026) is the newest that existed when
// 1.11.0 shipped (May 2026) and the 1.11.0 tag agrees on it.
// The 1.9.0 row was 0.24.0; corrected to 0.25.0 per the 1.9.0 tag's
// gradle.properties (round 2 verification).
var coroutinesAtomicfuVersions = map[string]string{
	"1.6.0":  "0.17.0",
	"1.6.1":  "0.17.0",
	"1.6.2":  "0.17.2",
	"1.6.3":  "0.17.3",
	"1.6.4":  "0.17.3",
	"1.7.0":  "0.20.2",
	"1.7.1":  "0.20.2",
	"1.7.2":  "0.21.0",
	"1.7.3":  "0.21.0",
	"1.8.0":  "0.23.1",
	"1.8.1":  "0.23.2",
	"1.9.0":  "0.25.0",
	"1.10.0": "0.26.1",
	"1.10.1": "0.26.1",
	"1.10.2": "0.26.1",
	"1.11.0": "0.32.1",
}

// gradleModuleMetadata is the subset of the Gradle Module Metadata
// format (https://docs.gradle.org/current/userguide/publishing_gradle_module_metadata.html)
// needed here: every variant's dependency list, with each
// dependency's group/module and its version requirement.
type gradleModuleMetadata struct {
	Variants []struct {
		Dependencies []struct {
			Group   string          `json:"group"`
			Module  string          `json:"module"`
			Version json.RawMessage `json:"version"`
		} `json:"dependencies"`
	} `json:"variants"`
}

// parseGradleModuleAtomicfu extracts the atomicfu dependency from
// Gradle module metadata: the multiplatform "atomicfu" coordinate
// when present (its POM chains on to atomicfu-jvm, which holds the
// classes), else a direct "atomicfu-jvm" entry. The version object
// carries "requires" (the exact version) or "prefers"; a bare
// string version is accepted too. Returns "", "" when the metadata
// declares no atomicfu dependency.
func parseGradleModuleAtomicfu(content []byte) (artifact, version string) {
	var meta gradleModuleMetadata
	if err := json.Unmarshal(content, &meta); err != nil {
		return "", ""
	}
	var jvmVersion string
	for _, variant := range meta.Variants {
		for _, dep := range variant.Dependencies {
			if dep.Group != "org.jetbrains.kotlinx" {
				continue
			}
			v := gradleModuleVersion(dep.Version)
			if v == "" {
				continue
			}
			switch dep.Module {
			case "atomicfu":
				return "atomicfu", v
			case "atomicfu-jvm":
				if jvmVersion == "" {
					jvmVersion = v
				}
			}
		}
	}
	if jvmVersion != "" {
		return "atomicfu-jvm", jvmVersion
	}
	return "", ""
}

// gradleModuleVersion reads a Gradle module metadata version value:
// normally {"requires": "x"} (exact) or {"prefers": "x"}, sometimes
// a bare string.
func gradleModuleVersion(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		Requires string `json:"requires"`
		Prefers  string `json:"prefers"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		if obj.Requires != "" {
			return obj.Requires
		}
		return obj.Prefers
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return ""
}

func (ar *ArtifactResolver) ResolveArtifact(coordinate string, scope Scope, exclude []string) ([]Artifact, error) {
	return ar.resolveArtifact(coordinate, scope, exclude, exclude)
}

// resolveArtifact is the internal worker. exclude governs this
// artifact's whole subtree; selfExclude governs the artifact itself.
// They differ by exactly the exclusions declared on the edge that led
// here: those apply to the dependency's transitive dependencies,
// never to the dependency itself — so a "*:*" exclusion declared on
// the edge to lib excludes lib's transitives, not lib. Callers pass
// the parent's full list as selfExclude and the edge-extended list
// as exclude.
func (ar *ArtifactResolver) resolveArtifact(coordinate string, scope Scope, exclude, selfExclude []string) ([]Artifact, error) {
	// R2-R9: remember whether the request explicitly named a
	// packaging (g:a:aar:1.0) before anything below re-serialises
	// the coordinate — range resolution rewrites it through
	// String(), which drops an explicit ":jar:".
	requestedExplicitPackaging := hasExplicitPackaging(coordinate)
	// The memo key includes both exclusion sets (sorted, so order
	// does not matter): the same coordinate resolved under different
	// exclusions yields different transitive artifacts, and a bare
	// coordinate@scope key would silently drop the second branch's
	// artifacts. The in-progress cycle key below stays the bare
	// coordinate on purpose — a coordinate appearing twice on the
	// recursion stack is a cycle by definition.
	key := coordinate + "@" + string(scope)
	if len(exclude) > 0 {
		key += "@" + strings.Join(sortedExclude(exclude), ",")
	}
	if len(selfExclude) > 0 {
		key += "@self:" + strings.Join(sortedExclude(selfExclude), ",")
	}
	if ar.alreadyResolved[key] {
		return nil, nil
	}
	for _, ex := range selfExclude {
		ex = strings.TrimSpace(ex)
		if exclusionMatches(ex, coordinate) {
			return nil, nil
		}
	}

	// A dependency cycle (a -> b -> a) used to recurse until the
	// process died with a stack overflow, because alreadyResolved is
	// only set after the recursive calls below return. Fail loudly
	// instead: the same coordinate appearing twice on the current
	// recursion stack is a cycle by definition, whatever scope or
	// exclusion set the second edge carries, so the in-progress key
	// is the bare coordinate. (An exclusion that breaks the cycle is
	// handled by the check above, which returns before this point.)
	// Lazily initialised: tests build ArtifactResolver literals
	// directly and may not set the map.
	if ar.inProgress == nil {
		ar.inProgress = make(map[string]bool)
	}
	if ar.inProgress[coordinate] {
		return nil, fmt.Errorf("dependency cycle detected at %s", coordinate)
	}
	ar.inProgress[coordinate] = true
	defer delete(ar.inProgress, coordinate)

	// A direct dependency written as a version range (e.g.
	// lib:[1.0,2.0)) used to be passed verbatim into the POM lookup,
	// where the range became a literal path segment and the lookup
	// failed outright. Resolve the range to a concrete version first.
	if coord, err := ParseArtifactCoordinate(coordinate); err == nil {
		vr, err := ParseVersionRange(coord.Version)
		if err == nil {
			_, isSoft := vr.(SoftRequirement)
			// FP2-4: a Gradle dynamic version ("1.+", "1.2.+")
			// parses as a soft requirement, but it is still a
			// range — resolve it to a concrete version like any
			// bracketed range, or the literal "1.+" goes into
			// the POM lookup and 404s everywhere. (A non-trailing
			// "+" such as "1.0+build" is a literal Maven version
			// and never reaches this branch: HasSuffix is false
			// for it, and resolveCoordVersion returns it
			// unchanged.)
			if !isSoft || strings.HasSuffix(coord.Version, "+") {
				// A range no version satisfies is an error here,
				// not a literal version: swallowing it used to let
				// the raw range reach the POM lookup, which failed
				// with a confusing "unable to find POM for
				// …:[9.0,10.0)".
				resolved, err := ar.resolveCoordVersion(coordinate, nil, nil)
				if err != nil {
					return nil, err
				}
				if resolved != coord.Version {
					coord.Version = resolved
					coordinate = coord.String()
				}
			}
		} else if strings.HasPrefix(coord.Version, "[") || strings.HasPrefix(coord.Version, "(") {
			// R2-R10: a malformed range (e.g. [1.0,2.0,3.0])
			// must fail here with the parse error — the old
			// `err == nil` guard skipped this whole block and
			// let the raw range reach the POM lookup, surfacing
			// only as a confusing "unable to find POM". Same
			// principle as resolveCoordVersion: an unparseable
			// range is an error, not a literal version.
			return nil, err
		}
	}

	poms, err := ar.resolvePomAndParents(coordinate)
	if err != nil {
		return nil, err
	}
	if len(poms) == 0 {
		return nil, fmt.Errorf("unable to resolve POM for %s", coordinate)
	}
	// One event per graph node, in walk order: the POM chain for
	// this coordinate is resolved, so the node counts as resolved
	// now — whether its POM came from the network or the local
	// store. Nodes already resolved in this run returned early
	// above and never reach here, so a shared transitive
	// dependency is counted once.
	if ar.OnPomResolved != nil {
		ar.OnPomResolved(coordinate)
	}

	pom := &poms[0]
	parentPoms := poms[1:]

	if pom.Parent != nil {
		if pom.Version == "" && len(parentPoms) > 0 {
			pom.Version = parentPoms[0].Version
		}
		if pom.GroupID == "" && len(parentPoms) > 0 {
			pom.GroupID = parentPoms[0].GroupID
		}
	}

	// A POM may declare its own coordinates with placeholders
	// (CI-friendly ${revision}, ${project.version}): interpolate
	// group/artifact/version against the merged parent-chain
	// properties before computing the effective coordinate, or the
	// artifact path is the literal "g:a:${revision}" and can never
	// exist. (Interpolate() is only ever run on BOMs, never on the
	// resolved POM itself.)
	interp := NewPomInterpolator()
	props := interp.buildPropertyMap(pom, parentPoms, nil)
	ctx := &ProjectContext{Pom: pom, ParentChain: parentPoms}
	pom.GroupID = interp.interpolateValue(pom.GroupID, props, ctx)
	pom.ArtifactID = interp.interpolateValue(pom.ArtifactID, props, ctx)
	pom.Version = interp.interpolateValue(pom.Version, props, ctx)
	// D-P2-14: a dependency's own groupId/artifactId/type/
	// classifier placeholders were never interpolated here — only
	// BOMs go through Interpolate, which does it — so a dep like
	// ${lib.group}:${lib.artifact} resolved under the literal
	// placeholder names and its POM fetch failed. Interpolate them
	// against the same merged properties, before the management
	// applier runs so its ConflictKey matching sees resolved
	// values too. (The version stays for resolveCoordVersion,
	// which interpolates it with its own error handling.)
	for i := range pom.Dependencies {
		pom.Dependencies[i] = interp.interpolateDependency(pom.Dependencies[i], props, ctx)
	}

	if pom.Version == "" || pom.GroupID == "" {
		return nil, fmt.Errorf("artifact %s:%s:%s does not have a valid groupId or version", pom.GroupID, pom.ArtifactID, pom.Version)
	}

	// Apply dependencyManagement defaults (versions, scope, type,
	// classifier, exclusions) to this POM's dependencies. The applier
	// existed but was never called, so managed scopes/types were
	// ignored entirely and managed versions were only consulted ad-hoc
	// inside resolveCoordVersion. Parent management applies first;
	// this POM's own entries win.
	// D-P2-14: managed entries carry placeholders too — interpolate
	// their group/artifact/type/classifier the same way, so the
	// applier's ConflictKey matching sees resolved values.
	mgmt := effectiveManagement(pom, parentPoms)
	for i := range mgmt {
		mgmt[i] = interp.interpolateDependency(mgmt[i], props, ctx)
	}
	pom.Dependencies = DependencyManagementApplier{}.Apply(pom.Dependencies, mgmt)

	// Resolve variables in dependencies and filter compile/runtime scopes
	var filteredDeps []Dependency
	for _, dep := range pom.Dependencies {
		// A "+" anywhere but the end used to drop the dependency
		// outright ("only trailing '+' dynamic versions like 1.+
		// are supported") — but a non-trailing "+" is a literal
		// Maven version (build metadata, e.g. 1.0+build), not a
		// dynamic version at all. It flows through
		// resolveCoordVersion unchanged, like any other literal.
		if dep.Optional {
			continue // Skip optional
		}

		// Filter scopes. A provided root is compile-visible, so its
		// compile/runtime transitives belong on the compile
		// classpath too: the old condition only ran for a compile
		// or runtime root, so resolving a provided artifact left
		// filteredDeps empty and its transitives never entered the
		// box/classpath. (Provided/test/system-declared transitives
		// stay excluded, as before.)
		if scope == ScopeCompile || scope == ScopeRuntime || scope == ScopeProvided {
			if dep.Scope == ScopeCompileMediated || dep.Scope == ScopeRuntimeMediated {
				filteredDeps = append(filteredDeps, dep)
			}
		}
	}

	// NEW-8: some artifacts publish dependencies only in their Gradle
	// module metadata (.module), never in the Maven POM — so a
	// POM-only resolution silently drops them and a later step
	// (ProGuard, which needs every referenced class) fails.
	// kotlinx-coroutines-core-jvm is the known case: its classes
	// reference kotlinx.atomicfu.*, but its POM declares no atomicfu
	// dependency (only the .module file does). Supplement the
	// filtered dependencies with the missing edge, resolved through
	// the normal recursion below, so the closure is complete.
	filteredDeps = append(filteredDeps, ar.supplementMissingDeps(pom, filteredDeps, scope)...)

	var results []Artifact
	var depCoordinates []string

	for _, dep := range filteredDeps {
		// Interpolate groupId if it's ${project.groupId} or similar
		if strings.HasPrefix(dep.GroupID, "${") && strings.HasSuffix(dep.GroupID, "}") {
			variable := dep.GroupID[2 : len(dep.GroupID)-1]
			if variable == "project.groupId" || variable == "pom.groupId" || variable == "groupId" {
				dep.GroupID = pom.GroupID
			}
		}

		resolvedVer, err := ar.resolveCoordVersion(dep.GroupID+":"+dep.ArtifactID+":"+dep.Version, pom, parentPoms)
		if err != nil {
			return nil, err
		}
		dep.Version = resolvedVer

		depCoord := dep.GroupID + ":" + dep.ArtifactID + ":" + dep.Version

		// Exclusions (this dependency's own, plus any merged in from
		// dependencyManagement by the applier above) apply to its
		// transitive dependencies: pass them down as extra excludes.
		// They used to be parsed and then completely ignored.
		childExclude := append([]string(nil), exclude...)
		for _, ex := range dep.Exclusions {
			childExclude = append(childExclude, ex.GroupID+":"+ex.ArtifactID)
		}

		// Recursively resolve dependency
		//
		// R2-R5: Maven scope derivation — a compile/runtime
		// transitive of a provided artifact is provided, not
		// compile/runtime: resolving it with its declared scope
		// shipped classes of a library the project deliberately
		// kept out of the .aix. The synthetic atomicfu edge
		// inherits the provided scope in supplementMissingDeps,
		// but its own transitive — atomicfu-jvm, declared
		// compile in atomicfu's POM — came through this same
		// path and stayed compile, so the atomicfu classes
		// shipped anyway. The scope filter above already admits
		// only compile/runtime deps under a provided frame;
		// derivation only renames their effective scope, so a
		// provided-only chain stays provided end to end (and
		// DeduplicateVersions still promotes a winner that a
		// compile root also reaches — FP1-1).
		childScope := Scope(dep.Scope)
		if scope == ScopeProvided && (dep.Scope == ScopeCompileMediated || dep.Scope == ScopeRuntimeMediated) {
			childScope = ScopeProvided
		}
		subRes, err := ar.resolveArtifact(depCoord, childScope, childExclude, exclude)
		if err != nil {
			return nil, err
		}
		// A relocated dependency resolves under its new coordinates;
		// record those, so the artifact index keys line up.
		if len(subRes) > 0 {
			depCoord = subRes[0].Coordinate
		}
		depCoordinates = append(depCoordinates, depCoord)
		results = append(results, subRes...)
	}

	coord, _ := ParseArtifactCoordinate(coordinate)
	// If the version was range resolved, update coordinate with resolved version
	if vr, err := ParseVersionRange(coord.Version); err == nil {
		if _, isSoft := vr.(SoftRequirement); !isSoft {
			resolvedVer, err := ar.resolveCoordVersion(coordinate, pom, parentPoms)
			if err == nil {
				coord.Version = resolvedVer
				coordinate = coord.String()
			}
		}
	}

	// The POM may have been relocated (or inherited its group/version
	// from a parent): the artifact lives under the POM's effective
	// coordinates, not the coordinates it was requested as.
	// Keep the requested coordinates: when the effective ones
	// differ, the graph needs a marker edge from the requested
	// coordinates to the effective ones (see below).
	requestedCoord := coordinate
	effective := coord
	effective.GroupID = pom.GroupID
	effective.ArtifactID = pom.ArtifactID
	effective.Version = pom.Version
	coordinate = effective.String()

	// R2-R9: the requested packaging was never reconciled with
	// the POM's packaging — g:a:aar:1.0 for a jar module silently
	// came back as a plain jar and merged as one (and g:a:jar:1.0
	// for an aar module silently came back as the aar). Fail
	// loudly when the request EXPLICITLY names a packaging that
	// differs from the POM's. A bare g:a:v names no packaging, so
	// it never fires: most AAR modules are requested that way and
	// must keep resolving. The comparison is on the file extension
	// the resolver would actually fetch (packagingToExtension), so
	// an explicit :jar: for a bundle module — whose artifact IS a
	// jar — still resolves.
	if requestedExplicitPackaging && packagingToExtension(coord.Packaging) != packagingToExtension(pom.Packaging) {
		return nil, fmt.Errorf("artifact %s requested as %q but its POM declares packaging %q", requestedCoord, coord.Packaging, pom.Packaging)
	}

	// A pom-packaged artifact has no jar of its own — its classes
	// live in its dependencies (the Kotlin-multiplatform shape:
	// kotlinx-coroutines-core:1.8.0 is <packaging>pom</packaging>
	// and its only compile dependency is
	// kotlinx-coroutines-core-jvm:1.8.0). The old code returned
	// only the transitives, so nothing in the flat list carried
	// the edge root -> transitive: DeduplicateVersions seeds its
	// BFS only from roots that have a winner under their own
	// conflict key, so the -jvm artifact was dropped at sync,
	// dropped again at read-back, and the project re-synced on
	// every build (C1). Synthesize a marker artifact for the pom
	// root instead: no ArtifactFile jar, Packaging "pom", and the
	// resolved transitives as its Dependencies, so the edge
	// exists in the graph and every consumer sees it. The marker
	// is stored in the box like any artifact (its ArtifactFile
	// is the POM itself, which is why the sync's file-existence
	// check already skips ".pom" files), and every consumer that
	// needs classes skips it naturally: ClassesJar errors on
	// "pom" packaging, the merge loop and the manifest/proguard
	// collectors only act on jar/aar packaging, and the test
	// tool resolver skips it when downloading jars.
	if pom.Packaging == "pom" {
		results = append([]Artifact{{
			Coordinate:   coordinate,
			Scope:        scope,
			ArtifactFile: filepath.Join(ar.localRepo.RepositoryPath, effective.ArtifactFilePath("pom")),
			Dependencies: depCoordinates,
			Packaging:    "pom",
		}}, results...)
	} else {
		pkgExt := packagingToExtension(pom.Packaging)
		artifactFile := filepath.Join(ar.localRepo.RepositoryPath, effective.ArtifactFilePath(pkgExt))
		sourcesFile := filepath.Join(ar.localRepo.RepositoryPath, effective.ArtifactFilePath("jar"))
		// Change the filename extension to -sources.jar for sources
		sourcesFile = strings.TrimSuffix(sourcesFile, ".jar") + "-sources.jar"

		results = append([]Artifact{{
			Coordinate:   coordinate,
			Scope:        scope,
			ArtifactFile: artifactFile,
			SourcesJar:   sourcesFile,
			Dependencies: depCoordinates,
			Packaging:    pkgExt,
		}}, results...)
	}

	// A relocated artifact lives under its effective coordinates,
	// but the edge that led here names the requested ones — and
	// nothing else in the flat list carries the edge requested ->
	// effective. That is the same seed-miss shape as C1 (a
	// pom-packaged root has no winner under its own conflict key):
	// DeduplicateVersions seeds its BFS only from roots that have
	// a winner under their own conflict key, so a relocated direct
	// root (and its whole closure) was dropped at sync, dropped
	// again at read-back, and the project re-synced on every build.
	// Synthesize a marker artifact under the requested coordinates
	// (Packaging "pom", Dependencies = [effective coordinate]),
	// exactly like the C1 pom marker, so the edge exists in the
	// graph: the marker is the winner under the requested conflict
	// key, so it seeds the closure at sync and at read-back, and
	// boxHasCoord finds the requested root in the box. The marker
	// carries no classes (its ArtifactFile is the requested POM,
	// ClassesJar refuses "pom" packaging), so the compile
	// classpath, the merge loop and the manifest/proguard
	// collectors skip it naturally. Only the group/artifact/
	// version parts are compared: the packaging/classifier in the
	// coordinate come from the request in both cases (String()
	// normalises an explicit ":jar:" away), so a string comparison
	// would fire spuriously on a 4-part request.
	if effective.GroupID != coord.GroupID || effective.ArtifactID != coord.ArtifactID || effective.Version != coord.Version {
		results = append([]Artifact{{
			Coordinate:   requestedCoord,
			Scope:        scope,
			ArtifactFile: filepath.Join(ar.localRepo.RepositoryPath, coord.ArtifactFilePath("pom")),
			Dependencies: []string{coordinate},
			Packaging:    "pom",
		}}, results...)
	}

	ar.alreadyResolved[key] = true
	return results, nil
}

func (ar *ArtifactResolver) DownloadArtifact(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}

	path, err := ar.resolveSnapshotPath(coord, art.Packaging)
	if err != nil {
		// Only "no metadata here" falls back to the literal
		// -SNAPSHOT filename (see RemoteRepository.FetchPom): a
		// real metadata error must propagate, not silently resolve
		// to a filename no server serves.
		if !errors.Is(err, errSnapshotMetadataMissing) {
			return "", err
		}
		path = coord.ArtifactFilePath(art.Packaging)
	}

	// Register the fetch path before anything reads from the
	// network, so progress events for this file reach
	// OnDownloadProgress. A local hit reads nothing, so the
	// entry just sits there until the defer below drops it.
	ar.registerFetchProgress(path, art.Coordinate)
	defer ar.unregisterFetchProgress(path)

	// Fetch file (cached internally). A local hit is verified
	// against its checksum sidecar first (F2): a corrupt or
	// half-written jar in the local store used to be served
	// unchecked, because verifyCached only ran on the remote
	// path. On mismatch the hit is discarded and the remote
	// fetch below re-downloads it. Files with no checksum
	// sidecar stay trusted, as before. A bundled hit is the
	// same shape: the bundled tree is a second local cache, and
	// a checksum failure there falls through to the remotes
	// exactly like a corrupt store entry.
	res, err := ar.fetchRawFromCache(ar.localRepo, path, "cached")
	for _, bundled := range ar.bundledRepos {
		if err == nil && res != nil {
			break
		}
		res, err = ar.fetchRawFromCache(bundled, path, "bundled")
	}
	if err == nil && res != nil {
		return res.CachedFile, nil
	}

	attempts := []string{localAttempt(err)}
	if ar.Offline {
		attempts = append(attempts, "offline: remote repositories are disabled for this resolution (bundled/local only)")
	}
	stalls := 0
	for _, repo := range ar.remoteReposFor(coord.GroupID) {
		res, err = repo.FetchArtifact(coord, art.Packaging)
		if err == nil && res != nil {
			// A result here means bytes came over the network: the
			// local-store hit above already returned, and a
			// checksum-failed cache entry falls through to a real
			// re-download inside the repo — so this is a genuine
			// download, not a cache hit.
			if ar.OnDownload != nil {
				ar.OnDownload(art.Coordinate)
			}
			return res.CachedFile, nil
		}
		attempts = append(attempts, repoAttempt(repo, err))
		if IsDownloadStall(err) {
			stalls++
			if stalls >= maxRepoStalls {
				break
			}
		}
	}

	return "", fmt.Errorf("unable to find artifact file for %s in any repository: %s", art.Coordinate, strings.Join(attempts, "; "))
}

// missingSourcesMarkerPath is the local-store path of the
// record that no -sources.jar is published for a coordinate: the
// sources path with a marker suffix, sitting next to where the
// jar would live. A plain file in the store — `aixfy deps clean`
// removes it with the rest of the unreferenced store files, so a
// cache clean re-probes everything, and a forced sync ignores it
// (IgnoreMissingSourcesMarkers) and re-records the outcome.
func missingSourcesMarkerPath(sourcesPath string) string {
	return sourcesPath + ".aixfy-missing"
}

// repoSetFingerprint identifies the repository set a
// missing-sources marker was recorded against: a hash of the
// repository locations in order (hashed, so a credentialed
// custom repo URL never lands in the marker file). Adding a
// custom repository that DOES publish the sources jar must
// re-probe — the old marker, recorded against the defaults
// alone, used to suppress the fetch forever.
func (ar *ArtifactResolver) repoSetFingerprint() string {
	h := sha256.New()
	for _, repo := range ar.repos {
		h.Write([]byte(repo.Location()))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// missingSourcesMarkerTrusted reports whether the marker at
// markerPath was recorded against the current repository set.
// A marker without a fingerprint (written by an older version)
// is not trusted: it re-probes once and is rewritten with one.
func (ar *ArtifactResolver) missingSourcesMarkerTrusted(markerPath string) bool {
	if ar.localRepo == nil || !ar.localRepo.Has(markerPath) {
		return false
	}
	data, err := os.ReadFile(filepath.Join(ar.localRepo.RepositoryPath, markerPath))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "repos: "+ar.repoSetFingerprint())
}

// SourcesJarKnownMissing reports whether a previous sync recorded
// that no -sources.jar is published for this artifact — so the
// caller can skip counting it among the jars to fetch (the Gradle
// path's "K to fetch" totals) instead of listing a file that will
// never arrive. A snapshot coordinate is never known missing: its
// sources jar can appear with the next snapshot build. A forced
// sync (IgnoreMissingSourcesMarkers) is never known missing
// either: it re-probes.
func (ar *ArtifactResolver) SourcesJarKnownMissing(art Artifact) bool {
	if ar.IgnoreMissingSourcesMarkers || ar.localRepo == nil {
		return false
	}
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil || coord.IsSnapshot() {
		return false
	}
	sourcesPath, err := ar.artifactSourcesPath(coord)
	if err != nil {
		return false
	}
	return ar.missingSourcesMarkerTrusted(missingSourcesMarkerPath(sourcesPath))
}

func (ar *ArtifactResolver) DownloadSourcesJar(art Artifact) (string, error) {
	coord, err := ParseArtifactCoordinate(art.Coordinate)
	if err != nil {
		return "", err
	}

	sourcesPath, err := ar.artifactSourcesPath(coord)
	if err != nil {
		return "", err
	}

	// A sources jar already known absent is not re-probed: the
	// repositories publish -sources.jar at release time or never
	// — Google publishes none for play-services artifacts — so
	// every warm sync used to pay one round-trip per repository
	// per artifact just to 404 again (a warm AdMob sync: ~200
	// round-trips, ~4s on a slow link, for zero downloads). The
	// marker is only trusted for release coordinates and only
	// when a plain sync is running: snapshots can gain a sources
	// jar with the next build, and a forced sync re-probes.
	// Bundled artifacts never fetch sources (see
	// IsBundledArtifact): the bundle exists so a fresh install
	// downloads nothing for the empty-project closure, and
	// that includes its -sources.jars. A sources jar already
	// in the store (fetched by an older version) still serves
	// below — only the download is skipped.
	if ar.IsBundledArtifact(art) && !ar.IsSourcesCached(art) {
		return "", nil
	}
	// Offline: sources are optional editor extras and the remote
	// repositories are disabled — serve a cached copy below, but
	// never fetch one and never record a missing-sources marker
	// for a check that did not run.
	if ar.Offline && !ar.IsSourcesCached(art) {
		return "", nil
	}
	markerPath := missingSourcesMarkerPath(sourcesPath)
	if !coord.IsSnapshot() && !ar.IgnoreMissingSourcesMarkers && ar.missingSourcesMarkerTrusted(markerPath) {
		return "", nil
	}

	// Register the fetch path so progress events for the sources
	// jar reach OnDownloadProgress as "<coordinate> (sources)".
	ar.registerFetchProgress(sourcesPath, art.Coordinate+" (sources)")
	defer ar.unregisterFetchProgress(sourcesPath)

	// A local hit is verified against its checksum sidecar first
	// (F2), exactly as DownloadArtifact does above: on mismatch
	// the hit is discarded and the remote fetch below
	// re-downloads it. Files with no sidecar stay trusted.
	res, err := ar.localRepo.FetchRaw(sourcesPath)
	if err == nil && res != nil {
		if verr := ar.localRepo.verifyCached(sourcesPath, res.Content); verr != nil {
			ar.warn(fmt.Sprintf("cached %s failed checksum (%v) — re-downloading.", sourcesPath, verr))
			err = verr
			res = nil
		}
	}
	if err == nil && res != nil {
		return res.CachedFile, nil
	}

	attempts := []string{localAttempt(err)}
	// allNotFound stays true only when every repository answered
	// a clean 404: a transport error, a rate-limit refusal or
	// any other failure is not "no sources jar published", and
	// must not be recorded as one — the next sync has to try
	// again instead of trusting a marker written on a bad day.
	allNotFound := true
	// stallErr remembers a stalled sources fetch across repos: a
	// stall is not "no sources jar published" either, and it must
	// surface loudly with the file named instead of vanishing
	// into the generic not-found text below.
	var stallErr *downloadStallError
	for _, repo := range ar.remoteReposFor(coord.GroupID) {
		// Checksum-verified fetch, the same path artifacts take
		// (fetchWithCache + verifyChecksums): sources jars used
		// to be fetched raw and trusted unchecked, so a corrupt
		// or substituted -sources.jar landed in the store and
		// the editor attached it. A checksum mismatch fails
		// this repo and the walk tries the next one.
		if rr, ok := repo.(*RemoteRepository); ok {
			res, err = rr.fetchWithCache(sourcesPath, true)
		} else {
			res, err = repo.FetchRaw(sourcesPath)
		}
		if err == nil && res != nil {
			// A repository HAS the jar, whatever happens below:
			// a failed Save is disk trouble, not an absent
			// sources jar, and must never be recorded as one.
			allNotFound = false
			// Save in local cache
			if cachedFile, err := ar.localRepo.Save(sourcesPath, res.Content); err == nil {
				// A sources jar that exists now must not stay
				// marked absent from an earlier check: drop
				// the marker, so the next plain sync serves
				// the jar from the store instead of skipping
				// the fetch it already made.
				if ar.localRepo != nil {
					_ = ar.localRepo.Remove(markerPath)
				}
				if ar.OnDownload != nil {
					ar.OnDownload(art.Coordinate + " (sources)")
				}
				return cachedFile, nil
			} else {
				attempts = append(attempts, "local: failed to cache "+sourcesPath+": "+err.Error())
			}
			continue
		}
		if err != nil {
			allNotFound = false
			var se *downloadStallError
			if errors.As(err, &se) && stallErr == nil {
				stallErr = se
			}
		}
		attempts = append(attempts, repoAttempt(repo, err))
		// Sources are optional editor extras: one stalled repo
		// (already retried once inside FetchRaw) ends the walk
		// instead of burning a stall window per repository.
		if stallErr != nil {
			break
		}
	}
	// A stalled sources fetch is not an absent sources jar: name
	// the file loudly (the caller warns and continues — the build
	// never needs sources jars) instead of recording a marker
	// or returning the generic not-found text.
	if stallErr != nil {
		return "", fmt.Errorf("sources jar download stalled for %s: %w", art.Coordinate, stallErr)
	}
	// Every repository 404d: record the absence, so the next
	// sync skips the probes entirely. Best-effort — a missing
	// marker only costs the probes, never the build — and
	// release coordinates only, for the snapshot reason above.
	if allNotFound && !coord.IsSnapshot() && ar.localRepo != nil {
		note := fmt.Sprintf("aixfy: no -sources.jar published for %s (checked %s); delete this file or run `aixfy sync --force` to re-check.\nrepos: %s\n", art.Coordinate, time.Now().Format(time.RFC3339), ar.repoSetFingerprint())
		_, _ = ar.localRepo.Save(markerPath, []byte(note))
	}
	return "", fmt.Errorf("sources jar not found for %s: %s", art.Coordinate, strings.Join(attempts, "; "))
}

func (ar *ArtifactResolver) resolveSnapshotPath(coord ArtifactCoordinate, extension string) (string, error) {
	if !coord.IsSnapshot() {
		if extension == "pom" {
			return coord.PomPath(), nil
		}
		return coord.ArtifactFilePath(extension), nil
	}

	// Iterate repos, skipping any whose snapshot metadata is
	// missing/unusable: the first repo must not dictate the fallback
	// path when a later repo actually publishes the snapshot. Only
	// after every repo has been tried does the literal -SNAPSHOT
	// base path apply (a last resort Maven servers do not serve).
	for _, repo := range ar.remoteRepos() {
		if rRepo, ok := repo.(*RemoteRepository); ok {
			p, err := rRepo.resolveSnapshotPath(coord, extension)
			if err == nil {
				return p, nil
			}
			if !errors.Is(err, errSnapshotMetadataMissing) {
				return "", err
			}
		}
	}

	if extension == "pom" {
		return coord.PomPath(), nil
	}
	return coord.ArtifactFilePath(extension), nil
}

// effectiveManagement merges dependencyManagement from the parent chain
// (most distant parent first) and this POM (which wins on conflicts),
// keyed by group:artifact:type:classifier.
func effectiveManagement(pom *Pom, parents []Pom) []Dependency {
	var lists [][]Dependency
	for i := len(parents) - 1; i >= 0; i-- {
		lists = append(lists, parents[i].DependencyManagement)
	}
	lists = append(lists, pom.DependencyManagement)
	return mergeManagementOrdered(lists...)
}

// mergeManagementOrdered merges dependencyManagement lists in order:
// the first occurrence of a conflict key fixes its position in the
// result. Across lists a later list replaces an earlier one (child
// over parent, nearer parent over farther) — that is Maven's
// nearest-definition-wins rule. Within one list the FIRST entry wins
// (FP2-6): Maven is first-wins inside a single dependencyManagement
// section, so a later duplicate for the same key must not replace
// the earlier one. The old code let later entries replace earlier
// ones everywhere, which picked the wrong version whenever a POM
// listed the same key twice. This keeps the order deterministic —
// ranging over a map here used to shuffle the resolved dependency
// order on every run.
func mergeManagementOrdered(lists ...[]Dependency) []Dependency {
	pos := make(map[string]int)
	var out []Dependency
	for _, list := range lists {
		seen := make(map[string]bool)
		for _, dep := range list {
			key := dep.ConflictKey()
			if seen[key] {
				continue
			}
			seen[key] = true
			if i, ok := pos[key]; ok {
				out[i] = dep
			} else {
				pos[key] = len(out)
				out = append(out, dep)
			}
		}
	}
	return out
}

func packagingToExtension(pkg string) string {
	switch pkg {
	case "bundle", "eclipse-plugin", "maven-plugin", "ejb", "ejb-client", "test-jar", "java-source", "javadoc":
		return "jar"
	default:
		return pkg
	}
}

// hasExplicitPackaging reports whether a coordinate string names a
// packaging: g:a:packaging:v (4 parts) or g:a:packaging:classifier:v
// (5 parts). A bare g:a:v does not — it only defaults to jar for the
// fetch. Mirrors ParseArtifactCoordinate's placeholder rejoin, so a
// version like ${ver:-1.0} (which contains a colon) is not mistaken
// for a packaging segment.
func hasExplicitPackaging(coord string) bool {
	parts := strings.Split(coord, ":")
	for i := 2; i < len(parts); i++ {
		if strings.HasPrefix(parts[i], "${") && !strings.Contains(parts[i], "}") {
			parts = append(parts[:i], strings.Join(parts[i:], ":"))
			break
		}
	}
	return len(parts) >= 4
}
