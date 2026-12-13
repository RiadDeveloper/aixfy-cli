package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type JetifyCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewJetifyCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *JetifyCommand {
	return &JetifyCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

// jetifiedEntry records one file jetify rewrote, for the manifest in
// .AIXFY/build/jetified.json (hashed into the build fingerprint, so a
// jetified dependency invalidates the incremental-build cache).
type jetifiedEntry struct {
	Path       string      `json:"path"`
	BeforeSHA  string      `json:"beforeSha256"`
	AfterSHA   string      `json:"afterSha256"`
	BackedUp   bool        `json:"backedUp"`
	BackupPath string      `json:"backupPath,omitempty"`
	Mode       os.FileMode `json:"mode,omitempty"`
}

type jetifiedManifest struct {
	JetifiedAt string          `json:"jetifiedAt"`
	Files      []jetifiedEntry `json:"files"`
}

// dedupeJetifyPaths removes duplicate file paths, normalizing each
// first: the three collection steps hand the same file to Run in
// different spellings (filepath.Walk gives clean absolute paths, the
// cache box can hold uncleaned ones with ".." segments or a symlinked
// parent directory), and an exact-string dedup misses those
// (B-P2-22) — the file would be jetified twice, with the backup and
// manifest bookkeeping seeing two entries for one file. EvalSymlinks
// resolves symlinked parents; when it fails (the file vanished
// mid-run) Clean is the fallback. First-seen order is preserved,
// and the normalized spelling is what downstream steps see.
func dedupeJetifyPaths(paths []string) []string {
	seen := make(map[string]bool)
	var out []string
	for _, p := range paths {
		norm := filepath.Clean(p)
		if resolved, err := filepath.EvalSymlinks(norm); err == nil {
			norm = resolved
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	return out
}

func fileSHA256(path string) (string, error) {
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

// gatherJetifyFiles collects every file jetify would rewrite —
// deps/, the extracted AARs, and the resolved dependencies from
// the cache — and dedupes them. It only reads, so Run calls it
// before taking any lock (B7-L4): an empty result is a no-op that
// returns without refusing on a running build.
func (j *JetifyCommand) gatherJetifyFiles(cfg *config.Config) ([]string, error) {
	// 1. Gather files inside deps/ directory
	var filesToJetify []string
	depsDir := filepath.Join(j.fs.Cwd, "deps")
	if _, err := os.Stat(depsDir); err == nil {
		if err := filepath.Walk(depsDir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !info.IsDir() && (services.HasExtFold(path, ".jar") || services.HasExtFold(path, ".aar")) {
				filesToJetify = append(filesToJetify, path)
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("Failed to scan deps/ for files to jetify: %v", err)
		}
	}

	// 2. Gather files inside the extracted-AARs dir (.AIXFY/build/extracted-aars).
	// The old code looked in ".aixfy/aars/compile" and ".aixfy/aars/runtime",
	// which never exist: the build dir is ".AIXFY" (uppercase, see
	// FileService.BuildAarsDir) and AARs are extracted there, not under aars/.
	aarsDir := j.fs.BuildAarsDir()
	if _, err := os.Stat(aarsDir); err == nil {
		if err := filepath.Walk(aarsDir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !info.IsDir() && (services.HasExtFold(path, ".jar") || services.HasExtFold(path, ".aar")) {
				filesToJetify = append(filesToJetify, path)
			}
			return nil
		}); err != nil {
			return nil, fmt.Errorf("Failed to scan extracted AARs for files to jetify: %v", err)
		}
	}

	// 3. Gather resolved dependencies from cache. A nil lib
	// (tests construct JetifyCommand without one) skips this
	// step the same way a failed listing does — the run covers
	// fewer files, and says so, instead of dereferencing nil.
	if j.lib == nil {
		j.lgr.Warn("Could not list resolved dependencies: no library service — only deps/ and extracted AARs will be jetified.")
	} else if extDeps, err := j.lib.ExtensionDependencies(cfg, false, true, true); err != nil {
		// Only the cache listing failed: deps/ and the extracted
		// AARs above are still jetified, but say so — the run
		// covers fewer files than the user asked for.
		j.lgr.Warn(fmt.Sprintf("Could not list resolved dependencies: %v — only deps/ and extracted AARs will be jetified.", err))
	} else {
		for _, art := range extDeps {
			if art.ArtifactFile != "" {
				if _, err := os.Stat(art.ArtifactFile); err == nil {
					filesToJetify = append(filesToJetify, art.ArtifactFile)
				}
			}
		}
	}

	// Remove duplicates (normalizing first — see dedupeJetifyPaths).
	return dedupeJetifyPaths(filesToJetify), nil
}

func (j *JetifyCommand) Run(useGradle, useMaven bool) int {
	// --gradle and --maven together (P2-04): Gradle used to win
	// silently wherever the choice was an if/else. Reject the
	// combination loudly instead.
	if useGradle && useMaven {
		j.lgr.Err("--gradle and --maven cannot be combined: pick one resolver")
		return 1
	}
	if _, err := os.Stat(j.fs.ConfigFile()); os.IsNotExist(err) {
		j.lgr.Err(fmt.Sprintf("aixfy.yml is absent at: %s", j.fs.ConfigFile()))
		return 1
	}
	cfg, err := config.LoadConfig(j.fs.ConfigFile())
	if err != nil {
		// The file exists but does not parse: say so, instead of
		// claiming it is absent (the old message sent the user
		// looking for a missing file that was there all along).
		j.lgr.Err(fmt.Sprintf("Invalid aixfy.yml: %v", err))
		return 1
	}

	if useGradle {
		cfg.Resolver = "gradle"
	} else if useMaven {
		cfg.Resolver = "maven"
	}

	// B7-L4: gather the file list BEFORE taking any lock — the
	// gather only reads (deps/ walk, extracted-AARs walk, cache
	// listing), and a run with nothing to jetify is a no-op that
	// must not refuse while a build runs (the B6-L2 shape, jetify
	// side: an empty deps clean returns lock-free, and so must an
	// empty jetify). The locks below are only needed once files
	// will actually be rewritten.
	finalFiles, err := j.gatherJetifyFiles(cfg)
	if err != nil {
		j.lgr.Err(err.Error())
		return 1
	}

	if len(finalFiles) == 0 {
		j.lgr.Info("No dependencies found to jetify.")
		return 0
	}

	// Take the same build lock `aixfy build` holds: from here on
	// the command rewrites deps/, the extracted AARs and the
	// shared dependency-cache jars in place, so a concurrent
	// build, clean or test would race it — and a `clean` landing
	// mid-run would delete the jetify-backup dir the failure
	// path restores from.
	unlock, err := acquireBuildLock(j.fs)
	if err != nil {
		j.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	// B6-L1 (and B5-L4): the build lock above serializes only
	// against a build in THIS project, but the jars rewritten here
	// live in the machine-shared store — a build in another project
	// probes only the store-clean and upgrade locks, so jetify must
	// hold one of them for the whole run, exactly mirroring
	// RunDepsClean: store-clean lock FIRST, then the marker scan
	// below. A build that starts after the scan registers its marker
	// and probes this lock (already held) and refuses, instead of
	// compiling against a jar being rewritten — that is the
	// guarantee global_lock.go states, and without this lock jetify
	// violated its premise (B5-L4 closed only the other direction:
	// a build already running when jetify starts is seen by the
	// scan). There is no deadlock shape here: builds never acquire
	// the store-clean lock, they only probe it read-only via
	// lockIsStale, and acquirePidLock is fail-fast (never waits).
	// A racing build can still only see a half-jetified set, never
	// a torn jar (jetifyOne renames a complete temp file into
	// place).
	releaseStoreLock, err := acquireStoreCleanLock(j.fs.AIXFYHomeDir)
	if err != nil {
		j.lgr.Err(err.Error())
		return 1
	}
	defer releaseStoreLock()

	if err := checkNoLiveBuildMarkers(j.fs.AIXFYHomeDir, "jetifying the shared dependency store"); err != nil {
		j.lgr.Err(err.Error())
		return 1
	}

	jetifierJar, err := j.lib.JetifierJar()
	if err != nil {
		j.lgr.Err(fmt.Sprintf("jetifier library is absent: %v", err))
		return 1
	}

	j.lgr.Info(fmt.Sprintf("Jetifying %d dependencies...", len(finalFiles)))
	jetifyStart := time.Now()

	javaExe := j.fs.JavaExe()

	// A missing Java runtime must fail here, before any file
	// is hashed or backed up: jetifyOne used to be where it
	// first surfaced, as a spawn error blaming the file, after
	// backup work the failure path then had to undo.
	if err := checkJetifyJavaRuntime(javaExe); err != nil {
		j.lgr.Err(err.Error())
		return 1
	}

	// Every file this run rewrites is backed up under
	// .AIXFY/build/jetify-backup/ BEFORE jetifying, project-local
	// files (deps/, extracted AARs) included — files under the
	// project used to be jetified in place with no backup, so a
	// failure midway left a half-jetified project the comment
	// above still promised to restore. Files outside the project
	// live in the SHARED dependency cache: jetifying them in place
	// would rewrite jars other projects — and other versions of
	// this project — depend on. (A per-project jetified copy
	// instead would be dead weight: the build resolves
	// dependencies from the cache, so only the cached file itself
	// is ever read. Backups + restore keep that working while
	// making a failed run recoverable.)
	backupDir := filepath.Join(j.fs.BuildDir(), "jetify-backup")
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		j.lgr.Err(fmt.Sprintf("Failed to create jetify backup dir: %v", err))
		return 1
	}

	var done []jetifiedEntry
	fail := func(format string, args ...interface{}) int {
		j.lgr.Err(fmt.Sprintf(format, args...))
		j.restoreJetified(done)
		// The manifest may describe files that no longer match what
		// is on disk: drop it so the next build cannot skip on a
		// stale fingerprint.
		_ = os.Remove(filepath.Join(j.fs.BuildDir(), "jetified.json"))
		return 1
	}

	for i, f := range finalFiles {
		// Per-file lines are debug detail: a normal run gets
		// the start line and the summary, not one line per
		// dependency (a big project flooded the terminal).
		j.lgr.Dbg(fmt.Sprintf("Jetifying %d/%d %s", i+1, len(finalFiles), filepath.Base(f)))

		beforeSHA, err := fileSHA256(f)
		if err != nil {
			return fail("Could not hash %s before jetifying: %v", f, err)
		}
		entry := jetifiedEntry{Path: f, BeforeSHA: beforeSHA}
		// Record the original mode: shared-cache jars are
		// read-only, and jetifyOne/restoreJetified must put that
		// mode back instead of leaving the file writable.
		if info, err := os.Stat(f); err == nil {
			entry.Mode = info.Mode()
		}
		backupPath := filepath.Join(backupDir, fmt.Sprintf("%d-%s", len(done), filepath.Base(f)))
		if err := copyFile(f, backupPath); err != nil {
			return fail("Failed to back up %s before jetifying: %v", f, err)
		}
		entry.BackedUp = true
		entry.BackupPath = backupPath
		// Record the entry BEFORE jetifying: if jetifyOne fails
		// partway (a rename/chmod failure after the file was
		// already made writable, or jetified), the fail path
		// below restores this file from its backup — otherwise
		// it was left jetified-but-unrecorded with mode 0644
		// and no manifest entry, so the next build's
		// fingerprint could not tell it was jetified.
		done = append(done, entry)

		if err := j.jetifyOne(jetifierJar, javaExe, f); err != nil {
			return fail("Failed to jetify %s: %v", f, err)
		}
		afterSHA, err := fileSHA256(f)
		if err != nil {
			return fail("Could not hash %s after jetifying: %v", f, err)
		}
		done[len(done)-1].AfterSHA = afterSHA
	}

	// Record the run: the build fingerprint hashes this manifest, so
	// a jetified dependency invalidates the incremental-build cache.
	manifest := jetifiedManifest{
		JetifiedAt: time.Now().UTC().Format(time.RFC3339),
		Files:      done,
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fail("Failed to encode jetified manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(j.fs.BuildDir(), "jetified.json"), append(data, '\n'), 0644); err != nil {
		// The build fingerprint hashes this manifest: without it
		// the next build could wrongly skip rebuilding on
		// jetified dependencies. Fail (restoring the backups)
		// instead of reporting success with no record of the run.
		return fail("Failed to write jetified manifest: %v", err)
	}

	j.lgr.Info(color.GreenString(fmt.Sprintf("Jetified %d dependencies in %.2fs", len(done), time.Since(jetifyStart).Seconds())))
	return 0
}

// restoreJetified copies every backed-up original back over the file
// this run jetified, most recent first. Best-effort: it logs failures
// but never fails itself — the caller already reports the real error.
func (j *JetifyCommand) restoreJetified(done []jetifiedEntry) {
	for i := len(done) - 1; i >= 0; i-- {
		entry := done[i]
		if !entry.BackedUp || entry.BackupPath == "" {
			continue
		}
		_ = os.Chmod(entry.Path, 0644)
		if err := copyFile(entry.BackupPath, entry.Path); err != nil {
			j.lgr.Err(fmt.Sprintf("Failed to restore %s from backup %s: %v — restore it by hand", entry.Path, entry.BackupPath, err))
			continue
		}
		// copyFile writes 0644: put the original mode back, so a
		// read-only shared-cache jar does not come back writable
		// after a failed run.
		if entry.Mode != 0 {
			if err := os.Chmod(entry.Path, entry.Mode); err != nil {
				j.lgr.Err(fmt.Sprintf("Failed to restore permissions on %s: %v — the file is writable now", entry.Path, err))
			}
		}
	}
}

// jetifyOne runs the Jetifier standalone on one file, writing to a
// uniquely-named temp file in the same directory and renaming it over
// the original only on success — jetifying in place ("-o <same file>")
// corrupts the original if Jetifier fails midway.
//
// NEW-14: the JVM runs through utils.ProcessRunner, not a raw
// exec.Command — ProcessRunner (NEW-9) is the one place every child
// JVM is pinned to UTF-8 (-Dfile.encoding=UTF-8 plus LC_ALL=C.UTF-8
// under a non-UTF-8 locale), and the raw spawn here never got it, so
// a non-ASCII path could break jetify the same way it broke javac
// under a POSIX locale. Routing through the runner also gains its
// 30-minute timeout (the raw spawn had none) and the Android
// jvm-runner argv translation. One cosmetic change: ProcessRunner
// merges stdout and stderr into a single log callback, so a Jetifier
// line that used to log as an error now logs with the same Warn
// treatment as its stdout lines; a real failure still fails the run
// with the same wrapped error, and the "You don't need to run
// Jetifier" filter is kept.
// checkJavaRuntime verifies up front that the Java runtime a
// command is about to spawn actually exists: an empty value
// (no JDK anywhere, or a tampered JVM runner on Android — see
// JavaExe), a path that is not there, or a bare name no PATH
// entry resolves. The error names Java as the missing piece,
// with the install fix — a spawn error would blame the file
// instead. `purpose` names what the command needs the JVM
// for, e.g. "`aixfy jetify` needs a JDK to run the Jetifier".
func checkJavaRuntime(javaExe, purpose string) error {
	javaExe = strings.TrimSpace(javaExe)
	if javaExe == "" {
		return fmt.Errorf("no Java runtime found — %s: install a JDK 17+ and set JAVA_HOME to it, or put `java` on PATH", purpose)
	}
	if strings.ContainsRune(javaExe, os.PathSeparator) {
		fi, err := os.Stat(javaExe)
		if err != nil {
			return fmt.Errorf("no Java runtime found — %s does not exist (%v): install a JDK 17+ and set JAVA_HOME to it, or put `java` on PATH", javaExe, err)
		}
		if fi.IsDir() {
			return fmt.Errorf("no Java runtime found — %s is a directory, not a `java` executable: install a JDK 17+ and set JAVA_HOME to it, or put `java` on PATH", javaExe)
		}
		return nil
	}
	if _, err := exec.LookPath(javaExe); err != nil {
		return fmt.Errorf("no Java runtime found — %q is not on PATH (%v): install a JDK 17+ and set JAVA_HOME to it, or put `java` on PATH", javaExe, err)
	}
	return nil
}

// checkJetifyJavaRuntime verifies up front that the Java
// runtime jetify is about to spawn actually exists: an empty
// value (no JDK anywhere, or a tampered JVM runner on Android
// — see JavaExe), a path that is not there, or a bare name no
// PATH entry resolves. The error names Java as the missing
// piece, with the install fix — a spawn error from jetifyOne
// would blame the file instead.
func checkJetifyJavaRuntime(javaExe string) error {
	return checkJavaRuntime(javaExe, "`aixfy jetify` needs a JDK to run the Jetifier")
}

func (j *JetifyCommand) jetifyOne(jetifierJar, javaExe, f string) error {
	tmp, err := os.CreateTemp(filepath.Dir(f), ".jetified-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", f, err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	// The Jetifier writes the output itself, so the placeholder must
	// go; the name stays unique (CreateTemp) so concurrent runs can
	// never collide on "<file>.jetified.tmp" as the old code did.
	os.Remove(tmpName)
	defer os.Remove(tmpName)

	var jetifierOut []string
	pr := &utils.ProcessRunner{LogCallback: func(line string) {
		if strings.Contains(line, "You don't need to run Jetifier") {
			return
		}
		jetifierOut = append(jetifierOut, line)
		j.lgr.Dbg("  - " + line)
	}}
	if err := pr.RunExecutable(javaExe, []string{"-jar", jetifierJar, "-i", f, "-o", tmpName}, nil); err != nil {
		return fmt.Errorf("Jetifier failed for %s: %w%s", f, err, failureTail("Jetifier output", strings.Join(jetifierOut, "\n")))
	}
	// Gradle-cache jars are read-only, and on Windows replacing a
	// read-only file fails with access denied (on Unix the
	// directory permission governs, so this is a no-op there).
	// Make the destination writable first so the rename succeeds,
	// then put the original mode back: the replacement file comes
	// from CreateTemp (0600) or the Jetifier's own output, so
	// without this a read-only cached jar comes back writable.
	origMode := os.FileMode(0644)
	if info, err := os.Stat(f); err == nil {
		origMode = info.Mode()
	}
	_ = os.Chmod(f, 0644)
	if err := os.Rename(tmpName, f); err != nil {
		// The rename failed after the destination was made
		// writable: put its mode back, so a read-only
		// shared-cache jar is not left writable by a failed
		// run. (The caller also restores the file from its
		// backup; this covers the mode even if that fails.)
		_ = os.Chmod(f, origMode)
		return fmt.Errorf("failed to replace %s with jetified output: %w", f, err)
	}
	if err := os.Chmod(f, origMode); err != nil {
		return fmt.Errorf("failed to restore permissions on %s: %w", f, err)
	}
	return nil
}
