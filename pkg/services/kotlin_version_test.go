package services

import (
	"testing"

	"aixfy/pkg/utils"
)

// TestKotlinEngineVersionMatchesDefault guards the coupling
// config.Validate relies on: the kotlin_version ceiling is
// utils.DefaultKtVersion, which must equal the bundled compiler
// engine (KotlinEngineVersion) — if the engine is bumped without
// the default, Validate would reject pins the engine can honour
// (or accept pins it cannot).
func TestKotlinEngineVersionMatchesDefault(t *testing.T) {
	if KotlinEngineVersion != utils.DefaultKtVersion {
		t.Fatalf("KotlinEngineVersion = %q, utils.DefaultKtVersion = %q, want them equal", KotlinEngineVersion, utils.DefaultKtVersion)
	}
}
