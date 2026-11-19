package commands

import (
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Regression test for the `aixfy copy` panic (CI run 44450840441):
// copy defined a local "--component -c" while the root command already
// owns "-c" for its persistent --color flag. Cobra only merges a
// parent's persistent flags when the subcommand is actually resolved,
// so the panic surfaced only when copy ran — not at startup and not
// for any other subcommand. Running --help for every command (and
// subcommand) forces that merge for each one, so any future shorthand
// collision fails `go test` instead of CI.
//
// --help never runs a command's Run, so this test needs no project,
// no Java and no TTY.

func TestSubcommandHelpHasNoFlagCollision(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	// Mirror the persistent flags Execute() puts on the real root
	// command (runner.go): these are what get merged into every
	// subcommand, so the test must define them or it cannot catch
	// the collision.
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")

	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	// copy must keep its long --component flag, without a shorthand:
	// "-c" belongs to the root's persistent --color flag.
	copyCmd, _, err := root.Find([]string{"copy"})
	if err != nil {
		t.Fatalf("Find(copy): %v", err)
	}
	if f := copyCmd.Flags().Lookup("component"); f == nil {
		t.Fatal("copy has no --component flag")
	} else if f.Shorthand != "" {
		t.Fatalf("copy --component has shorthand %q, want none (root owns -c for --color)", f.Shorthand)
	}

	var walk func(cmd *cobra.Command, path []string)
	walk = func(cmd *cobra.Command, path []string) {
		args := append(append([]string{}, path...), "--help")
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Errorf("aixfy %v --help: %v", path, err)
		}
		for _, sub := range cmd.Commands() {
			walk(sub, append(append([]string{}, path...), sub.Name()))
		}
	}
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Errorf("aixfy --help: %v", err)
	}
	for _, sub := range root.Commands() {
		walk(sub, []string{sub.Name()})
	}
}

// Regression test for the `aixfy copy` silent mis-parse (CI-fix round 3):
// after round 2 dropped "-c" from copy's --component, `copy -c X` no
// longer panicked but silently mis-parsed — -c is the root's persistent
// --color bool, so X landed as an ignored positional and the command
// fell through to the interactive picker. copy takes no positionals
// (the component comes from --component), so Args is cobra.NoArgs and
// a stray argument is a loud error instead. --help never runs Run, so
// this test needs no project, no Java and no TTY.
func TestCopyRejectsPositionalArgs(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")

	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	for _, args := range [][]string{
		{"copy", "SomeName"},
		{"copy", "-c", "SomeName"},
	} {
		root.SetArgs(args)
		err := root.Execute()
		if err == nil {
			t.Fatalf("aixfy %v: want an error, got none (stray argument swallowed)", args)
		}
		if !strings.Contains(err.Error(), "SomeName") {
			t.Fatalf("aixfy %v: error %q does not name the stray argument", args, err)
		}
	}

	// Bare `copy --help` must still work — NoArgs must not break it.
	root.SetArgs([]string{"copy", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aixfy copy --help: %v", err)
	}
}
