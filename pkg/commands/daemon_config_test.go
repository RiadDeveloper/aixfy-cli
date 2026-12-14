package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// TestDaemonConfigPrecedence pins the enablement order:
// --no-daemon > AIXFY_NO_DAEMON > per-tool env > persistent
// config > platform default. The config is a one-time desktop
// opt-in, never a force-off (Android stays default-on).
func TestDaemonConfigPrecedence(t *testing.T) {
	if runtime.GOOS == "android" {
		t.Skip("desktop precedence; Android is default-on")
	}
	dir := t.TempDir()
	daemonConfigPathOverride = filepath.Join(dir, "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	tool := kotlinDaemonTool

	// Fresh install: no config, no env — desktop default off.
	if compilerDaemonEnabled(tool, false) {
		t.Fatal("daemon enabled with no opt-in on desktop")
	}

	// Enable once: every tool on, no env needed.
	if _, err := saveDaemonConfig(true); err != nil {
		t.Fatal(err)
	}
	for _, tl := range []compilerDaemonTool{kotlinDaemonTool, xtendDaemonTool, javacDaemonTool, r8DaemonTool, d8DaemonTool} {
		if !compilerDaemonEnabled(tl, false) {
			t.Fatalf("%s daemon not enabled by the persistent opt-in", tl.Name)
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

	// Disable removes the opt-in; per-tool env on still works.
	if _, err := saveDaemonConfig(false); err != nil {
		t.Fatal(err)
	}
	if compilerDaemonEnabled(tool, false) {
		t.Fatal("daemon still enabled after disable")
	}
	t.Setenv("AIXFY_KOTLIN_DAEMON", "1")
	if !compilerDaemonEnabled(tool, false) {
		t.Fatal("per-tool env on did not work after disable")
	}
	os.Unsetenv("AIXFY_KOTLIN_DAEMON")
}

// TestDaemonConfigCorruptReadsAsDisabled: a corrupt config
// never fails a build and never enables daemons.
func TestDaemonConfigCorruptReadsAsDisabled(t *testing.T) {
	if runtime.GOOS == "android" {
		t.Skip("desktop precedence; Android is default-on")
	}
	dir := t.TempDir()
	daemonConfigPathOverride = filepath.Join(dir, "daemons.json")
	defer func() { daemonConfigPathOverride = "" }()
	if err := os.WriteFile(daemonConfigPathOverride, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if daemonConfigEnabled() {
		t.Fatal("corrupt config enabled daemons")
	}
	if compilerDaemonEnabled(kotlinDaemonTool, false) {
		t.Fatal("corrupt config enabled the Kotlin daemon")
	}
	// Enable rewrites it cleanly.
	if _, err := saveDaemonConfig(true); err != nil {
		t.Fatal(err)
	}
	if !daemonConfigEnabled() {
		t.Fatal("enable did not rewrite the corrupt config")
	}
}
