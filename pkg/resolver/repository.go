package resolver

import (
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aixfy/pkg/paths"
)

// ArtifactCoordinate uniquely identifies an artifact.
type ArtifactCoordinate struct {
	GroupID    string
	ArtifactID string
	Version    string
	Packaging  string
	Classifier string
}

func ParseArtifactCoordinate(coord string) (ArtifactCoordinate, error) {
	parts := strings.Split(coord, ":")
	// A property default ("${foo:-default}") contains a colon, which
	// would otherwise be read as a packaging/classifier separator and
	// split the version in two. Rejoin a segment that opens a
	// placeholder ("${...") without closing it.
	for i := 2; i < len(parts); i++ {
		if strings.HasPrefix(parts[i], "${") && !strings.Contains(parts[i], "}") {
			merged := strings.Join(parts[i:], ":")
			parts = append(parts[:i], merged)
			break
		}
	}
	// Reject path traversal in coordinate segments: group, artifact,
	// version, packaging and classifier flow unsanitised into
	// filepath.Join (LocalRepository.FetchRaw/Save) and into URL
	// paths, so a hostile POM could make the resolver read/write
	// outside the cache. Maven coordinates never legitimately
	// contain "/", "\" or ".." — classifiers use "-" and "+" only,
	// which stay allowed.
	for _, seg := range parts {
		if strings.Contains(seg, "/") || strings.Contains(seg, "\\") || strings.Contains(seg, "..") {
			return ArtifactCoordinate{}, fmt.Errorf("invalid artifact coordinate %q: segments must not contain '/', '\\' or '..'", coord)
		}
	}
	switch len(parts) {
	case 3:
		return ArtifactCoordinate{
			GroupID:    parts[0],
			ArtifactID: parts[1],
			Version:    parts[2],
			Packaging:  "jar",
		}, nil
	case 4:
		return ArtifactCoordinate{
			GroupID:    parts[0],
			ArtifactID: parts[1],
			Packaging:  parts[2],
			Version:    parts[3],
		}, nil
	case 5:
		return ArtifactCoordinate{
			GroupID:    parts[0],
			ArtifactID: parts[1],
			Packaging:  parts[2],
			Classifier: parts[3],
			Version:    parts[4],
		}, nil
	default:
		return ArtifactCoordinate{}, fmt.Errorf("invalid artifact coordinate: %s", coord)
	}
}

func (ac ArtifactCoordinate) GroupPath() string {
	return strings.ReplaceAll(ac.GroupID, ".", "/")
}

func (ac ArtifactCoordinate) BaseFilename() string {
	fn := ac.ArtifactID + "-" + ac.Version
	if ac.Classifier != "" {
		fn = fn + "-" + ac.Classifier
	}
	return fn
}

func (ac ArtifactCoordinate) PomFilename() string {
	return ac.ArtifactID + "-" + ac.Version + ".pom"
}

func (ac ArtifactCoordinate) ArtifactFilename(extension string) string {
	ext := extension
	if ext == "" {
		ext = ac.PackagingToExtension()
	}
	return ac.BaseFilename() + "." + ext
}

func (ac ArtifactCoordinate) ArtifactPath() string {
	return ac.GroupPath() + "/" + ac.ArtifactID + "/" + ac.Version
}

func (ac ArtifactCoordinate) PomPath() string {
	return ac.ArtifactPath() + "/" + ac.PomFilename()
}

func (ac ArtifactCoordinate) ArtifactFilePath(extension string) string {
	return ac.ArtifactPath() + "/" + ac.ArtifactFilename(extension)
}

func (ac ArtifactCoordinate) IsSnapshot() bool {
	return strings.HasSuffix(ac.Version, "-SNAPSHOT")
}

func (ac ArtifactCoordinate) PackagingToExtension() string {
	switch ac.Packaging {
	case "bundle", "eclipse-plugin", "maven-plugin", "ejb", "ejb-client", "test-jar", "java-source", "javadoc":
		return "jar"
	default:
		return ac.Packaging
	}
}

func (ac ArtifactCoordinate) ConflictKey() string {
	// Unified with Dependency.ConflictKey: group:artifact:type
	// [:classifier] (type = packaging here; empty means jar).
	// The old definition omitted the type, so DeduplicateVersions
	// collapsed a jar and an aar variant of the same g:a into one
	// winner while dependencyManagement treated them as distinct.
	pkg := ac.Packaging
	if pkg == "" {
		pkg = "jar"
	}
	key := ac.GroupID + ":" + ac.ArtifactID + ":" + pkg
	if ac.Classifier != "" {
		key += ":" + ac.Classifier
	}
	return key
}

func (ac ArtifactCoordinate) String() string {
	if ac.Classifier != "" {
		return ac.GroupID + ":" + ac.ArtifactID + ":" + ac.Packaging + ":" + ac.Classifier + ":" + ac.Version
	}
	if ac.Packaging != "jar" {
		return ac.GroupID + ":" + ac.ArtifactID + ":" + ac.Packaging + ":" + ac.Version
	}
	return ac.GroupID + ":" + ac.ArtifactID + ":" + ac.Version
}

// FetchResult represents files resolved from a Repository.
type FetchResult struct {
	Content    []byte
	CachedFile string
	FromCache  bool
}

// Repository is the interface for resolving Maven artifacts.
type Repository interface {
	ID() string
	Location() string
	FetchPom(coord ArtifactCoordinate) (*FetchResult, error)
	FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error)
	ListVersions(groupId, artifactId string) ([]MavenVersion, error)
	FetchRaw(path string) (*FetchResult, error)
	Close() error
}

// LocalRepository is the on-disk dependency store: the Maven-layout
// directory (group/artifact/version/...) where downloaded artifacts
// are cached. It is NOT ~/.m2/repository — aixfy keeps its own store
// so it never shares (or corrupts) the user's Maven cache.
type LocalRepository struct {
	id             string
	RepositoryPath string
}

func NewLocalRepository(path string, id string) *LocalRepository {
	return &LocalRepository{
		id:             id,
		RepositoryPath: path,
	}
}

// dependencyStorePath returns parent/"dependencies", the dependency
// store under parent. It migrates a pre-existing parent/"repository"
// there once: if the new dir does not exist yet and the old one does,
// it is renamed in place (downloads move with it, so nothing is
// re-downloaded). If both exist the old one is left alone — never
// clobber user data — and the new dir wins. A failed rename falls back
// to the old dir, so an existing install keeps working instead of
// silently starting with an empty cache.
func dependencyStorePath(parent string) string {
	newPath := filepath.Join(parent, "dependencies")
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	oldPath := filepath.Join(parent, "repository")
	if fi, err := os.Stat(oldPath); err == nil && fi.IsDir() {
		if err := os.Rename(oldPath, newPath); err == nil {
			return newPath
		}
		return oldPath
	}
	return newPath
}

