package commands

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// P2 T1 1d: a command error must be printed exactly once. Cobra
// already prints "Error: ..." (plus usage, where it applies) to
// stderr; Execute() used to fmt.Println(err) as well, so every
// error showed twice — once on stderr, once bare on stdout.
func TestRootCommandErrorPrintedOnce(t *testing.T) {
	cases := []struct {
		args   []string
		needle string
	}{
		{[]string{"frobnicate"}, `unknown command "frobnicate" for "aixfy"`},
		{[]string{"build", "--nope"}, "unknown flag: --nope"},
		{[]string{"build", "stray-arg"}, "unexpected argument"},
	}
	for _, c := range cases {
		root := newRootCmd()
		var outBuf, errBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)
		root.SetArgs(c.args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", c.args, code)
		}
		combined := outBuf.String() + errBuf.String()
		if n := strings.Count(combined, c.needle); n != 1 {
			t.Errorf("aixfy %v: error %q printed %d times, want exactly once:\n%s", c.args, c.needle, n, combined)
		}
	}
}

// C-R10 (review 2026-11-30): --version/-V is root-only. It used to
// be persistent (P2-14), so `aixfy build -V` printed the version
// and exited 0 without building — a one-letter typo for -v
// (verbose) silently turned any subcommand into a successful
// no-op. Now the flag exists only on the root command (bare
// `aixfy --version` / `-V`, answered by the root Run, and `aixfy
// version`); a subcommand given --version fails loudly with
// "unknown flag" instead of doing nothing.
func TestVersionFlagIsRootOnly(t *testing.T) {
	root := newRootCmd()
	if f := root.Flags().Lookup("version"); f == nil {
		t.Fatalf("aixfy has no --version flag on the root command")
	}
	for _, path := range [][]string{{"build"}, {"sync"}, {"sync", "build"}, {"version"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		// Flags() alone does not merge a parent's persistent flags;
		// InheritedFlags() does — that is what parsing sees. A
		// root-local flag must not show up on any subcommand.
		if f := cmd.InheritedFlags().Lookup("version"); f != nil {
			t.Fatalf("aixfy %v still inherits --version (it must be root-only)", path)
		}
	}

	// `build --version` must fail loudly instead of printing the
	// version and skipping the build. Parsing fails before Run, so
	// no os.Exit is involved.
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	root.SetArgs([]string{"build", "--version"})
	if err := root.Execute(); err == nil {
		t.Fatalf("aixfy build --version succeeded, want an unknown-flag error")
	} else if !strings.Contains(err.Error(), "unknown flag") {
		t.Fatalf("aixfy build --version: error %q, want an unknown-flag error", err)
	}
}

// (b) `aixfy help bogus` used to print "Unknown help topic" and
// exit 0. It now exits 1; known topics and bare `help` still work.
func TestHelpBogusTopicExitsOne(t *testing.T) {
	root := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"help", "bogus"})
	if code := runRootCmd(root); code != 1 {
		t.Fatalf("aixfy help bogus: exit code %d, want 1", code)
	}
	if combined := outBuf.String() + errBuf.String(); !strings.Contains(combined, "unknown help topic") {
		t.Fatalf("aixfy help bogus: output does not name the unknown topic:\n%s", combined)
	}

	for _, args := range [][]string{{"help"}, {"help", "build"}, {"help", "sync", "build"}} {
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 0 {
			t.Fatalf("aixfy %v: exit code %d, want 0", args, code)
		}
	}
}

// Final verification 2026-12-05: an empty-string topic at the
// root ("help \"\"") used to suggest `aixfy help aixfy` — a
// command that itself fails with "unknown help topic \"aixfy\"".
// The root has no parent to point at, so it suggests the command
// list like every other root-level unknown topic. A bogus
// subtopic under a real parent still points at that parent.
func TestHelpEmptyTopicSuggestsCommandList(t *testing.T) {
	root := newRootCmd()
	var outBuf, errBuf bytes.Buffer
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"help", ""})
	if code := runRootCmd(root); code != 1 {
		t.Fatalf("aixfy help \"\": exit code %d, want 1", code)
	}
	combined := outBuf.String() + errBuf.String()
	if !strings.Contains(combined, `unknown help topic ""`) {
		t.Fatalf("aixfy help \"\": output does not name the empty topic:\n%s", combined)
	}
	if !strings.Contains(combined, "run `aixfy help` for the command list") {
		t.Fatalf("aixfy help \"\": output does not suggest the command list:\n%s", combined)
	}
	if strings.Contains(combined, "aixfy help aixfy") {
		t.Fatalf("aixfy help \"\": output suggests the self-failing `aixfy help aixfy`:\n%s", combined)
	}

	root = newRootCmd()
	outBuf.Reset()
	errBuf.Reset()
	root.SetOut(&outBuf)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"help", "deps", ""})
	if code := runRootCmd(root); code != 1 {
		t.Fatalf("aixfy help deps \"\": exit code %d, want 1", code)
	}
	if combined := outBuf.String() + errBuf.String(); !strings.Contains(combined, "run `aixfy help deps` for its subcommands") {
		t.Fatalf("aixfy help deps \"\": output does not suggest `aixfy help deps`:\n%s", combined)
	}
}

