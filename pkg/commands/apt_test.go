package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// The typing-time category check: the editor files point the
// editors' annotation processing at tools/aixfy-category-check.jar,
// and the jar itself refuses a wrong category with the build's
// exact wording.

func TestIjCompilerXml(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	got := ijCompilerXml(jar, "my-ext")
	for _, want := range []string{
		`name="Aixfy annotation processors"`,
		`<processorPath useClasspath="false">`,
		`<entry name="` + jar + `" />`,
		`<module name="my-ext" />`,
		`<profile default="true" name="Default" enabled="true" />`,
		`<sourceOutputDir name=".apt_generated" />`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("compiler.xml missing %q:\n%s", want, got)
		}
	}
	// Well-formed: the merge parses the template back without error.
	if _, err := ensureAixfyAnnotationProfile([]byte(got), jar, "my-ext"); err != nil {
		t.Fatalf("template does not merge cleanly: %v", err)
	}
}

func TestDotFactorypath(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	got := dotFactorypath(jar)
	for _, want := range []string{
		`<factorypathentry kind="EXTJAR" id="` + jar + `" enabled="true" runInBatchMode="false"/>`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("factorypath missing %q:\n%s", want, got)
		}
	}
}

func TestAptPrefsContent(t *testing.T) {
	for _, want := range []string{
		"eclipse.preferences.version=1",
		"org.eclipse.jdt.apt.aptEnabled=true",
		"org.eclipse.jdt.apt.genSrcDir=.apt_generated",
		"org.eclipse.jdt.apt.reconcileEnabled=true",
	} {
		if !strings.Contains(aptPrefsContent, want) {
			t.Fatalf("apt prefs missing %q:\n%s", want, aptPrefsContent)
		}
	}
}

func TestEnsureAixfyAnnotationProfile(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	otherJar := "/old/path/aixfy-category-check.jar"

	// An existing file with other compiler settings: they survive,
	// and the profile is added.
	existing := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <bytecodeTargetLevel target="8" />
  </component>
  <component name="JavacSettings">
    <option name="ADDITIONAL_OPTIONS_OVERRIDE">
      <value>
        <list>
          <option value="-Xlint:all" />
        </list>
      </value>
    </option>
  </component>
</project>
`
	merged, err := ensureAixfyAnnotationProfile([]byte(existing), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<bytecodeTargetLevel target="8" />`,
		`<option value="-Xlint:all" />`,
		`name="Aixfy annotation processors"`,
		`<entry name="` + jar + `" />`,
		`<module name="my-ext" />`,
	} {
		if !strings.Contains(string(merged), want) {
			t.Fatalf("merged compiler.xml missing %q:\n%s", want, merged)
		}
	}

	// Merging the template itself is a no-op (idempotent).
	again, err := ensureAixfyAnnotationProfile(merged, jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(merged) {
		t.Fatalf("merge is not idempotent:\nfirst:\n%s\nsecond:\n%s", merged, again)
	}

	// A stale profile: the jar path refreshes, the other module
	// listed in the profile stays listed, and this module is added.
	stale := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile default="true" name="Default" enabled="true" />
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="` + otherJar + `" />
        </processorPath>
        <sourceOutputDir name=".apt_generated" />
        <module name="other-module" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
	merged, err = ensureAixfyAnnotationProfile([]byte(stale), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(merged), otherJar) {
		t.Fatalf("stale jar path survived the merge:\n%s", merged)
	}
	for _, want := range []string{
		`<entry name="` + jar + `" />`,
		`<module name="other-module" />`,
		`<module name="my-ext" />`,
		`<sourceTestOutputDir name=".apt_generated_tests" />`,
		`<outputRelativeToContentRoot value="true" />`,
	} {
		if !strings.Contains(string(merged), want) {
			t.Fatalf("merged compiler.xml missing %q:\n%s", want, merged)
		}
	}
	if strings.Count(string(merged), `<sourceOutputDir name=".apt_generated" />`) != 1 {
		t.Fatalf("sourceOutputDir duplicated by the merge:\n%s", merged)
	}

	// No CompilerConfiguration component at all: it is created.
	bare := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
</project>
`
	merged, err = ensureAixfyAnnotationProfile([]byte(bare), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), `name="CompilerConfiguration"`) ||
		!strings.Contains(string(merged), `<entry name="`+jar+`" />`) {
		t.Fatalf("merge did not create the component/profile:\n%s", merged)
	}

	// Comments survive the merge.
	withComment := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <!-- hand-added note -->
  <component name="CompilerConfiguration">
  </component>
</project>
`
	merged, err = ensureAixfyAnnotationProfile([]byte(withComment), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), "<!-- hand-added note -->") {
		t.Fatalf("comment lost by the merge:\n%s", merged)
	}

	// Malformed XML and a wrong root are errors, never a rewrite.
	if _, err := ensureAixfyAnnotationProfile([]byte("<project><component>"), jar, "my-ext"); err == nil {
		t.Fatal("expected an error for malformed XML")
	}
	if _, err := ensureAixfyAnnotationProfile([]byte("<foo></foo>"), jar, "my-ext"); err == nil {
		t.Fatal("expected an error for a non-<project> root")
	}
}

