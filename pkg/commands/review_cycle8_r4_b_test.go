package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Cycle-8 round-4 batch B: B8R4-01, B8R4-02, M8R4-03.

// B8R4-02: a live binary jar with a dead sources jar was written
// into the IntelliJ <SOURCES> root and the Eclipse sourcepath by
// the ide/sync/migrate refresh writers with no warning, while
// `create` skipped it with a warning and the VS Code writer
// skipped it silently. The refresh writers stat the sources jar
// the way create does now: skip + warn, attach only when it
// exists.

// Writer level: collectEditorJars drops a dead sources jar (and
// warns in create's wording) for provided and extension artifacts
// alike, while keeping the live binary and a healthy pair.
func TestCycle8R4B_CollectEditorJarsSkipsDeadSourcesJar(t *testing.T) {
	dir := t.TempDir()
	goodJar := filepath.Join(dir, "good-1.0.jar")
	goodSrc := filepath.Join(dir, "good-1.0-sources.jar")
	for _, p := range []string{goodJar, goodSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	liveJar := filepath.Join(dir, "live-1.0.jar")
	deadSrc := filepath.Join(dir, "live-1.0-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	half := resolver.Artifact{Coordinate: "com.example:half:1.0", ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc}
	good := resolver.Artifact{Coordinate: "com.example:good:1.0", ArtifactFile: goodJar, Packaging: "jar", SourcesJar: goodSrc}
	var warned []string
	classes, srcMap := collectEditorJars([]resolver.Artifact{half, good}, nil, func(msg string) { warned = append(warned, msg) })
	if len(classes) != 2 {
		t.Fatalf("classes = %v, want the live binary and the good jar", classes)
	}
	if _, ok := srcMap[filepath.ToSlash(liveJar)]; ok {
		t.Errorf("dead sources jar mapped for the live binary: %v", srcMap)
	}
	if srcMap[filepath.ToSlash(goodJar)] != filepath.ToSlash(goodSrc) {
		t.Fatalf("sources = %v, want the good jar's sources mapped", srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "skipping provided com.example:half:1.0 sources jar") || !strings.Contains(warned[0], deadSrc) {
		t.Fatalf("warnings = %v, want one naming the stale sources jar and dead path", warned)
	}

	// An extension artifact warns with the dependency wording.
	warned = nil
	classes, srcMap = collectEditorJars(nil, []resolver.Artifact{half}, func(msg string) { warned = append(warned, msg) })
	if len(classes) != 1 || len(srcMap) != 0 {
		t.Fatalf("extension artifact leaked its dead sources jar: classes=%v sources=%v", classes, srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "Skipping dependency com.example:half:1.0 sources jar in editor files") || !strings.Contains(warned[0], deadSrc) {
		t.Fatalf("warnings = %v, want one naming the stale extension sources jar and dead path", warned)
	}
}

// Writer level: ensureEditorFiles keeps the live binary in
// provided-deps.xml / .classpath but drops its dead sources jar.
func TestCycle8R4B_EnsureEditorFilesSkipsDeadSourcesJar(t *testing.T) {
	dir := t.TempDir()
	dc := testDepsCommand(t, dir)
	goodJar := filepath.Join(t.TempDir(), "good-1.0.jar")
	goodSrc := filepath.Join(t.TempDir(), "good-1.0-sources.jar")
	for _, p := range []string{goodJar, goodSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	liveJar := filepath.Join(t.TempDir(), "live-1.0.jar")
	deadSrc := filepath.Join(t.TempDir(), "live-1.0-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:half:1.0", ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc},
		{Coordinate: "com.example:good:1.0", ArtifactFile: goodJar, Packaging: "jar", SourcesJar: goodSrc},
	}
	var ensureErr error
	out := captureStdout(t, func() {
		ensureErr = dc.ensureEditorFiles(provided, nil, editorAll)
	})
	if ensureErr != nil {
		t.Fatalf("ensureEditorFiles: %v", ensureErr)
	}
	if !strings.Contains(out, "skipping provided com.example:half:1.0 sources jar") || !strings.Contains(out, deadSrc) {
		t.Errorf("no warning naming the dead sources jar and path, output:\n%s", out)
	}
	for _, f := range []string{
		filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"),
		filepath.Join(dir, ".classpath"),
	} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(data), deadSrc) {
			t.Errorf("dead sources jar %s leaked into %s", deadSrc, f)
		}
		if !strings.Contains(string(data), absSlash(liveJar)) {
			t.Errorf("live binary jar %s missing from %s:\n%s", liveJar, f, data)
		}
		if !strings.Contains(string(data), absSlash(goodSrc)) {
			t.Errorf("good sources jar %s missing from %s:\n%s", goodSrc, f, data)
		}
	}
}

// Writer level: updateIntellijLibIndex drops a dead sources jar in
// both loops — the provided-deps.xml list and the per-extension
// library XML.
func TestCycle8R4B_UpdateIntellijLibIndexSkipsDeadSourcesJar(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	liveJar := filepath.Join(t.TempDir(), "live-1.0.jar")
	deadSrc := filepath.Join(t.TempDir(), "live-1.0-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:half:1.0", ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc},
	}
	extJar := filepath.Join(t.TempDir(), "ext-1.0.jar")
	extDeadSrc := filepath.Join(t.TempDir(), "ext-1.0-sources.jar")
	if err := os.WriteFile(extJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	extension := []resolver.Artifact{
		{Coordinate: "com.example:ext:1.0", ArtifactFile: extJar, Packaging: "jar", SourcesJar: extDeadSrc},
	}
	var updateErr error
	out := captureStdout(t, func() {
		updateErr = dc.updateIntellijLibIndex(provided, extension)
	})
	if updateErr != nil {
		t.Fatalf("updateIntellijLibIndex: %v", updateErr)
	}
	if !strings.Contains(out, "skipping provided com.example:half:1.0 sources jar") || !strings.Contains(out, deadSrc) {
		t.Errorf("no warning naming the dead provided sources jar, output:\n%s", out)
	}
	if !strings.Contains(out, "Skipping dependency com.example:ext:1.0 sources jar in editor files") || !strings.Contains(out, extDeadSrc) {
		t.Errorf("no warning naming the dead extension sources jar, output:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), deadSrc) {
		t.Errorf("dead sources jar %s leaked into provided-deps.xml", deadSrc)
	}
	if !strings.Contains(string(data), absSlash(liveJar)) {
		t.Errorf("live binary jar %s missing from provided-deps.xml:\n%s", liveJar, data)
	}
	extData, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "com_example_ext_1_0.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(extData), extDeadSrc) {
		t.Errorf("dead sources jar %s leaked into the extension library XML", extDeadSrc)
	}
	if !strings.Contains(string(extData), absSlash(extJar)) {
		t.Errorf("live extension binary jar %s missing from its library XML:\n%s", extJar, extData)
	}
}

// End to end: `ide` on a project whose box entry has a live binary
// and a dead sources jar warns once and writes no dead path into
// any of the three editor files (the B8R4-02 live repro).
func TestCycle8R4B_IdeSkipsDeadSourcesJar(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	liveJar := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	deadSrc := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake binary jar"), 0644); err != nil {
		t.Fatalf("write binary jar: %v", err)
	}
	half := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		half.Coordinate: half,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = cc.Run("SrcHalf", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0", code)
	}
	proj := filepath.Join(dir, "SrcHalf")
	fs2, err := services.NewFileService(proj, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (project): %v", err)
	}
	lib2, err := services.NewLibService(fs2, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService (project): %v", err)
	}
	ic := NewIdeCommand(fs2, services.NewLogger(), lib2)
	out := captureStdout(t, func() { code = ic.Run() })
	if code != 0 {
		t.Fatalf("ide returned %d, want 0: %q", code, out)
	}
	if n := strings.Count(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21 sources jar"); n != 1 {
		t.Fatalf("sources-jar warning printed %d times, want exactly 1: %q", n, out)
	}
	if !strings.Contains(out, deadSrc) {
		t.Fatalf("the warning does not name the dead sources path %s: %q", deadSrc, out)
	}
	for _, f := range []string{
		filepath.Join(proj, ".idea", "libraries", "provided-deps.xml"),
		filepath.Join(proj, ".classpath"),
		filepath.Join(proj, ".vscode", "settings.json"),
	} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(data), deadSrc) {
			t.Errorf("dead sources jar %s leaked into %s", deadSrc, f)
		}
	}
}

