package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/services"
)

// Tool-file updates for `aixfy upgrade`.
//
// The release carries, next to the small per-OS binary zips, ONE
// platform-independent tools archive (AIXFY-tools-<version>.zip) with
// the whole lib/ tree minus user data, plus a small manifest
// (AIXFY-tools-<version>.manifest.json) mapping each tool file to its
// SHA-256. The tools archive is ~300 MB compressed (the jars are
// already compressed, so zip barely shrinks them) — downloading it on
// every upgrade would be wasteful, so the upgrade downloads the
// manifest first (a few KB) and fetches the archive only when a file
// actually changed. Most patch releases change no tool files at all,
// and then the upgrade is just the binary.
//
// Only the managed tool dirs are ever written or deleted:
// tools/, kotlin-compiler/, proguard/, android/, appinventor/.
// User data is never touched: the dependency store (dependencies/),
// cache/ (CacheBox indexes), the user's icon.png, and any other user
// file under the install dir are preserved by construction — the code
// below only copies files listed in the manifest and only deletes
// files under a managed dir that the manifest no longer lists.

// managedToolDirs are the lib/ subdirectories an upgrade owns. Anything
// else under the install root (dependencies/, cache/, icon.png, user
// files) is preserved.
var managedToolDirs = []string{"tools", "kotlin-compiler", "proguard", "android", "appinventor"}

// installedToolsManifestFile is the manifest of the tool files
// currently installed, written next to the managed dirs after every
// successful tool update so the next upgrade can tell what changed
// without hashing the whole tree twice.
const installedToolsManifestFile = ".aixfy-tools-manifest.json"

// toolsManifest is the release's list of tool files and their hashes.
// Paths are slash-separated and relative to the lib root (the dir
// containing tools/, kotlin-compiler/, ...).
type toolsManifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// toolsArchiveName is the release asset holding the full tool tree for
// a version, e.g. AIXFY-tools-v1.1.0.zip. One file per release, shared
// by all OS/arch pairs — the jars are platform-independent.
func toolsArchiveName(version string) string {
	return "AIXFY-tools-" + version + ".zip"
}

// toolsManifestName is the release asset holding the manifest for a
// version, e.g. AIXFY-tools-v1.1.0.manifest.json.
func toolsManifestName(version string) string {
	return "AIXFY-tools-" + version + ".manifest.json"
}

// installLibRoot returns the directory that holds the managed tool
// dirs: exeDir/lib (or cwd/lib) in a portable install, the data dir
// itself in a legacy non-portable install, where the tool dirs sit at
// the data dir's top level. It is the same resolution the rest of the
// tool uses (ResolveLibPath, then the AIXFY_HOME fallback), so an
// upgrade updates the files the running binary actually uses.
func installLibRoot(fs *services.FileService) string {
	if libRoot, ok := fs.ResolveLibPath(); ok {
		return libRoot
	}
	return fs.AIXFYHomeDir
}

// confinedToolPath resolves a manifest file key against libRoot and
// rejects anything that would escape the install root or land outside
// a managed tool dir: absolute keys, ".." segments, and keys whose
// first segment is not one of managedToolDirs. The manifest arrives
// over HTTPS from the project's own release, so exploitation needs a
// compromised release — but the check is one function, and every
// manifest-keyed read, write, backup and delete goes through it.
func confinedToolPath(libRoot, name string) (string, error) {
	if name == "" {
		return "", fmt.Errorf("tool file name is empty")
	}
	slashName := filepath.ToSlash(name)
	if filepath.IsAbs(name) || strings.HasPrefix(slashName, "/") {
		return "", fmt.Errorf("tool file %q is not a relative path", name)
	}
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("tool file %q escapes the install root", name)
	}
	first := strings.SplitN(clean, string(filepath.Separator), 2)[0]
	managed := false
	for _, dir := range managedToolDirs {
		if dir == first {
			managed = true
			break
		}
	}
	if !managed {
		return "", fmt.Errorf("tool file %q is outside the managed tool dirs", name)
	}
	joined := filepath.Join(libRoot, clean)
	rel, err := filepath.Rel(libRoot, joined)
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("tool file %q escapes the install root", name)
	}
	return joined, nil
}

// hashFile returns the lowercase hex SHA-256 of a file.
func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// toolChangeSet is what an upgrade does to the tool tree.
type toolChangeSet struct {
	Changed   []string // manifest files missing locally or with a different hash
	Unchanged int      // manifest files already identical locally
	Stale     []string // files under a managed dir that the manifest no longer lists
}

