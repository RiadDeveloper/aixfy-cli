package commands

import (
	"errors"
	"fmt"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// Overlapped IDE refresh for build-triggered sync.
//
// A build's auto-sync used to run the whole IDE refresh —
// ensureEditorFiles, updateIntellijLibIndex,
// updateEclipseClasspath, refreshIDEFiles — serially before
// compilation started, although none of it feeds the .aix and
// the compile never reads editor files. On a dependency-heavy
// project that is the full classpath dedupe listing plus three
// editor-file rewrites sitting in front of javac.
//
// The refresh now runs overlapped with the build (the
// docs/blocks pattern): the sync resolves every dependency list
// on its own goroutine (extDeps, provided, the IDE deps and the
// closure snapshot, plus the category-check jar) and extracts
// the AARs, then hands the build a starter. The goroutine only
// reads jars and writes editor files — no dependency
// resolution, no AAR extraction, no shared warn-dedup set (the
// clone carries copies; the build dedups replayed warnings
// against its own set at join) and no logger (lines are
// captured and replayed in order at join, so output stays
// deterministic). The build joins before packaging, on every
// failure path in between, and by a deferred backstop, so the
// job can never outlive Run into a watch-mode rebuild. A writer
// failure therefore surfaces after the shrink instead of
// before the compile — the build still fails before packaging,
// exactly as a docs/blocks failure does. `aixfy sync` and
// `aixfy ide` keep the serial refresh: there the editor files
// are the point of the command.

// ideLogLine is one captured log line from the overlapped
// refresh, replayed through the build's logger at join.
type ideLogLine struct {
	level string // "warn" or "info"
	msg   string
}

type ideRefreshResult struct {
	lines []ideLogLine
	err   error
	took  time.Duration
}

// ideRefreshJob is the overlapped IDE refresh. join is
// idempotent and must be called before Run returns on every
// path (Run defers a backstop join).
type ideRefreshJob struct {
	done   chan ideRefreshResult
	joined bool
	res    ideRefreshResult
}

// startIDERefresh launches run on a goroutine. run reports
// through the captured lines slice it was built with (see
// DepsCommand.prepareDeferredIDERefresh) and its error return;
// it must not touch the logger or any BuildCommand state.
func startIDERefresh(run func() ([]ideLogLine, error)) *ideRefreshJob {
	job := &ideRefreshJob{done: make(chan ideRefreshResult, 1)}
	go func() {
		t0 := time.Now()
		lines, err := run()
		job.done <- ideRefreshResult{lines: lines, err: err, took: time.Since(t0)}
	}()
	return job
}

// join waits for the refresh and returns its captured lines,
// error and duration. Idempotent: the first call receives the
// result, later calls return it again.
func (j *ideRefreshJob) join() ideRefreshResult {
	if j == nil {
		return ideRefreshResult{}
	}
	if !j.joined {
		j.res = <-j.done
		j.joined = true
	}
	return j.res
}

// runIDERefresh is the serial editor-file refresh over
// already-resolved dependency snapshots: IntelliJ/Eclipse
// writers, then the VS Code / kotlin-lsp files. The sync's
// serial path and the build's overlapped job both run exactly
// this, so the files and the failure messages are identical
// either way. A VS Code write failure (errIDEFileWrite) warns
// and returns nil (B3-L5: editor files are optional extras,
// regenerable with `aixfy ide`); every other failure returns
// the message the sync used to print for that step.
func (dc *DepsCommand) runIDERefresh(cfg *config.Config, provided, extDeps, ideDeps, closure []resolver.Artifact, closureErr error) error {
	if err := dc.ensureEditorFiles(provided, extDeps, editorAll); err != nil {
		return fmt.Errorf("Failed to create editor files: %v", err)
	}
	if err := dc.updateIntellijLibIndex(provided, extDeps); err != nil {
		return fmt.Errorf("Failed to update IntelliJ library files: %v", err)
	}
	if err := dc.updateEclipseClasspath(provided, extDeps); err != nil {
		return fmt.Errorf("Failed to update Eclipse classpath: %v", err)
	}
	if err := refreshIDEFilesResolved(dc.fs, dc.lib, cfg, dc.warnOnce, ideDeps, closure, closureErr, true); err != nil {
		if errors.Is(err, errIDEFileWrite) {
			dc.warn(fmt.Sprintf("Could not update VS Code configuration: %v — the editor files are optional extras, regenerable with `aixfy ide`; sync continues.", err))
			return nil
		}
		return fmt.Errorf("Failed to update VS Code configuration: %v", err)
	}
	return nil
}

// prepareDeferredIDERefresh builds the starter for the
// overlapped refresh: a clone of this command carrying copies
// of the warn-dedup sets and the pre-resolved category-check
// jar, with a capture sink instead of the logger. The clone
// shares fs/lib (both read-only on this path: jar reads, editor
// file writes, box Gets under the box lock) but no mutable
// command state, so the goroutine cannot race the compile's
// warnOnce set or the sync's strip-warned set. Warnings the
// clone emits are deduped against the copy as of deferral; the
// build dedups the replay against warnings it printed inline
// meanwhile, so a fact still warns once per build in total.
func (dc *DepsCommand) prepareDeferredIDERefresh(cfg *config.Config, provided, extDeps, ideDeps, closure []resolver.Artifact, closureErr error) func() *ideRefreshJob {
	clone := &DepsCommand{
		fs:               dc.fs,
		lgr:              dc.lgr,
		lib:              dc.lib,
		checkJarResolved: dc.checkJarResolved,
		checkJarPath:     dc.checkJarPath,
		checkJarFailed:   dc.checkJarFailed,
		warned:           make(map[string]bool, len(dc.warned)),
		stripWarned:      make(map[string]bool, len(dc.stripWarned)),
	}
	for k, v := range dc.warned {
		clone.warned[k] = v
	}
	for k, v := range dc.stripWarned {
		clone.stripWarned[k] = v
	}
	return func() *ideRefreshJob {
		return startIDERefresh(func() ([]ideLogLine, error) {
			var lines []ideLogLine
			clone.logSink = func(level, msg string) {
				lines = append(lines, ideLogLine{level: level, msg: msg})
			}
			err := clone.runIDERefresh(cfg, provided, extDeps, ideDeps, closure, closureErr)
			return lines, err
		})
	}
}
