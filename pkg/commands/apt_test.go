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

func TestMergeFactorypath(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"

	// The author's own processors survive the merge; the check
	// jar is added exactly once.
	existing := `<?xml version="1.0" encoding="UTF-8"?>
<factorypath>
    <factorypathentry kind="EXTJAR" id="/opt/other/lombok.jar" enabled="true" runInBatchMode="false"/>
    <factorypathentry kind="PLUGIN" id="org.eclipse.jdt.apt.core" enabled="true" runInBatchMode="false"/>
</factorypath>
`
	merged, err := mergeFactorypath([]byte(existing), jar)
	if err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	for _, want := range []string{
		`id="/opt/other/lombok.jar"`,
		`id="org.eclipse.jdt.apt.core"`,
		`id="` + jar + `"`,
	} {
		if !strings.Contains(string(merged), want) {
			t.Fatalf("merged factorypath missing %q:\n%s", want, merged)
		}
	}
	if n := strings.Count(string(merged), "aixfy-category-check.jar"); n != 1 {
		t.Fatalf("check jar appears %d times, want 1:\n%s", n, merged)
	}

	// A stale check-jar path is replaced, not duplicated: the
	// stale entry is the jar under tools/ at a moved install's
	// root, which is what the tool itself wrote there.
	stale := strings.Replace(existing, "/opt/other/lombok.jar", "/old/install/tools/aixfy-category-check.jar", 1)
	merged, err = mergeFactorypath([]byte(stale), jar)
	if err != nil {
		t.Fatalf("merge with stale entry failed: %v", err)
	}
	if strings.Contains(string(merged), "/old/install/tools/aixfy-category-check.jar") {
		t.Fatalf("stale check-jar path survived the merge:\n%s", merged)
	}
	if n := strings.Count(string(merged), "aixfy-category-check.jar"); n != 1 {
		t.Fatalf("check jar appears %d times after replacing stale, want 1:\n%s", n, merged)
	}

	// Merging twice yields the same bytes.
	again, err := mergeFactorypath(merged, jar)
	if err != nil {
		t.Fatalf("second merge failed: %v", err)
	}
	if string(again) != string(merged) {
		t.Fatalf("merge is not idempotent:\nfirst:\n%s\nsecond:\n%s", merged, again)
	}

	// checkJar == "" removes the check-jar entries and keeps the rest.
	stripped, err := mergeFactorypath(merged, "")
	if err != nil {
		t.Fatalf("strip merge failed: %v", err)
	}
	if strings.Contains(string(stripped), "aixfy-category-check.jar") {
		t.Fatalf("check jar survived the strip merge:\n%s", stripped)
	}
	if !strings.Contains(string(stripped), `id="org.eclipse.jdt.apt.core"`) {
		t.Fatalf("other entries lost in the strip merge:\n%s", stripped)
	}

	// Missing file yields the fresh single-entry content.
	fresh, err := mergeFactorypath(nil, jar)
	if err != nil {
		t.Fatalf("merge of missing file failed: %v", err)
	}
	if string(fresh) != dotFactorypath(jar) {
		t.Fatalf("fresh merge differs from dotFactorypath:\n%s", fresh)
	}

	// Malformed XML is an error; the file is left untouched.
	if _, err := mergeFactorypath([]byte("<factorypath><oops"), jar); err == nil {
		t.Fatalf("malformed factorypath merged without error")
	}
	if _, err := mergeFactorypath([]byte("<project></project>"), jar); err == nil {
		t.Fatalf("non-factorypath root merged without error")
	}
}

func TestMergeAptPrefs(t *testing.T) {
	// The author's own options survive; owned keys are set.
	existing := `# Eclipse APT prefs
eclipse.preferences.version=1
org.eclipse.jdt.apt.aptEnabled=false
org.eclipse.jdt.apt.genSrcDir=.apt_generated_tests
processorOptions/com.example.opt=value123
`
	merged := mergeAptPrefs([]byte(existing))
	for _, want := range []string{
		"# Eclipse APT prefs",
		"org.eclipse.jdt.apt.aptEnabled=true",
		"org.eclipse.jdt.apt.genSrcDir=.apt_generated",
		"org.eclipse.jdt.apt.reconcileEnabled=true",
		"processorOptions/com.example.opt=value123",
	} {
		if !strings.Contains(string(merged), want) {
			t.Fatalf("merged prefs missing %q:\n%s", want, merged)
		}
	}
	if strings.Contains(string(merged), "aptEnabled=false") {
		t.Fatalf("owned key kept the author's value:\n%s", merged)
	}
	if strings.Contains(string(merged), "genSrcDir=.apt_generated_tests") {
		t.Fatalf("owned key kept the author's value:\n%s", merged)
	}

	// Merging twice yields the same bytes.
	if again := mergeAptPrefs(merged); string(again) != string(merged) {
		t.Fatalf("prefs merge is not idempotent:\n%s\n%s", merged, again)
	}

	// Missing file yields the fresh content.
	if got := mergeAptPrefs(nil); string(got) != aptPrefsContent {
		t.Fatalf("fresh prefs merge differs from aptPrefsContent:\n%s", got)
	}
}

