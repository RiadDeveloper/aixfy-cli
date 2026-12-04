package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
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
		`<classpathentry kind="output" path=".AIXFY/build/classes"/>`,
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

func TestIjImlXmlEscapesLibraryNames(t *testing.T) {
	// C15: a library name carrying XML-special characters must be
	// escaped, not interpolated raw into the attribute.
	out := ijImlXml([]string{`we"ird&lib<name>`}, false, 8)
	if !strings.Contains(out, `name="we&#34;ird&amp;lib&lt;name&gt;"`) {
		t.Errorf("library name not escaped:\n%s", out)
	}
	if strings.Contains(out, `name="we"ird`) {
		t.Errorf("raw quote leaked into attribute:\n%s", out)
	}

	// Normal names stay byte-identical.
	normal := ijImlXml([]string{"provided-deps", "local-deps"}, false, 8)
	if !strings.Contains(normal, `name="provided-deps"`) || !strings.Contains(normal, `name="local-deps"`) {
		t.Errorf("normal names changed:\n%s", normal)
	}
}

func TestIjImlXmlKotlinFacet(t *testing.T) {
	withFacet := ijImlXml([]string{"provided-deps", "local-deps"}, true, 8)
	if !strings.Contains(withFacet, `<facet type="kotlin-language" name="Kotlin">`) {
		t.Errorf("kotlin=true has no Kotlin facet:\n%s", withFacet)
	}
	if !strings.Contains(withFacet, `<component name="FacetManager">`) {
		t.Errorf("kotlin=true has no FacetManager component:\n%s", withFacet)
	}

	withoutFacet := ijImlXml([]string{"provided-deps", "local-deps"}, false, 8)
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
	// The stdlib is no longer a compile_time entry: the template
	// declares it under `dependencies:` (bundled — MIT ships no
	// kotlin), so the create-time config must not carry it either.
	if len(cfg.CompileTime) != 0 {
		t.Errorf("CompileTime = %v, want empty (stdlib lives under dependencies:)", cfg.CompileTime)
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
	// kotlin-stdlib) with a sources jar on one copy. B8R3-01:
	// both jars must really exist on disk — a missing binary
	// jar is a stale box entry and is skipped, not written.
	// They live outside the project dir, so the entries stay
	// absolute (see below).
	libsDir := t.TempDir()
	jar := filepath.Join(libsDir, "kotlin-stdlib-2.4.21.jar")
	src := filepath.Join(libsDir, "kotlin-stdlib-2.4.21-sources.jar")
	for _, p := range []string{jar, src} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Outside-project jars are written absolute (Abs + forward
	// slashes) — on Windows that is D:/libs/..., so derive the
	// expectation instead of hard-coding a Unix path.
	jarPath := absSlash(jar)
	srcPath := absSlash(src)
	provided := []resolver.Artifact{
		{Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", ArtifactFile: jar, Packaging: "jar", SourcesJar: src},
	}
	extension := []resolver.Artifact{
		{Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", ArtifactFile: jar, Packaging: "jar"},
	}
	if err := dc.updateEclipseClasspath(provided, extension); err != nil {
		t.Fatalf("updateEclipseClasspath: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(dir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), `path="`+jarPath+`"`); n != 1 {
		t.Errorf("jar emitted %d times, want 1:\n%s", n, out)
	}
	if !strings.Contains(string(out), `sourcepath="`+srcPath+`"`) {
		t.Errorf("no sourcepath attribute:\n%s", out)
	}
	if strings.Contains(string(out), `kind="lib" path="`+srcPath+`"`) {
		t.Errorf("sources jar appears as its own entry:\n%s", out)
	}
}

func TestUpdateIntellijLibIndexUsesLocalDeps(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	imlPath := filepath.Join(dir, ".idea", "test.iml")
	if err := os.WriteFile(imlPath, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	// B8R3-01: the jar must really exist on disk — a missing
	// binary jar is a stale box entry and is skipped, not written.
	fooJar := filepath.Join(t.TempDir(), "foo-1.0.0.jar")
	if err := os.WriteFile(fooJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0.0", ArtifactFile: fooJar, Packaging: "jar"},
	}
	if err := dc.updateIntellijLibIndex(nil, ext); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	iml, err := os.ReadFile(imlPath)
	if err != nil {
		t.Fatal(err)
	}
	// The library is named "local-deps" (create.go, and the library
	// file itself): the .iml must reference that name, never "deps",
	// which names no library and breaks IntelliJ's deps/ library.
	if !strings.Contains(string(iml), `<orderEntry type="library" name="local-deps" level="project" />`) {
		t.Errorf(".iml does not reference local-deps:\n%s", iml)
	}
	if strings.Contains(string(iml), `name="deps"`) {
		t.Errorf(".iml still references a nonexistent \"deps\" library:\n%s", iml)
	}
}

func TestUpdateIntellijLibIndexCreatesMissingIml(t *testing.T) {
	// .idea exists but no .iml: the index update must create one
	// instead of silently returning nil.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea", "libraries"), 0755); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".idea", "*.iml"))
	if err != nil || len(matches) != 1 {
		t.Fatalf(".iml files = %v, err %v, want exactly one", matches, err)
	}
	iml, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(iml), `name="local-deps"`) {
		t.Errorf("created .iml does not reference local-deps:\n%s", iml)
	}
}

func TestEnsureEditorFilesCreatesMissing(t *testing.T) {
	// A project with no IntelliJ/Eclipse files at all gets a
	// complete set.
	dir := t.TempDir()
	dc := testDepsCommand(t, dir)

	// B8R3-01: the jars must really exist on disk — a missing
	// binary jar is a stale box entry and is skipped, not
	// written. They live outside the project dir, so the
	// .classpath entries stay absolute (see below).
	libsDir := t.TempDir()
	provJar := filepath.Join(libsDir, "prov-1.0.jar")
	provSrc := filepath.Join(libsDir, "prov-1.0-sources.jar")
	fooJar := filepath.Join(libsDir, "foo-1.0.0.jar")
	for _, p := range []string{provJar, provSrc, fooJar} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:prov:1.0", ArtifactFile: provJar, Packaging: "jar", SourcesJar: provSrc},
	}
	extension := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0.0", ArtifactFile: fooJar, Packaging: "jar"},
	}
	if err := dc.ensureEditorFiles(provided, extension, editorAll); err != nil {
		t.Fatalf("ensureEditorFiles: %v", err)
	}

	for _, p := range []string{
		".idea/misc.xml",
		".idea/modules.xml",
		".idea/libraries/local-deps.xml",
		".idea/libraries/provided-deps.xml",
		".project",
		".classpath",
	} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("missing %s after ensureEditorFiles: %v", p, err)
		}
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".idea", "*.iml"))
	if err != nil || len(matches) != 1 {
		t.Fatalf(".iml files = %v, err %v, want exactly one", matches, err)
	}
	iml, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(iml), `name="local-deps"`) || !strings.Contains(string(iml), `name="provided-deps"`) {
		t.Errorf(".iml is missing library entries:\n%s", iml)
	}
	if !strings.Contains(string(iml), `name="com.example:foo:1.0.0"`) {
		t.Errorf(".iml is missing the extension library entry:\n%s", iml)
	}

	providedDeps, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(providedDeps), absSlash(provJar)) {
		t.Errorf("provided-deps.xml does not list the provided jar:\n%s", providedDeps)
	}

	classpath, err := os.ReadFile(filepath.Join(dir, ".classpath"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(classpath), `kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"`) {
		t.Errorf(".classpath has no JRE_CONTAINER entry:\n%s", classpath)
	}
	// Outside-project jars are written absolute — derive the
	// expectation from Abs (Windows: D:/libs/...) instead of
	// hard-coding a Unix path.
	if !strings.Contains(string(classpath), `path="`+absSlash(provJar)+`" sourcepath="`+absSlash(provSrc)+`"`) {
		t.Errorf(".classpath has no sourcepath attribute:\n%s", classpath)
	}
	if !strings.Contains(string(classpath), `path="`+absSlash(fooJar)+`"`) {
		t.Errorf(".classpath is missing the extension jar:\n%s", classpath)
	}

	modules, err := os.ReadFile(filepath.Join(dir, ".idea", "modules.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(modules), filepath.Base(matches[0])) {
		t.Errorf("modules.xml does not point at the .iml:\n%s", modules)
	}

	// Running it again is a no-op for existing files: a hand-edited
	// provided-deps.xml must survive (the update* calls, not the
	// ensure step, own rewrites).
	sentinel := "hand-edited"
	if err := os.WriteFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"), []byte(sentinel), 0644); err != nil {
		t.Fatal(err)
	}
	if err := dc.ensureEditorFiles(provided, extension, editorAll); err != nil {
		t.Fatalf("ensureEditorFiles (second run): %v", err)
	}
	again, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != sentinel {
		t.Errorf("ensureEditorFiles overwrote an existing file: %q", again)
	}
}

