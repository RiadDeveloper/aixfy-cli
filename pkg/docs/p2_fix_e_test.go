package docs

// P2 fix-E repro tests (2026-11-21, T4 docs):
// 2e — Generate returns nil when components.json is missing: a silent
//      success with no docs. It must fail loudly.
// 2a — methods/events/designer numbering uses raw idx+1, so a skipped
//      malformed entry leaves a gap (properties already use a running
//      counter). Numbering must be gapless.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_DocsMissingComponentsJSONFails(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(raw, 0755); err != nil {
		t.Fatal(err)
	}
	// No components.json at all.
	if err := Generate(raw, dir); err == nil {
		t.Fatalf("Generate with no components.json must fail loudly, not return nil (silent success with no docs)")
	}
}

const fixENumberingJSON = `[
  {"name":"Comp","type":"com.x.Comp","iconName":"","versionName":"1.0","author":"Test","helpString":"<p>Test.</p>",
   "events":[{"name":"First","description":"1.","params":[]}, "bogus", {"name":"Third","description":"3.","params":[]}],
   "methods":[{"name":"Alpha","description":"a.","returnType":"void","params":[]}, 42, {"name":"Gamma","description":"g.","returnType":"void","params":[]}],
   "blockProperties":[],
   "properties":["junk", {"name":"Text","editorType":"text","defaultValue":"42"}]}
]`

func TestFixE_DocsNumberingGapless(t *testing.T) {
	doc := genFixDocs(t, fixENumberingJSON)
	// Methods: Alpha then Gamma — Gamma must be "2.", not "3.".
	if !strings.Contains(doc, "#### 2. Gamma") {
		t.Fatalf("methods must number gaplessly (Gamma should be 2.):\n%s", doc)
	}
	if strings.Contains(doc, "#### 3. Gamma") {
		t.Fatalf("methods must not leave a gap for the skipped malformed entry:\n%s", doc)
	}
	// Events: First then Third — Third must be "2.".
	if !strings.Contains(doc, "#### 2. Third") {
		t.Fatalf("events must number gaplessly (Third should be 2.):\n%s", doc)
	}
	if strings.Contains(doc, "#### 3. Third") {
		t.Fatalf("events must not leave a gap for the skipped malformed entry:\n%s", doc)
	}
	// Designer properties: the junk entry is skipped, Text must be "1.".
	if !strings.Contains(doc, "#### 1. Text") {
		t.Fatalf("designer properties must number gaplessly (Text should be 1.):\n%s", doc)
	}
}
