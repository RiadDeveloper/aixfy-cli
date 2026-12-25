package commands

import (
	"aixfy/pkg/config"
	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/fatih/color"
)

// ==========================================
// `aixfy test` (round 6)
// ==========================================
//
// Runs JUnit tests for the extension on a plain JVM — no phone, no
// Companion. Test sources live in test/, mirroring src/, and are named
// *Test.java / *Test.kt. Components may be Java, Kotlin or Xtend:
// `test --init` discovers all three and scaffolds a Java test for an
// Xtend component (B8R6-02 — the Xtend class compiles to a Java class
// the Java test calls directly). They compile against the exact classpath the
// build uses (project deps + provided deps + android.jar + kawa.jar),
// plus the compiled extension classes, and run under the JUnit Platform
// Console Standalone runner (one jar, runs JUnit 5 and JUnit 4 tests).
//
// What runs here and what does not: pure-logic @SimpleFunction methods
// (list math, strings, JSON) run fine — a component can be built with a
// stub ComponentContainer whose $form() returns null. Anything that
// touches android.* fails loudly with RuntimeException("Stub!") because
// android.jar is a stub jar; those tests need Robolectric (a later
// version) or a device.

const (
	consoleStandaloneCoord = "org.junit.platform:junit-platform-console-standalone:1.10.2"
	// NOTE: no separate junit:junit:4.13.2 coordinate (7th/B-IMP):
	// the console-standalone jar already bundles JUnit 4.13.2
	// (org/junit/* byte-identical to junit-4.13.2.jar, plus
	// hamcrest-core 1.3 and the vintage engine), so resolving it
	// separately only put the same classes on the test classpath
	// twice and cost an extra Maven fetch. JUnit 4 tests still run
	// through the bundled vintage engine. If a future console
	// bump drops the bundled JUnit 4, the regression test
	// TestConsoleStandaloneBundlesJUnit4 fails loudly instead of
	// silently breaking JUnit 4 tests.
)

type TestCommand struct {
	fs          *services.FileService
	lgr         *services.Logger
	lib         *services.LibService
	robolectric bool
	coverage    bool
	jacocoAgent string
}

func NewTestCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *TestCommand {
	return &TestCommand{fs: fs, lgr: lgr, lib: lib}
}

type testFile struct {
	path  string // absolute path
	pkg   string // package from the source file
	lang  string // "java" or "kotlin"
	class string // simple class name (file name without extension)
}

func (t testFile) fqcn() string {
	if t.pkg == "" {
		return t.class
	}
	return t.pkg + "." + t.class
}

// kotlinTestRuntimeJars fetches the Kotlin runtime jars for a Java
// project that has Kotlin tests. A fetch failure used to be
// swallowed silently, so the tests then failed later with a
// confusing missing-symbol error; it now warns loudly up front.
func (tc *TestCommand) kotlinTestRuntimeJars(ktVer string) []string {
	jars, err := tc.lib.KotlinRuntimeJars(ktVer)
	if err != nil {
		tc.lgr.Warn(fmt.Sprintf("Could not fetch the Kotlin runtime for Kotlin tests (%s): %v — tests using Kotlin stdlib may fail to compile.", ktVer, err))
		return nil
	}
	return jars
}

// Run executes `aixfy test`. filter matches test class names (substring);
// init scaffolds a first test for every component; noBuild skips
// compiling the extension; list only prints the discovered tests;
// robolectric is not implemented in this version and fails with a clear
// message.
func (tc *TestCommand) Run(filter string, init, noBuild, list, robolectric bool) int {
	tc.robolectric = robolectric
	// Two flag pairs that used to be silently ignored (P2-02): --init
	// scaffolds tests and never compiles anything, so --list (list
	// the tests already there) and --no-build (skip a build that
	// never happens) have nothing to do beside it. Fail loudly
	// instead of running one half and dropping the other.
	if init && list {
		tc.lgr.Err("`aixfy test --init --list` makes no sense: --init scaffolds tests, --list lists the ones already there. Run one or the other.")
		return 1
	}
	if init && noBuild {
		tc.lgr.Err("`aixfy test --init --no-build` makes no sense: --init only scaffolds test files and never compiles anything, so there is no build to skip.")
		return 1
	}

	cfg, err := config.LoadConfig(tc.fs.ConfigFile())
	if err != nil {
		// A missing file and a broken file are different problems:
		// don't tell the user there is no aixfy.yml when one exists
		// but fails to parse (e.g. an unknown key).
		if os.IsNotExist(err) {
			tc.lgr.Err("Not an aixfy project — no aixfy.yml here.")
		} else {
			tc.lgr.Err("Invalid aixfy.yml: " + err.Error())
		}
		return 1
	}
	tc.fs.SetJavaHome(cfg.JavaHome)
	if _, err := tc.fs.JavaHomeDir(); err != nil {
		tc.lgr.Err(tc.fs.JavaHomeErrorText(err))
		return 1
	}

	if init {
		return tc.runInit(cfg, filter)
	}

	tests, err := tc.discoverTests()
	if err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not list tests: %v", err))
		return 1
	}
	if len(tests) == 0 {
		tc.lgr.Log("No tests found under test/ — run `aixfy test --init` to scaffold a first test.")
		return 1
	}

	// --filter applies to --list too: it used to be ignored there,
	// so `aixfy test --list --filter Helper` listed every test
	// (P2-02). Same matching as the run path — class name or
	// package-qualified name contains the filter.
	selected := tests
	if filter != "" {
		selected = nil
		for _, t := range tests {
			if strings.Contains(t.class, filter) || strings.Contains(t.fqcn(), filter) {
				selected = append(selected, t)
			}
		}
		if len(selected) == 0 {
			tc.lgr.Err(fmt.Sprintf("No test matches %q.", filter))
			return 1
		}
	}

	if list {
		for _, t := range selected {
			tc.lgr.Log("  " + t.fqcn())
		}
		return 0
	}

	// Take the same build lock `aixfy build` holds: from here on
	// the command compiles into the shared build dirs
	// (bc.compile() RemoveAlls the classes/kapt dirs, and the
	// Kotlin test compile writes the shared kotlinc.args), so a
	// concurrent build or clean would race it. --init and --list
	// never touch the build dirs and return before this point.
	unlock, err := acquireBuildLock(tc.fs)
	if err != nil {
		tc.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	bc := NewBuildCommand(tc.fs, tc.lgr, tc.lib)
	if !noBuild {
		// Same sync check as `aixfy build`: a first run must fetch the
		// dependencies before anything can compile.
		needDevSync := bc.devDepsNeedSync(cfg)
		var extDeps []resolver.Artifact
		var needProjectSync bool
		if extDeps, err = tc.lib.ExtensionDependencies(cfg, false, true, true); err != nil {
			tc.lgr.Warn(fmt.Sprintf("Could not list extension dependencies (%v); assuming a sync is needed.", err))
			needProjectSync = true
		} else {
			dc := NewDepsCommand(tc.fs, tc.lgr, tc.lib)
			needProjectSync = dc.doProjectDepsNeedSync(cfg, extDeps)
		}
		if needDevSync || needProjectSync {
			dc := NewDepsCommand(tc.fs, tc.lgr, tc.lib)
			// The test holds the build lock already (B2-L1:
			// LockHeld), so its internal sync must not take it
			// again — the lock is not re-entrant. NoSources for
			// the same reason as the build's internal sync: the
			// test compile never needs -sources.jar, and fetching
			// them on a cold sync can stall the run.
			if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{LockHeld: true, NoSources: true}); code != 0 {
				return code
			}
		}
		tc.lgr.StartTaskWhy("Compile", "building your extension and its tests")
		if err := bc.compile(cfg); err != nil {
			tc.lgr.StopTask(false)
			return 1
		}
		tc.lgr.StopTask(true)
	} else if !tc.hasCompiledClasses() {
		tc.lgr.Err("No compiled extension classes found — run `aixfy test` without --no-build first (or run `aixfy build`).")
		return 1
	}

	// Test classpath: the build's compile classpath + the compiled
	// extension classes + the test runner jars.
	compileClasspath, err := bc.buildCompileClasspath(cfg)
	if err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not build the test classpath: %v", err))
		return 1
	}
	ktVer := cfg.Kotlin.CompilerVersion
	if ktVer == "" {
		ktVer = utils.DefaultKtVersion
	}
	hasKtTests := false
	for _, t := range selected {
		if t.lang == "kotlin" {
			hasKtTests = true
		}
	}
	if hasKtTests && !cfg.Kotlin.Enabled {
		// A Java project with Kotlin tests still needs the Kotlin runtime.
		compileClasspath = append(compileClasspath, tc.kotlinTestRuntimeJars(ktVer)...)
	}

	res := resolver.NewArtifactResolver(cfg.Repositories)
	wireResolverWarn(res, tc.lgr)
	defer res.CloseHttpConn()
	consoleJars, err := tc.resolveTool(res, consoleStandaloneCoord)
	if err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not fetch the test runner (%s): %v", consoleStandaloneCoord, err))
		return 1
	}
	testCp := append([]string{}, compileClasspath...)
	testCp = append(testCp, tc.fs.BuildClassesDir())
	testCp = append(testCp, consoleJars...)
	if tc.robolectric {
		roboJars, err := tc.resolveTool(res, "org.robolectric:robolectric:4.14.1")
		if err != nil {
			tc.lgr.Err(fmt.Sprintf("Could not fetch Robolectric: %v", err))
			return 1
		}
		testCp = append(testCp, roboJars...)
		tc.lgr.Log("Robolectric on the test classpath — android.* shadows are available")
	}
	if os.Getenv("AIXFY_TEST_COVERAGE") == "1" {
		tc.coverage = true
		agentJars, err := tc.resolveTool(res, "org.jacoco:org.jacoco.agent:0.8.12")
		if err != nil {
			tc.lgr.Err(fmt.Sprintf("Could not fetch JaCoCo agent: %v", err))
			return 1
		}
		for _, j := range agentJars {
			if strings.Contains(filepath.Base(j), "agent") {
				tc.jacocoAgent = j
			}
		}
	}

	// Compile the test sources into a fresh test-classes dir.
	testClassesDir := tc.fs.TestClassesDir()
	if err := os.RemoveAll(testClassesDir); err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not clean %s: %v", testClassesDir, err))
		return 1
	}
	if err := os.MkdirAll(testClassesDir, 0755); err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not create %s: %v", testClassesDir, err))
		return 1
	}
	var javaTests, ktTests []testFile
	for _, t := range selected {
		if t.lang == "kotlin" {
			ktTests = append(ktTests, t)
		} else {
			javaTests = append(javaTests, t)
		}
	}
	if len(javaTests) > 0 {
		if err := tc.compileJavaTests(bc, cfg, testCp, javaTests, testClassesDir); err != nil {
			tc.lgr.Err(fmt.Sprintf("Failed to compile test sources: %v", err))
			return 1
		}
	}
	if len(ktTests) > 0 {
		if err := tc.compileKotlinTests(bc, cfg, testCp, ktTests, testClassesDir, ktVer); err != nil {
			tc.lgr.Err(fmt.Sprintf("Failed to compile test sources: %v", err))
			return 1
		}
	}

	return tc.runTests(bc, selectConsoleJar(consoleJars), testCp, selected, testClassesDir, filter != "")
}

