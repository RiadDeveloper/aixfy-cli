// Compiler daemon client — the generic warm-JVM compiler daemon.
//
// Several compilers (Kotlin's kotlinc, Xtend's engine, and later
// javac and D8) pay a fresh JVM plus compiler class loading on
// every build — seconds per build in the sandbox, ~3-4x that on
// the phone. Each tool gets its own daemon: one JVM per tool,
// kept hot across builds, serving COMPILE requests over a
// loopback TCP socket and running each compile in-process through
// the exact same code the cold path runs, with the exact same
// args file — so a daemon compile and a cold compile produce
// byte-identical output.
//
// One daemon per tool, never one shared JVM: the tool jars are
// fat jars that bundle conflicting copies of the same classes
// (both the Kotlin compiler jar and the Xtend fat jar carry
// kotlin-stdlib 2.4.21; the Xtend jar adds its own Guava/Guice),
// so a shared classpath would resolve same-named classes
// first-wins across two jars — unprovable and a regression risk
// to whichever daemon was proven first. A separate process keeps
// each tool's classpath exactly as its cold spawn (the same
// single fat jar), so warm-vs-cold can only differ by JVM reuse
// — which the pin checks prove. The cost is one more resident
// JVM per tool in use, and every daemon exits by itself after
// 1800s idle, so none outstays its welcome.
//
// The protocol is one per tool, identical for all of them (v1,
// one TCP connection per request, all lines LF):
//
//	Client -> daemon:
//	  COMPILE
//	  ARGS <absolute path of the args file>
//	  TOKEN <fresh per-request token, minted by the CLI>
//	  VERBOSE <0|1>
//	  END
//	or:
//	  STOP
//	  TOKEN <fresh per-request token>
//	  END
//
//	Daemon -> client:
//	  STARTED\n                      (COMPILE only: the compile
//	                                  has begun — see below)
//	  EXIT <code> <outputByteCount>[ retiring]\n<raw output bytes>
//	or:
//	  ERROR <message>\n
//
// STARTED separates queue wait from compile time: the accept
// loop is single-threaded, so a request can sit in the backlog
// behind another build's compile, and that wait must not eat
// this compile's deadline. The client allows one budget of
// queue wait for STARTED, then a fresh budget for the reply.
// "retiring" on EXIT means this compile reached the daemon's
// compile/lifetime cap: the daemon deletes its state file
// before replying and exits after, and the client starts a
// replacement in the background so the next build is warm
// instead of paying a guaranteed cold build at every cap.
//
// Fail-safe by design: every daemon failure (not running, wrong
// fingerprint, bad token, transport error, ERROR response) falls
// back to the cold spawn. Only a real compile failure (EXIT
// non-zero) is returned as an error — it must NOT be retried
// cold, it would only print the same errors twice.
//
// Enablement: on by default everywhere (desktop and Android)
// since 2026-12-14 — the user delegated the desktop default
// ("do whatever will be better") and warm daemons are what make
// repeat builds fast. Opt-outs, highest first: --no-daemon,
// AIXFY_NO_DAEMON=1, per-tool env (<TOOL>_DAEMON=0, e.g.
// AIXFY_KOTLIN_DAEMON — the env var wins over the config in
// both directions), and the persistent per-user choice
// (`aixfy daemon disable`, daemon_config.go). No config file
// means the default: on.
//
// The daemon serves any project: every compile input arrives in
// the args file, so the daemon JVM needs no per-project
// environment — it is spawned with the CLI's own environment
// plus the startup token only. A stale per-project value must
// never leak in.
//
// A tool plugs in through compilerDaemonTool: its display name,
// state dir, env var, token jar-id, daemon main class, the
// extra JVM args its spawn needs, how its temp dir is resolved,
// and how its warmup compile is built. Adding a tool (javac,
// D8) is a tool value plus a small server main in that tool's
// jar — the client, protocol, lifecycle and tests are shared.
package commands

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// daemonIdleSeconds / daemonMaxCompiles / daemonMaxLifetimeSec
// are the daemon's own stray guards (its --idle-seconds etc.): a
// daemon that hears nothing for this long exits by itself, so it
// can never outstay its welcome holding phone RAM. The client
// passes them explicitly so a default change on either side
// cannot silently drift apart. Idle is 30 minutes (raised from
// 10 on 2026-12-15, the phone always-cold report): a real
// edit-build-fix-build loop is minutes apart, and even 600s
// meant the daemon died between builds in real use — reading
// docs, fixing a block, answering a message — so the warm path
// rarely paid. The app stops every daemon on exit/trim anyway,
// and a desktop daemon holding RAM for 30 idle minutes is the
// price of the next build being warm; `aixfy daemon disable`
// is the opt-out. The 50-compile / 2-hour lifetime caps still
// bound the total residency (warmup compiles count toward the
// compile cap; at 50 that is 2 of 50, not 2 of 25), and a
// retiring daemon's replacement warms in the background while
// the next build queues behind that warmup or spawn-serves —
// never a guaranteed cold build at the cap.
const (
	daemonIdleSeconds    = 1800
	daemonMaxCompiles    = 50
	daemonMaxLifetimeSec = 7200
)

// daemonDialTimeout bounds the connect to a daemon that is
// listed but not answering (a wedged JVM, a stale port).
// daemonCompileTimeoutWarm bounds one compile served by an
// already-running daemon; daemonCompileTimeoutFirst bounds the
// first compile after the daemon was (re)started, when the JVM
// is still loading the compiler. A compile that answers nothing
// within its budget is treated as a wedged daemon: the client
// kills it and falls back to a cold compile instead of hanging
// — a wedged daemon's listening socket still accepts TCP, so a
// longer wait (or a retry of the same daemon) would only repeat
// it. The budgets are vars, not consts, so tests can lower them.
// Values: sandbox cold kotlinc 18.7–20.5s / warm 3.57s, cold
// Xtend ~4.5s / warm ~1s; phone ~3–4x slower, so a legitimate
// first compile is ~60–90s; 3–5 min gives ~3x headroom, and a
// false trip only costs a cold compile (the build still
// completes), never a failure.
var (
	daemonDialTimeout = 10 * time.Second
	// daemonCompileTimeoutWarm is the default warm-compile
	// budget; tools with legitimately longer warm work carry
	// their own (compilerDaemonTool.WarmCompileTimeout — R8
	// shrinking a big project on the phone is minutes, and a
	// 3-minute deadline killed it and paid a cold shrink on
	// top). Queue wait behind another compile is excluded
	// either way (the STARTED line, above).
	daemonCompileTimeoutWarm  = 3 * time.Minute
	daemonCompileTimeoutFirst = 5 * time.Minute
	daemonStartTimeout        = 60 * time.Second
	// daemonBuildSpawnTimeout bounds how long a build phase
	// waits for a daemon JVM it spawned itself to start
	// listening before falling back to a cold compile (the JVM
	// is left booting; the next build attaches to it). A daemon
	// server main loads almost nothing before listening, so
	// 30s is generous even on a slow phone, and it caps the
	// worst case the old 60s start wait plus a cold compile
	// could stack up inside one phase.
	daemonBuildSpawnTimeout = 30 * time.Second
	// daemonStopTimeout bounds one `*-daemon stop`: the STOP
	// request queues in the daemon's single-threaded accept loop
	// behind any compile/warmup already running, so stop waits
	// for that work instead of timing out at the 10s dial budget
	// and deleting the state file under a live daemon (which
	// orphaned it — nothing could reach it to stop it later).
	// 120s covers a phone warmup/first compile; a daemon still
	// busy after that keeps its state file and stop reports the
	// failure, so a later stop can still reach it. The Android
	// app caps one stop CLI run at 150s (STOP_TIMEOUT_MS in
	// DaemonPrewarm.java) — keep that above this budget, or the
	// app kills a stop the CLI would have completed.
	daemonStopTimeout = 120 * time.Second
)

// Reply caps: a wedged or corrupt daemon must not OOM or hang
// the CLI. The header (EXIT/ERROR line) is a few dozen bytes in
// honest use; 4 KiB is generous. Captured compiler output is
// diagnostics — even a huge failing build prints far under
// 64 MiB. Breaching either cap is a daemon failure: the client
// falls back to a cold compile, exactly like an ERROR reply.
const (
	daemonReplyHeaderCap = 4096
	daemonReplyOutputCap = 64 << 20
)

// daemonCompileTimeoutError reports a COMPILE request that got no
// reply within its deadline: the daemon is wedged (or far slower
// than any legitimate compile), and retrying the same daemon
// would only repeat the wait — compile() must kill it and fall
// back to a cold compile instead.
type daemonCompileTimeoutError struct {
	tool    string
	timeout time.Duration
	cause   error
}

func (e *daemonCompileTimeoutError) Error() string {
	return fmt.Sprintf("%s daemon did not answer the compile request within %s", e.tool, e.timeout)
}

func (e *daemonCompileTimeoutError) Unwrap() error { return e.cause }

// isTimeoutError reports whether err is a network timeout (a
// connection deadline firing, not a refusal or reset).
func isTimeoutError(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// compilerDaemonTool is one tool's plug into the generic daemon
// client. Name is the display name ("Kotlin", "Xtend") used in
// log and error text; DirName is the state dir under
// <toolRoot>/temp/ ("kotlin-daemon", "xtend-daemon"); EnvVar is
// the per-tool env var ("AIXFY_KOTLIN_DAEMON"); TokenJarID is the
// jarsecurity jar-id the per-request tokens are minted for;
// MainClass is the daemon server's main class inside JarPath.
// SpawnExtraArgs are the extra JVM args the daemon spawn needs
// beyond the shared ones (the TieredStopAtLevel=1 JIT cap on
// every daemon — measured, see daemonJITCapArgs — plus Kotlin's
// --add-opens). TempDir resolves the temp dir the daemon
// JVM may write into (pinned, never the JVM default — see
// compilerTempDir). WarmupArgs builds the tool's warmup compile
// (a trivial source + args file under the daemon's warmup dir)
// and returns the args file path; Classpath is what start() was
// given (the warmup compile's classpath) and KaptClasspath its
// second argument (only Kotlin uses it). Every daemon is
// project-independent — the javac daemon carries its
// per-project processor env per request (see javac_daemon.go)
// — so the fingerprint is jars + Java + spawn args only.
type compilerDaemonTool struct {
	Name       string
	DirName    string
	EnvVar     string
	TokenJarID string
	MainClass  string
	// WarmCompileTimeout is this tool's warm-compile budget
	// (queue wait excluded); zero means
	// daemonCompileTimeoutWarm.
	WarmCompileTimeout time.Duration
	SpawnExtraArgs     func(javaMajor int) []string
	TempDir            func(fs *services.FileService) (string, error)
	WarmupArgs         func(c *compilerDaemonClient, classpath []string, kaptClasspath string) (string, error)
	// WarmupExtraArgs optionally builds extra warmup requests
	// sent after the main warmup compile and after the warm
	// marker lands (see warmup): the R8 daemon preloads its ASM
	// strip service, and the Kotlin/Xtend (and, on an explicit
	// start, javac) daemons compile a realistic component
	// against the full runtime classpath, so the first real
	// compile does not pay classpath indexing + component
	// hierarchy loading inside a build. Extra failures never
	// fail the warmup: the main compile is what warmth means.
	WarmupExtraArgs func(c *compilerDaemonClient, classpath []string, kaptClasspath string) ([]string, error)
	// YieldWarmupExtrasToRealRequests makes the warmup extras
	// queue-jumpable: a real build request records a pending
	// marker (markRealRequestPending) before it queues in the
	// daemon, and the warmup checks it before sending each
	// extra, abandoning the remaining extras when a real
	// request is waiting. Only javac sets it: its deep extras
	// (realistic pre-pass + processor skeleton pass) now also
	// run on a build-triggered start, overlapped with the
	// language compile, and a processor pass that arrives
	// mid-warmup must never wait behind extras it could have
	// beaten by loading the processor classes itself. The one
	// extra already running when the request arrives is the
	// bound, like every other tool's preload.
	YieldWarmupExtrasToRealRequests bool
}

// compilerDaemonEnabled reports whether builds may use this
// tool's warm daemon. noDaemon is the --no-daemon flag: it wins
// over everything.
func compilerDaemonEnabled(tool compilerDaemonTool, noDaemon bool) bool {
	if noDaemon {
		return false
	}
	if v, ok := os.LookupEnv("AIXFY_NO_DAEMON"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return false
		}
	}
	if v, ok := os.LookupEnv(tool.EnvVar); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	}
	// Persistent per-user choice (`aixfy daemon
	// enable|disable`): an explicit disable turns every tool
	// off, an explicit enable turns every tool on. No config
	// (or a corrupt one) means the default below.
	if enabled, set := daemonConfigState(); set {
		return enabled
	}
	// Default: on, desktop and Android alike.
	return true
}

