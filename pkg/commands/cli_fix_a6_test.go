package commands

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Batch A6 (audit-2026-11-22-cli): P1-01/P2-01 single-dash flag
// misparses, P2-03 sync-build sync flags, P2-05 migrate help,
// P2-06 ide --ide, P2-14 --yml on ci/deps-outdated, P2-10 doctor
// probes.

// TestKnownLongFlagsCoversEveryDefinedFlag is the backstop for
// P1-01/P2-01: `create -case-sensitive` silently mis-parsed because
// normalizeArgs only rewrites a single-dash arg when it names a flag
// in knownLongFlags, and `case-sensitive` (plus 7 others) was missing
// — so pflag read `-c` (color) + `-a` (author="se-sensitive") and
// exited 0 with the wrong author. Every long flag any command
// defines must be in the map, or the next new flag repeats this.
func TestKnownLongFlagsCoversEveryDefinedFlag(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	seen := map[string]bool{}
	var missing []string
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, fs := range []*pflag.FlagSet{cmd.Flags(), cmd.PersistentFlags(), cmd.InheritedFlags()} {
			fs.VisitAll(func(f *pflag.Flag) {
				if seen[f.Name] {
					return
				}
				seen[f.Name] = true
				if !knownLongFlags[f.Name] {
					missing = append(missing, cmd.CommandPath()+" --"+f.Name)
				}
			})
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
	if len(missing) > 0 {
		t.Fatalf("long flags missing from knownLongFlags (single-dash forms of these will mis-parse):\n%s", strings.Join(missing, "\n"))
	}

	// Cobra registers --help lazily, so the walk above never sees
	// it — assert it directly (B8R13-02): -help must rewrite to
	// --help, not mis-parse as the short cluster h-e-l-p.
	if !knownLongFlags["help"] {
		t.Fatal(`knownLongFlags is missing "help" (Cobra's lazily-registered flag): -help will mis-parse as the short cluster h-e-l-p`)
	}
}

// TestNormalizeArgsSingleDashNewFlags pins the eight flags P2-01
// found missing: each single-dash form must rewrite to its -- form,
// including the =value form.
func TestNormalizeArgsSingleDashNewFlags(t *testing.T) {
	cases := []struct{ in, want []string }{
		{[]string{"aixfy", "create", "X", "-case-sensitive"}, []string{"aixfy", "create", "X", "--case-sensitive"}},
		{[]string{"aixfy", "create", "X", "-case-sensitive=false"}, []string{"aixfy", "create", "X", "--case-sensitive=false"}},
		{[]string{"aixfy", "sync", "-self"}, []string{"aixfy", "sync", "--self"}},
		{[]string{"aixfy", "sync", "-manifest"}, []string{"aixfy", "sync", "--manifest"}},
		{[]string{"aixfy", "sync", "-del-remote"}, []string{"aixfy", "sync", "--del-remote"}},
		{[]string{"aixfy", "sync", "-del-local"}, []string{"aixfy", "sync", "--del-local"}},
		{[]string{"aixfy", "sync", "-no-sources"}, []string{"aixfy", "sync", "--no-sources"}},
		{[]string{"aixfy", "ci", "-dry-run"}, []string{"aixfy", "ci", "--dry-run"}},
		{[]string{"aixfy", "build", "-format", "json"}, []string{"aixfy", "build", "--format", "json"}},
		{[]string{"aixfy", "deps", "outdated", "-update"}, []string{"aixfy", "deps", "outdated", "--update"}},
		{[]string{"aixfy", "build", "-no-daemon"}, []string{"aixfy", "build", "--no-daemon"}},
		// A combined short-flag cluster is not a long flag and must
		// be left alone for pflag.
		{[]string{"aixfy", "build", "-vd"}, []string{"aixfy", "build", "-vd"}},
	}
	for _, tc := range cases {
		got := normalizeArgs(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("normalizeArgs(%v) = %v, want %v", tc.in, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("normalizeArgs(%v) = %v, want %v", tc.in, got, tc.want)
			}
		}
	}
}

// TestCreateSingleDashCaseSensitiveParses is the P1-01 regression:
// `create myExt -a Me -case-sensitive -p com.example -l java` used
// to exit 0 with author "se-sensitive" and the flag unset. Through
// normalizeArgs + the real create command's flag parsing, the
// single-dash form must set --case-sensitive and leave --author
// alone. The first half pins why normalizeArgs exists at all: fed
// to pflag un-normalized, the same args mis-parse exactly the way
// the audit reproduced. (Flag values are read off the command's
// FlagSet: the create flag variables live inside
// registerSubcommands, not at package scope.)
func TestCreateSingleDashCaseSensitiveParses(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	createCmd, _, err := root.Find([]string{"create"})
	if err != nil {
		t.Fatalf("Find(create): %v", err)
	}
	flagVal := func(name string) string {
		f := createCmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("create has no --%s flag", name)
		}
		return f.Value.String()
	}
	args := []string{"myExt", "-a", "Me", "-case-sensitive", "-p", "com.example", "-l", "java"}

	// Without normalizeArgs: the P1-01 mis-parse, pinned so a
	// future change cannot silently reintroduce it unnoticed.
	if err := createCmd.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags (raw): %v", err)
	}
	if got := flagVal("author"); got != "se-sensitive" {
		t.Fatalf("raw ParseFlags: author=%q, want the known mis-parse %q — if this changed, pflag's shorthand handling changed, re-check the test", got, "se-sensitive")
	}
	if got := flagVal("case-sensitive"); got != "false" {
		t.Fatalf("raw ParseFlags: case-sensitive=%q, want %q (the flag never set)", got, "false")
	}

	// With normalizeArgs: the flag sets, the author stays "Me".
	// (A fresh command tree, so the raw parse above cannot leak
	// values into this one.)
	root2 := newRootCmd()
	root2.SetOut(io.Discard)
	root2.SetErr(io.Discard)
	root2.SilenceErrors = true
	root2.SilenceUsage = true
	createCmd2, _, err := root2.Find([]string{"create"})
	if err != nil {
		t.Fatalf("Find(create): %v", err)
	}
	flagVal2 := func(name string) string {
		f := createCmd2.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("create has no --%s flag", name)
		}
		return f.Value.String()
	}
	normalized := normalizeArgs(append([]string{"aixfy", "create"}, args...))
	if err := createCmd2.ParseFlags(normalized[2:]); err != nil {
		t.Fatalf("ParseFlags (normalized): %v", err)
	}
	if got := flagVal2("case-sensitive"); got != "true" {
		t.Fatalf("normalized ParseFlags: case-sensitive=%q, want %q", got, "true")
	}
	if got := flagVal2("author"); got != "Me" {
		t.Fatalf("normalized ParseFlags: author=%q, want %q", got, "Me")
	}
	if got := flagVal2("package"); got != "com.example" {
		t.Fatalf("normalized ParseFlags: package=%q, want %q", got, "com.example")
	}
	if got := flagVal2("language"); got != "java" {
		t.Fatalf("normalized ParseFlags: language=%q, want %q", got, "java")
	}
}

