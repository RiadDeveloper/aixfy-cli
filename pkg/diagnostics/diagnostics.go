// Package diagnostics turns raw compiler output into clean, actionable
// error reports. javac and kotlinc print long, noisy logs; this package
// pulls out the real errors (file, line, message) and attaches a short
// hint telling the developer what to do about each one.
package diagnostics

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Diagnostic is one parsed compiler error with a hint on how to fix it.
type Diagnostic struct {
	File    string
	Line    int
	Col     int
	Message string
	Hint    string
	// Warning is true for a compiler warning (javac `warning:` / kotlinc
	// `w:`). Warnings are tracked separately from errors: they must
	// never be printed under "What went wrong" as if they caused a
	// failed build.
	Warning bool
}

// hintRule maps an error pattern to a human-readable fix.
type hintRule struct {
	re   *regexp.Regexp
	hint string
}

var hintRules = []hintRule{
	{regexp.MustCompile(`cannot find symbol`), "Check the spelling, or add the missing import. If it comes from a library, add the library to `dependencies:` in aixfy.yml and run `aixfy sync`."},
	{regexp.MustCompile(`package .* does not exist`), "The library is missing. Add it to `dependencies:` in aixfy.yml and run `aixfy sync`."},
	{regexp.MustCompile(`class file has wrong version`), "The class was compiled with a newer JDK than the one building now. Check your JDK with `aixfy doctor`."},
	{regexp.MustCompile(`cannot access`), "A class file is missing or unreadable. Run `aixfy clean` and rebuild."},
	{regexp.MustCompile(`';' expected|illegal start of expression|reached end of file while parsing|not a statement`), "Syntax error on this line — check brackets, semicolons and quotes."},
	{regexp.MustCompile(`unreported exception`), "Add `throws` to the method, or wrap the call in try/catch."},
	{regexp.MustCompile(`incompatible types|Type mismatch`), "The value has the wrong type for this place — check the assigned value or the method signature."},
	{regexp.MustCompile(`method does not override or implement`), "Remove the @Override, or fix the method signature so it matches the parent."},
	{regexp.MustCompile(`Unresolved reference`), "Check the spelling, or add the missing import. If it comes from a library, add it to `dependencies:` in aixfy.yml and run `aixfy sync`."},
	// Xtend/Xtext phrasings for the same unresolved-name error:
	// "The method or field foo is undefined", "Couldn't resolve
	// reference to 'Foo'".
	{regexp.MustCompile(`is undefined|Couldn't resolve reference`), "Check the spelling, or add the missing import. If it comes from a library, add it to `dependencies:` in aixfy.yml and run `aixfy sync`."},
	{regexp.MustCompile(`OutOfMemoryError`), "The build ran out of memory. Close other apps and try again."},
	{regexp.MustCompile(`invalid (source|target) release`), "Your JDK does not support this Java version. Check your JDK with `aixfy doctor`."},
	{regexp.MustCompile(`duplicate class`), "Two libraries provide the same class. Exclude one of them in aixfy.yml (`excludes:`)."},
	{regexp.MustCompile(`already defined`), "Something with this name already exists in this class — rename one of them."},
	{regexp.MustCompile(`annotation .* is not applicable|annotation type not applicable`), "The annotation is on the wrong kind of element (class, method or field) — move it to where it belongs."},
	{regexp.MustCompile(`no suitable method found|no suitable constructor found`), "No method with these argument types exists — check the argument types and order."},
	{regexp.MustCompile(`cannot be applied to given types`), "The arguments do not match any version of this method — check their types and order."},
	{regexp.MustCompile(`The source file doesn't exist`), "A file the build needs is missing. If it is the extension icon, put an icon.png in the assets/ folder; if it is an asset, check the `assets:` list in aixfy.yml."},
}

func hintFor(message string) string {
	for _, r := range hintRules {
		if r.re.MatchString(message) {
			return r.hint
		}
	}
	return ""
}

// javac: src/com/example/MyExt.java:12: error: cannot find symbol
var javacRe = regexp.MustCompile(`^(.+\.java):(\d+): (error|warning): (.*)$`)

