package commands

import (
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// `aixfy sync build` must behave exactly like running `aixfy sync`
// followed by `aixfy build`: sync first, build only when sync
// succeeded, and the first non-zero exit code wins. These tests
// cover that ordering with stub steps — the live builds in the test
// projects are the check that the real sync and build plug into it.
func TestRunSyncThenBuild(t *testing.T) {
	t.Run("sync then build in order, build code returned", func(t *testing.T) {
		var order []string
		code := runSyncThenBuild(
			func() int { order = append(order, "sync"); return 0 },
			func() int { order = append(order, "build"); return 0 },
		)
		if code != 0 {
			t.Fatalf("want exit code 0, got %d", code)
		}
		if len(order) != 2 || order[0] != "sync" || order[1] != "build" {
			t.Fatalf("want sync then build, got %v", order)
		}
	})

	t.Run("sync failure skips the build", func(t *testing.T) {
		buildRan := false
		code := runSyncThenBuild(
			func() int { return 2 },
			func() int { buildRan = true; return 0 },
		)
		if code != 2 {
			t.Fatalf("want sync's exit code 2, got %d", code)
		}
		if buildRan {
			t.Fatal("build ran after a failed sync — it must be skipped")
		}
	})

	t.Run("build failure is reported", func(t *testing.T) {
		code := runSyncThenBuild(
			func() int { return 0 },
			func() int { return 1 },
		)
		if code != 1 {
			t.Fatalf("want build's exit code 1, got %d", code)
		}
	})
}

// P2-04 (audit 2026-11-23 CLI): on `sync build`, --del-remote /
// --del-local / --self do not mean what their help text says —
// the delete flags return 0 "then stop", but the build that
// follows re-syncs and re-downloads what was just deleted, and
// --self is undone the same way by the build's auto-sync. All
// three are rejected on sync build, pointing at plain `aixfy
// sync`.
func TestSyncBuildSyncFlagsError(t *testing.T) {
	cases := []struct {
		name                      string
		self, delRemote, delLocal bool
		needle                    string
	}{
		{"del-remote", false, true, false, "--del-remote is not supported on `aixfy sync build`"},
		{"del-local", false, false, true, "--del-local is not supported on `aixfy sync build`"},
		{"self", true, false, false, "--self is not supported on `aixfy sync build`"},
		{"none", false, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := syncBuildSyncFlagsError(tc.self, tc.delRemote, tc.delLocal)
			if tc.needle == "" {
				if got != "" {
					t.Fatalf("syncBuildSyncFlagsError = %q, want empty", got)
				}
				return
			}
			if got == "" {
				t.Fatalf("syncBuildSyncFlagsError = empty, want an error naming %s", tc.needle)
			}
			if !strings.Contains(got, tc.needle) {
				t.Fatalf("syncBuildSyncFlagsError = %q, want it to contain %q", got, tc.needle)
			}
			if !strings.Contains(got, "aixfy sync") {
				t.Fatalf("syncBuildSyncFlagsError = %q, want it to point at plain `aixfy sync`", got)
			}
		})
	}
}

// P2-13 (audit 2026-11-23 CLI): `sync build` had no
// --dev-deps / --project-deps, so its sync step was always a
// full sync. Both flags now exist on sync build and are
// threaded into RunSyncWithOptions (whose onlyDev &&
// onlyProject rejection already covers the bad combination).
func TestSyncBuildHasDevAndProjectDepsFlags(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")
	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	cmd, _, err := root.Find([]string{"sync", "build"})
	if err != nil {
		t.Fatalf("Find(sync build): %v", err)
	}
	dev := cmd.Flags().Lookup("dev-deps")
	if dev == nil {
		t.Fatal("sync build has no --dev-deps flag")
	}
	if dev.Shorthand != "" {
		t.Fatalf("sync build --dev-deps has shorthand %q, want none (-d is --debug here)", dev.Shorthand)
	}
	proj := cmd.Flags().Lookup("project-deps")
	if proj == nil {
		t.Fatal("sync build has no --project-deps flag")
	}
	if proj.Shorthand != "p" {
		t.Fatalf("sync build --project-deps shorthand = %q, want \"p\" (as on `aixfy sync`)", proj.Shorthand)
	}
	// --help must still work (flag merge, no shorthand collision).
	root.SetArgs([]string{"sync", "build", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aixfy sync build --help: %v", err)
	}
}