// compilerDaemonState is the daemon's state file (written by the
// daemon itself after it binds its socket): the port to talk to,
// its pid, the fingerprint of the compiler jar + Java it was
// started with, and when it started. Nonce is the random value the
// starting client passed (--nonce): a client waits for a state
// file carrying its own nonce, so a stale file from a crashed
// daemon (same fingerprint, dead port) can never be mistaken for
// this start's readiness.
type compilerDaemonState struct {
	Version     int    `json:"version"`
	Port        int    `json:"port"`
	PID         int64  `json:"pid"`
	Fingerprint string `json:"fingerprint"`
	StartedUnix int64  `json:"startedUnix"`
	Nonce       string `json:"nonce"`
}

// compilerDaemonClient owns the client side of one daemon: where
// its state lives and which compiler jar + Java it must match.
// logLine and dbg may be nil (the stop/status commands pass nil
// — they never feed compiler output); javaExe/javaMajor/jarPath
// may be empty/zero there too, and only the fingerprint
// comparison then reports "unknown".
// extraClasspath holds jars that ride on the daemon's -cp after
// jarPath and in the fingerprint (the D8 daemon: d8.jar after
// the daemon-tools jar).
type compilerDaemonClient struct {
	tool      compilerDaemonTool
	fs        *services.FileService
	logLine   func(string)
	dbg       func(string)
	debug     bool
	javaExe   string
	javaMajor int
	jarPath   string
	// dirOverride, when set, replaces dir() (tests point the
	// daemon state at a temp dir instead of the shared install
	// temp dir / OS temp dir).
	dirOverride string
	// extraClasspath is set by the tool's constructor (d8);
	// empty means "none".
	extraClasspath []string
	// deepWarmup asks start() for the realistic extra warmup
	// compile where the tool gates it (javac — see
	// javacDaemonWarmupExtraArgs). Set by the `<tool>-daemon
	// start` command (the app's prewarm, a manual start, the
	// detached warmer) and by a build's in-process javac
	// background starter (startDaemonInBackground), whose
	// extras overlap the language compile and yield to a
	// waiting real pass.
	deepWarmup bool
	// processorOnlyWarmup is the build-triggered javac start's
	// deep shape: only the processor skeleton extra, without
	// the realistic pre-pass extra ahead of it (783ms sandbox
	// the processor pass then queues behind when the language
	// compile is short — measured processor pass 863ms ->
	// 1.551s). The processor extra alone (581ms sandbox) is
	// the queue bound, and it yields before starting when a
	// real pass is already waiting. Set by
	// startDaemonInBackground for javac; explicit starts keep
	// the full deepWarmup (realistic + processor), which also
	// warms the Java pre-pass shape.
	processorOnlyWarmup bool
	// startEpoch/startEpochSet carry the stop-epoch snapshot
	// for a QUEUED background start (the detached post-build
	// warmer, a build's in-process starter): the epoch value
	// when the start was queued. stop() bumps the epoch, so a
	// queued start that finds it changed was negated by a stop
	// issued after it was queued and must not resurrect the
	// daemon (see bumpStopEpoch). Unset for an explicit start
	// (manual / app prewarm): that start is the newest intent
	// and always proceeds.
	startEpoch    string
	startEpochSet bool
	// notice, when set, receives one user-visible line when a
	// build phase starts a daemon, queues behind its warmup, or
	// falls back to a cold compile — the reason a phase is slow
	// must be in the build log, not only in the debug log. Set
	// by the build's try*DaemonCompile wrappers (bc.lgr.Info);
	// nil for background/status clients, which stay silent.
	notice func(string)
	// coldReason is the last requestWarm cold-fallback reason
	// ("" when the daemon served). Tests and callers read it;
	// the notice line already carried it to the user.
	coldReason string
}

func newCompilerDaemonClient(tool compilerDaemonTool, fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, jarPath string) *compilerDaemonClient {
	return &compilerDaemonClient{tool: tool, fs: fs, logLine: logLine, dbg: dbg, debug: debug, javaExe: javaExe, javaMajor: javaMajor, jarPath: jarPath}
}

func (c *compilerDaemonClient) debugf(format string, args ...interface{}) {
	if c.dbg != nil {
		c.dbg(fmt.Sprintf(format, args...))
	}
}

// daemonTmpCounter makes tmp-file names unique within this
// process: build-time prefetch starts daemons from goroutines,
// and two writers in one process (a prefetch and a compile's
// fingerprint check for the same tool) must not share a tmp
// path — one could rename the other's half-written file.
var daemonTmpCounter atomic.Uint64

func daemonTmpSuffix() string {
	return strconv.Itoa(os.Getpid()) + "." + strconv.FormatUint(daemonTmpCounter.Add(1), 10)
}

// dir is where the daemon state file and log live: temp/
// under the install's tool root, so one install has one daemon
// per tool and a reinstall starts fresh. When no tool root
// resolves (a bare checkout with no tool tree), the OS temp dir
// is the fallback.
func (c *compilerDaemonClient) dir() string {
	if c.dirOverride != "" {
		return c.dirOverride
	}
	if root, ok := c.fs.ResolveLibPath(); ok && root != "" {
		return filepath.Join(root, "temp", c.tool.DirName)
	}
	return filepath.Join(os.TempDir(), "aixfy-"+c.tool.DirName)
}

func (c *compilerDaemonClient) stateFile() string {
	return filepath.Join(c.dir(), "daemon.json")
}

func (c *compilerDaemonClient) logFile() string {
	return filepath.Join(c.dir(), "daemon.log")
}

// compilerDaemonLogPath is the daemon log's path for a
// FileService (used in error messages when no client exists
// yet): the same dir() resolution as the client, without needing
// a client.
func compilerDaemonLogPath(tool compilerDaemonTool, fs *services.FileService) string {
	return newCompilerDaemonClient(tool, fs, nil, nil, false, "", 0, "").logFile()
}

// fingerprintJars is every jar the daemon runs: jarPath first,
// then extraClasspath (the D8 daemon's d8.jar). The spawn -cp
// and the fingerprint hash use this order.
func (c *compilerDaemonClient) fingerprintJars() []string {
	jars := make([]string, 0, len(c.extraClasspath)+1)
	jars = append(jars, c.jarPath)
	jars = append(jars, c.extraClasspath...)
	return jars
}

// daemonJITCapArgs is the SpawnExtraArgs for daemons whose warm
// requests measured faster with the JIT capped at C1
// (-XX:TieredStopAtLevel=1, fastJVMArgs — the same cap every
// cold compiler spawn gets). The original daemon design left
// warm JVMs full-tiered on the theory that C2 pays back over a
// daemon's life; T3 measured the opposite for Kotlin (C2
// compiler threads steal cores from short compiles, ~1.5-2x
// slower per warm request, no crossover inside the compile
// cap), and the T7 A/B/A (same box, daemons restarted per leg,
// steady builds) measured the same for the other three:
// XtendTest warm phases full-tiered -> capped: xtend ~405ms ->
// ~210ms, javac pre-pass ~695ms -> ~195ms, processor pass
// ~795ms -> ~340ms, dex ~330ms -> ~150ms; AdMob: dex
// 7.9-9.3s -> 3.9-4.2s, javac pre-pass 3.4-4.4s -> 0.55-0.80s,
// processor pass 2.4-4.7s -> 0.84-0.88s. The C2 threads were
// not just failing to pay back — on this 1.5-CPU sandbox they
// were the single biggest cost in every warm request. Output
// bytes are identical either way — the cold paths have always
// run capped.
func daemonJITCapArgs(javaMajor int) []string {
	return fastJVMArgs()
}

// spawnArgsKey identifies the daemon's extra JVM spawn args
// (SpawnExtraArgs): a short hash, "" when the tool spawns with
// none. It rides in the fingerprint (T7) so a binary that
// changes how the daemon JVM is spawned — the JIT cap added to
// the xtend/javac/d8 daemons — restarts a daemon the previous
// binary started instead of reusing it with the old JVM flags
// until its idle timeout.
func (c *compilerDaemonClient) spawnArgsKey() string {
	if c.tool.SpawnExtraArgs == nil {
		return ""
	}
	args := c.tool.SpawnExtraArgs(c.javaMajor)
	if len(args) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	return hex.EncodeToString(sum[:])[:16]
}

// fingerprint identifies the exact compiler the daemon runs: the
// SHA-256 of every tool jar (in fingerprintJars order) plus the
// Java major version, plus the spawn-args key when the tool
// spawns with extra JVM args. A rebuilt jar, a JDK change or a
// spawn-args change restarts the daemon — a stale daemon can
// never serve a build with mismatched compiler jars. The hash
// is cached in the daemon dir (fingerprint.json), keyed by each
// jar's path + size + mtime + Java major + spawn-args key:
// the jars are tool files that only change on upgrade, so
// re-hashing ~27-70 MB on every build (measured ~0.2s warm /
// ~0.5s cold cache in the sandbox, seconds on phone flash) is
// pure waste. A cache miss — or a corrupt/unreadable cache file
// — just re-hashes; a failed cache write is ignored, never a
// build failure. Same documented residual hole as the
// fingerprint/jar-scan caches: a jar whose content changes with
// preserved size+mtime is missed — but the jar is replaced by
// upgrade (new mtime), never edited in place.
func (c *compilerDaemonClient) fingerprint() (string, error) {
	if c.jarPath == "" {
		return "", fmt.Errorf("no %s compiler jar known", c.tool.Name)
	}
	jars := c.fingerprintJars()
	stats := make([]compilerDaemonFingerprintJar, 0, len(jars))
	allStatted := true
	for _, jar := range jars {
		jarStats, statErr := fingerprintPathStats(jar)
		if statErr != nil {
			allStatted = false
			break
		}
		stats = append(stats, jarStats...)
	}
	spawnKey := c.spawnArgsKey()
	if allStatted {
		if fp, ok := c.readFingerprintCache(stats, c.javaMajor, spawnKey); ok {
			return fp, nil
		}
	}
	var digests []string
	for _, jar := range jars {
		digest, err := fingerprintPathDigest(jar)
		if err != nil {
			return "", fmt.Errorf("cannot hash the %s compiler jar for the daemon fingerprint: %w", c.tool.Name, err)
		}
		digests = append(digests, digest)
	}
	fp := strings.Join(digests, "+") + "/java" + strconv.Itoa(c.javaMajor)
	if spawnKey != "" {
		fp += "/spawn:" + spawnKey
	}
	if allStatted {
		c.writeFingerprintCache(stats, c.javaMajor, spawnKey, fp)
	}
	return fp, nil
}

