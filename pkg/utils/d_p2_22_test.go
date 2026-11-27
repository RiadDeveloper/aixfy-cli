package utils

import (
	"strings"
	"testing"
)

// D-P2-22: stripJavaComments did not understand Java text blocks /
// Kotlin raw strings ("""...""") or Kotlin string templates
// (${...}), so string content was mangled: a `//` inside a text
// block was blanked as a comment, and a nested string inside a
// template (e.g. "${s.replace("/", "//")}") flipped the scanner
// out of the string and blanked the rest of the line.
func TestDP2_22_StripJavaCommentsTextBlocksAndTemplates(t *testing.T) {
	src := "String sql = \"\"\"\n" +
		"  SELECT * FROM t -- not a comment\n" +
		"  WHERE u = \"https://x//y\" /* not a comment */\n" +
		"  AND q = 'it''s'\n" +
		"  \"\"\";\n" +
		"// real comment @DesignerComponent\n" +
		"/* real block @DesignerComponent */\n" +
		"val raw = \"\"\"Kotlin raw // still content ${name} end\"\"\"\n" +
		"val t = \"${s.replace(\"/\", \"//\")}\"\n" +
		"val n = \"${outer(\"${inner}\")}\"\n" +
		"// trailing @DesignerComponent\n" +
		"class Foo {}\n"
	got := stripJavaComments(src)
	// Text-block / raw-string content survives verbatim.
	for _, want := range []string{
		"SELECT * FROM t -- not a comment",
		"WHERE u = \"https://x//y\" /* not a comment */",
		"AND q = 'it''s'",
		"Kotlin raw // still content ${name} end",
		"${s.replace(\"/\", \"//\")}",
		"${outer(\"${inner}\")}",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("string content mangled, missing %q:\n%s", want, got)
		}
	}
	// Real comments are still stripped.
	if strings.Contains(got, "@DesignerComponent") {
		t.Errorf("comment mentions survived stripping:\n%s", got)
	}
	if strings.Count(got, "\n") != strings.Count(src, "\n") {
		t.Errorf("line count changed: got %d newlines, want %d", strings.Count(got, "\n"), strings.Count(src, "\n"))
	}
	if !strings.Contains(got, "class Foo {}") {
		t.Errorf("code line lost:\n%s", got)
	}
}