// B8R10-02 (review cycle 8 round 10): a bogus subtopic after a
// valid parent ("help deps bogus", "help deps tre" for "tree")
// used to print the parent's help and exit 0 — Cobra's Find
// returns the deepest matched command plus the leftover args
// without error. It now exits 1, naming the unknown subtopic
// and pointing at the parent's help. Valid paths still exit 0.
func TestHelpBogusSubtopicExitsOne(t *testing.T) {
	for _, args := range [][]string{
		{"help", "deps", "bogus"},
		{"help", "build", "bogus"},
		{"help", "sync", "build", "bogus"},
		{"help", "deps", "tre"},
	} {
		root := newRootCmd()
		var outBuf, errBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", args, code)
		}
		combined := outBuf.String() + errBuf.String()
		if !strings.Contains(combined, "unknown help topic") {
			t.Fatalf("aixfy %v: output does not name the unknown topic:\n%s", args, combined)
		}
		parent := strings.Join(args[1:len(args)-1], " ")
		if !strings.Contains(combined, "aixfy help "+parent) {
			t.Fatalf("aixfy %v: output does not suggest `aixfy help %s`:\n%s", args, parent, combined)
		}
	}

	for _, args := range [][]string{
		{"help"},
		{"help", "deps"},
		{"help", "deps", "tree"},
		{"help", "build"},
		{"help", "sync", "build"},
		{"help", "migrate", "rush"},
	} {
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 0 {
			t.Fatalf("aixfy %v: exit code %d, want 0", args, code)
		}
	}
}

