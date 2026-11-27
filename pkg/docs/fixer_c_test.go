package docs

import (
	"strings"
	"testing"
)

// Tests for the round-3 P2 Auditor C docs fixes (C9/C10/C23).

// C9: an @Options property must show the option-list type, not the
// raw String type — as the method/event loops already do.
func TestFix_OptionsPropertyShowsOptionListType(t *testing.T) {
	comps := `[
	  {"name":"PropTest","type":"com.example.props.proptest.PropTest","versionName":"1.0","author":"Test","helpString":"<p>P.</p>",
	   "events":[],"methods":[],
	   "blockProperties":[{"name":"Mode","type":"java.lang.String","rw":"read-write","description":"Pick a mode.","helper":{"type":"OPTION_LIST","data":{"key":"ModeChoice","tag":"ModeChoice","options":[{"name":"FAST","deprecated":"false"},{"name":"SLOW","deprecated":"false"}]}}}],
	   "properties":[]}
	]`
	doc := genFixDocs(t, comps)
	if !strings.Contains(doc, "- **Type**: (ModeChoice (Option List))") {
		t.Fatalf("property type must be the option-list type, got:\n%s", doc)
	}
	if strings.Contains(doc, "- **Type**: (java.lang.String)") {
		t.Fatalf("property must not show the raw String type:\n%s", doc)
	}
}

// C10: docs must not fail entirely when the FIRST component's type
// is malformed — scan for the first well-formed type instead; and
// when NO component has a well-formed type, fall back to comps[0].
func TestFix_MalformedFirstComponentType(t *testing.T) {
	comps := `[
	  {"name":"Helper","type":"NoDotHere","versionName":"1.0","author":"Test","helpString":"<p>H.</p>","events":[],"methods":[],"blockProperties":[],"properties":[]},
	  {"name":"PropTest","type":"com.example.props.proptest.PropTest","versionName":"1.0","author":"Test","helpString":"<p>P.</p>","events":[],"methods":[],"blockProperties":[],"properties":[]}
	]`
	doc := genFixDocs(t, comps)
	if !strings.Contains(doc, "**PropTest** extension") {
		t.Fatalf("docs must use the first well-formed type's component as primary, got:\n%s", doc)
	}

	noneWellFormed := `[
	  {"name":"Only","type":"NoDotHere","versionName":"1.0","author":"Test","helpString":"<p>O.</p>","events":[],"methods":[],"blockProperties":[],"properties":[]}
	]`
	doc = genFixDocs(t, noneWellFormed)
	if !strings.Contains(doc, "**Only** extension") {
		t.Fatalf("docs must fall back to comps[0] when no type is well-formed, got:\n%s", doc)
	}
}

// C23: a read-write property links BOTH the getter and the setter
// images; read-only links only the getter, write-only only the
// setter.
func TestFix_ReadWritePropertyLinksBothBlocks(t *testing.T) {
	comps := `[
	  {"name":"PropTest","type":"com.example.props.proptest.PropTest","versionName":"1.0","author":"Test","helpString":"<p>P.</p>",
	   "events":[],"methods":[],
	   "blockProperties":[
	     {"name":"Both","type":"text","rw":"read-write","description":"rw."},
	     {"name":"ReadOnly","type":"text","rw":"read-only","description":"ro."},
	     {"name":"WriteOnly","type":"text","rw":"write-only","description":"wo."}
	   ],
	   "properties":[]}
	]`
	doc := genFixDocs(t, comps)
	for _, want := range []string{
		"blocks/appinventor/PropTest/Getter/Both.png",
		"blocks/appinventor/PropTest/Setter/Both.png",
		"blocks/appinventor/PropTest/Getter/ReadOnly.png",
		"blocks/appinventor/PropTest/Setter/WriteOnly.png",
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("missing block image link %q:\n%s", want, doc)
		}
	}
	if strings.Contains(doc, "blocks/appinventor/PropTest/Setter/ReadOnly.png") {
		t.Fatalf("read-only property must not link a setter image:\n%s", doc)
	}
	if strings.Contains(doc, "blocks/appinventor/PropTest/Getter/WriteOnly.png") {
		t.Fatalf("write-only property must not link a getter image:\n%s", doc)
	}
	// Getter comes before setter for the read-write property.
	if strings.Index(doc, "Getter/Both.png") > strings.Index(doc, "Setter/Both.png") {
		t.Fatalf("getter link must come before setter link for a read-write property:\n%s", doc)
	}
}

// C-P2-4: an enum literally named "Enum" must not render an empty
// type in the docs — the "Enum" suffix strip has nothing to strip
// to. A normal helper enum still shortens ("SizeEnum" -> "Size").
func TestFix_HelperEnumNamedEnumKeepsType(t *testing.T) {
	comps := `[
	  {"name":"PropTest","type":"com.example.props.proptest.PropTest","versionName":"1.0","author":"Test","helpString":"<p>P.</p>",
	   "events":[],"methods":[{"name":"GetEnum","description":"Get it.","returnType":"com.example.helpers.Enum","params":[]},
	                          {"name":"GetSize","description":"Get size.","returnType":"com.example.helpers.SizeEnum","params":[]}],
	   "blockProperties":[],"properties":[]}
	]`
	doc := genFixDocs(t, comps)
	if strings.Contains(doc, "- **Returns**: ()") {
		t.Fatalf("an enum named Enum must not render an empty return type, got:\n%s", doc)
	}
	if !strings.Contains(doc, "- **Returns**: (com.example.helpers.Enum)") {
		t.Fatalf("return type must stay the full type for an enum named Enum, got:\n%s", doc)
	}
	if !strings.Contains(doc, "- **Returns**: (Size)") {
		t.Fatalf("a normal helper enum must still shorten SizeEnum to Size, got:\n%s", doc)
	}
}