func TestEnsureEditorFilesWarnsOnClassesJarError(t *testing.T) {
	// NEW-11: a provided dependency whose classes jar cannot be
	// resolved must be warned about, not silently dropped from
	// provided-deps.xml — the same silent skip A-P2-11 fixed in
	// collectEditorJars. A "pom" artifact carries no classes and
	// is still skipped silently.
	dir := t.TempDir()
	dc := testDepsCommand(t, dir)

	// B8R3-01: the good jar must really exist on disk — a
	// missing binary jar is a stale box entry and is skipped,
	// not written.
	libsDir := t.TempDir()
	provJar := filepath.Join(libsDir, "prov-1.0.jar")
	provSrc := filepath.Join(libsDir, "prov-1.0-sources.jar")
	for _, p := range []string{provJar, provSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:prov:1.0", ArtifactFile: provJar, Packaging: "jar", SourcesJar: provSrc},
		{Coordinate: "com.example:weird:1.0", ArtifactFile: "/tmp/weird-1.0.bundle", Packaging: "bundle"},
		{Coordinate: "com.example:bom:1.0", ArtifactFile: "/tmp/bom-1.0.pom", Packaging: "pom"},
	}
	// IntelliJ only: the Eclipse branch would warn for the same
	// artifact through collectEditorJars (A-P2-11), so only the
	// IntelliJ path isolates the provided-deps.xml loop.
	var ensureErr error
	out := captureStdout(t, func() {
		ensureErr = dc.ensureEditorFiles(provided, nil, editorIntellij)
	})
	if ensureErr != nil {
		t.Fatalf("ensureEditorFiles: %v", ensureErr)
	}
	if !strings.Contains(out, "com.example:weird:1.0") {
		t.Errorf("no warning naming the skipped artifact, output:\n%s", out)
	}
	if strings.Contains(out, "com.example:bom:1.0") {
		t.Errorf("pom artifact was warned about, want it skipped silently:\n%s", out)
	}
	providedDeps, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(providedDeps), absSlash(provJar)) {
		t.Errorf("provided-deps.xml does not list the good provided jar:\n%s", providedDeps)
	}
	if strings.Contains(string(providedDeps), "weird") {
		t.Errorf("provided-deps.xml lists the unresolvable artifact:\n%s", providedDeps)
	}
}

