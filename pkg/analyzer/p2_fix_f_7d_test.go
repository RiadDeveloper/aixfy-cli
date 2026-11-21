package analyzer

// P2 fix-F repro tests (2026-11-21, T5 7d):
// PropertyAlignmentRule only validated boolean defaults, so a
// numeric property with a non-numeric default ("abc" for an
// integer) passed silently and the Designer showed a broken
// default. Numeric types must be validated the same way (via
// strconv.ParseFloat); text/list/component/color defaults are
// left alone.

import (
	"testing"

	"aixfy/pkg/blocks"
	"aixfy/pkg/services"
)

func fixF7dDiags(t *testing.T, typ, def string) []Diagnostic {
	t.Helper()
	fs := &services.FileService{Cwd: t.TempDir()}
	return (&PropertyAlignmentRule{}).Check(fs, nil,
		[]blocks.ComponentMetadata{{Name: "Comp", BlockProperties: []blocks.ComponentProperty{{Name: "Count", Type: typ, DefaultValue: def}}}}, nil)
}

func TestFixF_NumericDefaultValidated(t *testing.T) {
	for _, typ := range []string{"number", "integer", "int", "long", "float", "double", "short", "byte"} {
		if diags := fixF7dDiags(t, typ, "abc"); len(diags) != 1 {
			t.Fatalf("type %q with default 'abc' must warn once, got %+v", typ, diags)
		}
		if diags := fixF7dDiags(t, typ, "1.5"); len(diags) != 0 {
			t.Fatalf("type %q with default '1.5' must pass, got %+v", typ, diags)
		}
	}
	// Non-numeric types are untouched by this check.
	if diags := fixF7dDiags(t, "text", "abc"); len(diags) != 0 {
		t.Fatalf("type text with default 'abc' must pass, got %+v", diags)
	}
	// The boolean check still works.
	if diags := fixF7dDiags(t, "boolean", "yes"); len(diags) != 1 {
		t.Fatalf("type boolean with default 'yes' must warn once, got %+v", diags)
	}
	if diags := fixF7dDiags(t, "boolean", "true"); len(diags) != 0 {
		t.Fatalf("type boolean with default 'true' must pass, got %+v", diags)
	}
}
