package commands

// One-shot javac: the pre-pass and the processor pass in ONE
// cold JVM, sequentially, when no warm daemon may serve them.
//
// A desktop build (daemon opt-in off — the user declined warm
// daemons on desktop 2026-12-08) paid a fresh JVM plus javac
// class loading twice per build: sandbox PropTest pre-pass
// ~1.2–3.2s + processor pass ~2.1–2.4s, AdMob ~2.7+2.5s, almost
// all of it JVM start + compiler init, not compilation. The two
// passes are adjacent in the build flow and share the exact same
// spawn env, so one JVM can run both: the daemon-tools jar's
// AixfyJavacDaemon --one-shot mode runs each args file as its
// own javax.tools invocation, in order, stopping at the first
// failure — the same in-process shape the warm daemon already
// proves byte-identical, minus the resident process. Measured
// simulation (pre-pass twice, sandbox): PropTest two spawns
// 1.17+1.19s vs one JVM 1.43s; AdMob 2.38+2.36s vs 2.94s.
//
// The passes stay separate logical passes (never merged into
// one javac invocation): the processor pass must run over the
// compiled classes, after the pre-pass, exactly once. Only the
// JVM is shared.
//
// Scope: only when the javac daemon is NOT enabled (desktop
// default, --no-daemon). With the daemon enabled (Android
// default, desktop opt-in) the existing cold-if-not-warm daemon
// path is untouched. Any one-shot unavailability — daemon-tools
// jar missing/unverifiable (old install), helper exit 70 —
// falls back to the two cold spawns, so the build never fails
// for a helper problem. A real compile failure (exit 1, with
// the diagnostics already streamed) is returned as-is and never
// retried, exactly like a cold spawn failure.

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/utils"
)

// javacOneShotMarker is the daemon-tools jar's one-shot mode
// marker. Must stay identical to ONE_SHOT_MARKER in
// AixfyJavacDaemon.java.
const javacOneShotMarker = "--one-shot"

// javacPassDonePrefix prefixes the helper's per-pass completion
// lines ("AIXFY-JAVAC-PASS-DONE <index> <rc>"), which the client
// intercepts for per-pass profiling and never logs. Must stay
// identical to PASS_DONE_PREFIX in AixfyJavacDaemon.java.
const javacPassDonePrefix = "AIXFY-JAVAC-PASS-DONE "

// javacOneShotHelperError is the helper's exit code for its own
// failures (unreadable args file, no system compiler, unexpected
// exception), distinct from a javac compile failure (1). Must
// stay identical to ONE_SHOT_HELPER_ERROR in AixfyJavacDaemon.java.
const javacOneShotHelperError = 70

// javacOneShotArgs builds the `java` argv for the one-shot
// spawn: the capped-JIT flags every compiler JVM gets, the
// daemon-tools jar, the javac daemon main class in one-shot
// mode, then the two args files in pass order.
func javacOneShotArgs(toolsJar, preArgsFile, procArgsFile string) []string {
	return append(fastJVMArgs(),
		"-cp", getShortPath(toolsJar),
		"com.riaddeveloper.aixfy.daemon.AixfyJavacDaemon",
		javacOneShotMarker,
		getShortPath(preArgsFile),
		getShortPath(procArgsFile),
	)
}

// parseJavacPassDone parses one helper completion line. ok is
// false for any other line (diagnostics, heartbeat, processor
// output), which the caller forwards to the build log.
func parseJavacPassDone(line string) (index, rc int, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(line), javacPassDonePrefix)
	if !found {
		return 0, 0, false
	}
	fields := strings.Fields(rest)
	if len(fields) != 2 {
		return 0, 0, false
	}
	index, err1 := strconv.Atoi(fields[0])
	rc, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return index, rc, true
}

