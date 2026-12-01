package commands

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Tool-file updates for `aixfy upgrade`.
//
// The release carries, next to the small per-OS binary zips, ONE
// platform-independent tools archive (AIXFY-tools-<version>.zip) with
// the whole tool tree minus user data, plus a small manifest
// (AIXFY-tools-<version>.manifest.json) mapping each tool file to its
// SHA-256. The tools archive is ~300 MB compressed (the jars are
// already compressed, so zip barely shrinks them) — downloading it on
// every upgrade would be wasteful, so the upgrade downloads the
// manifest first (a few KB) and fetches the archive only when a file
// actually changed. Most patch releases change no tool files at all,
// and then the upgrade is just the binary.
//
// Only the managed tool dirs are ever written or deleted:
// platform/, runtime/, compilers/, optimizers/, tools/.
// User data is never touched: the dependency store (dependencies/),
// cache/ (CacheBox indexes), the user's icon.png, and any other user
// file under the install dir are preserved by construction — the code
// below only copies files listed in the manifest and only deletes
// files under a managed dir that the manifest no longer lists.

// managedToolDirs are the install-root subdirectories an upgrade
// owns. Anything else under the install root (dependencies/,
// cache/, icon.png, user files) is preserved.
var managedToolDirs = []string{"platform", "runtime", "compilers", "optimizers", "tools"}

// installedToolsManifestFile is the manifest of the tool files
// currently installed, written next to the managed dirs after every
// successful tool update so the next upgrade can tell what changed
// without hashing the whole tree twice.
const installedToolsManifestFile = ".aixfy-tools-manifest.json"

// installedToolsManifestSigFile is the detached Ed25519 signature
// over the exact installed-manifest bytes (base64, one line),
// stored next to the installed manifest. The release ships it as
// <manifest>.sig; the upgrade verifies it before trusting the
// manifest and stores it here so runtime verification can check
// the manifest it actually installed.
const installedToolsManifestSigFile = ".aixfy-tools-manifest.json.sig"

