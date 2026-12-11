// Kotlin daemon client — the warm-JVM Kotlin compiler.
//
// A cold Kotlin build pays a fresh JVM plus Kotlin compiler class
// loading on every build (~15s of the KtBasic build in the sandbox).
// The daemon (aixfy-kotlin-compiler/.../AixfyDaemon.kt) keeps one JVM
// hot across builds: it loads AixfyC once, then serves COMPILE
// requests over a loopback TCP socket, running each compile
// in-process through the exact same KotlinCompiler.compile the cold
// path runs, with the exact same args file — so a daemon compile and
// a cold compile produce byte-identical output.
//
// Fail-safe by design: every daemon failure (not running, wrong
// fingerprint, bad token, transport error, ERROR response) falls
// back to the cold spawn. Only a real compile failure (EXIT
// non-zero) is returned as an error — it must NOT be retried cold,
// it would only print the same errors twice.
//
// Enablement: on by default on Android (GOOS=android), where Kotlin
// builds hurt most and rebuilds are frequent; off by default on
// desktop — the user declined a desktop warm-JVM daemon 2026-12-08
// ("5s builds are enough"). AIXFY_KOTLIN_DAEMON=1 forces it on
// anywhere. --no-daemon / AIXFY_NO_DAEMON=1 forces it off anywhere
// (the flag wins over the env opt-in).
//
// The daemon serves any project: every compile input arrives in the
// args file, and kapt runs stubs-only (the annotation processor
// runs later, in the separate javac -proc:only pass), so the daemon
// JVM needs no per-project environment — it is spawned with the
// CLI's own environment plus the startup token only. A stale
// per-project value (AIXFY_PROJECT_ROOT, dependency classpath)
// must never leak in.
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
	"runtime"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// kotlinDaemonIdleSeconds / maxCompiles / maxLifetimeSeconds are the
// daemon's own stray guards (its --idle-seconds etc.): a daemon that
// hears nothing for this long exits by itself, so it can never
// outstay its welcome holding phone RAM. They match the daemon's
// defaults; the client passes them explicitly so a default change
// on either side cannot silently drift apart. Idle is 10 minutes,
// not 2: a real edit-build-fix-build loop is minutes apart, and a
// 120s idle meant the daemon died between almost every build in
// real use, so the warm path rarely paid. The 25-compile /
// 30-minute lifetime caps still bound the total residency.
const (
	kotlinDaemonIdleSeconds    = 600
	kotlinDaemonMaxCompiles    = 25
	kotlinDaemonMaxLifetimeSec = 1800
)

// kotlinDaemonDialTimeout bounds the connect to a daemon that is
// listed but not answering (a wedged JVM, a stale port).
// kotlinDaemonCompileTimeoutWarm bounds one compile served by an
// already-running daemon; kotlinDaemonCompileTimeoutFirst bounds
// the first compile after the daemon was (re)started, when the
// JVM is still loading the compiler. A compile that answers
// nothing within its budget is treated as a wedged daemon: the
// client kills it and falls back to a cold compile instead of
// hanging — a wedged daemon's listening socket still accepts TCP,
// so a longer wait (or a retry of the same daemon) would only
// repeat it. The budgets are vars, not consts, so tests can lower
// them. Values: sandbox cold kotlinc 18.7–20.5s / warm 3.57s,
// phone ~3–4x slower, so a legitimate first compile is ~60–90s;
// 3–5 min gives ~3x headroom, and a false trip only costs a cold
// compile (the build still completes), never a failure.
var (
	kotlinDaemonDialTimeout         = 10 * time.Second
	kotlinDaemonCompileTimeoutWarm  = 3 * time.Minute
	kotlinDaemonCompileTimeoutFirst = 5 * time.Minute
	kotlinDaemonStartTimeout        = 60 * time.Second
	// kotlinColdCompileTimeout bounds the direct (non-daemon) Kotlin
	// compile: the cold path used to run under ProcessRunner's
	// 30-minute default, so a wedged cold compile plus a timed-out
	// daemon meant up to 35 minutes of "Still working" with no loud
	// error. A legitimate cold compile is ~20s in the sandbox and
	// ~60–90s on the phone; 10 minutes is ~6x headroom, and the
	// timeout error names the Kotlin phase instead of looking like
	// a compiler failure. The daemon attempt (≤5 min) plus this
	// cold cap is the whole Kotlin phase's budget: well under the
	// old 30-minute default, and every trip fails loudly.
	kotlinColdCompileTimeout = 10 * time.Minute
)

