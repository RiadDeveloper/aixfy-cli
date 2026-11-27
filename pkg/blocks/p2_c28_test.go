package blocks

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

// C-P2-28: block SVG escaping — some interpolation sites rendered
// values raw while others escaped them with html.EscapeString.

// assertSVGTextEscaped checks that raw (with XML-special characters)
// never appears literally in the SVG, that each special character
// is escaped, and that the SVG is well-formed XML.
func assertSVGTextEscaped(t *testing.T, what, svg, raw string) {
	t.Helper()
	if strings.Contains(svg, raw) {
		t.Fatalf("%s: raw value %q leaked into the SVG: %s", what, raw, svg)
	}
	for _, esc := range []string{"&lt;", "&gt;", "&amp;", "&#34;", "&#39;"} {
		if !strings.Contains(svg, esc) {
			t.Fatalf("%s: SVG is missing escaped %s: %s", what, esc, svg)
		}
	}
	dec := xml.NewDecoder(strings.NewReader(svg))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s: SVG is not well-formed XML: %v\n%s", what, err, svg)
		}
	}
}

func TestP2C28_EventSVGEscapesNames(t *testing.T) {
	nasty := `A<B>&"C'D`
	svg := GenerateEventSVG("appinventor", nasty, &ComponentEvent{
		Name:   nasty,
		Params: []MethodParam{{Name: nasty}},
	})
	assertSVGTextEscaped(t, "event SVG", svg, nasty)
}

func TestP2C28_MethodSVGEscapesNamesAndDefaults(t *testing.T) {
	nasty := `A<B>&"C'D`
	svg := GenerateMethodSVG("appinventor", nasty, &ComponentMethod{
		Name:       nasty,
		ReturnType: "text",
		Params:     []MethodParam{{Name: nasty, Type: "text", DefaultValue: nasty}},
	}, false)
	assertSVGTextEscaped(t, "method SVG", svg, nasty)
	// Without a return type and without params, the header alone
	// must still be escaped.
	svg2 := GenerateMethodSVG("appinventor", nasty, &ComponentMethod{Name: nasty}, false)
	assertSVGTextEscaped(t, "method SVG (no params)", svg2, nasty)
}

func TestP2C28_GetterSetterSVGEscapeNames(t *testing.T) {
	nasty := `A<B>&"C'D`
	assertSVGTextEscaped(t, "getter SVG",
		GenerateGetterSVG("appinventor", nasty, &ComponentProperty{Name: nasty}), nasty)
	assertSVGTextEscaped(t, "setter SVG",
		GenerateSetterSVG("appinventor", nasty, &ComponentProperty{Name: nasty, Type: "text"}, nil, false), nasty)
}

func TestP2C28_DesignerSVGEscapesNameAndDefault(t *testing.T) {
	nasty := `A<B>&"C'D`
	for _, platform := range []string{"appinventor", "kodular", "niotron", "androidbuilder"} {
		svg := GenerateDesignerSVG(platform, &ComponentDesignerProperty{
			Name: nasty, EditorType: "text", DefaultValue: nasty,
		})
		assertSVGTextEscaped(t, "designer SVG ("+platform+")", svg, nasty)
	}
}

func TestP2C28_HelperSVGEscapesTagAndDefault(t *testing.T) {
	nasty := `A<B>&"C'D`
	assertSVGTextEscaped(t, "helper SVG",
		GenerateHelperSVG("appinventor", nasty, nasty), nasty)
}

func TestP2C28_HelperColorEscapesValue(t *testing.T) {
	nasty := `re"d<x`
	svg := drawHelperColor(0, 0, 40, "appinventor", nasty)
	if strings.Contains(svg, nasty) {
		t.Fatalf("raw colour %q leaked into the SVG: %s", nasty, svg)
	}
	if !strings.Contains(svg, "&#34;") || !strings.Contains(svg, "&lt;") {
		t.Fatalf("colour was not escaped in the SVG: %s", svg)
	}
}
