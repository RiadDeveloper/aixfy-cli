package commands

import (
	"io"
	"os"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// captureStdout runs f while os.Stdout points at a pipe and returns
// everything f printed.
func captureBuildStdout(t *testing.T, f func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	f()
	w.Close()
	os.Stdout = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func newLogLineBuildCommand() *BuildCommand {
	return &BuildCommand{lgr: services.NewLogger()}
}

// logLine folds known noisy tool output instead of dumping it raw:
// an R8 unmatched-keep-rule dump (header + rule text) is counted and
// swallowed, a malformed-inner-class dump the same way, javac's
// bootstrap-classpath warning becomes one plain note (its count line
// swallowed with it), and the StripDebug byte line is dropped. A
// held R8 header is printed again when the next line is not known
// noise, and a normal line passes through untouched.
func TestLogLineFoldsR8Noise(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		// Two unmatched-rule dumps. The lines are the raw R8 output,
		// exactly as R8 prints them: the header is "Info in ..."
		// (no colon after Info), the rule opens with a backtick
		// before "-keep" and closes with a backtick after "}" line.
		bc.logLine("Info in /tmp/x/.AIXFY/build/files/r8-rules.pro at line 5, column 1:")
		bc.logLine("Proguard configuration rule does not match anything: `-keep class * extends com.google.appinventor.components.runtime.AndroidViewComponent {")
		bc.logLine("  public protected *;")
		bc.logLine("}`")
		bc.logLine("Info in /tmp/x/.AIXFY/build/files/r8-rules.pro at line 8, column 1:")
		bc.logLine("Proguard configuration rule does not match anything: `-keep class com.google.android.ump.** {")
		bc.logLine("  *;")
		bc.logLine("}`")
		// One malformed-inner-class dump (kawa): the detail lines
		// are tab-indented and a blank line follows the dump.
		bc.logLine("Info in /opt/aixfy/runtime/kawa-1.11-modified.jar:gnu/kawa/slib/condition$Mntype.class:")
		bc.logLine("Malformed inner-class attribute:")
		bc.logLine("\touterTypeInternal: gnu/kawa/slib/conditions")
		bc.logLine("\tinnerTypeInternal: gnu/kawa/slib/condition$Mntype")
		bc.logLine("\tinnerName: Mntype")
		bc.logLine("")
		// A real warning AFTER the dumps must still print: a dump
		// whose close line is missed would swallow the rest of the
		// step (the "1 keep rules" miscount in the first live run).
		bc.logLine("Warning: something real happened after the dumps")
	})
	if bc.r8UnmatchedRules != 2 {
		t.Fatalf("r8UnmatchedRules = %d, want 2", bc.r8UnmatchedRules)
	}
	if bc.r8MalformedInner != 1 {
		t.Fatalf("r8MalformedInner = %d, want 1", bc.r8MalformedInner)
	}
	if bc.swallowR8Rule || bc.swallowMalformedInner != 0 || bc.heldLogLineSet {
		t.Fatalf("folding left state behind: swallowR8Rule=%v swallowMalformedInner=%d held=%v", bc.swallowR8Rule, bc.swallowMalformedInner, bc.heldLogLineSet)
	}
	if strings.Contains(out, "does not match anything") || strings.Contains(out, "Malformed inner-class") || strings.Contains(out, "r8-rules.pro") || strings.Contains(out, "kawa-1.11-modified") {
		t.Fatalf("folded R8 noise still printed:\n%s", out)
	}
	if !strings.Contains(out, "something real happened after the dumps") {
		t.Fatalf("real warning after the dumps was swallowed:\n%s", out)
	}
}

func TestLogLineFlushesHeldHeaderForRealDiagnostics(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("Info in /tmp/x/something.jar:com/example/Foo.class:")
		bc.logLine("Warning: this is a real diagnostic, keep it")
		bc.logLine("a normal line passes through")
	})
	if !strings.Contains(out, "in /tmp/x/something.jar:com/example/Foo.class:") {
		t.Fatalf("held header was not flushed for a real diagnostic:\n%s", out)
	}
	// ParseAndLog strips the "Warning:" prefix and logs the rest as a
	// warning, so assert on the body, not the raw line.
	if !strings.Contains(out, "this is a real diagnostic, keep it") || !strings.Contains(out, "a normal line passes through") {
		t.Fatalf("lines lost:\n%s", out)
	}
	if bc.heldLogLineSet {
		t.Fatal("held header left behind")
	}
}

func TestLogLineFoldsJavacBootstrapWarning(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("[options] bootstrap class path not set in conjunction with -source 8")
		bc.logLine("1 warning")
		bc.logLine("2 warnings")
	})
	if !strings.Contains(out, "javac note: compiling for Java 8 without a separate bootstrap classpath") {
		t.Fatalf("plain javac note missing:\n%s", out)
	}
	if strings.Contains(out, "bootstrap class path not set") || strings.Contains(out, "1 warning") {
		t.Fatalf("raw javac warning leaked:\n%s", out)
	}
	// The "2 warnings" line arrives after the flag was consumed by
	// the "1 warning" line, so it prints as a normal line.
	if !strings.Contains(out, "2 warnings") {
		t.Fatalf("unrelated count line was swallowed:\n%s", out)
	}
}

