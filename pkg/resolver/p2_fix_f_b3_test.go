package resolver

// P2 fix-F repro tests (2026-11-21, T5 B3): interpolateVersionPass
// found the FIRST "}" so a nested placeholder "${a${b}}" was parsed
// as the property name "a${b" and resolution errored. The version
// path must resolve innermost-first like PomInterpolator already
// does (brace-counting + inner name resolved before lookup).

import (
	"testing"
)

func TestFixF_VersionNestedPlaceholder(t *testing.T) {
	ar := &ArtifactResolver{alreadyResolved: make(map[string]bool)}
	pom := &Pom{Properties: PropertyMap{"b": "foo", "afoo": "1.2.3"}}
	got, err := ar.interpolateVersion("${a${b}}", pom, nil)
	if err != nil {
		t.Fatalf("nested ${a${b}} must resolve, got error: %v", err)
	}
	if got != "1.2.3" {
		t.Fatalf("nested ${a${b}} must resolve to 1.2.3, got %q", got)
	}
}

func TestFixF_VersionNestedPlaceholderWithDefault(t *testing.T) {
	ar := &ArtifactResolver{alreadyResolved: make(map[string]bool)}
	pom := &Pom{Properties: PropertyMap{"b": "foo", "afoo": "1.2.3"}}
	// The inner name resolves first; the default only applies when
	// the composed name is absent.
	got, err := ar.interpolateVersion("${a${b}:-9.9}", pom, nil)
	if err != nil {
		t.Fatalf("nested ${a${b}:-9.9} must resolve, got error: %v", err)
	}
	if got != "1.2.3" {
		t.Fatalf("nested ${a${b}:-9.9} must resolve to 1.2.3, got %q", got)
	}
	got, err = ar.interpolateVersion("${x${b}:-9.9}", pom, nil)
	if err != nil {
		t.Fatalf("nested ${x${b}:-9.9} must fall back to the default, got error: %v", err)
	}
	if got != "9.9" {
		t.Fatalf("nested ${x${b}:-9.9} must resolve to 9.9, got %q", got)
	}
}

func TestFixF_VersionNestedPlaceholderUnresolvableStillErrors(t *testing.T) {
	ar := &ArtifactResolver{alreadyResolved: make(map[string]bool)}
	pom := &Pom{Properties: PropertyMap{}}
	if _, err := ar.interpolateVersion("${a${missing}}", pom, nil); err == nil {
		t.Fatalf("a nested placeholder whose inner name cannot resolve must still error")
	}
}