func DefaultLocalRepository() *LocalRepository {
	hasLocalLib := false
	var localRepoPath string
	// The dependency store lives under the tool tree: in the new
	// layout at <install root>/dependencies, in the old layout at
	// <install root>/lib/dependencies (toolTreeParent below maps
	// the old root). The tool-tree gate is paths.IsToolTreeDir —
	// the single copy shared with pkg/services.
	toolTreeParent := func(dir string) string {
		if fi, err := os.Stat(filepath.Join(dir, "lib")); err == nil && fi.IsDir() {
			if _, err := os.Stat(filepath.Join(dir, "platform")); err != nil {
				if _, err := os.Stat(filepath.Join(dir, "tools", "aixfy-processor.jar")); err != nil {
					return filepath.Join(dir, "lib")
				}
			}
		}
		return dir
	}
	exePath, errExe := os.Executable()
	if errExe == nil {
		exeDir := filepath.Dir(exePath)
		if paths.IsToolTreeDir(exeDir) {
			hasLocalLib = true
			localRepoPath = dependencyStorePath(toolTreeParent(exeDir))
		}
	}
	if !hasLocalLib {
		cwd, errCwd := os.Getwd()
		if errCwd == nil {
			if paths.IsToolTreeDir(cwd) {
				hasLocalLib = true
				localRepoPath = dependencyStorePath(toolTreeParent(cwd))
			}
		}
	}

	if hasLocalLib {
		return NewLocalRepository(localRepoPath, "local")
	}

	// Fallback: the per-user data directory, not the executable's
	// directory — a system-wide install (C:\Program Files,
	// /usr/local/bin) is not user-writable, so a cache next to the
	// exe would fail every sync at startup. AIXFY_HOME wins when set.
	// On Android AIXFY_ANDROID_HOME wins over AIXFY_HOME, mirroring
	// services.NewFileService: it is the app-private tool-tree root
	// the app sets, and without it the store would land outside
	// that tree. We completely avoid any global system maven
	// folders (e.g. ~/.m2).
	var repoPath string
	if runtime.GOOS == "android" {
		if home := paths.ExpandHome(os.Getenv("AIXFY_ANDROID_HOME")); home != "" {
			repoPath = dependencyStorePath(home)
		}
	}
	if repoPath == "" {
		if home := paths.ExpandHome(os.Getenv("AIXFY_HOME")); home != "" {
			repoPath = dependencyStorePath(home)
		} else if home := paths.DefaultAixfyHomeDir(); home != "" {
			repoPath = dependencyStorePath(home)
		} else if exePath, errExe := os.Executable(); errExe == nil {
			repoPath = dependencyStorePath(filepath.Dir(exePath))
		} else {
			cwd, _ := os.Getwd()
			repoPath = dependencyStorePath(cwd)
		}
	}

	return NewLocalRepository(repoPath, "local")
}

func (l *LocalRepository) ID() string       { return l.id }
func (l *LocalRepository) Location() string { return l.RepositoryPath }

func (l *LocalRepository) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	return l.FetchRaw(coord.PomPath())
}

func (l *LocalRepository) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	return l.FetchRaw(coord.ArtifactFilePath(extension))
}

type MetadataXML struct {
	Versions []string `xml:"versioning>versions>version"`
}

func (l *LocalRepository) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	groupPath := strings.ReplaceAll(groupId, ".", "/")
	metadataLocalPath := filepath.Join(l.RepositoryPath, groupPath, artifactId, "maven-metadata-local.xml")
	data, err := os.ReadFile(metadataLocalPath)
	if err != nil {
		metadataPath := filepath.Join(l.RepositoryPath, groupPath, artifactId, "maven-metadata.xml")
		data, err = os.ReadFile(metadataPath)
	}

	if err == nil {
		var meta MetadataXML
		if unmarshalXML(data, &meta) == nil {
			var versions []MavenVersion
			for _, v := range meta.Versions {
				versions = append(versions, ParseMavenVersion(v))
			}
			return versions, nil
		}
	}

	// Fallback to directory scan
	dirPath := filepath.Join(l.RepositoryPath, groupPath, artifactId)
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, nil
	}

	var versions []MavenVersion
	for _, entry := range entries {
		if entry.IsDir() {
			vStr := entry.Name()
			if versionDirHasArtifact(filepath.Join(dirPath, vStr), artifactId, vStr) {
				versions = append(versions, ParseMavenVersion(vStr))
			}
		}
	}
	return versions, nil
}

// versionDirHasArtifact reports whether a version directory holds
// the artifact itself: the pom (<artifact>-<version>.pom) or any
// other artifact file with the <artifact>-<version>. prefix (jar,
// aar, ...). A version installed without its pom used to be
// invisible to ListVersions. Checksum sidecars (.sha1/.md5/...) do
// not count: a lone sidecar proves nothing was installed.
//
// R2-R8: a snapshot version directory holds timestamped files
// only (<artifact>-<base>-<YYYYMMDD.HHMMSS-N>.<ext>), never the
// literal <artifact>-<version>. file — so the prefix above never
// matched and ListVersions' dir-scan fallback skipped every
// snapshot version. A -SNAPSHOT version also counts when it holds
// a timestamped artifact file (same isSnapshotTimestamp shape
// snapshotPathFromLocalDir uses); a sidecar or a malformed
// timestamp still does not count.
func versionDirHasArtifact(dir, artifactId, version string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	prefix := artifactId + "-" + version + "."
	var tsPrefix string
	if strings.HasSuffix(version, "-SNAPSHOT") {
		tsPrefix = artifactId + "-" + strings.TrimSuffix(version, "-SNAPSHOT") + "-"
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".sha1"),
			strings.HasSuffix(name, ".md5"),
			strings.HasSuffix(name, ".sha256"),
			strings.HasSuffix(name, ".sha512"):
			continue
		}
		if strings.HasPrefix(name, prefix) {
			return true
		}
		if tsPrefix != "" && strings.HasPrefix(name, tsPrefix) {
			rest := strings.TrimPrefix(name, tsPrefix)
			// The timestamp ends at the first '.' (extension)
			// or '-' (classifier, e.g. -sources.jar) at or
			// after its shortest length; the segment before
			// it must be exactly a snapshot timestamp.
			end := -1
			for i := 16; i < len(rest); i++ {
				if rest[i] == '.' || rest[i] == '-' {
					end = i
					break
				}
			}
			if end >= 0 && isSnapshotTimestamp(rest[:end]) {
				return true
			}
		}
	}
	return false
}

