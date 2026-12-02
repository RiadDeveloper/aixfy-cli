//go:build !windows

package commands

import (
	"context"
	"os"
	"os/exec"
)

func removeInstallRoot(installRoot, exePath string) (bool, error) {
	return false, os.RemoveAll(installRoot)
}

// runGradleStop runs one extracted Gradle distribution's --stop
// for the given Gradle user home. Unix: the script is executed
// directly — no shell is involved, so metacharacters in the path
// are passed through literally.
func runGradleStop(ctx context.Context, script, gradleHome string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, script, "--gradle-user-home", gradleHome, "--stop")
	cmd.Env = env
	return cmd.CombinedOutput()
}

// removeInstallDirFromPath strips the exact PATH lines install.sh
// wrote for this install dir out of the shell rc files it may
// have touched (see uninstallRcFiles). Only exact installer lines
// are removed — every other line stays byte-for-byte, and a file
// is rewritten only when a line was actually dropped.
func removeInstallDirFromPath(installRoot string) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	for _, rc := range uninstallRcFiles(home) {
		if err := stripInstallerPathLines(rc, installRoot); err != nil {
			return err
		}
	}
	return nil
}
