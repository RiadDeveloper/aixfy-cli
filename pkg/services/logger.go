package services

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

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

type Logger struct {
	Debug         bool
	isTaskRunning bool
	hasTaskLogged bool
	taskTitle     string
	taskStart     time.Time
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
}

// JSONFormat is the process-wide switch for --format=json: the
// cobra PersistentPreRun sets it before any command builds its
// Logger, and NewLogger copies it. A package var (not a flag on
// Logger) because every command constructs its Logger locally
// through NewLogger.
var JSONFormat bool

func NewLogger() *Logger {
	return &Logger{JSON: JSONFormat}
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
	b, err := json.Marshal(map[string]string{"level": level, "message": msg})
	if err != nil {
		fmt.Println(msg)
		return
	}
	fmt.Println(string(b))
}

func (l *Logger) Dbg(msg string) {
	if l.Debug {
		l.Log(msg, color.BlueString("⚙ debug "))
	}
}

func (l *Logger) Info(msg string) {
	l.Log(msg, color.CyanString("ℹ info  "))
}

func (l *Logger) Warn(msg string) {
	l.Log(msg, color.YellowString("⚠ warn  "))
}

func (l *Logger) Err(msg string) {
	l.Log(msg, color.RedString("✗ error "))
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

		var prefix string
		var msg string

		if warnRegex.MatchString(trimmed) {
			prefix = color.YellowString("⚠ warn  ")
			msg = replaceFirst(warnRegex, trimmed)
		} else if infoRegex.MatchString(trimmed) {
			// Checked before errRegex: a D8 "Info: Unexpected error
			// while reading ..." line is info, not an error — the
			// word "error" inside it must survive untouched.
			prefix = color.CyanString("ℹ info  ")
			msg = replaceFirst(infoRegex, trimmed)
		} else if errRegex.MatchString(trimmed) {
			prefix = color.RedString("✗ error ")
			msg = replaceFirst(errRegex, trimmed)
		} else if exceptionRegex.MatchString(trimmed) {
			prefix = color.RedString("✗ error ")
			msg = trimmed
		} else if dbgRegex.MatchString(trimmed) {
			if !l.Debug {
				continue
			}
			prefix = color.BlueString("⚙ debug ")
			msg = replaceFirst(dbgRegex, trimmed)
		} else {
			prefix = "        "
			msg = trimmed
		}

		l.Log(strings.TrimRight(msg, "\r\n"), prefix)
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
	if l.JSON {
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

	// JSON mode: one object per line, no task decoration, no
	// cursor escapes — the app's parser reads level + message.
	if l.JSON {
		l.logJSON(jsonLevel(pref), strings.TrimRight(message, "\r\n"))
		return
	}

	if !l.hasTaskLogged && l.isTaskRunning && stdoutIsTTY() {
		// Overwrite the "..." line
		fmt.Print("\033[1A\033[2K")
		fmt.Printf("%s %s %s\n", color.New(color.FgHiBlack).Sprint("╭─"), color.CyanString("⚙️ "), color.New(color.Bold).Sprint(l.taskTitle))
		l.hasTaskLogged = true
	}

	if l.isTaskRunning {
		pref = color.New(color.FgHiBlack).Sprint("│  ") + pref
	}

	fmt.Println(pref + strings.TrimRight(message, "\r\n"))
}

func (l *Logger) StartTask(title string) {
	if l.Discard {
		return
	}
	if l.JSON {
		if l.isTaskRunning {
			l.logJSON("warn", "StartTask called while a task is already running — ignoring")
			return
		}
		l.isTaskRunning = true
		l.taskTitle = title
		l.taskStart = time.Now()
		b, err := json.Marshal(map[string]any{"event": "task_start", "task": title})
		if err == nil {
			fmt.Println(string(b))
		}
		return
	}
	if l.isTaskRunning {
		// A stray StartTask used to panic and hide the real error,
		// mirroring the old StopTask behaviour. Like StopTask's
		// no-op-when-idle, a double start is a warning and a
		// no-op: the already-running task keeps its title.
		l.Warn("StartTask called while a task is already running — ignoring")
		return
	}
	l.taskStart = time.Now()
	l.isTaskRunning = true
	l.taskTitle = title

	fmt.Printf("  %s %s %s\n", color.CyanString("⚙️ "), title, color.New(color.FgHiBlack).Sprint("..."))
}

func (l *Logger) StopTask(success ...bool) {
	if l.Discard {
		return
	}
	// P0-1: callers (e.g. deps RunSync) sometimes reach StopTask on an
	// error path after the task was already stopped. A panic there
	// hides the real error, so a stray StopTask is a silent no-op.
	if !l.isTaskRunning {
		return
	}

	ok := true
	if len(success) > 0 {
		ok = success[0]
	}

	elapsed := time.Since(l.taskStart).Seconds()
	if l.JSON {
		b, err := json.Marshal(map[string]any{"event": "task_done", "task": l.taskTitle, "ok": ok, "elapsed_s": elapsed})
		if err == nil {
			fmt.Println(string(b))
		}
		l.isTaskRunning = false
		l.hasTaskLogged = false
		return
	}
	timeStr := fmt.Sprintf("(%.2fs)", elapsed)

	var line string
	if l.hasTaskLogged {
		status := color.GreenString("✓ Done")
		if !ok {
			status = color.RedString("✗ Failed")
		}
		line = fmt.Sprintf("%s %s %s", color.New(color.FgHiBlack).Sprint("╰─"), status, color.New(color.FgHiBlack).Sprint(timeStr))
	} else if stdoutIsTTY() {
		// No logs happened during the task. Clear the starting task line.
		fmt.Print("\033[1A\033[2K")
		statusIcon := color.GreenString("✓")
		if !ok {
			statusIcon = color.RedString("✗")
		}
		line = fmt.Sprintf("  %s %s %s", statusIcon, l.taskTitle, color.New(color.FgHiBlack).Sprint(timeStr))
	}

	// On a non-TTY with nothing logged, line stays "": there is no
	// start line to rewrite and no summary to print, so print
	// nothing. fmt.Println("") used to emit a stray blank line
	// for every quiet task in piped output.
	if line != "" {
		fmt.Println(line)
	}
	l.isTaskRunning = false
	l.hasTaskLogged = false
}
