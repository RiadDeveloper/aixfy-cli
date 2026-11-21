package commands

import "testing"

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
