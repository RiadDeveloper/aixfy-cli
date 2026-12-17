package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// xtendTestLibs returns the Xtend compiler jars resolved earlier in
// the sandbox (/tmp/xtend-libs, Maven layout) and the project
// classpath jars a .xtend compile needs, or skips the test when
// they are not there. This is the same shape as the AIDL real-tool
// tests: the compiler only exists where the sandbox fetched it.
func xtendTestLibs(t *testing.T) (compilerJars []string, projectCp []string) {
	t.Helper()
	cpFile := "/tmp/xtend-libs/classpath.txt"
	data, err := os.ReadFile(cpFile)
	if err != nil {
		t.Skip("no Xtend compiler jars in the sandbox (/tmp/xtend-libs), skipping real-compiler test")
	}
	compilerJars = strings.Split(strings.TrimSpace(string(data)), ":")
	if len(compilerJars) < 10 {
		t.Skip("Xtend compiler classpath looks incomplete, skipping real-compiler test")
	}
	xbase := "/tmp/xtend-libs/org/eclipse/xtext/org.eclipse.xtext.xbase.lib/2.38.0/org.eclipse.xtext.xbase.lib-2.38.0.jar"
	xlib := "/tmp/xtend-libs/org/eclipse/xtend/org.eclipse.xtend.lib/2.38.0/org.eclipse.xtend.lib-2.38.0.jar"
	for _, j := range []string{xbase, xlib} {
		if _, err := os.Stat(j); err != nil {
			t.Skip("Xtend runtime lib missing from /tmp/xtend-libs, skipping real-compiler test")
		}
	}
	projectCp = []string{xbase, xlib}
	return compilerJars, projectCp
}