func TestEnsureAixfyAnnotationProfile(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	otherJar := "/old/install/tools/aixfy-category-check.jar"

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

	// Conflicting named children are REPLACED, not duplicated:
	// one sourceOutputDir and one outputRelativeToContentRoot,
	// carrying this tool's values.
	conflicting := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="/opt/other/lombok.jar" />
          <entry name="` + otherJar + `" />
        </processorPath>
        <sourceOutputDir name="generated-sources/apt" />
        <outputRelativeToContentRoot value="false" />
        <module name="other-module" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
	merged, err = ensureAixfyAnnotationProfile([]byte(conflicting), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(merged), "<sourceOutputDir") != 1 || !strings.Contains(string(merged), `<sourceOutputDir name=".apt_generated" />`) {
		t.Fatalf("sourceOutputDir not replaced exactly once:\n%s", merged)
	}
	if strings.Count(string(merged), "<outputRelativeToContentRoot") != 1 || !strings.Contains(string(merged), `<outputRelativeToContentRoot value="true" />`) {
		t.Fatalf("outputRelativeToContentRoot not replaced exactly once:\n%s", merged)
	}
	// The author's other processor survives; the stale check-jar
	// path is replaced, not duplicated.
	if !strings.Contains(string(merged), `<entry name="/opt/other/lombok.jar" />`) {
		t.Fatalf("other processor lost by the merge:\n%s", merged)
	}
	if strings.Contains(string(merged), otherJar) {
		t.Fatalf("stale check-jar path survived the merge:\n%s", merged)
	}
	if strings.Count(string(merged), "aixfy-category-check.jar") != 1 {
		t.Fatalf("check jar appears %d times, want 1:\n%s", strings.Count(string(merged), "aixfy-category-check.jar"), merged)
	}

	// Namespaced XML is refused, never rewritten prefix-less.
	namespaced := `<?xml version="1.0" encoding="UTF-8"?>
<x:project xmlns:x="http://example.invalid/x" version="4">
</x:project>
`
	if _, err := ensureAixfyAnnotationProfile([]byte(namespaced), jar, "my-ext"); err == nil {
		t.Fatal("expected an error for namespaced XML")
	}
	if _, err := mergeFactorypath([]byte(namespaced), jar); err == nil {
		t.Fatal("expected an error for namespaced factorypath")
	}
}

