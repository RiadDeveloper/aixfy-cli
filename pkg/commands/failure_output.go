package commands

import (
	"fmt"
	"strings"
	"sync"

	"aixfy/pkg/utils"
)

// failureTailLines is how many lines of a failed tool's output
// the error repeats: the tail, where the actual failure is.
// The whole output already streamed to the terminal as the tool
// ran, so echoing all of it again in the error printed every
// line twice (a Gradle resolve failure could repeat hundreds
// of lines). There is no full-output log file for these tools
// (the cmake path keeps its own logs in the build dir), so the
// note points at the output printed above instead.
const failureTailLines = 40

// failureTail renders the tail of a failed tool's captured
// output for its error message, labelled with how much was
// cut. label names the output ("compiler output", "Gradle
// output").
//
// Stack-trace frames are stripped first (unless -v/--verbose):
// a failing JVM tool's tail is otherwise 40 frames of tool
// internals with the cause scrolled off the top — exactly the
// giant dump the phone showed for the embedded-Gradle tmpdir
// failure (2026-12-17). Cause lines ("Caused by: ...", the
// exception header, Gradle's "* What went wrong:" block) are
// not frames and stay, and the header says how many frame
// lines were hidden and how to see them.
func failureTail(label, output string) string {
	hidden := 0
	if !verboseFlag {
		output, hidden = utils.StripStackTraceLines(output)
	}
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if hidden > 0 {
		// Drop blank lines the strip left behind (a trace
		// block between two cause lines), so the tail is
		// all content.
		kept := lines[:0]
		for _, line := range lines {
			if strings.TrimSpace(line) != "" {
				kept = append(kept, line)
			}
		}
		lines = kept
	}
	if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
		lines = nil
	}
	hiddenNote := ""
	if hidden > 0 {
		hiddenNote = fmt.Sprintf("; %d stack-trace lines hidden — run with -v (--verbose) for the full trace", hidden)
	}
	if len(lines) == 0 {
		if hidden > 0 {
			return fmt.Sprintf("\n%s: (only a stack trace%s)", label, hiddenNote)
		}
		return fmt.Sprintf("\n%s: (the tool printed nothing)", label)
	}
	if len(lines) <= failureTailLines {
		return fmt.Sprintf("\n%s (last %d lines%s):\n%s",
			label, len(lines), hiddenNote, strings.Join(lines, "\n"))
	}
	return fmt.Sprintf("\n%s (last %d of %d lines%s):\n%s",
		label, failureTailLines, len(lines), hiddenNote, strings.Join(lines[len(lines)-failureTailLines:], "\n"))
}

// gradleFailureCause extracts the human cause lines from a
// failed Gradle run's output: the "* What went wrong:" block,
// any "Caused by:" lines, and the launcher's own error line.
// Frames, the "* Try:" advice (which tells the user to run
// Gradle flags they cannot pass through Aixfy) and progress
// chatter are left out. At most five lines, deduplicated, in
// output order — the "why" of the clean error below.
func gradleFailureCause(output string) []string {
	var causes []string
	seen := map[string]bool{}
	add := func(line string) {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "> ")
		if line == "" || seen[line] || len(causes) >= 5 {
			return
		}
		seen[line] = true
		causes = append(causes, line)
	}
	lines := strings.Split(output, "\n")
	var deepest string
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case line == "* What went wrong:":
			// The block runs until a blank line or the next
			// "* ..." section header.
			for _, next := range lines[i+1:] {
				next = strings.TrimSpace(next)
				if next == "" || strings.HasPrefix(next, "* ") {
					break
				}
				add(next)
			}
		case strings.HasPrefix(line, "Caused by:"):
			// Only the deepest cause joins the summary: the
			// chain between the headline and the root cause
			// is Gradle service-construction plumbing.
			deepest = line
		case strings.HasPrefix(line, "Aixfy Gradle Launcher failed:"):
			add(strings.TrimSpace(strings.TrimPrefix(line, "Aixfy Gradle Launcher failed:")))
		}
	}
	if deepest != "" && !seen[deepest] {
		causes = append(causes, deepest)
	}
	// Headline + root cause is the clean summary; a longer
	// What-went-wrong block keeps its first two lines.
	if len(causes) > 3 {
		causes = append(causes[:2], causes[len(causes)-1])
	}
	return causes
}

// gradleFailureError is the clean terminal error for a failed
// dependency resolution: what failed, why (Gradle's own cause
// lines), what to do, then the cleaned output tail. It
// replaces the old "gradle build failed: exit status 1" plus
// 40 lines of stack frames.
func gradleFailureError(err error, output string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "dependency resolution failed (Gradle): %v", err)
	if causes := gradleFailureCause(output); len(causes) > 0 {
		b.WriteString("\nWhy:")
		for _, cause := range causes {
			fmt.Fprintf(&b, "\n  %s", cause)
		}
	}
	b.WriteString("\nWhat to do: " + gradleFailureHint(output))
	if !verboseFlag {
		b.WriteString(" For the full Gradle output and stack trace, run again with -v (--verbose).")
		// The tail prints exactly once, here: the live stream
		// shows progress lines only outside -v (gradleStreamLine),
		// so this is the first time the failure block appears.
		// In -v the full output already streamed live, and
		// repeating its tail printed every line twice (phone,
		// 2026-12-18).
		b.WriteString(failureTail("Gradle output", stripGradleNoise(output)))
	}
	return fmt.Errorf("%s", b.String())
}

