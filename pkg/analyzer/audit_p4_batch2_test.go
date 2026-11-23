package analyzer

// Regression tests for the Phase 4 final-verification audit batch 2
// (audit-2026-11-23-cli-analyzer.md, slice B): 3 P1 + 6 P2 analyzer
// findings. Probe names (p-format, k-reorder, x-tmpl2, ...) match the
// audit's live probes.

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
)

func batch2MinSdkDiags(t *testing.T, lines []string, imports []string) []Diagnostic {
	t.Helper()
	cfg := &config.Config{MinSDK: 7}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "Probe.java", Lang: "java", Lines: lines, Imports: imports},
	}}
	return (&MinSdkApiRule{}).Check(ctx)
}

// P1-01: a subpackage segment of an imported class must not count as
// a use — `import java.time.format.DateTimeFormatter` (never used)
// plus an unrelated `String.format(...)` must not flag java.time.
func TestBatch2MinSdkSubpackageSegmentNotAUse(t *testing.T) {
	lines := []string{
		"package com.example.probe;",
		"import java.time.format.DateTimeFormatter;",
		"public class Probe extends AndroidNonvisibleComponent {",
		"  @SimpleFunction public String FormatIt(int n) {",
		"    return String.format(\"%d items\", n);",
		"  }",
		"}",
	}
	if diags := batch2MinSdkDiags(t, lines, []string{"java.time.format.DateTimeFormatter"}); len(diags) != 0 {
		t.Fatalf("unused DateTimeFormatter import + String.format must not flag, got %+v", diags)
	}
	// ... but a real use of the imported type still flags.
	lines[4] = "    DateTimeFormatter f = DateTimeFormatter.ofPattern(\"yyyy\"); return f.toString();"
	if diags := batch2MinSdkDiags(t, lines, []string{"java.time.format.DateTimeFormatter"}); len(diags) != 1 || !strings.Contains(diags[0].Message, "java.time") {
		t.Fatalf("real DateTimeFormatter use must flag java.time, got %+v", diags)
	}
	// A static import is still used through its last segment.
	static := []string{
		"package com.example.probe;",
		"import static java.time.LocalDate.now;",
		"public class Probe extends AndroidNonvisibleComponent {",
		"  public String M() { return now().toString(); }",
		"}",
	}
	if diags := batch2MinSdkDiags(t, static, []string{"java.time.LocalDate.now"}); len(diags) != 1 {
		t.Fatalf("static import used through `now` must flag, got %+v", diags)
	}
}

// P2-01: a same-named local declared on an earlier line shadows the
// import when it is used in an expression on a later line.
func TestBatch2MinSdkCrossLineShadowing(t *testing.T) {
	lines := []string{
		"package com.example.probe;",
		"import java.time.LocalDate;",
		"public class Probe extends AndroidNonvisibleComponent {",
		"  public String M() {",
		"    String LocalDate = \"2024-01-01\";",
		"    String s = LocalDate + \"!\";",
		"    return s;",
		"  }",
		"}",
	}
	if diags := batch2MinSdkDiags(t, lines, []string{"java.time.LocalDate"}); len(diags) != 0 {
		t.Fatalf("shadowed LocalDate used in an expression must not flag, got %+v", diags)
	}
	// Same shape for a static import's last segment.
	static := []string{
		"package com.example.probe;",
		"import static java.time.LocalDate.now;",
		"public class Probe extends AndroidNonvisibleComponent {",
		"  public String M() {",
		"    String now = \"later\";",
		"    String s = now + \"!\";",
		"    return s;",
		"  }",
		"}",
	}
	if diags := batch2MinSdkDiags(t, static, []string{"java.time.LocalDate.now"}); len(diags) != 0 {
		t.Fatalf("shadowed `now` used in an expression must not flag, got %+v", diags)
	}
	// A real use on a later line still flags: the shadow only hides
	// the name when the name was actually declared earlier.
	lines[4] = "    String s = \"2024-01-01\";"
	lines[5] = "    LocalDate d = LocalDate.now(); return d.toString();"
	if diags := batch2MinSdkDiags(t, lines, []string{"java.time.LocalDate"}); len(diags) != 1 {
		t.Fatalf("real LocalDate use after an unrelated local must flag, got %+v", diags)
	}
}

