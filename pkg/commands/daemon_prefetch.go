// Build-time daemon prefetch + background daemon starts — the
// other half of the serve-through-daemon policy (see
// compiler_daemon.go decideCompile).
//
// A pressed Build uses each daemon whenever physically
// possible: warm serves, live-but-not-warm serves as its
// first compile (or queues behind an in-flight warmup), and
// no daemon means the phase spawns one bounded and serves
// through it. This file arranges the overlap that makes that
// cheap, split by what each start costs:
//
//   - The language daemon (Xtend/Kotlin), R8 and D8 are
//     SPAWNED ONLY (no warmup compile) in-process at build
//     start, staggered language-first: a daemon server main
//     loads almost nothing before listening, so the JVM boots
//     overlap the build's early phases for little CPU, and
//     each phase then pays the compiler loading once, as its
//     own real work, leaving the daemon warm. Warming them
//     with a duplicate warmup compile instead was measured
//     twice and lost both ways: in parallel with the build it
//     inflated the first build (2026-12-13, 1.5-CPU sandbox,
//     XtendTest first build: cold 9.4s, naive parallel warmup
//     prefetch 21.7s), and detached after the build it made
//     the first build always cold and an immediate second
//     build race the warmup JVMs (2026-12-15 phone report;
//     sandbox Kotlin edit rebuild 28.9s racing the warmer).
//   - javac warms in-process on a serial background queue:
//     it starts in compile() and warms overlapped with the
//     language compile, so the processor pass finds it warm
//     in this same build. Its warmup is small (start ~0.9s
//     sandbox) and replaces the processor pass's cold spawn.
//     When it is not warm in time, the pass queues behind
//     the warmup or spawns-and-serves like every other tool.
//   - The detached post-build warmer (`aixfy <tool>-daemon
//     start` waiting for the build lock) remains only for
//     retirement replacement and cold-fallback recovery: a
//     daemon that retired or failed mid-build gets a warmed
//     replacement for the next build without contending with
//     this one. Create-time prewarm uses the same detached
//     shape with a grace delay (spawnCreateDaemonWarmers).
//
// Safety rules, all load-bearing:
//   - Per-tool enablement is respected exactly as in the
//     compile path: default-on everywhere, --no-daemon /
//     AIXFY_NO_DAEMON / per-tool env / `aixfy daemon disable`
//     turn a tool off. A disabled tool is never prefetched
//     or background-started.
//   - Only tools this build will use are started: the language
//     daemon(s) the sources need, R8 only when the shrinker
//     will run, D8 always (dex always runs), javac always
//     (the processor pass always runs).
//   - In-process background clients carry a nil logLine and a
//     nil notice: the build's logLine folds output through
//     mutable state (the diagnostics collector, held-line
//     folding) that is not goroutine-safe. Their debug lines
//     go through the mutex-guarded logger only, so a
//     successful prefetch is silent in a normal build and can
//     never fail it — every failure is a debug line, and the
//     phase's own bounded spawn, then its visible-reason cold
//     fallback, covers a daemon that never came up. The
//     detached warmer's output goes to /dev/null for the same
//     reason; its failure surfaces as the next build's
//     starting-up / cold-fallback notice instead.
//   - One background start per tool per build (dedup map):
//     prefetch and a compile's fallback starter for the same
//     tool never race two starts from this process (the
//     cross-process locks would dedup them anyway; this just
//     avoids the wasted work). Retirement replacement claims
//     separately (claimDaemonRetirementStart).
//   - All inputs (java major, jar paths, warmup classpaths)
//     are resolved on the build goroutine before spawning:
//     background goroutines only run the client's spawn/start,
//     so they never touch BuildCommand's mutable caches or
//     logger state. The detached warmer resolves its own
//     inputs in the child, exactly like the app's prewarm
//     starts.
package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Daemon tool keys for prefetch selection and the per-build
// background-start dedup map.
const (
	daemonToolXtend  = "xtend"
	daemonToolKotlin = "kotlin"
	daemonToolJavac  = "javac"
	daemonToolD8     = "d8"
	daemonToolR8     = "r8"
)

// daemonStartAfterBuildLockEnv tells a `<tool>-daemon start`
// child to wait until the named build lock file is released
// before starting the daemon (see waitForBuildLockRelease).
// Set only on the detached post-build warmer children this
// file spawns; a manual or app-prewarm start never sets it
// and starts immediately, as before.
const daemonStartAfterBuildLockEnv = "AIXFY_DAEMON_START_AFTER_BUILD_LOCK"