// kotlinc: e: src/com/example/MyExt.kt: (12, 5): Unresolved reference: foo
var kotlincRe = regexp.MustCompile(`^([ew]): (.+\.kt): \((\d+), (\d+)\): (.*)$`)

// kotlinc also prints the colon form: e: src/com/example/MyExt.kt:12:5: Unresolved reference: foo
var kotlincColonRe = regexp.MustCompile(`^([ew]): (.+\.kt):(\d+):(\d+): (.*)$`)

// AixfyC relays kotlinc messages in its own shape (see
// KotlinCompiler.kt msgCollector): the severity is the log
// prefix, the message comes first and the location trails as a
// parenthetical — "warn  'var year: Int' is deprecated.
// Deprecated in Java. (/path/to/Foo.kt:27:33)". There is no "w:"
// marker, so neither kotlinc form above matches it. The message
// group is greedy, so a message containing parentheses still
// resolves to the LAST parenthetical — the location. Line/column
// may be -1 when kotlinc has no position; those stay -1 and
// Format omits them.
var aixfyMsgRe = regexp.MustCompile(`^(warn|warning|error)\s+(.*) \(([^()]*\.(?:kt|java)):(-?\d+):(-?\d+)\)$`)

// R8/D8/Gradle failures have no file:line form of their own — they
// surface as prefixed lines ("R8: ...", "D8: ...") or Gradle's
// "FAILURE: ..." / "Execution failed for task ..." headers. Match
// those prefixes so the failure is reported as a structured error
// instead of falling through to the generic processor-file pattern
// (or being dropped as noise).
var toolErrorRe = regexp.MustCompile(`^(?:R8|D8):\s+(.+)$`)
var gradleErrorRe = regexp.MustCompile(`^(?:FAILURE: Build failed with an exception\.?|Execution failed for task '[^']+'\.?|What went wrong:?)\s*(.*)$`)

// javac context lines that follow an error, e.g. "  symbol:   variable foo"
var javacContextRe = regexp.MustCompile(`^\s+(symbol|location|reason):\s+(.*)$`)

// The annotation processor reports some errors without a line number or
// an "error:" tag, e.g. "/path/to/assets/icon.png: The source file
// doesn't exist." — just a file path, a colon and a message.
// The compiler sometimes prefixes the line with its own level tag, e.g.
// "error error: /path/icon.png: The source file doesn't exist." —
// allow any number of leading "error"/"warning" tags before the path.
var processorFileRe = regexp.MustCompile(`^(?:(?:error|warning):?\s+)*(\S+\.[a-zA-Z0-9]+): (.+)$`)

// Xtend issues arrive as a file line followed by a "line: message"
// line, e.g. (verified live against the AixfyXtend driver):
//
//	ERROR: \tXtendTest.xtend - /path/to/XtendTest.xtend
//	16: The method or field unknownVariable is undefined
//
// Warnings print the same shape with a WARNING: tag. The log4j
// header line before each issue ("9 [main] ERROR ...XtendBatchCompiler
// - ") carries no message and matches no pattern, so it is ignored;
// the known engine noise ("The string resource
// '_UI_DiagnosticRoot_diagnostic' could not be located") matches
// nothing either. One issue is logged twice by the engine, so
// diagnostics are deduped by file+line+message.
var xtendIssueRe = regexp.MustCompile(`^(ERROR|WARNING):\s+(.+\.xtend)\s+-\s+(.+)$`)
var xtendMsgRe = regexp.MustCompile(`^(\d+):\s+(.+)$`)

// errorWords marks a processor-style "path: message" line as an error
// rather than an informational log line.
var errorWords = []string{
	"doesn't exist", "does not exist", "not found", "cannot", "failed",
	"unable to", "missing", "error",
}

// Collector feeds on compiler output lines and extracts structured errors.
type Collector struct {
	errors   []Diagnostic
	warnings []Diagnostic
	// pending is the error whose javac block is still open. javac prints
	// an error as a block: the error line, then the source line, a caret
	// line, and symbol/location context lines. pendingLines counts how
	// many more lines the block may span (at most ~4).
	pending      *Diagnostic
	pendingLines int
	// xtendPending is an Xtend issue file line waiting for its
	// "line: message" line. seenXtend dedupes the issue the engine
	// logs twice (same file+line+message).
	xtendPending *xtendIssue
	seenXtend    map[string]bool
}