// P2-04: every API-24/26/30 addition in the audited table flags at
// min_sdk 7 when its simple name is used. One row per table entry
// added in this batch (labels verified against api-versions.xml).
func TestBatch2MinSdkTableAdditions(t *testing.T) {
	entries := []struct{ imp, simple string }{
		{"java.util.Spliterator", "Spliterator"},
		{"java.util.Spliterators", "Spliterators"},
		{"java.util.PrimitiveIterator", "PrimitiveIterator"},
		{"java.util.StringJoiner", "StringJoiner"},
		{"java.util.OptionalInt", "OptionalInt"},
		{"java.util.OptionalLong", "OptionalLong"},
		{"java.util.OptionalDouble", "OptionalDouble"},
		{"java.util.IntSummaryStatistics", "IntSummaryStatistics"},
		{"java.util.LongSummaryStatistics", "LongSummaryStatistics"},
		{"java.util.DoubleSummaryStatistics", "DoubleSummaryStatistics"},
		{"java.util.SplittableRandom", "SplittableRandom"},
		{"java.util.concurrent.CompletionStage", "CompletionStage"},
		{"java.util.concurrent.CompletionException", "CompletionException"},
		{"java.util.concurrent.CountedCompleter", "CountedCompleter"},
		{"java.util.concurrent.locks.StampedLock", "StampedLock"},
		{"java.util.concurrent.atomic.LongAdder", "LongAdder"},
		{"java.util.concurrent.atomic.DoubleAdder", "DoubleAdder"},
		{"java.util.concurrent.atomic.LongAccumulator", "LongAccumulator"},
		{"java.util.concurrent.atomic.DoubleAccumulator", "DoubleAccumulator"},
		{"java.nio.channels.SeekableByteChannel", "SeekableByteChannel"},
		{"java.nio.channels.NetworkChannel", "NetworkChannel"},
		{"java.nio.channels.AsynchronousByteChannel", "AsynchronousByteChannel"},
		{"java.nio.channels.AsynchronousChannel", "AsynchronousChannel"},
		{"java.nio.channels.AsynchronousChannelGroup", "AsynchronousChannelGroup"},
		{"java.nio.channels.AsynchronousFileChannel", "AsynchronousFileChannel"},
		{"java.nio.channels.AsynchronousServerSocketChannel", "AsynchronousServerSocketChannel"},
		{"java.nio.channels.AsynchronousSocketChannel", "AsynchronousSocketChannel"},
		{"java.nio.channels.CompletionHandler", "CompletionHandler"},
		{"java.nio.channels.MembershipKey", "MembershipKey"},
		{"java.nio.channels.MulticastChannel", "MulticastChannel"},
		{"java.lang.reflect.Executable", "Executable"},
		{"java.lang.reflect.Parameter", "Parameter"},
		// Flow is API 30, not 26 (the audit's example had the level
		// wrong; api-versions.xml and ApiSince=30 agree).
		{"java.util.concurrent.Flow", "Flow"},
		// Java 9+ additions (final round, 2026-11-23), levels
		// verified against api-versions.xml.
		{"java.lang.invoke.VarHandle", "VarHandle"},
		{"java.lang.invoke.TypeDescriptor", "TypeDescriptor"},
		{"java.time.InstantSource", "InstantSource"},
		{"java.util.concurrent.SubmissionPublisher", "SubmissionPublisher"},
		{"java.lang.ref.Cleaner", "Cleaner"},
		{"java.util.HexFormat", "HexFormat"},
		{"java.lang.StackWalker", "StackWalker"},
		{"java.util.zip.CRC32C", "CRC32C"},
		{"java.lang.reflect.MalformedParametersException", "MalformedParametersException"},
	}
	for _, e := range entries {
		lines := []string{
			"package com.example.probe;",
			"import " + e.imp + ";",
			"public class Probe extends AndroidNonvisibleComponent {",
			"  public void M() { Object x = " + e.simple + ".class; }",
			"}",
		}
		diags := batch2MinSdkDiags(t, lines, []string{e.imp})
		if len(diags) != 1 || !strings.Contains(diags[0].Message, e.imp) {
			t.Fatalf("%s use: want one diagnostic naming %s, got %+v", e.imp, e.imp, diags)
		}
	}
	// Flow at min_sdk 26 still flags (its level is 30); at min_sdk
	// 30 it does not.
	cfg := &config.Config{MinSDK: 26}
	flowLines := []string{
		"package com.example.probe;",
		"import java.util.concurrent.Flow;",
		"public class Probe extends AndroidNonvisibleComponent {",
		"  public void M() { Object x = Flow.class; }",
		"}",
	}
	ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
		{Path: "Probe.java", Lang: "java", Lines: flowLines, Imports: []string{"java.util.concurrent.Flow"}},
	}}
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 1 {
		t.Fatalf("Flow at min_sdk 26 must flag, got %+v", diags)
	}
	cfg.MinSDK = 30
	if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
		t.Fatalf("Flow at min_sdk 30 must not flag, got %+v", diags)
	}
}