// fingerprintPathStats is the fingerprint-cache identity of one
// classpath entry: the file itself, or — for a directory entry
// (the R8 daemon's tools/strip-debug/ class dir, which rides the
// -cp as a directory) — every file under it, sorted, so a changed
// class file invalidates the cached fingerprint exactly like a
// changed jar. A directory's own size/mtime would not: replacing
// a class file need not move either.
func fingerprintPathStats(path string) ([]compilerDaemonFingerprintJar, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return []compilerDaemonFingerprintJar{{JarPath: path, Size: info.Size(), MtimeNanos: info.ModTime().UnixNano()}}, nil
	}
	var stats []compilerDaemonFingerprintJar
	err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		stats = append(stats, compilerDaemonFingerprintJar{JarPath: p, Size: fi.Size(), MtimeNanos: fi.ModTime().UnixNano()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(stats, func(i, j int) bool { return stats[i].JarPath < stats[j].JarPath })
	return stats, nil
}

// fingerprintPathDigest hashes one classpath entry for the daemon
// fingerprint: a file's bytes, or a directory's sorted
// (relative path, file hash) pairs — so renaming or replacing a
// class file inside tools/strip-debug/ restarts the R8 daemon
// instead of letting it serve strips with stale bytecode.
func fingerprintPathDigest(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	hashFile := func(p string) (string, error) {
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	if !info.IsDir() {
		return hashFile(path)
	}
	var files []string
	err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, p := range files {
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return "", err
		}
		digest, err := hashFile(p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s:%s\n", filepath.ToSlash(rel), digest)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// compilerDaemonFingerprintJar is one jar in the fingerprint
// cache: its identity is path + size + mtime, as for every
// other hash cache in the build.
type compilerDaemonFingerprintJar struct {
	JarPath    string `json:"jarPath"`
	Size       int64  `json:"size"`
	MtimeNanos int64  `json:"mtimeNanos"`
}

// compilerDaemonFingerprintCache is the on-disk fingerprint memo
// (see fingerprint): one entry, beside the daemon state file.
// Jars is the multi-jar shape (T4); the bare JarPath/Size/
// MtimeNanos fields are the legacy single-jar shape, still read
// so a pre-T4 cache file is honoured instead of re-hashing.
type compilerDaemonFingerprintCache struct {
	Jars        []compilerDaemonFingerprintJar `json:"jars,omitempty"`
	JarPath     string                         `json:"jarPath,omitempty"`
	Size        int64                          `json:"size,omitempty"`
	MtimeNanos  int64                          `json:"mtimeNanos,omitempty"`
	JavaMajor   int                            `json:"javaMajor"`
	SpawnArgs   string                         `json:"spawnArgs,omitempty"`
	Fingerprint string                         `json:"fingerprint"`
}

func (c *compilerDaemonClient) fingerprintCacheFile() string {
	return filepath.Join(c.dir(), "fingerprint.json")
}

func (c *compilerDaemonClient) readFingerprintCache(jars []compilerDaemonFingerprintJar, javaMajor int, spawnKey string) (string, bool) {
	raw, err := os.ReadFile(c.fingerprintCacheFile())
	if err != nil {
		return "", false
	}
	var cache compilerDaemonFingerprintCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return "", false
	}
	if cache.JavaMajor != javaMajor || cache.SpawnArgs != spawnKey || cache.Fingerprint == "" {
		return "", false
	}
	cached := cache.Jars
	if len(cached) == 0 {
		// Legacy single-jar cache file: the one entry lives in
		// the bare fields.
		if cache.JarPath == "" {
			return "", false
		}
		cached = []compilerDaemonFingerprintJar{{JarPath: cache.JarPath, Size: cache.Size, MtimeNanos: cache.MtimeNanos}}
	}
	if len(cached) != len(jars) {
		return "", false
	}
	for i := range jars {
		if cached[i] != jars[i] {
			return "", false
		}
	}
	return cache.Fingerprint, true
}

func (c *compilerDaemonClient) writeFingerprintCache(jars []compilerDaemonFingerprintJar, javaMajor int, spawnKey, fp string) {
	cache := compilerDaemonFingerprintCache{
		Jars:        jars,
		JavaMajor:   javaMajor,
		SpawnArgs:   spawnKey,
		Fingerprint: fp,
	}
	raw, err := json.Marshal(cache)
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return
	}
	// Unique tmp name (daemonTmpSuffix): concurrent starters —
	// other processes, or prefetch goroutines in this one —
	// both write this cache before either takes the start
	// lock, and a shared tmp name lets one rename the other's
	// half-written file.
	tmp := c.fingerprintCacheFile() + ".tmp." + daemonTmpSuffix()
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.fingerprintCacheFile())
}

func (c *compilerDaemonClient) readState() (*compilerDaemonState, error) {
	raw, err := os.ReadFile(c.stateFile())
	if err != nil {
		return nil, err
	}
	var st compilerDaemonState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("the %s daemon state file %s is corrupt: %w", c.tool.Name, c.stateFile(), err)
	}
	if st.Version != 1 || st.Port <= 0 {
		return nil, fmt.Errorf("the %s daemon state file %s is corrupt: unsupported version %d / port %d", c.tool.Name, c.stateFile(), st.Version, st.Port)
	}
	return &st, nil
}

// daemonCompileDecision is the serve-through-daemon policy
// outcome for one compile (see compile). The policy changed
// 2026-12-15 after the phone report that every 1-file Kotlin
// build took 18s+ and a 1-file Xtend build 38s: the old
// cold-if-not-warm policy made the session's first build always
// cold, then warmed the daemons in a detached post-build child,
// so an immediate second build raced those warmup JVMs and was
// slower still (sandbox Kotlin edit rebuild 28.9s racing the
// warmer vs 19.0s cold alone; Xtend 4.7s with no daemon label).
// Warmth only arrived after an idle pause the author may never
// take. Now a pressed Build uses the daemon whenever physically
// possible:
//
//   - warm daemon: serve (as before);
//   - live but not warm (just spawned by this build's prefetch,
//     or another process's warmup still running in it): serve —
//     the compile queues behind at most that one warmup in the
//     single-threaded accept loop, which measured about the
//     same as a cold compile alone and far better than a cold
//     compile racing the warmup JVM for CPU;
//   - no live daemon: spawn it now (bounded by
//     daemonBuildSpawnTimeout; this build's prefetch usually
//     already spawned it overlapped with earlier phases) and
//     serve this compile as its first, so the compiler loading
//     the phase pays anyway leaves a warm daemon behind instead
//     of a duplicate warmup compile racing the next build.
//     First-daemon measured within noise of cold for every tool
//     (2026-12-13: Xtend cold 3.6-3.9s vs first-daemon 3.6s,
//     Kotlin cold 15.4-15.9s vs 15.7s, javac/D8 within noise),
//     plus the JVM boot the prefetch overlap hides;
//   - cold only when the daemon cannot serve: fingerprint
//     unavailable, warmup-failure backoff in force, spawn
//     failed/timed out, or the daemon did not answer. Every
//     cold fallback carries a user-visible reason (notice), so
//     a slow phase always explains itself in the build log.
type daemonCompileDecision int

const (
	// daemonUseWarm: a live, fingerprint-matching daemon has
	// already served a compile (warm marker matches).
	daemonUseWarm daemonCompileDecision = iota
	// daemonUseLive: a live, fingerprint-matching daemon that
	// has not served a compile yet — serve this compile as
	// its first (or queued behind its in-flight warmup).
	daemonUseLive
	// daemonSpawnAndServe: no live matching daemon — spawn
	// one (bounded) and serve this compile through it.
	daemonSpawnAndServe
	// daemonColdNotWarm: compile cold now. For a build phase
	// this means the warmup-failure backoff is in force; for
	// the warm-only strip service it also covers "not warm
	// and a warmup is in flight" (queueing a strip behind a
	// warmup shrink loses to its cold spawn).
	daemonColdNotWarm
	// daemonColdUnavailable: the daemon cannot even be
	// fingerprinted (compiler jar unknown) — a spawn would
	// fail the same way, so none is attempted.
	daemonColdUnavailable
)

// warmupInFlight reports whether another process's warmup
// compile is running in this daemon right now (warmup.lock
// held by a live owner). A stale lock from a crashed starter
// does not count.
func (c *compilerDaemonClient) warmupInFlight() bool {
	path := filepath.Join(c.dir(), "warmup.lock")
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var owner daemonLockOwner
	if err := json.Unmarshal(raw, &owner); err != nil || owner.PID <= 0 {
		// Unparseable and brand new: a starter between create
		// and write. Older than that, it is abandoned.
		if info, statErr := os.Stat(path); statErr == nil {
			return time.Since(info.ModTime()) < 5*time.Second
		}
		return false
	}
	return owner.PID == os.Getpid() || daemonProcessAlive(owner.PID)
}

// decideCompile applies the serve-through-daemon policy: it
// reports the daemon to use (or to spawn), the fingerprint the
// spawn must match, and — for a cold decision — the
// user-visible reason. warmOnly is the strip service's shape:
// it never spawns a daemon just to strip, and it does not
// queue behind an in-flight warmup, but a live daemon with no
// warmup running serves the strip as its first request (the
// shrink right after then finds the JVM up). The liveness dial
// is short: a live daemon answers the listen backlog at once
// even while busy, and a port that does not answer in 300ms
// is a dead daemon to replace, not one to queue on.
func (c *compilerDaemonClient) decideCompile(warmOnly bool) (daemonCompileDecision, *compilerDaemonState, string, string) {
	fp, err := c.fingerprint()
	if err != nil {
		c.debugf("%s daemon unavailable: %v", c.tool.Name, err)
		return daemonColdUnavailable, nil, "", fmt.Sprintf("%s daemon unavailable (%v) — running directly this time", c.tool.Name, err)
	}
	if st, err := c.readState(); err == nil {
		if st.Fingerprint != fp {
			c.debugf("%s daemon fingerprint changed (compiler jar, JDK or environment updated) — restarting it for this build", c.tool.Name)
		} else if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), 300*time.Millisecond); err == nil {
			conn.Close()
			if c.isWarm(st) {
				return daemonUseWarm, st, fp, ""
			}
			if warmOnly && c.warmupInFlight() {
				return daemonColdNotWarm, nil, fp, fmt.Sprintf("%s daemon is still warming up — running directly this time", c.tool.Name)
			}
			// A warmup that keeps failing backs off background
			// starts; a build phase must not route its compile
			// through a daemon whose warmup just proved broken
			// either — the failure would surface as a compile
			// error with no cold retry. Compile cold, say why,
			// and let the backoff expire (or an explicit start
			// retry at once). The strip service is exempt: its
			// failure already falls back cold by design.
			if !warmOnly {
				if remaining := c.warmupBackoffRemaining(fp, time.Now()); remaining > 0 {
					return daemonColdNotWarm, nil, fp, c.warmupBackoffReason(remaining)
				}
			}
			return daemonUseLive, st, fp, ""
		} else {
			c.debugf("%s daemon recorded on port %d is not answering (%v) — restarting it for this build", c.tool.Name, st.Port, err)
		}
	}
	if warmOnly {
		return daemonColdNotWarm, nil, fp, fmt.Sprintf("%s daemon is not running — running directly this time", c.tool.Name)
	}
	if remaining := c.warmupBackoffRemaining(fp, time.Now()); remaining > 0 {
		return daemonColdNotWarm, nil, fp, c.warmupBackoffReason(remaining)
	}
	return daemonSpawnAndServe, nil, fp, ""
}

