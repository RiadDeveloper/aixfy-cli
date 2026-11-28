package commands

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// R2-J4: install.sh installed the new tools manifest BEFORE the
// tool-dir swap, so any swap failure left the NEW manifest over
// the OLD (or mixed) tool files and every later VerifyJar failed
// until `aixfy upgrade --force`. The manifest must be installed
// last: a failed swap must leave the OLD manifest (and OLD tools)
// in place, and a successful install must land the NEW manifest.
func TestInstallShFailedSwapKeepsOldManifest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only; Windows coverage is install.ps1 (CI installer job)")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	installDir := filepath.Join(home, ".aixfy")

	// The new manifest the dist tree carries.
	newManifest := "{\"version\": \"v9.9.9\", \"files\": {}}"
	if err := os.WriteFile(filepath.Join(dist, ".aixfy-tools-manifest.json"), []byte(newManifest), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "tools", "marker"), []byte("NEW"), 0644); err != nil {
		t.Fatal(err)
	}

	// A working install first, so there is an old manifest and old
	// tools to protect.
	if _, err := runInstallSh(t, home, dist, "--no-modify-path"); err != nil {
		t.Fatalf("first install.sh failed: %v", err)
	}
	// Pretend the installed tree is the old version.
	oldManifest := "{\"version\": \"v1.0.0\", \"files\": {}}"
	if err := os.WriteFile(filepath.Join(installDir, ".aixfy-tools-manifest.json"), []byte(oldManifest), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "tools", "marker"), []byte("OLD"), 0644); err != nil {
		t.Fatal(err)
	}
	// A leftover rollback backup makes the swap phase refuse loudly.
	if err := os.MkdirAll(filepath.Join(installDir, "tools.old"), 0755); err != nil {
		t.Fatal(err)
	}

	// The reinstall must fail (leftover .old) ...
	if _, err := runInstallSh(t, home, dist, "--no-modify-path"); err == nil {
		t.Fatal("install.sh succeeded with a leftover tools.old, want a failure")
	}
	// ... but the OLD manifest (and OLD tools) must still be there.
	got, err := os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "v1.0.0") {
		t.Fatalf("manifest after failed install = %q, want the OLD (v1.0.0) manifest — the new manifest must not land before the swap", string(got))
	}
	marker, err := os.ReadFile(filepath.Join(installDir, "tools", "marker"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "OLD" {
		t.Fatalf("tools/marker after failed install = %q, want OLD", string(marker))
	}

	// Clear the leftover and reinstall: now the NEW manifest and
	// NEW tools must land, with no .bak backup left behind.
	if err := os.RemoveAll(filepath.Join(installDir, "tools.old")); err != nil {
		t.Fatal(err)
	}
	if _, err := runInstallSh(t, home, dist, "--no-modify-path"); err != nil {
		t.Fatalf("reinstall after clearing tools.old failed: %v", err)
	}
	got, err = os.ReadFile(filepath.Join(installDir, ".aixfy-tools-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "v9.9.9") {
		t.Fatalf("manifest after successful install = %q, want the NEW (v9.9.9) manifest", string(got))
	}
	marker, err = os.ReadFile(filepath.Join(installDir, "tools", "marker"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(marker)) != "NEW" {
		t.Fatalf("tools/marker after successful install = %q, want NEW", string(marker))
	}
	if _, err := os.Stat(filepath.Join(installDir, ".aixfy-tools-manifest.json.bak")); !os.IsNotExist(err) {
		t.Errorf("manifest backup left behind after a successful install")
	}
}
