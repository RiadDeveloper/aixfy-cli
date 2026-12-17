package services

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

// stdoutIsTTY reports whether stdout is a terminal. Cursor-movement
// escapes are only meaningful on a TTY; when output is piped or
// redirected they leak into the captured text as raw garbage.
func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// cursorEscapesOK reports whether cursor-movement escapes (the
// task start-line rewrite, the live progress \r rewrite) may be
// used: a real terminal, colour not forced off (--color=false
// and NO_COLOR both land in color.NoColor), and TERM not dumb.
// A dumb terminal or a plain-output request must get plain
// lines, never raw escape garbage.
func cursorEscapesOK() bool {
	return stdoutIsTTY() && !color.NoColor && os.Getenv("TERM") != "dumb"
}

type Logger struct {
	Debug         bool
	isTaskRunning bool
	taskTitle     string
	taskWhy       string
	taskStart     time.Time
	// mu guards the task state and the live-progress line: Log is
	// already called from concurrent drain goroutines (ProcessRunner
	// streams stdout/stderr in two goroutines), and the task
	// heartbeat below adds a third caller — without it the task
	// fields race. Every method that touches them takes it; the
	// print itself happens under it too, so two concurrent lines
	// can never interleave mid-line.
	mu sync.Mutex
	// lastLogAt is the last time any line was logged (or a task
	// started): the heartbeat only speaks after a full interval
	// of silence, so a chatty task never gets a "still working"
	// line stapled onto its own output.
	lastLogAt time.Time
	// hbStop/hbDone own the task heartbeat goroutine: StartTask
	// creates them, StopTask closes hbStop and waits on hbDone.
	hbStop chan struct{}
	hbDone chan struct{}
	// hbInterval overrides the heartbeat interval (tests only —
	// production always uses defaultTaskHeartbeatAfter).
	hbInterval time.Duration
	// progressLen is the rune length of the live progress line
	// currently on screen (0 when none): Progress pads shorter
	// rewrites with spaces so no ANSI erase is needed, and the
	// next Log ends the line before printing.
	progressLen int
	// lastPipedProgressAt is the last time a throttled progress
	// line was printed on a pipe (see ProgressThrottled):
	// piped output gets a full line, never a \r rewrite, and at
	// most one every pipedProgressInterval.
	lastPipedProgressAt time.Time
	// pipedProgressInterval overrides the piped progress throttle
	// (tests only — production always uses
	// defaultPipedProgressInterval).
	pipedProgressInterval time.Duration
	// JSON, when true, makes Log/StartTask/StopTask emit one JSON
	// object per line instead of human text — the machine-readable
	// output mode for the Android app's log parser
	// (--format=json). It changes only the sink: no build logic
	// reads it, and the default (false) output is byte-identical
	// to before. Set from services.JSONFormat by NewLogger.
	JSON bool
	// Discard, when true, makes Log drop every message instead of
	// printing it. NewDiscardingLogger builds one: the safe
	// default when a caller passes a nil logger to a service
	// (D-P2-2) — the service can warn on its own paths without
	// panicking and without printing to a caller that asked for
	// no logger at all.
	Discard bool
	// DataStdout, when true, reserves stdout for data the
	// caller prints itself (the ci --dry-run workflow YAML, the
	// copy blocks XML): every log line — warnings and errors
	// included, JSON form included — goes to stderr instead, so
	// the data on stdout stays pipeable and uncorrupted.
	DataStdout bool
	// stackNoteShown records that ParseAndLog already printed its
	// one "stack trace hidden" note for this run: folded frames
	// must not each print the note (that would be its own flood).
	// Guarded by mu.
	stackNoteShown bool
	// warned is every distinct message passed to Warn, in order:
	// the end-of-build warnings recap reads it back, so a tool
	// warning printed inline mid-build is not lost in the
	// scrollback. warnLog lines from subprocess output
	// (ParseAndLog) are NOT recorded here — the diagnostics
	// collector already owns those, and recording them too
	// would show the same compiler warning twice in the recap.
	// warnedSet dedups by exact text (warnOnce does the same at
	// the call site; the logger is the second layer, for the
	// callers that warn directly).
	warned    []string
	warnedSet map[string]bool
}