// warmupBackoffReason is the user-visible cold-fallback line
// while a warmup-failure backoff is in force. One short human
// line: the recorded cause stays in the marker file and the
// debug log, not in the build terminal (the phone line carried
// the whole nested error and read as a failure of the build
// itself, 2026-12-17).
func (c *compilerDaemonClient) warmupBackoffReason(remaining time.Duration) string {
	return fmt.Sprintf("%s daemon warmup failed earlier — running directly this time, retrying in %s",
		c.tool.Name, remaining.Round(time.Second))
}

// notify sends one user-visible daemon line when the caller
// wired a notice sink (build phases); background clients stay
// silent.
func (c *compilerDaemonClient) notify(msg string) {
	if c.notice != nil && msg != "" {
		c.notice(msg)
	}
}

// compile attempts one compile through the daemon under the
// serve-through-daemon policy (decideCompile).
func (c *compilerDaemonClient) compile(argsFile string, startBackground func(retiring bool)) (served bool, err error) {
	return c.requestWarm(argsFile, c.warmCompileTimeout(), c.logLine, startBackground, true, true)
}

// compileWithLog is compile with an explicit output handler
// (the dex cache captures D8's lines for replay on a hit
// instead of logging them directly), like compileWarmOnly.
func (c *compilerDaemonClient) compileWithLog(argsFile string, startBackground func(retiring bool), logFn func(string)) (served bool, err error) {
	return c.requestWarm(argsFile, c.warmCompileTimeout(), logFn, startBackground, true, true)
}

// warmCompileTimeout is this tool's warm-compile budget.
func (c *compilerDaemonClient) warmCompileTimeout() time.Duration {
	if c.tool.WarmCompileTimeout > 0 {
		return c.tool.WarmCompileTimeout
	}
	return daemonCompileTimeoutWarm
}

// compileWarmOnly is compile for work that must never start a
// daemon just to serve itself (the R8 daemon's ASM strip
// service, strip_debug.go): a live daemon serves — warm, or
// not-yet-warm with no warmup in flight, so the strip is its
// first request and the shrink after it finds the JVM up —
// but nothing spawns, no background starter is invoked, and
// the caller bounds the wait with its own timeout, because a
// strip that queues behind another build's shrink for minutes
// loses to the ~1s cold spawn it replaces. On timeout the
// daemon is killed before returning served=false, exactly
// like compile: the queued strip request must never execute
// later against a jar the cold fallback has already stripped.
// Output goes to logFn (the strip cache captures it), not
// c.logLine.
func (c *compilerDaemonClient) compileWarmOnly(argsFile string, timeout time.Duration, logFn func(string)) (served bool, err error) {
	// No queue-wait extension: the caller's whole point is a
	// bounded total wait (see above), STARTED or not.
	return c.requestWarm(argsFile, timeout, logFn, nil, false, false)
}

// requestWarm is compile's shared body: the policy decision,
// the bounded spawn when the decision asks for one, one
// request to the daemon, and the fallback rules. served=false
// means "compile cold" — the daemon could not serve (the
// reason is in coldReason and already notified), or it failed
// to answer (transport error / ERROR reply / timeout: killed
// on timeout, the background starter invoked so a replacement
// warms for the next build, and the cold compile still runs —
// a daemon failure never fails a build). served=true means
// the daemon answered: err is nil on success and non-nil on a
// real compile failure, which must NOT be retried cold (it
// would only print the same errors twice) and does not invoke
// the starter. startBackground may be nil (compileWarmOnly).
// allowSpawn=false is the warm-only shape. Output lines go
// through logFn so the build's folding and diagnostics apply
// exactly as on the cold path. The daemon buffers a compile's
// output and returns it at the end, so lines arrive in one
// burst — the task heartbeat covers the wait.
func (c *compilerDaemonClient) requestWarm(argsFile string, timeout time.Duration, logFn func(string), startBackground func(retiring bool), extendOnStarted bool, allowSpawn bool) (served bool, err error) {
	// A real build request (allowSpawn — the warm-only strip
	// service is not one) announces itself before queueing, so
	// a warmup running its extras in this daemon yields the
	// remaining extras instead of queueing them ahead of this
	// compile (YieldWarmupExtrasToRealRequests).
	if allowSpawn && c.tool.YieldWarmupExtrasToRealRequests {
		defer c.markRealRequestPending()()
	}
	c.coldReason = ""
	decision, st, fp, reason := c.decideCompile(!allowSpawn)
	switch decision {
	case daemonColdUnavailable:
		c.coldReason = reason
		c.notify(reason)
		return false, nil
	case daemonColdNotWarm:
		c.coldReason = reason
		// The strip service's cold reasons are routine (its
		// daemon simply was not up yet); only a build phase
		// explains itself. The backoff reason is the one a
		// build must never swallow.
		if allowSpawn {
			c.notify(reason)
		}
		return false, nil
	case daemonSpawnAndServe:
		started, spawnErr := c.ensureRunningWithin(fp, daemonBuildSpawnTimeout)
		if spawnErr != nil {
			c.coldReason = fmt.Sprintf("%s daemon could not start (%v) — running directly this time; it will retry in the background", c.tool.Name, spawnErr)
			c.notify(c.coldReason)
			if startBackground != nil {
				startBackground(false)
			}
			return false, nil
		}
		live, ok := c.liveDaemon(fp, daemonDialTimeout)
		if !ok {
			c.coldReason = fmt.Sprintf("%s daemon started but is not answering — running directly this time; it will retry in the background", c.tool.Name)
			c.notify(c.coldReason)
			if startBackground != nil {
				startBackground(false)
			}
			return false, nil
		}
		st = live
		if started {
			c.notify(fmt.Sprintf("Starting the %s daemon — this first run loads the compiler, later builds reuse it warm", c.tool.Name))
		} else if !c.isWarm(st) {
			c.notify(fmt.Sprintf("%s daemon is starting up — this run loads the compiler, later builds reuse it warm", c.tool.Name))
		}
	case daemonUseLive:
		if c.warmupInFlight() {
			c.notify(fmt.Sprintf("%s daemon is warming up in the background — this run queues behind the warmup instead of racing it", c.tool.Name))
		} else if allowSpawn {
			c.notify(fmt.Sprintf("%s daemon is starting up — this run loads the compiler, later builds reuse it warm", c.tool.Name))
		}
	}
	if allowSpawn && decision != daemonUseWarm && timeout < daemonCompileTimeoutFirst {
		// First compile in this JVM (or queued behind its
		// warmup): the first-compile budget, not the warm one.
		timeout = daemonCompileTimeoutFirst
	}
	code, output, retiring, reqErr := c.compileRequest(st.Port, argsFile, timeout, extendOnStarted)
	if reqErr == nil {
		feedDaemonOutput(output, logFn)
		if retiring && startBackground != nil {
			// The daemon reached its compile/lifetime cap on
			// this compile and is exiting (its state file is
			// already gone): start the replacement now, in
			// the background, so the next build finds a warm
			// daemon instead of paying the cap as a cold
			// build. The starter's retirement claim is
			// separate from the per-build start claim — a
			// warmer already spawned this build does not
			// cover a retirement that happens after it.
			c.debugf("%s daemon is retiring after this compile (compile/lifetime cap) — starting its replacement in the background", c.tool.Name)
			startBackground(true)
		}
		if code == 0 {
			// A served compile warms the daemon: a later
			// `start` must not pay for a second warmup
			// compile (S2).
			c.markWarm(st)
			return true, nil
		}
		return true, fmt.Errorf("%s compile failed (exit %d) — see the compiler errors above", c.tool.Name, code)
	}
	var timeoutErr *daemonCompileTimeoutError
	if errors.As(reqErr, &timeoutErr) {
		// Wedged daemon: its listening socket still accepts
		// TCP, so retrying it would only burn a second full
		// deadline. Kill it, start a fresh one in the
		// background for the next build, and fall back to
		// cold at once, with the timeout error so the caller
		// can say so loudly.
		c.killStaleDaemon(st)
		if startBackground != nil {
			startBackground(false)
		}
		return false, timeoutErr
	}
	c.coldReason = fmt.Sprintf("%s daemon did not answer (%v) — running directly this time; it will retry in the background", c.tool.Name, reqErr)
	c.debugf("%s daemon on port %d did not answer (%v) — falling back to cold", c.tool.Name, st.Port, reqErr)
	if allowSpawn {
		c.notify(c.coldReason)
	}
	if startBackground != nil {
		startBackground(false)
	}
	return false, nil
}

// feedOutput sends the daemon's captured compiler output through
// the build's log line handler, one line at a time.
func (c *compilerDaemonClient) feedOutput(output []byte) {
	feedDaemonOutput(output, c.logLine)
}

// feedDaemonOutput is feedOutput with an explicit line handler
// (compileWarmOnly's caller captures the strip tool's lines for
// the strip cache instead of logging them directly).
func feedDaemonOutput(output []byte, logFn func(string)) {
	if logFn == nil {
		return
	}
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			logFn(line)
		}
	}
}

// killStaleDaemon kills the daemon recorded in st and clears its
// state file, so the next build starts a fresh daemon instead of
// stalling on the wedged one again. Best effort: a daemon that is
// already gone is no error, and the state file is removed either
// way. The PID is only trusted here because the timeout proves
// the daemon is still alive — a dead daemon would have EOF'd the
// compile request instead of timing out — so the PID cannot have
// been recycled to an unrelated process.
func (c *compilerDaemonClient) killStaleDaemon(st *compilerDaemonState) {
	if st != nil && st.PID > 0 {
		if proc, err := os.FindProcess(int(st.PID)); err == nil {
			_ = proc.Kill()
		}
	}
	c.removeStateIfMatches(st)
}

// removeStateIfMatches deletes the state file only when it still
// records the daemon in st (same port, pid and nonce). A newer
// daemon may have overwritten it since st was read — deleting
// blindly would orphan that live daemon (running, but nothing
// points at it, so the next start spawns a duplicate).
func (c *compilerDaemonClient) removeStateIfMatches(st *compilerDaemonState) {
	if st == nil {
		return
	}
	cur, err := c.readState()
	if err != nil {
		return
	}
	if cur.Port == st.Port && cur.PID == st.PID && cur.Nonce == st.Nonce {
		_ = os.Remove(c.stateFile())
	}
}