// logLine folds the Xtend validator's MissingResourceException noise:
// the Xtext validator logs the exception (plus a stack trace) for its
// own "_UI_DiagnosticRoot_diagnostic" string on every Xtend build,
// because the Xtend compiler jar lacks the EMF plugin.properties
// file — while the build itself succeeds and real Xtend errors still
// fail it. The noise becomes one plain note (once per build); the
// stack frames after it are swallowed; anything else still prints.
func TestLogLineFoldsXtendMissingResourceNoise(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("ERROR 1 [main] xt.validation.ResourceValidatorImpl - The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
		bc.logLine("java.util.MissingResourceException: The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
		bc.logLine("\tat org.eclipse.emf.common.util.DelegatingResourceLocator.delegatedGetString(DelegatingResourceLocator.java:586)")
		bc.logLine("\tat org.eclipse.ecore.util.Diagnostician.createDefaultDiagnostic(Diagnostician.java:110)")
		bc.logLine("\tat org.eclipse.xtext.validation.ResourceValidatorImpl.validate(ResourceValidatorImpl.java:147)")
		// A second occurrence: the note must not repeat.
		bc.logLine("ERROR 18 [main] xt.validation.ResourceValidatorImpl - The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
		bc.logLine("java.util.MissingResourceException: The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
		bc.logLine("\tat org.eclipse.emf.common.util.DelegatingResourceLocator.delegatedGetString(DelegatingResourceLocator.java:586)")
		// A real line after the noise still prints.
		bc.logLine("Compiled 1 Xtend file(s) -> 1 generated Java file(s)")
	})
	if strings.Count(out, "Xtend note: the Xtend validator could not find its own diagnostic text") != 1 {
		t.Fatalf("expected the Xtend note exactly once:\n%s", out)
	}
	if strings.Contains(out, "_UI_DiagnosticRoot_diagnostic") || strings.Contains(out, "MissingResourceException") || strings.Contains(out, "DelegatingResourceLocator") {
		t.Fatalf("Xtend validator noise leaked:\n%s", out)
	}
	if !strings.Contains(out, "Compiled 1 Xtend file(s)") {
		t.Fatalf("real line after the noise was swallowed:\n%s", out)
	}
}

// The Xtend driver runs with separate stdout/stderr drains, so a
// stack frame can arrive before its MissingResourceException line.
// Frames naming the validator packages fold even then; a frame from
// another package (a real crash elsewhere) still prints.
func TestLogLineFoldsXtendFramesOutOfOrder(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("\tat com.riaddeveloper.aixfy.xtendcompiler.AixfyXtendCompilerKt.main(Unknown Source)")
		bc.logLine("\tat org.eclipse.xtend.core.compiler.batch.XtendBatchCompiler.compile(XtendBatchCompiler.java:568)")
		bc.logLine("\tat com.sun.tools.javac.main.Main.main(Main.java:123)")
		bc.logLine("ERROR 1 [main] xt.validation.ResourceValidatorImpl - The string resource '_UI_DiagnosticRoot_diagnostic' could not be located")
	})
	if strings.Contains(out, "AixfyXtendCompilerKt") || strings.Contains(out, "XtendBatchCompiler") {
		t.Fatalf("out-of-order Xtend trace frames leaked:\n%s", out)
	}
	if !strings.Contains(out, "com.sun.tools.javac.main.Main.main") {
		t.Fatalf("a frame from another package was swallowed:\n%s", out)
	}
	if !strings.Contains(out, "Xtend note: the Xtend validator could not find its own diagnostic text") {
		t.Fatalf("the Xtend note did not print for the late exception line:\n%s", out)
	}
}

func TestLogLineDropsStripDebugByteLine(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("Stripped SourceFile/LineNumberTable attributes: 957 -> 749 bytes (1 classes stripped)")
		bc.logLine("something else still prints")
	})
	if strings.Contains(out, "Stripped SourceFile") {
		t.Fatalf("StripDebug byte line leaked:\n%s", out)
	}
	if !strings.Contains(out, "something else still prints") {
		t.Fatalf("normal line lost:\n%s", out)
	}
}

func TestFlushHeldLogLine(t *testing.T) {
	bc := newLogLineBuildCommand()

	out := captureBuildStdout(t, func() {
		bc.logLine("Info in /tmp/x/last.jar:com/example/Last.class:")
		bc.flushHeldLogLine()
	})
	if !strings.Contains(out, "in /tmp/x/last.jar:com/example/Last.class:") {
		t.Fatalf("flush did not print the held header:\n%s", out)
	}
}