// Final round: VarHandle (33), TypeDescriptor (34) and
// InstantSource (34) were swallowed by the coarser "java.lang.invoke."
// (26) / "java.time." (26) package-prefix entries, so a use at
// min_sdk 26 silently passed. Each must flag at its prefix level
// and clear at its own level — via a named import, a wildcard
// import, and a fully-qualified use with no import — and must flag
// exactly once (the prefix entry must not double-report).
func TestBatch2MinSdkPrefixSwallowedTypes(t *testing.T) {
	cases := []struct {
		imp, simple string
		level       int
	}{
		{"java.lang.invoke.VarHandle", "VarHandle", 33},
		{"java.lang.invoke.TypeDescriptor", "TypeDescriptor", 34},
		{"java.time.InstantSource", "InstantSource", 34},
	}
	for _, c := range cases {
		pkg := c.imp[:strings.LastIndex(c.imp, ".")+1]
		// Named import at the prefix level must flag exactly once.
		lines := []string{
			"package com.example.probe;",
			"import " + c.imp + ";",
			"public class Probe extends AndroidNonvisibleComponent {",
			"  public void M() { Object x = " + c.simple + ".class; }",
			"}",
		}
		cfg := &config.Config{MinSDK: 26}
		ctx := &SourceContext{Cfg: cfg, Files: []SourceFile{
			{Path: "Probe.java", Lang: "java", Lines: lines, Imports: []string{c.imp}},
		}}
		diags := (&MinSdkApiRule{}).Check(ctx)
		if len(diags) != 1 || !strings.Contains(diags[0].Message, c.imp) {
			t.Fatalf("%s at min_sdk 26: want exactly one diagnostic naming %s, got %+v", c.imp, c.imp, diags)
		}
		// Wildcard import of the package must flag too.
		wildLines := []string{
			"package com.example.probe;",
			"import " + pkg + "*;",
			"public class Probe extends AndroidNonvisibleComponent {",
			"  public void M() { Object x = " + c.simple + ".class; }",
			"}",
		}
		ctx.Files[0].Lines = wildLines
		ctx.Files[0].Imports = []string{pkg + "*"}
		diags = (&MinSdkApiRule{}).Check(ctx)
		if len(diags) != 1 || !strings.Contains(diags[0].Message, c.imp) {
			t.Fatalf("%s via wildcard at min_sdk 26: want exactly one diagnostic naming %s, got %+v", c.imp, c.imp, diags)
		}
		// Fully-qualified use with no import must flag too.
		fqLines := []string{
			"package com.example.probe;",
			"public class Probe extends AndroidNonvisibleComponent {",
			"  public void M() { Object x = " + c.imp + ".class; }",
			"}",
		}
		ctx.Files[0].Lines = fqLines
		ctx.Files[0].Imports = nil
		diags = (&MinSdkApiRule{}).Check(ctx)
		if len(diags) != 1 || !strings.Contains(diags[0].Message, c.imp) {
			t.Fatalf("%s fully-qualified at min_sdk 26: want exactly one diagnostic naming %s, got %+v", c.imp, c.imp, diags)
		}
		// At its own level it must not flag.
		cfg.MinSDK = c.level
		ctx.Files[0].Lines = lines
		ctx.Files[0].Imports = []string{c.imp}
		if diags := (&MinSdkApiRule{}).Check(ctx); len(diags) != 0 {
			t.Fatalf("%s at min_sdk %d must not flag, got %+v", c.imp, c.level, diags)
		}
	}
}