// compileRequest sends one COMPILE request and reads the reply.
// reqErr is non-nil on any transport failure or an ERROR reply
// (both mean "fall back to cold"); on an EXIT reply it returns
// the exit code, the raw captured output, and whether the
// daemon is retiring after this compile. A request that gets no
// reply within its budget returns a daemonCompileTimeoutError —
// the daemon is wedged, not merely slow — so the caller can
// kill it instead of retrying it. With extendOnStarted the
// budget covers the compile itself: one extra budget of queue
// wait is allowed for the daemon's STARTED line (the request
// sat in the accept backlog behind another compile), and the
// deadline resets when STARTED arrives. Without it (the strip
// service's bounded total wait) the deadline is fixed.
func (c *compilerDaemonClient) compileRequest(port int, argsFile string, timeout time.Duration, extendOnStarted bool) (code int, output []byte, retiring bool, reqErr error) {
	token, err := jarsecurity.MintToken(c.tool.TokenJarID)
	if err != nil {
		return 0, nil, false, fmt.Errorf("cannot mint the per-compile token: %w", err)
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), daemonDialTimeout)
	if err != nil {
		return 0, nil, false, err
	}
	defer conn.Close()
	deadline := time.Now().Add(timeout)
	if extendOnStarted {
		deadline = deadline.Add(timeout)
	}
	_ = conn.SetDeadline(deadline)
	verboseFlag := "0"
	if c.debug {
		verboseFlag = "1"
	}
	// The token travels inside the request, never on the command
	// line or in a log. The daemon validates it and never logs it.
	req := "COMPILE\nARGS " + argsFile + "\nTOKEN " + token + "\nVERBOSE " + verboseFlag + "\nEND\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		if isTimeoutError(err) {
			return 0, nil, false, &daemonCompileTimeoutError{tool: c.tool.Name, timeout: timeout, cause: err}
		}
		return 0, nil, false, err
	}
	var onStarted func()
	if extendOnStarted {
		onStarted = func() { _ = conn.SetDeadline(time.Now().Add(timeout)) }
	}
	code, output, retiring, err = c.readDaemonReply(conn, onStarted)
	if err != nil && isTimeoutError(err) {
		return 0, nil, false, &daemonCompileTimeoutError{tool: c.tool.Name, timeout: timeout, cause: err}
	}
	return code, output, retiring, err
}

// daemonDialError marks a request that never reached the daemon
// (connection refused / dial timeout): the recorded daemon is
// gone, as opposed to busy. stop() treats it as "already
// stopped" and clears the stale state; a reply timeout means the
// daemon is alive and busy, and its state must be kept.
type daemonDialError struct{ err error }

func (e *daemonDialError) Error() string { return e.err.Error() }
func (e *daemonDialError) Unwrap() error { return e.err }

// stopRequest sends one STOP request and waits up to timeout for
// the reply. The daemon answers EXIT 0 and exits, but its accept
// loop is single-threaded, so the STOP queues behind any compile
// or warmup already running — timeout must cover that queueing
// (stop passes daemonStopTimeout; stopStaleDaemon passes the
// short dial budget, best effort). A daemon that is already gone
// returns a daemonDialError; the caller decides what that means.
func (c *compilerDaemonClient) stopRequest(port int, timeout time.Duration) error {
	token, err := jarsecurity.MintToken(c.tool.TokenJarID)
	if err != nil {
		return fmt.Errorf("cannot mint the token to stop the daemon: %w", err)
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), daemonDialTimeout)
	if err != nil {
		return &daemonDialError{err: err}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	req := "STOP\nTOKEN " + token + "\nEND\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return err
	}
	_, _, _, err = c.readDaemonReply(conn, nil)
	return err
}

// readDaemonReply reads one daemon reply: an optional STARTED
// line (onStarted fires — the compile budget starts there, see
// compileRequest), then "EXIT <code> <n>[ retiring]" plus n raw
// bytes, or "ERROR <message>". Header and output are capped
// (daemonReplyHeaderCap / daemonReplyOutputCap): breaching a
// cap is a daemon failure, returned as an error so the caller
// falls back to cold — a wedged daemon streaming garbage must
// not OOM the CLI. A reply with no STARTED (an older daemon, a
// test fake) is accepted as before.
func (c *compilerDaemonClient) readDaemonReply(conn net.Conn, onStarted func()) (code int, output []byte, retiring bool, reqErr error) {
	reader := bufio.NewReader(conn)
	header, err := readDaemonHeaderLine(reader)
	if err != nil {
		return 0, nil, false, fmt.Errorf("no reply from the %s daemon: %w", c.tool.Name, err)
	}
	if header == "STARTED" {
		if onStarted != nil {
			onStarted()
		}
		header, err = readDaemonHeaderLine(reader)
		if err != nil {
			return 0, nil, false, fmt.Errorf("no reply from the %s daemon after STARTED: %w", c.tool.Name, err)
		}
	}
	if strings.HasPrefix(header, "ERROR ") {
		return 0, nil, false, fmt.Errorf("%s daemon refused the request: %s", c.tool.Name, strings.TrimPrefix(header, "ERROR "))
	}
	parts := strings.Split(header, " ")
	if len(parts) < 3 || len(parts) > 4 || parts[0] != "EXIT" {
		return 0, nil, false, fmt.Errorf("unexpected reply from the %s daemon: %q", c.tool.Name, header)
	}
	if len(parts) == 4 {
		if parts[3] != "retiring" {
			return 0, nil, false, fmt.Errorf("unexpected reply from the %s daemon: %q", c.tool.Name, header)
		}
		retiring = true
	}
	code, err = strconv.Atoi(parts[1])
	if err != nil || code < 0 {
		return 0, nil, false, fmt.Errorf("unexpected reply from the %s daemon: %q", c.tool.Name, header)
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n < 0 {
		return 0, nil, false, fmt.Errorf("unexpected reply from the %s daemon: %q", c.tool.Name, header)
	}
	if n > daemonReplyOutputCap {
		return 0, nil, false, fmt.Errorf("the %s daemon claimed %d bytes of compile output, over the %d-byte cap — treating it as wedged and falling back to cold", c.tool.Name, n, daemonReplyOutputCap)
	}
	output = make([]byte, n)
	if _, err := io.ReadFull(reader, output); err != nil {
		return 0, nil, false, fmt.Errorf("short reply from the %s daemon: %w", c.tool.Name, err)
	}
	return code, output, retiring, nil
}

// readDaemonHeaderLine reads one LF-terminated reply header
// line, bounded by daemonReplyHeaderCap. ReadString would
// happily buffer a newline-free garbage stream until the
// deadline (or memory) ran out; ReadSlice fragments are
// accumulated only up to the cap. The returned line has no
// trailing CR/LF. A timeout from the connection deadline is
// preserved wrapped, for isTimeoutError.
func readDaemonHeaderLine(reader *bufio.Reader) (string, error) {
	var buf []byte
	for {
		frag, err := reader.ReadSlice('\n')
		if len(buf)+len(frag) > daemonReplyHeaderCap {
			return "", fmt.Errorf("reply header over the %d-byte cap", daemonReplyHeaderCap)
		}
		buf = append(buf, frag...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(buf), "\r\n"), nil
	}
}

// compilerDaemonWarmState is the warm marker (warm.json): a daemon
// instance is warm when a compile — a real build's, or start's
// warmup — has loaded the compiler in it. The marker names the
// instance (nonce + fingerprint), so a restarted daemon is never
// mistaken for a warm one.
type compilerDaemonWarmState struct {
	Nonce       string `json:"nonce"`
	Fingerprint string `json:"fingerprint"`
}

func (c *compilerDaemonClient) warmFile() string {
	return filepath.Join(c.dir(), "warm.json")
}

// compilerDaemonRealRequest is the pending-real-request marker
// (real-request.json): written by a build phase about to queue
// a real compile in the daemon, read by a warmup deciding
// whether to send its next extra (YieldWarmupExtrasToRealRequests).
// Token makes the removal owner-only when two builds overlap.
type compilerDaemonRealRequest struct {
	PID      int    `json:"pid"`
	Token    string `json:"token"`
	UnixNano int64  `json:"unixNano"`
}

func (c *compilerDaemonClient) realRequestFile() string {
	return filepath.Join(c.dir(), "real-request.json")
}

// markRealRequestPending records that a real build request is
// about to queue in this daemon and returns the clear
// function. Best-effort: a marker that cannot be written only
// means the warmup extras do not yield this once.
func (c *compilerDaemonClient) markRealRequestPending() func() {
	token := daemonTmpSuffix()
	raw, err := json.Marshal(compilerDaemonRealRequest{PID: os.Getpid(), Token: token, UnixNano: time.Now().UnixNano()})
	if err != nil || os.MkdirAll(c.dir(), 0755) != nil {
		return func() {}
	}
	tmp := c.realRequestFile() + ".tmp." + token
	if os.WriteFile(tmp, raw, 0644) != nil || os.Rename(tmp, c.realRequestFile()) != nil {
		_ = os.Remove(tmp)
		return func() {}
	}
	return func() {
		// Owner-only removal: a concurrent build's newer
		// marker must survive this request finishing.
		if raw, err := os.ReadFile(c.realRequestFile()); err == nil {
			var m compilerDaemonRealRequest
			if json.Unmarshal(raw, &m) == nil && m.Token == token {
				_ = os.Remove(c.realRequestFile())
			}
		}
	}
}

// realRequestPending reports whether a real build request is
// waiting on (or running in) this daemon right now. A marker
// whose owner died, or one older than any legitimate queued
// compile, is stale and does not count — a crashed build must
// not suppress warmup extras forever.
func (c *compilerDaemonClient) realRequestPending() bool {
	raw, err := os.ReadFile(c.realRequestFile())
	if err != nil {
		return false
	}
	var m compilerDaemonRealRequest
	if json.Unmarshal(raw, &m) != nil || m.PID <= 0 {
		return false
	}
	if time.Since(time.Unix(0, m.UnixNano)) > daemonCompileTimeoutFirst {
		return false
	}
	return m.PID == os.Getpid() || daemonProcessAlive(m.PID)
}

func (c *compilerDaemonClient) warmupDir() string {
	return filepath.Join(c.dir(), "warmup")
}

// isWarm reports whether the daemon recorded in st has already
// served a compile (and so has the compiler loaded).
func (c *compilerDaemonClient) isWarm(st *compilerDaemonState) bool {
	if st == nil {
		return false
	}
	raw, err := os.ReadFile(c.warmFile())
	if err != nil {
		return false
	}
	var w compilerDaemonWarmState
	if err := json.Unmarshal(raw, &w); err != nil {
		return false
	}
	return w.Nonce == st.Nonce && w.Fingerprint == st.Fingerprint
}

// markWarm records that the daemon in st has served a compile.
// Best-effort: a failed write just means the next start pays for
// a warmup compile it did not need.
func (c *compilerDaemonClient) markWarm(st *compilerDaemonState) {
	if st == nil {
		return
	}
	raw, err := json.Marshal(compilerDaemonWarmState{Nonce: st.Nonce, Fingerprint: st.Fingerprint})
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return
	}
	tmp := c.warmFile() + ".tmp." + daemonTmpSuffix()
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.warmFile())
	// Warmth proven: any warmup-failure backoff is over.
	_ = os.Remove(c.warmupFailureFile())
}

