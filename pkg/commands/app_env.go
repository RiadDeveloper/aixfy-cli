package commands

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// Commands that must never run inside the Aixfy Android app: the app
// updates/removes itself through Android, and package-apk rebuilds
// the app itself, which cannot happen on-device. (`ide` runs in the
// app like everywhere else: it only writes editor files into the
// project, which is exactly as useful on shared storage.) The app terminal checks this too,
// but that check only ever saw the first typed word — a global flag
// in front (`aixfy -v uninstall --force`, `aixfy --dir=x upgrade`)
// walked straight past it. The CLI is the enforcement point: it
// knows the resolved command no matter where the flags sit.
var appDisabledCommands = map[string]string{
	"upgrade":     "upgrade is not available in the app — use the app updater instead",
	"uninstall":   "uninstall is not available in the app — remove the app from your device settings instead",
	"package-apk": "package-apk is not available in the app — the app cannot rebuild itself on-device",
}

// appDisabledMessage reports whether cmd is one of the commands
// refused inside the app, and the one line that says why. Only the
// top-level command counts (a subcommand that happens to share a
// name is not the disabled command), and help/completion always
// pass so `aixfy help upgrade` still explains the command.
func appDisabledMessage(cmd *cobra.Command) (string, bool) {
	if cmd == nil || !isAppTermuxEnv() {
		return "", false
	}
	top := cmd
	for top.Parent() != nil && top.Parent().Parent() != nil {
		top = top.Parent()
	}
	if top.Parent() == nil {
		return "", false // the root itself
	}
	msg, ok := appDisabledCommands[top.Name()]
	return msg, ok
}

// refuseAppDisabledCommand is called from the root PersistentPreRun,
// which runs for every subcommand after Cobra has resolved it —
// flags before the command name no longer matter. It prints the
// refusal and returns false when the command must not run.
func refuseAppDisabledCommand(cmd *cobra.Command) bool {
	msg, blocked := appDisabledMessage(cmd)
	if !blocked {
		return true
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Error: %s\n", strings.TrimSpace(msg))
	return false
}