// P1-02: a Kotlin dispatchEvent with named arguments passed out of
// order must still be checked — the plainly wrong event name must
// error, and a correct reordered call must pass.
func TestBatch2DispatchEventReorderedNamedArgs(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
import com.google.appinventor.components.runtime.EventDispatcher
@DesignerComponent(version = 1, description = "")
class EvKt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleEvent(description = "Fired.")
  fun Fired(message: String, count: Int) {
    EventDispatcher.dispatchEvent(eventName = "Wrong", component = this, message = message, count = count)
  }
}`
	diags := audit23Diags(t, "EvKt.kt", "kotlin", src, &DispatchEventRule{})
	var nameErr bool
	for _, d := range diags {
		if d.Level == "ERROR" && strings.Contains(d.Message, `"Wrong"`) {
			nameErr = true
		}
	}
	if !nameErr {
		t.Fatalf("reordered named args with wrong event name must error naming \"Wrong\", got %+v", diags)
	}
	// The same call with the right name, still reordered, passes.
	good := strings.Replace(src, `eventName = "Wrong"`, `eventName = "Fired"`, 1)
	if diags := audit23Diags(t, "EvKt.kt", "kotlin", good, &DispatchEventRule{}); len(diags) != 0 {
		t.Fatalf("correct reordered named-args call must pass, got %+v", diags)
	}
	// A reordered call with the wrong count still errors on count.
	short := strings.Replace(src, `eventName = "Wrong", component = this, message = message, count = count`, `eventName = "Fired", component = this, message = message`, 1)
	diags = audit23Diags(t, "EvKt.kt", "kotlin", short, &DispatchEventRule{})
	var countErr bool
	for _, d := range diags {
		if d.Level == "ERROR" && strings.Contains(d.Message, "1 argument(s)") {
			countErr = true
		}
	}
	if !countErr {
		t.Fatalf("reordered named-args call missing a value must error on count, got %+v", diags)
	}
}

// P2-03: a cast varargs array `(Object[]) new Object[]{...}` carries
// both values — it must not count as one argument.
func TestBatch2DispatchEventCastVarargs(t *testing.T) {
	diags := audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", (Object[]) new Object[]{name, grade});`), &DispatchEventRule{})
	if len(diags) != 0 {
		t.Fatalf("cast varargs array with both values must pass, got %+v", diags)
	}
	diags = audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", (Object[]) new Object[]{name});`), &DispatchEventRule{})
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "1 argument(s)") {
		t.Fatalf("one-element cast varargs array: want one count ERROR, got %+v", diags)
	}
	// A cast of a plain array variable still counts as one value.
	diags = audit23Diags(t, "Ev.java", "java", dispatchTestSrc(`    EventDispatcher.dispatchEvent(this, "Graded", (Object[]) values);`), &DispatchEventRule{})
	if len(diags) != 1 || !strings.Contains(diags[0].Message, "1 argument(s)") {
		t.Fatalf("cast array variable: want one count ERROR, got %+v", diags)
	}
}

