package commands

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/fatih/color"
)

// fileState is one watched file's fingerprint: modification time + size.
type fileState struct {
	modTime time.Time
	size    int64
}

// snapshotProject records the current state of every source file and the
// project config, so a later snapshot can tell whether anything changed.
// src/, cpp/, deps/, assets/, res/ and aixfy.yml are watched — build output
// (.AIXFY/, out/) never triggers a rebuild. deps/ and assets/ used to
// be unwatched, so changing a dependency or an asset never rebuilt;
// res/ files and the xmls:/app_assets: entries listed in aixfy.yml
// were unwatched too (D19), so editing one never rebuilt either even
// though it changes the .aix. cpp/ was unwatched as well (R2-N9):
// editing a native source or CMakeLists.txt never rebuilt, even
// though the fingerprint hashes the whole cpp/ tree. The prebuilt
// native.jni_libs files and the license: file are watched the same
// way (D4-L7): the fingerprint hashes both, so editing either
// changes the .aix.
func snapshotProject(fs *services.FileService) map[string]fileState {
	snap := map[string]fileState{}

	if info, err := os.Stat(fs.ConfigFile()); err == nil {
		snap[fs.ConfigFile()] = fileState{info.ModTime(), info.Size()}
	}

	for _, dir := range []string{fs.SrcDir(), fs.LocalDepsDir(), filepath.Join(fs.Cwd, "assets"), filepath.Join(fs.Cwd, "res"), filepath.Join(fs.Cwd, "cpp")} {
		_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if info, err := d.Info(); err == nil {
				snap[path] = fileState{info.ModTime(), info.Size()}
			}
			return nil
		})
	}

	// xmls: and app_assets: entries live outside the watched dirs
	// (e.g. xml/foo.xml, data/config.json), so add each listed file
	// explicitly. The config is re-read on every snapshot so an entry
	// added to aixfy.yml is picked up without restarting watch mode;
	// if the config cannot be parsed the change to aixfy.yml itself
	// still triggers a rebuild, and the build then fails loudly on it.
	// Entries that resolve outside the project are skipped (the build
	// rejects them anyway).
	if cfg, err := config.LoadConfig(fs.ConfigFile()); err == nil {
		for _, rel := range append(append([]string{}, cfg.Xmls...), cfg.AppAssets...) {
			path := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
			if !pathInsideDir(fs.Cwd, path) {
				continue
			}
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				snap[path] = fileState{info.ModTime(), info.Size()}
			}
		}
		// Prebuilt native libraries and the license file are
		// the same shape (D4-L7): they live outside the
		// watched dirs, the fingerprint hashes both, so
		// editing either changes the .aix — but watch never
		// noticed, and the watcher kept reporting a stale
		// .aix. A `license:` URL has no local file to watch.
		if cfg.Native != nil {
			for _, rel := range cfg.Native.JniLibs {
				path := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
				if !pathInsideDir(fs.Cwd, path) {
					continue
				}
				if info, err := os.Stat(path); err == nil && !info.IsDir() {
					snap[path] = fileState{info.ModTime(), info.Size()}
				}
			}
		}
		if lic := cfg.License; lic != "" && !strings.HasPrefix(lic, "http://") && !strings.HasPrefix(lic, "https://") {
			path := filepath.Join(fs.Cwd, filepath.FromSlash(lic))
			if pathInsideDir(fs.Cwd, path) {
				if info, err := os.Stat(path); err == nil && !info.IsDir() {
					snap[path] = fileState{info.ModTime(), info.Size()}
				}
			}
		}
	}

	return snap
}

func snapshotsEqual(a, b map[string]fileState) bool {
	if len(a) != len(b) {
		return false
	}
	for path, sa := range a {
		sb, ok := b[path]
		if !ok || sa != sb {
			return false
		}
	}
	return true
}

func changedFiles(old, new map[string]fileState) []string {
	var changed []string
	for path := range new {
		if _, ok := old[path]; !ok {
			changed = append(changed, path+" (added)")
		} else if old[path] != new[path] {
			changed = append(changed, path)
		}
	}
	for path := range old {
		if _, ok := new[path]; !ok {
			changed = append(changed, path+" (deleted)")
		}
	}
	return changed
}

