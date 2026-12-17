package commands

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// A Gradle failure shaped like the phone's 2026-12-17 embedded
// tmpdir death: cause block, "* Try:" advice, then a giant
// stack trace. The clean error must name what failed, why and
// what to do — with no frame lines and no Try advice — while
// -v keeps the full trace.
func gradleFailureSample() string {
	var b strings.Builder
	b.WriteString("Resolving dependencies with Gradle...\n")
	b.WriteString("FAILURE: Build failed with an exception.\n")
	b.WriteString("* What went wrong:\n")
	b.WriteString("Could not resolve all files for configuration ':classpath'.\n")
	b.WriteString("> Could not create service of type FileLockManager.\n")
	b.WriteString("* Try:\n")
	b.WriteString("> Run with --stacktrace option to get the stack trace.\n")
	b.WriteString("> Get more help at https://help.gradle.org.\n")
	b.WriteString("Aixfy Gradle Launcher Error: Could not create service of type FileLockManager\n")
	b.WriteString("org.gradle.internal.service.ServiceCreationException: Could not create service\n")
	b.WriteString("Caused by: java.io.IOException: /data/data/com.termux/files/usr/tmp does not exist\n")
	for i := 0; i < 120; i++ {
		fmt.Fprintf(&b, "\tat org.gradle.internal.Foo%d.bar(Foo.java:%d)\n", i, i)
	}
	b.WriteString("... 40 more\n")
	b.WriteString("BUILD FAILED in 3s\n")
	return b.String()
}

func TestGradleFailureErrorIsClean(t *testing.T) {
	old := verboseFlag
	verboseFlag = false
	defer func() { verboseFlag = old }()

	err := gradleFailureError(errors.New("exit status 1"), gradleFailureSample())
	msg := err.Error()
	for _, want := range []string{
		"dependency resolution failed (Gradle)",
		"Why:",
		"Could not resolve all files",
		"Caused by: java.io.IOException:",
		"What to do:",
		"-v (--verbose)",
		"stack-trace lines hidden",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("clean error misses %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "\tat org.gradle") || strings.Contains(msg, "... 40 more") {
		t.Errorf("clean error still dumps frames:\n%s", msg)
	}
	if n := strings.Count(msg, "\n"); n > 25 {
		t.Errorf("clean error has %d lines, want a short summary:\n%s", n, msg)
	}
}

func TestGradleFailureErrorVerboseKeepsTrace(t *testing.T) {
	old := verboseFlag
	verboseFlag = true
	defer func() { verboseFlag = old }()

	msg := gradleFailureError(errors.New("exit status 1"), gradleFailureSample()).Error()
	if !strings.Contains(msg, "\tat org.gradle.internal.Foo119.bar") {
		t.Errorf("verbose error lost the trace tail:\n%s", msg)
	}
	if strings.Contains(msg, "stack-trace lines hidden") {
		t.Errorf("verbose error claims frames hidden:\n%s", msg)
	}
}

func TestFailureTailStripsFramesForOtherTools(t *testing.T) {
	old := verboseFlag
	verboseFlag = false
	defer func() { verboseFlag = old }()

	out := "error: cannot find symbol\nCaused by: java.lang.NullPointerException: boom\n\tat a.b.C.d(C.java:1)\n\tat a.b.E.f(E.java:2)\n"
	got := failureTail("compiler output", out)
	if strings.Contains(got, "\tat a.b") {
		t.Errorf("failureTail kept frames: %q", got)
	}
	if !strings.Contains(got, "Caused by:") || !strings.Contains(got, "2 stack-trace lines hidden") {
		t.Errorf("failureTail lost cause or hidden note: %q", got)
	}
	// Only a trace: say so instead of printing it.
	only := failureTail("compiler output", "\tat a.b.C.d(C.java:1)\n")
	if !strings.Contains(only, "only a stack trace") {
		t.Errorf("trace-only tail = %q", only)
	}
}

func TestGradleTryLine(t *testing.T) {
	for _, line := range []string{"* Try:", "> Run with --stacktrace option to get the stack trace.", "> Get more help at https://help.gradle.org."} {
		if !gradleTryLine(line) {
			t.Errorf("gradleTryLine(%q) = false", line)
		}
	}
	for _, line := range []string{"* What went wrong:", "> Could not resolve com.example:lib:1.0."} {
		if gradleTryLine(line) {
			t.Errorf("gradleTryLine(%q) = true, want cause kept", line)
		}
	}
}

// A build failure must not get the "--help for usage" hint;
// only usage mistakes do.
func TestIsUsageError(t *testing.T) {
	if isUsageError(errors.New("dependency resolution failed (Gradle): exit status 1")) {
		t.Error("build failure classified as usage error")
	}
	if isUsageError(errors.New("Xtend compiler failed: exit status 1")) {
		t.Error("compiler failure classified as usage error")
	}
	for _, msg := range []string{"unknown flag: --bogus", "unknown command \"buidl\"", "accepts 1 arg(s), received 2"} {
		if !isUsageError(errors.New(msg)) {
			t.Errorf("isUsageError(%q) = false", msg)
		}
	}
}