// P1-03: an Xtend multi-line template / multi-line string inside an
// annotation must not hide the annotated member.
func TestBatch2XtendTemplateAnnotationKeepsMember(t *testing.T) {
	tmpl := `package com.example
import com.google.appinventor.components.annotations.*
@DesignerComponent(version = 1, description = "")
class Probe extends AndroidNonvisibleComponent {
  new(ComponentContainer container) {
    super(container)
  }
  @SimpleFunction(description = '''
    hello world
    second line
  ''')
  def String lowercase_name(String text) {
    return text
  }
}`
	sf := scanTestFile(t, "Probe.xtend", "xtend", tmpl)
	decls := scanBlocks(sf)
	var found bool
	for _, d := range decls {
		if d.Name == "lowercase_name" {
			found = true
		}
	}
	if !found {
		t.Fatalf("member after a multi-line template annotation must still be scanned, got decls %+v", decls)
	}
	// Same shape with an unbalanced '(' inside the template.
	tmplParen := strings.Replace(tmpl, "hello world", "hello (world", 1)
	sf = scanTestFile(t, "Probe.xtend", "xtend", tmplParen)
	found = false
	for _, d := range scanBlocks(sf) {
		if d.Name == "lowercase_name" {
			found = true
		}
	}
	if !found {
		t.Fatalf("member after a template annotation holding '(' must still be scanned")
	}
	// Same shape with a multi-line "..." description (legal Xtend).
	str := strings.Replace(tmpl, `description = '''
    hello world
    second line
  '''`, `description = "hello
    world"`, 1)
	sf = scanTestFile(t, "Probe.xtend", "xtend", str)
	found = false
	for _, d := range scanBlocks(sf) {
		if d.Name == "lowercase_name" {
			found = true
		}
	}
	if !found {
		t.Fatalf("member after a multi-line string annotation must still be scanned")
	}
}

// P2-02: an inner class or a nested enum must not hijack the
// component name of the members that follow it.
func TestBatch2InnerClassDoesNotHijackComponent(t *testing.T) {
	src := `package com.example.probe;
import com.google.appinventor.components.annotations.*;
@DesignerComponent(version = 1, description = "")
public class Probe extends AndroidNonvisibleComponent {
  public Probe(ComponentContainer container) { super(container); }
  class helper { int x; }
  @SimpleFunction(description = "")
  public String AfterInner(String text) { return text; }
}`
	sf := scanTestFile(t, "Probe.java", "java", src)
	decls := scanBlocks(sf)
	if len(decls) != 1 || decls[0].Class != "Probe" {
		t.Fatalf("member after an inner class must belong to Probe, got %+v", decls)
	}
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: decls}
	for _, d := range (&NamingConventionRule{}).Check(ctx) {
		if strings.Contains(d.Message, `"helper"`) {
			t.Fatalf("no diagnostic must name the inner class \"helper\", got %+v", d)
		}
	}
}

func TestBatch2NestedEnumDoesNotHijackComponent(t *testing.T) {
	src := `package com.example.probe;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.common.OptionList;
@DesignerComponent(version = 1, description = "")
public class Probe extends AndroidNonvisibleComponent {
  public Probe(ComponentContainer container) { super(container); }
  public enum size implements OptionList<String> { SMALL("s"), MEDIUM("m"); public String toString() { return "s"; } }
  @SimpleFunction(description = "")
  public String AfterEnum(String text) { return text; }
}`
	sf := scanTestFile(t, "Probe.java", "java", src)
	decls := scanBlocks(sf)
	if len(decls) != 1 || decls[0].Class != "Probe" {
		t.Fatalf("member after a nested enum must belong to Probe, got %+v", decls)
	}
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: decls}
	for _, d := range (&NamingConventionRule{}).Check(ctx) {
		if strings.Contains(d.Message, `Component name "size"`) {
			t.Fatalf("no component-name diagnostic must name the nested enum \"size\", got %+v", d)
		}
	}
}

// P2-05: a `_` parameter (the conventional unused name in Kotlin)
// must not get a naming warning with an empty suggestion.
func TestBatch2UnderscoreParamSkipped(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
@DesignerComponent(version = 1, description = "")
class Probe(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Underscore param.")
  fun Foo(_: String): String { return "x" }
}`
	diags := audit23Diags(t, "Probe.kt", "kotlin", src, &NamingConventionRule{})
	for _, d := range diags {
		if strings.Contains(d.Message, `"_"`) || strings.Contains(d.Suggestion, `""`) {
			t.Fatalf("underscore parameter must not warn, got %+v", diags)
		}
	}
	// ... but a genuinely badly named parameter still warns.
	bad := strings.Replace(src, `_: String`, `Bad_Name: String`, 1)
	diags = audit23Diags(t, "Probe.kt", "kotlin", bad, &NamingConventionRule{})
	var warned bool
	for _, d := range diags {
		if strings.Contains(d.Message, `"Bad_Name"`) {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("badly named parameter must still warn, got %+v", diags)
	}
}