func TestStripCategoryCheckFromCompilerXml(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	dir := t.TempDir()
	ideaDir := filepath.Join(dir, ".idea")
	if err := os.MkdirAll(ideaDir, 0755); err != nil {
		t.Fatal(err)
	}
	existing := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="/opt/other/lombok.jar" />
          <entry name="` + jar + `" />
        </processorPath>
        <module name="my-ext" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
	if err := os.WriteFile(filepath.Join(ideaDir, "compiler.xml"), []byte(existing), 0644); err != nil {
		t.Fatal(err)
	}
	if !stripCategoryCheckFromCompilerXml(ideaDir, nil) {
		t.Fatal("strip reported no change")
	}
	got, err := os.ReadFile(filepath.Join(ideaDir, "compiler.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "aixfy-category-check.jar") {
		t.Fatalf("check jar survived the strip:\n%s", got)
	}
	if !strings.Contains(string(got), `<entry name="/opt/other/lombok.jar" />`) || !strings.Contains(string(got), `<module name="my-ext" />`) {
		t.Fatalf("other settings lost by the strip:\n%s", got)
	}
	// A second strip reports no change.
	if stripCategoryCheckFromCompilerXml(ideaDir, nil) {
		t.Fatal("second strip reported a change")
	}
	// A missing file reports no change, no error.
	if stripCategoryCheckFromCompilerXml(filepath.Join(dir, "nope"), nil) {
		t.Fatal("strip of a missing file reported a change")
	}
}

func TestResolveCategoryCheckJarStripsStaleWiring(t *testing.T) {
	projectDir := t.TempDir()
	root := ideRepoRoot(t)
	// Tool tree WITHOUT tools/: the check jar cannot resolve,
	// so the wiring must be stripped, not refreshed.
	for _, d := range []string{"platform", "runtime", "compilers", "optimizers"} {
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(projectDir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(projectDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	// Eclipse files with the author's own entries plus stale
	// check-jar wiring.
	if err := os.WriteFile(filepath.Join(projectDir, ".classpath"), []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<classpath>\n  <classpathentry kind=\"src\" path=\"src\"/>\n</classpath>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	jar := "/old/install/tools/aixfy-category-check.jar"
	if err := os.WriteFile(filepath.Join(projectDir, ".factorypath"), []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<factorypath>\n    <factorypathentry kind=\"EXTJAR\" id=\"/opt/other/lombok.jar\" enabled=\"true\" runInBatchMode=\"false\"/>\n    <factorypathentry kind=\"EXTJAR\" id=\""+jar+"\" enabled=\"true\" runInBatchMode=\"false\"/>\n</factorypath>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ideaDir := filepath.Join(projectDir, ".idea")
	if err := os.MkdirAll(ideaDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ideaDir, "compiler.xml"), []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<project version=\"4\">\n  <component name=\"CompilerConfiguration\">\n    <annotationProcessing>\n      <profile name=\"Aixfy annotation processors\" enabled=\"true\">\n        <processorPath useClasspath=\"false\">\n          <entry name=\""+jar+"\" />\n        </processorPath>\n        <module name=\"my-ext\" />\n      </profile>\n    </annotationProcessing>\n  </component>\n</project>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, lgr, lib)
	// Resolution fails (no tools/ dir) and is memoized.
	path, failed := dc.resolveCategoryCheckJar()
	if path != "" || !failed {
		t.Fatalf("expected failed resolution, got path=%q failed=%v", path, failed)
	}
	path2, failed2 := dc.resolveCategoryCheckJar()
	if path2 != path || failed2 != failed || !dc.checkJarResolved {
		t.Fatalf("resolution was not memoized: %q/%v vs %q/%v", path, failed, path2, failed2)
	}
	if err := dc.updateEclipseClasspath(nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatal(err)
	}
	fp, err := os.ReadFile(filepath.Join(projectDir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fp), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived in .factorypath:\n%s", fp)
	}
	if !strings.Contains(string(fp), "/opt/other/lombok.jar") {
		t.Fatalf("Lombok entry lost from .factorypath:\n%s", fp)
	}
	cx, err := os.ReadFile(filepath.Join(ideaDir, "compiler.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cx), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived in compiler.xml:\n%s", cx)
	}
	if !strings.Contains(string(cx), `<module name="my-ext" />`) {
		t.Fatalf("module lost from compiler.xml:\n%s", cx)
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
	// The check jar lives under tools/ — compare in slash form,
	// or the path's backslashes on Windows never match the
	// suffix.
	if !strings.HasSuffix(filepath.ToSlash(jar), "tools/aixfy-category-check.jar") {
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
		{"BadUninit", `@DesignerComponent(version = 1, description = "x", category = ComponentCategory.UNINITIALIZED)`, "has category UNINITIALIZED"},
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

// TestCategoryCheckProcessorJavacReportsEveryBadComponent: two bad
// components in one compile must BOTH be reported, not just the
// first — the build-time pre-validation has the same rule, and the
// check jar shares its wording and mirror-based read.
func TestCategoryCheckProcessorJavacReportsEveryBadComponent(t *testing.T) {
	javac, err := exec.LookPath("javac")
	if err != nil {
		t.Skip("no javac on PATH")
	}
	root := ideRepoRoot(t)
	jar := filepath.Join(root, "tools", "aixfy-category-check.jar")
	if _, err := os.Stat(jar); err != nil {
		t.Fatalf("check jar missing: %s", jar)
	}
	classpath := filepath.Join(root, "runtime", "AndroidRuntime.jar") + string(os.PathListSeparator) + filepath.Join(root, "runtime", "annotations.jar")
	dir := t.TempDir()
	mk := func(name, annotation string) string {
		src := `package check;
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
		p := filepath.Join(dir, name+".java")
		if err := os.WriteFile(p, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := mk("FirstBad", `@DesignerComponent(version = 1, description = "x", category = ComponentCategory.LAYOUT)`)
	second := mk("SecondBad", `@Component(version = 1, description = "x", category = ComponentCategory.STORAGE)`)
	cmd := exec.Command(javac,
		"-cp", classpath,
		"-processorpath", jar,
		"-processor", "com.riaddeveloper.aixfy.categorycheck.CategoryCheckProcessor",
		"-proc:only", "-d", dir, first, second)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected a compile error, got none")
	}
	for _, want := range []string{"FirstBad", "has category LAYOUT", "SecondBad", "has category STORAGE"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}
