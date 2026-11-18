package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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

	if err := ScaffoldConfigs(projectDir, "MyExt", []string{"me"}, "1.0", 7, true,
		nil, nil, []string{inJar, outJar}, []string{inSrc}, nil); err != nil {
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
		`<classpathentry kind="output" path=".AIXFY/bin"/>`,
		`<classpathentry kind="lib" path="deps/foo-1.0.jar" sourcepath="deps/foo-1.0-sources.jar"/>`,
		`<classpathentry kind="lib" path="/libs/bar-1.0.jar"/>`,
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