// toolsManifest is the release's list of tool files and their hashes.
// Paths are slash-separated and relative to the install root (the dir
// containing platform/, runtime/, ...). KeyID names the Ed25519 key
// the manifest was signed with (see pkg/jarsecurity); older
// manifests carry no key id and verify against the single embedded
// key.
type toolsManifest struct {
	Version string            `json:"version"`
	KeyID   string            `json:"key_id,omitempty"`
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
// dirs: the install root itself (exe dir or cwd in a portable
// install, the data dir in a legacy install — the tool dirs sit at
// the top level in both cases now). It is the same resolution the
// rest of the tool uses (ResolveLibPath), so an upgrade updates the
// files the running binary actually uses. For an unmigrated
// old-layout install it returns the lib/ subdirectory instead;
// migrateOldLayout moves the tree first, so by the time the manifest
// is compared the root is the new one.
func installLibRoot(fs *services.FileService) string {
	if libRoot, ok := fs.ResolveLibPath(); ok {
		return libRoot
	}
	return fs.AIXFYHomeDir
}

// oldLayoutMoves maps each old-layout tool dir to its new home at
// the install root (layout redesign 2026-11-23). The move sources
// are looked up in two places: under lib/ (portable old install)
// and directly at the root (legacy non-portable old install, whose
// tool dirs already sat at the data-dir top level).
var oldLayoutMoves = [][2]string{
	{"android", "platform"},
	{"appinventor", "runtime"},
	{"kotlin-compiler", "compilers/kotlin-compiler"},
	{"xtend-compiler", "compilers/xtend-compiler"},
	{"proguard", "optimizers/proguard"},
	{"tools", "tools"},
}

// oldLayoutUserData lists the user-data dirs that also move out of
// lib/ during a migration (same rename, same filesystem, so it is
// cheap). A failed move is tolerated — the resolver finds them in
// place through the old-layout fallback — but a successful one
// leaves no lib/ behind at all.
var oldLayoutUserData = [][2]string{
	{"dependencies", "dependencies"},
	{"cache", "cache"},
}

// migrateOldLayout moves an old-layout tool tree to the new layout,
// in place, under homeDir (the install root). Each old dir moves
// only when its new home does not exist yet — a new home that
// already exists is never clobbered, and the old dir is left in
// place for the resolver's old-layout fallback, so an interrupted
// migration is safe to re-run and never loses files. d8.jar/r8.jar
// move from tools/ to optimizers/r8/ instead of following tools/.
// The lib/ dir is removed when it ends up empty. A fresh or
// already-migrated install is a no-op (returns false, nil).
func migrateOldLayout(homeDir string) (bool, error) {
	moved := false
	move := func(src, dst string) error {
		if _, err := os.Stat(dst); err == nil {
			return nil // new home already exists — never clobber
		}
		if _, err := os.Stat(src); err != nil {
			return nil // nothing to move
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			return err
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
		moved = true
		return nil
	}
	// d8.jar/r8.jar first: they live in tools/ in the old layout
	// but in optimizers/r8/ in the new one.
	for _, jar := range []string{"d8.jar", "r8.jar"} {
		for _, base := range []string{filepath.Join(homeDir, "lib", "tools"), filepath.Join(homeDir, "tools")} {
			src := filepath.Join(base, jar)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			if err := move(src, filepath.Join(homeDir, "optimizers", "r8", jar)); err != nil {
				return moved, fmt.Errorf("migrating %s: %w", src, err)
			}
			break
		}
	}
	for _, mv := range oldLayoutMoves {
		old, newHome := mv[0], mv[1]
		for _, src := range []string{filepath.Join(homeDir, "lib", old), filepath.Join(homeDir, old)} {
			if _, err := os.Stat(src); err != nil {
				continue // nothing here — try the next source
			}
			if err := move(src, filepath.Join(homeDir, newHome)); err != nil {
				return moved, fmt.Errorf("migrating %s: %w", src, err)
			}
			// Moved (or the new home already existed) — done
			// with this dir.
			break
		}
	}
	for _, mv := range oldLayoutUserData {
		old, newHome := mv[0], mv[1]
		src := filepath.Join(homeDir, "lib", old)
		if err := move(src, filepath.Join(homeDir, newHome)); err != nil {
			// User data must never block an upgrade: warn by
			// leaving it in place (the resolver still finds it).
			continue
		}
	}
	// Drop the lib/ wrapper when nothing is left in it.
	if entries, err := os.ReadDir(filepath.Join(homeDir, "lib")); err == nil && len(entries) == 0 {
		_ = os.Remove(filepath.Join(homeDir, "lib"))
	}
	// The CacheBox indexes moved out of lib/ with the cache dir,
	// but the artifact paths stored inside them still point at
	// <homeDir>/lib/... — rewrite those to their new homes so an
	// upgraded install leaves clean indexes behind. Best effort:
	// the runtime healing in adjustArtifactPaths covers any entry
	// this misses, so a failure here never blocks the upgrade.
	rewriteStaleCacheBoxPaths(homeDir)
	return moved, nil
}

// rewriteStaleCacheBoxPaths rewrites stored artifact paths in the
// two CacheBox index files under <homeDir>/cache/ after an
// old-layout migration: an entry whose ArtifactFile/SourcesJar
// still starts with <homeDir>/lib/ is re-pointed at the translated
// new-layout location — but only when the translated file actually
// exists there. A file is written back only when at least one entry
// changed, with the same MarshalIndent shape the CacheBox itself
// writes, via temp file + rename. Files that do not parse as
// artifact maps are left untouched.
func rewriteStaleCacheBoxPaths(homeDir string) {
	cacheDir := filepath.Join(homeDir, "cache")
	oldPrefix := filepath.Join(homeDir, "lib") + string(filepath.Separator)
	for _, name := range []string{utils.BuildLibsBoxName, utils.ProvidedDepsBoxName} {
		rewriteCacheBoxPaths(filepath.Join(cacheDir, name+".json"), homeDir, oldPrefix)
	}
}

func rewriteCacheBoxPaths(path, homeDir, oldPrefix string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var data map[string]resolver.Artifact
	if err := json.Unmarshal(raw, &data); err != nil {
		return
	}
	changed := false
	rewrite := func(p string) string {
		// Stored paths use forward slashes even on Windows (the
		// box is written slash-form) while oldPrefix is built
		// with the OS separator — compare in slash form, or no
		// entry ever matches on Windows and nothing is rewritten.
		slashedOld := filepath.ToSlash(oldPrefix)
		slashed := filepath.ToSlash(p)
		if !strings.HasPrefix(slashed, slashedOld) {
			return p
		}
		rel := strings.TrimPrefix(slashed, slashedOld)
		translated := filepath.Join(homeDir, services.TranslateToolPath(rel))
		if filepath.Clean(translated) == filepath.Clean(p) {
			return p
		}
		if _, err := os.Stat(translated); err != nil {
			return p
		}
		changed = true
		return translated
	}
	for key, art := range data {
		art.ArtifactFile = rewrite(art.ArtifactFile)
		art.SourcesJar = rewrite(art.SourcesJar)
		data[key] = art
	}
	if !changed {
		return
	}
	out, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return
	}
	// Unpredictable temp name (os.CreateTemp, O_EXCL): the old
	// PID-only name was guessable, and os.WriteFile follows a
	// pre-planted symlink at that name.
	tmpFile, err := os.CreateTemp(filepath.Dir(path), ".aixfy-save-*")
	if err != nil {
		return
	}
	tmp := tmpFile.Name()
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed CacheBox JSON ends up 0600 (it was 0644), so other
	// local tools and users can no longer read the index.
	// Preserve the original file's mode.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := tmpFile.Chmod(mode); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmp)
		return
	}
	if _, err := tmpFile.Write(out); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmp)
		return
	}
	// FIMP-22: flush the content to disk before the rename (same
	// tmp.Sync-before-Close as WriteLastBuild, D-P2-38): without
	// it a crash can leave a zero-length CacheBox index behind
	// after the rename, even though the write "succeeded".
	if err := tmpFile.Sync(); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return
	}
	syncDirBestEffort(filepath.Dir(path))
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

