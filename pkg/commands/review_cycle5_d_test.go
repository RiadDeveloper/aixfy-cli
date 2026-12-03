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

// Cycle-5 area-D review fixes (D5-L1..L4): one test per finding,
// each written from the reviewer's probe so it fails before the
// fix and passes after.

// D5-L1: `aixfy check` must not validate a native lib under a
// non-package `files/` dir — neither MIT nor `aixfy apk` ever
// reads `otherpkg/files/<abi>/*.so`, so a garbage .so there
// must not fail the check.
func TestCheck_StrayOtherPackageNativeLibIgnored(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "stray-otherpkg-so.aix")
	jar := makeClassJar(t, []string{"com/example/check/CheckTest.class"})
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"com.example.check/components.json", []byte(`[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"}]`)},
		{"com.example.check/files/component_build_infos.json", []byte(`[{"type":"com.example.check.CheckTest","libraries":[],"assets":[],"permissions":[]}]`)},
		{"com.example.check/classes.jar", jar},
		{"com.example.check/files/AndroidRuntime.jar", jar},
		{"otherpkg/files/arm64-v8a/bad.so", []byte("definitely not an ELF file, just garbage bytes")},
	})
	if errs := checkErrors(t, aix); len(errs) != 0 {
		t.Fatalf("check failed on a stray .so under a non-package dir: %v", errs)
	}
}

// D5-L2: `aixfy check` must not let a listed library/asset be
// satisfied by a file under the wrong package directory — MIT
// reads libraries from <package>/aars/ and assets from
// <package>/assets/ only, so files shipped only under
// `otherpkg/` must fail the check.
func TestCheck_WrongPackageLibraryAndAssetFail(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "wrongpkg-lib.aix")
	jar := makeClassJar(t, []string{"com/example/check/CheckTest.class"})
	var aarBuf bytes.Buffer
	aw := zip.NewWriter(&aarBuf)
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}
	writeOrderedZip(t, aix, zip.Deflate, []zipEntry{
		{"com.example.check/components.json", []byte(`[{"name":"CheckTest","type":"com.example.check.CheckTest","version":"1","categoryString":"EXTENSION"}]`)},
		{"com.example.check/files/component_build_infos.json", []byte(`[{"type":"com.example.check.CheckTest","libraries":["probe.aar"],"assets":["probe.png"],"permissions":[]}]`)},
		{"com.example.check/classes.jar", jar},
		{"com.example.check/files/AndroidRuntime.jar", jar},
		{"otherpkg/aars/probe.aar", aarBuf.Bytes()},
		{"otherpkg/assets/probe.png", []byte("\x89PNG\r\n\x1a\n")},
	})
	errs := checkErrors(t, aix)
	if len(errs) == 0 {
		t.Fatalf("check passed with the library and asset shipped only under otherpkg/")
	}
	joined := strings.Join(errs, "\n")
	if !strings.Contains(joined, `lists library "probe.aar"`) {
		t.Fatalf("errors = %v, want one naming the wrong-package library", errs)
	}
	if !strings.Contains(joined, `lists asset "probe.png"`) {
		t.Fatalf("errors = %v, want one naming the wrong-package asset", errs)
	}
}

// D5-L3: `test --init` must not treat `@DesignerComponent` /
// `@Component` in a comment (or string, or a longer annotation
// name such as `@Components`) as a real annotation — a comment
// mentioning it above a plain helper class used to scaffold an
// uncompilable HelperTest.kt calling Helper(stubContainer()).
func TestFindComponents_CommentMentionIsNotAnAnnotation(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "raw")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	ktSrc := `package com.example.raw
@DesignerComponent(version = 1, description = "Real", iconName = "")
class Real(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "Does")
  fun DoIt(): Int { return 1 }
}

// @Component — this comment only mentions the annotation.
class Helper {
  fun Help(): Int { return 2 }
}
`
	if err := os.WriteFile(filepath.Join(src, "Phantom.kt"), []byte(ktSrc), 0644); err != nil {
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
	if len(comps) != 1 || comps[0].class != "Real" {
		t.Fatalf("found %d components, want 1 (Real only): %+v", len(comps), comps)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	if _, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "raw", "RealTest.kt")); err != nil {
		t.Fatalf("RealTest.kt was not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "test", "com", "example", "raw", "HelperTest.kt")); !os.IsNotExist(err) {
		t.Fatalf("HelperTest.kt must not be created for a comment-only @Component mention")
	}
}