// compilerDaemonWarmupFailure is the warmup-failure backoff
// marker (warmup-failed.json): a warmup that keeps failing
// (a deterministic classpath/args problem) used to be retried
// by every build's background starter — a full warmup compile
// taxed onto every build, forever. Now a failed warmup backs
// off: queued/background starts skip the warmup (and the
// spawn) until the marker expires, doubling per consecutive
// failure from 15 seconds to 5 minutes — short, because the
// failures seen in practice are transient environment bugs
// (the 2026-12-17 warmup-javac shape): a 30-minute poison
// kept dex cold long after the cause was gone, while a
// genuinely deterministic failure still stops taxing every
// build within a few retries. An explicit start (manual, the
// app's launch prewarm — no stop-epoch snapshot) always
// retries at once: that is the user asking. A fingerprint
// change (new jar/JDK/env) also retries at once. Builds
// compile cold meanwhile, exactly as they did between failed
// warmups before — just without paying for the failure again.
type compilerDaemonWarmupFailure struct {
	Fingerprint string `json:"fingerprint"`
	FailedUnix  int64  `json:"failedUnix"`
	Failures    int    `json:"failures"`
	Reason      string `json:"reason"`
}

func (c *compilerDaemonClient) warmupFailureFile() string {
	return filepath.Join(c.dir(), "warmup-failed.json")
}

// warmupBackoff is how long consecutive warmup failures back
// off: 15s, 30s, 1m, 2m, 4m, then 5m flat — the next build
// after a transient failure retries instead of staying cold
// for half an hour.
func warmupBackoff(failures int) time.Duration {
	d := 15 * time.Second
	for i := 1; i < failures && d < 5*time.Minute; i++ {
		d *= 2
	}
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}

// warmupBackoffRemaining reports the backoff still in force
// for fp, or 0 when a warmup may run (no marker, a different
// fingerprint, or the marker expired).
func (c *compilerDaemonClient) warmupBackoffRemaining(fp string, now time.Time) time.Duration {
	raw, err := os.ReadFile(c.warmupFailureFile())
	if err != nil {
		return 0
	}
	var f compilerDaemonWarmupFailure
	if err := json.Unmarshal(raw, &f); err != nil || f.Fingerprint != fp || f.Failures <= 0 {
		return 0
	}
	remaining := time.Unix(f.FailedUnix, 0).Add(warmupBackoff(f.Failures)).Sub(now)
	if remaining <= 0 {
		return 0
	}
	return remaining
}

// recordWarmupFailure writes/refreshes the backoff marker.
func (c *compilerDaemonClient) recordWarmupFailure(fp string, cause error) {
	failures := 1
	if raw, err := os.ReadFile(c.warmupFailureFile()); err == nil {
		var f compilerDaemonWarmupFailure
		if err := json.Unmarshal(raw, &f); err == nil && f.Fingerprint == fp && f.Failures > 0 {
			failures = f.Failures + 1
		}
	}
	reason := cause.Error()
	if len(reason) > 200 {
		reason = reason[:200]
	}
	raw, err := json.Marshal(compilerDaemonWarmupFailure{
		Fingerprint: fp, FailedUnix: time.Now().Unix(), Failures: failures, Reason: reason,
	})
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return
	}
	tmp := c.warmupFailureFile() + ".tmp." + daemonTmpSuffix()
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.warmupFailureFile())
	c.debugf("%s daemon warmup failed (%v) — background starts back off for %s instead of retrying the warmup on every build; an explicit '%s-daemon start' retries at once", c.tool.Name, cause, warmupBackoff(failures), strings.ToLower(c.tool.Name))
}

// warmupBackoffError is start()'s answer while a backoff is in
// force for a queued/background start.
func (c *compilerDaemonClient) warmupBackoffError(remaining time.Duration) error {
	return fmt.Errorf("the %s daemon warmup failed recently and is backing off for another %s — not retrying it on this build (an explicit start retries at once)", c.tool.Name, remaining.Round(time.Second))
}

// errDaemonStartStopped reports a queued background start
// cancelled by a stop issued after it was queued (see
// bumpStopEpoch). It is not a failure of the daemon: the stop
// was the newest intent, and the next build queues a fresh
// warmer with the new epoch.
var errDaemonStartStopped = errors.New("daemon start cancelled by a later stop")

// The stop epoch is the cross-process negation for queued
// background starts. A detached post-build warmer waits for
// the spawning build's lock before starting its daemon; a stop
// issued during that wait (the app exiting, a manual
// `<tool>-daemon stop`) used to be undone when the warmer
// later started the daemon anyway, leaving it resident until
// its idle exit. Now the warmer carries the epoch snapshot
// from when it was spawned (AIXFY_DAEMON_START_EPOCH, set by
// the spawning build — snapshot at spawn, not at warmer
// start, so a stop landing before the warmer process even
// runs still counts), stop() writes a fresh random epoch
// before anything else, and a queued start that finds the
// epoch changed aborts instead of spawning. The check runs
// at start() entry (prompt exit after the lock wait) and
// again under the start lock in ensureRunning (closing the
// window between the entry check and the spawn: stop bumps
// the epoch before taking that lock, so either the warmer
// sees the bump under the lock and aborts, or it spawns
// first and the stop then takes the lock and stops what it
// spawned). An explicit start carries no snapshot and is
// never cancelled. The file is one small token, left in
// place forever: only equality with a snapshot matters, so
// it needs no expiry or cleanup, and concurrent stops each
// writing a different token still negate every older
// snapshot. A missing file reads as "" (no stop yet); an
// unreadable one reads as a sentinel that only matches a
// snapshot taken under the same unreadability.
const daemonStopEpochUnreadable = "!unreadable"

func (c *compilerDaemonClient) stopEpochFile() string {
	return filepath.Join(c.dir(), "stop-epoch")
}

// readStopEpoch returns the current stop epoch ("" when no
// stop has ever been recorded).
func (c *compilerDaemonClient) readStopEpoch() string {
	raw, err := os.ReadFile(c.stopEpochFile())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ""
		}
		return daemonStopEpochUnreadable
	}
	return strings.TrimSpace(string(raw))
}

// bumpStopEpoch records a stop: a fresh random epoch,
// written atomically (tmp + rename) so a queued warmer reads
// the old epoch or the new one, never a torn value.
func (c *compilerDaemonClient) bumpStopEpoch() error {
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return fmt.Errorf("cannot mint the %s daemon stop epoch: %w", c.tool.Name, err)
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return fmt.Errorf("cannot record the %s daemon stop: %w", c.tool.Name, err)
	}
	tmp := c.stopEpochFile() + ".tmp." + daemonTmpSuffix()
	if err := os.WriteFile(tmp, []byte(hex.EncodeToString(tokenBytes)+"\n"), 0644); err != nil {
		return fmt.Errorf("cannot record the %s daemon stop: %w", c.tool.Name, err)
	}
	if err := os.Rename(tmp, c.stopEpochFile()); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("cannot record the %s daemon stop: %w", c.tool.Name, err)
	}
	return nil
}

// stopEpochChanged reports whether this client's queued
// start was negated by a stop issued after it was queued.
func (c *compilerDaemonClient) stopEpochChanged() bool {
	return c.startEpochSet && c.readStopEpoch() != c.startEpoch
}

func (c *compilerDaemonClient) stoppedStartError() error {
	return fmt.Errorf("the %s daemon was stopped after this start was queued — not restarting it (%w)", c.tool.Name, errDaemonStartStopped)
}

// start ensures the daemon is running and warm (S2): it starts
// the JVM when needed, then runs one trivial warmup compile so
// the compiler classes are loaded — the first real COMPILE after
// start is warm instead of cold (JVM start + compiler load on
// the phone). The app calls this at launch; a build's first
// compile otherwise pays the cold cost every session. Returns
// (started, warm, err): started reports whether this call
// started the JVM; warm reports whether the daemon is warm now.
// A daemon that is up but whose warmup failed returns warm=false
// with the warmup error — the daemon still serves builds, its
// first real compile just warms it instead. A second start on an
// already-warm daemon is a no-op (no second warmup compile, no
// compile counted against the daemon's budget). classpath is the
// warmup compile's classpath; kaptClasspath is its second input
// (only Kotlin uses it — the processor jar for the stubs-only
// kapt run).
func (c *compilerDaemonClient) start(classpath []string, kaptClasspath string) (started bool, warm bool, err error) {
	// A queued start negated by a later stop exits at once,
	// before any jar hashing or spawn (the authoritative
	// re-check under the start lock is in ensureRunning).
	if c.stopEpochChanged() {
		return false, false, c.stoppedStartError()
	}
	fp, err := c.fingerprint()
	if err != nil {
		return false, false, fmt.Errorf("cannot start the %s daemon: %w", c.tool.Name, err)
	}
	if st, err := c.readState(); err == nil && st.Fingerprint == fp {
		if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), daemonDialTimeout); err == nil {
			conn.Close()
			if c.isWarm(st) {
				return false, true, nil
			}
		}
	}
	if c.startEpochSet {
		if remaining := c.warmupBackoffRemaining(fp, time.Now()); remaining > 0 {
			c.debugf("%s daemon warmup is in failure backoff (%s left) — skipping the background start; builds compile cold until it expires or an explicit start retries", c.tool.Name, remaining.Round(time.Second))
			return false, false, c.warmupBackoffError(remaining)
		}
	}
	started, err = c.ensureRunning(fp)
	if err != nil {
		return false, false, err
	}
	// Warm exactly once across processes: a second start while
	// another process's warmup compile is running must attach to
	// that warmup, not queue a duplicate warmup COMPILE behind it
	// in the daemon's single-threaded accept loop (and count it
	// against the daemon's compile budget). The warmup lock is
	// separate from the start lock, so a build's ensureRunning is
	// never blocked behind a warmup — only another start waits,
	// and it returns as soon as the daemon is warm.
	if st, err := c.readState(); err == nil && st.Fingerprint == fp && c.isWarm(st) {
		return started, true, nil
	}
	lock, attached, err := c.acquireDaemonLock("warmup.lock", daemonWarmupLockWait, daemonWarmupLockStale, fp, func() bool {
		st, err := c.readState()
		return err == nil && st.Fingerprint == fp && c.isWarm(st)
	})
	if attached {
		return started, true, nil
	}
	if err != nil {
		return started, false, err
	}
	defer lock.release()
	if st, err := c.readState(); err == nil && st.Fingerprint == fp && c.isWarm(st) {
		return started, true, nil
	}
	// Re-check the backoff under the warmup lock: the starter
	// ahead of us may have just failed the warmup and recorded
	// it — queueing a second doomed warmup behind it is the
	// exact tax the marker exists to remove.
	if c.startEpochSet {
		if remaining := c.warmupBackoffRemaining(fp, time.Now()); remaining > 0 {
			return started, false, c.warmupBackoffError(remaining)
		}
	}
	if err := c.warmup(classpath, kaptClasspath); err != nil {
		c.recordWarmupFailure(fp, err)
		return started, false, err
	}
	return started, true, nil
}

