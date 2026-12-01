//go:build !windows

package commands

import (
	"os"
	"path/filepath"
	"strings"
)

func removeInstallRoot(installRoot, exePath string) error {
	return os.RemoveAll(installRoot)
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
	for _, rc := range []string{
		filepath.Join(home, ".bashrc"),
		filepath.Join(home, ".bash_profile"),
		filepath.Join(home, ".zshrc"),
		filepath.Join(home, ".config", "fish", "config.fish"),
	} {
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