// daemonCompileTimeoutError reports a COMPILE request that got no
// reply within its deadline: the daemon is wedged (or far slower
// than any legitimate compile), and retrying the same daemon
// would only repeat the wait — compile() must kill it and fall
// back to a cold compile instead.
type daemonCompileTimeoutError struct {
	timeout time.Duration
	cause   error
}

func (e *daemonCompileTimeoutError) Error() string {
	return fmt.Sprintf("Kotlin daemon did not answer the compile request within %s", e.timeout)
}

func (e *daemonCompileTimeoutError) Unwrap() error { return e.cause }

// isTimeoutError reports whether err is a network timeout (a
// connection deadline firing, not a refusal or reset).
func isTimeoutError(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// kotlinDaemonEnabled reports whether Kotlin builds may use the warm
// daemon. noDaemon is the --no-daemon flag: it wins over everything.
func kotlinDaemonEnabled(noDaemon bool) bool {
	if noDaemon {
		return false
	}
	if v, ok := os.LookupEnv("AIXFY_NO_DAEMON"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return false
		}
	}
	if v, ok := os.LookupEnv("AIXFY_KOTLIN_DAEMON"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off", "":
			return false
		}
	}
	return runtime.GOOS == "android"
}

// kotlinDaemonState is the daemon's state file (written by the
// daemon itself after it binds its socket): the port to talk to,
// its pid, the fingerprint of the compiler jar + Java it was
// started with, and when it started. Nonce is the random value the
// starting client passed (--nonce): a client waits for a state
// file carrying its own nonce, so a stale file from a crashed
// daemon (same fingerprint, dead port) can never be mistaken for
// this start's readiness.
type kotlinDaemonState struct {
	Version     int    `json:"version"`
	Port        int    `json:"port"`
	PID         int64  `json:"pid"`
	Fingerprint string `json:"fingerprint"`
	StartedUnix int64  `json:"startedUnix"`
	Nonce       string `json:"nonce"`
}

// kotlinDaemonClient owns the client side of one daemon: where its
// state lives and which compiler jar + Java it must match. logLine
// and dbg may be nil (the stop/status commands pass nil — they
// never feed compiler output); javaExe/javaMajor/aixfycJar may be
// empty/zero there too, and only the fingerprint comparison then
// reports "unknown".
type kotlinDaemonClient struct {
	fs        *services.FileService
	logLine   func(string)
	dbg       func(string)
	debug     bool
	javaExe   string
	javaMajor int
	aixfycJar string
	// dirOverride, when set, replaces dir() (tests point the
	// daemon state at a temp dir instead of the shared install
	// temp dir / OS temp dir).
	dirOverride string
}

func newKotlinDaemonClient(fs *services.FileService, logLine func(string), dbg func(string), debug bool, javaExe string, javaMajor int, aixfycJar string) *kotlinDaemonClient {
	return &kotlinDaemonClient{fs: fs, logLine: logLine, dbg: dbg, debug: debug, javaExe: javaExe, javaMajor: javaMajor, aixfycJar: aixfycJar}
}

func (c *kotlinDaemonClient) debugf(format string, args ...interface{}) {
	if c.dbg != nil {
		c.dbg(fmt.Sprintf(format, args...))
	}
}

// dir is where the daemon state file and log live: temp/
// under the install's tool root, so one install has one daemon and
// a reinstall starts fresh. When no tool root resolves (a bare
// checkout with no tool tree), the OS temp dir is the fallback.
func (c *kotlinDaemonClient) dir() string {
	if c.dirOverride != "" {
		return c.dirOverride
	}
	if root, ok := c.fs.ResolveLibPath(); ok && root != "" {
		return filepath.Join(root, "temp", "kotlin-daemon")
	}
	return filepath.Join(os.TempDir(), "aixfy-kotlin-daemon")
}

func (c *kotlinDaemonClient) stateFile() string {
	return filepath.Join(c.dir(), "daemon.json")
}

func (c *kotlinDaemonClient) logFile() string {
	return filepath.Join(c.dir(), "daemon.log")
}

// kotlinDaemonLogPath is the daemon log's path for a FileService
// (used in error messages when no client exists yet): the same
// dir() resolution as the client, without needing a client.
func kotlinDaemonLogPath(fs *services.FileService) string {
	return newKotlinDaemonClient(fs, nil, nil, false, "", 0, "").logFile()
}

