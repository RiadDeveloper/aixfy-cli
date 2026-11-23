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

// P2-14 (audit 2026-11-23 CLI), four Cobra rough edges:
//
// (a) --version is persistent now: `build --version` used to fail
// with "unknown flag: --version". The flag must parse on
// subcommands (PersistentPreRun answers it before the command
// runs — that path calls os.Exit, so it is verified live, not
// here).
func TestVersionFlagIsPersistentOnSubcommands(t *testing.T) {
	root := newRootCmd()
	for _, path := range [][]string{{"build"}, {"sync"}, {"sync", "build"}, {"version"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		// Flags() alone does not merge a parent's persistent flags;
		// InheritedFlags() does — that is what parsing sees.
		if f := cmd.InheritedFlags().Lookup("version"); f == nil {
			t.Fatalf("aixfy %v has no --version flag (it must be persistent)", path)
		}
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