// TestRunXtendCompiler runs the real batch compiler over a good
// .xtend file (Java comes out, annotations intact) and over a
// broken one (non-zero exit, error naming the problem). The good
// case uses plain Xtend — no Android classes — so the project
// classpath is just the two runtime libraries.
func TestRunXtendCompiler(t *testing.T) {
	compilerJars, projectCp := xtendTestLibs(t)
	javaExe := "/home/hatch/workspace/tools/jdk-17/bin/java"
	if _, err := os.Stat(javaExe); err != nil {
		t.Skip("no JDK 17 in the sandbox, skipping real-compiler test")
	}

	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src", "com", "example", "xtendtest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	good := filepath.Join(srcDir, "Greeter.xtend")
	if err := os.WriteFile(good, []byte("package com.example.xtendtest\n\nclass Greeter {\n  def String greet(String name) {\n    return \"Hello, \" + name\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write .xtend: %v", err)
	}
	// A string template: the « » interpolation must survive the
	// compiler — with the wrong source encoding it degrades to
	// U+FFFD and the template compiles to a literal string.
	templater := filepath.Join(srcDir, "Templater.xtend")
	if err := os.WriteFile(templater, []byte("package com.example.xtendtest\n\nclass Templater {\n  def String greet(String name) {\n    return '''Hello «name»'''\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write template .xtend: %v", err)
	}
	genDir := filepath.Join(dir, "gen")
	if _, err := runXtendCompiler(compilerJars, projectCp, []string{filepath.Join(dir, "src")}, genDir, dir, javaExe, nil); err != nil {
		t.Fatalf("runXtendCompiler (good file): %v", err)
	}
	generated := filepath.Join(genDir, "com", "example", "xtendtest", "Greeter.java")
	data, err := os.ReadFile(generated)
	if err != nil {
		t.Fatalf("read generated Java: %v", err)
	}
	if !strings.Contains(string(data), "public String greet(final String name)") {
		t.Fatalf("generated Java is missing the greet method:\n%s", string(data))
	}
	templateGen := filepath.Join(genDir, "com", "example", "xtendtest", "Templater.java")
	templateData, err := os.ReadFile(templateGen)
	if err != nil {
		t.Fatalf("read generated template Java: %v", err)
	}
	if strings.Contains(string(templateData), "\uFFFD") {
		t.Fatalf("generated template Java has U+FFFD — the « » interpolation was lost to a wrong source encoding:\n%s", string(templateData))
	}
	if !strings.Contains(string(templateData), "_builder.append(name)") {
		t.Fatalf("generated template Java must interpolate the name variable:\n%s", string(templateData))
	}

	// Extra source root: a .xtend file may call a Java type that
	// lives only in a second source root — this is how an Xtend
	// component calls the AIDL-generated Stub (X05): the `aidl`
	// tool writes ICalc.java to the gen/aidl dir, which the build
	// passes as an extra source root. Without the extra root the
	// compiler fails with "cannot be resolved to a type".
	extraDir := filepath.Join(dir, "extra-src", "com", "example", "aidl")
	if err := os.MkdirAll(extraDir, 0755); err != nil {
		t.Fatalf("mkdir extra src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extraDir, "ICalc.java"), []byte("package com.example.aidl;\n\npublic interface ICalc {\n  int add(int a, int b);\n}\n"), 0644); err != nil {
		t.Fatalf("write ICalc.java: %v", err)
	}
	callerDir := filepath.Join(dir, "src", "com", "example", "xtendtest")
	if err := os.WriteFile(filepath.Join(callerDir, "Caller.xtend"), []byte("package com.example.xtendtest\n\nimport com.example.aidl.ICalc\n\nclass Caller {\n  val ICalc calc\n  new(ICalc calc) {\n    this.calc = calc\n  }\n  def int addVia(int a, int b) {\n    calc.add(a, b)\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write Caller.xtend: %v", err)
	}
	extraGen := filepath.Join(dir, "extra-gen")
	if _, err := runXtendCompiler(compilerJars, projectCp, []string{filepath.Join(dir, "src"), filepath.Join(dir, "extra-src")}, extraGen, dir, javaExe, nil); err != nil {
		t.Fatalf("runXtendCompiler (extra source root): %v", err)
	}
	callerGen := filepath.Join(extraGen, "com", "example", "xtendtest", "Caller.java")
	callerData, err := os.ReadFile(callerGen)
	if err != nil {
		t.Fatalf("read generated Caller.java: %v", err)
	}
	if !strings.Contains(string(callerData), "public int addVia(final int a, final int b)") {
		t.Fatalf("generated Caller.java is missing the addVia method:\n%s", string(callerData))
	}
	// The extra root's Java must NOT be copied into the output
	// dir: it already feeds javac from its own location, and a
	// second copy would compile the same class twice.
	if _, err := os.Stat(filepath.Join(extraGen, "com", "example", "aidl", "ICalc.java")); !os.IsNotExist(err) {
		t.Fatal("Xtend compiler copied the extra source root's Java into the output dir — ICalc.java must stay out of gen/")
	}

	// Broken file: undefined variable — the compiler must fail
	// (exit 1) and the error must name the problem.
	brokenDir := filepath.Join(dir, "broken-src", "com", "example", "broken")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatalf("mkdir broken src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "Broken.xtend"), []byte("package com.example.broken\n\nclass Broken {\n  def String greet(String name) {\n    return \"Hello, \" + name + unknownVariable\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write broken .xtend: %v", err)
	}
	brokenGen := filepath.Join(dir, "broken-gen")
	if _, err := runXtendCompiler(compilerJars, projectCp, []string{filepath.Join(dir, "broken-src")}, brokenGen, dir, javaExe, nil); err == nil {
		t.Fatal("expected the compiler to fail on a broken .xtend file, got nil error")
	} else if !strings.Contains(err.Error(), "unknownVariable") {
		t.Fatalf("compiler error must name the problem, got: %v", err)
	}
}

// TestRunAixfyXtendCompiler runs OUR driver (AixfyXtend, the bundled
// driver+engine jars) over a good .xtend file and a broken one — same shape as
// TestRunXtendCompiler, but through the driver entry point and the
// args file. Skips when the bundled jar is not in the repo (it is
// built by scripts/rebuild-aixfyxtend-jar.sh).
func TestRunAixfyXtendCompiler(t *testing.T) {
	driverJar := "../../compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar"
	if _, err := os.Stat(driverJar); err != nil {
		t.Skip("no bundled AixfyXtend jar in the repo, skipping driver test")
	}
	absJar, err := filepath.Abs(driverJar)
	if err != nil {
		t.Fatalf("abs driver jar: %v", err)
	}
	engineJar, err := filepath.Abs("../../compilers/xtend-compiler/xtend-engine-2.38.0.jar")
	if err != nil {
		t.Fatalf("abs engine jar: %v", err)
	}
	if _, err := os.Stat(engineJar); err != nil {
		t.Skip("no bundled Xtend engine jar in the repo, skipping driver test")
	}
	driverCp := []string{absJar, engineJar}
	javaExe := "/home/hatch/workspace/tools/jdk-17/bin/java"
	if _, err := os.Stat(javaExe); err != nil {
		t.Skip("no JDK 17 in the sandbox, skipping driver test")
	}
	// The two runtime libraries are the whole project classpath
	// here — the good file is plain Xtend, no Android classes.
	xbase := "../../dependencies/org/eclipse/xtext/org.eclipse.xtext.xbase.lib/2.38.0/org.eclipse.xtext.xbase.lib-2.38.0.jar"
	xlib := "../../dependencies/org/eclipse/xtend/org.eclipse.xtend.lib/2.38.0/org.eclipse.xtend.lib-2.38.0.jar"
	for _, j := range []string{xbase, xlib} {
		if _, err := os.Stat(j); err != nil {
			t.Skip("Xtend runtime lib missing from dependencies/, skipping driver test")
		}
	}
	abs := func(p string) string {
		a, err := filepath.Abs(p)
		if err != nil {
			t.Fatalf("abs %s: %v", p, err)
		}
		return a
	}
	projectCp := []string{abs(xbase), abs(xlib)}

	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src", "com", "example", "xtendtest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	good := filepath.Join(srcDir, "Greeter.xtend")
	if err := os.WriteFile(good, []byte("package com.example.xtendtest\n\nclass Greeter {\n  def String greet(String name) {\n    return '''Hello «name»'''\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write .xtend: %v", err)
	}
	genDir := filepath.Join(dir, "gen")
	argsFile := filepath.Join(dir, "xtendc.args")
	if _, err := runAixfyXtendCompiler(driverCp, projectCp, []string{filepath.Join(dir, "src")}, genDir, dir, javaExe, argsFile, nil); err != nil {
		t.Fatalf("runAixfyXtendCompiler (good file): %v", err)
	}
	// The driver args file must pin the temp dir: without
	// --tempdir the engine falls back to the JVM default, which
	// on the phone is the Termux JDK's compiled-in
	// /data/data/com.termux/files/usr/tmp (see xtendTempDir).
	argsData, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read driver args file: %v", err)
	}
	if !strings.Contains(string(argsData), "--tempdir") || !strings.Contains(string(argsData), dir) {
		t.Fatalf("driver args file must pin --tempdir to %q, got:\n%s", dir, string(argsData))
	}
	generated := filepath.Join(genDir, "com", "example", "xtendtest", "Greeter.java")
	data, err := os.ReadFile(generated)
	if err != nil {
		t.Fatalf("read generated Java: %v", err)
	}
	if !strings.Contains(string(data), "public String greet(final String name)") {
		t.Fatalf("generated Java is missing the greet method:\n%s", string(data))
	}
	if strings.Contains(string(data), "\uFFFD") {
		t.Fatalf("generated template Java has U+FFFD — the « » interpolation was lost:\n%s", string(data))
	}

	// Broken file: the driver must exit 1 and name the problem.
	// (This is the driver's improvement over Eclipse's Main, which
	// can exit 0 while errors were reported.)
	brokenDir := filepath.Join(dir, "broken-src", "com", "example", "broken")
	if err := os.MkdirAll(brokenDir, 0755); err != nil {
		t.Fatalf("mkdir broken src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(brokenDir, "Broken.xtend"), []byte("package com.example.broken\n\nclass Broken {\n  def String greet(String name) {\n    return \"Hello, \" + name + unknownVariable\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write broken .xtend: %v", err)
	}
	brokenGen := filepath.Join(dir, "broken-gen")
	brokenArgs := filepath.Join(dir, "xtendc-broken.args")
	if _, err := runAixfyXtendCompiler(driverCp, projectCp, []string{filepath.Join(dir, "broken-src")}, brokenGen, dir, javaExe, brokenArgs, nil); err == nil {
		t.Fatal("expected the driver to fail on a broken .xtend file, got nil error")
	} else if !strings.Contains(err.Error(), "unknownVariable") {
		t.Fatalf("driver error must name the problem, got: %v", err)
	}
}

// TestCompileXtendFilesMissingCompiler: with no compiler in the
// build-libs box the build step must fail loudly with the sync
// hint — never a silent skip, and never a bare "not found".
func TestCompileXtendFilesMissingCompiler(t *testing.T) {
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	srcDir := filepath.Join(dir, "src", "com", "example", "xtendtest")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	xtendFile := filepath.Join(srcDir, "Greeter.xtend")
	if err := os.WriteFile(xtendFile, []byte("package com.example.xtendtest\n\nclass Greeter {\n  def String greet(String name) {\n    return \"Hello, \" + name\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write .xtend: %v", err)
	}

	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), lib: lib}
	cfg := &config.Config{MinSDK: 7, Xtend: true}
	if _, err := bc.compileXtendFiles(cfg, []string{xtendFile}, nil); err == nil {
		t.Fatal("expected a loud error with no Xtend compiler synced, got nil")
	} else if !strings.Contains(err.Error(), "aixfy sync") {
		t.Fatalf("missing-compiler error must tell the user to run `aixfy sync`, got: %v", err)
	}
}

// TestXtendTempDir: the temp-dir resolution the Xtend compiler
// depends on — $TMPDIR when set, the tool root's temp/xtend
// otherwise, the OS temp dir with no tool tree — and a loud error
// naming the path when the dir cannot be created or written.
func TestXtendTempDir(t *testing.T) {
	// (a) $TMPDIR set: used as-is, created first.
	dir := t.TempDir()
	myTmp := filepath.Join(dir, "mytmp")
	t.Setenv("TMPDIR", myTmp)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := xtendTempDir(fs)
	if err != nil {
		t.Fatalf("xtendTempDir ($TMPDIR set): %v", err)
	}
	if got != myTmp {
		t.Fatalf("xtendTempDir ($TMPDIR set) = %q, want %q", got, myTmp)
	}
	if fi, err := os.Stat(myTmp); err != nil || !fi.IsDir() {
		t.Fatalf("$TMPDIR dir was not created: %v", err)
	}

	// (b) $TMPDIR set but uncreatable: loud error naming the path.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("not a dir"), 0644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	badTmp := filepath.Join(blocker, "tmp")
	t.Setenv("TMPDIR", badTmp)
	if _, err := xtendTempDir(fs); err == nil {
		t.Fatal("expected a loud error for an uncreatable $TMPDIR, got nil")
	} else if !strings.Contains(err.Error(), badTmp) {
		t.Fatalf("temp-dir error must name the path %q, got: %v", badTmp, err)
	}

	// (c) $TMPDIR unset + tool root: <root>/temp/xtend, created.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "platform"), 0755); err != nil {
		t.Fatalf("mkdir platform marker: %v", err)
	}
	t.Setenv("TMPDIR", "")
	t.Setenv("AIXFY_HOME", root)
	fs2, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (tool root): %v", err)
	}
	got, err = xtendTempDir(fs2)
	if err != nil {
		t.Fatalf("xtendTempDir (tool root): %v", err)
	}
	want := filepath.Join(root, "temp", "xtend")
	if got != want {
		t.Fatalf("xtendTempDir (tool root) = %q, want %q", got, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("tool-root temp dir was not created: %v", err)
	}

	// (d) $TMPDIR unset + no tool root: OS temp dir fallback.
	t.Setenv("AIXFY_HOME", t.TempDir())
	fs3, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (no tool root): %v", err)
	}
	got, err = xtendTempDir(fs3)
	if err != nil {
		t.Fatalf("xtendTempDir (no tool root): %v", err)
	}
	want = filepath.Join(os.TempDir(), "aixfy-xtend")
	if got != want {
		t.Fatalf("xtendTempDir (no tool root) = %q, want %q", got, want)
	}

	// (e) App environment + bad inherited $TMPDIR (the real
	// Termux app's tmp path on the phone, 2026-12-17): never
	// passed through, never a loud failure — the app-owned
	// tool-root temp wins.
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	t.Setenv("TMPDIR", badTmp)
	t.Setenv("AIXFY_HOME", root)
	got, err = xtendTempDir(fs2)
	if err != nil {
		t.Fatalf("xtendTempDir (app env, bad $TMPDIR): %v", err)
	}
	if want := filepath.Join(root, "temp", "xtend"); got != want {
		t.Fatalf("xtendTempDir (app env, bad $TMPDIR) = %q, want app-owned %q", got, want)
	}
	if got, err := gradleTempDir(fs2); err != nil || got != filepath.Join(root, "temp", "gradle") {
		t.Fatalf("gradleTempDir (app env, bad $TMPDIR) = %q, %v; want app-owned temp/gradle", got, err)
	}
}

