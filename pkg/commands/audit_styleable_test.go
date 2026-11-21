package commands

// Audit repro (2026-11-21, D1): R.txt styleable-composite rename
// diverged from the classes.jar field rename for styleables whose
// names contain "_", e.g. ConstraintLayout_Layout.
//
// The R.txt side (repackageOneAar's rename lookup) split the
// composite at the FIRST underscore and looked up styleable
// "ConstraintLayout", which is not defined — so the row was never
// renamed, while the class side renamed the field. MIT ground truth:
// AARLibraries.writeRClasses generates each library's R class FROM
// ITS R.txt (SymbolLoader), so a stale R.txt row means the generated
// R$styleable lacks the field the repacked classes reference ->
// NoSuchFieldError at runtime.
//
// The fix puts the composite entries into the rename table
// (buildResourceRenameTable, from the same styleableCompositeRenames
// helper the class side uses), so both sides rename the same fields
// to the same names. This test drives the REAL helpers, not copies
// of them.
import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditStyleableCompositeUnderscore(t *testing.T) {
	const prefix = "com_example_repacked_"
	// An extracted AAR dir as collectResDefs would see it for a
	// ConstraintLayout-like library.
	dir := t.TempDir()
	valuesDir := filepath.Join(dir, "res", "values")
	if err := os.MkdirAll(valuesDir, 0755); err != nil {
		t.Fatalf("mkdir values dir: %v", err)
	}
	attrs := `<resources>
  <declare-styleable name="ConstraintLayout_Layout">
    <attr name="android:layout_width" />
    <attr name="layout_constraintLeft_toLeftOf" format="reference" />
  </declare-styleable>
  <declare-styleable name="AppCompatTheme">
    <attr name="colorPrimary" format="color" />
  </declare-styleable>
</resources>`
	if err := os.WriteFile(filepath.Join(valuesDir, "attrs.xml"), []byte(attrs), 0644); err != nil {
		t.Fatalf("write attrs.xml: %v", err)
	}
	defs, err := collectResDefs(dir)
	if err != nil {
		t.Fatalf("collectResDefs: %v", err)
	}
	renameTable, _ := buildResourceRenameTable(defs, prefix)
	rename := func(typ, name string) (string, bool) {
		return lookupResRename(renameTable, typ, name)
	}

	// Control: no-underscore styleable renames on the R.txt side.
	if got, ok := rename("styleable", "AppCompatTheme_colorPrimary"); !ok || got != prefix+"AppCompatTheme_"+prefix+"colorPrimary" {
		t.Errorf("control: R.txt side AppCompatTheme_colorPrimary -> %q, ok=%v", got, ok)
	}

	// The bug: underscore styleable composites must rename.
	const composite = "ConstraintLayout_Layout_layout_constraintLeft_toLeftOf"
	want := prefix + "ConstraintLayout_Layout_" + prefix + "layout_constraintLeft_toLeftOf"
	if got, ok := rename("styleable", composite); !ok || got != want {
		t.Errorf("R.txt side %q -> %q, ok=%v, want %q", composite, got, ok, want)
	}
	// android: composite too: S_android_A.
	const androidComposite = "ConstraintLayout_Layout_android_layout_width"
	wantAndroid := prefix + "ConstraintLayout_Layout_android_layout_width"
	if got, ok := rename("styleable", androidComposite); !ok || got != wantAndroid {
		t.Errorf("R.txt side %q -> %q, ok=%v, want %q", androidComposite, got, ok, wantAndroid)
	}
	// The styleable array row itself still renames as a whole.
	if got, ok := rename("styleable", "ConstraintLayout_Layout"); !ok || got != prefix+"ConstraintLayout_Layout" {
		t.Errorf("R.txt side array row ConstraintLayout_Layout -> %q, ok=%v", got, ok)
	}

	// R.txt rewrite end to end: every composite row renamed.
	rtxt := "int[] styleable ConstraintLayout_Layout { 0x010100c4, 0x7f040001 }\n" +
		"int styleable ConstraintLayout_Layout_layout_constraintLeft_toLeftOf 2\n" +
		"int styleable ConstraintLayout_Layout_android_layout_width 0\n" +
		"int styleable AppCompatTheme_colorPrimary 4\n"
	rewritten := string(rewriteRTxt([]byte(rtxt), rename))
	for _, wantRow := range []string{
		"int[] styleable " + prefix + "ConstraintLayout_Layout {",
		"int styleable " + want + " 2",
		"int styleable " + wantAndroid + " 0",
		"int styleable " + prefix + "AppCompatTheme_" + prefix + "colorPrimary 4",
	} {
		if !strings.Contains(rewritten, wantRow) {
			t.Errorf("rewritten R.txt missing %q:\n%s", wantRow, rewritten)
		}
	}
	if strings.Contains(rewritten, "ConstraintLayout_Layout_layout_constraintLeft_toLeftOf 2") {
		t.Errorf("rewritten R.txt still has the unrenamed composite row:\n%s", rewritten)
	}

	// Class side and R.txt side must agree on every composite: the
	// field renames the relocator gets are exactly the renames the
	// R.txt rewrite applies.
	for _, pair := range styleableCompositeRenames(defs.styleables, renameTable) {
		if got, ok := rename("styleable", pair[0]); !ok || got != pair[1] {
			t.Errorf("R.txt/class sides disagree on composite %q: R.txt -> %q (ok=%v), class side -> %q", pair[0], got, ok, pair[1])
		}
	}
}