// daemonStartEpochEnv carries the stop-epoch snapshot taken
// when a detached warmer is spawned (see bumpStopEpoch in
// compiler_daemon.go): a stop issued while the warmer waits
// for the build lock bumps the epoch, and the warmer then
// aborts instead of resurrecting the stopped daemon. The
// snapshot is taken by the spawning build, not by the warmer
// on entry, so a stop landing before the warmer process is
// even scheduled still negates it. Present-but-empty means
// "no stop recorded yet at spawn"; absent means an explicit
// start, which is never cancelled.
const daemonStartEpochEnv = "AIXFY_DAEMON_START_EPOCH"

// daemonStartDelayEnv tells a `<tool>-daemon start` child to
// wait this many milliseconds before even checking the build
// lock. Set only on the create-time prewarm children (see
// spawnCreateDaemonWarmers): `aixfy create` returns instantly
// and the author usually presses build seconds later — the
// grace delay lets that first build take the lock first, so
// the warmers then behave as post-build warmers and never
// compete with it; when the author instead reads the scaffold
// first, warming starts after the delay and the first build
// finds the daemons warm.
const daemonStartDelayEnv = "AIXFY_DAEMON_START_DELAY_MS"

// createDaemonPrewarmDelayMs is the grace delay above. Two
// seconds covers a scripted `create && cd && build` chain and
// a fast human; it is short enough that a human who opens the
// project first still gets warm daemons.
const createDaemonPrewarmDelayMs = 2000

// createDaemonLanguageHeadStartMs is how long the language
// daemon warms alone before the javac/R8/D8 warmers join.
// Kotlin warmup alone is ~16s sandbox / far longer on a
// phone; 15s of sole access is most of its class loading.
const createDaemonLanguageHeadStartMs = 15000

// daemonWarmerEpoch reads the warmer child's epoch snapshot
// from its environment (see daemonStartEpochEnv).
func daemonWarmerEpoch() (string, bool) {
	return os.LookupEnv(daemonStartEpochEnv)
}

// daemonToolStruct maps a prefetch tool key to its daemon
// tool value (for dir resolution without a full client).
func daemonToolStruct(tool string) (compilerDaemonTool, bool) {
	switch tool {
	case daemonToolXtend:
		return xtendDaemonTool, true
	case daemonToolKotlin:
		return kotlinDaemonTool, true
	case daemonToolJavac:
		return javacDaemonTool, true
	case daemonToolD8:
		return d8DaemonTool, true
	case daemonToolR8:
		return r8DaemonTool, true
	}
	return compilerDaemonTool{}, false
}

// daemonToolEnabled reports whether builds may use (and so may
// prefetch/background-start) the named tool's daemon.
func (bc *BuildCommand) daemonToolEnabled(tool string) bool {
	switch tool {
	case daemonToolXtend:
		return xtendDaemonEnabled(bc.noDaemon)
	case daemonToolKotlin:
		return kotlinDaemonEnabled(bc.noDaemon)
	case daemonToolJavac:
		return javacDaemonEnabled(bc.noDaemon)
	case daemonToolD8:
		return d8DaemonEnabled(bc.noDaemon)
	case daemonToolR8:
		return r8DaemonEnabled(bc.noDaemon)
	}
	return false
}

// selectDaemonPrefetchTools picks the daemons a build should
// have warm, in start order: the language daemon(s) the
// sources need (both, for a mixed Xtend+Kotlin project),
// javac (the processor pass always runs), D8 (dex always
// runs), and R8 only when the shrinker will run. Disabled
// tools are dropped. Pure, so the selection is unit-tested
// without a build.
func selectDaemonPrefetchTools(hasXtend, hasKotlin, runR8 bool, enabled func(string) bool) []string {
	var tools []string
	if hasXtend && enabled(daemonToolXtend) {
		tools = append(tools, daemonToolXtend)
	}
	if hasKotlin && enabled(daemonToolKotlin) {
		tools = append(tools, daemonToolKotlin)
	}
	if enabled(daemonToolJavac) {
		tools = append(tools, daemonToolJavac)
	}
	if enabled(daemonToolD8) {
		tools = append(tools, daemonToolD8)
	}
	if runR8 && enabled(daemonToolR8) {
		tools = append(tools, daemonToolR8)
	}
	return tools
}