func (l *LocalRepository) FetchRaw(path string) (*FetchResult, error) {
	full := filepath.Join(l.RepositoryPath, path)
	info, err := os.Stat(full)
	if err != nil {
		return nil, nil // Not found
	}
	if info.Size() == 0 {
		return nil, nil
	}
	// A cached file is local disk, but it is still untrusted input
	// for memory purposes: a hand-placed multi-gigabyte file must
	// not be slurped whole (see maxFetchBytes).
	if info.Size() > maxFetchBytes {
		return nil, fmt.Errorf("cached file %s is %d bytes, over the %d-byte fetch limit", path, info.Size(), maxFetchBytes)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	return &FetchResult{
		Content:    data,
		CachedFile: full,
		FromCache:  true,
	}, nil
}

// Has reports whether a usable cached file exists at path: present,
// non-empty, and under the fetch size limit. A cheap existence
// probe for the sync totals (how many artifacts are already
// cached) — unlike FetchRaw it never reads the file, and unlike a
// download it never verifies the checksum, so a corrupt cached
// file still counts here and is re-downloaded (and reported as
// such) by the download itself.
func (l *LocalRepository) Has(path string) bool {
	full := filepath.Join(l.RepositoryPath, path)
	info, err := os.Stat(full)
	if err != nil || info.Size() == 0 || info.Size() > maxFetchBytes {
		return false
	}
	return true
}

// Remove deletes a file from the local store. A missing file is
// not an error: the caller is clearing a record (a stale
// missing-sources marker), not demanding the file exist. The path
// is held to the same escape rule as Save.
func (l *LocalRepository) Remove(path string) error {
	full := filepath.Join(l.RepositoryPath, path)
	if rel, err := filepath.Rel(l.RepositoryPath, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to remove %q: path escapes the local repository", path)
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (l *LocalRepository) Save(path string, content []byte) (string, error) {
	full := filepath.Join(l.RepositoryPath, path)
	// R2-R1: refuse any path that escapes the store, whatever
	// caller built it — snapshot metadata values used to flow
	// unsanitized into this path, so a hostile repository could
	// make the resolver write outside the cache. Coordinate
	// segments are validated the same way in
	// ParseArtifactCoordinate; this is the backstop for any
	// other path source.
	if rel, err := filepath.Rel(l.RepositoryPath, full); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to save %q: path escapes the local repository", path)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		return "", err
	}
	// Atomic write (tmp + rename, as CacheBox does): a crash or a
	// concurrent writer must never leave a half-written jar/pom in the
	// cache. The temp file is created with O_EXCL under an
	// unpredictable name: the old PID+timestamp name was guessable,
	// and os.WriteFile follows a pre-planted symlink at that name,
	// redirecting the cached file write elsewhere.
	tmpFile, err := os.CreateTemp(filepath.Dir(full), ".aixfy-save-*")
	if err != nil {
		return "", err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(content); err != nil {
		tmpFile.Close()
		os.Remove(tmp)
		return "", err
	}
	// R2-R6 (FIMP-22 class): flush the content to disk before
	// the rename — without it a crash can leave a zero-length
	// cached file behind after the rename, even though the write
	// "succeeded".
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed cached file ends up 0600. Preserve the mode the
	// file already had, or 0644 for a new file.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(full); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, full); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// R2-R6: the rename itself must survive a crash too.
	syncDirBestEffort(filepath.Dir(full))
	return full, nil
}

// syncDirBestEffort flushes a directory to disk after a rename, so
// the rename itself survives a crash — not just the file content
// (tmp.Sync covers the content). Best-effort on purpose: the content
// is already synced, so a failed dir sync only risks falling back
// to the previous file — a safe state — never a torn one. Returning
// an error here would be worse: the rename already happened, so a
// caller that treats the error as "did not happen" would roll back
// a file that is already in place. Same shape as the
// pkg/commands helper (FIMP-22); package resolver cannot import
// pkg/commands.
func syncDirBestEffort(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	_ = d.Close()
}

func (l *LocalRepository) Close() error { return nil }

// RemoteRepository fetches from HTTP endpoints.
type RemoteRepository struct {
	id         string
	URL        string
	LocalCache *LocalRepository
	client     *http.Client
	// OnFetchProgress, when set, is called while a response body is
	// read: (repo-relative path, bytes read so far, total bytes from
	// Content-Length, or -1 when the server sends none). Throttled
	// to ~100ms between calls, plus a final call at EOF, so a
	// listener can render live per-file progress without being
	// flooded. It fires for every fetch (POMs, metadata, checksums
	// included) — the listener filters by path. Nil means no
	// reporting; the read itself is unchanged.
	OnFetchProgress func(path string, downloaded, total int64)
	// OnWarn, when set, receives warning messages that used to go
	// straight to stderr as raw "Warning: ..." lines (a cached
	// file failing its checksum, an artifact with no checksum
	// published). NewArtifactResolver wires it to the resolver's
	// hook, so the commands layer's lgr.Warn is the only printer.
	// Nil keeps the old raw stderr line.
	OnWarn func(msg string)
	// checksumAlgoMemo remembers which checksum extension this
	// repository actually published for the last verified file
	// (".sha1" for Maven Central and Google, ".sha256" for
	// some custom repos), so verifyChecksums probes that one
	// first instead of paying two 404 round-trips (.sha256,
	// .sha512) per file per repo on every sync. Guarded by
	// checksumAlgoMu: downloads run in parallel. Only a
	// positive find is memoised -- a repo that published no
	// checksum for one artifact may publish one for the next,
	// so "none" is never remembered.
	checksumAlgoMu   sync.Mutex
	checksumAlgoMemo string
}

// fetchProgressReader wraps a response body and reports bytes read
// to onProgress: at most once per progressReportInterval, plus
// always at EOF (so the finished count is reported even for a tiny
// file that arrives in a single read). total is the response's
// Content-Length (-1 when unknown). A nil onProgress reads
// straight through.
type fetchProgressReader struct {
	r            io.Reader
	path         string
	total        int64
	downloaded   int64
	lastReported int64
	lastReport   time.Time
	// lastByteNano is the UnixNano time of the last Read that
	// returned bytes — the stall watchdog in
	// readBodyWithStallWatch watches it while ReadAll is blocked
	// in Read, so a download that stops delivering bytes can be
	// aborted instead of freezing the progress line.
	lastByteNano atomic.Int64
	onProgress   func(path string, downloaded, total int64)
}

func (p *fetchProgressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.downloaded += int64(n)
		p.lastByteNano.Store(time.Now().UnixNano())
	}
	if p.onProgress == nil {
		return n, err
	}
	now := time.Now()
	switch {
	case err == io.EOF:
		// Final read: report the finished count, unless the
		// previous report already carried it.
		if p.downloaded != p.lastReported {
			p.onProgress(p.path, p.downloaded, p.total)
			p.lastReported = p.downloaded
			p.lastReport = now
		}
	case n > 0 && now.Sub(p.lastReport) >= progressReportInterval:
		p.onProgress(p.path, p.downloaded, p.total)
		p.lastReported = p.downloaded
		p.lastReport = now
	}
	return n, err
}

// warn routes a warning through OnWarn when set, or to raw stderr
// ("Warning: ...") when not — the old behavior, kept so a repo
// used without a Logger still says something instead of swallowing
// the warning.
func (r *RemoteRepository) warn(msg string) {
	if r.OnWarn != nil {
		r.OnWarn(msg)
		return
	}
	fmt.Fprintf(os.Stderr, "Warning: %s\n", msg)
}

// progressReportInterval throttles fetch progress reports: a fast
// download must not call the listener per 32KB chunk.
const progressReportInterval = 100 * time.Millisecond

func NewRemoteRepository(urlStr string, id string, cache *LocalRepository) *RemoteRepository {
	if !strings.HasSuffix(urlStr, "/") {
		urlStr += "/"
	}
	repo := &RemoteRepository{
		id:         id,
		URL:        urlStr,
		LocalCache: cache,
		// No total http.Client.Timeout: it bounded the WHOLE
		// request at 30s, so a large jar on a slow link died
		// mid-body even while bytes were flowing steadily --
		// and the repo walk then repeated the 30s burn on
		// every repository. What must be bounded is a
		// connection that never starts (dial / TLS / response
		// headers, below) and a body that stops delivering
		// (the 20s no-byte stall watchdog in
		// readBodyWithStallWatch, with one same-repo retry).
		// A slow-but-moving download now survives as long as
		// bytes keep arriving.
		client: &http.Client{
			Transport: &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   15 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
				ExpectContinueTimeout: time.Second,
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConnsPerHost:   16,
			},
		},
	}
	// Central and Google publish only .sha1/.md5 checksums.
	// Seeding the memo saves every parallel worker probing
	// .sha256 and .sha512 first and eating two 404s per file
	// until one of them happens to set it.
	for _, host := range []string{"repo1.maven.org", "repo.maven.apache.org", "dl.google.com", "maven-central.storage-download.googleapis.com"} {
		if strings.Contains(urlStr, host) {
			repo.checksumAlgoMemo = ".sha1"
			break
		}
	}
	return repo
}

func (r *RemoteRepository) ID() string       { return r.id }
func (r *RemoteRepository) Location() string { return r.URL }

func (r *RemoteRepository) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	path, err := r.resolveSnapshotPath(coord, "pom")
	if err != nil {
		// Only "no metadata here" falls back to the literal
		// -SNAPSHOT filename. A real fetch/parse error must
		// propagate: silently taking the literal path after a
		// failed metadata fetch fails later as a confusing
		// "POM not found" instead of naming the real cause.
		if !errors.Is(err, errSnapshotMetadataMissing) {
			return nil, err
		}
		path = coord.PomPath()
	}
	return r.fetchWithCache(path, true)
}

