package commands

import (
	"bytes"
	"strings"
	"testing"
)

// The root help lists commands in groups, in the order a user works
// through them — not alphabetically. Cobra sorts alphabetically by
// default, so registerSubcommands turns sorting off and adds the
// commands in display order; this test pins that order, so a future
// AddCommand edit that re-alphabetises the list (or drops a command
// from its group) fails `go test` instead of shipping a scrambled
// help screen. --help never runs a command's Run, so this needs no
// project, no Java and no TTY.
func TestRootHelpCommandOrder(t *testing.T) {
	root := newRootCmd()
	var buf bytes.Buffer
	root.SetOut(&buf)
	root.SetErr(&buf)
	root.SilenceErrors = true
	root.SilenceUsage = true
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aixfy --help: %v", err)
	}
	help := buf.String()

	// The groups themselves, in order.
	groups := []string{"\nProject:\n", "\nBuild & verify:\n", "\nProject tooling:\n", "\nSystem:\n"}
	prev := -1
	for _, g := range groups {
		i := strings.Index(help, g)
		if i < 0 {
			t.Fatalf("aixfy --help has no %q group heading:\n%s", strings.TrimSpace(g), help)
		}
		if i <= prev {
			t.Fatalf("aixfy --help groups out of order: %q at %d, after %d", strings.TrimSpace(g), i, prev)
		}
		prev = i
	}
	// Every command grouped: no trailing "Additional Commands:".
	if strings.Contains(help, "Additional Commands:") {
		t.Fatalf("aixfy --help lists ungrouped commands under \"Additional Commands:\":\n%s", help)
	}

	// The commands, in display order. Each entry is the exact
	// start of its help line, so "build" cannot match the
	// "Build & verify:" heading or a flag line.
	want := []string{
		"create", "add",
		"build", "check", "apk", "test", "size", "retrace", "diff", "classes", "clean",
		"sync", "deps", "ide", "ci", "doctor", "jetify", "migrate", "copy", "daemon",
		"upgrade", "uninstall", "version", "completion", "help",
	}
	prev = -1
	for _, name := range want {
		i := strings.Index(help, "\n  "+name+" ")
		if i < 0 {
			t.Fatalf("aixfy --help has no %q command line:\n%s", name, help)
		}
		if i <= prev {
			t.Fatalf("aixfy --help: %q (at %d) is out of order, after %d", name, i, prev)
		}
		prev = i
	}
	// create is first in `want`, so the loop above already proves
	// it is the first command a user sees.
}
