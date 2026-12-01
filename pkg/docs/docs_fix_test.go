package docs

import (
	"os"
	"path/filepath"
	"runtime"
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

// C-P2-5: an unwritable output directory must fail loudly naming
// the directory (the MkdirAll error used to be ignored), and the
// docs file must be written atomically (temp file + rename), never
// half-written.
func TestFix_DocsMkdirErrorNamesOutputDir(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	comps := `[{"name":"PropTest","type":"com.example.props.proptest.PropTest","versionName":"1.0","author":"Test","helpString":"<p>P.</p>","events":[],"methods":[],"blockProperties":[],"properties":[]}]`
	if err := os.WriteFile(filepath.Join(raw, "components.json"), []byte(comps), 0644); err != nil {
		t.Fatal(err)
	}
	// Block the output directory: a regular file where out/ goes.
	if err := os.WriteFile(filepath.Join(dir, "out"), []byte("not a dir"), 0644); err != nil {
		t.Fatal(err)
	}
	err := Generate(raw, dir, "appinventor")
	if err == nil {
		t.Fatal("Generate with a blocked output directory must fail")
	}
	if !strings.Contains(err.Error(), "output directory") {
		t.Fatalf("error must name the output directory, got: %v", err)
	}
}

func TestFix_DocsWriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "documentation.md")
	if err := writeFileAtomic(path, []byte("hello")); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "hello" {
		t.Fatalf("content = %q, err %v", data, err)
	}
	// Windows has no Unix permission bits: a file's mode always
	// reads back 0666 there, so the mode assertion only runs on
	// Unix. The content checks above and below run everywhere.
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0644 {
			t.Fatalf("mode = %v, err %v", st.Mode(), err)
		}
	}
	if err := writeFileAtomic(path, []byte("hello2")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "hello2" {
		t.Fatalf("overwrite content = %q", data)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".documentation-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// FIMP-12: two enums with the same simple-name tag in DIFFERENT
// packages on the SAME component must both be listed. The old
// comp+tag key overwrote one list with the other; the key is now
// comp + enum class + tag.
func TestFix_HelperTagCollisionSameComponent(t *testing.T) {
	comps := `[
	  {"name":"Comp","type":"com.x.pkg.Comp","versionName":"1.0","author":"Test","helpString":"<p>C.</p>","events":[],"methods":[
	    {"name":"PickA","description":"d","returnType":"void","params":[{"name":"size","type":"com.x.SizeA","helper":{"type":"OPTION_LIST","data":{"className":"com.x.pkg.SizeA","key":"SizeA","tag":"Size","options":[{"name":"SMALL","deprecated":"false"},{"name":"BIG","deprecated":"false"}]}}}]},
	    {"name":"PickB","description":"d","returnType":"void","params":[{"name":"size","type":"com.y.SizeB","helper":{"type":"OPTION_LIST","data":{"className":"com.y.other.SizeB","key":"SizeB","tag":"Size","options":[{"name":"TINY","deprecated":"false"},{"name":"HUGE","deprecated":"false"}]}}}]}
	  ],"blockProperties":[],"properties":[]}
	]`
	doc := genFixDocs(t, comps)
	for _, want := range []string{"`SMALL`", "`BIG`", "`TINY`", "`HUGE`"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("helper option %s missing (same-tag enums in different packages merged into one list)", want)
		}
	}
}

// FIMP-12: same-named params in different methods of one component
// must keep their own filter lists. The old comp+paramName key
// overwrote one filter with the other.
func TestFix_ParamFilterCollisionSameParamName(t *testing.T) {
	comps := `[
	  {"name":"Comp","type":"com.x.pkg.Comp","versionName":"1.0","author":"Test","helpString":"<p>C.</p>","events":[],"methods":[
	    {"name":"SetA","description":"d","returnType":"void","params":[{"name":"value","type":"text","helper":{"type":"ASSET","data":{"filter":["text"]}}}]},
	    {"name":"SetB","description":"d","returnType":"void","params":[{"name":"value","type":"number","helper":{"type":"ASSET","data":{"filter":["number","boolean"]}}}]}
	  ],"blockProperties":[],"properties":[]}
	]`
	doc := genFixDocs(t, comps)
	if n := strings.Count(doc, "Acceptable types for parameter `value`."); n != 2 {
		t.Fatalf("want 2 filter sections for parameter `value` (one per method), got %d", n)
	}
	for _, want := range []string{"`text`", "`number`", "`boolean`"} {
		if !strings.Contains(doc, want) {
			t.Fatalf("filter type %s missing (same-named params merged into one filter list)", want)
		}
	}
}