func (r *RemoteRepository) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	path, err := r.resolveSnapshotPath(coord, extension)
	if err != nil {
		if !errors.Is(err, errSnapshotMetadataMissing) {
			return nil, err
		}
		path = coord.ArtifactFilePath(extension)
	}
	return r.fetchWithCache(path, true)
}

type MetadataSnapshot struct {
	XMLName          xml.Name             `xml:"metadata"`
	GroupId          string               `xml:"groupId"`
	ArtifactId       string               `xml:"artifactId"`
	Version          string               `xml:"version"`
	Timestamp        string               `xml:"versioning>snapshot>timestamp"`
	BuildNumber      string               `xml:"versioning>snapshot>buildNumber"`
	LocalCopy        bool                 `xml:"versioning>snapshot>localCopy"`
	SnapshotVersions []SnapshotVersionXml `xml:"versioning>snapshotVersions>snapshotVersion"`
}

type SnapshotVersionXml struct {
	Extension  string `xml:"extension"`
	Value      string `xml:"value"`
	Classifier string `xml:"classifier"`
}

func (r *RemoteRepository) resolveSnapshotPath(coord ArtifactCoordinate, extension string) (string, error) {
	if !coord.IsSnapshot() {
		if extension == "pom" {
			return coord.PomPath(), nil
		}
		return coord.ArtifactFilePath(extension), nil
	}

	metadataPath := coord.ArtifactPath() + "/maven-metadata.xml"
	metaResult, err := r.FetchRaw(metadataPath)
	if err != nil {
		// FP2-7: a metadata fetch *error* (rate-limit, egress
		// down) used to abort the whole resolution, even though
		// the timestamped artifact from a previous successful
		// sync sits in the local store. Fall back to the local
		// store first — a cached copy of the metadata itself,
		// then a scan of the version directory for a timestamped
		// artifact file — and only fail when neither can name
		// the snapshot.
		if p, ferr := r.snapshotPathFromLocalCache(coord, extension); ferr == nil {
			return p, nil
		}
		return "", fmt.Errorf("failed to fetch snapshot metadata for %s: %w", coord.String(), err)
	}
	if metaResult == nil {
		// 404: no metadata here — the caller must try the next repo
		// instead of taking this repo's literal -SNAPSHOT path.
		return "", errSnapshotMetadataMissing
	}
	// FP2-7: snapshot metadata was fetched with raw FetchRaw, never
	// through the caching path, so it was never stored locally —
	// the next offline resolution had nothing to fall back to.
	// Cache it (best-effort) so a later fetch error can resolve
	// from the store.
	if r.LocalCache != nil {
		_, _ = r.LocalCache.Save(metadataPath, metaResult.Content)
	}

	var meta MetadataSnapshot
	if err := unmarshalXML(metaResult.Content, &meta); err != nil {
		// The repo HAS metadata but it does not parse: that is a
		// real error, not "missing" — another repo's good metadata
		// must not silently paper over a corrupt one, and the
		// failure must name the document.
		return "", fmt.Errorf("invalid snapshot metadata for %s: %w", coord.String(), err)
	}
	if p, ok := snapshotPathFromMetadata(coord, extension, &meta); ok {
		return p, nil
	}

	// Metadata exists but names no usable snapshot version for this
	// extension/classifier: another repo may have it.
	return "", errSnapshotMetadataMissing
}

// snapshotMetadataValueSafe reports whether a server-supplied
// snapshot metadata value may be used in a file path (R2-R1):
// Maven snapshot values are version-like tokens (digits, dots,
// dashes) and never legitimately contain a path separator or a
// ".." segment — the same rule ParseArtifactCoordinate applies to
// coordinate segments. A value that fails is unusable, not an
// error: the caller falls back to the next repository.
func snapshotMetadataValueSafe(v string) bool {
	if v == "" {
		return false
	}
	return !strings.Contains(v, "/") && !strings.Contains(v, "\\") && !strings.Contains(v, "..")
}