// claimDaemonStart records a background start for tool,
// reporting false when this build already started one (the
// dedup rule in the file comment).
func (bc *BuildCommand) claimDaemonStart(tool string) bool {
	bc.daemonStartsMu.Lock()
	defer bc.daemonStartsMu.Unlock()
	if bc.daemonStarts == nil {
		bc.daemonStarts = make(map[string]bool)
	}
	if bc.daemonStarts[tool] {
		return false
	}
	bc.daemonStarts[tool] = true
	return true
}

// claimDaemonRetirementStart records a retirement-replacement
// start for tool, separately from claimDaemonStart: a daemon
// that retires mid-build needs its replacement even when this
// build already claimed (and finished) a background start for
// the tool — otherwise the next build pays the retirement cap
// as a cold build, which is what the retiring signal exists
// to prevent.
func (bc *BuildCommand) claimDaemonRetirementStart(tool string) bool {
	bc.daemonStartsMu.Lock()
	defer bc.daemonStartsMu.Unlock()
	if bc.daemonRetireStarts == nil {
		bc.daemonRetireStarts = make(map[string]bool)
	}
	if bc.daemonRetireStarts[tool] {
		return false
	}
	bc.daemonRetireStarts[tool] = true
	return true
}

// The serial background-start queue is process-wide, not
// per-BuildCommand: a fresh BuildCommand is created per build, and a per-command queue leaked
// one worker goroutine (blocked forever on a channel nothing
// closes) per rebuild that enqueued a start. One queue also
// keeps the one-start-at-a-time rule across rebuilds.
var (
	daemonStartQueueOnce sync.Once
	daemonStartQueue     chan func()
)

// enqueueDaemonStart runs fn on the serial background-start
// queue: one in-process daemon start at a time, so warmups
// never pile onto the build's phases all at once (see the
// file comment). The single worker goroutine starts lazily
// and lives for the process; the queue is buffered well past
// the five tools a build can enqueue.
func (bc *BuildCommand) enqueueDaemonStart(fn func()) {
	daemonStartQueueOnce.Do(func() {
		daemonStartQueue = make(chan func(), 8)
		go func() {
			for job := range daemonStartQueue {
				job()
			}
		}()
	})
	daemonStartQueue <- fn
}

// startDaemonInBackground starts+warms one daemon on the
// serial background queue, at most once per tool per build.
// The client must carry a nil logLine (see the file comment);
// classpath and kaptClasspath are the tool's warmup inputs,
// already resolved by the caller. Never blocks the build
// phase that enqueues it, never fails the build.
func (bc *BuildCommand) startDaemonInBackground(tool string, client *compilerDaemonClient, classpath []string, kaptClasspath string, retiring bool) {
	if retiring {
		if !bc.claimDaemonRetirementStart(tool) {
			return
		}
	} else if !bc.claimDaemonStart(tool) {
		return
	}
	// A build-triggered javac start runs the processor deep
	// warmup too (2026-12-16): it overlaps the language
	// compile, so the processor pass finds the processor
	// classes already loaded instead of paying their first
	// load itself (phone 2.256s for a 1-file processor pass;
	// sandbox first pass 863ms vs 329ms deep-warmed).
	// Processor-only, without the realistic pre-pass extra
	// ahead of it: that extra (783ms sandbox) is what a
	// short language compile leaves the processor pass
	// queueing behind. The extra yields before starting when
	// a real pass is already waiting
	// (YieldWarmupExtrasToRealRequests), so a Java build whose
	// pre-pass arrives immediately is not delayed behind it
	// either — the old reason deep warmup was
	// explicit-start-only.
	if tool == daemonToolJavac {
		client.processorOnlyWarmup = true
	}
	// Snapshot the stop epoch at queue time, like the detached
	// warmer's spawn-time snapshot: a stop issued while this
	// start sits in the serial queue (or runs) negates it
	// instead of being undone by it.
	client.startEpoch = client.readStopEpoch()
	client.startEpochSet = true
	bc.daemonStartsWG.Add(1)
	bc.enqueueDaemonStart(func() {
		defer bc.daemonStartsWG.Done()
		started, warm, err := client.start(classpath, kaptClasspath)
		if err != nil {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon background start did not warm it (%v) — builds compile cold until a later start succeeds", client.tool.Name, err))
			return
		}
		bc.lgr.Dbg(fmt.Sprintf("%s daemon background start: started=%v warm=%v", client.tool.Name, started, warm))
	})
}

