package utils

import "strings"

// IsStackTraceLine reports whether a line of subprocess output is
// one frame of a Java/Kotlin stack trace (or its "... N more"
// tail). Tool failures used to dump the whole trace into the
// terminal — hundreds of frames naming Gradle/compiler internals
// the user cannot act on (phone, 2026-12-17: embedded Gradle died
// on a missing tmpdir and the terminal filled with frames). The
// display paths fold these lines away unless -v/--verbose is on;
// the exception header and "Caused by:" lines are NOT frames and
// always show, because they carry the actual cause.
//
// The shape is strict so ordinary output survives: a trimmed
// "at <token>(...)" where the token has no spaces and contains a
// dot (a qualified method name, module prefix included:
// "java.base/java.lang.Thread.run(Thread.java:...)"). A sentence
// like "at home (something)" has a space in the token and is not
// a frame.
func IsStackTraceLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "... ") && strings.HasSuffix(trimmed, " more") {
		mid := strings.TrimSuffix(strings.TrimPrefix(trimmed, "... "), " more")
		if mid != "" {
			digits := true
			for _, c := range mid {
				if c < '0' || c > '9' {
					digits = false
					break
				}
			}
			if digits {
				return true
			}
		}
	}
	if !strings.HasPrefix(trimmed, "at ") || !strings.HasSuffix(trimmed, ")") {
		return false
	}
	rest := trimmed[len("at "):]
	idx := strings.Index(rest, "(")
	if idx <= 0 {
		return false
	}
	token := rest[:idx]
	return !strings.ContainsAny(token, " \t") && strings.Contains(token, ".")
}

// StripStackTraceLines removes stack-trace frame lines from a
// captured tool output, returning the cleaned text and how many
// lines were dropped. Cause lines ("Caused by: ...", the
// exception header, Gradle's "* What went wrong:" block) stay.
func StripStackTraceLines(output string) (string, int) {
	lines := strings.Split(output, "\n")
	kept := lines[:0]
	dropped := 0
	for _, line := range lines {
		if IsStackTraceLine(line) {
			dropped++
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n"), dropped
}
