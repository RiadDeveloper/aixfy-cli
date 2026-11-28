package commands

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The mapping parser (countMappingClasses) is the Go-side guard
// in front of R8's Retrace: it proves the file is a real mapping
// before a JVM ever spawns, so a garbage file fails loudly in Go
// naming the line instead of as a Java stack trace. These tests
// pin the format both shrinkers emit (R8's --pg-map-output and
// ProGuard's -printmapping write the same ProGuard-format file),
// including R8's `# compiler:` header line.

func TestCountMappingClasses_R8Style(t *testing.T) {
	mapping := `# compiler: R8
# compiler_version: 9.5.33
com.example.props.PropTest -> a:
    1:1:void hello() -> a
    2:2:void world(int) -> b
com.example.props.Helper -> b:
    5:9:java.lang.String greet(java.lang.String) -> a
`
	n, err := countMappingClasses(strings.NewReader(mapping))
	if err != nil {
		t.Fatalf("valid R8 mapping rejected: %v", err)
	}
	if n != 2 {
		t.Fatalf("got %d classes, want 2", n)
	}
}

func TestCountMappingClasses_ProGuardStyle(t *testing.T) {
	// ProGuard writes no header comment — class lines straight away.
	mapping := `com.riaddeveloper.admob.AdMobBanner -> a.a.a:
    void ShowBanner() -> a
    void HideBanner() -> b
com.riaddeveloper.admob.AdMobSdk -> a.a.b:
    void Initialize(java.lang.String) -> a
`
	n, err := countMappingClasses(strings.NewReader(mapping))
	if err != nil {
		t.Fatalf("valid ProGuard mapping rejected: %v", err)
	}
	if n != 2 {
		t.Fatalf("got %d classes, want 2", n)
	}
}

func TestCountMappingClasses_Empty(t *testing.T) {
	n, err := countMappingClasses(strings.NewReader(""))
	if err != nil {
		t.Fatalf("empty input should parse (count 0), got error: %v", err)
	}
	if n != 0 {
		t.Fatalf("got %d classes, want 0", n)
	}
}

func TestCountMappingClasses_GarbageClassLine(t *testing.T) {
	mapping := "this is not a mapping file\n"
	_, err := countMappingClasses(strings.NewReader(mapping))
	if err == nil {
		t.Fatal("garbage line accepted as a mapping")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("error should name the bad line, got: %v", err)
	}
}

func TestCountMappingClasses_ClassLineWithoutColon(t *testing.T) {
	mapping := "com.example.Foo -> a\n"
	_, err := countMappingClasses(strings.NewReader(mapping))
	if err == nil {
		t.Fatal("class line without trailing colon accepted")
	}
}

func TestCountMappingClasses_MemberWithoutArrow(t *testing.T) {
	mapping := "com.example.Foo -> a:\n    void hello()\n"
	_, err := countMappingClasses(strings.NewReader(mapping))
	if err == nil {
		t.Fatal("member line without `->` accepted")
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error should name line 2, got: %v", err)
	}
}

func TestCountMappingClasses_InnerClass(t *testing.T) {
	// Inner classes map as `Outer$Inner -> a$b:` — one class line.
	mapping := `com.example.Outer$Inner -> a$b:
    void run() -> a
`
	n, err := countMappingClasses(strings.NewReader(mapping))
	if err != nil {
		t.Fatalf("inner-class mapping rejected: %v", err)
	}
	if n != 1 {
		t.Fatalf("got %d classes, want 1", n)
	}
}

func writeRetraceFixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateMappingFile_Valid(t *testing.T) {
	path := writeRetraceFixture(t, "ok.mapping.txt", "com.example.Foo -> a:\n    void hello() -> a\n")
	n, err := validateMappingFile(path)
	if err != nil {
		t.Fatalf("valid mapping rejected: %v", err)
	}
	if n != 1 {
		t.Fatalf("got %d classes, want 1", n)
	}
}

func TestValidateMappingFile_Empty(t *testing.T) {
	path := writeRetraceFixture(t, "empty.mapping.txt", "")
	_, err := validateMappingFile(path)
	if err == nil {
		t.Fatal("empty mapping accepted")
	}
	if !strings.Contains(err.Error(), "no class mappings") {
		t.Fatalf("error should say the file holds no class mappings, got: %v", err)
	}
}

