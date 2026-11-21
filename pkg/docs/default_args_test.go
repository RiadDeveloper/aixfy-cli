package docs

import (
	"strings"
	"testing"
)

// Method parameter defaults (from aixfy.yml `default_args:`, or from
// @DefaultValue in the source) show next to the parameter in
// documentation.md, like properties show theirs.
func TestMethodParamDefaultShown(t *testing.T) {
	compsJSON := `[
  {"name":"PropTest","type":"com.example.props.proptest.PropTest","iconName":"","versionName":"1.0","author":"Test","helpString":"<p>Test.</p>",
   "methods":[
     {"name":"TriggerEvent","description":"Fires.","params":[{"name":"message","type":"text","defaultValue":"Hello","defaultValueType":"text"}]},
     {"name":"SetCount","description":"Sets.","params":[{"name":"count","type":"number","defaultValue":"42","defaultValueType":"number"}]},
     {"name":"NoDefault","description":"Plain.","params":[{"name":"x","type":"text"}]}
   ],
   "events":[],"blockProperties":[],"properties":[]}
]`
	doc := genFixDocs(t, compsJSON)
	if !strings.Contains(doc, "`message` (text), default: `Hello`") {
		t.Fatalf("text default missing from docs:\n%s", doc)
	}
	if !strings.Contains(doc, "`count` (number), default: `42`") {
		t.Fatalf("number default missing from docs:\n%s", doc)
	}
	if strings.Contains(doc, "`x` (text), default:") {
		t.Fatalf("parameter without a default must not show one:\n%s", doc)
	}
}
