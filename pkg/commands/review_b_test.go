package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Review round 2026-11-30, batch F2 (B-R1, B-R2, B-R3, B-R4, B-R6).

// reviewBNoToolsProject builds a temp project whose tool tree is
// the repo's dirs symlinked in EXCEPT tools/: the category-check
// jar cannot resolve, so it counts as failed verification — the
// same trick TestResolveCategoryCheckJarStripsStaleWiring uses.
// Nothing in the repo tree is touched.
func reviewBNoToolsProject(t *testing.T) (string, *DepsCommand) {
	t.Helper()
	projectDir := t.TempDir()
	root := ideRepoRoot(t)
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
	return projectDir, NewDepsCommand(fs, lgr, lib)
}

// reviewBWriteStaleWiring writes editor files with a stale
// check-jar entry (the jar under tools/ at a moved install's
// root — what the tool itself wrote there) plus the author's own
// Lombok entry, which must survive every strip and merge.
func reviewBWriteStaleWiring(t *testing.T, dir string) {
	t.Helper()
	staleJar := "/old/install/tools/aixfy-category-check.jar"
	if err := os.WriteFile(filepath.Join(dir, ".factorypath"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<factorypath>
    <factorypathentry kind="EXTJAR" id="/opt/other/lombok.jar" enabled="true" runInBatchMode="false"/>
    <factorypathentry kind="EXTJAR" id="`+staleJar+`" enabled="true" runInBatchMode="false"/>
</factorypath>
`), 0644); err != nil {
		t.Fatal(err)
	}
	ideaDir := filepath.Join(dir, ".idea")
	if err := os.MkdirAll(ideaDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ideaDir, "compiler.xml"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="/opt/other/lombok.jar" />
          <entry name="`+staleJar+`" />
        </processorPath>
        <module name="my-ext" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`), 0644); err != nil {
		t.Fatal(err)
	}
}

// reviewBAssertStripped fails when either editor file still
// references the check jar, or when the author's Lombok entry
// was lost from either file.
func reviewBAssertStripped(t *testing.T, dir string) {
	t.Helper()
	fp, err := os.ReadFile(filepath.Join(dir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fp), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived in .factorypath:\n%s", fp)
	}
	if !strings.Contains(string(fp), "/opt/other/lombok.jar") {
		t.Fatalf("Lombok entry lost from .factorypath:\n%s", fp)
	}
	cx, err := os.ReadFile(filepath.Join(dir, ".idea", "compiler.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cx), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived in compiler.xml:\n%s", cx)
	}
	if !strings.Contains(string(cx), `<entry name="/opt/other/lombok.jar" />`) || !strings.Contains(string(cx), `<module name="my-ext" />`) {
		t.Fatalf("other settings lost from compiler.xml:\n%s", cx)
	}
}

// B-R1: the shared strip removes the refused jar's wiring from
// BOTH editor files at once.
func TestStripStaleCheckJarWiringBothFiles(t *testing.T) {
	dir, dc := reviewBNoToolsProject(t)
	reviewBWriteStaleWiring(t, dir)
	dc.stripStaleCheckJarWiring()
	reviewBAssertStripped(t, dir)
	// A second strip reports nothing left to do (no error, no
	// second warning): the files are already clean.
	dc.stripStaleCheckJarWiring()
	reviewBAssertStripped(t, dir)
}

// B-R1: with a good jar the strip is a no-op — a live check jar
// path must never be removed.
func TestStripStaleCheckJarWiringNoopWhenJarResolves(t *testing.T) {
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
	reviewBWriteStaleWiring(t, projectDir)
	dc := NewDepsCommand(fs, lgr, lib)
	dc.stripStaleCheckJarWiring()
	// The stale entries are still there: the jar resolved, so
	// there is nothing refused to strip (the update* calls
	// refresh the paths instead).
	fp, err := os.ReadFile(filepath.Join(projectDir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fp), "aixfy-category-check.jar") {
		t.Fatalf("strip removed wiring for a jar that resolved fine:\n%s", fp)
	}
}

