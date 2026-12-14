package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDaemonConfigPrecedence pins the enablement order:
// --no-daemon > AIXFY_NO_DAEMON > per-tool env > persistent
// config > default. The default is ON everywhere (desktop
// and Android); an explicit `aixfy daemon disable` really
// turns it off for this user, and `aixfy daemon enable`
// turns it back on.
func TestDaemonConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	daemonConfigPathOverride = filepath.Join(dir, "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	// Ambient env must not leak into the default checks.
	for _, v := range []string{"AIXFY_NO_DAEMON", "AIXFY_KOTLIN_DAEMON", "AIXFY_XTEND_DAEMON", "AIXFY_JAVAC_DAEMON", "AIXFY_R8_DAEMON", "AIXFY_D8_DAEMON"} {
		t.Setenv(v, "")
		os.Unsetenv(v)
	}
	tool := kotlinDaemonTool
	all := []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, r8DaemonTool, d8DaemonTool}

	// Fresh install: no config, no env — default on, every tool.
	if _, set := daemonConfigState(); set {
		t.Fatal("config reported set with no file")
	}
	for _, tl := range all {
		if !compilerDaemonEnabled(tl, false) {
			t.Fatalf("%s daemon not on by default with no config", tl.Name)
		}
	}

	// Disable: every tool off, no env needed.
	if _, err := saveDaemonConfig(false); err != nil {
		t.Fatal(err)
	}
	for _, tl := range all {
		if compilerDaemonEnabled(tl, false) {
			t.Fatalf("%s daemon still on after disable", tl.Name)
		}
	}

	// Per-tool env on beats the disable for that tool only.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	if !compilerDaemonEnabled(tool, false) {
		t.Fatal("per-tool env on did not beat the disable")
	}
	if compilerDaemonEnabled(xtendDaemonTool, false) {
		t.Fatal("per-tool env on leaked to another tool")
	}
	os.Unsetenv("AIXFY_KOTLIN_DAEMON")

	// Enable again: every tool back on.
	if _, err := saveDaemonConfig(true); err != nil {
		t.Fatal(err)
	}
	for _, tl := range all {
		if !compilerDaemonEnabled(tl, false) {
			t.Fatalf("%s daemon not on after enable", tl.Name)
		}
	}

	// Per-tool env off beats the config for that tool only.
	t.Setenv("AIXFY_KOTLIN_DAEMON", "0")
	if compilerDaemonEnabled(tool, false) {
		t.Fatal("per-tool env off did not beat the config")
	}
	if !compilerDaemonEnabled(xtendDaemonTool, false) {
		t.Fatal("per-tool env off leaked to another tool")
	}
	os.Unsetenv("AIXFY_KOTLIN_DAEMON")

	// Explicit off always wins over the config.
	if compilerDaemonEnabled(tool, true) {
		t.Fatal("--no-daemon did not beat the config")
	}
	t.Setenv("AIXFY_NO_DAEMON", "1")
	if compilerDaemonEnabled(tool, false) {
		t.Fatal("AIXFY_NO_DAEMON did not beat the config")
	}
	os.Unsetenv("AIXFY_NO_DAEMON")
}

// TestDaemonConfigCorruptReadsAsNoChoice: a corrupt config
// never fails a build and reads as "no choice made", so the
// default (on) applies; enable/disable rewrites it cleanly.
func TestDaemonConfigCorruptReadsAsNoChoice(t *testing.T) {
	dir := t.TempDir()
	daemonConfigPathOverride = filepath.Join(dir, "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	for _, v := range []string{"AIXFY_NO_DAEMON", "AIXFY_KOTLIN_DAEMON"} {
		t.Setenv(v, "")
		os.Unsetenv(v)
	}
	if err := os.WriteFile(daemonConfigPathOverride, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, set := daemonConfigState(); set {
		t.Fatal("corrupt config reported as a choice")
	}
	if !compilerDaemonEnabled(kotlinDaemonTool, false) {
		t.Fatal("corrupt config did not fall back to the default (on)")
	}
	// Disable rewrites it cleanly and really turns daemons off.
	if _, err := saveDaemonConfig(false); err != nil {
		t.Fatal(err)
	}
	if enabled, set := daemonConfigState(); !set || enabled {
		t.Fatalf("disable did not rewrite the corrupt config: enabled=%v set=%v", enabled, set)
	}
	if compilerDaemonEnabled(kotlinDaemonTool, false) {
		t.Fatal("daemon still on after disable rewrote the config")
	}
}
