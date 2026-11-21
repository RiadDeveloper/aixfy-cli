package commands

import (
	"strings"
	"testing"

	pkgblocks "aixfy/pkg/blocks"
)

// P2 T6 8g (repro, must FAIL before the fix): a component whose class
// lives in the default package gets type ".DefaultPkg" — a leading
// dot, not a valid fully-qualified name — and the build still exits 0
// with an .aix named "-v1.0.aix". The build must fail fast instead.
func TestValidateComponentTypes(t *testing.T) {
	bad := []pkgblocks.ComponentMetadata{{Name: "DefaultPkg", Type: ".DefaultPkg"}}
	if err := validateComponentTypes(bad); err == nil {
		t.Fatalf("expected an error for type %q, got nil", bad[0].Type)
	} else if !strings.Contains(err.Error(), "package") {
		t.Fatalf("error should name the missing package, got: %v", err)
	}
	noDot := []pkgblocks.ComponentMetadata{{Name: "Foo", Type: "Foo"}}
	if err := validateComponentTypes(noDot); err == nil {
		t.Fatalf("expected an error for unqualified type %q, got nil", noDot[0].Type)
	}
	empty := []pkgblocks.ComponentMetadata{{Name: "Foo", Type: ""}}
	if err := validateComponentTypes(empty); err == nil {
		t.Fatalf("expected an error for empty type, got nil")
	}
	good := []pkgblocks.ComponentMetadata{
		{Name: "PropTest", Type: "com.example.props.proptest.PropTest"},
		{Name: "Inner", Type: "com.example.Outer$Inner"},
	}
	if err := validateComponentTypes(good); err != nil {
		t.Fatalf("valid types must pass, got: %v", err)
	}
}