// Migrate half: getProvidedDeps keeps the live binary but drops
// its dead sources jar, with a warning.
func TestCycle8R4B_MigrateGetProvidedDepsSkipsDeadSourcesJar(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	liveJar := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	deadSrc := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(liveJar, []byte("fake binary jar"), 0644); err != nil {
		t.Fatalf("write binary jar: %v", err)
	}
	half := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: liveJar, Packaging: "jar", SourcesJar: deadSrc,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		half.Coordinate: half,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	mc := NewMigrateCommand(fs, services.NewLogger(), lib)
	var jars, srcs []string
	out := captureStdout(t, func() { jars, srcs = mc.getProvidedDeps() })
	found := false
	for _, j := range jars {
		if j == liveJar {
			found = true
		}
	}
	if !found {
		t.Fatalf("getProvidedDeps jars dropped the live binary %s: %v", liveJar, jars)
	}
	for _, s := range srcs {
		if s == deadSrc {
			t.Fatalf("getProvidedDeps sources contain the dead sources jar %s: %v", deadSrc, srcs)
		}
	}
	if !strings.Contains(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21 sources jar") || !strings.Contains(out, deadSrc) {
		t.Fatalf("no warning naming the dead sources jar and path: %q", out)
	}
}

// B8R4-01: one stale provided jar warned twice under `aixfy ide`
// (a fresh DepsCommand's warnOnce for the IntelliJ/Eclipse refresh
// plus IdeCommand.warnOnce for the VS Code refresh) and four times
// under `migrate template` (raw lgr.Warn in getProvidedDeps, a
// fresh DepsCommand.warnOnce, and a raw Warn func into
// refreshIDEFiles). The stale-jar warning has one dedup channel
// per command run now: the warning must appear exactly once.