func TestEnsureEditorFilesFillsPartial(t *testing.T) {
	// .idea exists but misc.xml/modules.xml/local-deps.xml/.iml are
	// missing, and .project exists without .classpath: each missing
	// file is filled in, present files are left alone.
	dir := t.TempDir()
	libsDir := filepath.Join(dir, ".idea", "libraries")
	if err := os.MkdirAll(libsDir, 0755); err != nil {
		t.Fatal(err)
	}
	sentinel := "keep-me"
	if err := os.WriteFile(filepath.Join(libsDir, "provided-deps.xml"), []byte(sentinel), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".project"), []byte(sentinel), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	if err := dc.ensureEditorFiles(nil, nil, editorAll); err != nil {
		t.Fatalf("ensureEditorFiles: %v", err)
	}
	for _, p := range []string{
		".idea/misc.xml",
		".idea/modules.xml",
		".idea/libraries/local-deps.xml",
		".classpath",
	} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("missing %s after ensureEditorFiles: %v", p, err)
		}
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".idea", "*.iml"))
	if err != nil || len(matches) != 1 {
		t.Fatalf(".iml files = %v, err %v, want exactly one", matches, err)
	}
	for _, p := range []string{
		filepath.Join(libsDir, "provided-deps.xml"),
		filepath.Join(dir, ".project"),
	} {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != sentinel {
			t.Errorf("ensureEditorFiles overwrote existing %s: %q", p, got)
		}
	}
	// The .iml reuses the project directory name when no .iml existed.
	wantIml := toParamCase(filepath.Base(dir)) + ".iml"
	if filepath.Base(matches[0]) != wantIml {
		t.Errorf(".iml = %s, want %s", filepath.Base(matches[0]), wantIml)
	}
}

