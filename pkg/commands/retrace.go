package commands

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// `aixfy retrace` — map an obfuscated stack trace back to the
// original class and method names, using the mapping file a shrunk
// build saved next to the .aix (see mappingPathForAix in build.go).
//
// R8 and ProGuard obfuscate names, so a crash report from a
// shipped extension reads like `at a.a(Unknown Source)` —
// useless on its own. The mapping file is the Rosetta stone for
// exactly one build: it lists every original -> obfuscated name
// that build produced. `aixfy retrace` reads a stack trace (a
// file, or stdin when piped) and prints the same trace with the
// original names restored, so the crash points at real code.
//
// Usage: `aixfy retrace [trace-file] [--mapping file.mapping.txt]`
// — with no trace file the trace is read from stdin (piped, not a
// terminal: `adb logcat -d | aixfy retrace`); with no --mapping
// the single *.mapping.txt in out/ is used.
//
// ENGINE: R8's own Retrace, not a Go reimplementation. The bundled
// d8.jar ships `com.android.tools.r8.retrace.Retrace` with a CLI
// main (`retrace <proguard-map> [stack-trace-file]`), and it reads
// ProGuard-format mapping files — which is what both shrinkers
// write (R8's --pg-map-output and ProGuard's -printmapping emit
// the same format, verified live on real builds of both). It is
// the tool Google built for exactly this: it disambiguates
// overloaded methods by line number where the trace has one,
// expands inlined frames, and passes lines it cannot parse
// through unchanged. A hand-rolled Go parser would get the easy
// cases right and silently pick the WRONG original for an
// overloaded obfuscated method — the common case here, because
// the build strips LineNumberTable from shipped classes, so real
// traces carry no line numbers to disambiguate with. ProGuard
// ships no retrace tooling of its own in the bundled jar (zero
// `retrace` classes in proguard-7.10.0.jar), so R8's Retrace is
// the one engine for both shrinkers. Verified feasible live
// 2026-11-29 against the bundled R8 9.5.33 on synthetic input
// before wiring it in (see the feature log).
//
// OUTPUT DISCIPLINE: stdout carries ONLY the retraced trace, so
// it stays pipeable (`aixfy retrace crash.txt > fixed.txt`).
// Everything else — errors, the "which mapping" note — goes to
// stderr. Two consequences, both deliberate:
//
//   - The spawn is plain os/exec, not utils.ProcessRunner: the
//     runner funnels the child's stdout AND stderr through one
//     LogCallback, which would mix R8's stderr into the retraced
//     trace on stdout. Here stdout and stderr are wired straight
//     through to the process's own.
//   - Stdin is never handed to R8 directly: with no trace-file
//     argument R8 prints "Waiting for stack-trace input..." to
//     STDOUT, which would pollute a piped result. Piped stdin is
//     spooled to a temp file first (see resolveRetraceTrace) and
//     the file path is passed, so R8 never prints the prompt.
//
// The JVM UTF-8 flag (-Dfile.encoding=UTF-8) is passed
// explicitly, mirroring ProcessRunner's NEW-9 fix; the Android
// arg translation is a no-op for this argv (it only fires on a
// leading @file, and retrace args start with -D/-cp).

// retraceMainClass is R8's Retrace CLI entry point in the bundled
// d8.jar.
const retraceMainClass = "com.android.tools.r8.retrace.Retrace"

// retraceTimeout caps one retrace run. Retracing is a text
// transform over a mapping R8 already parsed at startup —
// seconds, even for a big mapping and a long trace — so five
// minutes is generous; a hung JVM must fail the command, not
// hang the terminal forever.
const retraceTimeout = 5 * time.Minute

// runRetraceCommand retraces one stack trace and prints the
// result to stdout. It returns the process exit code: 0 with the
// retraced trace on stdout, 1 with the reason on stderr.
func runRetraceCommand(fs *services.FileService, lib *services.LibService, args []string, mappingFlag string, stdin io.Reader, stdinIsTerminal bool) int {
	// C-R11: the explicit argument is validated first. The trace
	// file the user actually named used to be checked only after
	// the mapping lookup, so a typo in the trace path reported a
	// missing mapping ("build with --r8 first") instead of naming
	// the file that does not exist. The mapping — an implicit
	// default from out/ — is resolved second.
	tracePath, cleanup, err := resolveRetraceTrace(args, stdin, stdinIsTerminal)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: %v\n", err)
		return 1
	}
	defer cleanup()
	// The Java runtime is checked before the mapping is
	// resolved or validated (D4-L6): with a stale JAVA_HOME
	// the failure used to surface only at spawn time as
	// "fork/exec ... no such file", after the mapping had
	// already been validated — pointing at the wrong thing.
	// Same existence check `aixfy jetify` uses (D3-L15).
	javaExe := fs.JavaExe()
	if err := checkJavaRuntime(javaExe, "`aixfy retrace` needs a JDK to run R8's Retrace"); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: %v\n", err)
		return 1
	}
	mapping, err := resolveRetraceMapping(getCwd(), mappingFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: %v\n", err)
		return 1
	}
	if _, err := validateMappingFile(mapping); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: %v\n", err)
		return 1
	}
	r8Jar, err := lib.R8Jar()
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: cannot find the bundled R8 jar (%v) — run `aixfy doctor` to check the install\n", err)
		return 1
	}
	fmt.Fprintf(os.Stderr, "Retracing with %s\n", filepath.Base(mapping))
	if err := runRetrace(javaExe, retraceArgs(r8Jar, mapping, tracePath), os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy retrace: %v\n", err)
		return 1
	}
	return 0
}

