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

// B8R3-01: the B8-03 fix guarded only `create` — the refresh
// writers (`ide` / `sync` / `migrate`) took the same stale box
// entries and wrote the dead binary jar and its orphaned sources
// jar back into .idea/.classpath/.vscode with no warning. These
// tests pin the guard at every writer, with the same planted shape
// the reviewer live-probed: a dead binary jar + a sources jar that
// still exists on disk.

func TestCycle8B3_IdeSkipsStaleProvidedJar(t *testing.T) {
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
	// Same seeded box as the B8R2-01 create probe: dead binary,
	// live sources jar.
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
	// `create` scaffolds clean files (B8-03/B8R2-01); the first
	// `ide` after it must not re-pollute them.
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() { code = cc.Run("StaleLive", "com.example", "Tester", "java", 4, false, false) })
	if code != 0 {
		t.Fatalf("create returned %d, want 0: %q", code, out)
	}
	proj := filepath.Join(dir, "StaleLive")
	fs2, err := services.NewFileService(proj, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService (project): %v", err)
	}
	lib2, err := services.NewLibService(fs2, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService (project): %v", err)
	}
	ic := NewIdeCommand(fs2, services.NewLogger(), lib2)
	out = captureStdout(t, func() { code = ic.Run() })
	if code != 0 {
		t.Fatalf("ide returned %d, want 0: %q", code, out)
	}
	if !strings.Contains(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21") {
		t.Fatalf("ide did not warn about the stale provided jar: %q", out)
	}
	if !strings.Contains(out, dead) {
		t.Fatalf("the warning does not name the dead path %s: %q", dead, out)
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

// The sync refresh runs the same writers as `ide` (ensureEditorFiles,
// updateIntellijLibIndex, updateEclipseClasspath, refreshIDEFiles),
// so the writer-level pins below cover the sync path too; a live
// `sync --maven` is environmentally blocked in the sandbox (the
// dev-deps POM is not in the local cache and Maven Central is
// unreachable), so the behaviour is pinned at the writer functions
// instead.

func TestCycle8B3_CollectEditorJarsSkipsStaleProvidedJar(t *testing.T) {
	dir := t.TempDir()
	goodJar := filepath.Join(dir, "good-1.0.jar")
	goodSrc := filepath.Join(dir, "good-1.0-sources.jar")
	for _, p := range []string{goodJar, goodSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	dead := filepath.Join(dir, "dead-1.0.jar")
	sources := filepath.Join(dir, "dead-1.0-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatal(err)
	}
	stale := resolver.Artifact{Coordinate: "com.example:dead:1.0", ArtifactFile: dead, Packaging: "jar", SourcesJar: sources}
	good := resolver.Artifact{Coordinate: "com.example:good:1.0", ArtifactFile: goodJar, Packaging: "jar", SourcesJar: goodSrc}
	var warned []string
	classes, srcMap := collectEditorJars([]resolver.Artifact{stale, good}, nil, func(msg string) { warned = append(warned, msg) })
	for _, c := range classes {
		if strings.Contains(c, "dead-1.0") {
			t.Errorf("dead binary jar leaked into classes: %v", classes)
		}
	}
	if len(classes) != 1 || classes[0] != filepath.ToSlash(goodJar) {
		t.Fatalf("classes = %v, want only the good jar", classes)
	}
	if _, ok := srcMap[filepath.ToSlash(dead)]; ok {
		t.Errorf("orphaned sources jar mapped for the dead binary: %v", srcMap)
	}
	if srcMap[filepath.ToSlash(goodJar)] != filepath.ToSlash(goodSrc) {
		t.Fatalf("sources = %v, want the good jar's sources mapped", srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "skipping provided com.example:dead:1.0") || !strings.Contains(warned[0], dead) {
		t.Fatalf("warnings = %v, want one naming the stale coordinate and dead path", warned)
	}

	// A stale extension artifact skips the same way (dependency
	// wording, not the provided wording).
	warned = nil
	classes, srcMap = collectEditorJars(nil, []resolver.Artifact{stale}, func(msg string) { warned = append(warned, msg) })
	if len(classes) != 0 || len(srcMap) != 0 {
		t.Fatalf("stale extension artifact leaked: classes=%v sources=%v", classes, srcMap)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "Skipping dependency com.example:dead:1.0") || !strings.Contains(warned[0], dead) {
		t.Fatalf("warnings = %v, want one naming the stale extension artifact and dead path", warned)
	}
}

func TestCycle8B3_EnsureEditorFilesSkipsStaleProvidedJar(t *testing.T) {
	dir := t.TempDir()
	dc := testDepsCommand(t, dir)
	goodJar := filepath.Join(t.TempDir(), "good-1.0.jar")
	goodSrc := filepath.Join(t.TempDir(), "good-1.0-sources.jar")
	for _, p := range []string{goodJar, goodSrc} {
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	dead := filepath.Join(t.TempDir(), "dead-1.0.jar")
	sources := filepath.Join(t.TempDir(), "dead-1.0-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:dead:1.0", ArtifactFile: dead, Packaging: "jar", SourcesJar: sources},
		{Coordinate: "com.example:good:1.0", ArtifactFile: goodJar, Packaging: "jar", SourcesJar: goodSrc},
	}
	var ensureErr error
	out := captureStdout(t, func() {
		ensureErr = dc.ensureEditorFiles(provided, nil, editorAll)
	})
	if ensureErr != nil {
		t.Fatalf("ensureEditorFiles: %v", ensureErr)
	}
	if !strings.Contains(out, "skipping provided com.example:dead:1.0") || !strings.Contains(out, dead) {
		t.Errorf("no warning naming the stale provided jar and dead path, output:\n%s", out)
	}
	for _, f := range []string{
		filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"),
		filepath.Join(dir, ".classpath"),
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
		if !strings.Contains(string(data), absSlash(goodJar)) {
			t.Errorf("good jar %s missing from %s:\n%s", goodJar, f, data)
		}
	}
}

func TestCycle8B3_UpdateIntellijLibIndexSkipsStaleProvidedJar(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	goodJar := filepath.Join(t.TempDir(), "good-1.0.jar")
	if err := os.WriteFile(goodJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(t.TempDir(), "dead-1.0.jar")
	sources := filepath.Join(t.TempDir(), "dead-1.0-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatal(err)
	}
	provided := []resolver.Artifact{
		{Coordinate: "com.example:dead:1.0", ArtifactFile: dead, Packaging: "jar", SourcesJar: sources},
	}
	extension := []resolver.Artifact{
		{Coordinate: "com.example:good:1.0", ArtifactFile: goodJar, Packaging: "jar"},
	}
	var updateErr error
	out := captureStdout(t, func() {
		updateErr = dc.updateIntellijLibIndex(provided, extension)
	})
	if updateErr != nil {
		t.Fatalf("updateIntellijLibIndex: %v", updateErr)
	}
	if !strings.Contains(out, "skipping provided com.example:dead:1.0") || !strings.Contains(out, dead) {
		t.Errorf("no warning naming the stale provided jar and dead path, output:\n%s", out)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), dead) {
		t.Errorf("dead path %s leaked into provided-deps.xml", dead)
	}
	if strings.Contains(string(data), sources) {
		t.Errorf("orphaned sources jar %s leaked into provided-deps.xml", sources)
	}
	// The healthy extension dep still gets its library XML
	// ("com.example:good:1.0" folds to com_example_good_1_0).
	if _, err := os.Stat(filepath.Join(dir, ".idea", "libraries", "com_example_good_1_0.xml")); err != nil {
		t.Errorf("healthy extension library XML missing: %v", err)
	}
	// A stale extension dep gets no library XML at all.
	staleExt := resolver.Artifact{Coordinate: "com.example:deadext:1.0", ArtifactFile: dead, Packaging: "jar", SourcesJar: sources}
	out = captureStdout(t, func() {
		updateErr = dc.updateIntellijLibIndex(nil, []resolver.Artifact{staleExt, extension[0]})
	})
	if updateErr != nil {
		t.Fatalf("updateIntellijLibIndex (stale extension): %v", updateErr)
	}
	if _, err := os.Stat(filepath.Join(dir, ".idea", "libraries", "com_example_deadext_1_0.xml")); !os.IsNotExist(err) {
		t.Errorf("stale extension dep got a library XML")
	}
	if !strings.Contains(out, "Skipping dependency com.example:deadext:1.0") || !strings.Contains(out, dead) {
		t.Errorf("no warning naming the stale extension dep and dead path, output:\n%s", out)
	}
}

func TestCycle8B3_VSCodeWritersSkipStaleProvidedJar(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	leafJar := filepath.Join(projectDir, "leaf.jar")
	makeTestJar(t, leafJar, "com/example/Leaf.class")
	goodJar := filepath.Join(projectDir, "good.jar")
	goodSrc := filepath.Join(projectDir, "good-sources.jar")
	makeTestJar(t, goodJar, "com/example/Good.class")
	if err := os.WriteFile(goodSrc, []byte("fake sources"), 0644); err != nil {
		t.Fatal(err)
	}
	dead := filepath.Join(projectDir, "dead.jar")
	sources := filepath.Join(projectDir, "dead-sources.jar")
	if err := os.WriteFile(sources, []byte("fake sources jar"), 0644); err != nil {
		t.Fatal(err)
	}
	stale := resolver.Artifact{Coordinate: "com.example:dead:1.0", Packaging: "jar", ArtifactFile: dead, Scope: resolver.ScopeProvided, SourcesJar: sources}
	good := resolver.Artifact{Coordinate: "com.example:good:1.0", Packaging: "jar", ArtifactFile: goodJar, Scope: resolver.ScopeProvided, SourcesJar: goodSrc}
	leaf := resolver.Artifact{Coordinate: "com.example:leaf:1.0", Packaging: "jar", ArtifactFile: leafJar, Scope: resolver.ScopeCompile}
	deps := []resolver.Artifact{stale, good, leaf}

	var warned []string
	jars, err := compileClasspathWithDeps(lib, cfg, deps, func(msg string) { warned = append(warned, msg) }, false)
	if err != nil {
		t.Fatalf("lenient compileClasspathWithDeps: %v", err)
	}
	for _, j := range jars {
		if j == dead {
			t.Errorf("dead path leaked into the compile classpath: %v", jars)
		}
	}
	found := map[string]bool{}
	for _, j := range jars {
		found[j] = true
	}
	if !found[leafJar] || !found[goodJar] {
		t.Fatalf("healthy jars missing from the compile classpath: %v", jars)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "skipping provided com.example:dead:1.0") || !strings.Contains(warned[0], dead) {
		t.Fatalf("warnings = %v, want one naming the stale provided jar and dead path", warned)
	}

	warned = nil
	srcMap, err := classpathSourcesWithDeps(lib, cfg, deps, func(msg string) { warned = append(warned, msg) })
	if err != nil {
		t.Fatalf("classpathSourcesWithDeps: %v", err)
	}
	if _, ok := srcMap[dead]; ok {
		t.Errorf("orphaned sources jar mapped for the dead binary: %v", srcMap)
	}
	if srcMap[goodJar] != goodSrc {
		t.Fatalf("sources = %v, want the good jar's sources mapped", srcMap)
	}

	// The strict (build) path is unchanged by this fix: a missing
	// jar still flows through to the compiler, which fails loudly
	// on it — the editor guard must never silently compile a
	// build against a partial classpath. Item 8: the dead path is
	// followed by the bundled Kotlin runtime jars, which the
	// Java-only branch appends (it used to fail to resolve them
	// in tests and append nothing).
	jars, err = compileClasspathWithDeps(lib, cfg, []resolver.Artifact{stale}, nil, true)
	if err != nil {
		t.Fatalf("strict compileClasspathWithDeps must not fail on a missing jar file: %v", err)
	}
	rtJars, err := lib.KotlinRuntimeJars(utils.DefaultKtVersion)
	if err != nil {
		t.Fatalf("bundled Kotlin runtime jars must resolve: %v", err)
	}
	wantStrict := append([]string{dead}, rtJars...)
	if len(jars) != len(wantStrict) {
		t.Fatalf("strict jars = %v, want %v", jars, wantStrict)
	}
	for i := range wantStrict {
		if jars[i] != wantStrict[i] {
			t.Fatalf("strict jars = %v, want %v", jars, wantStrict)
		}
	}
}

func TestCycle8B3_MigrateSkipsStaleProvidedJar(t *testing.T) {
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
	mc := NewMigrateCommand(fs, services.NewLogger(), lib)
	var jars, srcs []string
	out := captureStdout(t, func() { jars, srcs = mc.getProvidedDeps() })
	// ProvidedDependencies also returns the repo tool tree's own
	// jars (all real, on disk) — the assertion is that the stale
	// entry's dead binary and orphaned sources jar are absent.
	for _, j := range jars {
		if j == dead {
			t.Fatalf("getProvidedDeps jars contain the dead binary %s: %v", dead, jars)
		}
	}
	for _, s := range srcs {
		if s == sources {
			t.Fatalf("getProvidedDeps sources contain the orphaned sources jar %s: %v", sources, srcs)
		}
	}
	if !strings.Contains(out, "skipping provided org.jetbrains.kotlin:kotlin-stdlib:2.4.21") || !strings.Contains(out, dead) {
		t.Fatalf("no warning naming the stale provided jar and dead path: %q", out)
	}
}