// daemonBackgroundStarter builds the startBackground callback
// for an in-process tool's compile (javac): invoked only when
// the compile goes cold because the daemon is not warm, it
// resolves the background client's inputs (lazily, on the
// build goroutine, so a warm compile pays nothing) and queues
// the start. build returns the client and its warmup inputs,
// or ok=false when they cannot be resolved — then nothing
// starts and the cold compile simply runs, as before daemons
// existed.
func (bc *BuildCommand) daemonBackgroundStarter(tool string, build func() (client *compilerDaemonClient, classpath []string, kaptClasspath string, ok bool)) func(retiring bool) {
	return func(retiring bool) {
		client, classpath, kaptClasspath, ok := build()
		if !ok {
			return
		}
		bc.startDaemonInBackground(tool, client, classpath, kaptClasspath, retiring)
	}
}

// detachedDaemonStarter builds the startBackground callback
// for a language/R8/D8 compile: invoked only when the phase
// fell back cold (spawn failed, daemon did not answer) or
// the daemon retired on this compile — a detached warmer
// then warms a replacement after this build for the next
// one, without contending with the build still running.
func (bc *BuildCommand) detachedDaemonStarter(tool string) func(retiring bool) {
	return func(retiring bool) {
		bc.startDetachedDaemonWarmer(tool, retiring)
	}
}

// startDetachedDaemonWarmer spawns the detached post-build
// warmer for tool, at most once per tool per build (the
// retirement claim is separate): a detached `aixfy
// <tool>-daemon start` child that waits for this build's
// lock to release, then starts+warms the daemon. Best-effort:
// a spawn failure is a debug line and the next build spawns
// and serves through the daemon itself.
func (bc *BuildCommand) startDetachedDaemonWarmer(tool string, retiring bool) {
	if retiring {
		if !bc.claimDaemonRetirementStart(tool) {
			return
		}
	} else if !bc.claimDaemonStart(tool) {
		return
	}
	spawn := bc.daemonWarmerSpawner
	if spawn == nil {
		spawn = bc.spawnDetachedDaemonWarmer
	}
	if err := spawn(tool); err != nil {
		bc.lgr.Dbg(fmt.Sprintf("%s daemon post-build warmer did not spawn (%v) — the next build compiles cold and retries", tool, err))
	}
}

// spawnDetachedDaemonWarmer is the real detached-warmer spawn
// (tests inject daemonWarmerSpawner instead).
func (bc *BuildCommand) spawnDetachedDaemonWarmer(tool string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	lockPath := filepath.Join(bc.fs.DotAIXFYDir(), buildLockFileName)
	// Snapshot the stop epoch now, at spawn: a stop issued at
	// any point after this — before the warmer runs, while it
	// waits on the build lock, or while it starts — negates
	// the warmer instead of being undone by it.
	epoch := ""
	if toolStruct, ok := daemonToolStruct(tool); ok {
		epoch = newCompilerDaemonClient(toolStruct, bc.fs, nil, nil, false, "", 0, "").readStopEpoch()
	}
	cmd := detachedWarmerCommand(tool, exe, lockPath, epoch, bc.fs.Cwd, os.Environ())
	if err := cmd.Start(); err != nil {
		return err
	}
	// Detached: never wait on it. Release lets the child be
	// reaped by init instead of lingering as a zombie of a
	// long-lived parent process.
	return cmd.Process.Release()
}

// detachedWarmerCommand builds the warmer child command: this
// same binary's `<tool>-daemon start`, in the project dir
// (so its input resolution sees the project, like the app's
// prewarm), output discarded, detached from this process,
// told to wait for the build lock first and carrying the
// stop-epoch snapshot from spawn time (epoch may be "" —
// present-but-empty is the snapshot, see daemonStartEpochEnv;
// appended last so it wins over any inherited value).
func detachedWarmerCommand(tool, exe, lockPath, epoch, cwd string, env []string) *exec.Cmd {
	cmd := exec.Command(exe, tool+"-daemon", "start")
	cmd.Dir = cwd
	cmd.Env = utils.SanitizeTmpEnv(append(append([]string(nil), env...),
		daemonStartAfterBuildLockEnv+"="+lockPath,
		daemonStartEpochEnv+"="+epoch))
	cmd.Stdout = nil // /dev/null
	cmd.Stderr = nil
	cmd.SysProcAttr = daemonSysProcAttr()
	return cmd
}