// compileJavaAndProcessor runs the Java pre-pass and the
// annotation-processor pass: through the warm daemon / two cold
// spawns exactly as before when the daemon is enabled or there
// are no Java files (Kotlin-only: the processor pass alone), and
// through one cold JVM (one-shot) when the daemon is disabled
// and both passes exist. The info lines and profile labels are
// the ones the two separate calls produced.
func (bc *BuildCommand) compileJavaAndProcessor(cfg *config.Config, classpath []string, javaFiles []string) error {
	if len(javaFiles) == 0 || javacDaemonEnabled(bc.noDaemon) {
		return bc.compileJavaAndProcessorSeparate(cfg, classpath, javaFiles)
	}
	toolsJar, err := bc.lib.DaemonToolsJar()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("javac one-shot unavailable: %v — running the two passes as separate cold spawns", err))
		return bc.compileJavaAndProcessorSeparate(cfg, classpath, javaFiles)
	}
	preArgsFile, env, err := bc.prepareJavacPrePass(cfg, classpath, javaFiles)
	if err != nil {
		return err
	}
	procArgsFile, _, err := bc.prepareProcessorPass(cfg, classpath, javaFiles)
	if err != nil {
		return err
	}
	if procArgsFile == "" {
		// No processor work (cannot happen with Java files
		// present, but keep the separate path's semantics).
		return bc.compileJavaAndProcessorSeparate(cfg, classpath, javaFiles)
	}

	javaT0 := time.Now()
	passT0 := javaT0
	procT0 := javaT0
	passesDone := 0
	pr := &utils.ProcessRunner{
		SlowNote: "Compiling Java sources with javac",
		LogCallback: func(line string) {
			if index, _, ok := parseJavacPassDone(line); ok {
				// Per-pass profile, same labels as the
				// separate spawns; the marker itself is
				// never logged.
				if index == 0 {
					bc.profile("javac pre-pass", passT0)
					bc.lgr.Info(fmt.Sprintf("Java compiled %d file(s) in %s", len(javaFiles), time.Since(javaT0).Round(time.Millisecond)))
				} else {
					bc.profile("javac processor pass", passT0)
				}
				passT0 = time.Now()
				if index == 0 {
					procT0 = passT0
				}
				passesDone = index + 1
				return
			}
			bc.logLine(line)
		},
	}
	// Token "javac-daemon": the one-shot helper is the javac
	// daemon jar's main class; it mints the per-pass "processor"
	// token in-process, exactly like the warm daemon does.
	err = pr.RunExecutableWithToken(bc.javaExe(), javacOneShotArgs(toolsJar, preArgsFile, procArgsFile), env, jarsecurity.JarIDJavacDaemon)
	if err != nil && passesDone == 0 && isJavacOneShotHelperError(err) {
		// The helper itself failed before completing any pass
		// (its error line is already in the log): fall back to
		// the two cold spawns, which reproduce a real failure
		// loudly instead of the helper masking it. A compile
		// failure (exit 1) never reaches here — it is returned
		// below, unretried, like a cold spawn's.
		bc.lgr.Warn(fmt.Sprintf("javac one-shot helper failed (%v) — falling back to separate cold spawns", err))
		return bc.compileJavaAndProcessorSeparate(cfg, classpath, javaFiles)
	}
	if passesDone == 0 {
		// Died before the first marker without the helper-error
		// code (killed, OOM): profile what ran, then return the
		// failure as a cold spawn's would surface.
		bc.profile("javac pre-pass", passT0)
	}
	if err != nil {
		return err
	}
	bc.lgr.Info(fmt.Sprintf("Annotation processor ran in %s", time.Since(procT0).Round(time.Millisecond)))
	return nil
}

// isJavacOneShotHelperError reports whether err is the helper's
// own failure exit (70), as opposed to a javac compile failure.
func isJavacOneShotHelperError(err error) bool {
	return err != nil && strings.Contains(err.Error(), fmt.Sprintf("exit status %d", javacOneShotHelperError))
}

// compileJavaAndProcessorSeparate is the original sequence: the
// pre-pass (when Java files exist), then the processor pass,
// each daemon-first / cold-spawn as before.
func (bc *BuildCommand) compileJavaAndProcessorSeparate(cfg *config.Config, classpath []string, javaFiles []string) error {
	if len(javaFiles) > 0 {
		javaT0 := time.Now()
		if err := bc.compileJavaFiles(cfg, classpath, javaFiles); err != nil {
			return err
		}
		bc.lgr.Info(fmt.Sprintf("Java compiled %d file(s) in %s", len(javaFiles), time.Since(javaT0).Round(time.Millisecond)))
	}
	procT0 := time.Now()
	if err := bc.runProcessorPass(cfg, classpath, javaFiles); err != nil {
		return err
	}
	bc.lgr.Info(fmt.Sprintf("Annotation processor ran in %s", time.Since(procT0).Round(time.Millisecond)))
	return nil
}