// fingerprint identifies the exact compiler the daemon runs: the
// SHA-256 of the AixfyC jar plus the Java major version. A rebuilt
// jar or a JDK change restarts the daemon — a stale daemon can
// never serve a build with mismatched compiler jars. The hash is
// cached in the daemon dir (fingerprint.json), keyed by the jar's
// path + size + mtime + Java major: the jar is a tool file that
// only changes on upgrade, so re-hashing ~70 MB on every Kotlin
// build (measured ~0.2s warm / ~0.5s cold cache in the sandbox,
// seconds on phone flash) is pure waste. A cache miss — or a
// corrupt/unreadable cache file — just re-hashes; a failed cache
// write is ignored, never a build failure. Same documented
// residual hole as the fingerprint/jar-scan caches: a jar whose
// content changes with preserved size+mtime is missed — but the
// jar is replaced by upgrade (new mtime), never edited in place.
func (c *kotlinDaemonClient) fingerprint() (string, error) {
	if c.aixfycJar == "" {
		return "", fmt.Errorf("no Kotlin compiler jar known")
	}
	stat, statErr := os.Stat(c.aixfycJar)
	if statErr == nil {
		if fp, ok := c.readFingerprintCache(c.aixfycJar, stat.Size(), stat.ModTime().UnixNano(), c.javaMajor); ok {
			return fp, nil
		}
	}
	f, err := os.Open(c.aixfycJar)
	if err != nil {
		return "", fmt.Errorf("cannot hash the Kotlin compiler jar for the daemon fingerprint: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("cannot hash the Kotlin compiler jar for the daemon fingerprint: %w", err)
	}
	fp := hex.EncodeToString(h.Sum(nil)) + "/java" + strconv.Itoa(c.javaMajor)
	if statErr == nil {
		c.writeFingerprintCache(c.aixfycJar, stat.Size(), stat.ModTime().UnixNano(), c.javaMajor, fp)
	}
	return fp, nil
}

// kotlinDaemonFingerprintCache is the on-disk fingerprint memo
// (see fingerprint): one entry, beside the daemon state file.
type kotlinDaemonFingerprintCache struct {
	JarPath    string `json:"jarPath"`
	Size       int64  `json:"size"`
	MtimeNanos int64  `json:"mtimeNanos"`
	JavaMajor  int    `json:"javaMajor"`
	Fingerprint string `json:"fingerprint"`
}

func (c *kotlinDaemonClient) fingerprintCacheFile() string {
	return filepath.Join(c.dir(), "fingerprint.json")
}

func (c *kotlinDaemonClient) readFingerprintCache(jarPath string, size, mtimeNanos int64, javaMajor int) (string, bool) {
	raw, err := os.ReadFile(c.fingerprintCacheFile())
	if err != nil {
		return "", false
	}
	var cache kotlinDaemonFingerprintCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return "", false
	}
	if cache.JarPath != jarPath || cache.Size != size || cache.MtimeNanos != mtimeNanos || cache.JavaMajor != javaMajor || cache.Fingerprint == "" {
		return "", false
	}
	return cache.Fingerprint, true
}

func (c *kotlinDaemonClient) writeFingerprintCache(jarPath string, size, mtimeNanos int64, javaMajor int, fp string) {
	cache := kotlinDaemonFingerprintCache{
		JarPath:     jarPath,
		Size:        size,
		MtimeNanos:  mtimeNanos,
		JavaMajor:   javaMajor,
		Fingerprint: fp,
	}
	raw, err := json.Marshal(cache)
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return
	}
	tmp := c.fingerprintCacheFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.fingerprintCacheFile())
}

func (c *kotlinDaemonClient) readState() (*kotlinDaemonState, error) {
	raw, err := os.ReadFile(c.stateFile())
	if err != nil {
		return nil, err
	}
	var st kotlinDaemonState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("the Kotlin daemon state file %s is corrupt: %w", c.stateFile(), err)
	}
	if st.Version != 1 || st.Port <= 0 {
		return nil, fmt.Errorf("the Kotlin daemon state file %s is corrupt: unsupported version %d / port %d", c.stateFile(), st.Version, st.Port)
	}
	return &st, nil
}