func TestValidateMappingFile_Garbage(t *testing.T) {
	path := writeRetraceFixture(t, "garbage.mapping.txt", "hello world\nthis is not a mapping\n")
	_, err := validateMappingFile(path)
	if err == nil {
		t.Fatal("garbage mapping accepted")
	}
	if !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("error should name the bad line, got: %v", err)
	}
}

func TestValidateMappingFile_Missing(t *testing.T) {
	_, err := validateMappingFile(filepath.Join(t.TempDir(), "nope.mapping.txt"))
	if err == nil {
		t.Fatal("missing mapping accepted")
	}
}

func TestResolveRetraceMapping_Explicit(t *testing.T) {
	path := writeRetraceFixture(t, "m.mapping.txt", "com.example.Foo -> a:\n")
	got, err := resolveRetraceMapping(t.TempDir(), path)
	if err != nil {
		t.Fatalf("explicit mapping rejected: %v", err)
	}
	if got != path {
		t.Fatalf("got %q, want %q", got, path)
	}
}

func TestResolveRetraceMapping_ExplicitMissing(t *testing.T) {
	_, err := resolveRetraceMapping(t.TempDir(), filepath.Join(t.TempDir(), "nope.mapping.txt"))
	if err == nil {
		t.Fatal("missing explicit mapping accepted")
	}
	if !strings.Contains(err.Error(), "cannot read mapping file") {
		t.Fatalf("error should name the missing file, got: %v", err)
	}
}

func TestResolveRetraceMapping_ExplicitDirectory(t *testing.T) {
	dir := t.TempDir()
	_, err := resolveRetraceMapping(dir, dir)
	if err == nil {
		t.Fatal("directory accepted as a mapping")
	}
}