// waitForBuildLockRelease blocks a `<tool>-daemon start`
// child until the build lock named by
// daemonStartAfterBuildLockEnv is released, so the detached
// post-build warmer never competes with the build that
// spawned it. No env var (manual/app start) means no wait.
// The wait is bounded: a lock whose owner is dead, or one
// still present after 15 minutes (a crashed build's stale
// lock, or back-to-back builds), no longer blocks the warm —
// the daemon start itself needs no build lock, and the
// cross-process daemon locks dedup concurrent warmers.
func waitForBuildLockRelease() {
	if delayMs, err := strconv.Atoi(os.Getenv(daemonStartDelayEnv)); err == nil && delayMs > 0 {
		if delayMs > 60000 {
			delayMs = 60000
		}
		time.Sleep(time.Duration(delayMs) * time.Millisecond)
	}
	lockPath := os.Getenv(daemonStartAfterBuildLockEnv)
	if lockPath == "" {
		return
	}
	deadline := time.Now().Add(15 * time.Minute)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(lockPath)
		if err != nil {
			return // released (or never existed)
		}
		// Owner pid is the lock file's first line; a dead
		// owner means the build crashed without releasing.
		if pidStr, _, _ := strings.Cut(string(raw), "\n"); pidStr != "" {
			if pid, err := strconv.Atoi(strings.TrimSpace(pidStr)); err == nil && pid > 0 && !daemonProcessAlive(pid) {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// backgroundDaemonClient is a daemon client safe for a
// background goroutine: nil logLine, debug through the
// mutex-guarded logger.
func (bc *BuildCommand) backgroundDaemonClient(tool compilerDaemonTool, javaMajor int, classpath []string) *compilerDaemonClient {
	jar := ""
	if len(classpath) > 0 {
		jar = classpath[0]
	}
	c := newCompilerDaemonClient(tool, bc.fs, nil, bc.lgr.Dbg, false, bc.javaExe(), javaMajor, jar)
	if len(classpath) > 1 {
		c.extraClasspath = append([]string(nil), classpath[1:]...)
	}
	return c
}

// prefetchDaemons spawns (only spawns — no warmup compile)
// the daemons this build will need, in-process and staggered
// language-first, so each phase finds its daemon JVM already
// listening and serves its compile as the daemon's first
// (see decideCompile). Spawn-only is the cheap half of a
// start: the daemon server main loads almost nothing before
// listening, so overlapping four JVM boots with the build's
// early phases costs little CPU, while the expensive compiler
// loading happens inside the phase that needs it — once, as
// real work, leaving the daemon warm. The old shape (detached
// post-build warmers running a duplicate warmup compile after
// the build) made the session's first build always cold and
// an immediate second build race the warmup JVMs; both are
// gone. A daemon already live (warm or warming) is left
// alone, a warmup-failure backoff is respected, and every
// failure is a debug line — the phase itself retries the
// spawn bounded, then compiles cold with a visible reason.
// Called from Run right after the fingerprint-skip decision,
// so a skipped build spawns nothing. Javac starts here as
// well (prefetchJavacDaemon): its trivial + processor-only
// deep warmup overlaps the sync/pre-compile phases and the
// language compile.
func (bc *BuildCommand) prefetchDaemons(cfg *config.Config, pgBuild, r8Build bool) {
	_, ktFiles, _, xtendFiles, err := listSourceFiles(bc.fs.SrcDir())
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Daemon prefetch skipped: cannot list sources: %v", err))
		return
	}
	hasXtend := len(xtendFiles) > 0 && cfg.Xtend
	hasKotlin := len(ktFiles) > 0
	// keepKotlin must reflect the sources, as in compile():
	// .kt sources flip it on even without a kotlin: key, and
	// that flip is what makes R8 run by default.
	runR8, _ := resolveShrinkers(cfg, pgBuild, r8Build, bc.keepKotlin || hasKotlin, func(string) {})
	tools := selectDaemonPrefetchTools(hasXtend, hasKotlin, runR8, bc.daemonToolEnabled)
	// Spawn order: language daemon first (its phase comes
	// first and its boot must never wait behind R8/D8), then
	// R8, then D8 — the order their phases run in. Javac's
	// warmup start follows below.
	var spawnOrder []string
	for _, want := range []string{daemonToolXtend, daemonToolKotlin, daemonToolR8, daemonToolD8} {
		for _, tool := range tools {
			if tool == want {
				spawnOrder = append(spawnOrder, tool)
			}
		}
	}
	if len(spawnOrder) == 0 {
		return
	}
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("Daemon prefetch skipped: cannot determine Java version: %v", err))
		return
	}
	hasLanguage := hasXtend || hasKotlin
	langSlot := 0
	for _, tool := range spawnOrder {
		client, ok := bc.prefetchDaemonClient(tool, javaMajor)
		if !ok {
			continue
		}
		if bc.daemonAlreadyLive(client) {
			continue
		}
		// Stagger the boots behind the language daemon: four
		// JVMs forking in the same instant spike CPU and RAM
		// on a phone, and only the language boot is urgent —
		// its compile is the long pole the R8/D8 boots must
		// not contend with (sandbox Xtend first build paid
		// ~0.9s for R8/D8 boots at 600ms stagger). R8/D8
		// phases come after the whole compile+merge, so
		// their boots can wait seconds and still be listening
		// long before their phase; a second language daemon
		// (mixed project) boots during the first compile.
		var delay time.Duration
		switch tool {
		case daemonToolXtend, daemonToolKotlin:
			delay = time.Duration(langSlot) * 600 * time.Millisecond
			langSlot++
		case daemonToolR8:
			if hasLanguage {
				delay = 2 * time.Second
			}
		case daemonToolD8:
			if hasLanguage {
				delay = 4 * time.Second
			} else if runR8 {
				delay = 600 * time.Millisecond
			}
		}
		if tool == daemonToolR8 || tool == daemonToolD8 {
			// Start AND warm (2026-12-18): spawn-only left the
			// shrink/dex phase paying the daemon's first-compile
			// class loading inside itself — on the phone that
			// was most of a 63.5s shrink and a 53.9s dex for
			// AdMob. The warmup shrink/dex overlaps the sync,
			// compile and merge phases instead, so the phase
			// finds a genuinely warm daemon. Language daemons
			// stay spawn-only: their phase is the compile
			// itself and a background warmup would queue in
			// front of it.
			androidJar, aerr := bc.lib.AndroidJarForConfig(cfg)
			if aerr != nil {
				bc.spawnDaemonOnlyInBackground(tool, client, delay)
				continue
			}
			bc.warmDaemonInBackground(tool, client, []string{androidJar}, delay)
			continue
		}
		bc.spawnDaemonOnlyInBackground(tool, client, delay)
	}
	// Javac starts here too (2026-12-16), not only in
	// compile(): its trivial + processor-only deep warmup
	// needs the sync check / pre-compile overlap as well as
	// the language compile to finish before the processor
	// pass arrives — starting in compile() left the warmup
	// still running when a short language compile ended, so
	// the processor extra always yielded and the first
	// processor pass paid the processor class load itself.
	// The claim dedups the later prefetchJavacDaemon calls.
	if bc.daemonToolEnabled(daemonToolJavac) {
		bc.prefetchJavacDaemon(nil)
	}
}

