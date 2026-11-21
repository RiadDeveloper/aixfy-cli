package services

import (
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
}

func NewLogger() *Logger {
	return &Logger{}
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

func (l *Logger) Log(message string, prefix ...string) {
	pref := ""
	if len(prefix) > 0 {
		pref = prefix[0]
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