// resolveRetraceMapping picks the mapping file: --mapping when
// given, else the single *.mapping.txt in out/. Several mappings
// with no --mapping is an error — unless exactly one .aix sits in
// out/ and its own mapping is among them, in which case that one
// is the obvious pair. A mapping that pairs with no .aix is still
// usable when it is the only one; the pairing rule only breaks a
// tie.
func resolveRetraceMapping(cwd, mappingFlag string) (string, error) {
	if strings.TrimSpace(mappingFlag) != "" {
		fi, err := os.Stat(mappingFlag)
		if err != nil {
			return "", fmt.Errorf("cannot read mapping file %q: %v — pass the mapping a shrunk build saved (out/<name>.mapping.txt) with --mapping", mappingFlag, err)
		}
		if fi.IsDir() {
			return "", fmt.Errorf("%q is a directory, not a mapping file — pass the mapping a shrunk build saved (out/<name>.mapping.txt) with --mapping", mappingFlag)
		}
		return mappingFlag, nil
	}
	matches, err := filepath.Glob(filepath.Join(cwd, "out", "*.mapping.txt"))
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no mapping file in out/ — build with --r8 or --proguard first (the build saves out/<name>.mapping.txt next to the .aix), or pass a mapping explicitly with --mapping")
	case 1:
		return matches[0], nil
	default:
		// Several mappings: the one that pairs with the single
		// .aix in out/ is the build the developer most recently
		// produced — use it, and say so by naming it in the
		// caller's note. Anything else is ambiguous.
		if aix, err := resolveAixTarget(nil, "retrace"); err == nil {
			if paired := mappingPathForAix(aix); retraceFileExists(paired) {
				return paired, nil
			}
		}
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = filepath.Base(m)
		}
		sort.Strings(names)
		return "", fmt.Errorf("out/ holds %d mapping files (%s) — pass the one for this build explicitly (`aixfy retrace --mapping out/<name>.mapping.txt`)", len(matches), strings.Join(names, ", "))
	}
}

// retraceFileExists reports whether path is a readable regular file.
func retraceFileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// validateMappingFile checks a mapping file is really a mapping
// before R8 ever sees it: a garbage file handed to R8's Retrace
// fails as a Java stack trace, which names nothing the developer
// can act on. Returns the number of mapped classes, so the caller
// (and the tests) can tell an empty file from a real one.
func validateMappingFile(path string) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("cannot read mapping file %q: %v", path, err)
	}
	defer f.Close()
	n, err := countMappingClasses(f)
	if err != nil {
		return 0, fmt.Errorf("mapping file %q is not a valid R8/ProGuard mapping: %v", path, err)
	}
	if n == 0 {
		return 0, fmt.Errorf("mapping file %q holds no class mappings — it is empty or not a mapping file at all (a real mapping starts with lines like `com.example.Foo -> a:`)", path)
	}
	return n, nil
}

// countMappingClasses parses a ProGuard-format mapping (what both
// R8's --pg-map-output and ProGuard's -printmapping write) and
// counts its class mappings. The shape, per the ProGuard manual
// and the real mappings both shrinkers emit:
//
//	com.example.Foo -> a:
//	    int someField -> x
//	    1:2:void hello() -> a
//	    void world(int) -> b
//
// Class lines (`original -> obfuscated:`) start at column 0 and
// end with a colon; member lines (fields, methods) are indented
// and contain `->`. Blank lines and `#` comments (R8 writes a
// `# compiler: R8` header) are skipped. Any other line is a
// defect naming its line number — a mapping with such a line is
// not a mapping R8 can read, and failing here names the line
// instead of letting R8 die on it.
func countMappingClasses(r io.Reader) (int, error) {
	classes := 0
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 10*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			// A class line: `original -> obfuscated:`.
			if strings.HasSuffix(trimmed, ":") && strings.Contains(trimmed, " -> ") {
				classes++
				continue
			}
			return 0, fmt.Errorf("line %d does not look like a class mapping (expected `original.Name -> obfuscated:`): %q", lineNo, line)
		}
		// An indented member line: it must name a mapping.
		if !strings.Contains(line, "->") {
			return 0, fmt.Errorf("line %d does not look like a member mapping (expected e.g. `    void hello() -> a`): %q", lineNo, line)
		}
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return classes, nil
}