// daemonAlreadyLive reports whether the client's daemon is
// live and fingerprint-matching right now (warm or still
// warming), so prefetch spawns nothing for it. A warmup-
// failure backoff also counts as "leave it": the phase will
// compile cold with the backoff reason visible.
func (bc *BuildCommand) daemonAlreadyLive(client *compilerDaemonClient) bool {
	decision, _, _, _ := client.decideCompile(false)
	return decision == daemonUseWarm || decision == daemonUseLive || decision == daemonColdNotWarm
}

// spawnDaemonOnlyInBackground spawns one daemon JVM (no
// warmup compile) on its own goroutine after delay, at most
// once per tool per build. The client must carry a nil
// logLine (see the file comment). The stop-epoch snapshot is
// taken at queue time, like every queued start: a stop issued
// while this spawn waits negates it, and the build phase
// itself (the newest intent) re-spawns if it still needs the
// daemon. Never blocks the build, never fails it.
func (bc *BuildCommand) spawnDaemonOnlyInBackground(tool string, client *compilerDaemonClient, delay time.Duration) {
	if !bc.claimDaemonStart(tool) {
		return
	}
	client.startEpoch = client.readStopEpoch()
	client.startEpochSet = true
	bc.daemonStartsWG.Add(1)
	go func() {
		defer bc.daemonStartsWG.Done()
		if delay > 0 {
			time.Sleep(delay)
		}
		if client.stopEpochChanged() {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch spawn cancelled by a later stop", client.tool.Name))
			return
		}
		fp, err := client.fingerprint()
		if err != nil {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch spawn skipped: %v", client.tool.Name, err))
			return
		}
		started, err := client.ensureRunningWithin(fp, daemonBuildSpawnTimeout)
		if err != nil {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch spawn did not bring it up (%v) — the build phase retries, then compiles cold with the reason shown", client.tool.Name, err))
			return
		}
		bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch spawn: started=%v", client.tool.Name, started))
	}()
}