// watchAndBuild runs one build, then watches src/, cpp/, res/, deps/, assets/,
// aixfy.yml and the xmls:/app_assets: files listed in it, and rebuilds
// on every change until the user stops it with Ctrl+C. It uses plain polling
// (no extra dependency), so it works the same on Windows, macOS and Linux.
// A failed build does not stop the watcher — fix the error, save, and it
// rebuilds.
func watchAndBuild(fs *services.FileService, lgr *services.Logger, lib *services.LibService, debugBuild, pgBuild, r8Build, zipOptimize, r8Dex, blocks, keepManifest, useGradle, useMaven bool, minSdk int, kt bool, versionedAix bool, force bool, noDaemon bool, alphabetical bool, against string) int {
	if _, err := os.Stat(fs.SrcDir()); os.IsNotExist(err) {
		lgr.Err("No src/ directory found — run this inside an extension project.")
		return 1
	}

	rebuild := func() int {
		builder := NewBuildCommand(fs, lgr, lib)
		builder.forceRebuild = force
		builder.noDaemon = noDaemon
		// The version-bump guard compares against this .aix on
		// every rebuild, not just the first: without it, a
		// --against passed to watch mode is silently ignored
		// (the plain build path sets builder.againstAix, the
		// watcher never did).
		builder.againstAix = against
		return builder.Run(debugBuild, pgBuild, r8Build, zipOptimize, r8Dex, blocks, keepManifest, useGradle, useMaven, minSdk, kt, versionedAix, alphabetical)
	}

	// Register the stop signal BEFORE the first build: Ctrl+C
	// during a rebuild used to kill the process outright (no
	// clean exit, a child JVM possibly left behind) because
	// the handler was only installed once watching started.
	// The channel is buffered, so a signal that lands during a
	// build is remembered and honoured as soon as the build
	// returns — the build itself is not interrupted mid-write.
	// SIGTERM is registered too, but it can never arrive on
	// Windows — Go only delivers os.Interrupt (Ctrl+C /
	// Ctrl+Break) there — so on Windows Ctrl+C is the only way
	// to stop the watcher. Registering SIGTERM is harmless on
	// Windows (Go ignores undeliverable signals), so no build
	// tag is needed.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	// stopping latches: the signal is consumed once, but it
	// is checked after every rebuild and catch-up round.
	stopped := false
	stopping := func() bool {
		if stopped {
			return true
		}
		select {
		case <-stop:
			stopped = true
			return true
		default:
			return false
		}
	}
	stopMessage := func() int {
		lgr.Log("")
		lgr.Log(color.CyanString("👋 Stopping watch mode."))
		return 0
	}

	lgr.Log(color.CyanString("👀 Watch mode — rebuilding on every change. Stop with Ctrl+C."))
	lgr.Log("")
	code := rebuild()
	if stopping() {
		return stopMessage()
	}
	if code == 0 {
		lgr.Log(color.GreenString("  ✓ Watching for changes..."))
	} else {
		lgr.Log(color.YellowString("  ⚠ Last build failed — fix the error, save, and it will rebuild."))
	}

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	prev := snapshotProject(fs)
	for {
		select {
		case <-stop:
			return stopMessage()
		case <-ticker.C:
			cur := snapshotProject(fs)
			if snapshotsEqual(prev, cur) {
				continue
			}
			// Debounce: editors often write in a burst — wait for the
			// writes to settle before rebuilding.
			time.Sleep(400 * time.Millisecond)
			cur = snapshotProject(fs)
			if snapshotsEqual(prev, cur) {
				continue
			}
			changed := changedFiles(prev, cur)
			// Snapshot BEFORE the rebuild: edits made during the
			// rebuild used to be swallowed (prev was re-snapshotted
			// after the build, so the during-build edit looked like
			// the baseline). Diff again after the build and rebuild
			// immediately if anything changed while building.
			beforeRebuild := cur
			prev = cur

			lgr.Log("")
			lgr.Log(color.CyanString("🔄 Change detected:"))
			sort.Strings(changed)
			shown := changed
			if len(shown) > 20 {
				shown = shown[:20]
			}
			for _, f := range shown {
				rel, err := filepath.Rel(fs.Cwd, f)
				if err != nil {
					rel = f
				}
				lgr.Log("   " + rel)
			}
			if len(changed) > len(shown) {
				lgr.Log(fmt.Sprintf("   … and %d more", len(changed)-len(shown)))
			}
			lgr.Log("")
			code = rebuild()
			if stopping() {
				return stopMessage()
			}
			if code == 0 {
				lgr.Log(color.GreenString("  ✓ Watching for changes..."))
			} else {
				lgr.Log(color.YellowString("  ⚠ Last build failed — fix the error, save, and it will rebuild."))
			}
			// Rebuilds write build output; re-snapshot so our own output
			// is never mistaken for a source change — but only after
			// checking whether the sources moved during the build.
			prev = rebuildUntilStableStop(beforeRebuild, rebuild, func() map[string]fileState { return snapshotProject(fs) }, lgr, stopping)
			if stopping() {
				return stopMessage()
			}
		}
	}
}

// rebuildUntilStable runs one more rebuild for edits that landed
// while the previous build was running, and returns the final
// snapshot. A single catch-up rebuild used to swallow edits made
// during that second rebuild (they became the new baseline without
// ever building); looping until the sources stop moving closes
// that hole.
func rebuildUntilStable(beforeRebuild map[string]fileState, rebuild func() int, snapshot func() map[string]fileState, lgr *services.Logger) map[string]fileState {
	return rebuildUntilStableStop(beforeRebuild, rebuild, snapshot, lgr, nil)
}

// rebuildUntilStableStop is rebuildUntilStable honouring a stop
// request between catch-up rebuilds: Ctrl+C during a rebuild
// must not be answered with another rebuild.
func rebuildUntilStableStop(beforeRebuild map[string]fileState, rebuild func() int, snapshot func() map[string]fileState, lgr *services.Logger, stopping func() bool) map[string]fileState {
	for {
		if stopping != nil && stopping() {
			return snapshot()
		}
		after := snapshot()
		if snapshotsEqual(beforeRebuild, after) {
			return after
		}
		lgr.Log(color.CyanString("🔄 Files changed during the rebuild — rebuilding again."))
		beforeRebuild = after
		code := rebuild()
		if code == 0 {
			lgr.Log(color.GreenString("  ✓ Watching for changes..."))
		} else {
			lgr.Log(color.YellowString("  ⚠ Last build failed — fix the error, save, and it will rebuild."))
		}
	}
}
