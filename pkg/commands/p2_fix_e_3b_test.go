package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3b): the original_names
// validation loop swallowed listAarClasses errors with `continue`, so
// an unreadable classes.jar reported the wrong problem ("matches no
// class — check for a typo").

import (
	"strings"
	"testing"
)

func TestFixE_OriginalNamesValidationListsClassesError(t *testing.T) {
	bc, cfg := fixEPlanBC(t, false)
	cfg.OriginalNames = []string{"com.foo"}
	_, err := bc.planRepackage(cfg)
	if err == nil {
		t.Fatalf("an unreadable classes.jar must fail the original_names validation")
	}
	if strings.Contains(err.Error(), "matches no class") {
		t.Fatalf("the error must name the real problem (unreadable classes.jar), not a typo: %v", err)
	}
	if !strings.Contains(err.Error(), "could not list classes") {
		t.Fatalf("the error must say the classes could not be listed: %v", err)
	}
}
