package commands

// P2 fix-E repro test (2026-11-21, T4 resdefs macro): <macro> (API 31)
// values tags were missing from valuesTagTypes, so macro resources
// were never collected and never renamed on repack.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFixE_CollectResDefsMacro(t *testing.T) {
	dir := t.TempDir()
	valuesDir := filepath.Join(dir, "res", "values")
	if err := os.MkdirAll(valuesDir, 0755); err != nil {
		t.Fatal(err)
	}
	xml := `<resources>
  <macro name="my_macro">hello</macro>
  <string name="plain">x</string>
</resources>`
	if err := os.WriteFile(filepath.Join(valuesDir, "macros.xml"), []byte(xml), 0644); err != nil {
		t.Fatal(err)
	}
	defs, err := collectResDefs(dir)
	if err != nil {
		t.Fatalf("collectResDefs: %v", err)
	}
	if !defs.defined[resDef{typ: "macro", name: "my_macro"}] {
		t.Fatalf("<macro> must be collected as a (macro, my_macro) definition, got %v", defs.defined)
	}
}