// installedManifestDiffers reports whether the installed tools
// manifest (+sig) is missing or differs from the downloaded one.
// FP1-3: a fresh install has every tool file the manifest lists
// but no installed manifest at all, so the zero-change upgrade
// path must still install it — otherwise layer-1 jar enforcement
// (VerifyJar) never activates. The .sig differs too when the
// release ships one and the installed one is missing or different,
// or when the release ships none and a stale installed .sig is
// still there (apply removes it rather than leaving a .sig that
// fails against the new manifest).
func installedManifestDiffers(libRoot string, manifestRaw, sig []byte, sigPresent bool) bool {
	installed, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestFile))
	if err != nil || !bytes.Equal(installed, manifestRaw) {
		return true
	}
	installedSig, err := os.ReadFile(filepath.Join(libRoot, installedToolsManifestSigFile))
	if sigPresent {
		return err != nil || !bytes.Equal(installedSig, sig)
	}
	return err == nil
}

// applyToolUpdate copies the changed files from extractDir (the
// extracted tools archive) into libRoot and removes stale files,
// verifying every new file's hash against the manifest first. Before
// touching a target it backs the old file up under backupDir, so a
// failure midway can be rolled back with restoreToolBackup. It writes
// the new installed manifest last, so a failed update never claims
// files it did not install. It returns the list of files it changed.
func applyToolUpdate(libRoot, extractDir, backupDir string, manifest *toolsManifest, changes *toolChangeSet) ([]string, error) {
	return applyToolUpdateWithSig(libRoot, extractDir, backupDir, manifest, nil, changes, nil, false)
}