// warmDaemonInBackground starts+warms one daemon on its own
// goroutine after delay, at most once per tool per build.
// Same claim/epoch contract as spawnDaemonOnlyInBackground;
// the warmup compile overlaps the build's early phases so the
// shrink/dex phase does not pay first-compile class loading.
func (bc *BuildCommand) warmDaemonInBackground(tool string, client *compilerDaemonClient, classpath []string, delay time.Duration) {
	if !bc.claimDaemonStart(tool) {
		return
	}
	client.startEpoch = client.readStopEpoch()
	client.startEpochSet = true
	bc.daemonStartsWG.Add(1)
	go func() {
		defer bc.daemonStartsWG.Done()
		if delay > 0 {
			time.Sleep(delay)
		}
		if client.stopEpochChanged() {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch warm cancelled by a later stop", client.tool.Name))
			return
		}
		started, warm, err := client.start(classpath, "")
		if err != nil {
			bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch warm did not warm it (%v) — the build phase retries, then compiles cold with the reason shown", client.tool.Name, err))
			return
		}
		bc.lgr.Dbg(fmt.Sprintf("%s daemon prefetch warm: started=%v warm=%v", client.tool.Name, started, warm))
	}()
}

// prefetchDaemonClient builds the client the prefetch spawn and
// daemonAlreadyLive decide with. It MUST be the same client construction the
// build's compile path uses — same jars, same extraClasspath —
// or the fingerprint it computes can never match the running
// daemon's and every build spawned a warmer child to no-op.
// That was the R8 bug: this check hand-built the client with
// extraClasspath=[r8Jar] only, while newR8DaemonClient also
// appends tools/asm-9.11.1.jar + tools/strip-debug/ (the warm
// strip service), so the warm check always missed, every R8
// build spawned a detached warmer, and the wrong-list
// fingerprint overwrote fingerprint.json — forcing the strip
// decide to re-hash the 21 MB d8.jar as well. R8/D8 therefore
// go through newR8DaemonClient/newD8DaemonClient here, with
// the background semantics preserved (nil logLine, debug via
// the mutex-guarded logger, debug=false — exactly
// backgroundDaemonClient's contract; the fingerprint does not
// depend on any of those, but the client stays safe to use
// off the build goroutine).
func (bc *BuildCommand) prefetchDaemonClient(tool string, javaMajor int) (*compilerDaemonClient, bool) {
	switch tool {
	case daemonToolXtend:
		cp, err := bc.lib.AixfyXtendClasspath()
		if err != nil {
			return nil, false
		}
		return bc.backgroundDaemonClient(xtendDaemonTool, javaMajor, cp), true
	case daemonToolKotlin:
		cp, err := bc.lib.AixfycClasspath()
		if err != nil {
			return nil, false
		}
		return bc.backgroundDaemonClient(kotlinDaemonTool, javaMajor, cp), true
	case daemonToolR8, daemonToolD8:
		toolsJar, err := bc.lib.DaemonToolsJar()
		if err != nil {
			return nil, false
		}
		r8Jar, err := bc.lib.R8Jar()
		if err != nil {
			return nil, false
		}
		if tool == daemonToolD8 {
			return newD8DaemonClient(bc.fs, nil, bc.lgr.Dbg, false, bc.javaExe(), javaMajor, toolsJar, r8Jar), true
		}
		return newR8DaemonClient(bc.fs, nil, bc.lgr.Dbg, false, bc.javaExe(), javaMajor, toolsJar, r8Jar), true
	}
	return nil, false
}