// snapshotPathFromMetadata computes the timestamped snapshot path
// from parsed maven-metadata.xml, or reports false when the
// metadata names no usable snapshot version for this
// extension/classifier.
func snapshotPathFromMetadata(coord ArtifactCoordinate, extension string, meta *MetadataSnapshot) (string, bool) {
	ext := extension
	if ext == "" {
		ext = coord.PackagingToExtension()
	}

	// Look for matching snapshotVersion
	for _, sv := range meta.SnapshotVersions {
		if sv.Extension == ext && sv.Classifier == coord.Classifier {
			// R2-R1: sv.Value is server-supplied — a ".." or
			// separator in it would climb out of the store
			// when the path is saved. Skip an unsafe entry;
			// another entry (or the timestamp branch) may
			// still name a usable version.
			if !snapshotMetadataValueSafe(sv.Value) {
				continue
			}
			return coord.ArtifactPath() + "/" + coord.ArtifactID + "-" + sv.Value + formatClassifier(coord.Classifier) + "." + ext, true
		}
	}

	if meta.Timestamp != "" && !meta.LocalCopy {
		// R2-R1: timestamp and buildNumber are server-supplied
		// too — reject an unsafe one instead of building a
		// path that escapes the store.
		if !snapshotMetadataValueSafe(meta.Timestamp) || (meta.BuildNumber != "" && !snapshotMetadataValueSafe(meta.BuildNumber)) {
			return "", false
		}
		base := strings.TrimSuffix(coord.Version, "-SNAPSHOT")
		// The buildNumber (and its dash) only exists when the
		// metadata carries one: without it Maven names the file
		// base-timestamp, and base-timestamp- (trailing dash)
		// matches nothing a repository ever publishes (D-P2-20).
		resolvedVer := base + "-" + meta.Timestamp
		if meta.BuildNumber != "" {
			resolvedVer += "-" + meta.BuildNumber
		}
		return coord.ArtifactPath() + "/" + coord.ArtifactID + "-" + resolvedVer + formatClassifier(coord.Classifier) + "." + ext, true
	}

	return "", false
}

// snapshotPathFromLocalCache resolves a snapshot to its timestamped
// path using only the local store, for when the remote metadata
// fetch failed (FP2-7): first a cached copy of
// maven-metadata.xml (saved by resolveSnapshotPath on every
// successful fetch), then — when no metadata was ever cached — a
// scan of the version directory for the newest timestamped
// artifact file matching this extension and classifier.
func (r *RemoteRepository) snapshotPathFromLocalCache(coord ArtifactCoordinate, extension string) (string, error) {
	if r.LocalCache == nil {
		return "", fmt.Errorf("no local cache configured")
	}
	metadataPath := coord.ArtifactPath() + "/maven-metadata.xml"
	if cached, err := r.LocalCache.FetchRaw(metadataPath); err == nil && cached != nil {
		var meta MetadataSnapshot
		if err := unmarshalXML(cached.Content, &meta); err == nil {
			if p, ok := snapshotPathFromMetadata(coord, extension, &meta); ok {
				return p, nil
			}
		}
	}
	return r.snapshotPathFromLocalDir(coord, extension)
}

// snapshotPathFromLocalDir picks the newest timestamped artifact
// file for this snapshot in the local version directory. The
// timestamp (YYYYMMDD.HHMMSS-build) sorts lexicographically, so
// the greatest matching filename is the newest. The middle segment
// must be exactly a timestamp and build number, so a
// -sources.jar or a checksum sidecar sharing the prefix is never
// mistaken for the artifact itself.
func (r *RemoteRepository) snapshotPathFromLocalDir(coord ArtifactCoordinate, extension string) (string, error) {
	ext := extension
	if ext == "" {
		ext = coord.PackagingToExtension()
	}
	dir := filepath.Join(r.LocalCache.RepositoryPath, coord.ArtifactPath())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	base := strings.TrimSuffix(coord.Version, "-SNAPSHOT")
	prefix := coord.ArtifactID + "-" + base + "-"
	suffix := formatClassifier(coord.Classifier) + "." + ext
	best := ""
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		middle := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if !isSnapshotTimestamp(middle) {
			continue
		}
		if name > best {
			best = name
		}
	}
	if best == "" {
		return "", fmt.Errorf("no cached timestamped artifact for %s in %s", coord.String(), dir)
	}
	return coord.ArtifactPath() + "/" + best, nil
}

// isSnapshotTimestamp reports whether s is a Maven snapshot
// timestamp with build number: YYYYMMDD.HHMMSS-N.
func isSnapshotTimestamp(s string) bool {
	// YYYYMMDD.HHMMSS-N — 8 digits, a dot, 6 digits, a dash, digits.
	if len(s) < 17 {
		return false
	}
	for i, c := range s {
		switch {
		case i < 8:
			if c < '0' || c > '9' {
				return false
			}
		case i == 8:
			if c != '.' {
				return false
			}
		case i < 15:
			if c < '0' || c > '9' {
				return false
			}
		case i == 15:
			if c != '-' {
				return false
			}
		default:
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	return true
}

// errSnapshotMetadataMissing marks a snapshot whose version metadata
// could not be fetched or carried no usable snapshot version. It is a
// "try the next repository" signal, not a failure: the literal
// -SNAPSHOT filename is only a last resort after all repos are tried.
var errSnapshotMetadataMissing = errors.New("snapshot metadata not found")

func formatClassifier(c string) string {
	if c != "" {
		return "-" + c
	}
	return ""
}

func (r *RemoteRepository) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	groupPath := strings.ReplaceAll(groupId, ".", "/")
	metadataPath := groupPath + "/" + artifactId + "/maven-metadata.xml"

	metaResult, err := r.FetchRaw(metadataPath)
	if err != nil {
		// A failed fetch is not a miss: swallowing the error here
		// made `deps outdated` report a present artifact as "not
		// found in the repository" after a timeout or rate-limit,
		// and made resolveRangeVersion silently skip a repo that
		// was merely unreachable. Only a nil result (a 404) is a
		// miss. Callers already handle an error: the composite
		// only surfaces it when no repo produced versions, and
		// resolveRangeVersion skips the failing repo.
		return nil, err
	}
	if metaResult == nil {
		return nil, nil
	}

	var meta MetadataXML
	if err := unmarshalXML(metaResult.Content, &meta); err != nil {
		return nil, err
	}

	var versions []MavenVersion
	for _, v := range meta.Versions {
		versions = append(versions, ParseMavenVersion(v))
	}
	return versions, nil
}

func (r *RemoteRepository) fetchWithCache(path string, verifyChecksum bool) (*FetchResult, error) {
	if r.LocalCache != nil {
		cached, err := r.LocalCache.FetchRaw(path)
		if err == nil && cached != nil {
			// The local cache used to be trusted blindly: a corrupt
			// or half-written file was served forever. If a checksum
			// file sits next to the cached file, verify against it;
			// on mismatch fall through and re-download. Files with
			// no checksum on disk are still trusted (hand-placed
			// files have none).
			if verr := r.LocalCache.verifyCached(path, cached.Content); verr != nil {
				r.warn(fmt.Sprintf("cached %s failed checksum (%v) — re-downloading.", path, verr))
			} else {
				return cached, nil
			}
		}
	}

	result, err := r.FetchRaw(path)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}

	// Verify checksums
	if verifyChecksum {
		if err := r.verifyChecksums(path, result.Content); err != nil {
			// Checksum failed, return error or print warning based on policy (we log/warn and fail on true error)
			return nil, err
		}
	}

	if r.LocalCache != nil {
		cachedFile, err := r.LocalCache.Save(path, result.Content)
		if err == nil {
			result.CachedFile = cachedFile
			result.FromCache = true
		}
		// No separate checksum-caching loop here: verifyChecksums
		// above already saved the one checksum it used, which is
		// exactly the file a later cache hit verifies against
		// (verifyCached tries .sha256, .sha512, .sha1 in the same
		// order). The old loop re-fetched all three extensions
		// unconditionally — three more sequential round-trips per
		// file, two of them usually 404s it had just probed — so
		// every POM and jar cost up to 7 round-trips instead of 4,
		// and a cold Xtend sync (4 POMs) sat silent for 30s+ on a
		// slow link with only the heartbeat to show for it.
	}

	return result, nil
}