// applyToolUpdateWithSig is applyToolUpdate plus the manifest
// signature: sig is the detached signature bytes exactly as
// downloaded (base64 text) and sigPresent says the release shipped
// one. The .sig is written next to the installed manifest, after
// it, so a failed update never claims a signature for files it
// did not install. With no signature from the release, a stale
// installed .sig is removed — it belongs to the old manifest and
// would fail verification against the new one.
//
// manifestRaw is the manifest bytes exactly as downloaded. They
// are installed verbatim, never re-serialized: the .sig covers
// those exact bytes, and re-marshaling drops the trailing newline
// (release.sh writes one, MarshalIndent does not), which would make
// the installed manifest fail its own signature on the next run.
// A nil manifestRaw (the unsigned path) falls back to MarshalIndent.
func applyToolUpdateWithSig(libRoot, extractDir, backupDir string, manifest *toolsManifest, manifestRaw []byte, changes *toolChangeSet, sig []byte, sigPresent bool) ([]string, error) {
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
	// Back up the installed manifest (+ sig) before overwriting
	// it: a later failure (binary extraction/swap) rolls the
	// tool files back, and the manifest must roll back with
	// them — otherwise the install claims the new tool versions
	// while the old files are back, and the next run thinks the
	// tools are up to date. The manifest lives at the install
	// root, not under a managed tool dir, so it is backed up
	// with a direct copy instead of backup().
	backupRootFile := func(name string) error {
		src := filepath.Join(libRoot, name)
		if _, err := os.Stat(src); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		return copyFile(src, filepath.Join(backupDir, name))
	}
	if err := backupRootFile(installedToolsManifestFile); err != nil {
		return applied, fmt.Errorf("backing up %s: %w", installedToolsManifestFile, err)
	}
	if err := backupRootFile(installedToolsManifestSigFile); err != nil {
		return applied, fmt.Errorf("backing up %s: %w", installedToolsManifestSigFile, err)
	}
	// FP2-21: both names join `applied` BEFORE the writes, not
	// after — a write failure must still return them, or the
	// rollback restores the old tool files but leaves the new
	// manifest in place (and the backup dir, holding the only
	// copy of the old manifest, is then deleted). restoreToolBackup
	// restores a name with a backup and removes one without, so
	// this is right in both directions: an old manifest comes
	// back, a fresh install's new manifest comes out. They also
	// show up in the "Updated tool files" list, which is honest:
	// they did change.
	applied = append(applied, installedToolsManifestFile, installedToolsManifestSigFile)
	// Write the manifest bytes exactly as downloaded, not a
	// re-serialization: the .sig covers the downloaded bytes, so
	// re-marshaling (which drops the trailing newline) would make
	// the installed manifest fail its own signature on the next
	// run. Only the unsigned fallback path re-serializes, where
	// no signature has to match.
	var data []byte
	if manifestRaw != nil {
		data = manifestRaw
	} else {
		var err error
		data, err = json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return applied, err
		}
	}
	// FP2-21: temp-file+rename, not a plain WriteFile — a kill
	// mid-write must never leave a torn manifest behind.
	if err := replaceFileAtomic(filepath.Join(libRoot, installedToolsManifestFile), data); err != nil {
		return applied, fmt.Errorf("writing installed tools manifest: %w", err)
	}
	if sigPresent {
		if err := replaceFileAtomic(filepath.Join(libRoot, installedToolsManifestSigFile), sig); err != nil {
			return applied, fmt.Errorf("writing installed tools manifest signature: %w", err)
		}
	} else {
		// No signature shipped: drop a stale one from the old
		// manifest rather than leaving a .sig that fails against
		// the new manifest. A missing file is not an error.
		_ = os.Remove(filepath.Join(libRoot, installedToolsManifestSigFile))
	}
	return applied, nil
}

// rollbackToolPath resolves where a backed-up file goes back to:
// a managed tool dir through confinedToolPath, or the install
// root for the two manifest files (they live at the root, not
// under a managed dir, so confinedToolPath rejects them — but
// the names are constants, so joining them under libRoot cannot
// escape it).
func rollbackToolPath(libRoot, rel string) (string, error) {
	if rel == installedToolsManifestFile || rel == installedToolsManifestSigFile {
		return filepath.Join(libRoot, rel), nil
	}
	return confinedToolPath(libRoot, rel)
}

// restoreToolBackup puts every file backed up by applyToolUpdate back
// where it was, and removes files applyToolUpdate installed where
// nothing existed before. `applied` is exactly what applyToolUpdate
// returned before it failed — files it already copied or removed.
// It must be the applied list, NOT the full change set: a file the
// update never got to (e.g. one that failed the pre-install checksum)
// still holds its good old bytes, and "rolling it back" would delete
// it. The same applies to leftovers in the backup dir from an
// earlier crashed run: only files this run applied are ever
// restored, so a stale backup never overwrites a good file. Best
// effort throughout: it is the rollback path, so a single
// unrestorable file must not stop the rest.
func restoreToolBackup(libRoot, backupDir string, applied []string) {
	// The applied set is the ONLY authority on what this run
	// touched: the backup dir can hold leftovers from an earlier
	// crashed run, and restoring those would overwrite good
	// files this run never changed (or keep a half-new file the
	// rollback should remove). Names carry a " (removed)" suffix
	// for removals; the suffix is stripped here, since the
	// backup file itself has the plain name.
	appliedSet := make(map[string]bool, len(applied))
	for _, entry := range applied {
		appliedSet[strings.TrimSuffix(entry, " (removed)")] = true
	}
	_ = filepath.WalkDir(backupDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(backupDir, path)
		if err != nil {
			return nil
		}
		if !appliedSet[filepath.ToSlash(rel)] {
			return nil
		}
		// Only ever restore a confined tool path: the backup dir
		// is written by applyToolUpdate, but a stray or hostile
		// entry in it must not turn the rollback into a write
		// outside the managed dirs (e.g. over the user's icon).
		// The manifest files resolve through rollbackToolPath
		// instead (they live at the install root).
		dst, err := rollbackToolPath(libRoot, rel)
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
		if err == nil && appliedSet[filepath.ToSlash(rel)] {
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
			// turn the rollback into a delete outside the install root.
			p, err := rollbackToolPath(libRoot, name)
			if err != nil {
				continue
			}
			_ = os.Remove(p)
		}
	}
}