// compile attempts one Kotlin compile through the warm daemon.
// served=false means "daemon unavailable, compile cold";
// served=true means the daemon answered — err is nil on a
// successful compile, non-nil on a real compile failure (which
// must not be retried cold). started reports whether this call
// started the daemon (the caller logs the warm-up note).
// Output lines go through logLine so the build's folding and
// diagnostics apply exactly as on the cold path. The daemon
// buffers a compile's output and returns it at the end, so lines
// arrive in one burst — the task heartbeat covers the wait.
func (c *kotlinDaemonClient) compile(argsFile string) (served bool, started bool, err error) {
	fp, err := c.fingerprint()
	if err != nil {
		c.debugf("Kotlin daemon unavailable: %v", err)
		return false, false, nil
	}

	// One retry after a (re)start: a missing/stale/unreachable
	// daemon is restarted once, then the compile is attempted
	// against the fresh one. Anything else falls back to cold.
	// A daemon that TIMES OUT on the compile itself is never
	// retried: it is wedged (its single-threaded handler never
	// answers), and its listening socket still accepts TCP, so
	// the liveness dial in ensureRunning would "prove" it alive
	// and the retry would burn a second full deadline. Kill the
	// stale daemon and fall back to cold at once, with the
	// timeout error so the caller can say so loudly.
	for attempt := 0; attempt < 2; attempt++ {
		st, stateErr := c.readState()
		if stateErr == nil && st.Fingerprint == fp {
			// A compile served by a daemon this call just
			// started gets the first-compile budget (the JVM
			// is still loading the compiler); a warm daemon
			// gets the shorter one.
			timeout := kotlinDaemonCompileTimeoutWarm
			if started {
				timeout = kotlinDaemonCompileTimeoutFirst
			}
			code, output, reqErr := c.compileRequest(st.Port, argsFile, timeout)
			if reqErr == nil {
				c.feedOutput(output)
				if code == 0 {
					// A served compile warms the daemon: a later
					// `kotlin-daemon start` must not pay for a
					// second warmup compile (S2).
					c.markWarm(st)
					return true, started, nil
				}
				return true, started, fmt.Errorf("Kotlin compile failed (exit %d) — see the compiler errors above", code)
			}
			var timeoutErr *daemonCompileTimeoutError
			if errors.As(reqErr, &timeoutErr) {
				c.killStaleDaemon(st)
				return false, started, timeoutErr
			}
			c.debugf("Kotlin daemon on port %d did not answer (%v) — restarting it", st.Port, reqErr)
		} else if stateErr == nil {
			c.debugf("Kotlin daemon fingerprint changed (compiler jar or JDK updated) — restarting it")
			c.stopDaemon(st, fp)
		}
		wasStarted, startErr := c.ensureRunning(fp)
		if startErr != nil {
			c.debugf("Kotlin daemon could not be started (%v) — falling back to a cold compile", startErr)
			return false, false, nil
		}
		started = started || wasStarted
	}
	// Both attempts ended without an answer (the daemon started
	// but never served): fall back to cold rather than fail a
	// build on daemon trouble.
	c.debugf("Kotlin daemon started but did not answer — falling back to a cold compile")
	return false, false, nil
}

// feedOutput sends the daemon's captured compiler output through
// the build's log line handler, one line at a time.
func (c *kotlinDaemonClient) feedOutput(output []byte) {
	if c.logLine == nil {
		return
	}
	for _, line := range strings.Split(string(output), "\n") {
		if line != "" {
			c.logLine(line)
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
func (c *kotlinDaemonClient) killStaleDaemon(st *kotlinDaemonState) {
	if st != nil && st.PID > 0 {
		if proc, err := os.FindProcess(int(st.PID)); err == nil {
			_ = proc.Kill()
		}
	}
	_ = os.Remove(c.stateFile())
}

// compileRequest sends one COMPILE request and reads the reply.
// reqErr is non-nil on any transport failure or an ERROR reply
// (both mean "fall back to cold"); on an EXIT reply it returns
// the exit code and the raw captured output. A request that gets
// no reply within timeout returns a daemonCompileTimeoutError —
// the daemon is wedged, not merely slow — so the caller can kill
// it instead of retrying it.
func (c *kotlinDaemonClient) compileRequest(port int, argsFile string, timeout time.Duration) (code int, output []byte, reqErr error) {
	token, err := jarsecurity.MintToken(jarsecurity.JarIDKotlinDriver)
	if err != nil {
		return 0, nil, fmt.Errorf("cannot mint the per-compile token: %w", err)
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), kotlinDaemonDialTimeout)
	if err != nil {
		return 0, nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	verboseFlag := "0"
	if c.debug {
		verboseFlag = "1"
	}
	// The token travels inside the request, never on the command
	// line or in a log. The daemon validates it and never logs it.
	req := "COMPILE\nARGS " + argsFile + "\nTOKEN " + token + "\nVERBOSE " + verboseFlag + "\nEND\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		if isTimeoutError(err) {
			return 0, nil, &daemonCompileTimeoutError{timeout: timeout, cause: err}
		}
		return 0, nil, err
	}
	code, output, err = readDaemonReply(conn)
	if err != nil && isTimeoutError(err) {
		return 0, nil, &daemonCompileTimeoutError{timeout: timeout, cause: err}
	}
	return code, output, err
}

// stopRequest sends one STOP request. The daemon answers EXIT 0
// and exits; a daemon that is already gone is not an error here —
// the caller decides what that means.
func (c *kotlinDaemonClient) stopRequest(port int) error {
	token, err := jarsecurity.MintToken(jarsecurity.JarIDKotlinDriver)
	if err != nil {
		return fmt.Errorf("cannot mint the token to stop the daemon: %w", err)
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), kotlinDaemonDialTimeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(kotlinDaemonDialTimeout))
	req := "STOP\nTOKEN " + token + "\nEND\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		return err
	}
	_, _, err = readDaemonReply(conn)
	return err
}

