package commands

import (
	"bytes"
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
		{[]string{"build", "stray-arg"}, "unknown command"},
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