// TestSyncBuildAcceptsSyncStepFlags (P2-03): `aixfy sync build` must
// carry the same five sync-step flags as `aixfy sync`.
func TestSyncBuildAcceptsSyncStepFlags(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	cmd, _, err := root.Find([]string{"sync", "build"})
	if err != nil {
		t.Fatalf("Find(sync build): %v", err)
	}
	for _, name := range []string{"self", "manifest", "del-remote", "del-local", "no-sources"} {
		f := cmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("aixfy sync build has no --%s flag", name)
		}
		if f.Value.Type() != "bool" {
			t.Fatalf("aixfy sync build --%s is %q, want a bool flag", name, f.Value.Type())
		}
	}
	root.SetArgs([]string{"sync", "build", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aixfy sync build --help: %v", err)
	}
}

// TestYmlFlagExistsOnCiAndDepsOutdated (P2-14): `aixfy ci` and
// `aixfy deps outdated` must accept --yml like build/sync do.
func TestYmlFlagExistsOnCiAndDepsOutdated(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	for _, path := range [][]string{{"ci"}, {"deps", "outdated"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		f := cmd.Flags().Lookup("yml")
		if f == nil {
			t.Fatalf("aixfy %v has no --yml flag", path)
		}
		if f.Shorthand != "" {
			t.Fatalf("aixfy %v --yml has shorthand %q, want none", path, f.Shorthand)
		}
		if f.Value.Type() != "string" {
			t.Fatalf("aixfy %v --yml is %q, want a string flag", path, f.Value.Type())
		}
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("aixfy %v --help: %v", path, err)
		}
	}
}

