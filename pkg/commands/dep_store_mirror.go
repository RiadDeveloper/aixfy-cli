package commands

import (
	"crypto/sha1"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/resolver"
)

// Dependency reuse between the two resolvers.
//
// The Maven engine keeps every downloaded artifact in the
// shared dependency store (dependencies/, Maven layout); Gradle
// keeps its own module cache (~/.aixfy-gradle/caches/modules-2).
// Before this, the two caches were blind to each other: sync a
// project with Maven, then with Gradle (or the other way round),
// and every artifact downloaded a second time. On a phone that
// is minutes and megabytes for files already on the device.
//
// Both directions are now covered:
//
//   - Gradle reads the store: gradleRepositoriesBlock lists
//     dependencies/ as a file repository right after the
//     bundled trees, so a Maven-downloaded artifact is reused
//     by Gradle as-is.
//   - The store reads Gradle: after a successful Gradle sync,
//     mirrorGradleArtifacts copies (hardlink first) each
//     resolved artifact — and its POM, when Gradle's cache
//     holds one — into the store's Maven layout, so a later
//     Maven sync finds it locally.
//
// The mirror is deliberately box-neutral: the box keeps
// pointing at the exact files Gradle named (its module cache,
// a bundled tree, or now the store itself), so build inputs,
// the build fingerprint (which hashes artifact contents by
// coordinate, never paths) and every phase cache see no change.
// That is why this needs no PipelineLogicVersion bump: no
// build output or cached phase result can change, only which
// cache a future sync reads from. Mirroring is best effort —
// any failure just means the next sync downloads again, exactly
// as before — and it never overwrites a store file that is
// already there at the same size.

// dependencyStoreDir is the shared Maven-layout dependency
// store (dependencies/ under the install root or the per-user
// data dir), resolved the same way the resolver resolves it.
func dependencyStoreDir() string {
	return resolver.DefaultLocalRepository().RepositoryPath
}

// storeVersionDir is <store>/<group path>/<artifact>/<version>.
func storeVersionDir(store, group, artifact, version string) string {
	return filepath.Join(store, filepath.FromSlash(strings.ReplaceAll(group, ".", "/")), artifact, version)
}

// mirrorGradleArtifacts mirrors every resolved artifact into
// the dependency store. It returns how many artifact files were
// newly mirrored (already-present ones do not count).
func mirrorGradleArtifacts(arts map[string]resolver.Artifact, store string) int {
	if store == "" || len(arts) == 0 {
		return 0
	}
	keys := make([]string, 0, len(arts))
	for k := range arts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	mirrored := 0
	for _, key := range keys {
		art := arts[key]
		if art.ArtifactFile == "" {
			continue
		}
		coord, err := resolver.ParseArtifactCoordinate(art.Coordinate)
		if err != nil {
			continue
		}
		ext := art.Packaging
		if ext == "" {
			ext = coord.PackagingToExtension()
		}
		dest := filepath.Join(store, filepath.FromSlash(coord.ArtifactFilePath(ext)))
		if mirrorOneFile(art.ArtifactFile, dest) {
			mirrored++
		}
		// The POM rides along when Gradle's cache holds one:
		// without it a later Maven sync still reuses the jar
		// but must fetch the POM to walk the transitive graph.
		// Gradle may have resolved from .module metadata
		// instead — then there is no POM to mirror and the
		// Maven path fetches just that one small file.
		if ext != "pom" {
			pomDest := filepath.Join(store, filepath.FromSlash(coord.PomPath()))
			if pomSrc := gradleCacheSiblingFile(art.ArtifactFile, coord.PomFilename()); pomSrc != "" {
				mirrorOneFile(pomSrc, pomDest)
			}
		}
		// A sources jar already on disk (fetched by the sync's
		// sources phase into the store, usually) needs no
		// mirror; one sitting in Gradle's cache does.
		if art.SourcesJar != "" {
			srcDest := filepath.Join(storeVersionDir(store, coord.GroupID, coord.ArtifactID, coord.Version),
				coord.ArtifactID+"-"+coord.Version+"-sources.jar")
			mirrorOneFile(art.SourcesJar, srcDest)
		}
	}
	return mirrored
}

