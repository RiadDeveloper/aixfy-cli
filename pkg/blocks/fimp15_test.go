package blocks

import "testing"

// FIMP-15: GenerateDesignerSVG returned "" for an unknown platform.
// It now falls back to the appinventor rendering.
func TestFIMP15_DesignerSVGUnknownPlatformFallsBack(t *testing.T) {
	for _, tc := range []struct {
		editorType string
		def        string
	}{
		{"text", "hello"},
		{"color", "0xFFFF0000"},
		{"boolean", "True"},
		{"choices", "one"},
	} {
		prop := &ComponentDesignerProperty{Name: "Prop", EditorType: tc.editorType, DefaultValue: tc.def}
		want := GenerateDesignerSVG("appinventor", prop)
		got := GenerateDesignerSVG("unknown-platform", prop)
		if got == "" {
			t.Fatalf("unknown platform returned empty SVG for editorType %q", tc.editorType)
		}
		if got != want {
			t.Fatalf("unknown platform SVG differs from appinventor for editorType %q", tc.editorType)
		}
	}
}