// TestKotlinTempDir: the Kotlin compiler JVMs take the same
// pinned temp dir as Xtend (see compilerTempDir) — $TMPDIR when
// set, else the tool root's temp/kotlin — so a phone JVM never
// falls back to the Termux JDK's compiled-in tmpdir.
func TestKotlinTempDir(t *testing.T) {
	dir := t.TempDir()
	myTmp := filepath.Join(dir, "mytmp")
	t.Setenv("TMPDIR", myTmp)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	got, err := kotlinTempDir(fs)
	if err != nil {
		t.Fatalf("kotlinTempDir ($TMPDIR set): %v", err)
	}
	if got != myTmp {
		t.Fatalf("kotlinTempDir ($TMPDIR set) = %q, want %q", got, myTmp)
	}
	if fi, err := os.Stat(myTmp); err != nil || !fi.IsDir() {
		t.Fatalf("$TMPDIR dir was not created: %v", err)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "platform"), 0755); err != nil {
		t.Fatalf("mkdir platform marker: %v", err)
	}
	t.Setenv("TMPDIR", "")
	t.Setenv("AIXFY_HOME", root)
	fs2, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (tool root): %v", err)
	}
	got, err = kotlinTempDir(fs2)
	if err != nil {
		t.Fatalf("kotlinTempDir (tool root): %v", err)
	}
	want := filepath.Join(root, "temp", "kotlin")
	if got != want {
		t.Fatalf("kotlinTempDir (tool root) = %q, want %q", got, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("tool-root temp dir was not created: %v", err)
	}
}

// TestXtendRuntimeLibCoords: the two runtime libraries, pinned to
// the same version as the compiler.
func TestXtendRuntimeLibCoords(t *testing.T) {
	coords := services.XtendRuntimeLibCoords()
	if len(coords) != 2 {
		t.Fatalf("expected 2 Xtend runtime lib coords, got %v", coords)
	}
	for _, c := range coords {
		if !strings.HasSuffix(c, ":2.38.0") {
			t.Fatalf("runtime lib coord %q must pin the compiler version 2.38.0", c)
		}
	}
	if services.XtendCoreCoord != "org.eclipse.xtend:org.eclipse.xtend.core:2.38.0" {
		t.Fatalf("compiler coord changed: %q", services.XtendCoreCoord)
	}
}