// selectToolChanges compares the installed tree with the release
// manifest. It never writes anything.
func selectToolChanges(libRoot string, manifest *toolsManifest) (*toolChangeSet, error) {
	cs := &toolChangeSet{}
	names := make([]string, 0, len(manifest.Files))
	for name := range manifest.Files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		want := strings.ToLower(manifest.Files[name])
		p, err := confinedToolPath(libRoot, name)
		if err != nil {
			return nil, err
		}
		got, err := hashFile(p)
		if err != nil || got != want {
			cs.Changed = append(cs.Changed, name)
		} else {
			cs.Unchanged++
		}
	}
	// Stale files: anything under a managed dir that the manifest does
	// not list. User data lives outside the managed dirs, so the walk
	// can never reach it. A walk error fails loudly: silently
	// skipping an unreadable subtree would leave stale files
	// behind with no sign anything went wrong. Only a managed dir
	// that does not exist at all is normal (a fresh install without
	// that tool dir) and is skipped.
	for _, dir := range managedToolDirs {
		root := filepath.Join(libRoot, dir)
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(libRoot, path)
			if err != nil {
				return err
			}
			if _, listed := manifest.Files[filepath.ToSlash(rel)]; !listed {
				cs.Stale = append(cs.Stale, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	sort.Strings(cs.Stale)
	return cs, nil
}

// applyToolUpdate copies the changed files from extractDir (the
// extracted tools archive) into libRoot and removes stale files,
// verifying every new file's hash against the manifest first. Before
// touching a target it backs the old file up under backupDir, so a
// failure midway can be rolled back with restoreToolBackup. It writes
// the new installed manifest last, so a failed update never claims
// files it did not install. It returns the list of files it changed.
func applyToolUpdate(libRoot, extractDir, backupDir string, manifest *toolsManifest, changes *toolChangeSet) ([]string, error) {
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return nil, err
	}
	applied := []string{}
	// Verify every new file against the manifest before changing
	// anything on disk: a corrupt archive must fail before the
	// install is half-updated, not after.
	for _, name := range changes.Changed {
		src, err := confinedToolPath(extractDir, name)
		if err != nil {
			return applied, err
		}
		got, err := hashFile(src)
		if err != nil {
			return applied, fmt.Errorf("updated tool file %s missing from the download: %v", name, err)
		}
		if got != strings.ToLower(manifest.Files[name]) {
			return applied, fmt.Errorf("updated tool file %s failed checksum: expected %s, got %s", name, manifest.Files[name], got)
		}
	}
	backup := func(rel string) error {
		src, err := confinedToolPath(libRoot, rel)
		if err != nil {
			return err
		}
		dst := filepath.Join(backupDir, filepath.FromSlash(rel))
		if _, err := os.Stat(src); err != nil {
			// Only "not exist" means nothing to back up. Any
			// other Stat failure (permissions, a symlink loop)
			// must fail loudly: silently skipping the backup
			// would let the install replace a file no rollback
			// could ever restore.
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		return copyFile(src, dst)
	}
	for _, name := range changes.Changed {
		if err := backup(name); err != nil {
			return applied, fmt.Errorf("backing up %s: %w", name, err)
		}
		src, err := confinedToolPath(extractDir, name)
		if err != nil {
			return applied, err
		}
		dst, err := confinedToolPath(libRoot, name)
		if err != nil {
			return applied, err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return applied, err
		}
		if err := copyFile(src, dst); err != nil {
			return applied, fmt.Errorf("installing %s: %w", name, err)
		}
		applied = append(applied, name)
	}
	for _, name := range changes.Stale {
		if err := backup(name); err != nil {
			return applied, fmt.Errorf("backing up %s: %w", name, err)
		}
		p, err := confinedToolPath(libRoot, name)
		if err != nil {
			return applied, err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return applied, fmt.Errorf("removing stale %s: %w", name, err)
		}
		applied = append(applied, name+" (removed)")
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return applied, err
	}
	if err := os.WriteFile(filepath.Join(libRoot, installedToolsManifestFile), data, 0644); err != nil {
		return applied, fmt.Errorf("writing installed tools manifest: %w", err)
	}
	return applied, nil
}

// restoreToolBackup puts every file backed up by applyToolUpdate back
// where it was, and removes files applyToolUpdate installed where
// nothing existed before. `applied` is exactly what applyToolUpdate
// returned before it failed — files it already copied or removed.
// It must be the applied list, NOT the full change set: a file the
// update never got to (e.g. one that failed the pre-install checksum)
// still holds its good old bytes, and "rolling it back" would delete
// it. Best effort throughout: it is the rollback path, so a single
// unrestorable file must not stop the rest.
func restoreToolBackup(libRoot, backupDir string, applied []string) {
	_ = filepath.WalkDir(backupDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(backupDir, path)
		if err != nil {
			return nil
		}
		// Only ever restore a confined tool path: the backup dir
		// is written by applyToolUpdate, but a stray or hostile
		// entry in it must not turn the rollback into a write
		// outside the managed dirs (e.g. over the user's icon).
		dst, err := confinedToolPath(libRoot, rel)
		if err != nil {
			return nil
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0755)
		_ = copyFile(path, dst)
		return nil
	})
	// Files that were newly installed (no backup exists for them)
	// must come back out, or the rollback leaves a half-new tree.
	backedUp := map[string]bool{}
	_ = filepath.WalkDir(backupDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(backupDir, path)
		if err == nil {
			backedUp[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	for _, entry := range applied {
		// applied entries for removals carry a " (removed)" suffix.
		name := strings.TrimSuffix(entry, " (removed)")
		if !backedUp[name] {
			// Only ever remove a confined tool path: applied names
			// come from the manifest, so a hostile key must not
			// turn the rollback into a delete outside lib/.
			p, err := confinedToolPath(libRoot, name)
			if err != nil {
				continue
			}
			_ = os.Remove(p)
		}
	}
}