// warmup runs one trivial compile against the running daemon so
// its compiler classes load. The caller must have ensured the
// daemon is running (start does). The compile itself is built by
// the tool's WarmupArgs hook.
func (c *compilerDaemonClient) warmup(classpath []string, kaptClasspath string) error {
	fp, err := c.fingerprint()
	if err != nil {
		return fmt.Errorf("cannot warm up the %s daemon: %w", c.tool.Name, err)
	}
	st, err := c.readState()
	if err != nil {
		return fmt.Errorf("cannot warm up the %s daemon: no daemon state: %w", c.tool.Name, err)
	}
	if st.Fingerprint != fp {
		return fmt.Errorf("cannot warm up the %s daemon: the running daemon does not match the current compiler jar", c.tool.Name)
	}
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), daemonDialTimeout); err != nil {
		return fmt.Errorf("cannot warm up the %s daemon: it is not listening on port %d: %w", c.tool.Name, st.Port, err)
	} else {
		conn.Close()
	}
	// A real build compile may have served (and marked the
	// daemon warm) while this start waited — queueing a
	// duplicate warmup compile behind it only steals CPU
	// from the build's later phases (2026-12-16).
	if c.isWarm(st) {
		return nil
	}
	argsFile, err := c.tool.WarmupArgs(c, classpath, kaptClasspath)
	if err != nil {
		return fmt.Errorf("cannot warm up the %s daemon: %w", c.tool.Name, err)
	}
	// The first compile loads the compiler: give it the
	// first-compile budget, not the warm one.
	code, output, _, reqErr := c.compileRequest(st.Port, argsFile, daemonCompileTimeoutFirst, true)
	if reqErr != nil {
		return fmt.Errorf("warmup compile did not answer: %w", reqErr)
	}
	if code != 0 {
		c.feedOutput(output)
		return fmt.Errorf("warmup compile failed (exit %d) — see the compiler errors above", code)
	}
	// The warm marker lands NOW, before the extra preloads
	// below (2026-12-13, item F): the main warmup compile has
	// loaded the compiler, so the daemon is honestly warm. A
	// build that arrives while an extra preload is still
	// running queues behind it in the single-threaded accept
	// loop — bounded by that one preload compile (Kotlin
	// realistic warmup ~2.4s sandbox, Xtend ~0.3s, strip
	// preloads ~0.1s) and then compiles warm, which beats the
	// alternative the old marker timing forced: the old
	// cold-if-not-warm policy sent that build to a cold spawn
	// (Kotlin ~15-20s sandbox, Xtend ~3.7s) because the marker
	// had not landed yet. The
	// deep preload still finishes before start() returns, so
	// the common prewarm/detached-warmer case (build minutes
	// later) pays none of the queue.
	c.markWarm(st)
	// Extra warmup requests (see WarmupExtraArgs): best-effort
	// preloads, never a warmup failure — the daemon is warm for
	// its main work either way, and a failed preload only means
	// the first real request of that kind pays its own loading
	// (or falls back cold).
	if c.tool.WarmupExtraArgs != nil {
		if extraFiles, err := c.tool.WarmupExtraArgs(c, classpath, kaptClasspath); err != nil {
			c.debugf("%s daemon extra warmup skipped: %v", c.tool.Name, err)
		} else {
			for _, extraFile := range extraFiles {
				// Queue-jump: a real build request waiting on
				// this daemon beats the remaining extras —
				// abandon them rather than queue preloads
				// ahead of the compile the user is waiting
				// for (javac's deep extras on a build-triggered
				// start; see YieldWarmupExtrasToRealRequests).
				// The extra already running when the request
				// arrived is the bound, and that request's own
				// pass loads whatever the abandoned extras
				// would have, exactly as before deep warmup
				// ran on build-triggered starts.
				if c.tool.YieldWarmupExtrasToRealRequests && c.realRequestPending() {
					c.debugf("%s daemon extra warmup yielded to a waiting build compile — the remaining preloads are skipped this start", c.tool.Name)
					break
				}
				extraT0 := time.Now()
				_, _, _, reqErr := c.compileRequest(st.Port, extraFile, daemonCompileTimeoutFirst, true)
				c.debugf("%s daemon extra warmup %s took %s", c.tool.Name, filepath.Base(extraFile), time.Since(extraT0).Round(time.Millisecond))
				if reqErr != nil {
					c.debugf("%s daemon extra warmup request failed: %v", c.tool.Name, reqErr)
					break
				}
			}
		}
	}
	return nil
}

// liveDaemon returns the recorded daemon when it matches the
// fingerprint and answers on its port. dialTimeout bounds the
// probe: the full daemonDialTimeout for a direct check, a short
// one for the lock-wait attach poll (which runs every 75ms and
// must not stall on a half-dead port).
func (c *compilerDaemonClient) liveDaemon(fp string, dialTimeout time.Duration) (*compilerDaemonState, bool) {
	st, err := c.readState()
	if err != nil || st.Fingerprint != fp {
		return nil, false
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), dialTimeout)
	if err != nil {
		return nil, false
	}
	conn.Close()
	return st, true
}

// ensureRunning starts the daemon when no live one matches the
// fingerprint, then waits for its state file. It reports whether
// this call started it. A daemon that is already running with the
// right fingerprint is left alone. A live daemon with a DIFFERENT
// fingerprint is stopped first (T7 audit): compile() already did
// this, but start() reached ensureRunning directly, so a
// `*-daemon start` after a jar upgrade orphaned the previous
// daemon until its idle timeout — one extra JVM, 150-300 MB,
// exactly what the app's launch-time start would do on the phone.
//
// The check-stop-spawn sequence runs under the cross-process
// start lock (compiler_daemon_lock.go): the app's prewarm start
// and a build's auto-start racing each other used to spawn two
// JVMs and orphan one while the loser burned the full 60s start
// timeout waiting for its own nonce. Now one process spawns and
// the other attaches to its daemon as soon as it answers. The
// lock is released before any warmup/compile, so it never
// serialises builds — only spawns. On lock failure (bounded wait
// exhausted, no daemon appeared) the error degrades exactly like
// a spawn failure: compile() falls back to cold, start() reports
// it. It never hangs a build.
func (c *compilerDaemonClient) ensureRunning(fp string) (started bool, err error) {
	return c.ensureRunningWithin(fp, 0)
}

// ensureRunningWithin is ensureRunning with a total budget
// (budget <= 0 means the unbounded start path: the 90s lock
// wait plus the 60s spawn wait). A build phase passes
// daemonBuildSpawnTimeout so a daemon that will not come up
// costs the phase at most that long before the cold fallback;
// the spawned JVM is left booting and the next build attaches
// to it (spawnDaemonWithin's timeout path).
func (c *compilerDaemonClient) ensureRunningWithin(fp string, budget time.Duration) (started bool, err error) {
	if _, ok := c.liveDaemon(fp, daemonDialTimeout); ok {
		return false, nil
	}
	lockWait := daemonStartLockWait
	deadline := time.Time{}
	if budget > 0 {
		lockWait = budget
		deadline = time.Now().Add(budget)
	}
	lock, attached, err := c.acquireDaemonLock("start.lock", lockWait, daemonStartLockStale, fp, func() bool {
		_, ok := c.liveDaemon(fp, 300*time.Millisecond)
		return ok
	})
	if attached {
		return false, nil
	}
	if err != nil {
		if _, ok := c.liveDaemon(fp, daemonDialTimeout); ok {
			return false, nil
		}
		return false, err
	}
	defer lock.release()
	// Re-check under the lock: the previous holder may have
	// spawned exactly the daemon we need (its state file landed
	// after our attach poll's last probe).
	if _, ok := c.liveDaemon(fp, daemonDialTimeout); ok {
		return false, nil
	}
	// Authoritative stop-epoch re-check, under the start lock:
	// stop() bumps the epoch before taking this lock, so a stop
	// issued after this start was queued is either visible here
	// (abort, spawn nothing) or still waiting for the lock —
	// in which case it stops the daemon spawned below. There
	// is no window where the stop completes and this start
	// then resurrects the daemon behind it.
	if c.stopEpochChanged() {
		return false, c.stoppedStartError()
	}
	if st, err := c.readState(); err == nil && st.Fingerprint != fp {
		c.stopStaleDaemon(st)
	}
	spawnTimeout := daemonStartTimeout
	if budget > 0 {
		spawnTimeout = time.Until(deadline)
		if spawnTimeout < 5*time.Second {
			spawnTimeout = 5 * time.Second
		}
	}
	return c.spawnDaemonWithin(fp, spawnTimeout)
}

// spawnDaemon starts the daemon JVM detached (it outlives the CLI
// — the idle timeout is what stops it) and waits for its state
// file to appear with our fingerprint AND our nonce: the daemon
// writes the nonce the client passed (--nonce) into the state
// file, so a stale file from a crashed daemon (same fingerprint,
// dead port) can never be mistaken for this start's readiness —
// without the nonce the wait dialed the dead port until the
// 60s start timeout while the fresh daemon was still booting.
// It reports started=false when it ATTACHED instead: if a live
// fingerprint-matching daemon with a foreign nonce appears while
// we wait (another process spawned it — the start lock makes
// this rare, a broken stale lock can still allow it), our own
// JVM is a duplicate: kill it and use theirs, instead of waiting
// out the full 60s for our nonce and orphaning one JVM. A JVM
// that exits before listening fails fast for the same reason.
func (c *compilerDaemonClient) spawnDaemon(fp string) (started bool, err error) {
	return c.spawnDaemonWithin(fp, daemonStartTimeout)
}