// B8R11-01 (review cycle 8 round 11): a positional after the
// --help flag ("build --help bogus", "--help bogus") used to print
// the help and exit 0 — Cobra short-circuits on the help flag
// before Args validation runs — while the same request spelled
// through the help command ("help build bogus") already exits 1
// (B8R10-02). It now exits 1, naming the junk. Bare --help and
// all valid help paths still exit 0; a flag after --help
// ("--help --bogus") still fails loudly via Cobra; and "help
// build --help" keeps printing the help command's own help
// (out of scope, per the finding).
//
// B8R12-01 / D8R12-01 (review cycle 8 round 12): the same junk
// spelled before the flag ("build bogus --help") was still
// silently dropped — the scan only covered junk after --help.
// It now exits 1 too, naming the rejected positionals, while a
// positional the command accepts ("create Foo --help") still
// exits 0.
func TestHelpFlagJunkExitsOne(t *testing.T) {
	for _, args := range [][]string{
		{"build", "--help", "bogus"},
		{"create", "--help", "extra"},
		{"version", "--help", "extra"},
		{"migrate", "rush", "--help", "extra"},
		{"sync", "--help", "extra"},
		{"deps", "--help", "extra"},
		{"completion", "--help", "extra"},
		{"add", "--help", "extra"},
		{"deps", "tree", "--help", "widget"},
		{"--help", "bogus"},
		{"build", "-h", "bogus"},
		{"build", "--help", "foo", "bar"},
		// A flag value before --help must not hide the junk.
		{"build", "--against", "foo", "--help", "bogus"},
	} {
		root := newRootCmd()
		var outBuf, errBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", args, code)
		}
		combined := outBuf.String() + errBuf.String()
		junk := args[len(args)-1]
		if !strings.Contains(combined, "unknown help topic") || !strings.Contains(combined, junk) {
			t.Fatalf("aixfy %v: output does not name the junk %q:\n%s", args, junk, combined)
		}
		if strings.Contains(outBuf.String(), "Usage:") {
			t.Fatalf("aixfy %v: help was printed despite the junk:\n%s", args, combined)
		}
	}

	// Flag junk after --help still fails loudly, via Cobra's
	// unknown-flag error (not the help-topic error).
	for _, args := range [][]string{
		{"build", "--help", "--bogus"},
		{"--help", "--bogus"},
	} {
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", args, code)
		}
	}

	for _, args := range [][]string{
		{"--help"},
		{"build", "--help"},
		{"create", "--help"},
		{"deps", "tree", "--help"},
		{"help"},
		{"help", "build"},
		{"help", "deps", "tree"},
		// The help command's own --help keeps its current
		// behaviour (out of scope, per the finding).
		{"help", "build", "--help"},
		// Flags after --help are not junk, including a flag
		// whose value follows it.
		{"build", "--help", "--force"},
		{"build", "--help", "--against", "foo"},
		// B8R12-01 / D8R12-01: a positional before --help that
		// the command accepts stays exit 0 — including one that
		// spells the command name itself.
		{"create", "Foo", "--help"},
		{"create", "create", "--help"},
		{"migrate", "rush", "extra", "--help"},
		{"check", "a.aix", "--help"},
		{"diff", "a.aix", "b.aix", "--help"},
		// B8R13-01: a single empty-string positional the command
		// accepts stays exit 0 — these validators take one
		// positional, so "" is valid help-path input for them.
		{"create", "", "--help"},
		{"check", "", "--help"},
		{"size", "", "--help"},
		{"retrace", "", "--help"},
		{"classes", "", "--help"},
		{"add", "", "--help"},
	} {
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 0 {
			t.Fatalf("aixfy %v: exit code %d, want 0", args, code)
		}
	}

	// B8R12-01 / D8R12-01 (review cycle 8 round 12): the same
	// junk spelled BEFORE the flag ("build bogus --help") used to
	// print the help and exit 0 — the B8R11-01 scan only covered
	// junk after --help/-h. It now exits 1 with the same
	// unknown-help-topic error, naming the rejected positionals
	// space-joined (the whole list the command's Args validator
	// rejects, e.g. "Foo Bar" for create). A flag value before
	// --help must not hide the junk, and junk on both sides of
	// the flag is reported together.
	for _, tc := range []struct {
		args []string
		junk string
	}{
		{[]string{"build", "bogus", "--help"}, "bogus"},
		{[]string{"version", "extra", "--help"}, "extra"},
		{[]string{"deps", "bogus", "--help"}, "bogus"},
		{[]string{"deps", "tree", "widget", "--help"}, "widget"},
		{[]string{"create", "Foo", "Bar", "--help"}, "Foo Bar"},
		{[]string{"check", "a", "b", "--help"}, "a b"},
		{[]string{"diff", "a", "b", "c", "--help"}, "a b c"},
		{[]string{"add", "Foo", "Bar", "--help"}, "Foo Bar"},
		{[]string{"sync", "build", "bogus", "--help"}, "bogus"},
		{[]string{"build", "--against", "foo", "bogus", "--help"}, "bogus"},
		{[]string{"completion", "bash", "extra", "--help"}, "extra"},
		{[]string{"migrate", "zzz-no-such-target", "--help"}, "zzz-no-such-target"},
		{[]string{"migrate", "a", "b", "c", "--help"}, "a b c"},
		{[]string{"build", "bogus", "--help", "extra"}, "bogus extra"},
		// A persistent flag before the subcommand must not hide
		// the junk, and a path word is not a positional.
		{[]string{"--dir", "/tmp", "build", "bogus", "--help"}, "bogus"},
		// --help=false is not help: the positional after it is
		// still junk on the help path the trailing --help opens.
		{[]string{"build", "--help=false", "bogus", "--help"}, "bogus"},
	} {
		root := newRootCmd()
		var outBuf, errBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)
		root.SetArgs(tc.args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", tc.args, code)
		}
		combined := outBuf.String() + errBuf.String()
		if !strings.Contains(combined, "unknown help topic") || !strings.Contains(combined, tc.junk) {
			t.Fatalf("aixfy %v: output does not name the junk %q:\n%s", tc.args, tc.junk, combined)
		}
		if strings.Contains(outBuf.String(), "Usage:") {
			t.Fatalf("aixfy %v: help was printed despite the junk:\n%s", tc.args, combined)
		}
	}

	// B8R13-01 (review cycle 8 round 13): a single empty-string
	// positional ("") used to be invisible to the junk check — it
	// joins to "", which the old string sentinel read as "no
	// junk" — so every one of these printed help and exited 0.
	// They now exit 1 with the same unknown-help-topic error
	// (the topic itself prints as ""), on both spellings and at
	// the root.
	for _, args := range [][]string{
		{"build", "--help", ""},
		{"build", "", "--help"},
		{"version", "", "--help"},
		{"version", "--help", ""},
		{"--help", ""},
		{"", "--help"},
		{"deps", "", "--help"},
		{"deps", "--help", ""},
	} {
		root := newRootCmd()
		var outBuf, errBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(&errBuf)
		root.SetArgs(args)
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy %v: exit code %d, want 1", args, code)
		}
		combined := outBuf.String() + errBuf.String()
		if !strings.Contains(combined, `unknown help topic ""`) {
			t.Fatalf("aixfy %v: output does not name the empty topic:\n%s", args, combined)
		}
		if strings.Contains(outBuf.String(), "Usage:") {
			t.Fatalf("aixfy %v: help was printed despite the junk:\n%s", args, combined)
		}
	}

	// --help=false is not help at all: the positional is still a
	// loud Args error, not a silent help.
	{
		root := newRootCmd()
		root.SetOut(io.Discard)
		root.SetErr(io.Discard)
		root.SetArgs([]string{"build", "--help=false", "bogus"})
		if code := runRootCmd(root); code != 1 {
			t.Fatalf("aixfy build --help=false bogus: exit code %d, want 1", code)
		}
	}
}

