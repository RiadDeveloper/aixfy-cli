package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

func TestDotClasspathSourcesAsAttributes(t *testing.T) {
	out := dotClasspath(
		[]string{"/libs/foo-1.0.jar", "/libs/bar-2.0.jar"},
		map[string]string{"/libs/foo-1.0.jar": "/libs/foo-1.0-sources.jar"},
	)

	// Sources attach to their binary entry, never as entries of their own.
	if !strings.Contains(out, `<classpathentry kind="lib" path="/libs/foo-1.0.jar" sourcepath="/libs/foo-1.0-sources.jar"/>`) {
		t.Errorf("binary entry has no sourcepath attribute:\n%s", out)
	}
	if strings.Contains(out, `kind="lib" path="/libs/foo-1.0-sources.jar"`) {
		t.Errorf("sources jar appears as its own entry:\n%s", out)
	}
	if !strings.Contains(out, `<classpathentry kind="lib" path="/libs/bar-2.0.jar"/>`) {
		t.Errorf("entry without sources lost its plain form:\n%s", out)
	}
	if n := strings.Count(out, `kind="lib"`); n != 2 {
		t.Errorf("want 2 lib entries, got %d:\n%s", n, out)
	}

	// Fixed entries unchanged.
	for _, want := range []string{
		`<classpathentry kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"/>`,
		`<classpathentry kind="src" path="src/" />`,
		`<classpathentry kind="output" path=".AIXFY/bin"/>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing fixed entry %q:\n%s", want, out)
		}
	}
}

func TestDotClasspathDedupes(t *testing.T) {
	out := dotClasspath(
		[]string{"/libs/foo-1.0.jar", "/libs/foo-1.0.jar", "/libs/bar-2.0.jar"},
		map[string]string{"/libs/foo-1.0.jar": "/libs/foo-1.0-sources.jar"},
	)
	if n := strings.Count(out, `path="/libs/foo-1.0.jar"`); n != 1 {
		t.Errorf("duplicate jar emitted %d times, want 1:\n%s", n, out)
	}
}

func TestIjImlXmlKotlinFacet(t *testing.T) {
	withFacet := ijImlXml([]string{"provided-deps", "local-deps"}, true)
	if !strings.Contains(withFacet, `<facet type="kotlin-language" name="Kotlin">`) {
		t.Errorf("kotlin=true has no Kotlin facet:\n%s", withFacet)
	}
	if !strings.Contains(withFacet, `<component name="FacetManager">`) {
		t.Errorf("kotlin=true has no FacetManager component:\n%s", withFacet)
	}

	withoutFacet := ijImlXml([]string{"provided-deps", "local-deps"}, false)
	if strings.Contains(withoutFacet, "kotlin-language") || strings.Contains(withoutFacet, "FacetManager") {
		t.Errorf("kotlin=false must not mention Kotlin:\n%s", withoutFacet)
	}
}

func TestKotlinCreateConfig(t *testing.T) {
	cfg := kotlinCreateConfig()
	if !cfg.Kotlin.Enabled {
		t.Error("Kotlin not enabled")
	}
	if cfg.Kotlin.CompilerVersion != utils.DefaultKtVersion {
		t.Errorf("CompilerVersion = %q, want %q", cfg.Kotlin.CompilerVersion, utils.DefaultKtVersion)
	}
	want := services.KotlinGroupId + ":kotlin-stdlib:" + utils.DefaultKtVersion
	if len(cfg.CompileTime) != 1 || cfg.CompileTime[0] != want {
		t.Errorf("CompileTime = %v, want [%s]", cfg.CompileTime, want)
	}
}

func testDepsCommand(t *testing.T, dir string) *DepsCommand {
	t.Helper()
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return &DepsCommand{fs: fs, lgr: lgr}
}

func TestUpdateEclipseClasspathDedupesAndAttachesSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".classpath"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)

	// Same jar twice (provided + extension, as KtDeps had for
	// kotlin-stdlib) with a sources jar on one copy.
	jar := "/libs/kotlin-stdlib-1.9.24.jar"
	provided := []resolver.Artifact{
		{Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:1.9.24", ArtifactFile: jar, Packaging: "jar", SourcesJar: "/libs/kotlin-stdlib-1.9.24-sources.jar"},
	}
	extension := []resolver.Artifact{
		{Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:1.9.24", ArtifactFile: jar, Packaging: "jar"},
	}
	if err := dc.updateEclipseClasspath(provided, extension); err != nil {
		t.Fatalf("updateEclipseClasspath: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(dir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), `path="/libs/kotlin-stdlib-1.9.24.jar"`); n != 1 {
		t.Errorf("jar emitted %d times, want 1:\n%s", n, out)
	}
	if !strings.Contains(string(out), `sourcepath="/libs/kotlin-stdlib-1.9.24-sources.jar"`) {
		t.Errorf("no sourcepath attribute:\n%s", out)
	}
	if strings.Contains(string(out), `kind="lib" path="/libs/kotlin-stdlib-1.9.24-sources.jar"`) {
		t.Errorf("sources jar appears as its own entry:\n%s", out)
	}
}

func TestUpdateEclipseClasspathNoFile(t *testing.T) {
	// Not an Eclipse project: no .classpath, no error, nothing created.
	dir := t.TempDir()
	dc := testDepsCommand(t, dir)
	if err := dc.updateEclipseClasspath(nil, nil); err != nil {
		t.Fatalf("updateEclipseClasspath: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".classpath")); !os.IsNotExist(err) {
		t.Error(".classpath was created for a non-Eclipse project")
	}
}

func TestUpdateIntellijLibIndexPrunesStale(t *testing.T) {
	dir := t.TempDir()
	libsDir := filepath.Join(dir, ".idea", "libraries")
	if err := os.MkdirAll(libsDir, 0755); err != nil {
		t.Fatal(err)
	}
	// Stale versioned files, a current one, a hand-kept file, and the
	// two files the tool itself generates.
	for _, name := range []string{
		"com_example_foo_0_9_0.xml", // stale version of the current dep
		"org_jetbrains_annotations_13_0.xml",
		"local-deps.xml",
		"notes.txt", // not xml: never touched
	} {
		if err := os.WriteFile(filepath.Join(libsDir, name), []byte("old"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	imlPath := filepath.Join(dir, ".idea", "test.iml")
	if err := os.WriteFile(imlPath, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	ext := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0.0", ArtifactFile: "/libs/foo-1.0.0.jar", Packaging: "jar", SourcesJar: "/libs/foo-1.0.0-sources.jar"},
	}
	if err := dc.updateIntellijLibIndex(nil, ext); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}

	for _, gone := range []string{"com_example_foo_0_9_0.xml", "org_jetbrains_annotations_13_0.xml"} {
		if _, err := os.Stat(filepath.Join(libsDir, gone)); !os.IsNotExist(err) {
			t.Errorf("stale library file %s was not pruned", gone)
		}
	}
	for _, kept := range []string{"com_example_foo_1_0_0.xml", "provided-deps.xml", "local-deps.xml", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(libsDir, kept)); err != nil {
			t.Errorf("file %s should still exist: %v", kept, err)
		}
	}

	// .iml rewritten from libNames, without a Kotlin facet (no config).
	iml, err := os.ReadFile(imlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(iml), `<orderEntry type="library" name="com.example:foo:1.0.0" level="project" />`) {
		t.Errorf(".iml missing extension lib entry:\n%s", iml)
	}
	if strings.Contains(string(iml), "kotlin-language") {
		t.Errorf(".iml has a Kotlin facet without a Kotlin config:\n%s", iml)
	}
}

func TestUpdateIntellijLibIndexKotlinFacet(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	// Kotlin on via kotlin_version, like the yml create writes.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("kotlin_version: '1.9.24'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	imlPath := filepath.Join(dir, ".idea", "test.iml")
	if err := os.WriteFile(imlPath, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	iml, err := os.ReadFile(imlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(iml), `<facet type="kotlin-language" name="Kotlin">`) {
		t.Errorf(".iml missing Kotlin facet for a Kotlin project:\n%s", iml)
	}
}

func TestUpdateEclipseClasspathRelativizesInProjectJars(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".classpath"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)

	// A jar inside the project (local dep) must be written relative
	// — .classpath lib entries are project-relative by format —
	// while a jar outside it stays absolute.
	inJar := filepath.Join(dir, "deps", "local-1.0.jar")
	inSrc := filepath.Join(dir, "deps", "local-1.0-sources.jar")
	provided := []resolver.Artifact{
		{Coordinate: "com.example:local:1.0", ArtifactFile: inJar, Packaging: "jar", SourcesJar: inSrc},
	}
	extension := []resolver.Artifact{
		{Coordinate: "com.example:out:1.0", ArtifactFile: "/libs/out-1.0.jar", Packaging: "jar"},
	}
	if err := dc.updateEclipseClasspath(provided, extension); err != nil {
		t.Fatalf("updateEclipseClasspath: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(dir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `kind="lib" path="deps/local-1.0.jar" sourcepath="deps/local-1.0-sources.jar"`) {
		t.Errorf("in-project jar not relativized:\n%s", out)
	}
	if !strings.Contains(string(out), `kind="lib" path="/libs/out-1.0.jar"`) {
		t.Errorf("outside jar not kept absolute:\n%s", out)
	}
}
