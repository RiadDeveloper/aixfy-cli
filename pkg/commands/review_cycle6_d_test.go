package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Cycle-6 area-D review fixes (D6-L1..L3): one test per finding,
// each written from the reviewer's probe so it fails before the
// fix and passes after.

// D6-L1: `aixfy check` must require each listed library to ship
// in the directory MIT reads it from, by suffix — a .aar only
// under aars/, a .jar only under files/. A listed .aar shipped
// only under files/ (and a listed .jar shipped only under aars/)
// used to PASS the check and then fail the app build — and
// `aixfy apk` — as an internal error.
func TestCheck_MisplacedLibraryFails(t *testing.T) {
	// A real AAR (a zip holding a classes.jar), like
	// TestCheck_LibraryShippedPasses builds it.
	aarBytes := func(t *testing.T) []byte {
		t.Helper()
		var aarBuf bytes.Buffer
		aw := zip.NewWriter(&aarBuf)
		w, err := aw.Create("classes.jar")
		if err != nil {
			t.Fatal(err)
		}
		var jarBuf bytes.Buffer
		jw := zip.NewWriter(&jarBuf)
		cw, err := jw.Create("com/lib/Helper.class")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cw.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
			t.Fatal(err)
		}
		if err := jw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(jarBuf.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := aw.Close(); err != nil {
			t.Fatal(err)
		}
		return aarBuf.Bytes()
	}

	// A .aar listed in the build infos but shipped only under
	// files/ must fail, naming the library and the aars/ dir.
	dir := t.TempDir()
	aix := filepath.Join(dir, "aar-in-files.aix")
	fx := goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["probe.aar"],"assets":[]}]`
	fx.raw = map[string][]byte{"files/probe.aar": aarBytes(t)}
	writeCheckFixture(t, aix, fx)
	errs := checkErrors(t, aix)
	if len(errs) == 0 {
		t.Fatalf("check passed with probe.aar shipped only under files/")
	}
	if joined := strings.Join(errs, "\n"); !strings.Contains(joined, `lists library "probe.aar"`) || !strings.Contains(joined, "aars/") {
		t.Fatalf("errors = %v, want one naming probe.aar and the aars/ directory", errs)
	}

	// A .jar listed in the build infos but shipped only under
	// aars/ must fail, naming the library and the files/ dir.
	aix = filepath.Join(dir, "jar-in-aars.aix")
	fx = goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["probe.jar"],"assets":[]}]`
	fx.raw = map[string][]byte{"aars/probe.jar": makeClassJar(t, []string{"com/lib/Helper.class"})}
	writeCheckFixture(t, aix, fx)
	errs = checkErrors(t, aix)
	if len(errs) == 0 {
		t.Fatalf("check passed with probe.jar shipped only under aars/")
	}
	if joined := strings.Join(errs, "\n"); !strings.Contains(joined, `lists library "probe.jar"`) || !strings.Contains(joined, "files/") {
		t.Fatalf("errors = %v, want one naming probe.jar and the files/ directory", errs)
	}

	// The correctly-placed layouts still pass: .aar under
	// aars/ (already covered by TestCheck_LibraryShippedPasses)
	// and .jar under files/.
	aix = filepath.Join(dir, "jar-in-files.aix")
	fx = goodCheckFixture()
	fx.buildInfos = `[{"type":"com.example.check.CheckTest","libraries":["probe.jar"],"assets":[]}]`
	fx.raw = map[string][]byte{"files/probe.jar": makeClassJar(t, []string{"com/lib/Helper.class"})}
	writeCheckFixture(t, aix, fx)
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("correctly-placed probe.jar under files/ failed: %v", errs)
	}
}