// B8R13-02 (review cycle 8 round 13): `aixfy -help` used to fail
// with `unknown shorthand flag: 'e' in -elp` — "help" was the one
// long flag missing from knownLongFlags, so normalizeArgs never
// rewrote it to --help and pflag read it as the short cluster
// h-e-l-p. It now exits 0 and prints help, like -h; a genuine
// short cluster starting with h (-rh on build, where -r is
// --proguard) is untouched and still exits 0.
func TestSingleDashHelpFlag(t *testing.T) {
	// normalizeArgs is applied to os.Args in Execute, not to
	// SetArgs, so the cases below go through it explicitly.
	for _, tc := range []struct {
		in, want []string
	}{
		{[]string{"aixfy", "-help"}, []string{"aixfy", "--help"}},
		{[]string{"aixfy", "-help=false"}, []string{"aixfy", "--help=false"}},
		{[]string{"aixfy", "build", "-help"}, []string{"aixfy", "build", "--help"}},
		{[]string{"aixfy", "-rh"}, []string{"aixfy", "-rh"}},
		{[]string{"aixfy", "build", "-rh"}, []string{"aixfy", "build", "-rh"}},
	} {
		got := normalizeArgs(tc.in)
		if strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
			t.Fatalf("normalizeArgs(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}

	for _, args := range [][]string{
		{"-help"},
		{"build", "-help"},
		{"build", "-rh"},
		{"build", "-hr"},
	} {
		root := newRootCmd()
		var outBuf bytes.Buffer
		root.SetOut(&outBuf)
		root.SetErr(io.Discard)
		root.SetArgs(normalizeArgs(append([]string{"aixfy"}, args...))[1:])
		if code := runRootCmd(root); code != 0 {
			t.Fatalf("aixfy %v: exit code %d, want 0", args, code)
		}
		if !strings.Contains(outBuf.String(), "Usage:") {
			t.Fatalf("aixfy %v: help was not printed:\n%s", args, outBuf.String())
		}
	}
}

// (c) Stray args used to be reported as `unknown command "x" for
// "aixfy build"` — the value is a positional argument, not a
// command. The message now says so and names the command.
func TestNoPositionalArgsMessage(t *testing.T) {
	root := newRootCmd()
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true
	root.SetArgs([]string{"build", "SomeStrayArg"})
	err := root.Execute()
	if err == nil {
		t.Fatal("aixfy build SomeStrayArg: want an error, got none")
	}
	want := `unexpected argument "SomeStrayArg" — aixfy build takes flags only`
	if err.Error() != want {
		t.Fatalf("aixfy build SomeStrayArg: error %q, want %q", err, want)
	}
}