// readDaemonReply reads one daemon reply: "EXIT <code> <n>" plus n
// raw bytes, or "ERROR <message>".
func readDaemonReply(conn net.Conn) (code int, output []byte, reqErr error) {
	reader := bufio.NewReader(conn)
	header, err := reader.ReadString('\n')
	if err != nil {
		return 0, nil, fmt.Errorf("no reply from the Kotlin daemon: %w", err)
	}
	header = strings.TrimRight(header, "\r\n")
	if strings.HasPrefix(header, "ERROR ") {
		return 0, nil, fmt.Errorf("Kotlin daemon refused the request: %s", strings.TrimPrefix(header, "ERROR "))
	}
	if !strings.HasPrefix(header, "EXIT ") {
		return 0, nil, fmt.Errorf("unexpected reply from the Kotlin daemon: %q", header)
	}
	parts := strings.Split(header, " ")
	if len(parts) != 3 {
		return 0, nil, fmt.Errorf("unexpected reply from the Kotlin daemon: %q", header)
	}
	code, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, nil, fmt.Errorf("unexpected reply from the Kotlin daemon: %q", header)
	}
	n, err := strconv.Atoi(parts[2])
	if err != nil || n < 0 {
		return 0, nil, fmt.Errorf("unexpected reply from the Kotlin daemon: %q", header)
	}
	output = make([]byte, n)
	if _, err := io.ReadFull(reader, output); err != nil {
		return 0, nil, fmt.Errorf("short reply from the Kotlin daemon: %w", err)
	}
	return code, output, nil
}

// daemonNeedsStart reports whether a compile is about to start
// (or restart) the daemon: no usable state file, or nothing
// answering on the recorded port. The caller announces the start
// BEFORE the wait — the first build of the day pays ~20s for the
// daemon JVM, and the build used to say nothing about it until
// the generic 15s heartbeat. The dial is short (1s): a daemon
// that bound its port answers at once on loopback, and a slow
// answer means compile() restarts it anyway. The fingerprint
// comparison lives in compile() itself — a stale-jar restart is
// rare, and tryKotlinDaemonCompile still notes it after the fact.
func (c *kotlinDaemonClient) daemonNeedsStart() bool {
	st, err := c.readState()
	if err != nil {
		return true
	}
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), time.Second)
	if err != nil {
		return true
	}
	conn.Close()
	return false
}

// kotlinDaemonWarmState is the warm marker (warm.json): a daemon
// instance is warm when a compile — a real build's, or start's
// warmup — has loaded the compiler in it. The marker names the
// instance (nonce + fingerprint), so a restarted daemon is never
// mistaken for a warm one.
type kotlinDaemonWarmState struct {
	Nonce       string `json:"nonce"`
	Fingerprint string `json:"fingerprint"`
}

func (c *kotlinDaemonClient) warmFile() string {
	return filepath.Join(c.dir(), "warm.json")
}

func (c *kotlinDaemonClient) warmupDir() string {
	return filepath.Join(c.dir(), "warmup")
}