// D6-L2: `test --init` must take the class's opening brace from
// real code, not the first '{' after the annotation — a '{' in
// the @DesignerComponent description string truncated the class
// span before the class (so DoIt was never scanned), and a '{'
// in a comment between the annotation and the class ran the span
// into the next component (so CbTest.kt called Other's
// Multiply and did not compile).
func TestFindComponents_BraceInDescriptionOrCommentIsNotClassBrace(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "brace")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	// Description brace: the '{' sits inside the description
	// string, before `class Braced`.
	braced := `package com.example.brace
@DesignerComponent(version = 1, description = "Use {name} here", iconName = "")
class Braced(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Does it")
  fun DoIt(): Int { return 1 }
}
`
	if err := os.WriteFile(filepath.Join(src, "Braced.kt"), []byte(braced), 0644); err != nil {
		t.Fatal(err)
	}
	// Comment brace: the '{' sits in a line comment between the
	// annotation and `class Cb`; a second component follows in
	// the same file and must not leak into Cb's test.
	cb := `package com.example.brace
@DesignerComponent(version = 1, description = "Cb", iconName = "")
// { note: remember to handle this
class Cb(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Does it")
  fun DoIt(): Int { return 1 }
}
@DesignerComponent(version = 1, description = "Other", iconName = "")
class Other(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Multiplies")
  fun Multiply(a: Int, b: Int): Int { return a * b }
}
`
	if err := os.WriteFile(filepath.Join(src, "Cb.kt"), []byte(cb), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	comps, err := tc.findComponents()
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Braced"]; len(got) != 1 || got[0] != "DoIt" {
		t.Errorf("Braced methods = %v, want [DoIt]", got)
	}
	if got := methods["Cb"]; len(got) != 1 || got[0] != "DoIt" {
		t.Errorf("Cb methods = %v, want [DoIt]", got)
	}
	if got := methods["Other"]; len(got) != 1 || got[0] != "Multiply" {
		t.Errorf("Other methods = %v, want [Multiply]", got)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	bracedTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "brace", "BracedTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bracedTest), "DoIt") {
		t.Fatalf("BracedTest.kt must test DoIt:\n%s", bracedTest)
	}
	cbTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "brace", "CbTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cbTest), "Multiply") {
		t.Fatalf("CbTest.kt must not call Other's Multiply:\n%s", cbTest)
	}
	if !strings.Contains(string(cbTest), "DoIt") {
		t.Fatalf("CbTest.kt must test DoIt:\n%s", cbTest)
	}
}

// D6-L3: `test --init` must not drop a @SimpleFunction method
// when a comment sits between the annotation and the
// declaration — a // TODO (or /* */ block) there used to break
// the method regex, so the method never entered comp.methods
// and the scaffold silently covered less, with no warning
// naming it. Same gap on the Kotlin side.
func TestFindComponents_CommentBetweenAnnotationAndDeclaration(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "cmt")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	javaSrc := `package com.example.cmt;
@DesignerComponent(version = 1, description = "Cmt", iconName = "")
public class Cmt extends AndroidNonvisibleComponent {
  public Cmt(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "With a comment between annotation and method")
  // TODO: revisit this method
  public String Commented() { return "x"; }
  @SimpleFunction(description = "Block comment between annotation and method")
  /* one more note */
  public String BlockCommented() { return "z"; }
  @SimpleFunction(description = "Plain control")
  public String Plain() { return "y"; }
}
`
	if err := os.WriteFile(filepath.Join(src, "Cmt.java"), []byte(javaSrc), 0644); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example.cmt
@DesignerComponent(version = 1, description = "KtCmt", iconName = "")
class KtCmt(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "With a comment between annotation and fun")
  // TODO: revisit this method
  fun Commented(): String { return "x" }
  @SimpleFunction(description = "Plain control")
  fun Plain(): String { return "y" }
}
`
	if err := os.WriteFile(filepath.Join(src, "KtCmt.kt"), []byte(ktSrc), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tc := NewTestCommand(fs, services.NewLogger(), nil)
	comps, err := tc.findComponents()
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Cmt"]; len(got) != 3 || got[0] != "Commented" || got[1] != "BlockCommented" || got[2] != "Plain" {
		t.Errorf("Cmt methods = %v, want [Commented BlockCommented Plain]", got)
	}
	if got := methods["KtCmt"]; len(got) != 2 || got[0] != "Commented" || got[1] != "Plain" {
		t.Errorf("KtCmt methods = %v, want [Commented Plain]", got)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	javaTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "cmt", "CmtTest.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(javaTest), "commentedRuns") || !strings.Contains(string(javaTest), "blockCommentedRuns") {
		t.Fatalf("CmtTest.java must test Commented and BlockCommented:\n%s", javaTest)
	}
	ktTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "cmt", "KtCmtTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ktTest), "commentedRuns") {
		t.Fatalf("KtCmtTest.kt must test Commented:\n%s", ktTest)
	}
}