// gradleFailureHint picks the "what to do" advice from the
// failure output itself, most specific first. Coordinates and
// network are named only when the output proves them: the
// phone's cacerts failure (our missing trust store) used to
// blame the user's coordinates and connection, which sent
// debugging in exactly the wrong direction.
func gradleFailureHint(output string) string {
	lower := strings.ToLower(output)
	switch {
	case strings.Contains(lower, "trustanchors") ||
		strings.Contains(lower, "cacerts does not exist") ||
		strings.Contains(lower, "lib/security/cacerts") ||
		strings.Contains(lower, "pkix") ||
		strings.Contains(lower, "sslhandshake") ||
		strings.Contains(lower, "unable to find valid certification path"):
		return "this is an Aixfy toolchain problem (the Java trust store is missing or broken), not your dependency coordinates or network. Update or reinstall Aixfy, then build again; if it still fails, run with -v and report the output."
	case strings.Contains(lower, "java.io.tmpdir") ||
		strings.Contains(lower, "could not create service") ||
		strings.Contains(lower, "locktimeout") ||
		strings.Contains(lower, "could not create parent directory"):
		return "this is an Aixfy toolchain problem, not your project. Update or reinstall Aixfy, then build again; if it still fails, run with -v and report the output."
	case strings.Contains(lower, "401") || strings.Contains(lower, "403") ||
		strings.Contains(lower, "unauthorized") || strings.Contains(lower, "forbidden"):
		return "a repository refused the download (401/403). Check the repository credentials for these dependencies, then build again."
	case strings.Contains(lower, "could not find") ||
		strings.Contains(lower, "no cached version") ||
		strings.Contains(lower, "404"):
		return "check the dependency coordinates in aixfy.yml (group, name and version) and the repositories they come from, then build again."
	case strings.Contains(lower, "unknownhost") ||
		strings.Contains(lower, "connectexception") ||
		strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout") ||
		strings.Contains(lower, "429") || strings.Contains(lower, "503") ||
		strings.Contains(lower, "unsupported or unrecognized ssl"):
		return "check your network connection and that the dependency repositories are reachable, then build again."
	default:
		return "read the Why lines above; if the coordinates in aixfy.yml look right, run again with -v and report the output."
	}
}

// gradleStreamLine reports whether a streamed Gradle line is
// progress the user should see live outside -v. Everything
// else — the FAILURE block, cause chain, BUILD FAILED — is
// captured and shown once in the clean summary, instead of
// streaming in full and then repeating as a tail.
func gradleStreamLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(trimmed, "Aixfy Gradle Launcher: Preparing"),
		strings.HasPrefix(trimmed, "Aixfy Gradle Launcher: Offline"),
		strings.HasPrefix(trimmed, "Aixfy Gradle Launcher: Starting"),
		strings.HasPrefix(trimmed, "Aixfy Gradle Launcher: Connecting"),
		strings.HasPrefix(trimmed, "> Task "),
		strings.HasPrefix(trimmed, "Resolving download"),
		strings.HasPrefix(trimmed, "Gradle: "):
		return true
	}
	return false
}

// stripGradleNoise removes the SLF4J binding warnings from a
// captured Gradle output: the live stream already folds them
// (gradleNoiseLine in deps.go), but the captured string the
// failure tail repeats still carried all six lines.
func stripGradleNoise(output string) string {
	lines := strings.Split(output, "\n")
	kept := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "SLF4J(") ||
			strings.HasPrefix(trimmed, "AIXFY-DL-") ||
			(!verboseFlag && gradleTryLine(line)) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// gradleNoiseLine reports whether a streamed Gradle line is
// advice the user cannot act on through Aixfy and should not
// see outside -v: Gradle's "* Try:" block ("Run with
// --stacktrace...", "Get more help at https://help.gradle.org")
// names flags there is no way to pass here. The cause block
// above it ("* What went wrong:") still prints.
func gradleTryLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return trimmed == "* Try:" ||
		strings.HasPrefix(trimmed, "> Run with --") ||
		strings.HasPrefix(trimmed, "> Get more help at ")
}

// lineCollector gathers a tool's output lines for failureTail.
// The lines arrive from ProcessRunner's stdout and stderr drain
// goroutines; the runner serialises its callback, and the mutex
// here keeps the collector safe on its own terms too — a plain
// slice append from both streams was a real data race (the
// Xtend compiler writes diagnostics to both). The Gradle
// failureTail needs no collector: its output string comes from
// runCombined's single drain goroutine, read only after the
// drain finished.
type lineCollector struct {
	mu    sync.Mutex
	lines []string
}

func (c *lineCollector) add(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, line)
}

// snapshot returns a copy of the lines collected so far.
func (c *lineCollector) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

// joined renders the collected lines as one string, the shape
// failureTail takes.
func (c *lineCollector) joined() string {
	return strings.Join(c.snapshot(), "\n")
}