func TestEnsureEditorFilesReusesExistingImlName(t *testing.T) {
	dir := t.TempDir()
	ideaDir := filepath.Join(dir, ".idea")
	if err := os.MkdirAll(ideaDir, 0755); err != nil {
		t.Fatal(err)
	}
	// A renamed .iml wins over the directory name.
	if err := os.WriteFile(filepath.Join(ideaDir, "my-module.iml"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	if err := dc.ensureEditorFiles(nil, nil, editorAll); err != nil {
		t.Fatalf("ensureEditorFiles: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(ideaDir, "*.iml"))
	if err != nil || len(matches) != 1 || filepath.Base(matches[0]) != "my-module.iml" {
		t.Fatalf(".iml files = %v, err %v, want only my-module.iml", matches, err)
	}
	modules, err := os.ReadFile(filepath.Join(ideaDir, "modules.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(modules), "my-module.iml") {
		t.Errorf("modules.xml does not point at the existing .iml:\n%s", modules)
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
	// two files the tool itself generates. The stale files carry
	// the aixfy marker (B2-L7): only files the tool generated are
	// pruned — a marker-less file is treated as hand-added and kept.
	for _, name := range []string{
		"com_example_foo_0_9_0.xml", // stale version of the current dep
		"org_jetbrains_annotations_13_0.xml",
		"local-deps.xml",
		"notes.txt", // not xml: never touched
	} {
		content := "old"
		if strings.HasSuffix(name, ".xml") && name != "local-deps.xml" {
			content = intellijLibXMLMarker + content
		}
		if err := os.WriteFile(filepath.Join(libsDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	imlPath := filepath.Join(dir, ".idea", "test.iml")
	if err := os.WriteFile(imlPath, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}

	dc := testDepsCommand(t, dir)
	// B8R3-01: the jar must really exist on disk — a missing
	// binary jar is a stale box entry: its library XML is
	// skipped (and pruned as stale) instead of rewritten.
	libs := t.TempDir()
	fooJar := filepath.Join(libs, "foo-1.0.0.jar")
	if err := os.WriteFile(fooJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0.0", ArtifactFile: fooJar, Packaging: "jar", SourcesJar: filepath.Join(libs, "foo-1.0.0-sources.jar")},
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
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("kotlin_version: '2.4.21'\n"), 0644); err != nil {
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
	// B8R3-01: both jars must really exist on disk — a missing
	// binary jar is a stale box entry and is skipped, not written.
	inJar := filepath.Join(dir, "deps", "local-1.0.jar")
	inSrc := filepath.Join(dir, "deps", "local-1.0-sources.jar")
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{inJar, inSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	outJar := filepath.Join(t.TempDir(), "out-1.0.jar")
	if err := os.WriteFile(outJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:local:1.0", ArtifactFile: inJar, Packaging: "jar", SourcesJar: inSrc},
	}
	extension := []resolver.Artifact{
		{Coordinate: "com.example:out:1.0", ArtifactFile: outJar, Packaging: "jar"},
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
	// Outside the project the jar stays absolute — on Windows Abs
	// prepends the current drive, so derive the expectation.
	if !strings.Contains(string(out), `kind="lib" path="`+absSlash(outJar)+`"`) {
		t.Errorf("outside jar not kept absolute:\n%s", out)
	}
}

// TestIjMiscXmlJavaLevel (A-IMP-4): misc.xml carries the configured
// Java level, not a hardcoded JDK 8. Level 8 keeps the old values
// byte-for-byte (JDK_8 / jdk-name 8); newer levels write JDK_17 etc.
func TestIjMiscXmlJavaLevel(t *testing.T) {
	out8 := ijMiscXml(8)
	for _, want := range []string{`languageLevel="JDK_8"`, `project-jdk-name="8"`} {
		if !strings.Contains(out8, want) {
			t.Errorf("level 8 misc.xml missing %s:\n%s", want, out8)
		}
	}
	out17 := ijMiscXml(17)
	for _, want := range []string{`languageLevel="JDK_17"`, `project-jdk-name="17"`} {
		if !strings.Contains(out17, want) {
			t.Errorf("level 17 misc.xml missing %s:\n%s", want, out17)
		}
	}
	if strings.Contains(out17, "JDK_8") {
		t.Errorf("level 17 misc.xml still mentions JDK_8:\n%s", out17)
	}
	out21 := ijMiscXml(21)
	if !strings.Contains(out21, `languageLevel="JDK_21"`) {
		t.Errorf("level 21 misc.xml missing JDK_21:\n%s", out21)
	}
}

// TestIjImlXmlJavaLevel (A-IMP-4): the Kotlin facet platform follows
// the level too — JVM 1.8 for 8, JVM 17 for 17.
func TestIjImlXmlJavaLevel(t *testing.T) {
	if out := ijImlXml([]string{"local-deps"}, true, 8); !strings.Contains(out, `platform="JVM 1.8"`) {
		t.Errorf("level 8 .iml facet is not JVM 1.8:\n%s", out)
	}
	if out := ijImlXml([]string{"local-deps"}, true, 17); !strings.Contains(out, `platform="JVM 17"`) {
		t.Errorf("level 17 .iml facet is not JVM 17:\n%s", out)
	}
}

// TestIntellijJavaLevel (A-IMP-4): the resolver prefers the
// project's configured java_version; with no config it falls back
// to the detected JDK major (or 8 when no JDK can be found).
func TestIntellijJavaLevel(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte("java_version: 17\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := intellijJavaLevel(cfg, nil); got != 17 {
		t.Errorf("configured java_version 17: got level %d, want 17", got)
	}
	if err := os.WriteFile(p, []byte("min_sdk: 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err = config.LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := intellijJavaLevel(cfg, nil); got != 8 {
		t.Errorf("unset java_version: got level %d, want 8 (the build default)", got)
	}
	// No config and no usable JDK in the test env (JAVA_HOME is
	// unset here and no java on PATH is guaranteed) -> 8.
	if got := intellijJavaLevel(nil, nil); got != 8 {
		t.Errorf("no config, no fs: got level %d, want 8", got)
	}
}

func TestEditorXmlEscapesJarPaths(t *testing.T) {
	// FP2-31: a jar path carrying XML-special characters (e.g. a
	// home dir "Tom & Jerry") must be escaped, not interpolated
	// raw into the generated editor XML.
	weird := `/home/Tom & Jerry/libs/we"ird<lib>.jar`
	sources := map[string]string{weird: `/home/Tom & Jerry/libs/we"ird<lib>-sources.jar`}

	out := dotClasspath([]string{weird}, sources)
	if !strings.Contains(out, `path="/home/Tom &amp; Jerry/libs/we&#34;ird&lt;lib&gt;.jar" sourcepath="/home/Tom &amp; Jerry/libs/we&#34;ird&lt;lib&gt;-sources.jar"`) {
		t.Errorf(".classpath path not escaped:\n%s", out)
	}
	if strings.Contains(out, `Tom & Jerry`) || strings.Contains(out, `we"ird`) {
		t.Errorf("raw special characters leaked into .classpath:\n%s", out)
	}

	// Normal paths stay byte-identical.
	normal := dotClasspath([]string{"/libs/foo-1.0.jar"}, nil)
	if !strings.Contains(normal, `path="/libs/foo-1.0.jar"`) {
		t.Errorf("normal path changed:\n%s", normal)
	}

	xml := ijProvidedDepsXml([]string{weird}, []string{`/home/Tom & Jerry/libs/src.jar`})
	if !strings.Contains(xml, `<root url="jar:///home/Tom &amp; Jerry/libs/we&#34;ird&lt;lib&gt;.jar!/"/>`) {
		t.Errorf("provided-deps.xml class root not escaped:\n%s", xml)
	}
	if !strings.Contains(xml, `<root url="jar:///home/Tom &amp; Jerry/libs/src.jar!/"/>`) {
		t.Errorf("provided-deps.xml source root not escaped:\n%s", xml)
	}
	if strings.Contains(xml, `Tom & Jerry`) {
		t.Errorf("raw special characters leaked into provided-deps.xml:\n%s", xml)
	}
}