func TestAptFilesEndToEnd(t *testing.T) {
	projectDir := t.TempDir()
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, projectDir)
	lgr := services.NewLogger()
	fs, err := services.NewFileService(projectDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, lgr, lib)
	if err := dc.ensureEditorFiles(nil, nil, editorAll); err != nil {
		t.Fatal(err)
	}
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := dc.updateEclipseClasspath(nil, nil); err != nil {
		t.Fatal(err)
	}

	// The check jar resolves out of the symlinked tool tree.
	jar, err := lib.CategoryCheckJar()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(jar, "tools/aixfy-category-check.jar") {
		t.Fatalf("unexpected check jar path: %s", jar)
	}

	compilerXml, err := os.ReadFile(filepath.Join(projectDir, ".idea", "compiler.xml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`name="Aixfy annotation processors"`,
		filepath.ToSlash(jar),
	} {
		if !strings.Contains(string(compilerXml), want) {
			t.Fatalf("compiler.xml missing %q:\n%s", want, compilerXml)
		}
	}
	// The profile's module is the project's own module.
	entries, err := os.ReadDir(filepath.Join(projectDir, ".idea"))
	if err != nil {
		t.Fatal(err)
	}
	var iml string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".iml" {
			iml = strings.TrimSuffix(e.Name(), ".iml")
		}
	}
	if iml == "" {
		t.Fatal("no .iml file written")
	}
	if !strings.Contains(string(compilerXml), `<module name="`+iml+`" />`) {
		t.Fatalf("compiler.xml does not list module %q:\n%s", iml, compilerXml)
	}

	factorypath, err := os.ReadFile(filepath.Join(projectDir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(factorypath), filepath.ToSlash(jar)) {
		t.Fatalf(".factorypath does not reference the check jar:\n%s", factorypath)
	}

	prefs, err := os.ReadFile(filepath.Join(projectDir, ".settings", "org.eclipse.jdt.apt.core.prefs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(prefs), "org.eclipse.jdt.apt.aptEnabled=true") {
		t.Fatalf("apt prefs do not enable annotation processing:\n%s", prefs)
	}

	// The check jar is NOT on any compile classpath: it is a build
	// tool, not a compile dependency.
	classpath, err := os.ReadFile(filepath.Join(projectDir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(classpath), "aixfy-category-check") {
		t.Fatalf(".classpath must not list the check jar:\n%s", classpath)
	}
}

// TestCategoryCheckProcessorJavac runs the real check jar through
// javac's annotation processing on small fixtures: a wrong category
// fails with the build's exact wording, a right one and an unset
// one compile clean. Skipped where no javac is on PATH.
func TestCategoryCheckProcessorJavac(t *testing.T) {
	javac, err := exec.LookPath("javac")
	if err != nil {
		t.Skip("no javac on PATH")
	}
	root := ideRepoRoot(t)
	jar := filepath.Join(root, "tools", "aixfy-category-check.jar")
	if _, err := os.Stat(jar); err != nil {
		t.Fatalf("check jar missing: %s", jar)
	}
	androidRT := filepath.Join(root, "runtime", "AndroidRuntime.jar")
	// @DesignerComponent lives in AndroidRuntime.jar; the short
	// alias @Component lives in annotations.jar — the build
	// classpath carries both, so the test does too.
	annotationsJar := filepath.Join(root, "runtime", "annotations.jar")
	classpath := androidRT + string(os.PathListSeparator) + annotationsJar
	dir := t.TempDir()

	component := func(pkg, name, annotation string) string {
		return `package ` + pkg + `;
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.Component;
import com.google.appinventor.components.common.ComponentCategory;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
import com.google.appinventor.components.runtime.ComponentContainer;
` + annotation + `
public class ` + name + ` extends AndroidNonvisibleComponent {
    public ` + name + `(ComponentContainer c) { super(c.$form()); }
}
`
	}
	cases := []struct {
		name       string
		annotation string
		wantErr    string // "" means the compile must succeed
	}{
		{"BadLayout", `@DesignerComponent(version = 1, description = "x", category = ComponentCategory.LAYOUT)`, "has category LAYOUT"},
		{"BadStorage", `@Component(version = 1, description = "x", category = ComponentCategory.STORAGE)`, "has category STORAGE"},
		{"GoodExt", `@DesignerComponent(version = 1, description = "x", category = ComponentCategory.EXTENSION)`, ""},
		{"GoodUnset", `@DesignerComponent(version = 1, description = "x")`, ""},
	}
	for _, tc := range cases {
		src := filepath.Join(dir, tc.name+".java")
		if err := os.WriteFile(src, []byte(component("check", tc.name, tc.annotation)), 0644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(javac,
			"-cp", classpath,
			"-processorpath", jar,
			"-processor", "com.riaddeveloper.aixfy.categorycheck.CategoryCheckProcessor",
			"-proc:only", "-d", dir, src)
		out, err := cmd.CombinedOutput()
		if tc.wantErr == "" {
			if err != nil {
				t.Fatalf("%s: expected a clean compile, got %v:\n%s", tc.name, err, out)
			}
			continue
		}
		if err == nil {
			t.Fatalf("%s: expected a compile error, got none", tc.name)
		}
		if !strings.Contains(string(out), tc.wantErr) ||
			!strings.Contains(string(out), "must be ComponentCategory.EXTENSION") {
			t.Fatalf("%s: error did not carry the category message:\n%s", tc.name, out)
		}
	}
}