// retraceOutDir builds a temp project dir with the given files in
// out/ and chdirs the test into it (t.Chdir restores it).
func retraceOutDir(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	out := filepath.Join(root, "out")
	if err := os.MkdirAll(out, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(out, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	return root
}

func TestResolveRetraceMapping_DefaultNone(t *testing.T) {
	root := retraceOutDir(t, nil)
	_, err := resolveRetraceMapping(root, "")
	if err == nil {
		t.Fatal("no mapping in out/ accepted")
	}
	if !strings.Contains(err.Error(), "no mapping file in out/") || !strings.Contains(err.Error(), "--r8") {
		t.Fatalf("error should say no mapping and how to make one, got: %v", err)
	}
}

func TestResolveRetraceMapping_DefaultSingle(t *testing.T) {
	root := retraceOutDir(t, map[string]string{"com.example.ext.mapping.txt": "com.example.Foo -> a:\n"})
	got, err := resolveRetraceMapping(root, "")
	if err != nil {
		t.Fatalf("single mapping in out/ rejected: %v", err)
	}
	want := filepath.Join(root, "out", "com.example.ext.mapping.txt")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestResolveRetraceMapping_DefaultAmbiguous(t *testing.T) {
	root := retraceOutDir(t, map[string]string{
		"com.example.one.mapping.txt": "com.example.One -> a:\n",
		"com.example.two.mapping.txt": "com.example.Two -> a:\n",
	})
	_, err := resolveRetraceMapping(root, "")
	if err == nil {
		t.Fatal("two mappings in out/ accepted without --mapping")
	}
	if !strings.Contains(err.Error(), "com.example.one.mapping.txt") || !strings.Contains(err.Error(), "com.example.two.mapping.txt") {
		t.Fatalf("error should list both mappings, got: %v", err)
	}
}

func TestResolveRetraceMapping_PairedWithSingleAix(t *testing.T) {
	// Two mappings, one .aix: the mapping that pairs with the
	// .aix by name wins instead of failing ambiguous.
	root := retraceOutDir(t, map[string]string{
		"com.example.one-v1.0.aix":         "fake-aix",
		"com.example.one-v1.0.mapping.txt": "com.example.One -> a:\n",
		"com.example.two.mapping.txt":      "com.example.Two -> a:\n",
	})
	got, err := resolveRetraceMapping(root, "")
	if err != nil {
		t.Fatalf("paired mapping rejected: %v", err)
	}
	want := filepath.Join(root, "out", "com.example.one-v1.0.mapping.txt")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestMappingPathForAix(t *testing.T) {
	if got := mappingPathForAix("out/com.example.ext.aix"); got != "out/com.example.ext.mapping.txt" {
		t.Fatalf("got %q", got)
	}
	if got := mappingPathForAix("out/com.example.ext-v1.0.aix"); got != "out/com.example.ext-v1.0.mapping.txt" {
		t.Fatalf("versioned name got %q", got)
	}
}

func TestResolveRetraceTrace_File(t *testing.T) {
	path := writeRetraceFixture(t, "crash.txt", "java.lang.RuntimeException: boom\n\tat a.a(Unknown Source)\n")
	got, cleanup, err := resolveRetraceTrace([]string{path}, strings.NewReader(""), false)
	defer cleanup()
	if err != nil {
		t.Fatalf("trace file rejected: %v", err)
	}
	if got != path {
		t.Fatalf("got %q, want %q", got, path)
	}
}

func TestResolveRetraceTrace_MissingFile(t *testing.T) {
	_, _, err := resolveRetraceTrace([]string{filepath.Join(t.TempDir(), "nope.txt")}, strings.NewReader(""), false)
	if err == nil {
		t.Fatal("missing trace file accepted")
	}
}

func TestResolveRetraceTrace_Directory(t *testing.T) {
	_, _, err := resolveRetraceTrace([]string{t.TempDir()}, strings.NewReader(""), false)
	if err == nil {
		t.Fatal("directory accepted as a trace file")
	}
}

func TestResolveRetraceTrace_DashReadsStdin(t *testing.T) {
	trace := "java.lang.RuntimeException: boom\n\tat a.a(Unknown Source)\n"
	got, cleanup, err := resolveRetraceTrace([]string{"-"}, strings.NewReader(trace), false)
	defer cleanup()
	if err != nil {
		t.Fatalf("`-` rejected: %v", err)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != trace {
		t.Fatalf("spooled trace is %q, want %q", data, trace)
	}
}

func TestResolveRetraceTrace_PipedStdin(t *testing.T) {
	trace := "java.lang.RuntimeException: boom\n\tat a.a(Unknown Source)\n"
	got, cleanup, err := resolveRetraceTrace(nil, strings.NewReader(trace), false)
	if err != nil {
		t.Fatalf("piped stdin rejected: %v", err)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != trace {
		t.Fatalf("spooled trace is %q, want %q", data, trace)
	}
	// The spool is a temp file, not the developer's file: the
	// cleanup must remove it.
	cleanup()
	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Fatalf("spooled temp file %q still exists after cleanup", got)
	}
}

func TestResolveRetraceTrace_TerminalStdin(t *testing.T) {
	_, _, err := resolveRetraceTrace(nil, strings.NewReader(""), true)
	if err == nil {
		t.Fatal("terminal stdin with no file accepted — the command would hang waiting for input")
	}
	if !strings.Contains(err.Error(), "pipe a trace") {
		t.Fatalf("error should say how to supply a trace, got: %v", err)
	}
}

func TestRetraceArgs(t *testing.T) {
	got := retraceArgs("/tool/optimizers/r8/d8.jar", "out/x.mapping.txt", "crash.txt")
	want := []string{
		"-Dfile.encoding=UTF-8",
		"-cp", "/tool/optimizers/r8/d8.jar",
		"com.android.tools.r8.retrace.Retrace",
		"out/x.mapping.txt",
		"crash.txt",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("arg %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestRunRetrace_MissingJava(t *testing.T) {
	// A java that cannot spawn at all fails loudly instead of
	// hanging or silently printing nothing. The real JVM path
	// is covered end-to-end (real builds, real mappings).
	var out, errOut bytes.Buffer
	err := runRetrace(filepath.Join(t.TempDir(), "no-such-java"), retraceArgs("d8.jar", "m.txt", "t.txt"), &out, &errOut)
	if err == nil {
		t.Fatal("missing java binary accepted")
	}
}