// ==========================================
// `aixfy test --init` — scaffold a first test
// ==========================================

type componentMethod struct {
	name   string
	params []componentParam // in order
}

type componentParam struct {
	typeName string
	name     string
}

type componentInfo struct {
	pkg     string
	lang    string // "java", "kotlin" or "xtend"
	class   string
	methods []componentMethod
}

// runInit scaffolds a first test for every component in the project
// under test/. It never overwrites an existing test file — those are
// reported as skipped. It fails only when no component is found or a
// new test file cannot be written. A non-empty filter scaffolds only
// the components whose class name or package-qualified name contains
// it (same matching as test selection): `aixfy test --init --filter
// Helper` used to scaffold every component and silently drop the
// filter (P2-02). A filter that matches nothing fails loudly instead
// of scaffolding nothing and reporting success.
//
// An existing test is detected wherever it lives under test/, not
// just at the path --init would write: the scaffold namespaces by
// package (test/<package-path>/<Class>Test.java), but older projects
// keep flat tests (test/<Class>Test.java). Writing a second copy
// under the other layout used to silently duplicate the test class,
// and discovery then listed (and compiled) it twice (C-R1). A
// component whose test class already exists anywhere under test/
// is skipped, with a warning naming the file that already holds it.
func (tc *TestCommand) runInit(cfg *config.Config, filter string) int {
	comps, err := tc.findComponents()
	if err != nil {
		tc.lgr.Err(err.Error())
		return 1
	}
	if filter != "" {
		selected := comps[:0]
		for _, comp := range comps {
			fqcn := comp.class
			if comp.pkg != "" {
				fqcn = comp.pkg + "." + comp.class
			}
			if strings.Contains(comp.class, filter) || strings.Contains(fqcn, filter) {
				selected = append(selected, comp)
			}
		}
		if len(selected) == 0 {
			tc.lgr.Err(fmt.Sprintf("No component matches %q.", filter))
			return 1
		}
		comps = selected
	}
	if err := os.MkdirAll(tc.fs.TestDir(), 0755); err != nil {
		tc.lgr.Err(fmt.Sprintf("Could not create test/: %v", err))
		return 1
	}
	// Tests already on disk, by fully-qualified test class name:
	// a component is skipped when its test exists anywhere under
	// test/, not only at the path below (C-R1 — see the doc
	// comment above). A broken test dir is not a reason to
	// scaffold duplicates: discovery only ever returns nil here
	// (a missing test/ dir means no tests, not an error).
	existingTests := make(map[string]string)
	if found, err := tc.discoverTests(); err == nil {
		for _, t := range found {
			existingTests[t.fqcn()] = t.path
		}
	}
	created, skipped := 0, 0
	for _, comp := range comps {
		ext := ".java"
		if comp.lang == "kotlin" {
			ext = ".kt"
		}
		// Namespace by package: two components with the same class
		// name in different packages used to collide on one flat
		// test/<Class>Test file.
		testDir := tc.fs.TestDir()
		if comp.pkg != "" {
			testDir = filepath.Join(testDir, filepath.Join(strings.Split(comp.pkg, ".")...))
		}
		if err := os.MkdirAll(testDir, 0755); err != nil {
			tc.lgr.Err(fmt.Sprintf("Could not create %s: %v", testDir, err))
			return 1
		}
		testPath := filepath.Join(testDir, comp.class+"Test"+ext)
		if _, err := os.Stat(testPath); err == nil {
			tc.lgr.Log(fmt.Sprintf("%s already exists — skipping.", testPath))
			skipped++
			continue
		}
		// The test class exists, just not at the path --init
		// would write (e.g. a flat test/<Class>Test.java from
		// before the package-namespaced layout): writing a
		// second copy would duplicate the class. Skip loudly,
		// naming the file that already holds the test.
		testFQCN := comp.class + "Test"
		if comp.pkg != "" {
			testFQCN = comp.pkg + "." + testFQCN
		}
		if existingPath, ok := existingTests[testFQCN]; ok {
			tc.lgr.Warn(fmt.Sprintf("%s already has a test at %s — skipping (run `aixfy test --list` to see it).", comp.class, existingPath))
			skipped++
			continue
		}
		var content string
		if comp.lang == "kotlin" {
			content = scaffoldKotlinTest(comp)
		} else {
			// Java and Xtend alike: an Xtend component compiles
			// to a Java class, so the Java test calls it
			// directly (B8R6-02).
			content = scaffoldJavaTest(comp)
		}
		if err := os.WriteFile(testPath, []byte(content), 0644); err != nil {
			tc.lgr.Err(fmt.Sprintf("Could not write %s: %v", testPath, err))
			return 1
		}
		// A method whose parameters the scaffold cannot fabricate
		// a literal for is silently dropped from the generated
		// test (only the fallback builds() test remains): name
		// the skipped methods so the developer knows the
		// scaffold did not cover them.
		if skippedMethods := skippedScaffoldMethods(comp); len(skippedMethods) > 0 {
			tc.lgr.Warn(fmt.Sprintf("%s: no test generated for %s — the scaffold has no literal for one of their parameter types; add a test for them by hand.", comp.class, strings.Join(skippedMethods, ", ")))
		}
		tc.lgr.Info(fmt.Sprintf("Created %s — run `aixfy test` to run it.", testPath))
		created++
	}
	if created == 0 && skipped == 0 {
		tc.lgr.Err("No test was created.")
		return 1
	}
	return 0
}

var (
	packageLineRe = regexp.MustCompile(`(?m)^\s*package\s+([A-Za-z0-9_.]+)`)
	// Any run of class modifiers, not just "public" + "final":
	// "public abstract class Foo" used to match nothing, so the
	// whole component was skipped by findComponents.
	javaClassRe = regexp.MustCompile(`(?m)^\s*(?:(?:public|private|protected|abstract|final|static|sealed|non-sealed)\s+)*class\s+([A-Z][A-Za-z0-9_]*)`)
	ktClassRe   = regexp.MustCompile(`(?m)^\s*(?:(?:public|internal|private|protected|open|abstract|final|sealed|data|annotation|enum|inner|value|actual|expect)\s+)*class\s+([A-Z][A-Za-z0-9_]*)`)
	// Java: a public method declaration after the @SimpleFunction
	// annotation (the annotation itself is skipped with balanced
	// parens first — its description may contain ')').
	javaMethodRe = regexp.MustCompile(`(?m)\A\s*public\s+([A-Za-z0-9_<>\[\].,? ]+?)\s+([A-Za-z][A-Za-z0-9_]*)\s*\(`)
	// Kotlin: a fun declaration after the @SimpleFunction
	// annotation. Modifier runs before fun (public, override,
	// open, ...) are allowed, like the Java side. A generic
	// declaration carries its type parameters between `fun` and
	// the name (fun <T> foo(), fun <T, R> foo()).
	ktMethodRe = regexp.MustCompile(`(?m)\A\s*(?:(?:public|open|override|internal|protected|final|suspend|actual|expect)\s+)*fun\s+(?:<[^>]*>\s+)?([A-Za-z][A-Za-z0-9_]*)\s*\(`)
	// Xtend: a def declaration after the @SimpleFunction
	// annotation (B8R6-02). The return type is optional
	// (`def int SumAll(...)`, `def SumAll(...)`), and `override`
	// may precede `def`. The Java scanner finds zero methods
	// here — Xtend has no `public <Type> name(` shape — so the
	// scaffold would otherwise emit only the builds() fallback
	// and never test the component's methods. The optional
	// return-type group is lazy: on `def SumAll(` it backtracks
	// to empty so the name group still wins.
	xtendMethodRe = regexp.MustCompile(`(?m)\A\s*(?:(?:override|public|protected|private|static|final|abstract|def)\s+)*def\s+(?:([A-Za-z][A-Za-z0-9_<>\[\].,? ]*?)\s+)?([A-Za-z][A-Za-z0-9_]*)\s*\(`)
)