func TestCycle8R4B_IdeWarnsStaleProvidedJarOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	// Same seeded box as the B8R3-01 probe: dead binary, live
	// sources jar.
	dead := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	sources := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatalf("write sources jar: %v", err)
	}
	stale := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: dead, Packaging: "jar", SourcesJar: sources,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		stale.Coordinate: stale,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = cc.Run("StaleOnce", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0", code)
	}
	proj := filepath.Join(dir, "StaleOnce")
	fs2, err := services.NewFileService(proj, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (project): %v", err)
	}
	lib2, err := services.NewLibService(fs2, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService (project): %v", err)
	}
	ic := NewIdeCommand(fs2, services.NewLogger(), lib2)
	out := captureStdout(t, func() { code = ic.Run() })
	if code != 0 {
		t.Fatalf("ide returned %d, want 0: %q", code, out)
	}
	if n := strings.Count(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21"); n != 1 {
		t.Fatalf("stale-jar warning printed %d times, want exactly 1: %q", n, out)
	}
}

// B8R4-01 (migrate half): getProvidedDeps plus the editor refresh
// of a migrated project warn about the same stale jar through
// four sites; one MigrateCommand run must print it once.
func TestCycle8R4B_MigrateWarnsStaleProvidedJarOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	dead := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21.jar")
	sources := filepath.Join(t.TempDir(), "kotlin-stdlib-2.4.21-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatalf("write sources jar: %v", err)
	}
	stale := resolver.Artifact{
		Coordinate: "org.jetbrains.kotlin:kotlin-stdlib:2.4.21", Scope: resolver.ScopeProvided,
		ArtifactFile: dead, Packaging: "jar", SourcesJar: sources,
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(map[string]resolver.Artifact{
		stale.Coordinate: stale,
	}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	captureStdout(t, func() { code = cc.Run("StaleMig", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0", code)
	}
	proj := filepath.Join(dir, "StaleMig")
	mc := NewMigrateCommand(fs, services.NewLogger(), lib)
	var ok bool
	out := captureStdout(t, func() {
		// getProvidedDeps first (as every Run* does), then the
		// migrated-project editor refresh.
		mc.getProvidedDeps()
		ok = mc.refreshMigratedEditorFiles(proj)
	})
	if !ok {
		t.Fatalf("refreshMigratedEditorFiles failed: %q", out)
	}
	if n := strings.Count(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21"); n != 1 {
		t.Fatalf("stale-jar warning printed %d times, want exactly 1: %q", n, out)
	}
	for _, f := range []string{
		filepath.Join(proj, ".idea", "libraries", "provided-deps.xml"),
		filepath.Join(proj, ".classpath"),
		filepath.Join(proj, ".vscode", "settings.json"),
	} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if strings.Contains(string(data), dead) {
			t.Errorf("dead path %s leaked into %s", dead, f)
		}
		if strings.Contains(string(data), sources) {
			t.Errorf("orphaned sources jar %s leaked into %s", sources, f)
		}
	}
}

// M8R4-03: `test --init` scaffolds a TODO suggesting an
// assertEquals check, but imports only assertDoesNotThrow —
// following the TODO fails test compilation ("cannot find
// symbol"). Both scaffolds import the assertion the TODO
// suggests now. (The matrix register misquotes the TODO as
// assertNotEquals; the scaffold text says assertEquals — the
// test pins the actual text.)
func TestCycle8R4B_TestScaffoldImportsAssertEquals(t *testing.T) {
	comp := &componentInfo{lang: "java", pkg: "com.example", class: "Sum", methods: []componentMethod{
		{name: "SumAll", params: []componentParam{{typeName: "int"}, {typeName: "int"}}},
	}}
	java := scaffoldJavaTest(comp)
	if !strings.Contains(java, "// TODO: check the result, e.g. assertEquals(..., ext.SumAll(1, 1));") {
		t.Fatalf("Java scaffold TODO does not suggest assertEquals:\n%s", java)
	}
	if !strings.Contains(java, "import static org.junit.jupiter.api.Assertions.assertEquals;") {
		t.Errorf("Java scaffold suggests assertEquals but does not import it:\n%s", java)
	}
	if !strings.Contains(java, "import static org.junit.jupiter.api.Assertions.assertDoesNotThrow;") {
		t.Errorf("Java scaffold lost its assertDoesNotThrow import:\n%s", java)
	}

	ktComp := &componentInfo{lang: "kotlin", pkg: "com.example", class: "Sum", methods: []componentMethod{
		{name: "SumAll", params: []componentParam{{typeName: "Int"}, {typeName: "Int"}}},
	}}
	kt := scaffoldKotlinTest(ktComp)
	if !strings.Contains(kt, "// TODO: check the result, e.g. assertEquals(..., ext.SumAll(1, 1))") {
		t.Fatalf("Kotlin scaffold TODO does not suggest assertEquals:\n%s", kt)
	}
	if !strings.Contains(kt, "import org.junit.jupiter.api.Assertions.assertEquals") {
		t.Errorf("Kotlin scaffold suggests assertEquals but does not import it:\n%s", kt)
	}
	if !strings.Contains(kt, "import org.junit.jupiter.api.Assertions.assertDoesNotThrow") {
		t.Errorf("Kotlin scaffold lost its assertDoesNotThrow import:\n%s", kt)
	}
}
