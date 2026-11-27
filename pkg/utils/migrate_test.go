package utils

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseUsesLibrariesSkipsComments(t *testing.T) {
	// D-P2-35: ParseUsesLibraries read commented-out
	// annotations as if they were live (and @UsesLibraries
	// mentioned inside a string literal). Only the real
	// annotation's libraries must come back.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")
	mockContent := `package com.example;

// @UsesLibraries(libraries = {"commented-line.jar"})
/*
@UsesLibraries(libraries = {"commented-block.jar"})
*/
@UsesLibraries(libraries = {"real.jar"})
public class TestComponent {
	public static final String NOTE = "@UsesLibraries(libraries = {\"string-mention.jar\"})";
	@UsesLibraries(libraries = {"method.jar"} /* "comment-quoted.jar" */)
	public void test() {}
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}
	libs, err := ParseUsesLibraries(filePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"real.jar", "method.jar"} {
		if !libs[want] {
			t.Errorf("expected library %s to be parsed, but it was not (got %v)", want, libs)
		}
	}
	for _, fake := range []string{"commented-line.jar", "commented-block.jar", "string-mention.jar", "comment-quoted.jar"} {
		if libs[fake] {
			t.Errorf("commented-out/string-mentioned library %s must not be parsed (got %v)", fake, libs)
		}
	}
	if len(libs) != 2 {
		t.Errorf("expected 2 parsed libraries, got %v", libs)
	}
}

func TestParseUsesLibrariesSkipsCommentsKotlin(t *testing.T) {
	// D-P2-35, Kotlin form: a // comment and a string template
	// mention must not count; the real annotation still parses.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "KtExt.kt")
	mockContent := "package com.example\n\n// @UsesLibraries(libraries = [\"commented.jar\"])\n@UsesLibraries(libraries = [\"real-kt.jar\"])\nclass KtExt {\n    val note = \"@UsesLibraries(libraries = [\\\"template.jar\\\"])\"\n}\n"
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}
	libs, err := ParseUsesLibraries(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if !libs["real-kt.jar"] {
		t.Errorf("expected real-kt.jar to be parsed (got %v)", libs)
	}
	for _, fake := range []string{"commented.jar", "template.jar"} {
		if libs[fake] {
			t.Errorf("commented-out/mentioned library %s must not be parsed (got %v)", fake, libs)
		}
	}
}

func TestParseUsesLibraries(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")

	mockContent := `package com.example;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.UsesLibraries;

@DesignerComponent(version = 1, description = "Test", iconName = "icon.png")
@UsesLibraries(libraries = {"lib1.jar", "lib2.jar"})
public class TestComponent {
	@UsesLibraries(libraries = "lib3.jar")
	public void test() {}
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}

	libs, err := ParseUsesLibraries(filePath)
	if err != nil {
		t.Fatal(err)
	}

	expected := []string{"lib1.jar", "lib2.jar", "lib3.jar"}
	for _, exp := range expected {
		if !libs[exp] {
			t.Errorf("expected library %s to be parsed, but it was not", exp)
		}
	}

	if len(libs) != 3 {
		t.Errorf("expected 3 parsed libraries, got %d", len(libs))
	}
}

func TestStripLegacyAnnotations(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")

	mockContent := `package com.example;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.androidmanifest.UsesPermissions;
import com.google.appinventor.components.common.ComponentCategory;

@DesignerComponent(
	version = 1,
	description = "Old description"
)
@UsesPermissions(permissionNames = "android.permission.INTERNET")
public class TestComponent extends AndroidNonvisibleComponent {
	// Class body
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}

	if err := StripLegacyAnnotations(filePath); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}

	content := string(data)
	if strings.Contains(content, "@DesignerComponent") {
		t.Errorf("expected @DesignerComponent to be stripped")
	}
	if strings.Contains(content, "@UsesPermissions") {
		t.Errorf("expected @UsesPermissions to be stripped")
	}
	if strings.Contains(content, "import com.google.appinventor.components.annotations.androidmanifest.") {
		t.Errorf("expected legacy import to be stripped")
	}
	if !strings.Contains(content, "public class TestComponent extends AndroidNonvisibleComponent") {
		t.Errorf("expected class definition line to be preserved")
	}
}

func TestInjectDesignerComponent(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")

	mockContent := `package com.example;

public class TestComponent {
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}

	designerComponent := `@DesignerComponent(
        version = 1,
        versionName = "1.0.0",
        description = "Inject description",
        iconName = "icon.png"
)`

	if err := InjectDesignerComponent(filePath, designerComponent); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}

	content := string(data)
	if !strings.Contains(content, "@DesignerComponent") {
		t.Errorf("expected @DesignerComponent to be injected")
	}
	if !strings.Contains(content, "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("expected DesignerComponent import to be injected")
	}
}