// resolveRetraceTrace picks the stack-trace input: an explicit
// file path (or "-" for stdin), else piped stdin spooled to a
// temp file. A terminal stdin with no file is an error — there is
// no trace to read, and waiting on a TTY would hang the command
// while the developer wonders why nothing happens. The returned
// cleanup removes a spooled temp file and is a no-op for a real
// file; the caller must defer it.
func resolveRetraceTrace(args []string, stdin io.Reader, stdinIsTerminal bool) (string, func(), error) {
	noop := func() {}
	if len(args) > 0 {
		if args[0] == "-" {
			return spoolTraceStdin(stdin)
		}
		fi, err := os.Stat(args[0])
		if err != nil {
			return "", noop, fmt.Errorf("cannot read stack-trace file %q: %v", args[0], err)
		}
		if fi.IsDir() {
			return "", noop, fmt.Errorf("%q is a directory, not a stack-trace file", args[0])
		}
		return args[0], noop, nil
	}
	if stdinIsTerminal {
		return "", noop, fmt.Errorf("no stack-trace file given and stdin is a terminal — pass a file (`aixfy retrace crash.txt`) or pipe a trace in (`adb logcat -d | aixfy retrace`)")
	}
	return spoolTraceStdin(stdin)
}

// spoolTraceStdin copies piped stdin to a temp file and returns
// its path: R8's Retrace reads stdin when no trace file is given,
// but then prints "Waiting for stack-trace input..." to STDOUT,
// which would pollute the retraced trace a pipe is collecting.
// Passing a file path keeps stdout clean. The temp file lives in
// os.TempDir (TMPDIR when set) and the cleanup removes it.
func spoolTraceStdin(stdin io.Reader) (string, func(), error) {
	noop := func() {}
	tmp, err := os.CreateTemp("", "aixfy-retrace-*.txt")
	if err != nil {
		return "", noop, fmt.Errorf("cannot spool the piped stack trace to a temp file: %v", err)
	}
	if _, err := io.Copy(tmp, stdin); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", noop, fmt.Errorf("cannot read the piped stack trace: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", noop, fmt.Errorf("cannot spool the piped stack trace to a temp file: %v", err)
	}
	return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
}

// retraceArgs builds the JVM argv for R8's Retrace: the UTF-8
// launcher flag first (mirroring ProcessRunner's NEW-9 fix — a
// JVM under a POSIX locale reads its inputs as US-ASCII), then
// the R8 jar, the Retrace main class, the mapping file, and the
// trace file. Positional, in that order: R8's Retrace takes no
// --mapping flag (it rejects unknown options loudly).
func retraceArgs(r8Jar, mappingPath, tracePath string) []string {
	return []string{
		"-Dfile.encoding=UTF-8",
		"-cp", r8Jar,
		retraceMainClass,
		mappingPath,
		tracePath,
	}
}

// runRetrace runs R8's Retrace with the given java and argv,
// streaming the retraced trace to stdout and R8's own diagnostics
// to stderr. The two streams are never mixed: stdout must stay
// exactly the retraced trace, so a caller piping it gets nothing
// else. A non-zero R8 exit is an error naming the exit code —
// R8's own stderr already says why.
func runRetrace(javaExe string, args []string, stdout, stderr io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), retraceTimeout)
	defer cancel()
	env := utils.SanitizeTmpEnv(os.Environ())
	if isAppTermuxEnv() {
		// Direct exec, no ProcessRunner pin: in the app
		// environment the JVM default tmpdir is the Termux
		// path, so pin the sanitised TMPDIR explicitly.
		for i := len(env) - 1; i >= 0; i-- {
			if strings.HasPrefix(env[i], "TMPDIR=") {
				args = append([]string{"-Djava.io.tmpdir=" + strings.TrimPrefix(env[i], "TMPDIR=")}, args...)
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, javaExe, args...)
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("R8 Retrace timed out after %s — the mapping or the trace may be unexpectedly large; retry with a smaller trace", retraceTimeout)
		}
		return fmt.Errorf("R8 Retrace failed: %v", err)
	}
	return nil
}
