package resolver

import (
	"testing"
)

// D-P2-15: resolveProperty treated an empty-value property as
// unresolved — an explicitly empty property is resolved (empty).

func TestEmptyPropertyResolvesEmpty(t *testing.T) {
	pi := NewPomInterpolator()
	pom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		Properties: PropertyMap{"empty": "", "four": "4.0"},
		Dependencies: []Dependency{
			{GroupID: "g", ArtifactID: "a", Version: "${empty}"},
			{GroupID: "g", ArtifactID: "b", Version: "1.0-${empty}"},
			{GroupID: "g", ArtifactID: "c", Version: "${empty:-2.0}"},
			{GroupID: "g", ArtifactID: "d", Version: "${four}"},
			{GroupID: "g", ArtifactID: "e", Version: "${missing}"},
			{GroupID: "g", ArtifactID: "f", Version: "${missing:-2.0}"},
		}}
	eff := pi.Interpolate(pom, nil, nil, "")
	deps := eff.Pom.Dependencies
	// An explicitly empty property resolves to empty, not to the
	// literal placeholder.
	if deps[0].Version != "" {
		t.Errorf("dep a version = %q, want empty", deps[0].Version)
	}
	if deps[1].Version != "1.0-" {
		t.Errorf("dep b version = %q, want \"1.0-\"", deps[1].Version)
	}
	// Under ${foo:-default} an empty value takes the default
	// (Maven ":-" means unset OR empty).
	if deps[2].Version != "2.0" {
		t.Errorf("dep c version = %q, want \"2.0\"", deps[2].Version)
	}
	// A non-empty property still resolves normally.
	if deps[3].Version != "4.0" {
		t.Errorf("dep d version = %q, want \"4.0\"", deps[3].Version)
	}
	// An absent property without a default stays literal, as before.
	if deps[4].Version != "${missing}" {
		t.Errorf("dep e version = %q, want \"${missing}\"", deps[4].Version)
	}
	if deps[5].Version != "2.0" {
		t.Errorf("dep f version = %q, want \"2.0\"", deps[5].Version)
	}
}

func TestEmptyEnvPropertyResolvesEmpty(t *testing.T) {
	t.Setenv("AIXFY_TEST_EMPTY_PROP", "")
	pi := NewPomInterpolator()
	pom := &Pom{GroupID: "g", ArtifactID: "app", Version: "1.0",
		Dependencies: []Dependency{
			{GroupID: "g", ArtifactID: "a", Version: "1.0-${env.AIXFY_TEST_EMPTY_PROP}"},
		}}
	eff := pi.Interpolate(pom, nil, nil, "")
	if eff.Pom.Dependencies[0].Version != "1.0-" {
		t.Errorf("version = %q, want \"1.0-\"", eff.Pom.Dependencies[0].Version)
	}
}
