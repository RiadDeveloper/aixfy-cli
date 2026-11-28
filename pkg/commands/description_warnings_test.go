package commands

import (
	"strings"
	"testing"
)

// Empty-description warning tests: the check is exercised through
// findUndescribed + descriptionWarningText (the pure decision —
// what the build prints), so every case asserts on the exact
// warning text, including the silent ones. The components.json
// fixtures are parsed with parseGuardComponents, the same parser
// the build uses on the fresh build's file.

func descTestComps(t *testing.T, doc string) []map[string]interface{} {
	t.Helper()
	comps, err := parseGuardComponents([]byte(doc), "components.json")
	if err != nil {
		t.Fatalf("parseGuardComponents(%s): %v", doc, err)
	}
	return comps
}

// one component, every kind described — the silent baseline.
const descAllDescribed = `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
	"helpString": "<p>A described component.</p>\n",
	"methods": [{"name": "DoThing", "description": "Does the thing."}],
	"events": [{"name": "Done", "description": "Fired when done."}],
	"blockProperties": [{"name": "Enabled", "description": "Whether it is on."}]}]`

// every kind undescribed, plus the component itself.
const descAllBlank = `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
	"helpString": "",
	"methods": [{"name": "DoThing", "description": ""}],
	"events": [{"name": "Done"}],
	"blockProperties": [{"name": "Enabled", "description": "   "}]}]`

func TestDescriptionsAllDescribedStaysSilent(t *testing.T) {
	items := findUndescribed(descTestComps(t, descAllDescribed))
	if len(items) != 0 {
		t.Fatalf("described component warned about %v", items)
	}
	if got := descriptionWarningText(items); got != "" {
		t.Fatalf("described component produced a warning:\n%s", got)
	}
}

func TestDescriptionsBlankNamesEveryKind(t *testing.T) {
	items := findUndescribed(descTestComps(t, descAllBlank))
	if len(items) != 4 {
		t.Fatalf("want 4 undescribed items, got %v", items)
	}
	want := []undescribedItem{
		{Component: "Desc", Kind: "component"},
		{Component: "Desc", Name: "DoThing", Kind: "method"},
		{Component: "Desc", Name: "Done", Kind: "event"},
		{Component: "Desc", Name: "Enabled", Kind: "property"},
	}
	for i, w := range want {
		if items[i] != w {
			t.Fatalf("item %d: want %+v, got %+v", i, w, items[i])
		}
	}
	got := descriptionWarningText(items)
	if !strings.Contains(got, "MISSING DESCRIPTIONS: 4 blocks/components have no description") {
		t.Fatalf("heading wrong:\n%s", got)
	}
	for _, line := range []string{
		"  - Desc (component)",
		"  - Desc.DoThing (method)",
		"  - Desc.Done (event)",
		"  - Desc.Enabled (property)",
	} {
		if !strings.Contains(got, line) {
			t.Fatalf("warning is missing line %q:\n%s", line, got)
		}
	}
	if !strings.Contains(got, `Add description="..." to the annotation`) {
		t.Fatalf("warning names no fix:\n%s", got)
	}
}