// isWarm reports whether the daemon recorded in st has already
// served a compile (and so has the compiler loaded).
func (c *kotlinDaemonClient) isWarm(st *kotlinDaemonState) bool {
	if st == nil {
		return false
	}
	raw, err := os.ReadFile(c.warmFile())
	if err != nil {
		return false
	}
	var w kotlinDaemonWarmState
	if err := json.Unmarshal(raw, &w); err != nil {
		return false
	}
	return w.Nonce == st.Nonce && w.Fingerprint == st.Fingerprint
}

// markWarm records that the daemon in st has served a compile.
// Best-effort: a failed write just means the next start pays for
// a warmup compile it did not need.
func (c *kotlinDaemonClient) markWarm(st *kotlinDaemonState) {
	if st == nil {
		return
	}
	raw, err := json.Marshal(kotlinDaemonWarmState{Nonce: st.Nonce, Fingerprint: st.Fingerprint})
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return
	}
	tmp := c.warmFile() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return
	}
	_ = os.Rename(tmp, c.warmFile())
}

// kotlinDaemonWarmupSource is the trivial class the start warmup
// compiles: it resolves kotlin.Any (so the stdlib must be on the
// warmup classpath) and nothing else, so the compile loads the
// compiler frontend + backend without doing real work.
const kotlinDaemonWarmupSource = "class Warmup\n"

// start ensures the daemon is running and warm (S2): it starts
// the JVM when needed, then runs one trivial warmup compile so
// the compiler classes are loaded — the first real COMPILE after
// start is warm (~2-4s) instead of cold (~20s JVM start +
// compiler load on the phone). The app calls this at launch; a
// build's first compile otherwise pays the cold cost every
// session. Returns (started, warm, err): started reports whether
// this call started the JVM; warm reports whether the daemon is
// warm now. A daemon that is up but whose warmup failed returns
// warm=false with the warmup error — the daemon still serves
// builds, its first real compile just warms it instead. A second
// start on an already-warm daemon is a no-op (no second warmup
// compile, no compile counted against the daemon's budget).
// classpath/kaptClasspath are the warmup compile's classpath
// (the Kotlin stdlib) and kapt classpath (the processor jar) —
// resolved by the caller, like the real build's.
func (c *kotlinDaemonClient) start(classpath []string, kaptClasspath string) (started bool, warm bool, err error) {
	fp, err := c.fingerprint()
	if err != nil {
		return false, false, fmt.Errorf("cannot start the Kotlin daemon: %w", err)
	}
	if st, err := c.readState(); err == nil && st.Fingerprint == fp {
		if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), kotlinDaemonDialTimeout); err == nil {
			conn.Close()
			if c.isWarm(st) {
				return false, true, nil
			}
		}
	}
	started, err = c.ensureRunning(fp)
	if err != nil {
		return false, false, err
	}
	if err := c.warmup(classpath, kaptClasspath); err != nil {
		return started, false, err
	}
	return started, true, nil
}

// warmup runs one trivial compile against the running daemon so
// its compiler classes load. The caller must have ensured the
// daemon is running (start does).
func (c *kotlinDaemonClient) warmup(classpath []string, kaptClasspath string) error {
	fp, err := c.fingerprint()
	if err != nil {
		return fmt.Errorf("cannot warm up the Kotlin daemon: %w", err)
	}
	st, err := c.readState()
	if err != nil {
		return fmt.Errorf("cannot warm up the Kotlin daemon: no daemon state: %w", err)
	}
	if st.Fingerprint != fp {
		return fmt.Errorf("cannot warm up the Kotlin daemon: the running daemon does not match the current compiler jar")
	}
	if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), kotlinDaemonDialTimeout); err != nil {
		return fmt.Errorf("cannot warm up the Kotlin daemon: it is not listening on port %d: %w", st.Port, err)
	} else {
		conn.Close()
	}
	dir := c.warmupDir()
	if err := os.MkdirAll(filepath.Join(dir, "classes"), 0755); err != nil {
		return fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "kapt"), 0755); err != nil {
		return fmt.Errorf("cannot create the warmup dir %s: %w", dir, err)
	}
	srcPath := filepath.Join(dir, "Warmup.kt")
	if err := os.WriteFile(srcPath, []byte(kotlinDaemonWarmupSource), 0644); err != nil {
		return fmt.Errorf("cannot write the warmup source %s: %w", srcPath, err)
	}
	argsFile := filepath.Join(dir, "kotlinc.args")
	args := []string{
		"--out", getShortPath(filepath.Join(dir, "classes")),
		"--cp", strings.Join(shortPaths(classpath), getCpSeparator()),
		"--kapt-cp", getShortPath(kaptClasspath),
		"--kapt-out", getShortPath(filepath.Join(dir, "kapt")),
		"--jvm-target", "1.8",
		"--kotlin-ver", utils.DefaultKtVersion,
		"--src", getShortPath(srcPath),
	}
	if err := writeArgsFile(argsFile, args); err != nil {
		return fmt.Errorf("cannot write the warmup args file %s: %w", argsFile, err)
	}
	// The first compile loads the compiler: give it the
	// first-compile budget, not the warm one.
	code, output, reqErr := c.compileRequest(st.Port, argsFile, kotlinDaemonCompileTimeoutFirst)
	if reqErr != nil {
		return fmt.Errorf("warmup compile did not answer: %w", reqErr)
	}
	if code != 0 {
		c.feedOutput(output)
		return fmt.Errorf("warmup compile failed (exit %d) — see the compiler errors above", code)
	}
	c.markWarm(st)
	return nil
}

