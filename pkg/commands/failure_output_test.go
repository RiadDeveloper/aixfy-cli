package commands

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// A Gradle failure shaped like the phone's 2026-12-17 embedded
// tmpdir death: cause block, "* Try:" advice, then a giant
// stack trace. The clean error must name what failed, why and
// what to do — with no frame lines and no Try advice — while
// -v keeps the full trace.
func gradleFailureSample() string {
	var b strings.Builder
	b.WriteString("SLF4J(W): No SLF4J providers were found.\n")
	b.WriteString("Resolving dependencies with Gradle...\n")
	b.WriteString("FAILURE: Build failed with an exception.\n")
	b.WriteString("* What went wrong:\n")
	b.WriteString("Could not resolve all files for configuration ':classpath'.\n")
	b.WriteString("> Could not create service of type FileLockManager.\n")
	b.WriteString("* Try:\n")
	b.WriteString("> Run with --stacktrace option to get the stack trace.\n")
	b.WriteString("> Get more help at https://help.gradle.org.\n")
	b.WriteString("Aixfy Gradle Launcher failed: Could not create service of type FileLockManager\n")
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
	if strings.Contains(msg, "SLF4J(") {
		t.Errorf("clean error still carries SLF4J noise:\n%s", msg)
	}
	if strings.Contains(msg, "\tat org.gradle") || strings.Contains(msg, "... 40 more") {
		t.Errorf("clean error still dumps frames:\n%s", msg)
	}
	if n := strings.Count(msg, "\n"); n > 25 {
		t.Errorf("clean error has %d lines, want a short summary:\n%s", n, msg)
	}
}

// In -v the full Gradle output already streamed live, so the
// error summary must not repeat its tail (phone, 2026-12-18:
// live dump + "last 40 lines" repeat + summary).
func TestGradleFailureErrorVerboseNoTailRepeat(t *testing.T) {
	old := verboseFlag
	verboseFlag = true
	defer func() { verboseFlag = old }()

	msg := gradleFailureError(errors.New("exit status 1"), gradleFailureSample()).Error()
	if strings.Contains(msg, "Gradle output (last") {
		t.Errorf("verbose error repeats the streamed tail:\n%s", msg)
	}
	if strings.Contains(msg, "stack-trace lines hidden") {
		t.Errorf("verbose error claims frames hidden:\n%s", msg)
	}
	if !strings.Contains(msg, "Why:") || !strings.Contains(msg, "What to do:") {
		t.Errorf("verbose error lost the clean summary:\n%s", msg)
	}
}

// The hint must blame only what the output proves: our missing
// trust store is a toolchain bug, never the user's coordinates
// or network (phone, 2026-12-18).
func TestGradleFailureHint(t *testing.T) {
	cases := []struct{ output, want, notWant string }{
		{"(internal_error) Unexpected java.security.InvalidAlgorithmParameterException: the trustAnchors parameter must be non-empty", "toolchain problem", "check the dependency coordinates"},
		{"Trust store file /files/jdk/lib/security/cacerts does not exist", "trust store", "check your network"},
		{"Caused by: java.io.IOException: java.io.tmpdir is set to a directory that doesn't exist", "toolchain problem", "check the dependency coordinates"},
		{"Could not find com.example:lib:1.0.", "coordinates in aixfy.yml", ""},
		{"Caused by: java.net.UnknownHostException: repo1.maven.org", "network connection", ""},
		{"Could not GET https://example.com/x.pom. Received status code 403", "credentials", ""},
		{"something entirely unexpected happened", "Why lines above", "check the dependency coordinates"},
	}
	for _, c := range cases {
		got := gradleFailureHint(c.output)
		if !strings.Contains(got, c.want) {
			t.Errorf("hint for %q = %q, want containing %q", c.output, got, c.want)
		}
		if c.notWant != "" && strings.Contains(got, c.notWant) {
			t.Errorf("hint for %q blames the user: %q", c.output, got)
		}
	}
}

// Outside -v only progress lines stream live; the failure
// block appears once, in the summary tail.
func TestGradleStreamLine(t *testing.T) {
	for _, line := range []string{
		"Aixfy Gradle Launcher: Preparing offline Gradle distribution...",
		"Aixfy Gradle Launcher: Starting Gradle in-process (embedded, no daemon)...",
		"> Task :printDependencyPaths",
		"Resolving downloadDependencies (3 direct)...",
	} {
		if !gradleStreamLine(line) {
			t.Errorf("gradleStreamLine(%q) = false, want progress streamed", line)
		}
	}
	for _, line := range []string{
		"FAILURE: Build failed with an exception.",
		"* What went wrong:",
		"> Could not resolve com.example:lib:1.0.",
		"BUILD FAILED in 29s",
		"Caused by: java.security.InvalidAlgorithmParameterException: the trustAnchors parameter must be non-empty",
		"Trust store file /files/jdk/lib/security/cacerts does not exist or is not readable.",
	} {
		if gradleStreamLine(line) {
			t.Errorf("gradleStreamLine(%q) = true, want failure block held for summary", line)
		}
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

// OkHttp's optional platform providers and commons-lang3's
// MethodHandleProxies reference must be dontwarned, or R8 /
// ProGuard refuse to shrink any project depending on them
// (2026-12-17 hard-project round).
func TestGatherProguardRulesDontwarnOptionalRefs(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(rules, "\n")
	for _, want := range []string{
		"-dontwarn org.conscrypt.**",
		"-dontwarn org.bouncycastle.**",
		"-dontwarn org.openjsse.**",
		"-dontwarn java.lang.invoke.MethodHandleProxies",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("rules missing %q", want)
		}
	}
}

func TestStdlibTooOldForCompiler(t *testing.T) {
	for ver, want := range map[string]bool{
		"1.6.20": true, "1.7.10": true, "1.8.22": false,
		"1.9.25": false, "2.4.21": false, "": false, "junk": false,
	} {
		if got := stdlibTooOldForCompiler(ver); got != want {
			t.Errorf("stdlibTooOldForCompiler(%q) = %v, want %v", ver, got, want)
		}
	}
}

// D8's optional-provider desugaring warning (OkHttp probing for
// Conscrypt) folds away; a missing type from real code prints.
func TestLogLineFoldsOptionalTypeMissing(t *testing.T) {
	bc := newLogLineBuildCommand()
	out := captureBuildStdout(t, func() {
		bc.logLine("Warning in /tmp/x/AndroidRuntime.jar:com/example/repacked/x0.class:")
		bc.logLine("Type `org.conscrypt.ConscryptHostnameVerifier` was not found, it is required for default or static interface methods desugaring of `com.example.repacked.x0`")
		bc.logLine("Warning in /tmp/x/AndroidRuntime.jar:com/example/Foo.class:")
		bc.logLine("Type `com.example.Missing` was not found, it is required for default or static interface methods desugaring of `com.example.Foo`")
	})
	if strings.Contains(out, "ConscryptHostnameVerifier") {
		t.Fatalf("optional-provider warning leaked:\n%s", out)
	}
	if !strings.Contains(out, "com.example.Missing") {
		t.Fatalf("real missing-type warning folded:\n%s", out)
	}
}
