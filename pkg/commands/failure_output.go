package commands

import (
	"fmt"
	"strings"
	"sync"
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
func failureTail(label, output string) string {
	lines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
		return fmt.Sprintf("\n%s: (the tool printed nothing)", label)
	}
	if len(lines) <= failureTailLines {
		return fmt.Sprintf("\n%s (last %d lines; the full output was printed above as it ran):\n%s",
			label, len(lines), strings.Join(lines, "\n"))
	}
	return fmt.Sprintf("\n%s (last %d of %d lines; the full output was printed above as it ran):\n%s",
		label, failureTailLines, len(lines), strings.Join(lines[len(lines)-failureTailLines:], "\n"))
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