// verifyCached checks content against a checksum file cached next to
// it (.sha256, then .sha512, then .sha1, then .md5 — strongest
// first, the weak ones only as fallbacks; an MD5-only artifact's
// cached sidecar used to be written by verifyChecksums and then
// never read back, so its cache hits were trusted blindly). It
// returns nil when no checksum file exists (nothing to verify
// against) or the checksum matches.
func (l *LocalRepository) verifyCached(path string, content []byte) error {
	for _, ext := range []string{".sha256", ".sha512", ".sha1", ".md5"} {
		data, err := os.ReadFile(filepath.Join(l.RepositoryPath, path+ext))
		if err != nil {
			continue
		}
		expected := strings.TrimSpace(strings.Split(string(data), " ")[0])
		var actual string
		switch ext {
		case ".md5":
			actual = computeMD5(content)
		case ".sha1":
			actual = computeSHA1(content)
		case ".sha256":
			actual = computeSHA256(content)
		case ".sha512":
			actual = computeSHA512(content)
		}
		if !strings.EqualFold(expected, actual) {
			return fmt.Errorf("checksum validation failed (%s) for %s: expected %s, got %s", ext, path, expected, actual)
		}
		return nil
	}
	return nil
}

func (r *RemoteRepository) verifyChecksums(path string, content []byte) error {
	// Try each checksum the remote publishes, strongest first among
	// the ones actually present: SHA-256, SHA-512, SHA-1, then MD5.
	// (SHA-256/SHA-512 were never tried even though the helpers exist.)
	// The extension this repo published last time goes first (see
	// checksumAlgoMemo): Central and Google publish only .sha1/.md5,
	// so the strongest-first order paid two 404 probes per file
	// before reaching the checksum that exists. The memo only
	// reorders the probes -- every published checksum is still
	// tried before the artifact is accepted unverified, and a
	// mismatch on the memoised algorithm still fails loudly.
	type algo struct {
		ext  string
		name string
		sum  func([]byte) string
	}
	algos := []algo{
		{".sha256", "SHA-256", computeSHA256},
		{".sha512", "SHA-512", computeSHA512},
		{".sha1", "SHA-1", computeSHA1},
		{".md5", "MD5", computeMD5},
	}
	r.checksumAlgoMu.Lock()
	memo := r.checksumAlgoMemo
	r.checksumAlgoMu.Unlock()
	if memo != "" {
		for i, a := range algos {
			if a.ext == memo && i > 0 {
				algos = append([]algo{a}, append(algos[:i], algos[i+1:]...)...)
				break
			}
		}
	}
	for _, a := range algos {
		res, err := r.FetchRaw(path + a.ext)
		if err != nil {
			// A failed fetch is NOT "no checksum published": the
			// checksum endpoint may be rate-limited (429/5xx
			// retries already exhausted inside FetchRaw), and
			// accepting the artifact unverified would defeat the
			// checksum defence exactly then. Fail loudly.
			return fmt.Errorf("failed to fetch %s checksum for %s: %w", a.name, path, err)
		}
		if res == nil {
			// 404: this checksum is not published; try the next one.
			continue
		}
		expected := strings.TrimSpace(strings.Split(string(res.Content), " ")[0])
		actual := a.sum(content)
		if !strings.EqualFold(expected, actual) {
			return fmt.Errorf("checksum validation failed (%s) for %s: expected %s, got %s", a.name, path, expected, actual)
		}
		// Remember what this repo publishes, so the next file
		// probes it first (see checksumAlgoMemo).
		r.checksumAlgoMu.Lock()
		r.checksumAlgoMemo = a.ext
		r.checksumAlgoMu.Unlock()
		// Cache the checksum that verified this file, so a later
		// cache hit can be verified from disk without a network
		// round-trip (verifyCached tries .sha256, .sha512, .sha1,
		// then .md5). Best-effort:
		// the artifact itself is already verified, and a missing
		// cache file only means the next hit trusts the bytes.
		// This is also the only checksum fetch now: the old
		// fetchWithCache loop re-fetched all three extensions
		// after this, three wasted round-trips per file.
		if r.LocalCache != nil {
			_, _ = r.LocalCache.Save(path+a.ext, res.Content)
		}
		return nil
	}

	// No checksum is published at all for this artifact: it is
	// accepted unverified (many repositories publish none, so
	// failing here would break legitimate builds) — but silently
	// accepting it used to hide the fact from the user entirely.
	// Say so, naming the path.
	r.warn(fmt.Sprintf("no checksum published for %s — artifact accepted unverified.", path))
	return nil
}

// fetchStallTimeout bounds how long a single file download may go
// without receiving any bytes. There is no total client timeout
// (a large jar on a slow link must survive while bytes flow), so
// this watchdog is what stops a server (or proxy) that holds the
// connection open without sending — the guava -sources.jar stall
// on a phone froze the progress line with only the "Still
// working" heartbeat to show for it. A file that delivers zero
// bytes for 20s is stalled, not slow — a slow-but-moving
// download keeps resetting the clock. The stall gets one
// same-repo retry inside FetchRaw; the repo walks then cap how
// many repositories may stall in turn (maxRepoStalls) instead of
// burning a stall window on every repository in the list.
// A var, not a const, so tests can lower it.
var fetchStallTimeout = 20 * time.Second

// downloadStallError reports a body read that delivered no bytes
// for fetchStallTimeout: the file, the repo, and how far it got.
// It is retried once inside FetchRaw, then surfaces loudly — the
// caller must name the file instead of hanging silently.
type downloadStallError struct {
	path     string
	repo     string
	received int64
	total    int64
	timeout  time.Duration
}

func (e *downloadStallError) Error() string {
	total := "unknown size"
	if e.total > 0 {
		total = formatStallBytes(e.total)
	}
	return fmt.Sprintf("download stalled: %s from %s — no bytes received for %s (%s of %s received)", e.path, sanitizeURL(e.repo), e.timeout, formatStallBytes(e.received), total)
}

