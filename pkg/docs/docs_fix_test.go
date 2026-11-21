package docs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Folded repros for the audit round-3 docs fixes. The fixture mirrors
// PropTest: comps[0] is a helper component ("Helper"), the primary
// component is "PropTest".

const fixCompsJSON = `[
  {"name":"Helper","type":"com.example.props.proptest.Helper","iconName":"","versionName":"1.0","author":"Test","helpString":"<p>Extension component for Helper.</p>","events":[],"methods":[],"blockProperties":[],"properties":[]},
  {"name":"PropTest","type":"com.example.props.proptest.PropTest","iconName":"","versionName":"1.0","author":"Test","helpString":"<p>Extension component for PropTest.</p>",
   "events":[{"name":"Done","description":"Fired when done.","params":[]}],
   "methods":[{"name":"SumAll","description":"Sums.","returnType":"number","params":[]}],
   "blockProperties":[{"name":"Text","type":"text","rw":"read-only","description":"A read/write text property.","defaultValue":"42"}],
   "properties":[{"name":"Text","editorType":"text","defaultValue":"42"}]}
]`

func genFixDocs(t *testing.T, compsJSON string) string {
	return genFixDocsPlatform(t, compsJSON, "appinventor")
}

func genFixDocsPlatform(t *testing.T, compsJSON string, platform string) string {
	doc, err := genFixDocsErr(t, compsJSON, platform)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	return doc
}

// genFixDocsErr is genFixDocsPlatform with the error returned instead
// of fatalled, for tests that assert Generate fails.
func genFixDocsErr(t *testing.T, compsJSON string, platform string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(compsJSON), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(raw, dir, platform); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(dir, "out", "documentation.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data), nil
}

func TestFix_HeaderUsesPrimaryComponent(t *testing.T) {
	doc := genFixDocs(t, fixCompsJSON)
	if strings.Contains(doc, "**Helper** extension") {
		t.Fatalf("header must not be titled after the helper component comps[0]:\n%s", doc[:400])
	}
	if !strings.Contains(doc, "**PropTest** extension") {
		t.Fatalf("header must name the primary component PropTest")
	}
	if !strings.Contains(doc, "## 🧩 PropTest Component Reference") {
		t.Fatalf("the primary component must get a heading like every other component")
	}
	if !strings.Contains(doc, "## 🧩 Helper Component Reference") {
		t.Fatalf("the helper component heading must still be present")
	}
}

func TestFix_DesignerSectionAndPropertyDetails(t *testing.T) {
	doc := genFixDocs(t, fixCompsJSON)
	if !strings.Contains(doc, "### Designer Properties") {
		t.Fatalf("Designer Properties section missing")
	}
	if !strings.Contains(doc, "blocks/appinventor/PropTest/Designer/Text.png") {
		t.Fatalf("Designer PNG link missing")
	}
	if !strings.Contains(doc, "- **Editor**: text") {
		t.Fatalf("Designer editor type missing")
	}
	// Properties entries carry type, read/write and default.
	for _, want := range []string{"- **Type**: (text)", "- **Read/Write**: read-only", "- **Default**: `42`"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("Properties entry missing %q", want)
		}
	}
}

func TestFix_NoFabricatedLinksOrGifs(t *testing.T) {
	doc := genFixDocs(t, fixCompsJSON)
	if strings.Contains(doc, "upload://") {
		t.Fatalf("docs must not contain Discourse upload:// GIF IDs")
	}
	if strings.Contains(doc, "github.com") || strings.Contains(doc, "raw/main") {
		t.Fatalf("docs must not contain the fabricated GitHub raw download URL")
	}
	// All four builder platforms are referenced.
	for _, p := range []string{"blocks/appinventor/PropTest/blocks.png", "blocks/kodular/PropTest/blocks.png", "blocks/niotron/PropTest/blocks.png", "blocks/androidbuilder/PropTest/blocks.png"} {
		if !strings.Contains(doc, p) {
			t.Fatalf("missing platform link %q", p)
		}
	}
}

func TestFix_HelperTagCollisionAcrossComponents(t *testing.T) {
	// Two components with different option lists under the same tag
	// must both be listed (the old enumMap[tag] overwrote one).
	comps := `[
	  {"name":"CompA","type":"com.x.pkg.CompA","versionName":"1.0","author":"Test","helpString":"<p>A.</p>","events":[],"methods":[{"name":"Pick","description":"d","returnType":"void","params":[{"name":"size","type":"com.x.SizeA","helper":{"type":"OPTION_LIST","data":{"key":"SizeA","tag":"Size","options":[{"name":"SMALL","deprecated":"false"},{"name":"BIG","deprecated":"false"}]}}}]}],"blockProperties":[],"properties":[]},
	  {"name":"CompB","type":"com.x.pkg.CompB","versionName":"1.0","author":"Test","helpString":"<p>B.</p>","events":[],"methods":[{"name":"Pick","description":"d","returnType":"void","params":[{"name":"size","type":"com.x.SizeB","helper":{"type":"OPTION_LIST","data":{"key":"SizeB","tag":"Size","options":[{"name":"TINY","deprecated":"false"},{"name":"HUGE","deprecated":"false"}]}}}]}],"blockProperties":[],"properties":[]}
	]`
	doc := genFixDocs(t, comps)
	for _, want := range []string{"`SMALL`", "`BIG`", "`TINY`", "`HUGE`"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("helper option %s missing (tag collision merged the two lists)", want)
		}
	}
}

func TestFix_MalformedEntriesDoNotPanic(t *testing.T) {
	comps := `[
	  {"name":"Comp","type":"com.x.pkg.Comp","versionName":"1.0","author":"Test","helpString":"<p>C.</p>",
	   "events":["not-a-map"],"methods":[42],"blockProperties":["nope"],"properties":[true]}
	]`
	doc := genFixDocs(t, comps)
	if !strings.Contains(doc, "**Comp** extension") {
		t.Fatalf("docs must still generate with malformed entries, got:\n%s", doc)
	}
}
