package diagnostics

import (
	"strings"
	"testing"
)

// B13: kotlinc colon form parses with its column, Format keeps the
// column, and R8/D8/Gradle prefixes become structured errors.
func TestP2B13_KotlincColonFormAndToolPrefixes(t *testing.T) {
	c := NewCollector()
	c.Feed("e: src/com/example/MyExt.kt:8:12: Unresolved reference: foo")
	c.Feed("R8: Method foo is missing a keep rule")
	c.Feed("D8: Program type already present: com.example.Foo")

	errs := c.Errors()
	if len(errs) != 3 {
		t.Fatalf("expected 3 errors, got %+v", errs)
	}
	if errs[0].File != "src/com/example/MyExt.kt" || errs[0].Line != 8 || errs[0].Col != 12 {
		t.Fatalf("colon-form location wrong: %+v", errs[0])
	}
	if got := Format(errs[0]); !strings.Contains(got, "MyExt.kt:8:12") {
		t.Fatalf("Format must keep the column, got %q", got)
	}
	if !strings.Contains(errs[1].Message, "keep rule") || !strings.Contains(errs[2].Message, "already present") {
		t.Fatalf("R8/D8 messages wrong: %+v", errs[1:])
	}
}