// spawnDaemonWithin is spawnDaemon with an explicit
// listen-wait budget (see ensureRunningWithin).
func (c *compilerDaemonClient) spawnDaemonWithin(fp string, startTimeout time.Duration) (started bool, err error) {
	token, err := jarsecurity.MintToken(c.tool.TokenJarID)
	if err != nil {
		return false, fmt.Errorf("cannot mint the daemon startup token: %w", err)
	}
	extraFiles, tokenEnv, cleanup, err := jarsecurity.TokenChildSetup(token)
	if err != nil {
		return false, err
	}
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		cleanup()
		return false, fmt.Errorf("cannot mint the daemon start nonce: %w", err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	// The daemon JVM gets the same pinned temp dir as every other
	// compiler JVM (see compilerTempDir): without -Djava.io.tmpdir
	// a phone JVM falls back to the Termux JDK's compiled-in
	// /data/data/com.termux/files/usr/tmp, which this app cannot
	// write — the exact failure the Xtend fix (2143062) proved.
	tmpDir, err := c.tool.TempDir(c.fs)
	if err != nil {
		cleanup()
		return false, err
	}
	javaArgs := []string{"-Dfile.encoding=UTF-8", "-Djava.io.tmpdir=" + tmpDir}
	// The daemon runs the compiler in-process, so it needs the
	// same extra JVM args the cold spawn gets (Kotlin:
	// --add-opens + the TieredStopAtLevel=1 JIT cap, measured
	// faster per warm compile — see kotlin_daemon.go).
	if extra := c.tool.SpawnExtraArgs; extra != nil {
		javaArgs = append(javaArgs, extra(c.javaMajor)...)
	}
	javaArgs = append(javaArgs,
		"-cp", strings.Join(c.fingerprintJars(), getCpSeparator()),
		c.tool.MainClass,
		"--state-file", c.stateFile(),
		"--fingerprint", fp,
		"--nonce", nonce,
		"--idle-seconds", strconv.Itoa(daemonIdleSeconds),
		"--max-compiles", strconv.Itoa(daemonMaxCompiles),
		"--max-lifetime-seconds", strconv.Itoa(daemonMaxLifetimeSec),
	)
	// The daemon's stdout/stderr go to its own log file, never to
	// the build's terminal: a daemon that outlives the CLI must
	// not hold the terminal open, and its "listening on …" line
	// is not build output.
	logF, err := os.OpenFile(c.logFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		cleanup()
		return false, fmt.Errorf("cannot open the %s daemon log %s: %w", c.tool.Name, c.logFile(), err)
	}
	defer logF.Close()
	// On Android the java exe is the JVM bridge (fs.JavaExe); the
	// daemon argv starts with a dash flag, so no --javac marker
	// translation applies — exactly like the cold spawn.
	cmd := exec.Command(c.javaExe, javaArgs...)
	cmd.Env = append(append([]string(nil), os.Environ()...), tokenEnv...)
	cmd.Env = appendDaemonUTF8Env(cmd.Env)
	// Same TMPDIR rule as ProcessRunner children: a bad
	// inherited value never reaches the daemon JVM (its
	// -Djava.io.tmpdir pin above covers the JVM itself; this
	// covers anything it spawns or reads from the env).
	cmd.Env = utils.SanitizeTmpEnv(cmd.Env)
	cmd.ExtraFiles = extraFiles
	cmd.Stdout = logF
	cmd.Stderr = logF
	cmd.SysProcAttr = daemonSysProcAttr()
	if err := cmd.Start(); err != nil {
		cleanup()
		return false, fmt.Errorf("cannot start the %s daemon JVM: %w", c.tool.Name, err)
	}
	cleanup()
	// Reap the JVM if it dies while this CLI is still around, so
	// an early exit (bad jar, port clash, OOM) fails the start
	// fast instead of burning the whole start timeout. The
	// daemon is detached (Setsid / DETACHED_PROCESS), so this
	// Wait never keeps it tied to the CLI: when the CLI exits,
	// the goroutine goes with it and the daemon lives on.
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	deadline := time.Now().Add(startTimeout)
	for time.Now().Before(deadline) {
		if st, err := c.readState(); err == nil && st.Fingerprint == fp {
			if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), 300*time.Millisecond); err == nil {
				conn.Close()
				if st.Nonce == nonce {
					return true, nil
				}
				// A live matching daemon from another process:
				// attach to it and kill our duplicate JVM before
				// it can overwrite the state file and orphan
				// theirs (or be orphaned by it).
				c.debugf("%s daemon already started by another process (pid %d) — attaching to it instead of duplicating it", c.tool.Name, st.PID)
				_ = cmd.Process.Kill()
				return false, nil
			}
		}
		select {
		case waitErr := <-exited:
			// Our JVM died before listening. One last state
			// check: a foreign daemon may have come up in the
			// same moment, and attaching beats failing.
			if _, ok := c.liveDaemon(fp, daemonDialTimeout); ok {
				return false, nil
			}
			return false, fmt.Errorf("the %s daemon JVM exited before listening (%v; see %s)", c.tool.Name, waitErr, c.logFile())
		case <-time.After(100 * time.Millisecond):
		}
	}
	// Timed out with the JVM possibly still booting on a very
	// slow phone: leave it — when it does listen it writes the
	// state file and the next build attaches to it. Killing it
	// would only guarantee the next start pays the full boot
	// again. The start lock is released by the caller, so a
	// later starter that spawns its own duplicate attaches to
	// this one (above) instead of orphaning either.
	return false, fmt.Errorf("the %s daemon did not listen within %s (see %s)", c.tool.Name, startTimeout, c.logFile())
}

// stopStaleDaemon stops a daemon whose fingerprint no longer
// matches (compiler jar, JDK or environment changed) and waits
// for its port to close, so the replacement daemon spawned right
// after it cannot have its state file deleted by the old
// daemon's shutdown hook (the hook deletes the state file on
// exit, and both daemons share the path). Best effort and
// bounded: a daemon that never answers is left to its idle
// timeout — the replacement still spawns, and the worst case is
// the pre-existing orphan behaviour (one extra restart later),
// never a failed build. The 200ms grace after the port closes
// covers the hook running just after the server socket closes.
// This replaces stopDaemon, which only stopped a daemon whose
// fingerprint MATCHED — so in exactly the restart case
// compile() called it, it was a no-op and every fingerprint
// change orphaned the old daemon until its idle timeout.
func (c *compilerDaemonClient) stopStaleDaemon(st *compilerDaemonState) {
	if st == nil {
		return
	}
	if err := c.stopRequest(st.Port, daemonDialTimeout); err != nil {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	closed := false
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), 200*time.Millisecond)
		if err != nil {
			closed = true
			break
		}
		conn.Close()
		time.Sleep(100 * time.Millisecond)
	}
	if closed {
		time.Sleep(200 * time.Millisecond)
	}
}

// stop stops the daemon named by the state file, whatever its
// fingerprint is (the `*-daemon stop` command path — the app's
// exit/trim/bundle-replacement stop-all runs this same command
// per tool). Idempotent: a daemon that is not running is
// already stopped. A stale state file (daemon dead) is
// cleared.
//
// The stop epoch is bumped FIRST, before the state check and
// before the start lock, and even when no daemon is running:
// that is what negates a queued post-build warmer still
// waiting on its build lock (see bumpStopEpoch) — the common
// case is exactly "daemon already stopped, warmer pending".
// A bump failure does not skip stopping the daemon itself,
// but it is reported: without the epoch record a queued
// warmer may still resurrect the daemon, and "stopped" would
// be a lie by omission.
func (c *compilerDaemonClient) stop() error {
	bumpErr := c.bumpStopEpoch()
	if err := c.stopDaemon(); err != nil {
		return err
	}
	if bumpErr != nil {
		return fmt.Errorf("the %s daemon is stopped, but the stop could not be recorded (%v) — a queued post-build warmer may restart it", c.tool.Name, bumpErr)
	}
	return nil
}

// stopDaemon is stop's daemon-stopping half (see stop for the
// epoch bump that must precede it).
//
// Two orphan holes are closed here. First, stop takes the start
// lock, so a stop issued while another process is mid-spawn waits
// for that spawn and then stops the daemon it produced, instead
// of seeing no state file, reporting "stopped", and leaving the
// fresh daemon running behind it. (Lock failure is not fatal:
// stop proceeds against whatever state exists — bounded waiting,
// never a hang.) Second, the STOP request itself waits up to
// daemonStopTimeout: it queues in the daemon's single-threaded
// accept loop behind a running compile/warmup, and the old 10s
// deadline timed out in exactly that case, deleted the state
// file, and orphaned the live daemon. Now a daemon still busy
// after the full budget keeps its state file and stop returns an
// error naming it, so a later stop can still reach it; the state
// file is only ever removed when the daemon is provably gone
// (dial refused, or STOP answered and the port closed), and only
// when it still records that same daemon.
func (c *compilerDaemonClient) stopDaemon() error {
	if _, err := c.readState(); err != nil {
		// No state: either nothing is running, or a spawn is in
		// flight and has not written state yet. Only the lock
		// file tells them apart.
		if _, statErr := os.Stat(filepath.Join(c.dir(), "start.lock")); statErr != nil {
			return nil
		}
	}
	lock, _, lockErr := c.acquireDaemonLock("start.lock", daemonStartLockWait, daemonStartLockStale, "", nil)
	if lockErr != nil {
		c.debugf("%s daemon stop could not take the start lock (%v) — stopping against the recorded state anyway", c.tool.Name, lockErr)
	} else {
		defer lock.release()
	}
	st, err := c.readState()
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(daemonStopTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("the %s daemon (pid %d, port %d) is still busy after %s — it was NOT stopped and its state file was kept, so a later stop can reach it", c.tool.Name, st.PID, st.Port, daemonStopTimeout)
		}
		err := c.stopRequest(st.Port, remaining)
		if err == nil {
			// STOP answered: the daemon exits now. Wait for the
			// port to close before clearing state, so "stopped"
			// is true when we report it.
			if c.waitPortClosed(st.Port, 5*time.Second) {
				c.removeStateIfMatches(st)
				return nil
			}
			return fmt.Errorf("the %s daemon (pid %d, port %d) answered STOP but is still listening — its state file was kept, so a later stop can reach it", c.tool.Name, st.PID, st.Port)
		}
		var dialErr *daemonDialError
		if errors.As(err, &dialErr) {
			// Nothing listening: the daemon is already gone and
			// the state file is stale.
			c.removeStateIfMatches(st)
			return nil
		}
		if isTimeoutError(err) {
			// The STOP queued behind a compile/warmup for the
			// whole budget. The daemon is alive: keep its state.
			return fmt.Errorf("the %s daemon (pid %d, port %d) did not answer STOP within %s (a compile may still be running) — it was NOT stopped and its state file was kept, so a later stop can reach it", c.tool.Name, st.PID, st.Port, daemonStopTimeout)
		}
		if strings.Contains(err.Error(), "refused the request") {
			// The daemon answered and rejected the STOP (token
			// mismatch — a different jar generation). Retrying
			// cannot fix that; keep the state and say so.
			return fmt.Errorf("the %s daemon (pid %d, port %d) refused the STOP request (%v) — its state file was kept", c.tool.Name, st.PID, st.Port, err)
		}
		// Any other transport failure (reset, EOF):
		// if the port is gone the daemon died with it; if it is
		// still listening, retry until the deadline rather than
		// orphaning a live daemon on a transient failure.
		if c.waitPortClosed(st.Port, 300*time.Millisecond) {
			c.removeStateIfMatches(st)
			return nil
		}
		c.debugf("%s daemon stop attempt failed (%v) — retrying", c.tool.Name, err)
		time.Sleep(250 * time.Millisecond)
	}
}

// waitPortClosed polls until nothing accepts on port or the
// budget runs out.
func (c *compilerDaemonClient) waitPortClosed(port int, budget time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
		if err != nil {
			return true
		}
		conn.Close()
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// status reports the daemon: the state it recorded, whether
// anything answers on its port, and whether its fingerprint
// matches the compiler jar + Java this client knows (fpKnown is
// false when the jar or Java could not be resolved, so status
// still reports liveness instead of failing). err is non-nil
// only when no state file exists at all.
func (c *compilerDaemonClient) status() (st *compilerDaemonState, listening bool, fpKnown bool, fpMatches bool, err error) {
	st, err = c.readState()
	if err != nil {
		return nil, false, false, false, err
	}
	// The fingerprint is reported even for a stale daemon: it
	// tells the caller whether the recorded daemon matches the
	// current compiler jar, which is what the next build cares
	// about.
	if fp, err := c.fingerprint(); err == nil {
		fpKnown = true
		fpMatches = fp == st.Fingerprint
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), daemonDialTimeout)
	if err != nil {
		return st, false, fpKnown, fpMatches, nil
	}
	conn.Close()
	listening = true
	return st, listening, fpKnown, fpMatches, nil
}

// appendDaemonUTF8Env appends LC_ALL=C.UTF-8 when the inherited
// locale is not UTF-8 already — the same rule ProcessRunner
// applies to child JVMs (see pkg/utils/process_runner.go
// jvmUTF8Env). The daemon JVM must run UTF-8 like every other
// child JVM.
func appendDaemonUTF8Env(env []string) []string {
	locale := ""
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		for i := len(env) - 1; i >= 0; i-- {
			if strings.HasPrefix(env[i], key+"=") {
				locale = env[i][len(key)+1:]
				break
			}
		}
		if locale != "" {
			break
		}
	}
	upper := strings.ToUpper(locale)
	if strings.Contains(upper, "UTF-8") || strings.Contains(upper, "UTF8") {
		return env
	}
	return append(env, "LC_ALL=C.UTF-8")
}