// B-R1: `aixfy ide --ide vscode` strips the stale wiring from
// both files even though it never regenerates the IntelliJ or
// Eclipse files.
func TestIdeVscodeStripsStaleCheckJarWiring(t *testing.T) {
	dir, _ := reviewBNoToolsProject(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reviewBWriteStaleWiring(t, dir)
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ide := NewIdeCommand(fs, lgr, lib)
	ide.editor = editorVSCode
	if code := ide.Run(); code != 0 {
		t.Fatalf("aixfy ide --ide vscode exited %d", code)
	}
	reviewBAssertStripped(t, dir)
}

// B-R1: `aixfy ide --ide intellij` strips the Eclipse wiring
// too, not just compiler.xml.
func TestIdeIntellijStripsStaleFactorypathWiring(t *testing.T) {
	dir, _ := reviewBNoToolsProject(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reviewBWriteStaleWiring(t, dir)
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	ide := NewIdeCommand(fs, lgr, lib)
	ide.editor = editorIntellij
	if code := ide.Run(); code != 0 {
		t.Fatalf("aixfy ide --ide intellij exited %d", code)
	}
	reviewBAssertStripped(t, dir)
}

// B-R1: updateEclipseClasspath on a project whose .classpath was
// deleted still strips the stale .factorypath — the strip no
// longer sits behind the "not an Eclipse project" early return.
func TestUpdateEclipseClasspathStripsWithoutClasspath(t *testing.T) {
	dir, dc := reviewBNoToolsProject(t)
	reviewBWriteStaleWiring(t, dir)
	// No .classpath at all.
	if err := dc.updateEclipseClasspath(nil, nil); err != nil {
		t.Fatal(err)
	}
	fp, err := os.ReadFile(filepath.Join(dir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fp), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived a sync without .classpath:\n%s", fp)
	}
	if !strings.Contains(string(fp), "/opt/other/lombok.jar") {
		t.Fatalf("Lombok entry lost from .factorypath:\n%s", fp)
	}
}

// B-R1: updateIntellijLibIndex on a project with no .idea at all
// still strips the stale .factorypath.
func TestUpdateIntellijLibIndexStripsFactorypathWithoutIdea(t *testing.T) {
	dir, dc := reviewBNoToolsProject(t)
	reviewBWriteStaleWiring(t, dir)
	if err := os.RemoveAll(filepath.Join(dir, ".idea")); err != nil {
		t.Fatal(err)
	}
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatal(err)
	}
	fp, err := os.ReadFile(filepath.Join(dir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fp), "aixfy-category-check.jar") {
		t.Fatalf("stale check-jar entry survived an IntelliJ update without .idea:\n%s", fp)
	}
}

// B-R1: ensureEditorFiles strips both files — this is the path
// `aixfy sync` and `aixfy migrate` take (migrate never calls the
// update* functions).
func TestEnsureEditorFilesStripsStaleWiring(t *testing.T) {
	dir, dc := reviewBNoToolsProject(t)
	reviewBWriteStaleWiring(t, dir)
	if err := dc.ensureEditorFiles(nil, nil, editorAll); err != nil {
		t.Fatal(err)
	}
	reviewBAssertStripped(t, dir)
}

// B-R1: a migrated project does not carry the refused jar's
// wiring across.
func TestMigrateStripsStaleCheckJarWiring(t *testing.T) {
	destDir := t.TempDir()
	root := ideRepoRoot(t)
	for _, d := range []string{"platform", "runtime", "compilers", "optimizers"} {
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(destDir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
	}
	if err := os.WriteFile(filepath.Join(destDir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	reviewBWriteStaleWiring(t, destDir)
	lgr := services.NewLogger()
	fs, err := services.NewFileService(destDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	m := NewMigrateCommand(fs, lgr, lib)
	if !m.refreshMigratedEditorFiles(destDir) {
		t.Fatal("refreshMigratedEditorFiles reported failure")
	}
	reviewBAssertStripped(t, destDir)
}

// B-R2: a malformed .factorypath plus a failed jar warns loudly
// instead of silently leaving the stale wiring in place. The
// file itself is left untouched (never rewritten from a guess).
// (captureStdout lives in build_diagnostics_test.go.)
func TestStripStaleFactorypathWarnsOnMalformed(t *testing.T) {
	dir, dc := reviewBNoToolsProject(t)
	malformed := "<factorypath><oops"
	if err := os.WriteFile(filepath.Join(dir, ".factorypath"), []byte(malformed), 0644); err != nil {
		t.Fatal(err)
	}
	var stripped bool
	out := captureStdout(t, func() {
		stripped = dc.stripStaleFactorypathWiring()
		// A second call warns again for nothing: the strip
		// helper runs from overlapping paths (ide, ensure,
		// update*), so the warning is once per command run.
		dc.stripStaleFactorypathWiring()
	})
	if stripped {
		t.Fatal("strip reported a change for a malformed .factorypath")
	}
	got, err := os.ReadFile(filepath.Join(dir, ".factorypath"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != malformed {
		t.Fatalf("malformed .factorypath was rewritten:\n%s", got)
	}
	if n := strings.Count(out, "Could not clean the stale category-check wiring from .factorypath"); n != 1 {
		t.Fatalf("malformed .factorypath warned %d times, want exactly 1; output was:\n%s", n, out)
	}
}

// B-R6: an entry is the tool's check jar only when it lives
// under tools/ (or is exactly the path being wired in) — a
// same-named jar kept anywhere else is the author's own entry.
func TestIsCategoryCheckJarEntry(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/opt/aixfy/tools/aixfy-category-check.jar", true},
		{"/old/install/tools/aixfy-category-check.jar", true},
		{"/old/install/lib/tools/aixfy-category-check.jar", true},
		{"tools/aixfy-category-check.jar", true},
		{"/elsewhere/aixfy-category-check.jar", false},
		{"/home/me/forks/aixfy-category-check.jar", false},
		{"/opt/other/lombok.jar", false},
		{"", false},
	} {
		if got := isCategoryCheckJarEntry(tc.path); got != tc.want {
			t.Errorf("isCategoryCheckJarEntry(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// B-R6: merging a .factorypath keeps a foreign same-named jar
// and adds the tool's own entry beside it; stripping removes
// only the tool's entry.
func TestMergeFactorypathKeepsForeignSameNamedJar(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	foreign := "/elsewhere/aixfy-category-check.jar"
	existing := `<?xml version="1.0" encoding="UTF-8"?>
<factorypath>
    <factorypathentry kind="EXTJAR" id="/opt/other/lombok.jar" enabled="true" runInBatchMode="false"/>
    <factorypathentry kind="EXTJAR" id="` + foreign + `" enabled="true" runInBatchMode="false"/>
</factorypath>
`
	merged, err := mergeFactorypath([]byte(existing), jar)
	if err != nil {
		t.Fatalf("merge failed: %v", err)
	}
	if !strings.Contains(string(merged), `id="`+foreign+`"`) {
		t.Fatalf("foreign same-named jar was dropped by the merge:\n%s", merged)
	}
	if !strings.Contains(string(merged), `id="`+jar+`"`) {
		t.Fatalf("tool's own jar was not added by the merge:\n%s", merged)
	}
	stripped, err := mergeFactorypath(merged, "")
	if err != nil {
		t.Fatalf("strip merge failed: %v", err)
	}
	if !strings.Contains(string(stripped), `id="`+foreign+`"`) {
		t.Fatalf("foreign same-named jar was dropped by the strip:\n%s", stripped)
	}
	if strings.Contains(string(stripped), jar) {
		t.Fatalf("tool's own jar survived the strip:\n%s", stripped)
	}
}

// B-R6: the same rule in compiler.xml — a foreign same-named
// entry in the Aixfy profile survives the merge and the strip.
func TestEnsureAixfyAnnotationProfileKeepsForeignSameNamedJar(t *testing.T) {
	jar := "/opt/aixfy/tools/aixfy-category-check.jar"
	foreign := "/elsewhere/aixfy-category-check.jar"
	existing := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="` + foreign + `" />
        </processorPath>
        <module name="my-ext" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
	merged, err := ensureAixfyAnnotationProfile([]byte(existing), jar, "my-ext")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(merged), `<entry name="`+foreign+`" />`) {
		t.Fatalf("foreign same-named jar was dropped by the merge:\n%s", merged)
	}
	if !strings.Contains(string(merged), `<entry name="`+jar+`" />`) {
		t.Fatalf("tool's own jar was not added by the merge:\n%s", merged)
	}
	// The strip removes only the tool's entry; the foreign
	// same-named entry survives it too.
	ideaDir := writeTempIdea(t, merged)
	if !stripCategoryCheckFromCompilerXml(ideaDir, nil) {
		t.Fatal("strip reported no change")
	}
	got, err := os.ReadFile(filepath.Join(ideaDir, "compiler.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `<entry name="`+foreign+`" />`) {
		t.Fatalf("foreign same-named jar was dropped by the strip:\n%s", got)
	}
	if strings.Contains(string(got), `<entry name="`+jar+`" />`) {
		t.Fatalf("tool's own jar survived the strip:\n%s", got)
	}
}

// writeTempIdea writes compiler.xml bytes into a fresh .idea dir
// and returns the dir, for stripCategoryCheckFromCompilerXml.
func writeTempIdea(t *testing.T, data []byte) string {
	t.Helper()
	dir := t.TempDir()
	ideaDir := filepath.Join(dir, ".idea")
	if err := os.MkdirAll(ideaDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ideaDir, "compiler.xml"), data, 0644); err != nil {
		t.Fatal(err)
	}
	return ideaDir
}

// reviewBDoctor builds a DoctorCommand with a real lib service
// rooted at dir (whose tool dirs symlink to the repo, or are a
// fake tree the test built).
func reviewBDoctor(t *testing.T, dir string) *DoctorCommand {
	t.Helper()
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatal(err)
	}
	return NewDoctorCommand(fs, lgr, lib)
}

// findDoctorCheck returns the named check from a list, or fails.
func findDoctorCheck(t *testing.T, checks []doctorCheck, name string) doctorCheck {
	t.Helper()
	for _, c := range checks {
		if c.name == name {
			return c
		}
	}
	var names []string
	for _, c := range checks {
		names = append(names, c.name)
	}
	t.Fatalf("no %q check in %v", name, names)
	return doctorCheck{}
}

// B-R3: doctor checks the Xtend driver jar, and the manifest
// line says what it actually checked (the processor jar only).
func TestCheckToolJarsIncludesXtend(t *testing.T) {
	root := ideRepoRoot(t)
	doc := reviewBDoctor(t, root)
	checks := doc.checkToolJars()
	xtend := findDoctorCheck(t, checks, "Xtend compiler jar")
	if xtend.status != "ok" {
		t.Fatalf("Xtend compiler jar: %+v, want ok", xtend)
	}
	gradle := findDoctorCheck(t, checks, "Gradle launcher jar")
	if gradle.status != "ok" {
		t.Fatalf("Gradle launcher jar: %+v, want ok (the real launcher hash-checks clean)", gradle)
	}
	mc := doc.checkToolsManifest()
	if mc == nil {
		t.Fatal("checkToolsManifest returned nil for the real repo tree")
	}
	// The signed manifest is gitignored install state, regenerated
	// locally — a developer checkout has one, a fresh checkout
	// (CI) has none, and both are correct: ok when the manifest
	// is there and valid, warn when there is none.
	_, manifestErr := os.Stat(filepath.Join(root, ".aixfy-tools-manifest.json"))
	_, sigErr := os.Stat(filepath.Join(root, ".aixfy-tools-manifest.json.sig"))
	if manifestErr == nil && sigErr == nil {
		if mc.status != "ok" {
			t.Fatalf("tools manifest: %+v, want ok", *mc)
		}
		if mc.detail != "signature valid, processor jar hash-checked" {
			t.Fatalf("tools manifest detail = %q, want the exact processor-jar wording", mc.detail)
		}
	} else {
		if mc.status != "warn" {
			t.Fatalf("tools manifest: %+v, want warn (no manifest in this checkout)", *mc)
		}
		if !strings.Contains(mc.detail, "no signed tools manifest") {
			t.Fatalf("tools manifest detail = %q, want it to name the missing manifest", mc.detail)
		}
	}
}

// B-R3: a Gradle launcher whose bytes no longer match the signed
// manifest warns instead of passing on zip-validity alone. The
// fake install root carries an unsigned manifest listing the
// launcher under a wrong hash, so VerifyJar fails the hash check
// (a missing/unsigned manifest alone would stay silent here).
func TestCheckToolJarsGradleTamperWarns(t *testing.T) {
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "platform"), 0755); err != nil {
		t.Fatal(err)
	}
	makeTestJar(t, filepath.Join(tree, "tools", "aixfy-gradle-9.9.3.jar"), "com/example/Fake.class")
	manifest := `{
  "files": {
    "tools/aixfy-gradle-9.9.3.jar": "0000000000000000000000000000000000000000000000000000000000000000"
  }
}
`
	if err := os.WriteFile(filepath.Join(tree, ".aixfy-tools-manifest.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	doc := reviewBDoctor(t, tree)
	gradle := findDoctorCheck(t, doc.checkToolJars(), "Gradle launcher jar")
	if gradle.status != "warn" {
		t.Fatalf("tampered Gradle launcher jar: %+v, want warn", gradle)
	}
	if !strings.Contains(gradle.detail, "hash check") {
		t.Fatalf("tampered Gradle launcher detail = %q, want it to name the hash check", gradle.detail)
	}
}

// reviewBWriteEditorSet writes a complete, healthy editor set
// (Eclipse + IntelliJ) whose APT wiring points at the real check
// jar, for the B-R4 doctor tests.
func reviewBWriteEditorSet(t *testing.T, dir, checkJar string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".classpath"), []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<classpath>\n  <classpathentry kind=\"src\" path=\"src\"/>\n  <classpathentry kind=\"output\" path=\".AIXFY/build/classes\"/>\n</classpath>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".project"), []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<projectDescription>\n  <name>test</name>\n</projectDescription>\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".factorypath"), []byte(dotFactorypath(checkJar)), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".settings"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".settings", "org.eclipse.jdt.apt.core.prefs"), []byte(aptPrefsContent), 0644); err != nil {
		t.Fatal(err)
	}
	ideaDir := filepath.Join(dir, ".idea")
	if err := os.MkdirAll(filepath.Join(ideaDir, "libraries"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"misc.xml", "modules.xml"} {
		if err := os.WriteFile(filepath.Join(ideaDir, p), []byte("<project version=\"4\" />\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ideaDir, "test.iml"), []byte("<module version=\"4\" />\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"local-deps.xml", "provided-deps.xml"} {
		if err := os.WriteFile(filepath.Join(ideaDir, "libraries", p), []byte("<component name=\"libraryTable\" />\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ideaDir, "compiler.xml"), []byte(ijCompilerXml(checkJar, "test")), 0644); err != nil {
		t.Fatal(err)
	}
}

// B-R4: doctor flags APT wiring that points at a jar that no
// longer exists, in both editor files.
func TestCheckEditorFilesAptWiringStalePaths(t *testing.T) {
	dir := t.TempDir()
	missing := "/nonexistent/install/tools/aixfy-category-check.jar"
	reviewBWriteEditorSet(t, dir, missing)
	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status != "warn" {
		t.Fatalf("stale APT wiring: %+v, want warn", check)
	}
	if !strings.Contains(check.detail, ".factorypath") {
		t.Fatalf("stale APT wiring detail = %q, want it to name .factorypath", check.detail)
	}
	if !strings.Contains(check.detail, "compiler.xml") {
		t.Fatalf("stale APT wiring detail = %q, want it to name compiler.xml", check.detail)
	}
}

// B-R4: doctor flags a project that lost its APT wiring files,
// and an Aixfy profile with no check-jar entry at all.
func TestCheckEditorFilesAptWiringMissingFiles(t *testing.T) {
	// Eclipse files present, .factorypath gone.
	dir := t.TempDir()
	reviewBWriteEditorSet(t, dir, "/opt/aixfy/tools/aixfy-category-check.jar")
	if err := os.Remove(filepath.Join(dir, ".factorypath")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, ".settings")); err != nil {
		t.Fatal(err)
	}
	check := testDoctorCommand(t, dir).checkEditorFiles()
	if check.status != "warn" || !strings.Contains(check.detail, "missing .factorypath") {
		t.Fatalf("missing .factorypath: %+v, want a warn naming it", check)
	}

	// .factorypath present, APT prefs gone.
	dir = t.TempDir()
	reviewBWriteEditorSet(t, dir, "/opt/aixfy/tools/aixfy-category-check.jar")
	if err := os.RemoveAll(filepath.Join(dir, ".settings")); err != nil {
		t.Fatal(err)
	}
	check = testDoctorCommand(t, dir).checkEditorFiles()
	if check.status != "warn" || !strings.Contains(check.detail, "org.eclipse.jdt.apt.core.prefs") {
		t.Fatalf("missing APT prefs: %+v, want a warn naming them", check)
	}

	// .idea present, compiler.xml gone.
	dir = t.TempDir()
	reviewBWriteEditorSet(t, dir, "/opt/aixfy/tools/aixfy-category-check.jar")
	if err := os.Remove(filepath.Join(dir, ".idea", "compiler.xml")); err != nil {
		t.Fatal(err)
	}
	check = testDoctorCommand(t, dir).checkEditorFiles()
	if check.status != "warn" || !strings.Contains(check.detail, "missing .idea/compiler.xml") {
		t.Fatalf("missing compiler.xml: %+v, want a warn naming it", check)
	}

	// compiler.xml present but the Aixfy profile has no
	// check-jar entry.
	dir = t.TempDir()
	reviewBWriteEditorSet(t, dir, "/opt/aixfy/tools/aixfy-category-check.jar")
	bare := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
  <component name="CompilerConfiguration">
    <annotationProcessing>
      <profile name="Aixfy annotation processors" enabled="true">
        <processorPath useClasspath="false">
          <entry name="/opt/other/lombok.jar" />
        </processorPath>
        <module name="test" />
      </profile>
    </annotationProcessing>
  </component>
</project>
`
	if err := os.WriteFile(filepath.Join(dir, ".idea", "compiler.xml"), []byte(bare), 0644); err != nil {
		t.Fatal(err)
	}
	check = testDoctorCommand(t, dir).checkEditorFiles()
	if check.status != "warn" || !strings.Contains(check.detail, "points at no category-check jar") {
		t.Fatalf("profile without check jar: %+v, want a warn naming it", check)
	}
}

// B-R4: doctor flags APT prefs with annotation processing off —
// the wiring is present but never runs.
func TestCheckEditorFilesAptPrefsDisabled(t *testing.T) {
	dir := t.TempDir()
	reviewBWriteEditorSet(t, dir, "/opt/aixfy/tools/aixfy-category-check.jar")
	prefs := strings.Replace(aptPrefsContent, "org.eclipse.jdt.apt.aptEnabled=true", "org.eclipse.jdt.apt.aptEnabled=false", 1)
	if err := os.WriteFile(filepath.Join(dir, ".settings", "org.eclipse.jdt.apt.core.prefs"), []byte(prefs), 0644); err != nil {
		t.Fatal(err)
	}
	check := testDoctorCommand(t, dir).checkEditorFiles()
	if check.status != "warn" || !strings.Contains(check.detail, "annotation processing is off") {
		t.Fatalf("disabled APT prefs: %+v, want a warn naming it", check)
	}
}

// B-R4: a healthy APT wiring passes doctor's editor-files check.
func TestCheckEditorFilesAptWiringHealthy(t *testing.T) {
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
	jar, err := lib.CategoryCheckJar()
	if err != nil {
		t.Fatal(err)
	}
	reviewBWriteEditorSet(t, projectDir, filepath.ToSlash(jar))
	check := testDoctorCommand(t, projectDir).checkEditorFiles()
	if check.status != "ok" {
		t.Fatalf("healthy APT wiring: %+v, want ok", check)
	}
}