// prefetchJavacDaemon starts the javac daemon in the
// background so the build's javac passes find it warm. The
// daemon is project-independent (per-request env sidecar —
// see javac_daemon.go), so the classpath argument is no
// longer needed for its identity; it stays for the call
// site's shape. Called from compile() right after the
// classpath is known, before the Xtend/Kotlin compile it
// overlaps. Best-effort: failures are debug lines.
func (bc *BuildCommand) prefetchJavacDaemon(_ []string) {
	if !javacDaemonEnabled(bc.noDaemon) {
		return
	}
	toolsJar, err := bc.lib.DaemonToolsJar()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("javac daemon prefetch skipped: %v", err))
		return
	}
	javaMajor, err := bc.getJavaMajorVersionE()
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("javac daemon prefetch skipped: cannot determine Java version: %v", err))
		return
	}
	client := newJavacDaemonClient(bc.fs, nil, bc.lgr.Dbg, false, bc.javaExe(), javaMajor, toolsJar)
	bc.startDaemonInBackground(daemonToolJavac, client, nil, "", false)
}

// spawnCreateDaemonWarmers arranges detached daemon warmers
// for a just-created project, so the author's first build —
// the complaint this round exists for — finds the language,
// javac, D8 and (for Kotlin/Xtend, whose templates force it)
// R8 daemons already warm instead of paying every cold JVM
// phase serially. Create itself stays instant: the children
// are detached `aixfy <tool>-daemon start` processes in the
// project dir, carrying the project's build-lock path, a
// stop-epoch snapshot and the grace delay (see
// daemonStartDelayEnv), so a build pressed immediately wins
// the lock and the warmers queue behind it exactly like the
// post-build warmers, while a build pressed after reading
// the scaffold finds warm daemons. This is daemon prewarm,
// not background building: nothing compiles the project, and
// every opt-out (daemon disable, AIXFY_NO_DAEMON, per-tool
// env) is respected through the same enablement checks the
// build's prefetch uses. Best-effort throughout: a spawn
// failure is a debug line and the first build simply compiles
// cold, as before.
func spawnCreateDaemonWarmers(fs *services.FileService, lgr *services.Logger, projectDir, lang string) {
	enabled := func(tool string) bool {
		switch tool {
		case daemonToolXtend:
			return xtendDaemonEnabled(false)
		case daemonToolKotlin:
			return kotlinDaemonEnabled(false)
		case daemonToolJavac:
			return javacDaemonEnabled(false)
		case daemonToolD8:
			return d8DaemonEnabled(false)
		case daemonToolR8:
			return r8DaemonEnabled(false)
		}
		return false
	}
	tools := createDaemonPrewarmTools(lang, enabled)
	if len(tools) == 0 {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		return
	}
	lockPath := filepath.Join(projectDir, ".AIXFY", buildLockFileName)
	// The language daemon warms ALONE first; the rest follow
	// after a real head start on every machine, phones
	// included (2026-12-16: parallel warmups measured Kotlin
	// 16s alone -> 44s with javac/R8/D8 competing, and the
	// language daemon is the one the first build phase waits
	// on — it finished last). R8/D8 are needed minutes later
	// in build order and javac overlaps the build itself, so
	// delaying them costs nothing and the expensive warmup
	// gets every core. Core count does not save a phone here:
	// its cores are slow and the JVMs are memory-bandwidth
	// bound, which is exactly how a 1-file Kotlin build sat
	// at "Still working (30s elapsed)" on device.
	for i, tool := range tools {
		epoch := ""
		if toolStruct, ok := daemonToolStruct(tool); ok {
			epoch = newCompilerDaemonClient(toolStruct, fs, nil, nil, false, "", 0, "").readStopEpoch()
		}
		cmd := detachedWarmerCommand(tool, exe, lockPath, epoch, projectDir, os.Environ())
		delayMs := createDaemonPrewarmDelayMs
		if i > 0 {
			delayMs += createDaemonLanguageHeadStartMs + (i-1)*3000
		}
		cmd.Env = append(cmd.Env, daemonStartDelayEnv+"="+strconv.Itoa(delayMs))
		if err := cmd.Start(); err != nil {
			lgr.Dbg(fmt.Sprintf("%s daemon create-time warmer did not spawn (%v) — the first build compiles cold and retries", tool, err))
			continue
		}
		_ = cmd.Process.Release()
	}
}

// createDaemonPrewarmTools picks the daemons a just-created
// project of lang will need on its first build: the language
// daemon, javac and D8 always, R8 only for Kotlin/Xtend
// (their templates force it — resolveShrinkers; the Java
// template ships R8 off, so an R8 warmer would be pure
// waste). Disabled tools are dropped by enabled.
func createDaemonPrewarmTools(lang string, enabled func(string) bool) []string {
	return selectDaemonPrefetchTools(lang == "xtend", lang == "kotlin", lang != "java", enabled)
}
