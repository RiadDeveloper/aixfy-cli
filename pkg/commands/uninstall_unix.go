//go:build !windows

package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"aixfy/pkg/services"
)

func removeInstallRoot(installRoot, exePath string) (bool, error) {
	return false, os.RemoveAll(installRoot)
}

// runGradleStop runs one extracted Gradle distribution's --stop
// for the given Gradle user home. Unix: the script is executed
// directly — no shell is involved, so metacharacters in the path
// are passed through literally. The logger is accepted for
// signature parity with the Windows version (which warns when
// its kill-on-close job cannot be created) and ignored here.
func runGradleStop(ctx context.Context, script, gradleHome string, env []string, _ *services.Logger) ([]byte, error) {
	cmd := exec.CommandContext(ctx, script, "--gradle-user-home", gradleHome, "--stop")
	cmd.Env = env
	return cmd.CombinedOutput()
}

// removeInstallDirFromPath strips the exact PATH lines install.sh
// wrote for this install dir out of the shell rc files it may
// have touched (see uninstallRcFiles). Only exact installer lines
// are removed — every other line stays byte-for-byte, and a file
// is rewritten only when a line was actually dropped.
//
// C1-L7: one unreadable rc file must not abort the rest of the
// cleanup — per-file errors are collected and the remaining files
// are still tried; the joined error is returned at the end.
func removeInstallDirFromPath(installRoot string) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	var errs []error
	for _, rc := range uninstallRcFiles(home) {
		if err := stripInstallerPathLines(rc, installRoot); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", rc, err))
		}
	}
	return errors.Join(errs...)
}