// IsDownloadStall reports whether err is (or wraps) a
// downloadStallError.
func IsDownloadStall(err error) bool {
	var se *downloadStallError
	return errors.As(err, &se)
}

// maxRepoStalls caps a repository walk after download stalls:
// each stalled repo already retried once inside FetchRaw (two
// stall windows), so walking the whole list after stalls only
// multiplies the wait — four repos meant ~160s of silence for
// one file. Two stalled repositories are enough evidence the
// link or the file is the problem, not the repo choice; the
// walk stops and the stall error surfaces. A 404 walk is
// unaffected: only stalls count.
const maxRepoStalls = 2

// formatStallBytes renders a byte count for a stall message
// (B, KB, MB with two decimals).
func formatStallBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/1024.0/1024.0)
	case n >= 1024:
		return fmt.Sprintf("%.2f KB", float64(n)/1024.0)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// readBodyWithStallWatch reads one 200 response body, aborting the
// read when no bytes arrive for fetchStallTimeout. The watchdog
// ticks every second and closes the body when the last byte is
// older than the timeout; the close unblocks ReadAll, and the
// stall is reported as a downloadStallError naming the file and
// the repo. The caller still closes the body afterwards (a second
// Close is a no-op for an http response body).
func (r *RemoteRepository) readBodyWithStallWatch(resp *http.Response, path string) ([]byte, error) {
	pr := &fetchProgressReader{
		r:          io.LimitReader(resp.Body, maxFetchBytes+1),
		path:       path,
		total:      resp.ContentLength,
		onProgress: r.OnFetchProgress,
	}
	pr.lastByteNano.Store(time.Now().UnixNano())
	// Capture the timeout once: the watchdog goroutine must not
	// read the package var (tests lower it, and a tick racing
	// the restore is a data race).
	stallTimeout := fetchStallTimeout
	done := make(chan struct{})
	defer close(done)
	var stallFired atomic.Bool
	go func() {
		interval := stallTimeout / 4
		if interval > time.Second {
			interval = time.Second
		}
		if interval < 10*time.Millisecond {
			interval = 10 * time.Millisecond
		}
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if time.Since(time.Unix(0, pr.lastByteNano.Load())) > stallTimeout {
					stallFired.Store(true)
					resp.Body.Close()
					return
				}
			}
		}
	}()
	data, err := io.ReadAll(pr)
	if err != nil {
		if stallFired.Load() {
			return nil, &downloadStallError{path: path, repo: r.URL, received: pr.downloaded, total: pr.total, timeout: stallTimeout}
		}
		return nil, err
	}
	return data, nil
}

func (r *RemoteRepository) FetchRaw(path string) (*FetchResult, error) {
	fullURL, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	ref, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	targetURL := fullURL.ResolveReference(ref).String()

	// Transient failures (HTTP 429 and 5xx) are retried with bounded
	// exponential backoff: Maven Central rate-limits bursts from
	// shared egress IPs, so a POM fetch that trips the limiter
	// mid-build must wait out the window instead of failing the
	// whole build. 404 is permanent (no retry), as are transport
	// errors (a refused connection will not heal in a second) and
	// checksum mismatches, which are handled by the caller and mean
	// corrupt data, not a transient failure. Each attempt is
	// bounded by the transport's connect/header timeouts and the
	// body stall watchdog, never by a total-request clock.
	attempts := 0
	// stalledOnce tracks the single retry a stalled body gets: a
	// slow proxy or a hiccuping repo may serve the second GET
	// fine, and one stall must not fail a build a retry would
	// have saved. The second stall fails loudly (see
	// downloadStallError) instead of hanging silently.
	stalledOnce := false
	for attempt := 1; attempt <= maxFetchAttempts; attempt++ {
		attempts = attempt
		resp, err := r.client.Get(targetURL)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusNotFound {
			resp.Body.Close()
			return nil, nil
		}
		if resp.StatusCode == http.StatusOK {
			// Bound the read: a server that streams forever (or
			// serves a multi-gigabyte "artifact") used to be
			// slurped whole with io.ReadAll and could OOM the
			// process — the stall watchdog bounds silence, not
			// bytes.
			// Read one byte past the limit so an over-limit body
			// is detected instead of silently truncated. The
			// progress reader reports bytes as they arrive (see
			// OnFetchProgress); it changes nothing about the
			// bytes read. The stall watch aborts a body that
			// stops delivering bytes (see readBodyWithStallWatch).
			data, err := r.readBodyWithStallWatch(resp, path)
			resp.Body.Close()
			if err != nil {
				if IsDownloadStall(err) && !stalledOnce {
					stalledOnce = true
					// Say so NOW, not only when the retry
					// also stalls: the retry costs another
					// full stall window, so a silent retry
					// reads as a frozen progress line for
					// 40s+ (the CJHCH 87% stall) while the
					// build is actually working the problem.
					// The warning names the file and the
					// bytes it reached, so the user sees
					// what is stuck instead of a frozen
					// percent — and the retry still gets
					// its chance to save the build.
					r.warn(fmt.Sprintf("%v — retrying once", err))
					continue
				}
				return nil, err
			}
			if int64(len(data)) > maxFetchBytes {
				return nil, fmt.Errorf("response for %s exceeds the %d-byte fetch limit", sanitizeURL(targetURL), maxFetchBytes)
			}
			return &FetchResult{
				Content:   data,
				FromCache: false,
			}, nil
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
		// Drain the body so the connection can be reused, then close.
		// The drain is bounded too: an error response with an
		// unbounded body must not stall the retry loop.
		_, _ = io.CopyN(io.Discard, resp.Body, maxRetryDrainBytes)
		resp.Body.Close()
		if !retryable || attempt == maxFetchAttempts {
			if attempts > 1 {
				return nil, fmt.Errorf("HTTP error %d resolving %s (after %d attempts)", resp.StatusCode, sanitizeURL(targetURL), attempts)
			}
			return nil, fmt.Errorf("HTTP error %d resolving %s", resp.StatusCode, sanitizeURL(targetURL))
		}
		wait := retryDelay(attempt, retryAfter)
		time.Sleep(wait)
	}
	// Unreachable: the loop always returns on the last attempt.
	return nil, fmt.Errorf("HTTP error resolving %s (after %d attempts)", sanitizeURL(targetURL), attempts)
}

// maxFetchAttempts bounds retries of transient HTTP failures: 3
// attempts total. retryBackoff is the wait before attempts 2 and 3;
// maxRetryAfter caps a server-sent Retry-After so one slow response
// cannot stall a build for minutes.
const maxFetchAttempts = 3

// maxFetchBytes caps a single fetched file (remote body or cached
// file): 512 MiB. No legitimate Maven artifact for an App Inventor
// extension is anywhere near that size (the largest resolved here
// are tens of megabytes), while an unbounded read lets a hostile or
// broken server OOM the process. A var, not a const, so tests can
// lower it without serving half a gigabyte.
var maxFetchBytes int64 = 512 << 20

// maxRetryDrainBytes caps how much of a failed response body is
// drained for connection reuse.
const maxRetryDrainBytes = 1 << 20

const maxRetryAfter = 30 * time.Second

var retryBackoff = []time.Duration{time.Second, 2 * time.Second}

// retryDelay is the wait before the next attempt after attempt n
// (1-based) failed: exponential backoff, or the server's Retry-After
// when it asks for longer.
func retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	wait := retryBackoff[len(retryBackoff)-1]
	if idx := attempt - 1; idx >= 0 && idx < len(retryBackoff) {
		wait = retryBackoff[idx]
	}
	if retryAfter > wait {
		wait = retryAfter
	}
	return wait
}