// TestIdeAcceptsIdeFlag (P2-06): `aixfy ide` must take --ide like
// `create` does, and reject anything else.
func TestIdeAcceptsIdeFlag(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	cmd, _, err := root.Find([]string{"ide"})
	if err != nil {
		t.Fatalf("Find(ide): %v", err)
	}
	f := cmd.Flags().Lookup("ide")
	if f == nil {
		t.Fatalf("aixfy ide has no --ide flag")
	}
	if f.Value.Type() != "string" {
		t.Fatalf("aixfy ide --ide is %q, want a string flag", f.Value.Type())
	}
	if f.DefValue != "all" {
		t.Fatalf("aixfy ide --ide default is %q, want %q", f.DefValue, "all")
	}

	cases := map[string]int{
		"all": 4, "intellij": 0, "eclipse": 1, "vscode": 3,
		"IntelliJ": 0, "VSCode": 3,
	}
	for in, want := range cases {
		got, err := parseIdeEditor(in)
		if err != nil {
			t.Fatalf("parseIdeEditor(%q) = error %v, want %d", in, err, want)
		}
		if got != want {
			t.Fatalf("parseIdeEditor(%q) = %d, want %d", in, got, want)
		}
	}
	for _, bad := range []string{"", "idea", "all3", "eclipse,vscode"} {
		if _, err := parseIdeEditor(bad); err == nil {
			t.Fatalf("parseIdeEditor(%q) = nil, want an error", bad)
		}
	}
}

// TestMigrateInPlaceHelpNamesDefault (P2-05): --in-place defaults to
// true, so the help must say so (and how to get out-of-place).
// P2-10 (audit 2026-11-23 CLI) changed where the default is
// stated: the usage string used to embed "(default true; …)"
// and cobra appended its own "(default true)", showing it
// twice. The usage string now carries only the out-of-place
// hint; cobra renders the default once in the help output
// (pinned by TestMigrateInPlaceHelpShowsDefaultOnce).
func TestMigrateInPlaceHelpNamesDefault(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"migrate"})
	if err != nil {
		t.Fatalf("Find(migrate): %v", err)
	}
	f := cmd.PersistentFlags().Lookup("in-place")
	if f == nil {
		t.Fatalf("aixfy migrate has no --in-place flag")
	}
	if f.DefValue != "true" {
		t.Fatalf("aixfy migrate --in-place default is %q, want %q (the default must not change)", f.DefValue, "true")
	}
	if !strings.Contains(f.Usage, "--in-place=false") {
		t.Fatalf("aixfy migrate --in-place help %q does not say how to turn it off", f.Usage)
	}
	if strings.Contains(f.Usage, "default true") {
		t.Fatalf("aixfy migrate --in-place help %q states the default itself — cobra appends it, so it would show twice", f.Usage)
	}
}