// xtendIssue is the file half of an Xtend diagnostic, waiting for
// its message line.
type xtendIssue struct {
	file    string
	warning bool
}

// javac error summary, e.g. "1 error" or "3 errors".
var errorSummaryRe = regexp.MustCompile(`^\d+ errors?$`)

// NewCollector returns an empty collector.
func NewCollector() *Collector {
	return &Collector{seenXtend: make(map[string]bool)}
}

// add records one parsed diagnostic with its hint, on the errors
// or the warnings list. Every Feed branch used to repeat these four
// lines (build the Diagnostic, hintFor, append to the right list).
func (c *Collector) add(file string, line, col int, msg string, warning bool) {
	d := Diagnostic{File: file, Line: line, Col: col, Message: msg, Warning: warning}
	d.Hint = hintFor(msg)
	if warning {
		c.warnings = append(c.warnings, d)
	} else {
		c.errors = append(c.errors, d)
	}
}

// addXtend records one parsed Xtend issue, unless the engine already
// logged the identical issue (it logs each one twice).
func (c *Collector) addXtend(file string, line int, msg string, warning bool) {
	key := fmt.Sprintf("%s|%d|%s", file, line, msg)
	if c.seenXtend[key] {
		return
	}
	c.seenXtend[key] = true
	c.add(file, line, 0, msg, warning)
}

// Feed parses one output line. javac prints each error as a block — the
// error line, then the source line, a caret line, and symbol/location
// context lines — so lines after an error line belong to that error until
// a new error, the "N error(s)" summary, or the end of the block.
func (c *Collector) Feed(line string) {
	// An Xtend issue is two lines: a file line, then a
	// "line: message" line. Complete a pending file line here;
	// anything else cancels it and is processed normally below.
	if c.xtendPending != nil {
		p := c.xtendPending
		c.xtendPending = nil
		if m := xtendMsgRe.FindStringSubmatch(line); m != nil {
			ln, _ := strconv.Atoi(m[1])
			c.addXtend(p.file, ln, strings.TrimSpace(m[2]), p.warning)
			return
		}
	}

	// An Xtend file line starts a new issue — it also ends any open
	// javac block, like any other new error line.
	if m := xtendIssueRe.FindStringSubmatch(line); m != nil {
		c.pending = nil
		c.xtendPending = &xtendIssue{file: strings.TrimSpace(m[3]), warning: m[1] == "WARNING"}
		return
	}

	if c.pending != nil {
		if m := javacContextRe.FindStringSubmatch(line); m != nil {
			c.pending.Message += fmt.Sprintf(" (%s: %s)", m[1], m[2])
			return
		}
		// A new error or the summary line ends the block; anything else
		// (source snippet, caret line) is part of it. A processor,
		// R8/D8 or Gradle error printed inside the block is a new
		// error of its own, not block content — the pending window
		// clears for those too, and the line falls through to be
		// processed as a new error below.
		if javacRe.MatchString(line) || kotlincRe.MatchString(line) || kotlincColonRe.MatchString(line) || aixfyMsgRe.MatchString(line) || errorSummaryRe.MatchString(line) || processorFileRe.MatchString(line) || toolErrorRe.MatchString(line) || gradleErrorRe.MatchString(line) {
			c.pending = nil
		} else {
			c.pendingLines--
			if c.pendingLines <= 0 {
				c.pending = nil
			}
			return
		}
	}

	if m := javacRe.FindStringSubmatch(line); m != nil {
		ln, _ := strconv.Atoi(m[2])
		warning := m[3] == "warning"
		c.add(m[1], ln, 0, strings.TrimSpace(m[4]), warning)
		if !warning {
			c.pending = &c.errors[len(c.errors)-1]
			c.pendingLines = 4
		}
		return
	}

	if m := kotlincRe.FindStringSubmatch(line); m != nil {
		ln, _ := strconv.Atoi(m[3])
		col, _ := strconv.Atoi(m[4])
		c.add(m[2], ln, col, strings.TrimSpace(m[5]), m[1] == "w")
		return
	}

	// kotlinc colon form: e: file.kt:12:5: message
	if m := kotlincColonRe.FindStringSubmatch(line); m != nil {
		ln, _ := strconv.Atoi(m[3])
		col, _ := strconv.Atoi(m[4])
		c.add(m[2], ln, col, strings.TrimSpace(m[5]), m[1] == "w")
		return
	}

	// AixfyC-relayed kotlinc message: "warn  <message> (file:line:col)".
	if m := aixfyMsgRe.FindStringSubmatch(line); m != nil {
		ln, _ := strconv.Atoi(m[4])
		col, _ := strconv.Atoi(m[5])
		c.add(m[3], ln, col, strings.TrimSpace(m[2]), m[1] == "warn" || m[1] == "warning")
		return
	}

	// R8/D8 and Gradle failures: no file, just a prefixed message.
	if m := toolErrorRe.FindStringSubmatch(line); m != nil {
		msg := strings.TrimSpace(m[1])
		if msg != "" {
			c.add("", 0, 0, msg, false)
			return
		}
	}
	if m := gradleErrorRe.FindStringSubmatch(line); m != nil {
		msg := strings.TrimSpace(m[1])
		if msg != "" {
			c.add("", 0, 0, msg, false)
			return
		}
	}

	// Annotation-processor error without a line number: "path: message".
	// Only treat it as an error when the message reads like one, so
	// ordinary "path: info" lines are ignored.
	if m := processorFileRe.FindStringSubmatch(line); m != nil {
		msg := strings.TrimSpace(m[2])
		lower := strings.ToLower(msg)
		for _, w := range errorWords {
			if strings.Contains(lower, w) {
				c.add(m[1], 0, 0, msg, false)
				return
			}
		}
	}
}