// skipBalancedParens advances past a '(' ... ')' group starting at
// src[i] == '(', handling nesting and string literals, and returns
// the index just past the closing paren (or -1 if unbalanced).
func skipBalancedParens(src string, i int) int {
	depth := 0
	inStr := false
	for ; i < len(src); i++ {
		c := src[i]
		if c == '"' && (i == 0 || src[i-1] != '\\') {
			inStr = !inStr
		}
		if inStr {
			continue
		}
		switch c {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// methodParams returns the parameter list after the '(' at src[i],
// skipping nested parens (e.g. a default value or a generic type).
func methodParams(src string, i int) (string, int) {
	end := skipBalancedParens(src, i)
	if end < 0 {
		return "", -1
	}
	return src[i+1 : end-1], end
}

// componentAnnotationIndices returns the offset of every
// @DesignerComponent (or its short alias @Component)
// annotation in a source file, in order. Mentions inside
// comments or string literals are not annotations (D5-L3): a
// comment mentioning @Component above a plain helper class
// used to scaffold an uncompilable test for that class. A
// longer name such as @Components or @ComponentScan is not
// one either — the name must end at a word boundary. "@Component"
// cannot match inside "@DesignerComponent" — the '@' there is
// followed by 'D', not 'C' — so the two searches never
// confuse each other.
func componentAnnotationIndices(data []byte) []int {
	var out []int
	src := string(data)
	inLineComment, inBlockComment := false, false
	inStr, inChar, inRawStr := false, false, false
	for i := 0; i < len(src); {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
			}
			i++
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inRawStr {
			// Kotlin raw string / Java text block: skip to
			// the closing """.
			if strings.HasPrefix(src[i:], `"""`) {
				inRawStr = false
				i += 3
				continue
			}
			i++
			continue
		}
		if inStr {
			if c == '\\' {
				i += 2
				continue
			}
			if c == '"' {
				inStr = false
			}
			i++
			continue
		}
		if inChar {
			if c == '\\' {
				i += 2
				continue
			}
			if c == '\'' {
				inChar = false
			}
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			inLineComment = true
			i += 2
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			inBlockComment = true
			i += 2
			continue
		}
		if c == '"' {
			if strings.HasPrefix(src[i:], `"""`) {
				inRawStr = true
				i += 3
				continue
			}
			inStr = true
			i++
			continue
		}
		if c == '\'' {
			inChar = true
			i++
			continue
		}
		if c == '@' {
			rest := src[i:]
			name := ""
			if strings.HasPrefix(rest, "@DesignerComponent") {
				name = "@DesignerComponent"
			} else if strings.HasPrefix(rest, "@Component") {
				name = "@Component"
			}
			if name != "" {
				after := i + len(name)
				if after >= len(src) || !isAnnotationNameChar(src[after]) {
					out = append(out, i)
				}
				i += len(name)
				continue
			}
		}
		i++
	}
	return out
}

// maskCommentsAndStrings returns a copy of src with every byte
// inside a line or block comment, a string or char literal, or
// a Kotlin raw string / Java text block replaced by a space,
// except newlines, which are kept so (?m)^ line anchors still
// line up (D7-L4). Offsets are unchanged, so a regex match on
// the masked text names the same span in the original. Used by
// findComponents' class search: the D5-L3 awareness lives in
// componentAnnotationIndices, but the class regex that runs
// right after it used to match a `class` inside a comment — a
// commented-out old implementation between the annotation and
// the real class won, and --init scaffolded a test for a class
// that does not exist.
func maskCommentsAndStrings(src string) string {
	out := []byte(src)
	inLineComment, inBlockComment := false, false
	inStr, inChar, inRawStr := false, false, false
	blank := func(i int) {
		if out[i] != '\n' {
			out[i] = ' '
		}
	}
	for i := 0; i < len(src); {
		c := src[i]
		if inLineComment {
			blank(i)
			if c == '\n' {
				inLineComment = false
			}
			i++
			continue
		}
		if inBlockComment {
			blank(i)
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				blank(i + 1)
				inBlockComment = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inRawStr {
			blank(i)
			if strings.HasPrefix(src[i:], `"""`) {
				blank(i + 1)
				blank(i + 2)
				inRawStr = false
				i += 3
				continue
			}
			i++
			continue
		}
		if inStr {
			blank(i)
			if c == '\\' && i+1 < len(src) {
				blank(i + 1)
				i += 2
				continue
			}
			if c == '"' {
				inStr = false
			}
			i++
			continue
		}
		if inChar {
			blank(i)
			if c == '\\' && i+1 < len(src) {
				blank(i + 1)
				i += 2
				continue
			}
			if c == '\'' {
				inChar = false
			}
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			blank(i)
			blank(i + 1)
			inLineComment = true
			i += 2
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			blank(i)
			blank(i + 1)
			inBlockComment = true
			i += 2
			continue
		}
		if c == '"' {
			if strings.HasPrefix(src[i:], `"""`) {
				blank(i)
				blank(i + 1)
				blank(i + 2)
				inRawStr = true
				i += 3
				continue
			}
			blank(i)
			inStr = true
			i++
			continue
		}
		if c == '\'' {
			blank(i)
			inChar = true
			i++
			continue
		}
		i++
	}
	return string(out)
}

// isAnnotationNameChar reports whether c can continue an
// annotation name — a letter, digit or underscore after
// @Component means a longer name (@Components,
// @ComponentScan), not the annotation itself.
func isAnnotationNameChar(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// componentAnnotationIndex returns the offset of the first
// @DesignerComponent (or its short alias @Component)
// annotation in a source file, or -1 when there is none.
func componentAnnotationIndex(data []byte) int {
	if idxs := componentAnnotationIndices(data); len(idxs) > 0 {
		return idxs[0]
	}
	return -1
}

// matchingBrace returns the index just past the '}' matching
// the '{' at src[open], or -1 when the braces never balance.
// String/char literals (including Kotlin raw strings and Java
// text blocks, D5-L4) and comments are skipped, so a brace
// inside them never counts.
func matchingBrace(src string, open int) int {
	depth := 0
	inStr, inChar, escaped := false, false, false
	inLineComment, inBlockComment := false, false
	for i := open; i < len(src); i++ {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '\'' {
				inChar = false
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			inLineComment = true
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		// A Kotlin raw string / Java text block is one literal
		// (D5-L4): a `"` inside it must never toggle the
		// string state, or an odd number of interior quotes
		// flips the parity and a `{` after the flip is counted
		// as a real brace. Skip the whole literal to its
		// closing """.
		if c == '"' && strings.HasPrefix(src[i:], `"""`) {
			if end := strings.Index(src[i+3:], `"""`); end >= 0 {
				i += 3 + end + 2
				continue
			}
			// Unterminated raw string: nothing after it is
			// code, so the braces never balance.
			return -1
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// firstCodeBrace returns the index of the first '{' at or after
// src[from] that is real code — not inside a line or block
// comment, a string or char literal, or a Kotlin raw string /
// Java text block (D6-L2) — or -1 when there is no such brace.
// findComponents must hand matchingBrace the class's own
// opening brace: a '{' inside the @DesignerComponent
// description string ("Use {name} here") or in a comment
// between the annotation and the class used to win the raw
// first-'{' search, so the span closed inside the same string
// (the class's methods were never scanned) or ran past the
// class into the next component (whose methods leaked into
// this component's test, which then did not compile). The scan
// mirrors matchingBrace's skipping, so the two agree on what
// counts as code.
//
// A '{' can also legally sit in the class header itself, before
// the class's own brace (D7-L2): a lambda default value in the
// primary constructor, or a lambda argument to a superclass
// constructor call — `class Super(val onReady: () -> Unit =
// { println("hi") }, ...)` — so a '{' inside balanced parens
// never wins either: the header's parens are tracked and only
// a '{' at paren depth 0 counts. Angle brackets need no
// tracking: a '{' cannot legally appear inside a type-argument
// list. Java is immune (no '{' can sit between a Java class
// name and its brace); Kotlin is not, but the rule is harmless
// for both.
func firstCodeBrace(src string, from int) int {
	inLineComment, inBlockComment := false, false
	inStr, inChar := false, false
	parenDepth := 0
	for i := from; i < len(src); i++ {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
			}
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inStr {
			if c == '\\' {
				i++
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if inChar {
			if c == '\\' {
				i++
			} else if c == '\'' {
				inChar = false
			}
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			inLineComment = true
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			inBlockComment = true
			i++
			continue
		}
		// A Kotlin raw string / Java text block is one
		// literal (D5-L4): skip it whole, as matchingBrace
		// does, so a '"' inside it never flips the string
		// state.
		if c == '"' && strings.HasPrefix(src[i:], `"""`) {
			if end := strings.Index(src[i+3:], `"""`); end >= 0 {
				i += 3 + end + 2
				continue
			}
			// Unterminated raw string: nothing after it is
			// code, so there is no class brace to find.
			return -1
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '(':
			parenDepth++
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
		case '{':
			if parenDepth == 0 {
				return i
			}
		}
	}
	return -1
}

// findComponents returns every @DesignerComponent (or
// @Component) class in the project, one componentInfo per
// annotation — a file declaring two components yields two
// entries, each with only its own class's @SimpleFunction
// methods (D4-L5).
func (tc *TestCommand) findComponents() ([]*componentInfo, error) {
	var comps []*componentInfo
	err := filepath.WalkDir(tc.fs.SrcDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".java" && ext != ".kt" && ext != ".xtend" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || (!strings.Contains(string(data), "@DesignerComponent") &&
			!strings.Contains(string(data), "@Component")) {
			return nil
		}
		lang := "java"
		if ext == ".kt" {
			lang = "kotlin"
		} else if ext == ".xtend" {
			// B8R6-02: Xtend projects were invisible to --init —
			// the walk skipped every non-.java/.kt file, so a
			// scaffolded Xtend component reported "no component
			// found under src/". Xtend declares classes like Java
			// (`class Foo extends ...`), so the Java class regex
			// finds the component; only the method scan is
			// Xtend-specific (`def`, see scanXtendMethods).
			lang = "xtend"
		}
		pkg := ""
		if m := packageLineRe.FindSubmatch(data); m != nil {
			pkg = string(m[1])
		}
		classRe := javaClassRe
		if lang == "kotlin" {
			classRe = ktClassRe
		}
		// One componentInfo per @DesignerComponent / @Component
		// annotation (D4-L5): a file may declare two components
		// (idiomatic in Kotlin, legal in Java), and the old
		// one-per-file shape merged them — the second
		// component's methods were scaffolded onto the first
		// component's test, which does not compile, and no
		// test was ever created for the second. Each
		// component's methods are scanned only inside its own
		// class body, so the other component's methods never
		// leak in.
		seen := make(map[string]bool)
		var fileComps []*componentInfo
		annIdxs := componentAnnotationIndices(data)
		for ai, idx := range annIdxs {
			// The component class is the one the annotation
			// sits on — not the first class in the file: a
			// helper class (Java) or an enum/data class
			// (Kotlin) declared above it used to win, and
			// --init scaffolded a test for a class with no
			// such constructor (D3-L10). The search runs
			// over the comment/string-masked text (D7-L4),
			// so a commented-out class between the
			// annotation and the real class never wins;
			// masking keeps offsets, so the match still
			// names the class in the original bytes.
			m := classRe.FindSubmatchIndex([]byte(maskCommentsAndStrings(string(data[idx:]))))
			if m == nil {
				continue
			}
			class := string(data[idx+m[2] : idx+m[3]])
			if seen[class] {
				continue
			}
			seen[class] = true
			c := &componentInfo{lang: lang, pkg: pkg, class: class}
			// Scope the method scan to this class's body:
			// from the annotation to the matching close
			// brace of the class's opening brace. A class
			// with no body (a Kotlin class with no braces)
			// has no methods to scan; scope to the next
			// annotation instead so nothing after it leaks
			// in either.
			span := string(data[idx:])
			// The class's opening brace is the first '{'
			// in real code after the class name (D6-L2):
			// a '{' inside the annotation's description
			// string or in a comment before the class is
			// not the class brace.
			braceRel := firstCodeBrace(span, m[1])
			if braceRel >= 0 {
				if end := matchingBrace(span, braceRel); end >= 0 {
					span = span[:end]
				}
			} else if ai+1 < len(annIdxs) {
				// No class body (a bodiless Kotlin class):
				// stop at the next annotation so the next
				// component's methods never leak in.
				span = span[:annIdxs[ai+1]-idx]
			}
			if lang == "kotlin" {
				c.methods = scanKotlinMethods(span)
			} else if lang == "xtend" {
				c.methods = scanXtendMethods(span)
			} else {
				c.methods = scanJavaMethods(span)
			}
			fileComps = append(fileComps, c)
		}
		if len(fileComps) == 0 && len(annIdxs) > 0 {
			// No annotation was followed by a class: fall
			// back to the first class in the file with a
			// file-wide method scan, as before — an
			// annotation with no class after it must not
			// make the whole file invisible. When there is
			// no real annotation at all (every mention was
			// in a comment or a string, or a longer name —
			// D5-L3), the file holds no component and the
			// fallback must not scaffold one either.
			c := &componentInfo{lang: lang, pkg: pkg}
			if m := classRe.FindSubmatch([]byte(maskCommentsAndStrings(string(data)))); m != nil {
				c.class = string(m[1])
			}
			if c.class == "" {
				return nil
			}
			if lang == "kotlin" {
				c.methods = scanKotlinMethods(string(data))
			} else if lang == "xtend" {
				c.methods = scanXtendMethods(string(data))
			} else {
				c.methods = scanJavaMethods(string(data))
			}
			fileComps = append(fileComps, c)
		}
		comps = append(comps, fileComps...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(comps) == 0 {
		return nil, fmt.Errorf("no component found under src/ — add a @DesignerComponent or @Component class first")
	}
	return comps, nil
}

// nextSimpleFunctionIndex returns the offset of the next
// @SimpleFunction annotation in src that is real code — not
// inside a line or block comment, a string or char literal, or
// a Kotlin raw string / Java text block (D7-L1) — or -1 when
// there is none. The D5-L3 awareness that
// componentAnnotationIndices has for @DesignerComponent never
// reached this loop: a mention in a method body's comment
// ("// @SimpleFunction public void Fake(...)") or string
// ("\"@SimpleFunction ...\"") used to scaffold a phantom test
// for a method that does not exist, and the generated test did
// not compile. The name must end at a word boundary, like the
// component annotations.
func nextSimpleFunctionIndex(src string) int {
	const name = "@SimpleFunction"
	inLineComment, inBlockComment := false, false
	inStr, inChar, inRawStr := false, false, false
	for i := 0; i < len(src); {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
			}
			i++
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i += 2
				continue
			}
			i++
			continue
		}
		if inRawStr {
			if strings.HasPrefix(src[i:], `"""`) {
				inRawStr = false
				i += 3
				continue
			}
			i++
			continue
		}
		if inStr {
			if c == '\\' {
				i += 2
				continue
			}
			if c == '"' {
				inStr = false
			}
			i++
			continue
		}
		if inChar {
			if c == '\\' {
				i += 2
				continue
			}
			if c == '\'' {
				inChar = false
			}
			i++
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '/' {
			inLineComment = true
			i += 2
			continue
		}
		if c == '/' && i+1 < len(src) && src[i+1] == '*' {
			inBlockComment = true
			i += 2
			continue
		}
		if c == '"' {
			if strings.HasPrefix(src[i:], `"""`) {
				inRawStr = true
				i += 3
				continue
			}
			inStr = true
			i++
			continue
		}
		if c == '\'' {
			inChar = true
			i++
			continue
		}
		if c == '@' && strings.HasPrefix(src[i:], name) {
			after := i + len(name)
			if after >= len(src) || !isAnnotationNameChar(src[after]) {
				return i
			}
			i += len(name)
			continue
		}
		i++
	}
	return -1
}

func scanJavaMethods(src string) []componentMethod {
	var methods []componentMethod
	for idx := nextSimpleFunctionIndex(src); idx != -1; idx = nextSimpleFunctionIndex(src) {
		rest := src[idx+len("@SimpleFunction"):]
		rest = strings.TrimLeft(rest, " \t")
		// A comment may sit between the annotation and its
		// (...) arguments, or between the annotation and the
		// declaration (D6-L3): skip it, or the method regex
		// below never matches and the method is silently
		// dropped from the scaffold.
		rest = skipWhitespaceAndComments(rest)
		if strings.HasPrefix(rest, "(") {
			end := skipBalancedParens(rest, 0)
			if end < 0 {
				// Unbalanced parens in one annotation must not
				// abort the whole scan: skip this occurrence
				// and keep looking for the next method.
				src = src[idx+len("@SimpleFunction"):]
				continue
			}
			rest = rest[end:]
		}
		// Another annotation may sit between @SimpleFunction
		// and the declaration (@Deprecated, say): skip it so
		// the method is still recognised.
		rest = skipAnnotations(rest)
		// A TYPE_USE annotation may sit on the return type, after
		// `public` (public @Options(X.class) String foo() — the
		// documented @Options shape): strip it so the method
		// regex sees the return type directly. Without this the
		// method never enters comp.methods, so not even the
		// skipped-method warning names it.
		rest = stripJavaReturnAnnotations(rest)
		rest = skipWhitespaceAndComments(rest)
		if m := javaMethodRe.FindStringSubmatch(rest); m != nil {
			// Find the '(' that opens the parameter list.
			parenIdx := strings.Index(rest, "(")
			if parenIdx >= 0 {
				params, end := methodParams(rest, parenIdx)
				if end < 0 {
					// Unbalanced parens in this method's
					// parameter list: skip the method, keep
					// scanning the rest.
					src = src[idx+len("@SimpleFunction"):]
					continue
				}
				methods = append(methods, componentMethod{
					name:   m[2],
					params: parseParamList(params, false),
				})
			}
		}
		src = src[idx+len("@SimpleFunction"):]
	}
	return methods
}

func scanKotlinMethods(src string) []componentMethod {
	var methods []componentMethod
	for idx := nextSimpleFunctionIndex(src); idx != -1; idx = nextSimpleFunctionIndex(src) {
		rest := src[idx+len("@SimpleFunction"):]
		rest = strings.TrimLeft(rest, " \t")
		// A comment may sit between the annotation and its
		// (...) arguments, or between the annotation and the
		// declaration (D6-L3): skip it, or the method regex
		// below never matches and the method is silently
		// dropped from the scaffold.
		rest = skipWhitespaceAndComments(rest)
		if strings.HasPrefix(rest, "(") {
			end := skipBalancedParens(rest, 0)
			if end < 0 {
				// Unbalanced parens in one annotation must not
				// abort the whole scan: skip this occurrence
				// and keep looking for the next method.
				src = src[idx+len("@SimpleFunction"):]
				continue
			}
			rest = rest[end:]
		}
		// Another annotation may sit between @SimpleFunction
		// and the declaration (@Deprecated, say): skip it so
		// the method is still recognised.
		rest = skipAnnotations(rest)
		rest = skipWhitespaceAndComments(rest)
		if m := ktMethodRe.FindStringSubmatch(rest); m != nil {
			parenIdx := strings.Index(rest, "(")
			if parenIdx >= 0 {
				params, end := methodParams(rest, parenIdx)
				if end < 0 {
					// Unbalanced parens in this method's
					// parameter list: skip the method, keep
					// scanning the rest.
					src = src[idx+len("@SimpleFunction"):]
					continue
				}
				methods = append(methods, componentMethod{
					name:   m[1],
					params: parseParamList(params, true),
				})
			}
		}
		src = src[idx+len("@SimpleFunction"):]
	}
	return methods
}

// scanXtendMethods mirrors scanJavaMethods for Xtend sources
// (B8R6-02): @SimpleFunction methods are `def` declarations with an
// optional return type, and Xtend parameters are Java-shaped
// (`Type name`), so the shared param parsing applies. Annotations
// between @SimpleFunction and the declaration, and comments between
// the annotation and its arguments, are skipped exactly as on the
// Java side.
func scanXtendMethods(src string) []componentMethod {
	var methods []componentMethod
	for idx := nextSimpleFunctionIndex(src); idx != -1; idx = nextSimpleFunctionIndex(src) {
		rest := src[idx+len("@SimpleFunction"):]
		rest = strings.TrimLeft(rest, " \t")
		rest = skipWhitespaceAndComments(rest)
		if strings.HasPrefix(rest, "(") {
			end := skipBalancedParens(rest, 0)
			if end < 0 {
				// Unbalanced parens in one annotation must not
				// abort the whole scan: skip this occurrence
				// and keep looking for the next method.
				src = src[idx+len("@SimpleFunction"):]
				continue
			}
			rest = rest[end:]
		}
		// Another annotation may sit between @SimpleFunction
		// and the declaration (@Deprecated, say): skip it so
		// the method is still recognised.
		rest = skipAnnotations(rest)
		rest = skipWhitespaceAndComments(rest)
		if m := xtendMethodRe.FindStringSubmatch(rest); m != nil {
			// Find the '(' that opens the parameter list.
			parenIdx := strings.Index(rest, "(")
			if parenIdx >= 0 {
				params, end := methodParams(rest, parenIdx)
				if end < 0 {
					// Unbalanced parens in this method's
					// parameter list: skip the method, keep
					// scanning the rest.
					src = src[idx+len("@SimpleFunction"):]
					continue
				}
				methods = append(methods, componentMethod{
					name:   m[2],
					params: parseParamList(params, false),
				})
			}
		}
		src = src[idx+len("@SimpleFunction"):]
	}
	return methods
}

// splitTopLevel splits s on sep, but only at nesting depth 0 — a
// separator inside <...>, (...), [...] or a string/char literal never
// splits. That keeps generic types such as Map<String, Integer> (and
// nested ones, Map<String, List<Integer>>) in one piece, where a naive
// strings.Split on "," would lose the "Map<String" half entirely.
func splitTopLevel(s string, sep byte) []string {
	var parts []string
	depth := 0
	inStr, inChar, escaped := false, false, false
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr || inChar {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if inStr && c == '"' {
				inStr = false
			} else if inChar && c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '<', '(', '[':
			depth++
		case '>', ')', ']':
			if depth > 0 {
				depth--
			}
		case sep:
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// cutDefaultValue drops a Kotlin default value ("count: Int = 5"
// -> "count: Int"): everything from the first '=' at nesting
// depth 0 onward. Without it the type came out as "Int = 5",
// which no scaffold literal matches, so the method was skipped.
// '=' inside a string, char literal or nested brackets belongs
// to the default expression, not the separator, and is left
// alone — the cut happens at the first top-level '='.
func cutDefaultValue(s string) string {
	depth := 0
	inStr, inChar, escaped := false, false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr || inChar {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if inStr && c == '"' {
				inStr = false
			} else if inChar && c == '\'' {
				inChar = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '\'':
			inChar = true
		case '<', '(', '[':
			depth++
		case '>', ')', ']':
			if depth > 0 {
				depth--
			}
		case '=':
			if depth == 0 {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return s
}

// stripJavaParamModifiers drops the leading `final` and any
// parameter annotations from one Java parameter declaration, so
// "final String name" and "@Asset String file" both parse to type
// String. Annotations may carry an argument list (with nested
// parens and commas), which is skipped with balanced parens; the
// loop handles either order ("final @Asset String" and
// "@Asset final String").
func stripJavaParamModifiers(part string) string {
	for {
		part = strings.TrimLeft(part, " \t")
		if strings.HasPrefix(part, "final ") || strings.HasPrefix(part, "final\t") {
			part = part[len("final"):]
			continue
		}
		if !strings.HasPrefix(part, "@") {
			return part
		}
		i := 1
		for i < len(part) && (part[i] >= 'a' && part[i] <= 'z' || part[i] >= 'A' && part[i] <= 'Z' || part[i] >= '0' && part[i] <= '9' || part[i] == '_' || part[i] == '.') {
			i++
		}
		part = part[i:]
		part = strings.TrimLeft(part, " \t")
		if strings.HasPrefix(part, "(") {
			end := skipBalancedParens(part, 0)
			if end < 0 {
				// Unbalanced: leave the rest alone rather
				// than eating the type along with it.
				return part
			}
			part = part[end:]
			continue
		}
	}
}

// stripJavaReturnAnnotations removes a run of annotations on
// the return type after `public` (public @Options(X.class)
// String foo(), public @NonNull String foo()): the method regex
// has no `@` in its return-type group, so the annotations must
// go before it sees the declaration. Anything else is left
// alone. Stripping happens here, in the scanner, rather than in
// the regex: the scanner finds the parameter list with the
// first `(` in the declaration, and an annotation's own parens
// would come first.
//
// Modifiers and annotations may come in either order after
// `public` (public static @NonNull String foo(), public
// @NonNull static String foo()): both runs are skipped, the
// modifiers kept, so the method regex still sees the return
// type directly. A declaration with no return-type annotation
// is returned untouched.
func stripJavaReturnAnnotations(rest string) string {
	if !strings.HasPrefix(rest, "public") {
		return rest
	}
	after := rest[len("public"):]
	if after == "" || (after[0] != ' ' && after[0] != '\t') {
		return rest
	}
	kept := "public"
	cur := after
	stripped := false
	for {
		trimmed := strings.TrimLeft(cur, " \t")
		if strings.HasPrefix(trimmed, "@") {
			cur = skipAnnotations(trimmed)
			stripped = true
			continue
		}
		word := leadingJavaWord(trimmed)
		if !isJavaMethodModifier(word) {
			break
		}
		kept += " " + word
		cur = trimmed[len(word):]
	}
	if !stripped {
		return rest
	}
	return kept + " " + strings.TrimLeft(cur, " \t")
}

// leadingJavaWord returns the identifier at the start of s, or
// "" when s starts with anything else.
func leadingJavaWord(s string) string {
	i := 0
	for i < len(s) && (s[i] >= 'a' && s[i] <= 'z' || s[i] >= 'A' && s[i] <= 'Z' || s[i] >= '0' && s[i] <= '9' || s[i] == '_') {
		i++
	}
	return s[:i]
}

// isJavaMethodModifier reports whether word is a modifier that
// may sit between `public` and a return-type annotation on a
// method declaration.
func isJavaMethodModifier(word string) bool {
	switch word {
	case "static", "final", "abstract", "synchronized", "native", "strictfp", "default", "transient", "volatile":
		return true
	}
	return false
}

// skipWhitespaceAndComments advances past whitespace and line /
// block comments at the start of s (D6-L3): a comment between a
// @SimpleFunction annotation and its declaration — a TODO, say
// — used to break the method regex, so the method was silently
// dropped from the scaffold with no warning naming it. It
// returns the rest unchanged when s starts with anything else,
// and "" when a comment runs to end-of-input unterminated.
func skipWhitespaceAndComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "//") {
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = s[i+1:]
				continue
			}
			return ""
		}
		if strings.HasPrefix(s, "/*") {
			if i := strings.Index(s, "*/"); i >= 0 {
				s = s[i+2:]
				continue
			}
			return ""
		}
		return s
	}
}

// skipAnnotations advances past any annotations (each with an
// optional (...) argument list) at the start of rest, so a method
// with another annotation — @Deprecated, say — between
// @SimpleFunction and its declaration is still recognised.
// Comments between annotations are skipped too (D6-L3), so a
// comment there does not stop the scan either.
func skipAnnotations(rest string) string {
	for {
		rest = skipWhitespaceAndComments(rest)
		if !strings.HasPrefix(rest, "@") {
			return rest
		}
		i := 1
		for i < len(rest) && (rest[i] >= 'a' && rest[i] <= 'z' || rest[i] >= 'A' && rest[i] <= 'Z' || rest[i] >= '0' && rest[i] <= '9' || rest[i] == '_' || rest[i] == '.') {
			i++
		}
		rest = rest[i:]
		rest = strings.TrimLeft(rest, " \t")
		if strings.HasPrefix(rest, "(") {
			end := skipBalancedParens(rest, 0)
			if end < 0 {
				return rest
			}
			rest = rest[end:]
		}
	}
}

// skippedScaffoldMethods returns the names of the @SimpleFunction
// methods --init cannot generate a test for: a method is skipped
// whole when any parameter type has no scaffold literal
// (defaultArg). runInit warns with these names.
func skippedScaffoldMethods(comp *componentInfo) []string {
	var skipped []string
	for _, m := range comp.methods {
		skip := false
		for _, p := range m.params {
			if defaultArg(p.typeName, comp.lang == "kotlin") == "" {
				skip = true
				break
			}
		}
		if skip {
			skipped = append(skipped, m.name)
		}
	}
	return skipped
}

// parseParamList splits a "Type name, Type name" list into typed params.
// Unknown/empty entries are dropped by the caller when scaffolding.
func parseParamList(list string, kotlin bool) []componentParam {
	list = strings.TrimSpace(list)
	if list == "" {
		return nil
	}
	var params []componentParam
	for _, part := range splitTopLevel(list, ',') {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		// Kotlin: "name: Type"; Java: "Type name".
		if kotlin {
			// A default value ("count: Int = 5") is not part
			// of the type — strip it first.
			part = cutDefaultValue(part)
			if i := strings.LastIndex(part, ":"); i >= 0 {
				params = append(params, componentParam{
					typeName: strings.TrimSpace(part[i+1:]),
					name:     strings.TrimSpace(part[:i]),
				})
				continue
			}
		}
		// Java: leading `final` and parameter annotations are
		// not part of the type — strip them before the type
		// lookup, or the method is skipped as untestable.
		part = stripJavaParamModifiers(part)
		fields := strings.Fields(part)
		if len(fields) >= 2 {
			typeName := strings.Join(fields[:len(fields)-1], " ")
			// Varargs ("String... args") take a single value
			// in a call, so the "..." is dropped and the
			// base type's literal is used.
			typeName = strings.TrimSuffix(typeName, "...")
			params = append(params, componentParam{
				typeName: typeName,
				name:     fields[len(fields)-1],
			})
		}
	}
	return params
}

// defaultArg returns a literal for a parameter type the scaffold can
// fabricate, and "" when it cannot (the method is then skipped).
func defaultArg(typeName string, kotlin bool) string {
	base := strings.TrimSuffix(strings.TrimSpace(typeName), "?")
	base = strings.TrimPrefix(base, "kotlin.")
	switch base {
	case "YailList", "com.google.appinventor.components.runtime.util.YailList", "java.util.List", "List":
		if kotlin {
			return "YailList.makeList(arrayOf<Any>(1, 2, 3))"
		}
		return "YailList.makeList(new Object[]{1, 2, 3})"
	case "YailDictionary", "com.google.appinventor.components.runtime.util.YailDictionary":
		if kotlin {
			return "YailDictionary()"
		}
		return "new YailDictionary()"
	case "String":
		return `"hello"`
	case "int", "Integer", "Int":
		return "1"
	case "long", "Long":
		return "1L"
	case "double", "Double":
		return "1.0"
	case "float", "Float":
		return "1.0f"
	case "boolean", "Boolean":
		return "true"
	case "short", "Short":
		if kotlin {
			return "1"
		}
		return "(short) 1"
	case "byte", "Byte":
		if kotlin {
			return "1"
		}
		return "(byte) 1"
	case "Object", "Any":
		if kotlin {
			return "1"
		}
		return "new Object()"
	}
	return ""
}

// lowerFirst turns a block name (SumAll) into a test-method name (sumAll).
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// dedupTestName returns base the first time it is seen and
// base2, base3, ... after that (D7-L3): overloaded @SimpleFunction
// methods — or two methods differing only by case, which collide
// once lowerFirst runs — used to emit the same test-method name
// twice, and the generated test did not compile. The used set is
// per scaffold, so the first method keeps the plain name.
func dedupTestName(base string, used map[string]bool) string {
	if !used[base] {
		used[base] = true
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s%d", base, i)
		if !used[cand] {
			used[cand] = true
			return cand
		}
	}
}

const javaStubContainer = `    // The component's constructor needs a ComponentContainer, but the
    // methods under test never touch it — a stub whose $form() returns
    // null is enough. (AndroidNonvisibleComponent's constructor only
    // stores the form; it makes no Android calls.)
    private static ComponentContainer stubContainer() {
        return new ComponentContainer() {
            public android.app.Activity $context() { return null; }
            public com.google.appinventor.components.runtime.Form $form() { return null; }
            public void $add(AndroidViewComponent c) {}
            public void setChildWidth(AndroidViewComponent c, int w) {}
            public void setChildHeight(AndroidViewComponent c, int h) {}
            public void setChildNeedsLayout(AndroidViewComponent c) {}
            public java.util.List<? extends Component> getChildren() { return java.util.Collections.emptyList(); }
            public int Width() { return 0; }
            public int Height() { return 0; }
        };
    }
`

func scaffoldJavaTest(comp *componentInfo) string {
	var b strings.Builder
	// A component with no package line lives in the default package —
	// its test does too ("package ;" would not compile).
	if comp.pkg != "" {
		b.WriteString("package " + comp.pkg + ";\n\n")
	}
	b.WriteString(`import static org.junit.jupiter.api.Assertions.assertDoesNotThrow;
import static org.junit.jupiter.api.Assertions.assertEquals;

import com.google.appinventor.components.runtime.AndroidViewComponent;
import com.google.appinventor.components.runtime.Component;
import com.google.appinventor.components.runtime.ComponentContainer;
import com.google.appinventor.components.runtime.util.YailDictionary;
import com.google.appinventor.components.runtime.util.YailList;
import org.junit.jupiter.api.Test;

`)
	b.WriteString("public class " + comp.class + "Test {\n\n")
	b.WriteString(javaStubContainer)
	b.WriteString("\n")
	wrote := 0
	usedNames := map[string]bool{}
	for _, m := range comp.methods {
		var args []string
		skip := false
		for _, p := range m.params {
			arg := defaultArg(p.typeName, false)
			if arg == "" {
				skip = true
				break
			}
			args = append(args, arg)
		}
		if skip {
			continue
		}
		call := "ext." + m.name + "(" + strings.Join(args, ", ") + ")"
		fmt.Fprintf(&b, "    @Test\n    public void %s() {\n        %s ext = new %s(stubContainer());\n        assertDoesNotThrow(() -> %s);\n        // TODO: check the result, e.g. assertEquals(..., %s);\n    }\n\n",
			dedupTestName(lowerFirst(m.name)+"Runs", usedNames), comp.class, comp.class, call, call)
		wrote++
	}
	if wrote == 0 {
		fmt.Fprintf(&b, "    @Test\n    public void builds() {\n        // No @SimpleFunction with testable parameters found —\n        // add a test for one of %s's methods here.\n        new %s(stubContainer());\n    }\n\n", comp.class, comp.class)
	}
	b.WriteString("}\n")
	return b.String()
}

const kotlinStubContainer = `    // The component's constructor needs a ComponentContainer, but the
    // methods under test never touch it — a stub whose $form() returns
    // null is enough. (AndroidNonvisibleComponent's constructor only
    // stores the form; it makes no Android calls.)
    private fun stubContainer(): ComponentContainer {
        return object : ComponentContainer {
            override fun ` + "`$context`" + `(): android.app.Activity? = null
            override fun ` + "`$form`" + `(): Form? = null
            override fun ` + "`$add`" + `(component: AndroidViewComponent) {}
            override fun setChildWidth(component: AndroidViewComponent, width: Int) {}
            override fun setChildHeight(component: AndroidViewComponent, height: Int) {}
            override fun setChildNeedsLayout(component: AndroidViewComponent) {}
            override fun getChildren(): List<Component> = emptyList()
            override fun Width(): Int = 0
            override fun Height(): Int = 0
        }
    }
`

func scaffoldKotlinTest(comp *componentInfo) string {
	var b strings.Builder
	// A component with no package line lives in the default package —
	// its test does too ("package " on its own would not compile).
	if comp.pkg != "" {
		b.WriteString("package " + comp.pkg + "\n\n")
	}
	b.WriteString(`import com.google.appinventor.components.runtime.AndroidViewComponent
import com.google.appinventor.components.runtime.Component
import com.google.appinventor.components.runtime.ComponentContainer
import com.google.appinventor.components.runtime.Form
import com.google.appinventor.components.runtime.util.YailDictionary
import com.google.appinventor.components.runtime.util.YailList
import org.junit.jupiter.api.Assertions.assertDoesNotThrow
import org.junit.jupiter.api.Assertions.assertEquals
import org.junit.jupiter.api.Test

`)
	b.WriteString("class " + comp.class + "Test {\n\n")
	b.WriteString(kotlinStubContainer)
	b.WriteString("\n")
	wrote := 0
	usedNames := map[string]bool{}
	for _, m := range comp.methods {
		var args []string
		skip := false
		for _, p := range m.params {
			arg := defaultArg(p.typeName, true)
			if arg == "" {
				skip = true
				break
			}
			args = append(args, arg)
		}
		if skip {
			continue
		}
		call := "ext." + m.name + "(" + strings.Join(args, ", ") + ")"
		fmt.Fprintf(&b, "    @Test\n    fun %s() {\n        val ext = %s(stubContainer())\n        assertDoesNotThrow { %s }\n        // TODO: check the result, e.g. assertEquals(..., %s)\n    }\n\n",
			dedupTestName(lowerFirst(m.name)+"Runs", usedNames), comp.class, call, call)
		wrote++
	}
	if wrote == 0 {
		fmt.Fprintf(&b, "    @Test\n    fun builds() {\n        // No @SimpleFunction with testable parameters found —\n        // add a test for one of %s's methods here.\n        %s(stubContainer())\n    }\n\n", comp.class, comp.class)
	}
	b.WriteString("}\n")
	return b.String()
}

// selectConsoleJar picks the junit-platform-console-standalone jar out
// of the resolved tool jars: resolveTool returns the coordinate's
// transitive closure, so [0] is not necessarily the console jar.
func selectConsoleJar(jars []string) string {
	for _, j := range jars {
		if strings.Contains(filepath.Base(j), "junit-platform-console-standalone") {
			return j
		}
	}
	if len(jars) > 0 {
		return jars[0]
	}
	return ""
}

// resolveTool resolves one Maven coordinate (plus its transitive deps)
// and downloads the jars into the local repository cache. Later runs
// are cache hits and work offline.
func (tc *TestCommand) resolveTool(res *resolver.ArtifactResolver, coord string) ([]string, error) {
	resolved, err := res.ResolveArtifact(coord, resolver.ScopeCompile, nil)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, art := range resolved {
		if art.Packaging == "pom" {
			// A pom-packaged root resolves to a marker artifact
			// (see resolveArtifact): it has no jar, only the
			// edge to its real artifacts — its POM is not a
			// classpath entry.
			continue
		}
		p, err := res.DownloadArtifact(art)
		if err != nil {
			return nil, err
		}
		if p != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no artifact downloaded for %s", coord)
	}
	return paths, nil
}

func (tc *TestCommand) hasCompiledClasses() bool {
	found := false
	_ = filepath.WalkDir(tc.fs.BuildClassesDir(), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".class") {
			found = true
		}
		return nil
	})
	return found
}

// discoverTests walks test/ for *Test.java / *Test.kt files.
func (tc *TestCommand) discoverTests() ([]testFile, error) {
	var tests []testFile
	pkgRe := regexp.MustCompile(`(?m)^\s*package\s+([A-Za-z0-9_.]+)`)
	err := filepath.WalkDir(tc.fs.TestDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // missing test/ dir: no tests, not an error
		}
		if d.IsDir() {
			return nil
		}
		base := filepath.Base(path)
		class := strings.TrimSuffix(base, filepath.Ext(base))
		// The class name itself must end in "Test": a suffix match
		// on the file name treats Latest.java / Contest.java as
		// tests ("...test.java" ends in "Test.java" case-insensitively).
		if !strings.HasSuffix(class, "Test") {
			return nil
		}
		if !services.HasExtFold(base, ".java") && !services.HasExtFold(base, ".kt") {
			return nil
		}
		lang := "java"
		if services.HasExtFold(base, ".kt") {
			lang = "kotlin"
		}
		tf := testFile{path: path, lang: lang, class: class}
		if data, err := os.ReadFile(path); err == nil {
			if m := pkgRe.FindSubmatch(data); m != nil {
				tf.pkg = string(m[1])
			}
			// The file must actually declare a class of that name
			// (a stray *Test file with no Test class is not a test).
			classRe := regexp.MustCompile(`(?m)(?:class|object)\s+` + regexp.QuoteMeta(class) + `\b`)
			if !classRe.Match(data) {
				return nil
			}
		}
		tests = append(tests, tf)
		return nil
	})
	return tests, err
}

// compileJavaTests compiles Java test sources with javac, no annotation
// processing (test sources are never components). The language level
// follows the configured java_version (via javaLangArgs): the old
// hardcoded -source/-target 1.8 rejected text blocks and other modern
// features in tests whenever the project built at a newer java_version.
func (tc *TestCommand) compileJavaTests(bc *BuildCommand, cfg *config.Config, testCp []string, tests []testFile, outDir string) error {
	var files []string
	for _, t := range tests {
		files = append(files, t.path)
	}
	argsList := bc.javaLangArgs(cfg)
	argsList = append(argsList,
		"-encoding", "UTF8",
		"-proc:none",
		"-nowarn",
		"-d", getShortPath(outDir),
		"-cp", strings.Join(shortPaths(testCp), getCpSeparator()),
	)
	argsList = append(argsList, shortPaths(files)...)
	argsFile := filepath.Join(tc.fs.BuildFilesDir(), "javac_test.args")
	if err := writeArgsFile(argsFile, argsList); err != nil {
		return err
	}
	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	return pr.RunExecutable(bc.javacExe(), append(fastJavacArgs(), "@"+getShortPath(argsFile)), nil)
}

// compileKotlinTests compiles Kotlin test sources with AixfyC — the same
// compiler driver the build uses — pointed at the test-classes dir. It
// falls back to plain kotlinc when AixfyC is unavailable. The JVM target
// follows the configured java_version (the old hardcoded 1.8 failed
// test sources that use newer Kotlin features whenever the project
// built at a newer java_version).
func (tc *TestCommand) compileKotlinTests(bc *BuildCommand, cfg *config.Config, testCp []string, tests []testFile, outDir string, ktVer string) error {
	var files []string
	for _, t := range tests {
		files = append(files, t.path)
	}
	if aixfycCp, err := tc.lib.AixfycClasspath(); err == nil && len(aixfycCp) > 0 {
		procClasspath, err := tc.lib.ProcessorJar()
		if err == nil {
			return tc.compileKotlinTestsWithAixfyC(bc, cfg, aixfycCp, procClasspath, testCp, files, outDir, ktVer)
		}
	} else if err != nil && !errors.Is(err, services.ErrAixfycAbsent) {
		// Driver present, engine missing/tampered: fail loudly,
		// never silently fall back to stock kotlinc.
		return err
	}
	return tc.compileKotlinTestsWithKotlinc(bc, cfg, testCp, files, outDir, ktVer)
}

func (tc *TestCommand) compileKotlinTestsWithAixfyC(bc *BuildCommand, cfg *config.Config, aixfycCp []string, procClasspath string, testCp, files []string, outDir, ktVer string) error {
	aixfycArgs := []string{
		"--out", getShortPath(outDir),
		"--cp", strings.Join(shortPaths(testCp), getCpSeparator()),
		"--kapt-cp", getShortPath(procClasspath),
		"--kapt-out", getShortPath(tc.fs.BuildKaptDir()),
		"--jvm-target", cfg.JvmTarget(),
		"--kotlin-ver", ktVer,
		"--src",
	}
	aixfycArgs = append(aixfycArgs, shortPaths(files)...)
	argsFile := tc.fs.KotlincArgsFile()
	if err := writeArgsFile(argsFile, aixfycArgs); err != nil {
		return err
	}
	// Warm daemon first, same as the build's Kotlin compile
	// (see tryKotlinDaemonCompile): a served compile returns
	// here, an unavailable daemon falls through to the cold
	// spawn below.
	if served, err := bc.tryKotlinDaemonCompile(aixfycCp, bc.getJavaMajorVersion(), argsFile); served {
		return err
	}
	javaArgs := tc.addOpensArgs(bc)
	// Same pinned temp dir as the build's Kotlin JVMs (see
	// kotlinTempDir): `aixfy test` spawns the same compiler JVM
	// on the same phone, so it takes the same pin.
	tmpDir, err := kotlinTempDir(tc.fs)
	if err != nil {
		return err
	}
	javaArgs = append([]string{"-Djava.io.tmpdir=" + getShortPath(tmpDir)}, javaArgs...)
	javaArgs = append(javaArgs,
		"-cp", strings.Join(shortPaths(aixfycCp), getCpSeparator()),
		"com.riaddeveloper.aixfy.kotlincompiler.AixfyCompilerKt",
		"@"+getShortPath(argsFile),
	)
	pr := &utils.ProcessRunner{LogCallback: bc.logLine, Timeout: kotlinColdCompileTimeout}
	// Token "kotlin-driver": AixfyC validates it on startup (same
	// dual-jar note as the build's compileKtFilesWithAixfyC — the
	// processor also runs inside this JVM via kapt).
	return pr.RunExecutableWithToken(bc.javaExe(), javaArgs, services.AppendAnnotationsJarEnv([]string{
		"AIXFY_PROJECT_ROOT=" + tc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + tc.fs.AIXFYHomeDir,
		"AIXFY_BUILD_RAW_DIR=" + tc.fs.BuildRawDir(),
		"AIXFY_BUILD_CLASSES_DIR=" + tc.fs.BuildClassesDir(),
	}, tc.fs), jarsecurity.JarIDKotlinDriver)
}

func (tc *TestCommand) compileKotlinTestsWithKotlinc(bc *BuildCommand, cfg *config.Config, testCp, files []string, outDir, ktVer string) error {
	kotlincJars, err := tc.lib.KotlincJars(ktVer)
	if err != nil || len(kotlincJars) == 0 {
		return fmt.Errorf("kotlin compiler jars not found: %v", err)
	}
	args := []string{
		"-cp", strings.Join(shortPaths(kotlincJars), getCpSeparator()),
		"org.jetbrains.kotlin.cli.jvm.K2JVMCompiler",
		"-cp", strings.Join(shortPaths(testCp), getCpSeparator()),
		"-d", getShortPath(outDir),
		"-jvm-target", cfg.JvmTarget(),
		"-no-stdlib",
	}
	args = append(args, shortPaths(files)...)
	// Same pinned temp dir as the build's Kotlin JVMs (see
	// kotlinTempDir): the fallback kotlinc JVM is a compiler JVM
	// like any other.
	tmpDir, err := kotlinTempDir(tc.fs)
	if err != nil {
		return err
	}
	args = append([]string{"-Djava.io.tmpdir=" + getShortPath(tmpDir)}, args...)
	pr := &utils.ProcessRunner{LogCallback: bc.logLine, Timeout: kotlinColdCompileTimeout}
	return pr.RunExecutable(bc.javaExe(), args, nil)
}

// addOpensArgs mirrors the build's --add-opens flags for the Kotlin
// compiler on JDK 9+ (one copy in kotlinCompilerAddOpensArgs now).
func (tc *TestCommand) addOpensArgs(bc *BuildCommand) []string {
	return kotlinCompilerAddOpensArgs(bc.getJavaMajorVersion())
}

// cleanTestReportsDir removes the runner's own test-reports dir and
// recreates it empty (B-IMP-3): runTests used to leave the previous
// run's reports in place, so a deleted/renamed test's stale XML
// stayed next to the new run's reports and looked like a current
// result. The dir lives under .AIXFY/build and is written only by
// this runner, so removing it wholesale touches nothing the user
// owns. A cleanup failure warns loudly and the run continues —
// stale reports are confusing, but not worth failing the run over.
func (tc *TestCommand) cleanTestReportsDir() string {
	reportsDir := filepath.Join(tc.fs.BuildDir(), "test-reports")
	if err := os.RemoveAll(reportsDir); err != nil {
		tc.lgr.Warn(fmt.Sprintf("Could not clean stale test reports in %s: %v — old reports may remain alongside this run's.", reportsDir, err))
		return reportsDir
	}
	if err := os.MkdirAll(reportsDir, 0755); err != nil {
		tc.lgr.Warn(fmt.Sprintf("Could not recreate test reports dir %s: %v — the runner will create it when it writes reports.", reportsDir, err))
	}
	return reportsDir
}

// jvmLaunchFailureMarkers are JVM-level errors that prove the
// test runner never ran: java itself started but could not launch
// the console jar. A test failure never prints these, so they tell
// a broken runner apart from failing tests (B-IMP-5).
var jvmLaunchFailureMarkers = []string{
	"Unable to access jarfile",
	"Could not find or load main class",
	"Could not create the Java Virtual Machine",
	"Unrecognized option",
}

// testRunExitCode classifies a runTests failure (B-IMP-5): 2 when
// the runner never really ran — it failed to spawn, timed out, or
// the JVM could not launch it — and 1 when the runner ran and the
// tests failed. The two used to share exit code 1 and the same
// message, so a broken runner looked exactly like failing tests.
func testRunExitCode(err error, output string) int {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		// No ExitError: the process never ran to completion
		// (spawn error, timeout, pipe error).
		return 2
	}
	for _, marker := range jvmLaunchFailureMarkers {
		if strings.Contains(output, marker) {
			return 2
		}
	}
	return 1
}

// runTests invokes the JUnit Platform Console Standalone runner and
// streams its output. Exit code 0: tests passed. Exit code 1: the
// runner ran and tests failed. Exit code 2: the runner itself
// could not start (missing console jar, java not found, JVM launch
// failure, timeout) — see testRunExitCode.
func (tc *TestCommand) runTests(bc *BuildCommand, consoleJar string, testCp []string, selected []testFile, testClassesDir string, filtered bool) int {
	reportsDir := tc.cleanTestReportsDir()
	if consoleJar == "" {
		tc.lgr.Err("Test runner failed to start: no console-standalone jar resolved — run `aixfy sync` and try again.")
		return 2
	}
	if _, err := os.Stat(consoleJar); err != nil {
		tc.lgr.Err(fmt.Sprintf("Test runner failed to start: console jar not found: %s (%v)", consoleJar, err))
		return 2
	}
	// The test-classes dir itself must be on the classpath, or the
	// --scan-classpath root is silently ignored and no tests are found.
	runtimeCp := append([]string{}, testCp...)
	runtimeCp = append(runtimeCp, testClassesDir)
	var args []string
	if tc.coverage && tc.jacocoAgent != "" {
		execFile := filepath.Join(tc.fs.DotAIXFYDir(), "jacoco.exec")
		args = append(args, "-javaagent:"+tc.jacocoAgent+"=destfile="+execFile)
		defer tc.lgr.Log("Coverage data: " + execFile + " (open with JaCoCo report tools)")
	}
	args = append(args,
		"-jar", consoleJar,
		"execute",
		"--classpath", strings.Join(runtimeCp, getCpSeparator()),
		"--reports-dir", reportsDir,
		"--details", "summary",
	)
	// --scan-classpath and --select-class cannot be combined: with a
	// filter, select the chosen classes explicitly; otherwise scan the
	// whole test-classes dir.
	if filtered {
		for _, t := range selected {
			args = append(args, "--select-class", t.fqcn())
		}
	} else {
		args = append(args, "--scan-classpath", testClassesDir)
	}

	var out strings.Builder
	pr := &utils.ProcessRunner{LogCallback: func(line string) {
		out.WriteString(line + "\n")
		tc.lgr.Log(line)
	}}
	tc.lgr.Log(color.New(color.FgCyan, color.Bold).Sprint("Running tests…"))
	err := pr.RunExecutable(bc.javaExe(), args, nil)
	if err != nil {
		// A test that touches android.* dies with RuntimeException("Stub!")
		// from the stub android.jar — say so plainly instead of leaving
		// the user with a bare stack trace.
		if strings.Contains(out.String(), "Stub!") {
			tc.lgr.Log("")
			tc.lgr.Log(color.YellowString("⚠ Some test touched android.* — android.jar is a stub here, so those calls always fail."))
			tc.lgr.Log("  Keep the logic in pure-Java helpers to test it, or wait for Robolectric support in a later version.")
		}
		// B-IMP-5: a runner that never started and tests that
		// failed are different problems — say which one it was.
		if code := testRunExitCode(err, out.String()); code == 2 {
			if strings.Contains(err.Error(), "timed out") {
				tc.lgr.Err(fmt.Sprintf("Test runner timed out: %v", err))
			} else {
				tc.lgr.Err(fmt.Sprintf("Test runner failed to start: %v", err))
			}
			return 2
		}
		var exitErr *exec.ExitError
		errors.As(err, &exitErr)
		tc.lgr.Err(fmt.Sprintf("Tests failed (JUnit exit code %d).", exitErr.ExitCode()))
		return 1
	}
	return 0
}