// TestDoctorKotlinJdkBelow17Fails (P2-10): a Kotlin project on JDK
// 11–16 fails the JDK check (the Kotlin daemon needs 17+); a
// Java-only project on the same JDK only warns. A fake javac stands
// in for a real JDK 11 / 17 — doctor only runs `javac -version`.
func TestDoctorKotlinJdkBelow17Fails(t *testing.T) {
	writeFakeJavac := func(dir, version string) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac " + version})
		// checkJava also runs the `java` next to javac (same JDK)
		// and requires its version to match javac's, so the fake
		// answers with the same version.
		writeFakeExe(t, binDir, "java", fakeExeBehavior{Stderr: `openjdk version "` + version + `"`})
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("JAVA_HOME", "")
	}

	base := t.TempDir()
	writeFakeJavac(base, "11.0.2")

	// Kotlin project on JDK 11: fail.
	kotlinDir := filepath.Join(base, "kotlin-proj")
	if err := os.MkdirAll(kotlinDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kotlinDir, "aixfy.yml"), []byte("version: '1.0'\nkotlin: true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check := testDoctorCommand(t, kotlinDir).checkJava()
	if check.status != "fail" {
		t.Fatalf("Kotlin project on JDK 11: checkJava = %q (%s), want fail", check.status, check.detail)
	}
	if !strings.Contains(check.detail, "Kotlin") {
		t.Fatalf("Kotlin project on JDK 11: detail %q does not name Kotlin", check.detail)
	}

	// Java-only project on the same JDK: warn, not fail.
	javaDir := filepath.Join(base, "java-proj")
	if err := os.MkdirAll(javaDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(javaDir, "aixfy.yml"), []byte("version: '1.0'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check = testDoctorCommand(t, javaDir).checkJava()
	if check.status != "warn" {
		t.Fatalf("Java-only project on JDK 11: checkJava = %q (%s), want warn", check.status, check.detail)
	}
	if !strings.Contains(check.detail, "Java-only") {
		t.Fatalf("Java-only project on JDK 11: detail %q does not say 11–16 is Java-only", check.detail)
	}

	// Kotlin project on JDK 17: ok.
	writeFakeJavac(base, "17.0.9")
	check = testDoctorCommand(t, kotlinDir).checkJava()
	if check.status != "ok" {
		t.Fatalf("Kotlin project on JDK 17: checkJava = %q (%s), want ok", check.status, check.detail)
	}
}

// TestDoctorToolJarVersions (P2-10): the R8 version probe reports the
// real bundled R8, and the desugar libs jar + config are present in
// this checkout. Skips with no JDK (the probe runs R8 --version).
func TestDoctorToolJarVersions(t *testing.T) {
	_ = testJavaExe(t) // skips when no java is available
	dir := t.TempDir()
	// Reuse the real-repo lib fixture (ide_test precedent): the
	// bundled jars resolve from the <project>/ tool dirs.
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	d := NewDoctorCommand(fs, services.NewLogger(), lib)

	if c := d.checkR8Version(); c == nil {
		t.Fatal("checkR8Version = nil, want a check for the bundled d8.jar")
	} else if c.status != "ok" {
		t.Fatalf("checkR8Version = %q (%s), want ok", c.status, c.detail)
	} else if !strings.HasPrefix(c.detail, "R8 ") {
		t.Fatalf("checkR8Version detail %q does not start with \"R8 \"", c.detail)
	}

	desugar := d.checkDesugarLibs()
	if len(desugar) != 2 {
		t.Fatalf("checkDesugarLibs returned %d checks, want 2 (jar + config)", len(desugar))
	}
	for _, c := range desugar {
		if c.status != "ok" {
			t.Fatalf("checkDesugarLibs %q = %q (%s), want ok", c.name, c.status, c.detail)
		}
	}
}

// TestDoctorXtendCompilerCheckScoped (P2-10): the Xtend compiler
// check only runs for `xtend: true` projects — any other project
// gets no check at all (the compiler jars arrive with `aixfy sync`,
// so a project that never uses Xtend must not fail for lacking
// them). The xtend:true outcome itself is cache-dependent (it passes
// when a previous sync resolved the compiler), so this test only
// pins that a check is produced and named.
func TestDoctorXtendCompilerCheckScoped(t *testing.T) {
	dir := t.TempDir()
	// Hermetic: NewFileService falls back to ambient AIXFY_HOME when
	// the fixture dir holds no tool tree, so a set AIXFY_HOME would
	// make this fixture resolve the REAL bundled driver jar and the
	// check would be named "Xtend compiler" instead of the
	// fallback "Xtend compiler jars" this test pins.
	t.Setenv("AIXFY_HOME", dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	d := NewDoctorCommand(fs, services.NewLogger(), lib)

	if c := d.checkXtendCompiler(); c != nil {
		t.Fatalf("checkXtendCompiler outside a project = %+v, want nil", c)
	}

	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: '1.0'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if c := d.checkXtendCompiler(); c != nil {
		t.Fatalf("checkXtendCompiler for a non-Xtend project = %+v, want nil", c)
	}

	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: '1.0'\nxtend: true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	c := d.checkXtendCompiler()
	if c == nil {
		t.Fatal("checkXtendCompiler for an xtend:true project = nil, want a check")
	}
	if c.name != "Xtend compiler jars" {
		t.Fatalf("checkXtendCompiler name = %q, want %q", c.name, "Xtend compiler jars")
	}
	if c.status != "ok" && c.status != "fail" {
		t.Fatalf("checkXtendCompiler status = %q, want ok or fail", c.status)
	}
}