// Errors returns the collected errors in order (warnings excluded).
func (c *Collector) Errors() []Diagnostic {
	return c.errors
}

// Warnings returns the collected compiler warnings in order.
func (c *Collector) Warnings() []Diagnostic {
	return c.warnings
}

// HasWarnings reports whether any warning was collected.
func (c *Collector) HasWarnings() bool {
	return len(c.warnings) > 0
}

// HasErrors reports whether any error was collected.
func (c *Collector) HasErrors() bool {
	return len(c.errors) > 0
}

// HintForError maps a raw Go error (usually from a failed subprocess) to a
// human-readable fix. Returns "" when there is no known mapping.
func HintForError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	// A missing src/AndroidManifest.xml already names the file and
	// the fix in the error itself (`aixfy create` or copy one into
	// src/) — the generic "file missing" hint below would only
	// contradict it (`aixfy clean` cannot create the file), so no
	// hint here. Must come first: the wrapped os error also matches
	// "no such file or directory".
	case strings.Contains(msg, "AndroidManifest.xml is missing"):
		return ""
	case strings.Contains(msg, "executable file not found") && strings.Contains(msg, "javac"):
		return "javac was not found — a JDK is not installed or not on PATH. Install a JDK 17+ and run `aixfy doctor`."
	case strings.Contains(msg, "executable file not found") && strings.Contains(msg, "java"):
		return "java was not found — a JDK/JRE is not installed or not on PATH. Install a JDK 17+ and run `aixfy doctor`."
	case strings.Contains(msg, "executable file not found"):
		return "A required tool was not found on PATH. Run `aixfy doctor` to see what is missing."
	case strings.Contains(msg, "no such file or directory"):
		return "A file the build needs is missing. Run `aixfy clean` and rebuild, or `aixfy doctor` to check the setup."
	case strings.Contains(msg, "permission denied"):
		return "The build was denied access to a file or folder. Check the folder permissions."
	}
	return ""
}

// Format returns one error as a readable block, e.g.:
//
//	src/com/example/MyExt.java:12 — cannot find symbol (symbol: variable foo)
//	   Hint: Check the spelling, or add the missing import...
func Format(d Diagnostic) string {
	loc := d.File
	if d.Line > 0 {
		loc = fmt.Sprintf("%s:%d", d.File, d.Line)
		if d.Col > 0 {
			loc = fmt.Sprintf("%s:%d", loc, d.Col)
		}
	}
	out := d.Message
	if loc != "" {
		out = loc + " — " + d.Message
	}
	if d.Hint != "" {
		out += "\n   Hint: " + d.Hint
	}
	return out
}