// parseRetryAfter reads a Retry-After header value: either a delay in
// seconds or an HTTP-date. It returns the wait, capped at
// maxRetryAfter; 0 means "no usable value".
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs <= 0 {
			return 0
		}
		d := time.Duration(secs) * time.Second
		if d > maxRetryAfter {
			return maxRetryAfter
		}
		return d
	}
	if t, err := time.Parse(http.TimeFormat, value); err == nil {
		d := time.Until(t)
		if d <= 0 {
			return 0
		}
		if d > maxRetryAfter {
			return maxRetryAfter
		}
		return d
	}
	return 0
}

// sanitizeURL strips any userinfo (credentials) from a URL before it
// is put in an error message. Plain paths and credential-free URLs
// pass through unchanged.
func sanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	u.User = nil
	return u.String()
}

func (r *RemoteRepository) Close() error {
	r.client.CloseIdleConnections()
	return nil
}

// CompositeRepository searches multiple repos in order.
type CompositeRepository struct {
	id           string
	Repositories []Repository
}

func NewCompositeRepository(repos []Repository, id string) *CompositeRepository {
	return &CompositeRepository{
		id:           id,
		Repositories: repos,
	}
}

func (c *CompositeRepository) ID() string { return c.id }
func (c *CompositeRepository) Location() string {
	var locs []string
	for _, repo := range c.Repositories {
		locs = append(locs, repo.Location())
	}
	return strings.Join(locs, ", ")
}

// googleOnlyGroup reports whether a group publishes only to
// Google Maven (androidx, play-services, UMP, Firebase, ML Kit,
// Android tooling). The Maven path used to ask Central first
// for every such file and eat a 404 round trip before Google
// answered — on a slow phone connection that doubled the wait
// per file (2026-12-21). The Gradle path excludes the same
// groups from Central via repository content filtering
// (gradleRepositoriesBlock); keep the two lists in sync.
func googleOnlyGroup(group string) bool {
	switch {
	case group == "androidx" || strings.HasPrefix(group, "androidx."):
		return true
	case group == "com.android" || strings.HasPrefix(group, "com.android."):
		return true
	case strings.HasPrefix(group, "com.google.android.gms"),
		strings.HasPrefix(group, "com.google.android.ump"),
		strings.HasPrefix(group, "com.google.android.material"),
		strings.HasPrefix(group, "com.google.android.play"),
		strings.HasPrefix(group, "com.google.firebase"),
		strings.HasPrefix(group, "com.google.mlkit"):
		return true
	}
	return false
}

// skipRepoForGroup: Central and its mirror never carry
// googleOnlyGroup artifacts, so asking them is a guaranteed
// 404. Custom repositories are never skipped.
func skipRepoForGroup(repo Repository, group string) bool {
	if !googleOnlyGroup(group) {
		return false
	}
	loc := repo.Location()
	return strings.Contains(loc, "repo1.maven.org") ||
		strings.Contains(loc, "repo.maven.apache.org") ||
		strings.Contains(loc, "maven-central.storage-download.googleapis.com")
}

func (c *CompositeRepository) FetchPom(coord ArtifactCoordinate) (*FetchResult, error) {
	var errs []error
	stalls := 0
	for _, repo := range c.Repositories {
		if skipRepoForGroup(repo, coord.GroupID) {
			continue
		}
		res, err := repo.FetchPom(coord)
		if err == nil && res != nil {
			return res, nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.ID(), err))
			if IsDownloadStall(err) {
				stalls++
				if stalls >= maxRepoStalls {
					break
				}
			}
		}
	}
	// Preserve the cause instead of swallowing it: callers that only
	// probe for existence treat any error as a miss, but a caller that
	// reports the failure can now say why every repo failed.
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return nil, nil
}

func (c *CompositeRepository) FetchArtifact(coord ArtifactCoordinate, extension string) (*FetchResult, error) {
	var errs []error
	stalls := 0
	for _, repo := range c.Repositories {
		if skipRepoForGroup(repo, coord.GroupID) {
			continue
		}
		res, err := repo.FetchArtifact(coord, extension)
		if err == nil && res != nil {
			return res, nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.ID(), err))
			if IsDownloadStall(err) {
				stalls++
				if stalls >= maxRepoStalls {
					break
				}
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return nil, nil
}

func (c *CompositeRepository) ListVersions(groupId, artifactId string) ([]MavenVersion, error) {
	versionMap := make(map[string]MavenVersion)
	var errs []error
	for _, repo := range c.Repositories {
		versions, err := repo.ListVersions(groupId, artifactId)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.ID(), err))
			continue
		}
		for _, v := range versions {
			// Dedup on the original spelling, not the canonical
			// form: canonical("1") == canonical("1.0") == "1",
			// so keying on Canonical dropped one of two distinct
			// published versions from the list.
			versionMap[v.Original] = v
		}
	}

	// Sort unique versions
	var list []MavenVersion
	for _, v := range versionMap {
		list = append(list, v)
	}

	// Sort list ascending
	for i := 0; i < len(list); i++ {
		for j := i + 1; j < len(list); j++ {
			if list[j].LessThan(list[i]) {
				list[i], list[j] = list[j], list[i]
			}
		}
	}
	if len(list) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return list, nil
}

func (c *CompositeRepository) FetchRaw(path string) (*FetchResult, error) {
	var errs []error
	stalls := 0
	for _, repo := range c.Repositories {
		res, err := repo.FetchRaw(path)
		if err == nil && res != nil {
			return res, nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo.ID(), err))
			if IsDownloadStall(err) {
				stalls++
				if stalls >= maxRepoStalls {
					break
				}
			}
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return nil, nil
}

func (c *CompositeRepository) Close() error {
	for _, repo := range c.Repositories {
		repo.Close()
	}
	return nil
}

// MD5 crypto helper
func computeMD5(data []byte) string {
	h := md5.New()
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// SHA-1 crypto helper
func computeSHA1(data []byte) string {
	h := sha1.New()
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// SHA-256 crypto helper
func computeSHA256(data []byte) string {
	h := sha256.New()
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// SHA-512 crypto helper
func computeSHA512(data []byte) string {
	h := sha512.New()
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}
