//go:build !windows

package commands

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
// have touched (~/.bashrc, ~/.bash_profile, ~/.zshrc, fish's
// config.fish). Only exact installer lines are removed — every
// other line stays byte-for-byte, and a file is rewritten only
// when a line was actually dropped.
func removeInstallDirFromPath(installRoot string) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	rcs := []string{
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".bash_profile"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".config", "fish", "config.fish"),
	}
	// The installer writes the zsh PATH line to
	// ${ZDOTDIR:-$HOME}/.zshrc (install.sh), so under a custom
	// ZDOTDIR the line lives outside $HOME and the $HOME-based
	// list above never sees it. A relative ZDOTDIR is read
	// relative to $HOME, matching the shell.
	if zdot := os.Getenv("ZDOTDIR"); zdot != "" {
		if !filepath.IsAbs(zdot) {
			zdot = filepath.Join(home, zdot)
		}
		if zshrc := filepath.Join(zdot, ".zshrc"); zshrc != filepath.Join(home, ".zshrc") {
			rcs = append(rcs, zshrc)
		}
	}
	for _, rc := range rcs {
		if err := stripInstallerPathLines(rc, installRoot); err != nil {
			return err
		}
	}
	return nil
}

func stripInstallerPathLines(rcFile, installRoot string) error {
	data, err := os.ReadFile(rcFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		if installerPathLine(line, installRoot) {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return nil
	}
	info, err := os.Stat(rcFile)
	if err != nil {
		return err
	}
	return os.WriteFile(rcFile, []byte(strings.Join(kept, "\n")), info.Mode().Perm())
}