func TestInjectDesignerComponentStringLiteral(t *testing.T) {
	// D-P2-27: the class search ran on comment-stripped source
	// only, so `class TestComponent` inside a STRING literal
	// matched and the annotation was injected before that string's
	// line — inside the helper class — instead of on the real
	// component class.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")
	mockContent := `package com.example;

public class Helper {
    public static final String NOTE = "class TestComponent";
}

public class TestComponent {
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(filePath, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	noteIdx, classIdx, annIdx := -1, -1, -1
	for i, l := range lines {
		switch {
		case strings.Contains(l, `"class TestComponent"`):
			noteIdx = i
		case strings.Contains(l, "public class TestComponent"):
			classIdx = i
		case strings.HasPrefix(strings.TrimSpace(l), "@DesignerComponent"):
			annIdx = i
		}
	}
	if noteIdx == -1 || classIdx == -1 || annIdx == -1 {
		t.Fatalf("lines lost after injection (note=%d class=%d ann=%d):\n%s", noteIdx, classIdx, annIdx, data)
	}
	if annIdx != classIdx-1 {
		t.Errorf("annotation injected at line %d, want directly above the real class at line %d (string literal at line %d must not match)", annIdx, classIdx, noteIdx)
	}
	if annIdx < noteIdx {
		t.Errorf("annotation landed before the string literal (line %d) — inside the helper class", noteIdx)
	}
}

// D-P2-27: same defect through a text block — a line inside
// `"""..."""` starting with `class Foo` matched both the named
// search and the first-class fallback, so the annotation landed
// inside the string. The file's class is not found by name here
// (the file is Foo.java, the class is Bar), so the fallback path
// is what must stay literal-aware.
func TestInjectDesignerComponentTextBlock(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "Foo.java")
	mockContent := `package com.example;

public class Bar {
    public static final String DOC = """
class Foo
""";
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(filePath, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if !strings.Contains(content, "class Foo\n\"\"\"") {
		t.Errorf("text block was damaged by the injection:\n%s", content)
	}
	lines := strings.Split(content, "\n")
	classIdx, annIdx := -1, -1
	for i, l := range lines {
		switch {
		case strings.Contains(l, "public class Bar"):
			classIdx = i
		case strings.HasPrefix(strings.TrimSpace(l), "@DesignerComponent"):
			annIdx = i
		}
	}
	if annIdx != classIdx-1 {
		t.Errorf("annotation injected at line %d, want directly above the real class at line %d (not inside the text block)", annIdx, classIdx)
	}
}

// D-P2-27: the import presence check had the same blindness — a
// string mentioning the import counted as the import, so no real
// import was added and the injected annotation failed to compile.
func TestInjectDesignerComponentStringMentionsImport(t *testing.T) {
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "TestComponent.java")
	mockContent := `package com.example;

public class TestComponent {
    public static final String NOTE = "annotations.DesignerComponent";
}
`
	if err := os.WriteFile(filePath, []byte(mockContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(filePath, "@DesignerComponent(version = 1)"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "import com.google.appinventor.components.annotations.DesignerComponent;") {
		t.Errorf("real import was not added — the string mention counted as the import:\n%s", data)
	}
}

func TestMigrateFast(t *testing.T) {
	tmpDir := t.TempDir()
	projectDir := filepath.Join(tmpDir, "MyFastExtension")
	os.MkdirAll(filepath.Join(projectDir, "src"), 0755)
	os.MkdirAll(filepath.Join(projectDir, "assets"), 0755)
	os.MkdirAll(filepath.Join(projectDir, "deps"), 0755)

	fastYmlContent := `author: MyAuthor
min_sdk: 19
desugar_dex: true
kotlin: true
dependencies:
  - com.example:dependency-one:1.0.0
  - local-lib.jar
compile_time:
  - com.example:provided-one:2.0.0
`
	fastYmlPath := filepath.Join(projectDir, "fast.yml")
	if err := os.WriteFile(fastYmlPath, []byte(fastYmlContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Run migration in-place
	destDir, err := MigrateFast(fastYmlPath, true, 0, tmpDir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	if destDir != projectDir {
		t.Errorf("expected destDir to be %s, got %s", projectDir, destDir)
	}

	// Verify original fast.yml is deleted
	if _, err := os.Stat(fastYmlPath); !os.IsNotExist(err) {
		t.Errorf("expected original fast.yml to be deleted")
	}

	// Verify backup fast.yml exists
	backupPath := filepath.Join(projectDir, "Fast-LegacySource", "fast.yml")
	if _, err := os.Stat(backupPath); err != nil {
		t.Errorf("expected backup fast.yml to exist under Fast-LegacySource/")
	}

	// Verify aixfy.yml is written correctly
	aixfyYmlPath := filepath.Join(projectDir, "aixfy.yml")
	aixfyData, err := os.ReadFile(aixfyYmlPath)
	if err != nil {
		t.Fatal(err)
	}

	aixfyContent := string(aixfyData)
	if !strings.Contains(aixfyContent, "authors:") || !strings.Contains(aixfyContent, "MyAuthor") {
		t.Errorf("expected author to be translated to authors list: %s", aixfyContent)
	}
	if !strings.Contains(aixfyContent, "min_sdk: 19") {
		t.Errorf("expected min_sdk to be translated to 19: %s", aixfyContent)
	}
	if !strings.Contains(aixfyContent, "kotlin:") {
		t.Errorf("expected kotlin block to be scaffolded: %s", aixfyContent)
	}
	if !strings.Contains(aixfyContent, "com.example:dependency-one:1.0.0") {
		t.Errorf("expected dependencies to be translated: %s", aixfyContent)
	}
	if !strings.Contains(aixfyContent, "com.example:provided-one:2.0.0") {
		t.Errorf("expected provided dependencies to be translated: %s", aixfyContent)
	}
}

func TestScaffoldConfigsClasspath(t *testing.T) {
	projectDir := t.TempDir()
	// One jar inside the project (with a sources jar), one outside it.
	inJar := filepath.Join(projectDir, "deps", "foo-1.0.jar")
	inSrc := filepath.Join(projectDir, "deps", "foo-1.0-sources.jar")
	if err := os.MkdirAll(filepath.Dir(inJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inSrc, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	outJar := "/libs/bar-1.0.jar"
	// The entry for a jar outside the project is its absolute path,
	// forward-slashed. On Windows filepath.Abs prepends the current
	// drive (D:/libs/bar-1.0.jar), so derive the expectation from
	// Abs instead of hard-coding a Unix path — that is what the
	// product code writes, and a hard-coded expectation fails CI
	// on windows-latest.
	outAbs, err := filepath.Abs(outJar)
	if err != nil {
		t.Fatal(err)
	}

	if err := ScaffoldConfigs(projectDir, "MyExt", []string{"me"}, "1.0", 7, true,
		nil, nil, []string{inJar, outJar}, []string{inSrc}, nil, nil, nil, nil, ""); err != nil {
		t.Fatalf("ScaffoldConfigs: %v", err)
	}

	out, err := os.ReadFile(filepath.Join(projectDir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	// Same shape as create.go's dotClasspath: JRE container, src and
	// output entries, in-project jars relative, sources as attributes.
	for _, want := range []string{
		`<classpathentry kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"/>`,
		`<classpathentry kind="src" path="src/" />`,
		`<classpathentry kind="output" path=".AIXFY/build/classes"/>`,
		`<classpathentry kind="lib" path="deps/foo-1.0.jar" sourcepath="deps/foo-1.0-sources.jar"/>`,
		`<classpathentry kind="lib" path="` + filepath.ToSlash(outAbs) + `"/>`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf(".classpath is missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(string(out), `kind="lib" path="/libs/foo-1.0-sources.jar"`) ||
		strings.Contains(string(out), `kind="lib" path="deps/foo-1.0-sources.jar"`) {
		t.Errorf("sources jar appears as its own .classpath entry:\n%s", out)
	}

	// Kotlin projects get the Kotlin facet in the .iml, like create.
	iml, err := os.ReadFile(filepath.Join(projectDir, ".idea", "my-ext.iml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(iml), `<facet type="kotlin-language" name="Kotlin">`) {
		t.Errorf(".iml has no Kotlin facet for a Kotlin migration:\n%s", iml)
	}
	if !strings.Contains(string(iml), `name="local-deps"`) {
		t.Errorf(".iml does not reference local-deps:\n%s", iml)
	}
}

// --- Fixer B audit round (2026-11-18) ---

func TestStripLegacyAnnotationsVisibleComponent(t *testing.T) {
	// P0-2: a visible component (extends AndroidVisibleComponent, no
	// `extends AndroidNonvisibleComponent`) must not lose the rest of
	// the file after its annotations.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "Visible.java")
	content := `package com.example;

import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.UsesPermissions;

@DesignerComponent(
	version = 1,
	description = "Old"
)
@UsesPermissions(permissionNames = "android.permission.INTERNET")
public class Visible extends AndroidVisibleComponent {
	// Class body — must survive
	public void DoIt() {}
}
`
	if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(filePath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"public class Visible extends AndroidVisibleComponent", "public void DoIt() {}", "// Class body"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q after strip:\n%s", want, got)
		}
	}
	if strings.Contains(got, "@DesignerComponent") || strings.Contains(got, "@UsesPermissions") {
		t.Errorf("annotations not stripped:\n%s", got)
	}
}

func TestStripLegacyAnnotationsKotlin(t *testing.T) {
	// P0-2: Kotlin class + multi-line annotation.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "KtExt.kt")
	content := `package com.example

import com.google.appinventor.components.annotations.DesignerComponent

@DesignerComponent(
    version = 1,
    description = "Old"
)
class KtExt(
    private val container: ComponentContainer
) : AndroidNonvisibleComponent(container.$form()) {
    fun SumAll(list: YailList): Int = 0
}
`
	if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	if err := StripLegacyAnnotations(filePath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"class KtExt", "fun SumAll"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q after strip:\n%s", want, got)
		}
	}
}

func TestInjectDesignerComponentForms(t *testing.T) {
	// P0-3: public final / public abstract / Kotlin open class.
	cases := map[string]string{
		"final":    "package com.example;\n\npublic final class MyExt {\n}\n",
		"abstract": "package com.example;\n\npublic abstract class MyExt {\n}\n",
		"kotlin":   "package com.example\n\nopen class MyExt {\n}\n",
	}
	for name, content := range cases {
		tmpDir := t.TempDir()
		ext := ".java"
		if name == "kotlin" {
			ext = ".kt"
		}
		filePath := filepath.Join(tmpDir, "MyExt"+ext)
		if err := os.WriteFile(filePath, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		if err := InjectDesignerComponent(filePath, "@DesignerComponent(version = 1)"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "@DesignerComponent") {
			t.Errorf("%s: annotation not injected:\n%s", name, data)
		}
	}
	// No class at all: fail loudly instead of reporting success.
	tmpDir := t.TempDir()
	filePath := filepath.Join(tmpDir, "NoClass.java")
	if err := os.WriteFile(filePath, []byte("package com.example;\n\n// no class here\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := InjectDesignerComponent(filePath, "@DesignerComponent(version = 1)"); err == nil {
		t.Fatal("expected an error when no class declaration exists")
	}
}

func TestReadAixMetadataOversizedEntry(t *testing.T) {
	// D-P2-30: ReadAixMetadata io.ReadAll'd each metadata entry
	// unbounded — a crafted .aix with a multi-gigabyte
	// components.json (tiny compressed) exhausted memory. A
	// valid-JSON entry past the 10 MiB cap must fail loudly
	// instead of being read.
	tmpDir := t.TempDir()
	aixPath := filepath.Join(tmpDir, "bomb.aix")
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	cw, err := w.Create("TestExt/components.json")
	if err != nil {
		t.Fatal(err)
	}
	// Valid JSON padded with whitespace past the cap (10 MiB —
	// the literal here so the test still compiles, and fails
	// rather than breaking, against the pre-fix code).
	payload := `[{"name":"TestExt","version":1,"versionName":"1.0"}]` + strings.Repeat(" ", 10<<20)
	if _, err := cw.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	iw, err := w.Create("TestExt/files/component_build_infos.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := iw.Write([]byte(`[{"type":"com.example.TestExt"}]`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadAixMetadata(aixPath); err == nil {
		t.Fatal("expected an error for an oversized components.json entry")
	} else if !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("expected a size-limit error, got: %v", err)
	}
}

func TestReadAixMetadataMissingBuildInfos(t *testing.T) {
	// P0-4: components.json without component_build_infos.json errors.
	tmpDir := t.TempDir()
	aixPath := filepath.Join(tmpDir, "test.aix")
	if err := writeTestAix(t, aixPath, true, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadAixMetadata(aixPath); err == nil {
		t.Fatal("expected an error for a .aix without build infos")
	}
}

func TestExtractAixAssetsSymlinkEntry(t *testing.T) {
	// D-P2-31: ExtractAixAssets extracted a symlink zip entry
	// as a regular file carrying the link-target text (the
	// Unzip symlink rejection was never applied here). A
	// symlink entry under assets/ must fail loudly instead.
	tmpDir := t.TempDir()
	aixPath := filepath.Join(tmpDir, "link.aix")
	f, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	hdr := &zip.FileHeader{Name: "TestExt/assets/evil.txt", Method: zip.Store}
	hdr.SetMode(os.ModeSymlink | 0777)
	lw, err := w.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lw.Write([]byte("/etc/passwd")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmpDir, "assets")
	if err := ExtractAixAssets(aixPath, dest); err == nil {
		t.Fatal("expected an error for a symlink entry")
	} else if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected a symlink error, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "evil.txt")); !os.IsNotExist(err) {
		t.Fatal("symlink entry was materialised in the destination")
	}
}

func TestExtractAixAssetsZipSlip(t *testing.T) {
	// P0-5: an entry escaping the assets dir is rejected.
	tmpDir := t.TempDir()
	aixPath := filepath.Join(tmpDir, "evil.aix")
	if err := writeTestAix(t, aixPath, true, true); err != nil {
		t.Fatal(err)
	}
	// Append a traversal entry by rewriting the zip with one.
	if err := addZipSlipEntry(t, aixPath); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(tmpDir, "assets")
	if err := ExtractAixAssets(aixPath, dest); err == nil {
		t.Fatal("expected a ZipSlip error")
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "evil.txt")); err == nil {
		t.Fatal("traversal entry escaped the destination")
	}
}

func TestGenerateAndroidManifestBacksUpExisting(t *testing.T) {
	// D-P2-32: a hand-written src/AndroidManifest.xml was
	// overwritten with no backup anywhere. Generating over one
	// must keep its content in <path>.pre-aixfy.bak.
	tmpDir := t.TempDir()
	manifestPath := filepath.Join(tmpDir, "src", "AndroidManifest.xml")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		t.Fatal(err)
	}
	original := "<manifest><!-- hand-written, do not lose --></manifest>\n"
	if err := os.WriteFile(manifestPath, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	infos := []ComponentBuildInfo{
		{Type: "com.example.Foo", Activities: []string{`<activity android:name=".FooActivity"/>`}},
	}
	if err := GenerateAndroidManifest(infos, tmpDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "FooActivity") {
		t.Fatalf("generated manifest missing the new content:\n%s", data)
	}
	bak, err := os.ReadFile(manifestPath + ".pre-aixfy.bak")
	if err != nil {
		t.Fatalf("no backup of the hand-written manifest: %v", err)
	}
	if string(bak) != original {
		t.Fatalf("backup holds %q, want the original %q", bak, original)
	}
}

func TestRestoreManifestBackup(t *testing.T) {
	// D-P2-32: the restore half — a manifest truncated by a
	// failed write must come back from its backup byte-for-byte.
	tmpDir := t.TempDir()
	manifestPath := filepath.Join(tmpDir, "src", "AndroidManifest.xml")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		t.Fatal(err)
	}
	original := "<manifest><!-- hand-written --></manifest>\n"
	if err := os.WriteFile(manifestPath, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath+".pre-aixfy.bak", []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	// Simulate the failed write: a half-written manifest.
	if err := os.WriteFile(manifestPath, []byte("<manifest><appl"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := restoreManifestBackup(manifestPath); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("restored manifest is %q, want %q", data, original)
	}
}

func TestGenerateAndroidManifestBackupFailure(t *testing.T) {
	// D-P2-32: when the existing manifest cannot even be backed
	// up (here it is a directory, unreadable as a file), the
	// generation must fail loudly instead of overwriting it.
	tmpDir := t.TempDir()
	manifestPath := filepath.Join(tmpDir, "src", "AndroidManifest.xml")
	if err := os.MkdirAll(manifestPath, 0755); err != nil {
		t.Fatal(err)
	}
	infos := []ComponentBuildInfo{{Type: "com.example.Foo"}}
	if err := GenerateAndroidManifest(infos, tmpDir); err == nil {
		t.Fatal("expected an error when the existing manifest cannot be backed up")
	}
	if fi, err := os.Stat(manifestPath); err != nil || !fi.IsDir() {
		t.Fatal("the existing manifest directory must be left untouched")
	}
}

func TestGenerateAndroidManifestMultiComponent(t *testing.T) {
	// P0-6: two components -> one <application>, valid XML, no
	// duplicated permissions, backslashes preserved.
	tmpDir := t.TempDir()
	infos := []ComponentBuildInfo{
		{Type: "com.example.Foo", Activities: []string{`<activity android:name=".FooActivity"/>`}, Permissions: []string{"android.permission.INTERNET"}},
		{Type: "com.example.Bar", Services: []string{`<service android:name=".BarService"/>`}, Permissions: []string{"android.permission.INTERNET", "android.permission.VIBRATE"}},
	}
	if err := GenerateAndroidManifest(infos, tmpDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(tmpDir, "src", "AndroidManifest.xml"))
	if err != nil {
		t.Fatal(err)
	}
	// Must be well-formed XML with exactly one <application>.
	var doc struct {
		XMLName xml.Name `xml:"manifest"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("manifest is not well-formed XML: %v\n%s", err, data)
	}
	if strings.Count(string(data), "<application>") != 1 || strings.Count(string(data), "</application>") != 1 {
		t.Fatalf("want exactly one <application>, got:\n%s", data)
	}
	if strings.Contains(string(data), "<component") {
		t.Fatalf("must not emit <component> wrappers:\n%s", data)
	}
	if strings.Count(string(data), "android.permission.INTERNET") != 1 {
		t.Fatalf("INTERNET permission must appear once:\n%s", data)
	}
	if !strings.Contains(string(data), "android.permission.VIBRATE") || !strings.Contains(string(data), "BarService") {
		t.Fatalf("missing Bar entries:\n%s", data)
	}
}

func TestEscapeJavaString(t *testing.T) {
	// P1-21: backslash, quote, newline, tab all escaped.
	in := "a\\b\"c\nd\te"
	want := `a\\b\"c\nd\te`
	if got := EscapeJavaString(in); got != want {
		t.Fatalf("EscapeJavaString(%q) = %q, want %q", in, got, want)
	}
}

// writeTestAix writes a minimal .aix zip with components.json and,
// when withInfos, component_build_infos.json.
func writeTestAix(t *testing.T, aixPath string, withComponents, withInfos bool) error {
	t.Helper()
	f, err := os.Create(aixPath)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()
	if withComponents {
		cw, err := w.Create("TestExt/components.json")
		if err != nil {
			return err
		}
		if _, err := cw.Write([]byte(`[{"name":"TestExt","version":1,"versionName":"1.0"}]`)); err != nil {
			return err
		}
	}
	if withInfos {
		iw, err := w.Create("TestExt/files/component_build_infos.json")
		if err != nil {
			return err
		}
		if _, err := iw.Write([]byte(`[{"type":"com.example.TestExt"}]`)); err != nil {
			return err
		}
	}
	return w.Close()
}

// addZipSlipEntry rewrites the .aix adding an assets entry that
// traverses out of the destination directory.
func addZipSlipEntry(t *testing.T, aixPath string) error {
	t.Helper()
	// Read the existing entries, then rewrite the zip with an extra one.
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return err
	}
	type entry struct {
		name string
		data []byte
	}
	var entries []entry
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			r.Close()
			return err
		}
		var buf strings.Builder
		if _, err := io.Copy(&buf, rc); err != nil {
			rc.Close()
			r.Close()
			return err
		}
		rc.Close()
		entries = append(entries, entry{f.Name, []byte(buf.String())})
	}
	r.Close()
	entries = append(entries, entry{"TestExt/assets/../../evil.txt", []byte("pwned")})
	f, err := os.Create(aixPath)
	if err != nil {
		return err
	}
	defer f.Close()
	w := zip.NewWriter(f)
	defer w.Close()
	for _, e := range entries {
		cw, err := w.Create(e.name)
		if err != nil {
			return err
		}
		if _, err := cw.Write(e.data); err != nil {
			return err
		}
	}
	return w.Close()
}