// ensureRunning starts the daemon when no live one matches the
// fingerprint, then waits for its state file. It reports whether
// this call started it. A daemon that is already running with the
// right fingerprint is left alone.
func (c *kotlinDaemonClient) ensureRunning(fp string) (started bool, err error) {
	if st, err := c.readState(); err == nil && st.Fingerprint == fp {
		if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), kotlinDaemonDialTimeout); err == nil {
			conn.Close()
			return false, nil
		}
	}
	if err := os.MkdirAll(c.dir(), 0755); err != nil {
		return false, fmt.Errorf("cannot create the Kotlin daemon directory %s: %w", c.dir(), err)
	}
	if err := c.spawnDaemon(fp); err != nil {
		return false, err
	}
	return true, nil
}

// spawnDaemon starts the daemon JVM detached (it outlives the CLI
// — the idle timeout is what stops it) and waits for its state
// file to appear with our fingerprint AND our nonce: the daemon
// writes the nonce the client passed (--nonce) into the state
// file, so a stale file from a crashed daemon (same fingerprint,
// dead port) can never be mistaken for this start's readiness —
// without the nonce the wait dialed the dead port until the
// 60s start timeout while the fresh daemon was still booting.
func (c *kotlinDaemonClient) spawnDaemon(fp string) error {
	token, err := jarsecurity.MintToken(jarsecurity.JarIDKotlinDriver)
	if err != nil {
		return fmt.Errorf("cannot mint the daemon startup token: %w", err)
	}
	extraFiles, tokenEnv, cleanup, err := jarsecurity.TokenChildSetup(token)
	if err != nil {
		return err
	}
	nonceBytes := make([]byte, 16)
	if _, err := rand.Read(nonceBytes); err != nil {
		cleanup()
		return fmt.Errorf("cannot mint the daemon start nonce: %w", err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	// The daemon JVM gets the same pinned temp dir as every other
	// compiler JVM (see kotlinTempDir): without -Djava.io.tmpdir
	// a phone JVM falls back to the Termux JDK's compiled-in
	// /data/data/com.termux/files/usr/tmp, which this app cannot
	// write — the exact failure the Xtend fix (2143062) proved.
	tmpDir, err := kotlinTempDir(c.fs)
	if err != nil {
		cleanup()
		return err
	}
	javaArgs := []string{"-Dfile.encoding=UTF-8", "-Djava.io.tmpdir=" + tmpDir}
	// The daemon runs K2JVMCompiler + kapt in-process, so it needs
	// the same --add-opens the cold AixfyC spawn gets — but NOT
	// TieredStopAtLevel=1: the daemon's whole point is a warm JVM,
	// and capping the JIT would keep it permanently slow.
	javaArgs = append(javaArgs, kotlinCompilerAddOpensArgs(c.javaMajor)...)
	javaArgs = append(javaArgs,
		"-cp", c.aixfycJar,
		"com.riaddeveloper.aixfy.kotlincompiler.AixfyDaemonKt",
		"--state-file", c.stateFile(),
		"--fingerprint", fp,
		"--nonce", nonce,
		"--idle-seconds", strconv.Itoa(kotlinDaemonIdleSeconds),
		"--max-compiles", strconv.Itoa(kotlinDaemonMaxCompiles),
		"--max-lifetime-seconds", strconv.Itoa(kotlinDaemonMaxLifetimeSec),
	)
	// The daemon's stdout/stderr go to its own log file, never to
	// the build's terminal: a daemon that outlives the CLI must
	// not hold the terminal open, and its "listening on …" line
	// is not build output.
	logF, err := os.OpenFile(c.logFile(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		cleanup()
		return fmt.Errorf("cannot open the Kotlin daemon log %s: %w", c.logFile(), err)
	}
	defer logF.Close()
	// On Android the java exe is the JVM bridge (fs.JavaExe); the
	// daemon argv starts with a dash flag, so no --javac marker
	// translation applies — exactly like the cold AixfyC spawn.
	cmd := exec.Command(c.javaExe, javaArgs...)
	cmd.Env = append(append([]string(nil), os.Environ()...), tokenEnv...)
	cmd.Env = appendKotlinDaemonUTF8Env(cmd.Env)
	cmd.ExtraFiles = extraFiles
	cmd.Stdout = logF
	cmd.Stderr = logF
	cmd.SysProcAttr = daemonSysProcAttr()
	if err := cmd.Start(); err != nil {
		cleanup()
		return fmt.Errorf("cannot start the Kotlin daemon JVM: %w", err)
	}
	cleanup()
	deadline := time.Now().Add(kotlinDaemonStartTimeout)
	for time.Now().Before(deadline) {
		if st, err := c.readState(); err == nil && st.Fingerprint == fp && st.Nonce == nonce {
			if conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), kotlinDaemonDialTimeout); err == nil {
				conn.Close()
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("the Kotlin daemon did not listen within %s (see %s)", kotlinDaemonStartTimeout, c.logFile())
}

// stopDaemon asks a running daemon to stop. Best effort: a daemon
// that is already gone, or that refuses, is left to its idle
// timeout — never fail a build over stopping one.
func (c *kotlinDaemonClient) stopDaemon(st *kotlinDaemonState, fp string) {
	if st == nil || st.Fingerprint != fp {
		return
	}
	_ = c.stopRequest(st.Port)
}

// stop stops the daemon named by the state file, whatever its
// fingerprint is (the `kotlin-daemon stop` command path).
// Idempotent: a daemon that is not running is already stopped.
// A stale state file (daemon dead) is cleared.
func (c *kotlinDaemonClient) stop() error {
	st, err := c.readState()
	if err != nil {
		return nil
	}
	if err := c.stopRequest(st.Port); err != nil {
		_ = os.Remove(c.stateFile())
		return nil
	}
	return nil
}

// status reports the daemon: the state it recorded, whether
// anything answers on its port, and whether its fingerprint
// matches the compiler jar + Java this client knows (fpKnown is
// false when the jar or Java could not be resolved, so status
// still reports liveness instead of failing). err is non-nil
// only when no state file exists at all.
func (c *kotlinDaemonClient) status() (st *kotlinDaemonState, listening bool, fpKnown bool, fpMatches bool, err error) {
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
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(st.Port), kotlinDaemonDialTimeout)
	if err != nil {
		return st, false, fpKnown, fpMatches, nil
	}
	conn.Close()
	listening = true
	return st, listening, fpKnown, fpMatches, nil
}

// kotlinCompilerAddOpensArgs is the --add-opens set the Kotlin
// compiler needs on Java 9+ (kapt reaches into jdk.compiler).
// One copy, shared by the cold AixfyC spawn, the KaptCli fallback,
// the daemon spawn, and the test Kotlin compile (test.go) — a new
// open must be added here only. Java 8 and older need none.
func kotlinCompilerAddOpensArgs(javaMajor int) []string {
	if javaMajor < 9 {
		return nil
	}
	return []string{
		"--add-opens=jdk.compiler/com.sun.tools.javac.util=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.file=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.main=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.jvm=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.processing=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.comp=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.api=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.tree=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.parser=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.code=ALL-UNNAMED",
		"--add-opens=jdk.compiler/com.sun.tools.javac.model=ALL-UNNAMED",
	}
}

// appendKotlinDaemonUTF8Env appends LC_ALL=C.UTF-8 when the
// inherited locale is not UTF-8 already — the same rule
// ProcessRunner applies to child JVMs (see
// pkg/utils/process_runner.go jvmUTF8Env). The daemon JVM must
// run UTF-8 like every other child JVM.
func appendKotlinDaemonUTF8Env(env []string) []string {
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
