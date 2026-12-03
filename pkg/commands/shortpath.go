package commands

import (
	"path/filepath"
	"strings"
)

// shortPaths shortens each path for the OS path limit before it is handed
// to a Java tool. On Windows it maps to 8.3 short names (via
// getShortPath); elsewhere it returns the input unchanged. A path that
// does not exist yet (an output file) is returned unchanged —
// shortening is best-effort, and the tools still get a valid path.
//
// Java/Kotlin source files — and .aidl files, which the aidl tool
// likewise only accepts by their exact ".aidl" suffix — are never
// shortened: GetShortPathName uppercases (and truncates to 3 chars)
// the extension — ".java" becomes ".JAV", ".aidl" becomes ".AID" —
// and javac/kotlinc/aidl accept a source file only when its name
// ends in ".java"/".kt"/".kts"/".aidl", case-sensitively, so the
// shortened path is rejected with "invalid flag" and the build fails
// even for short project paths. Restoring the extension case does
// not work either: the 8.3 name is a different name (".JAV" is 3
// chars, ".java" is 4), so the patched path resolves to no file.
// Every other path (jars, dirs, argfiles) is still shortened: those
// tools open them by path and never check the suffix.
//
// A source file that is left unshortened still gets the long-path
// warning (see maybeWarnLongSourcePath): without it a >200-char
// source path would fail inside javac with no aixfy guidance,
// because the getShortPath call that used to emit the warning is
// the very call skipped here.
func shortPaths(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		if isSourceFile(p) {
			maybeWarnLongSourcePath(p)
			out[i] = p
			continue
		}
		out[i] = getShortPath(p)
	}
	return out
}

// isSourceFile reports whether path is a Java/Kotlin/AIDL source
// file — the files javac/kotlinc/aidl check by suffix. The match is
// case-insensitive: a file already named ".JAVA" is broken for javac
// regardless of shortening, and must still not be shortened.
func isSourceFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".java", ".kt", ".kts", ".aidl":
		return true
	default:
		return false
	}
}

// argsFileRef builds the "@file" reference for a JVM argfile: the
// path itself is shortened (8.3 on Windows) before the "@" is
// added. The JVM opens the argfile with plain Win32 file APIs, so
// a project path deep enough that the argfile path exceeds MAX_PATH
// fails that step with a file-not-found error — while the processor
// and kotlinc steps on the same build work, because their argfiles
// were shortened. Shortening only the paths *inside* the file is
// not enough: the @file path itself must be short too (A2-L5 — the
// desugar and R8 argfiles were passed unshortened). An .args file
// is never a source file, so the extension case that forbids
// shortening .java/.kt/.aidl does not apply here.
func argsFileRef(argsFile string) string {
	return "@" + getShortPath(argsFile)
}

// shortPathWarnThreshold is the length above which a path
// GetShortPathName could not shorten is worth warning about:
// Windows MAX_PATH is 260, and javac/kotlinc append file names to
// the paths they are handed, so a 200+ character path that stays
// long is likely to fail inside the Java tool with a
// path-too-long error instead.
const shortPathWarnThreshold = 200

// warnShortPathNoop, when set, is called with a path that
// getShortPath could not shorten although it is long enough to
// risk MAX_PATH failures (Windows only — see path_windows.go).
// NewBuildCommand wires it to the build logger; nil disables the
// warning. getShortPath itself stays a pure path function, and on
// non-Windows it is never called at all.
var warnShortPathNoop func(path string)

// shortPathNoopNeedsWarning reports whether a path
// GetShortPathName left unchanged is long enough that the Java
// tools it is handed to may still hit MAX_PATH. The comparison is
// case-insensitive: a shortening that only changed letter case
// shortened nothing.
func shortPathNoopNeedsWarning(original, shortened string) bool {
	return len(original) > shortPathWarnThreshold && strings.EqualFold(original, shortened)
}
