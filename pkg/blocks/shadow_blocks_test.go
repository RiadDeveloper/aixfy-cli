package blocks

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// shadow_blocks: with the flag off, a parameter with no helper and
// no default draws nothing in its socket (the historical output);
// with it on, the socket gets the parameter's default when it has
// one, else a type-based placeholder — text "text", number 0,
// boolean true, color swatch, empty list/dictionary makers.
func shadowTestMethod() *ComponentMethod {
	return &ComponentMethod{
		Name: "DoThing",
		Params: []MethodParam{
			{Name: "message", Type: "text"},
			{Name: "count", Type: "number"},
			{Name: "flag", Type: "boolean"},
			{Name: "tint", Type: "color"},
			{Name: "items", Type: "list"},
			{Name: "greeting", Type: "text", DefaultValue: "Hello"},
		},
	}
}

func TestShadowBlocksMethodSVG(t *testing.T) {
	m := shadowTestMethod()
	off := GenerateMethodSVG("appinventor", "Comp", m, false)
	on := GenerateMethodSVG("appinventor", "Comp", m, true)

	// The parameter WITH a default draws it either way.
	for _, svg := range []string{off, on} {
		if !strings.Contains(svg, ">Hello</text>") {
			t.Fatalf("the default value 'Hello' must draw with the flag on and off, got:\n%s", svg)
		}
	}
	// Off: no placeholders at all.
	for _, marker := range []string{">text</text>", `fill="black">0</tspan>`, `fill="black">true</tspan>`, `y="4.5" height="16" width="25"`, "create empty list"} {
		if strings.Contains(off, marker) {
			t.Fatalf("flag off: placeholder %q must not be drawn, got:\n%s", marker, off)
		}
	}
	// On: every type-based placeholder is there.
	for _, marker := range []string{">text</text>", `fill="black">0</tspan>`, `fill="black">true</tspan>`, `y="4.5" height="16" width="25"`, "create empty list"} {
		if !strings.Contains(on, marker) {
			t.Fatalf("flag on: placeholder %q must be drawn, got:\n%s", marker, on)
		}
	}
}

func TestShadowBlocksSetterSVG(t *testing.T) {
	props := []*ComponentProperty{
		{Name: "Text", Type: "text", RW: "read-write"},
		{Name: "Count", Type: "number", RW: "read-write"},
		{Name: "Enabled", Type: "boolean", RW: "read-write"},
		{Name: "Tint", Type: "color", RW: "read-write"},
	}
	for _, prop := range props {
		off := GenerateSetterSVG("appinventor", "Comp", prop, nil, false)
		on := GenerateSetterSVG("appinventor", "Comp", prop, nil, true)
		var want string
		switch prop.Type {
		case "text":
			want = ">text</text>"
		case "number":
			want = `fill="black">0</tspan>`
		case "boolean":
			want = `fill="black">true</tspan>`
		case "color":
			want = `y="4.5" height="16" width="25"`
		}
		if strings.Contains(off, want) {
			t.Fatalf("flag off: setter %q must not draw placeholder %q, got:\n%s", prop.Name, want, off)
		}
		if !strings.Contains(on, want) {
			t.Fatalf("flag on: setter %q must draw placeholder %q, got:\n%s", prop.Name, want, on)
		}
	}
}

// End to end: the generated PNGs differ with the flag on, decode
// cleanly, and the flag-off run is byte-identical across runs.
func TestShadowBlocksImages(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	j := `[{"name":"Comp","type":"com.x.Comp","iconName":"","events":[],"methods":[{"name":"DoThing","description":"x","params":[{"name":"message","type":"text"},{"name":"count","type":"number"},{"name":"flag","type":"boolean"}]}],"blockProperties":[],"properties":[]}]`
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(j), 0644); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(dir, "out", "blocks", "appinventor", "Comp", "Method", "DoThing.png")
	readPNG := func() []byte {
		t.Helper()
		b, err := os.ReadFile(pngPath)
		if err != nil {
			t.Fatalf("DoThing.png missing: %v", err)
		}
		if _, err := png.Decode(bytes.NewReader(b)); err != nil {
			t.Fatalf("DoThing.png must decode: %v", err)
		}
		return b
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
		t.Fatal(err)
	}
	off1 := readPNG()
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, true); err != nil {
		t.Fatal(err)
	}
	on := readPNG()
	if bytes.Equal(off1, on) {
		t.Fatal("the shadow PNG must differ from the flag-off PNG")
	}
	if err := GenerateBlocksImages(filepath.Join(raw, "components.json"), dir, false); err != nil {
		t.Fatal(err)
	}
	off2 := readPNG()
	if !bytes.Equal(off1, off2) {
		t.Fatal("two flag-off runs must be byte-identical")
	}
}

