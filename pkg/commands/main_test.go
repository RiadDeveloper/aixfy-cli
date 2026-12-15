package commands

import (
	"os"
	"testing"
)

// TestMain turns the warm daemons off for the whole package
// unless the caller already chose a setting. Since daemons
// became default-on (936b416), every test that builds a
// project in a fresh temp install spawns its own daemon set
// (javac, D8, R8, ...) keyed to that install, and each set
// idles for 600s before exiting. Hundreds of build tests
// therefore accumulate hundreds of daemon processes and
// JVMs; on a slow machine the suite thrashes itself to a
// standstill (observed 2026-12-15: 183 daemon processes,
// 5.6 GB RSS, load >200 on a 1.5-CPU sandbox, suite never
// finished). One real install reuses one daemon set, so
// this is a test-suite problem, not a user-facing one.
// Daemon-specific tests that need a live daemon unset
// AIXFY_NO_DAEMON themselves (see kotlin_daemon_test.go and
// friends); everything else builds cold, which is also the
// path whose output bytes the pins lock.
func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv("AIXFY_NO_DAEMON"); !ok {
		os.Setenv("AIXFY_NO_DAEMON", "1")
	}
	os.Exit(m.Run())
}
