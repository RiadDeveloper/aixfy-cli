package commands

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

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

	jetifierJar, err := j.lib.JetifierJar()
	if err != nil {
		j.lgr.Err(fmt.Sprintf("jetifier library is absent: %v", err))
		return 1
	}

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
			j.lgr.Err(fmt.Sprintf("Failed to scan deps/ for files to jetify: %v", err))
			return 1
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
			j.lgr.Err(fmt.Sprintf("Failed to scan extracted AARs for files to jetify: %v", err))
			return 1
		}
	}

	// 3. Gather resolved dependencies from cache
	extDeps, err := j.lib.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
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
	finalFiles := dedupeJetifyPaths(filesToJetify)

	if len(finalFiles) > 0 {
		j.lgr.Info(fmt.Sprintf("- Jetifying total %d dependencies", len(finalFiles)))
	} else {
		j.lgr.Info("No dependencies found to jetify.")
		return 0
	}

	javaExe := j.fs.JavaExe()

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

	for _, f := range finalFiles {
		j.lgr.Info(fmt.Sprintf("  %s ...", filepath.Base(f)))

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

		if err := j.jetifyOne(jetifierJar, javaExe, f); err != nil {
			return fail("Jetifier execution failed for: %s. Error: %v", f, err)
		}
		afterSHA, err := fileSHA256(f)
		if err != nil {
			return fail("Could not hash %s after jetifying: %v", f, err)
		}
		entry.AfterSHA = afterSHA
		done = append(done, entry)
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

	j.lgr.Info(color.GreenString("JETIFY SUCCESSFUL"))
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
// corrupts the original if Jetifier fails midway. Scanner output is
// drained with a WaitGroup before returning, so no log line is lost
// and no goroutine outlives the call.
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

	args := []string{"-jar", jetifierJar, "-i", f, "-o", tmpName}
	cmd := exec.Command(javaExe, args...)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("failed to get stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("failed to get stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to start Jetifier: %w", err)
	}

	// Read output in goroutines, with a WaitGroup: returning before
	// they drain loses the Jetifier's last lines, and the pipes must
	// be drained before Wait or the child can block writing.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		j.scanJetifierOutput(stdout, false)
	}()
	go func() {
		defer wg.Done()
		j.scanJetifierOutput(stderr, true)
	}()

	waitErr := cmd.Wait()
	wg.Wait()
	if waitErr != nil {
		return fmt.Errorf("Jetifier failed for %s: %w", f, waitErr)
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
		return fmt.Errorf("failed to replace %s with jetified output: %w", f, err)
	}
	if err := os.Chmod(f, origMode); err != nil {
		return fmt.Errorf("failed to restore permissions on %s: %w", f, err)
	}
	return nil
}

// scanJetifierOutput drains one Jetifier stream, logging its lines.
// Long lines (up to 10 MB) are allowed, as in ProcessRunner; a
// closed pipe at exit is benign and is not reported as an error.
func (j *JetifyCommand) scanJetifierOutput(r io.Reader, isStderr bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "You don't need to run Jetifier") {
			continue
		}
		if isStderr {
			j.lgr.Err("  - " + line)
		} else {
			j.lgr.Warn("  - " + line)
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
			return
		}
		j.lgr.Err(fmt.Sprintf("  - Error reading Jetifier output: %v", err))
	}
}