func TestDescriptionsSingleItemSingularHeading(t *testing.T) {
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p>Described.</p>\n",
		"methods": [{"name": "DoThing", "description": ""}],
		"events": [], "blockProperties": []}]`
	got := descriptionWarningText(findUndescribed(descTestComps(t, doc)))
	if !strings.HasPrefix(got, "MISSING DESCRIPTIONS: 1 block/component has no description") {
		t.Fatalf("singular heading wrong:\n%s", got)
	}
	if !strings.HasSuffix(got, "  - Desc.DoThing (method)") {
		t.Fatalf("single item line wrong:\n%s", got)
	}
}

func TestDescriptionsWhitespaceOnlyWarns(t *testing.T) {
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p>Described.</p>\n",
		"methods": [{"name": "DoThing", "description": "  \n\t "}],
		"events": [], "blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Name != "DoThing" {
		t.Fatalf("whitespace-only description did not warn: %v", items)
	}
}

func TestDescriptionsComponentHelpStringBlankWarns(t *testing.T) {
	// helpString "" means both the @DesignerComponent description
	// and designerHelpDescription are empty.
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "",
		"methods": [{"name": "DoThing", "description": "Does the thing."}],
		"events": [], "blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Kind != "component" {
		t.Fatalf("blank component helpString did not warn: %v", items)
	}
}

func TestDescriptionsComponentHelpStringHtmlOnlyWarns(t *testing.T) {
	// helpString that is only markup renders to nothing.
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p></p>\n",
		"methods": [], "events": [], "blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Kind != "component" {
		t.Fatalf("markup-only component helpString did not warn: %v", items)
	}
}

func TestDescriptionsComponentDescriptionKeyWinsOverHelpString(t *testing.T) {
	// A "description" key, when present, decides the component on
	// its own: help text but no description still warns, because
	// the palette tooltip is empty.
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"description": "",
		"helpString": "<p>Plenty of help text.</p>\n",
		"methods": [], "events": [], "blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Kind != "component" {
		t.Fatalf("blank component description with help text did not warn: %v", items)
	}
	doc = `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"description": "Described.",
		"helpString": "",
		"methods": [], "events": [], "blockProperties": []}]`
	if items := findUndescribed(descTestComps(t, doc)); len(items) != 0 {
		t.Fatalf("described component warned: %v", items)
	}
}

func TestDescriptionsParamOnlyJavadocWarns(t *testing.T) {
	// A Javadoc that is only block tags renders to nothing under
	// MIT's toPlainDescription, so the Designer shows the
	// placeholder — the warning must fire even though the raw
	// description is non-blank.
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p>Described.</p>\n",
		"methods": [{"name": "DoThing", "description": "@param text the text\n@param flag the flag"}],
		"events": [{"name": "Done", "description": "Fired when done. @param x the x"}],
		"blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Name != "DoThing" {
		t.Fatalf("@param-only description did not warn (or warned wrongly): %v", items)
	}
}

func TestDescriptionsLinkOnlyDescriptionStaysSilent(t *testing.T) {
	// "{@link Foo}" renders to "Foo" — real help text, no warning.
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p>Described.</p>\n",
		"methods": [{"name": "DoThing", "description": "See {@link Foo} for details."}],
		"events": [], "blockProperties": []}]`
	if items := findUndescribed(descTestComps(t, doc)); len(items) != 0 {
		t.Fatalf("{@link} description warned: %v", items)
	}
}

func TestDescriptionsOrderingAcrossComponents(t *testing.T) {
	doc := `[{"type": "com.example.desc.Bee", "name": "Bee", "version": "1",
		"helpString": "<p>Bee.</p>\n",
		"methods": [{"name": "Zed", "description": ""}, {"name": "Alpha", "description": ""}],
		"events": [], "blockProperties": []},
		{"type": "com.example.desc.Ay", "name": "Ay", "version": "1",
		"helpString": "",
		"methods": [], "events": [], "blockProperties": []}]`
	got := descriptionWarningText(findUndescribed(descTestComps(t, doc)))
	// Components in file order (Bee first), blocks sorted by name
	// within their kind.
	beeAlpha := strings.Index(got, "Bee.Alpha (method)")
	beeZed := strings.Index(got, "Bee.Zed (method)")
	ay := strings.Index(got, "Ay (component)")
	if beeAlpha < 0 || beeZed < 0 || ay < 0 || !(beeAlpha < beeZed && beeZed < ay) {
		t.Fatalf("ordering wrong:\n%s", got)
	}
}

func TestDescriptionsNameFallsBackToType(t *testing.T) {
	doc := `[{"type": "com.example.desc.Desc", "version": "1",
		"helpString": "",
		"methods": [{"name": "DoThing", "description": ""}],
		"events": [], "blockProperties": []}]`
	got := descriptionWarningText(findUndescribed(descTestComps(t, doc)))
	if !strings.Contains(got, "  - Desc (component)") || !strings.Contains(got, "  - Desc.DoThing (method)") {
		t.Fatalf("type fallback name wrong:\n%s", got)
	}
}

func TestDescriptionsNonStringDescriptionWarns(t *testing.T) {
	doc := `[{"type": "com.example.desc.Desc", "name": "Desc", "version": "1",
		"helpString": "<p>Described.</p>\n",
		"methods": [{"name": "DoThing", "description": 42}],
		"events": [], "blockProperties": []}]`
	items := findUndescribed(descTestComps(t, doc))
	if len(items) != 1 || items[0].Name != "DoThing" {
		t.Fatalf("non-string description did not warn: %v", items)
	}
}

func TestPlainDescription(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Does the thing.", "Does the thing."},
		{"", ""},
		{"   ", ""},
		{"Does the thing. @param text the text", "Does the thing."},
		{"@param text the text", ""},
		{"See {@link Foo} for details.", "See Foo for details."},
		{"See {@link com.example.Foo#bar} for details.", "See bar for details."},
		{"See {@link Form} here.", "See Screen here."},
		{"Use {@code code} here.", "Use code here."},
		{"Text {:.logic.block} more.", "Text  more."},
		{`Escaped \@param stays.`, `Escaped @param stays.`},
		{"mail@example.com is here.", "mail"},
		{"[Click](#section) now.", "Click now."},
		{"  Padded.  ", "Padded."},
	}
	for _, c := range cases {
		if got := plainDescription(c.in); got != c.want {
			t.Errorf("plainDescription(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