// FIMP-13: a text default that merely starts with "#" (e.g.
// "#hashtag") must render as text, not as a colour swatch. A real
// hex default ("#FF0000", "#FF000080") on an unmarked param still
// gets its swatch.
func TestShadowBlocksHashDefaultIsNotColor(t *testing.T) {
	const swatch = `y="4.5" height="16" width="25"`

	// Method: text param, default "#hashtag", shadow on.
	m := &ComponentMethod{Name: "Tag", Params: []MethodParam{{Name: "tag", Type: "text", DefaultValue: "#hashtag"}}}
	svg := GenerateMethodSVG("appinventor", "Comp", m, true)
	if strings.Contains(svg, swatch) {
		t.Fatalf("text default '#hashtag' must not draw a colour swatch:\n%s", svg)
	}
	if !strings.Contains(svg, ">#hashtag</text>") {
		t.Fatalf("text default '#hashtag' must draw as text:\n%s", svg)
	}

	// Method: real hex defaults keep the swatch.
	for _, hex := range []string{"#FF0000", "#FF000080"} {
		m := &ComponentMethod{Name: "Tint", Params: []MethodParam{{Name: "tint", Type: "text", DefaultValue: hex}}}
		svg := GenerateMethodSVG("appinventor", "Comp", m, true)
		if !strings.Contains(svg, swatch) {
			t.Fatalf("hex default %q must still draw a colour swatch:\n%s", hex, svg)
		}
	}

	// Setter: text property, default "#hashtag", shadow on.
	prop := &ComponentProperty{Name: "Tag", Type: "text", RW: "read-write", DefaultValue: "#hashtag"}
	svg = GenerateSetterSVG("appinventor", "Comp", prop, nil, true)
	if strings.Contains(svg, swatch) {
		t.Fatalf("setter text default '#hashtag' must not draw a colour swatch:\n%s", svg)
	}
	if !strings.Contains(svg, ">#hashtag</text>") {
		t.Fatalf("setter text default '#hashtag' must draw as text:\n%s", svg)
	}

	// Setter: real hex default keeps the swatch.
	prop = &ComponentProperty{Name: "Tint", Type: "text", RW: "read-write", DefaultValue: "#FF0000"}
	svg = GenerateSetterSVG("appinventor", "Comp", prop, nil, true)
	if !strings.Contains(svg, swatch) {
		t.Fatalf("setter hex default '#FF0000' must still draw a colour swatch:\n%s", svg)
	}
}

// FIMP-14: a shadow-on setter of an unrecognised type must fall back
// to the choices helper, like the method does — not render an empty
// socket. The marker is the choices helper's empty-name dropdown.
func TestShadowBlocksSetterUnknownTypeFallback(t *testing.T) {
	const choices = `<tspan dx="0" fill="black"></tspan><tspan dx="0" fill="#38855e"> ▾</tspan>`

	prop := &ComponentProperty{Name: "Thing", Type: "widget", RW: "read-write", DefaultValue: "x"}
	svg := GenerateSetterSVG("appinventor", "Comp", prop, nil, true)
	if !strings.Contains(svg, choices) {
		t.Fatalf("shadow-on setter of unknown type 'widget' must draw the fallback choices helper:\n%s", svg)
	}

	// The method renders the same fallback for the same shape.
	m := &ComponentMethod{Name: "Set", Params: []MethodParam{{Name: "thing", Type: "widget", DefaultValue: "x"}}}
	msvg := GenerateMethodSVG("appinventor", "Comp", m, true)
	if !strings.Contains(msvg, choices) {
		t.Fatalf("method of unknown type 'widget' must draw the fallback choices helper:\n%s", msvg)
	}
}
