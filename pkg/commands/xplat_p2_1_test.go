package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2-1 (audit 2026-11-23 cross-platform): install.ps1 picked the
// install architecture from $env:PROCESSOR_ARCHITECTURE, which
// reports x86 under 32-bit (WOW64) PowerShell on ARM64 Windows —
// the real value lives in $env:PROCESSOR_ARCHITEW6432. The
// installer then silently downloaded the x86_64 build (emulated)
// on ARM64 machines. There is no PowerShell in this sandbox, so
// this test guards the script text (the live check is the CI
// windows-latest installer job, as with the rest of install.ps1).
func TestInstallPs1Wow64ArchDetection(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repoRoot, "install.ps1"))
	if err != nil {
		t.Fatalf("read install.ps1: %v", err)
	}
	script := string(data)

	// PROCESSOR_ARCHITEW6432 must be consulted, and before
	// PROCESSOR_ARCHITECTURE is used for the arch choice.
	wow64 := strings.Index(script, "PROCESSOR_ARCHITEW6432")
	if wow64 < 0 {
		t.Fatal("install.ps1 must check PROCESSOR_ARCHITEW6432 (WOW64) for the install architecture")
	}
	archUse := strings.Index(script, "$procArch -eq \"ARM64\"")
	if archUse < 0 {
		t.Fatal("install.ps1 must base the arch choice on the WOW64-aware $procArch value")
	}
	if wow64 > archUse {
		t.Fatal("install.ps1 must resolve PROCESSOR_ARCHITEW6432 before choosing the architecture")
	}
	// The 32-bit Windows refusal must survive: the WOW64 fix is
	// about which 64-bit binary to fetch, not about supporting
	// 32-bit Windows.
	if !strings.Contains(script, "32-bit Windows is not supported") {
		t.Fatal("install.ps1 must still refuse 32-bit Windows")
	}
}