// defaultTaskHeartbeatAfter is the silence after which a running
// task reports it is still working: short enough that a build never
// looks stuck (the user's 2026-12-09 complaint was minutes of
// silence after the Gradle sync), long enough that no ordinary
// phase fires it more than a couple of times.
const defaultTaskHeartbeatAfter = 15 * time.Second

// JSONFormat is the process-wide switch for --format=json: the
// cobra PersistentPreRun sets it before any command builds its
// Logger, and NewLogger copies it. A package var (not a flag on
// Logger) because every command constructs its Logger locally
// through NewLogger.
var JSONFormat bool

// Verbose is the process-wide switch for -v/--verbose, set by
// the root PersistentPreRun before any command builds its
// Logger and copied by NewLogger — the same shape as
// JSONFormat. Before this, each command had to remember
// lgr.Debug = verboseFlag by hand, and the ones that forgot
// (clean, jetify, the daemon commands, ...) made -v a silent
// no-op there.
var Verbose bool

func NewLogger() *Logger {
	return &Logger{JSON: JSONFormat, Debug: Verbose}
}

// NewDiscardingLogger returns a Logger that silently drops every
// message (Warn/Err/Info/Log/ParseAndLog all funnel through Log).
// Services default a nil logger to one of these, so a caller that
// passes no logger never panics on a warn path and never gets
// output it did not ask for.
func NewDiscardingLogger() *Logger {
	return &Logger{Discard: true}
}

// ansiRe strips ANSI colour escapes, so a JSON line never carries
// colour codes even if a caller enabled JSON without disabling
// colour first.
var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

// jsonLevel derives the machine-readable level from the human
// prefix the call sites already pass (info/warn/error/debug);
// a bare log line (compiler output, no prefix) is "log".
func jsonLevel(prefix string) string {
	p := ansiRe.ReplaceAllString(prefix, "")
	switch {
	case strings.Contains(p, "error"):
		return "error"
	case strings.Contains(p, "warn"):
		return "warn"
	case strings.Contains(p, "info"):
		return "info"
	case strings.Contains(p, "debug"):
		return "debug"
	default:
		return "log"
	}
}

// logJSON writes one JSON object for a log line. Encoding errors
// cannot happen for a string map, so a failure falls back to the
// plain line instead of dropping the message.
func (l *Logger) logJSON(level, msg string) {
	l.logJSONTo(os.Stdout, level, msg)
}

func (l *Logger) logJSONTo(w io.Writer, level, msg string) {
	b, err := json.Marshal(map[string]string{"level": level, "message": msg})
	if err != nil {
		fmt.Fprintln(w, msg)
		return
	}
	fmt.Fprintln(w, string(b))
}

// logWriter is where a normal log line goes: stdout, unless
// stdout is reserved for data (DataStdout).
func (l *Logger) logWriter() io.Writer {
	if l.DataStdout {
		return os.Stderr
	}
	return os.Stdout
}

// The line markers: one quiet glyph per severity, no
// "info/warn/error" prefix words — the glyph and its colour say
// it, and the message gets the whole line. Detail facts get a
// dim middle dot; warnings and errors keep their ⚠/✗ so they
// still stand out in a scrollback. Every marker is two spaces
// of indent plus glyph plus space, so message text always
// starts in the same column, inside a task or out.
func detailMarker() string { return "  " + color.New(color.FgHiBlack).Sprint("·") + " " }
func warnMarker() string   { return "  " + color.YellowString("⚠") + " " }
func errorMarker() string  { return "  " + color.RedString("✗") + " " }
func debugMarker() string  { return "  " + color.BlueString("·") + " " }

func (l *Logger) Dbg(msg string) {
	if l.Debug {
		l.logLevel(l.logWriter(), "debug", debugMarker(), color.New(color.FgHiBlack).Sprint(msg))
	}
}