// gradleCacheSiblingFile finds fileName next to a Gradle module
// cache artifact: files-2.1/<group>/<artifact>/<version> holds
// one <sha1>/ directory per file (jar, pom, sources), so the
// sibling lives in a neighbouring sha directory. Returns ""
// when the artifact is not in that layout or the file is not
// there.
func gradleCacheSiblingFile(artifactFile, fileName string) string {
	shaDir := filepath.Dir(artifactFile)
	versionDir := filepath.Dir(shaDir)
	// Only trust the shape when the grandparent really is a
	// files-2.1 version directory.
	if filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(versionDir)))) != "files-2.1" {
		return ""
	}
	entries, err := os.ReadDir(versionDir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(versionDir, e.Name(), fileName)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return p
		}
	}
	return ""
}

// mirrorOneFile puts src at dest (hardlink, copy fallback) and
// writes the .sha1 sidecar the Maven path verifies cache hits
// against. It reports whether a new file landed. A dest that
// already exists at the same size is left untouched — the
// store copy is the one both resolvers already agree on — and
// a dest that is src itself (Gradle read it from the store
// repository) is a no-op.
func mirrorOneFile(src, dest string) bool {
	srcInfo, err := os.Stat(src)
	if err != nil || srcInfo.IsDir() || srcInfo.Size() == 0 {
		return false
	}
	if filepath.Clean(src) == filepath.Clean(dest) {
		return false
	}
	if destInfo, err := os.Stat(dest); err == nil && !destInfo.IsDir() && destInfo.Size() == srcInfo.Size() {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return false
	}
	if err := linkOrCopyFile(src, dest); err != nil {
		return false
	}
	// The checksum sidecar lets the Maven path verify this
	// mirrored copy on a later cache hit instead of trusting
	// it blindly. Best effort, like the mirror itself.
	if sum, err := fileSHA1(dest); err == nil {
		_ = os.WriteFile(dest+".sha1", []byte(sum+"\n"), 0644)
	}
	return true
}

// linkOrCopyFile places src's contents at dest atomically:
// hardlink when both live on one filesystem (the common case,
// and free), a streamed copy through a temp file otherwise
// (app-private store vs shared storage, FAT, ...). An existing
// dest is replaced only via the temp+rename path, so a crash
// never leaves a half-written artifact in the store.
func linkOrCopyFile(src, dest string) error {
	tmp := dest + ".aixfy-mirror-part"
	_ = os.Remove(tmp)
	if err := os.Link(src, tmp); err == nil {
		if err := os.Rename(tmp, dest); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// gradleUserHomes is every Gradle user home this install may
// have created: the desktop daemon home and the embedded
// (Android) home. Both hold a caches/modules-2 module cache.
func gradleUserHomes() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	return []string{gradleUserHomeDir(home, false), gradleUserHomeDir(home, true)}
}

// gradleModuleCacheDir is <gradle home>/caches/modules-2/files-2.1,
// where Gradle keeps downloaded module files as
// <group>/<artifact>/<version>/<sha1>/<file>.
func gradleModuleCacheDir(gradleHome string) string {
	return filepath.Join(gradleHome, "caches", "modules-2", "files-2.1")
}

// findCachedArtifactFile looks for one artifact file in the
// caches already on this machine — the dependency store first
// (its canonical Maven-layout path), then Gradle's module
// caches — before anything is downloaded. size, when positive,
// must match exactly: a same-named file of a different size is
// not the recorded artifact. Returns "" on a miss.
func findCachedArtifactFile(coord resolver.ArtifactCoordinate, ext string, size int64) string {
	if ext == "" {
		ext = coord.PackagingToExtension()
	}
	fileName := coord.ArtifactFilename(ext)
	accept := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && !fi.IsDir() && fi.Size() > 0 && (size <= 0 || fi.Size() == size)
	}
	if store := dependencyStoreDir(); store != "" {
		p := filepath.Join(store, filepath.FromSlash(coord.ArtifactFilePath(ext)))
		if accept(p) {
			return p
		}
	}
	for _, home := range gradleUserHomes() {
		versionDir := filepath.Join(gradleModuleCacheDir(home), coord.GroupID, coord.ArtifactID, coord.Version)
		entries, err := os.ReadDir(versionDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p := filepath.Join(versionDir, e.Name(), fileName)
			if accept(p) {
				return p
			}
		}
	}
	return ""
}

func fileSHA1(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