// D5-L3 (unit level): the annotation scan skips comments and
// string literals and requires a word boundary after the name,
// so "@Components" and a mention inside a string never count.
func TestComponentAnnotationIndices_SkipsCommentsStringsAndLongerNames(t *testing.T) {
	src := `package com.example.raw
// @Component in a line comment
/* @DesignerComponent in a block comment */
val note = "a string mentioning @Component"
@Components
class NotAComponent
@DesignerComponent(version = 1)
class Real
`
	idxs := componentAnnotationIndices([]byte(src))
	if len(idxs) != 1 {
		t.Fatalf("annotation indices = %v, want exactly 1 (the real @DesignerComponent)", idxs)
	}
	if !strings.HasPrefix(src[idxs[0]:], "@DesignerComponent") {
		t.Fatalf("found annotation at %d does not start @DesignerComponent: %q", idxs[0], src[idxs[0]:idxs[0]+20])
	}
}

// D5-L4: `test --init` must not miscount braces inside a Kotlin
// raw string / Java text block — a raw string holding an odd
// number of quotes plus a brace used to flip the string parity
// in matchingBrace, so the class span ran to end-of-file and
// the next component's methods leaked into the first test (the
// exact D4-L5 merge, resurrected).
func TestFindComponents_RawStringWithOddQuotes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src", "com", "example", "raw")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	ktSrc := "package com.example.raw\n" +
		"@DesignerComponent(version = 1, description = \"Alpha\", iconName = \"\")\n" +
		"class Alpha(container: ComponentContainer) : AndroidNonvisibleComponent(container) {\n" +
		"  @SimpleFunction(description = \"Braced\")\n" +
		"  fun Braced(): String { return \"\"\"say \"hi {\"\"\" }\n" +
		"}\n" +
		"\n" +
		"@DesignerComponent(version = 1, description = \"Beta\", iconName = \"\")\n" +
		"class Beta(container: ComponentContainer) : AndroidNonvisibleComponent(container) {\n" +
		"  @SimpleFunction(description = \"Multiplies\")\n" +
		"  fun Multiply(a: Int, b: Int): Int { return a * b }\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(src, "Raw.kt"), []byte(ktSrc), 0644); err != nil {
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
	if len(comps) != 2 {
		t.Fatalf("found %d components, want 2 (Alpha and Beta): %+v", len(comps), comps)
	}
	methods := map[string][]string{}
	for _, c := range comps {
		var names []string
		for _, m := range c.methods {
			names = append(names, m.name)
		}
		methods[c.class] = names
	}
	if got := methods["Alpha"]; len(got) != 1 || got[0] != "Braced" {
		t.Errorf("Alpha methods = %v, want [Braced]", got)
	}
	if got := methods["Beta"]; len(got) != 1 || got[0] != "Multiply" {
		t.Errorf("Beta methods = %v, want [Multiply]", got)
	}
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit: exit code %d, want 0", code)
	}
	alphaTest, err := os.ReadFile(filepath.Join(dir, "test", "com", "example", "raw", "AlphaTest.kt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(alphaTest), "Multiply") {
		t.Fatalf("AlphaTest.kt must not call Beta's Multiply:\n%s", alphaTest)
	}
	if !strings.Contains(string(alphaTest), "Braced") {
		t.Fatalf("AlphaTest.kt must test Braced:\n%s", alphaTest)
	}
}