// MarkActivity records that the running task produced output even
// though nothing was printed: a subprocess line folded away as
// known noise (see BuildCommand.logLine) still means the child is
// alive, so the heartbeat's silence clock must not pretend the
// task went quiet — otherwise the fold itself manufactures a
// "Still working" line next to the child's own heartbeat. A stuck
// child prints nothing, so a genuinely silent task still beats.
func (l *Logger) MarkActivity() {
	if l.Discard {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastLogAt = time.Now()
	utils.MarkOutputActivity()
}

func (l *Logger) Info(msg string) {
	l.logLevel(l.logWriter(), "info", detailMarker(), msg)
}

func (l *Logger) Warn(msg string) {
	// Record the warning for the end-of-build recap (see the
	// warned field). A discarding logger records nothing — its
	// caller asked for no output at all, and the recap is
	// output. The nil-receiver behaviour is unchanged (Log
	// panics on nil, as before).
	if l != nil && !l.Discard {
		l.mu.Lock()
		if l.warnedSet == nil {
			l.warnedSet = make(map[string]bool)
		}
		already := l.warnedSet[msg]
		if !already {
			l.warnedSet[msg] = true
			l.warned = append(l.warned, msg)
		}
		l.mu.Unlock()
		if already {
			// The identical warning already printed once this
			// run (two resolver layers warn about the same
			// cached file's checksum, 2026-12-17): printing it
			// again is pure flood. The recap already dedups;
			// the inline print does too now.
			l.MarkActivity()
			return
		}
	}
	l.logLevel(l.logWriter(), "warn", warnMarker(), msg)
}

// Warnings returns the distinct messages passed to Warn, in the
// order they first appeared — the tool warnings of this run, for
// the end-of-build recap. A nil or discarding logger has none.
// The returned slice is a copy: the caller may not mutate the
// logger's record.
func (l *Logger) Warnings() []string {
	if l == nil || l.Discard {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.warned) == 0 {
		return nil
	}
	out := make([]string, len(l.warned))
	copy(out, l.warned)
	return out
}

// Err prints an error line. Errors go to stderr, like every
// other tool: a script capturing stdout (a report, a workflow,
// blocks XML) must never find an error mixed into the data.
// The one exception is JSON mode, where the error is one JSON
// object in the machine-readable log stream on stdout — the
// Android app's parser reads that stream — unless stdout is
// reserved for data (DataStdout), where it goes to stderr in
// JSON form too.
func (l *Logger) Err(msg string) {
	if l.Discard {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.JSON && !l.DataStdout {
		l.printLocked(os.Stdout, "error", errorMarker(), msg)
		return
	}
	l.printLocked(os.Stderr, "error", errorMarker(), msg)
}

var (
	// warnRegex/errRegex stay unanchored on purpose: javac reports
	// "path:line: error: ..." / "path:line: warning: ...", with the
	// severity mid-line, and those must still show as errors/warnings.
	warnRegex      = regexp.MustCompile(`(?i)(warning:?\s+){1,2}`)
	errRegex       = regexp.MustCompile(`(?i)(error:?\s+){1,2}`)
	exceptionRegex = regexp.MustCompile(`(?i)(exception:?\s+)`)
	dbgRegex       = regexp.MustCompile(`(?i)((note:?\s+)|(debug:?\s+)){1,2}`)
	// infoRegex is anchored to the line start on purpose: D8/R8 put
	// the severity first ("Info: ..."), but the message itself can
	// contain the word "error" ("Info: Unexpected error while
	// reading ..."), which must NOT be mistaken for an error line.
	// It is also checked before errRegex below, for the same reason.
	infoRegex = regexp.MustCompile(`^(?i)(info:?\s+){1,2}`)
)

// replaceFirst strips only the first match of re in s — the severity
// marker itself — leaving later occurrences, which are part of the
// message, intact. ReplaceAllString used to strip every occurrence,
// so "warning: disk warning: low space" came out as "disk low space".
func replaceFirst(re *regexp.Regexp, s string) string {
	loc := re.FindStringIndex(s)
	if loc == nil {
		return s
	}
	return s[:loc[0]] + s[loc[1]:]
}

func (l *Logger) ParseAndLog(chunk string) {
	lines := strings.Split(chunk, "\n")
	for _, el := range lines {
		trimmed := strings.TrimSpace(el)
		if trimmed == "" {
			continue
		}
		// A stack-trace frame from a failing tool (Gradle,
		// kotlinc, R8/D8, the processor, ...) is folded away
		// unless -v/--verbose is on: the terminal showed
		// hundreds of frames naming tool internals on the
		// phone (2026-12-17), burying the cause. The exception
		// header and "Caused by:" lines are not frames and
		// still print, and one note per run says how to get
		// the full trace. The frame still marks the task
		// active — the child is alive and talking.
		if !l.Debug && utils.IsStackTraceLine(trimmed) {
			l.MarkActivity()
			l.mu.Lock()
			shown := l.stackNoteShown
			l.stackNoteShown = true
			l.mu.Unlock()
			if !shown && !l.Discard {
				l.Info("Stack trace hidden — run again with -v (--verbose) to see the full trace")
			}
			continue
		}

		var prefix string
		var level string
		var msg string

		if warnRegex.MatchString(trimmed) {
			prefix = warnMarker()
			level = "warn"
			msg = replaceFirst(warnRegex, trimmed)
		} else if infoRegex.MatchString(trimmed) {
			// Checked before errRegex: a D8 "Info: Unexpected error
			// while reading ..." line is info, not an error — the
			// word "error" inside it must survive untouched.
			prefix = detailMarker()
			level = "info"
			msg = replaceFirst(infoRegex, trimmed)
		} else if errRegex.MatchString(trimmed) {
			prefix = errorMarker()
			level = "error"
			msg = replaceFirst(errRegex, trimmed)
		} else if exceptionRegex.MatchString(trimmed) {
			prefix = errorMarker()
			level = "error"
			msg = trimmed
		} else if dbgRegex.MatchString(trimmed) {
			if !l.Debug {
				continue
			}
			prefix = debugMarker()
			level = "debug"
			msg = replaceFirst(dbgRegex, trimmed)
		} else {
			// A plain subprocess line: no glyph, text aligned
			// with the detail lines around it.
			prefix = "    "
			level = "log"
			msg = trimmed
		}

		l.logLevel(l.logWriter(), level, prefix, strings.TrimRight(msg, "\r\n"))
	}
}

// Prompt prints an interactive prompt (no trailing newline — the
// user types on the same line). In JSON mode the prompt goes to
// stderr instead of stdout, so stdout stays one JSON object per
// line for the machine-readable consumer (the Android app's log
// parser); a prompt on stdout would break that contract. A
// discarding logger prints nothing at all.
func (l *Logger) Prompt(msg string) {
	if l.Discard {
		return
	}
	if l.JSON || l.DataStdout {
		fmt.Fprint(os.Stderr, msg)
		return
	}
	fmt.Print(msg)
}

func (l *Logger) Log(message string, prefix ...string) {
	// A discarding logger drops everything, including JSON lines
	// and task decoration — it is the nil-logger default.
	if l.Discard {
		return
	}
	pref := ""
	if len(prefix) > 0 {
		pref = prefix[0]
	}
	l.logLevel(l.logWriter(), jsonLevel(pref), pref, message)
}

// logLevel is the one print path: level is the machine-readable
// severity for JSON mode, pref the human marker rendered before
// the message. Callers that know their severity (Info, Warn,
// Err, Dbg, ParseAndLog) pass it directly instead of encoding it
// in a prefix word for jsonLevel to fish back out.
func (l *Logger) logLevel(w io.Writer, level, pref, message string) {
	if l.Discard {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.printLocked(w, level, pref, message)
}

// logLocked is a bare log line with the mutex held: the state
// reads/writes and the print happen as one critical section, so
// concurrent callers (drain goroutines, the task heartbeat) can
// never interleave mid-line or race the task fields.
func (l *Logger) logLocked(message string) {
	l.printLocked(l.logWriter(), "log", "", message)
}

// printLocked renders one line. The progress-line ending only
// ever touches stdout, where that line lives.
func (l *Logger) printLocked(w io.Writer, level, pref, message string) {
	message = strings.TrimRight(message, "\r\n")

	// JSON mode: one object per line, no task decoration, no
	// cursor escapes — the app's parser reads level + message.
	// Colour codes never ride along, even when a caller coloured
	// part of the message for the human rendering.
	if l.JSON {
		// Blank lines are human spacing; the JSON stream has no
		// use for an empty message object.
		if message == "" {
			return
		}
		l.logJSONTo(w, level, ansiRe.ReplaceAllString(message, ""))
		l.lastLogAt = time.Now()
		utils.MarkOutputActivity()
		return
	}

	// A live progress line is on screen (no trailing newline):
	// end it first, so this line starts on a fresh line.
	if l.progressLen > 0 {
		fmt.Println()
		l.progressLen = 0
	}

	// A bare line inside a task (compiler output, progress,
	// heartbeat) indents to sit under the phase header; a line
	// that brought its own marker already carries its indent.
	if pref == "" && l.isTaskRunning && message != "" {
		pref = "  "
	}

	fmt.Fprintln(w, pref+message)
	l.lastLogAt = time.Now()
	utils.MarkOutputActivity()
}

// ruleWidth is the width of the header/summary rule: wide
// enough to frame the output, narrow enough for a phone
// terminal in portrait.
const ruleWidth = 56

// Header prints a command title over a rule — the frame the
// phases below it hang from:
//
//	Aixfy build
//	────────────────────────────────────────────────────────
//
// Human rendering only: in JSON mode the task_start events
// already carry the structure, and a title line would be one
// more object for the app's parser to skip.
func (l *Logger) Header(title string) {
	if l.Discard || l.JSON {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.logWriter()
	fmt.Fprintln(w, color.New(color.Bold).Sprint(title))
	fmt.Fprintln(w, color.New(color.FgHiBlack).Sprint(strings.Repeat("─", ruleWidth)))
	l.lastLogAt = time.Now()
	utils.MarkOutputActivity()
}

// Rule prints the closing rule under a summary block. Human
// rendering only, like Header.
func (l *Logger) Rule() {
	if l.Discard || l.JSON {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintln(l.logWriter(), color.New(color.FgHiBlack).Sprint(strings.Repeat("─", ruleWidth)))
	l.lastLogAt = time.Now()
	utils.MarkOutputActivity()
}

// StartTask opens a phase: one header line naming the work.
// The header prints immediately and stays — no cursor rewrite
// when the first detail line lands — so a terminal, a pipe and
// the Android app's line-by-line terminal all show exactly the
// same structure.
func (l *Logger) StartTask(title string) {
	l.startTask(title, "")
}

// StartTaskWhy is StartTask with the reason on the same line:
// "▸ Compile — turning your code into bytecode". The why is
// plain human language for what the phase is for, so a reader
// who has never seen a build still knows what is happening
// and why it takes the time it takes.
func (l *Logger) StartTaskWhy(title, why string) {
	l.startTask(title, why)
}

func (l *Logger) startTask(title, why string) {
	if l.Discard {
		return
	}
	l.mu.Lock()
	if l.isTaskRunning {
		// A stray StartTask used to panic and hide the real error,
		// mirroring the old StopTask behaviour. Like StopTask's
		// no-op-when-idle, a double start is a warning and a
		// no-op: the already-running task keeps its title.
		l.mu.Unlock()
		if l.JSON {
			l.logJSON("warn", "StartTask called while a task is already running — ignoring")
		} else {
			l.Warn("StartTask called while a task is already running — ignoring")
		}
		return
	}
	l.isTaskRunning = true
	l.taskTitle = title
	l.taskWhy = why
	l.taskStart = time.Now()
	l.lastLogAt = l.taskStart
	utils.MarkOutputActivity()
	isJSON := l.JSON
	l.mu.Unlock()

	if isJSON {
		event := map[string]any{"event": "task_start", "task": title}
		if why != "" {
			event["why"] = why
		}
		if b, err := json.Marshal(event); err == nil {
			fmt.Fprintln(l.logWriter(), string(b))
		}
	} else {
		line := color.CyanString("▸") + " " + color.New(color.Bold).Sprint(title)
		if why != "" {
			line += color.New(color.FgHiBlack).Sprint(" — " + why)
		}
		fmt.Fprintln(l.logWriter(), line)
	}
	l.startTaskHeartbeat()
}

// taskHeartbeatAfter is the heartbeat interval: the 15s default,
// or the test override.
func (l *Logger) taskHeartbeatAfter() time.Duration {
	if l.hbInterval > 0 {
		return l.hbInterval
	}
	return defaultTaskHeartbeatAfter
}

// startTaskHeartbeat launches the watchdog for the running task:
// while the task runs with no logged line for a full interval, a
// "Still working: <title> (<elapsed> elapsed)" line goes out
// through Log, repeating until the task ends. A task that keeps
// logging never fires it; a fast task ends before the first tick.
// The goroutine only ever prints while the task is still running
// (checked under the mutex), so a heartbeat can never land after
// the task's Done line.
func (l *Logger) startTaskHeartbeat() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hbStop != nil {
		return
	}
	l.hbStop = make(chan struct{})
	l.hbDone = make(chan struct{})
	stop, done := l.hbStop, l.hbDone
	go l.taskHeartbeatLoop(stop, done)
}

func (l *Logger) taskHeartbeatLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	interval := l.taskHeartbeatAfter()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case tick := <-ticker.C:
			l.mu.Lock()
			if !l.isTaskRunning {
				l.mu.Unlock()
				return
			}
			// Single heartbeat owner: while a child process
			// heartbeat is registered (a SlowNote compile, a
			// Gradle resolve) it speaks for the wait, naming
			// the step — this task heartbeat stands down so
			// the two never print competing lines. The shared
			// activity clock counts too: output from any path
			// (download progress, a parallel phase) is not
			// silence.
			if utils.ChildHeartbeatActive() {
				l.mu.Unlock()
				continue
			}
			if time.Since(l.lastLogAt) < interval || time.Since(utils.LastOutputActivity()) < interval {
				l.mu.Unlock()
				continue
			}
			msg := fmt.Sprintf("Still working: %s (%s elapsed)", l.taskTitle, tick.Sub(l.taskStart).Round(time.Second))
			// The heartbeat line itself must not reset the silence
			// clock: logLocked stamps lastLogAt with now, and the
			// next tick would then compare against the heartbeat's
			// own print time — a razor's-edge comparison that
			// randomly skipped beats (1m0s, 1m15s, [90s missing],
			// 1m45s, ... on the 2026-12-09 PC log). Restore the
			// pre-heartbeat value, so beats fire every interval
			// while the task stays silent; a real log line still
			// resets the clock through logLocked as before.
			prevLogAt := l.lastLogAt
			prevShared := utils.LastOutputActivity()
			l.printLocked(l.logWriter(), "log", detailMarker(), msg)
			l.lastLogAt = prevLogAt
			utils.SetOutputActivity(prevShared)
			l.mu.Unlock()
		}
	}
}

// stopTaskHeartbeat signals the watchdog to exit and waits for it:
// called without holding the mutex (the goroutine takes it to
// print), so a heartbeat in flight finishes before StopTask
// prints the Done line and no line can slip in after it.
func (l *Logger) stopTaskHeartbeat() {
	l.mu.Lock()
	stop, done := l.hbStop, l.hbDone
	l.hbStop = nil
	l.hbDone = nil
	l.mu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	if done != nil {
		<-done
	}
}

// StopTask closes the phase with its verdict and its time:
//
//	✓ Compile · 1.68s
//	✗ Compile failed · 1.68s
//
// It always prints, quiet phase or chatty, terminal or pipe:
// the header line above it is already on screen either way,
// and a phase with no closing line reads as a hang in a pipe
// or the app's terminal, where the old cursor rewrite could
// never run.
func (l *Logger) StopTask(success ...bool) {
	if l.Discard {
		return
	}
	// P0-1: callers (e.g. deps RunSync) sometimes reach StopTask on an
	// error path after the task was already stopped. A panic there
	// hides the real error, so a stray StopTask is a silent no-op.
	l.mu.Lock()
	if !l.isTaskRunning {
		l.mu.Unlock()
		return
	}

	ok := true
	if len(success) > 0 {
		ok = success[0]
	}

	elapsed := time.Since(l.taskStart)
	title := l.taskTitle
	hadProgress := l.progressLen > 0
	l.progressLen = 0
	isJSON := l.JSON
	l.isTaskRunning = false
	l.taskWhy = ""
	l.mu.Unlock()

	// Wait out the heartbeat before printing the verdict: a
	// heartbeat in flight must finish first, or its line lands
	// after it. The wait holds no lock (the goroutine needs it).
	l.stopTaskHeartbeat()

	if isJSON {
		b, err := json.Marshal(map[string]any{"event": "task_done", "task": title, "ok": ok, "elapsed_s": elapsed.Seconds()})
		if err == nil {
			fmt.Println(string(b))
		}
		return
	}

	// A live progress line is on screen (no trailing newline):
	// end it before the verdict line.
	if hadProgress {
		fmt.Println()
	}

	mark := color.GreenString("✓")
	verdict := title
	if !ok {
		mark = color.RedString("✗")
		verdict = title + " " + color.RedString("failed")
	}
	fmt.Fprintf(l.logWriter(), "  %s %s %s\n", mark, verdict,
		color.New(color.FgHiBlack).Sprint("· "+formatTaskElapsed(elapsed)))
}

// formatTaskElapsed renders a phase time the way the summary
// reads it: seconds with two decimals while that stays short,
// then minutes once a phase runs long (a cold sync), so the
// number never needs counting digits.
func formatTaskElapsed(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return d.Round(100 * time.Millisecond).String()
}

// LiveProgress reports whether an in-place progress line can be
// shown: a real terminal, not JSON mode (one JSON object per line)
// and not a discarding logger. Callers use it to pick the live
// form (one rewriting summary line) over the plain form (one line
// per event).
func (l *Logger) LiveProgress() bool {
	return !l.Discard && !l.JSON && !l.DataStdout && cursorEscapesOK()
}

// defaultPipedProgressInterval is the fastest a throttled
// progress line may repeat on piped output: one full line every
// ~2s. A pipe (or the Android app, which reads line by line) can
// never show a \r rewrite, so the progress display degrades to
// these spaced full lines instead of the per-file flood.
const defaultPipedProgressInterval = 2 * time.Second

// Progress rewrites the current terminal line in place with msg
// (carriage return, no newline): the live download summary. A
// no-op unless LiveProgress. The line is padded with spaces to
// erase a longer previous line, so no ANSI erase sequence is
// needed — plain \r works on cmd.exe too. The next Log (or
// ProgressDone, or StopTask) ends the line before printing, so a
// live line can never swallow a real log line.
func (l *Logger) Progress(msg string) {
	if !l.LiveProgress() {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	msg = detailMarker() + msg
	r := utf8.RuneCountInString(msg)
	pad := ""
	if l.progressLen > r {
		pad = strings.Repeat(" ", l.progressLen-r)
	}
	fmt.Print("\r" + msg + pad)
	l.progressLen = r
	// A progressing download is not silence: stamp both clocks
	// so neither heartbeat fires over the live line.
	l.lastLogAt = time.Now()
	utils.MarkOutputActivity()
}

// ProgressThrottled renders one progress line in the form the
// output can show: on a TTY it rewrites the line in place
// (Progress — the caller throttles that to ~5/s); on a pipe it
// prints a full line, but at most once per ~2s, so a download
// never floods piped output or the app's line-by-line terminal
// with a line per file. In JSON mode the line is one JSON object,
// throttled the same way. A discarding logger prints nothing.
// The first call in a phase always prints; ProgressDone resets
// the throttle so the next phase starts fresh.
func (l *Logger) ProgressThrottled(msg string) {
	if l.Discard {
		return
	}
	if l.LiveProgress() {
		l.Progress(msg)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	interval := l.pipedProgressInterval
	if interval <= 0 {
		interval = defaultPipedProgressInterval
	}
	now := time.Now()
	// Even a throttled-out call means work is progressing:
	// stamp the activity clocks so no heartbeat fires over it.
	l.lastLogAt = now
	utils.MarkOutputActivity()
	if !l.lastPipedProgressAt.IsZero() && now.Sub(l.lastPipedProgressAt) < interval {
		return
	}
	l.lastPipedProgressAt = now
	l.logLocked(msg)
}

// ProgressDone ends a live progress line (if one is on screen) and
// prints msg as a normal log line. When no live line is active it
// just logs — so callers do not need to track which form they used.
func (l *Logger) ProgressDone(msg string) {
	l.mu.Lock()
	if l.progressLen > 0 {
		fmt.Print("\r" + strings.Repeat(" ", l.progressLen) + "\r")
		l.progressLen = 0
	}
	l.lastPipedProgressAt = time.Time{}
	l.mu.Unlock()
	l.logLevel(l.logWriter(), "log", detailMarker(), msg)
}
