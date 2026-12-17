package commands

import (
	"strings"
	"testing"
)

// Inside the app (AIXFY_TERMUX_ENV=1) only the hidden package-apk
// refuses — the app cannot rebuild itself on-device — and it
// refuses on the resolved command, so a global flag typed before
// the command name cannot bypass the refusal the way it bypassed
// the app terminal's first-word check. upgrade, uninstall and ide
// all run in the app now (APK installer / uninstall screen /
// editor files).
func TestAppDisabledCommandsRefusedInAppEnv(t *testing.T) {
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	root := newRootCmd()
	forms := [][]string{
		{"package-apk"},
		{"-v", "package-apk"},
		{"--dir=/tmp/x", "package-apk"},
		{"--format=json", "package-apk"},
		{"-v", "--color=false", "package-apk"},
	}
	for _, form := range forms {
		cmd, _, err := root.Find(form)
		if err != nil || cmd == nil {
			t.Fatalf("Find(%v): cmd=%v err=%v", form, cmd, err)
		}
		msg, blocked := appDisabledMessage(cmd)
		if !blocked || !strings.Contains(msg, "not available in the app") {
			t.Errorf("Find(%v) resolved to %q: blocked=%v msg=%q, want refused",
				form, cmd.CommandPath(), blocked, msg)
		}
	}
}

// Outside the app nothing is refused, and inside the app the
// everyday commands (plus help about a disabled command) still run.
func TestAppDisabledCommandsAllowedElsewhere(t *testing.T) {
	root := newRootCmd()
	for _, env := range []string{"", "0"} {
		t.Setenv("AIXFY_TERMUX_ENV", env)
		for _, name := range []string{"upgrade", "uninstall", "ide", "package-apk"} {
			cmd, _, err := root.Find([]string{name})
			if err != nil || cmd == nil {
				t.Fatalf("env=%q Find(%s): %v", env, name, err)
			}
			if _, blocked := appDisabledMessage(cmd); blocked {
				t.Errorf("env=%q: %s refused outside the app", env, name)
			}
		}
	}
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	for _, form := range [][]string{
		{"build"}, {"-v", "sync"}, {"ide"}, {"--dir", "/tmp/x", "ide"},
		{"upgrade"}, {"-v", "uninstall", "--force"}, {"--dir=/tmp/x", "upgrade"},
		{"kotlin-daemon", "status"}, {"deps", "tree"},
	} {
		cmd, _, err := root.Find(form)
		if err != nil || cmd == nil {
			t.Fatalf("Find(%v): %v", form, err)
		}
		if msg, blocked := appDisabledMessage(cmd); blocked {
			t.Errorf("Find(%v) refused in app: %q", form, msg)
		}
	}
	if _, blocked := appDisabledMessage(root); blocked {
		t.Error("root refused in app")
	}
	if _, blocked := appDisabledMessage(nil); blocked {
		t.Error("nil command refused")
	}
}

// The sync-time upgrade check never runs inside the app: the
// explicit `aixfy upgrade` there is the way to check. Outside
// the app it is
// off by default too (zero-download fresh setup, 2026-12-14) and
// only the explicit AIXFY_UPGRADE_CHECK=1 opt-in enables it —
// which still does not enable it inside the app.
func TestUpgradeCheckDisabledInAppEnv(t *testing.T) {
	t.Setenv("AIXFY_NO_UPGRADE_CHECK", "")
	t.Setenv("AIXFY_UPGRADE_CHECK", "")
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	if !upgradeCheckDisabled() {
		t.Fatal("upgrade check enabled inside the app")
	}
	_, newer, skipped, _ := checkForNewerVersion("")
	if newer || !strings.Contains(skipped, "inside the Aixfy app") {
		t.Errorf("checkForNewerVersion in app: newer=%v skipped=%q", newer, skipped)
	}
	t.Setenv("AIXFY_UPGRADE_CHECK", "1")
	if !upgradeCheckDisabled() {
		t.Fatal("upgrade check enabled inside the app with the opt-in")
	}
	t.Setenv("AIXFY_TERMUX_ENV", "")
	if upgradeCheckDisabled() {
		t.Fatal("upgrade check disabled outside the app with the opt-in")
	}
	t.Setenv("AIXFY_UPGRADE_CHECK", "")
	if !upgradeCheckDisabled() {
		t.Fatal("upgrade check enabled outside the app without the opt-in")
	}
}
