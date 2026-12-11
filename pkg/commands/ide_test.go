package commands

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// repoRoot returns the aixfy-cli-go checkout root (tests run in
// pkg/commands, two levels down).
func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func ideRepoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// makeTestJar writes a minimal zip jar with one .class entry.
func makeTestJar(t *testing.T, path, classEntry string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(classEntry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("fake class bytes")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// symlinkRepoToolTree links the checkout's new-layout tool dirs
// (platform/, runtime/, compilers/, optimizers/, tools/) into dir,
// so a LibService rooted at dir resolves the real bundled jars.
func symlinkRepoToolTree(t *testing.T, root, dir string) {
	t.Helper()
	for _, d := range []string{"platform", "runtime", "compilers", "optimizers", "tools"} {
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(dir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
	}
}

// realRepoLib wires a LibService at a temp project dir whose tool
// dirs symlink to the real checkout, so ProvidedDependencies(nil)
// returns the real runtime jars and android.jar.
func realRepoLib(t *testing.T, projectDir string) *services.LibService {
	t.Helper()
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, projectDir)
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return m
}

func TestCompileClasspathFromRealRepo(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()

	jars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(jars) < 50 {
		t.Fatalf("expected most of runtime on the classpath, got %d jars", len(jars))
	}
	seen := make(map[string]bool)
	var androidJar, runtimeJar string
	for _, jar := range jars {
		if seen[jar] {
			t.Fatalf("duplicate jar on classpath: %s", jar)
		}
		seen[jar] = true
		if _, err := os.Stat(jar); err != nil {
			t.Fatalf("classpath jar does not exist: %s", jar)
		}
		switch filepath.Base(jar) {
		case "android.jar":
			androidJar = jar
		case "AndroidRuntime.jar":
			runtimeJar = jar
		}
	}
	if androidJar == "" {
		t.Fatal("android.jar missing from compile classpath")
	}
	if runtimeJar == "" {
		t.Fatal("AndroidRuntime.jar missing from compile classpath")
	}
}

func TestCompileClasspathWarnsOnKotlinRuntimeFailure(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	cfg.Kotlin.Enabled = true
	cfg.Kotlin.CompilerVersion = "9.9.9" // no such compiler here

	var warned []string
	jars, err := compileClasspath(lib, cfg, func(msg string) { warned = append(warned, msg) })
	if err != nil {
		t.Fatal(err)
	}
	if len(jars) == 0 {
		t.Fatal("expected jars even when the Kotlin runtime cannot be resolved")
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "Kotlin runtime") {
		t.Fatalf("expected one Kotlin runtime warning, got %v", warned)
	}
}

// TestJavaClasspathAppendsKotlinStdlib pins the e76a851 behaviour
// on a populated install: a Java-only project's compile classpath
// carries a kotlin-stdlib jar, so javac never warns about the
// kotlin.annotation classes. (The fresh-install case — stdlib in
// no box — is covered by the on-demand fetch in
// BuildCommand.buildCompileClasspath, verified live, not here:
// it needs a Maven fetch, not a unit fixture.)
func TestJavaClasspathAppendsKotlinStdlib(t *testing.T) {
	projectDir := t.TempDir()
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, projectDir)
	// The shared fixture links only the tool tree, so its boxes
	// are empty (a fresh install). A populated install also has
	// cache/ (box indexes) and dependencies/ (the store) — link
	// those too, or KotlinRuntimeJars finds no stdlib anywhere
	// and the append silently skips, exactly like a fresh
	// install.
	for _, d := range []string{"cache", "dependencies"} {
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(projectDir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
	}
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.NewDefaultConfig() // Java-only, Kotlin disabled

	jars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !classpathHasKotlinStdlib(jars) {
		t.Fatalf("Java compile classpath carries no kotlin-stdlib jar (%d jars)", len(jars))
	}
}

func TestClasspathHasKotlinStdlib(t *testing.T) {
	cases := []struct {
		cp   []string
		want bool
	}{
		{nil, false},
		{[]string{"/x/android.jar", "/x/AndroidRuntime.jar"}, false},
		{[]string{"/x/kotlin-stdlib.jar"}, true},
		{[]string{"/x/kotlin-stdlib-2.4.21.jar"}, true},
		{[]string{"/x/kotlin-stdlib-jdk8-1.9.24.jar"}, true},
		{[]string{"/x/kotlin-stdlib-2.4.21-sources.jar"}, true},
		{[]string{"/x/my-kotlin-stdlib.jar"}, false}, // prefix, not suffix
	}
	for _, c := range cases {
		if got := classpathHasKotlinStdlib(c.cp); got != c.want {
			t.Errorf("classpathHasKotlinStdlib(%v) = %v, want %v", c.cp, got, c.want)
		}
	}
}

func TestValidStdlibJar(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "kotlin-stdlib-2.4.21.jar")
	makeTestJar(t, good, "kotlin/jvm/internal/Intrinsics.class")
	if !validStdlibJar(good) {
		t.Fatal("validStdlibJar rejected a well-formed jar")
	}
	corrupt := filepath.Join(dir, "kotlin-stdlib-corrupt.jar")
	if err := os.WriteFile(corrupt, []byte("this is not a zip file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if validStdlibJar(corrupt) {
		t.Fatal("validStdlibJar accepted a corrupt jar")
	}
	if validStdlibJar(filepath.Join(dir, "missing.jar")) {
		t.Fatal("validStdlibJar accepted a missing jar")
	}
}

func TestClasspathSourcesSeededCache(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()

	// Seed the provided-deps cache with one artifact that carries a
	// sources jar pointing at a real jar in the checkout.
	root := ideRepoRoot(t)
	realJar := filepath.Join(root, "runtime", "AndroidRuntime.jar")
	srcJar := filepath.Join(t.TempDir(), "AndroidRuntime-sources.jar")
	makeTestJar(t, srcJar, "com/google/appinventor/components/runtime/Foo.java")
	art := map[string]resolver.Artifact{
		"com.example:fake:1.0": {
			Coordinate:   "com.example:fake:1.0",
			Scope:        resolver.ScopeProvided,
			ArtifactFile: realJar,
			SourcesJar:   srcJar,
			Packaging:    "jar",
		},
	}
	cacheDir := filepath.Join(home, "cache")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, utils.ProvidedDepsBoxName+".json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AIXFY_HOME", home)
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.NewDefaultConfig()

	sources, err := classpathSources(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sources[realJar]; got != srcJar {
		t.Fatalf("expected sources[%s] = %s, got %q (map: %v)", realJar, srcJar, got, sources)
	}

	// A sources jar that does not exist on disk is skipped.
	missing := filepath.Join(t.TempDir(), "missing-sources.jar")
	art["com.example:fake:1.0"] = resolver.Artifact{
		Coordinate:   "com.example:fake:1.0",
		Scope:        resolver.ScopeProvided,
		ArtifactFile: realJar,
		SourcesJar:   missing,
		Packaging:    "jar",
	}
	data, err = json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, utils.ProvidedDepsBoxName+".json"), data, 0644); err != nil {
		t.Fatal(err)
	}
	lib2, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	sources, err = classpathSources(lib2, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("expected no sources for a missing sources jar, got %v", sources)
	}
}

// B-IMP-1: refreshIDEFiles must resolve the dependencies once and
// pass them down — the WithDeps variants must return exactly what the
// resolving variants return, or the single-resolution path silently
// diverges from the build path.
func TestCompileClasspathWithDepsMatchesResolve(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		t.Fatal(err)
	}
	wantJars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotJars, err := compileClasspathWithDeps(lib, cfg, deps, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotJars) != len(wantJars) {
		t.Fatalf("compileClasspathWithDeps = %d jars, want %d", len(gotJars), len(wantJars))
	}
	for i := range wantJars {
		if gotJars[i] != wantJars[i] {
			t.Fatalf("compileClasspathWithDeps[%d] = %s, want %s", i, gotJars[i], wantJars[i])
		}
	}
	wantSources, err := classpathSources(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotSources, err := classpathSourcesWithDeps(lib, cfg, deps, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(gotSources) != len(wantSources) {
		t.Fatalf("classpathSourcesWithDeps = %v, want %v", gotSources, wantSources)
	}
	for k, v := range wantSources {
		if gotSources[k] != v {
			t.Fatalf("classpathSourcesWithDeps[%s] = %q, want %q", k, gotSources[k], v)
		}
	}
}

// FIMP-1: a ClasspathJars error on one artifact must fail the build
// path loudly (strict) and only warn on the editor path (lenient) —
// the strict error names the coordinate, and the lenient path keeps
// the jars that did resolve (the D-P2-18 shape: the failed artifact's
// own jar is unknown, but the healthy jars around it are usable).
func TestCompileClasspathWithDepsStrictFailsOnClassesJarError(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	leafJar := filepath.Join(projectDir, "leaf.jar")
	makeTestJar(t, leafJar, "com/example/Leaf.class")
	// mid fails ClassesJar() (unexpected packaging) but its
	// dependency leaf is healthy — the D-P2-18 shape.
	// NEW-20: mid must be a genuinely bad packaging here, not
	// "pom" — a pom artifact is skipped by design now (no classes
	// to resolve), so it no longer produces an error to surface.
	mid := resolver.Artifact{Coordinate: "com.example:mid:1.0", Packaging: "war", ArtifactFile: filepath.Join(projectDir, "mid.war"), Scope: resolver.ScopeCompile, Dependencies: []string{"com.example:leaf:1.0"}}
	leaf := resolver.Artifact{Coordinate: "com.example:leaf:1.0", Packaging: "jar", ArtifactFile: leafJar, Scope: resolver.ScopeCompile}
	deps := []resolver.Artifact{mid, leaf}

	if _, err := compileClasspathWithDeps(lib, cfg, deps, nil, true); err == nil {
		t.Fatalf("strict compileClasspathWithDeps must fail on a ClassesJar() error, got nil")
	} else if !strings.Contains(err.Error(), "com.example:mid:1.0") {
		t.Fatalf("strict error must name the failing coordinate, got: %v", err)
	}

	var warned []string
	jars, err := compileClasspathWithDeps(lib, cfg, deps, func(msg string) { warned = append(warned, msg) }, false)
	if err != nil {
		t.Fatalf("lenient compileClasspathWithDeps must not fail: %v", err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "com.example:mid:1.0") {
		t.Fatalf("lenient path must warn once naming the coordinate, got: %v", warned)
	}
	want := map[string]bool{leafJar: true}
	// Item 8: the Kotlin runtime ships bundled in the tool tree
	// now, so the Java-only branch appends it here too — it used
	// to fail to resolve the runtime in tests and append nothing.
	// The pin is still the leaf jar only; the runtime jars ride
	// along by design (they silence javac's kotlin-enum warnings).
	if rtJars, err := lib.KotlinRuntimeJars(utils.DefaultKtVersion); err == nil {
		for _, j := range rtJars {
			want[j] = true
		}
	}
	if len(jars) != len(want) {
		t.Fatalf("lenient jars = %v, want exactly %v", jars, want)
	}
	for _, j := range jars {
		if !want[j] {
			t.Fatalf("lenient jars = %v, want exactly %v", jars, want)
		}
	}
}

// NEW-20: a pom-packaged artifact (Kotlin-multiplatform root,
// e.g. kotlinx-coroutines-core) has no classes by design — the
// strict path must NOT fail on it, while the -jvm variant below
// it still lands on the classpath. The FIMP-1 strictness above
// only covers genuinely bad packagings.
func TestCompileClasspathWithDepsStrictSkipsPomArtifact(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	jvmJar := filepath.Join(projectDir, "kotlinx-coroutines-core-jvm-1.8.0.jar")
	makeTestJar(t, jvmJar, "com/example/Jvm.class")
	pom := resolver.Artifact{Coordinate: "org.jetbrains.kotlinx:kotlinx-coroutines-core:1.8.0", Packaging: "pom", ArtifactFile: filepath.Join(projectDir, "kotlinx-coroutines-core-1.8.0.pom"), Scope: resolver.ScopeCompile, Dependencies: []string{"org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0"}}
	jvm := resolver.Artifact{Coordinate: "org.jetbrains.kotlinx:kotlinx-coroutines-core-jvm:1.8.0", Packaging: "jar", ArtifactFile: jvmJar, Scope: resolver.ScopeCompile}
	deps := []resolver.Artifact{pom, jvm}

	jars, err := compileClasspathWithDeps(lib, cfg, deps, nil, true)
	if err != nil {
		t.Fatalf("strict compileClasspathWithDeps must not fail on a pom-packaged artifact: %v", err)
	}
	found := false
	for _, j := range jars {
		if j == jvmJar {
			found = true
		}
	}
	if !found {
		t.Fatalf("strict jars = %v, want the -jvm variant %s on the classpath", jars, jvmJar)
	}
}

func TestUpdateVSCodeSettings(t *testing.T) {
	projectDir := t.TempDir()
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	jars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	// One jar carries a sources jar; it must be attached, never listed.
	srcJar := filepath.Join(t.TempDir(), "AndroidRuntime-sources.jar")
	makeTestJar(t, srcJar, "com/google/appinventor/components/runtime/Foo.java")
	var binJar string
	for _, j := range jars {
		if filepath.Base(j) == "AndroidRuntime.jar" {
			binJar = j
			break
		}
	}
	if binJar == "" {
		t.Fatal("AndroidRuntime.jar not on classpath")
	}
	sources := map[string]string{binJar: srcJar}

	// A fake JDK dir: no bin/java, so the runtime name falls back to
	// the directory base name ("jdk-17" -> JavaSE-17).
	jdkHome := filepath.Join(t.TempDir(), "jdk-17")
	if err := os.MkdirAll(jdkHome, 0755); err != nil {
		t.Fatal(err)
	}

	// Pre-existing user settings must survive the merge.
	settingsPath := filepath.Join(projectDir, ".vscode", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte("{\n  \"editor.fontSize\": 14,\n  \"java.project.sourcePaths\": [\"other\"]\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := updateVSCodeSettings(projectDir, jars, sources, jdkHome); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, settingsPath)
	if got := settings["editor.fontSize"]; got != float64(14) {
		t.Fatalf("user key lost in merge: editor.fontSize = %v", got)
	}

	libs, ok := settings["java.project.referencedLibraries"].(map[string]any)
	if !ok {
		t.Fatal("java.project.referencedLibraries is not an object")
	}
	include, ok := libs["include"].([]any)
	if !ok {
		t.Fatal("referencedLibraries.include is not an array")
	}
	if len(include) != len(jars) {
		t.Fatalf("include has %d entries, classpath has %d", len(include), len(jars))
	}
	seen := make(map[string]bool)
	for i, v := range include {
		s, ok := v.(string)
		if !ok || s == "" {
			t.Fatalf("include[%d] is not a path: %v", i, v)
		}
		if seen[s] {
			t.Fatalf("duplicate in include: %s", s)
		}
		seen[s] = true
		// Entries are project-relative when the jar lives inside
		// the project (here via the lib/ symlink the fixture
		// creates); resolve them against the project dir.
		p := s
		if !filepath.IsAbs(p) {
			p = filepath.Join(projectDir, p)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("include entry does not exist: %s", s)
		}
	}
	// The runtime jar lives under the fixture's lib/ symlink, so it
	// is emitted project-relative, not absolute.
	wantBin := editorRelPath(projectDir, binJar)
	if !seen[wantBin] {
		t.Fatalf("binary jar %s missing from include", wantBin)
	}
	if seen[filepath.ToSlash(srcJar)] {
		t.Fatalf("sources jar %s must never be in include", srcJar)
	}

	sourcesMap, ok := libs["sources"].(map[string]any)
	if !ok {
		t.Fatal("referencedLibraries.sources is not an object")
	}
	if got := sourcesMap[wantBin]; got != editorRelPath(projectDir, srcJar) {
		t.Fatalf("sources[%s] = %v, want %s", wantBin, got, srcJar)
	}
	exclude, ok := libs["exclude"].([]any)
	if !ok || len(exclude) != 1 || exclude[0] != editorRelPath(projectDir, srcJar) {
		t.Fatalf("exclude = %v, want [%s]", exclude, srcJar)
	}

	// sourcePaths merges: the pre-existing "other" entry survives
	// and "src" is ensured (the old code overwrote the list).
	if got := settings["java.project.sourcePaths"]; len(got.([]any)) != 2 || got.([]any)[0] != "other" || got.([]any)[1] != "src" {
		t.Fatalf("sourcePaths = %v, want [other src]", got)
	}
	if got := settings["java.project.outputPath"]; got != ".AIXFY/build/classes" {
		t.Fatalf("outputPath = %v, want .AIXFY/build/classes", got)
	}
	if got := settings["java.completion.filteredTypes"]; len(got.([]any)) != 1 || got.([]any)[0] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [java.awt.*]", got)
	}
	// Snippets are accepted with Tab as well as Enter.
	if got := settings["editor.tabCompletion"]; got != "on" {
		t.Fatalf("editor.tabCompletion = %v, want \"on\"", got)
	}
	runtimes, ok := settings["java.configuration.runtimes"].([]any)
	if !ok || len(runtimes) != 1 {
		t.Fatalf("runtimes = %v, want one entry", settings["java.configuration.runtimes"])
	}
	rt, ok := runtimes[0].(map[string]any)
	if !ok || rt["name"] != "JavaSE-17" || rt["default"] != true || rt["path"] != filepath.ToSlash(jdkHome) {
		t.Fatalf("runtime entry = %v, want JavaSE-17/default/path %s", rt, jdkHome)
	}

	// Empty JDK home omits the runtimes key entirely.
	projectDir2 := t.TempDir()
	if err := updateVSCodeSettings(projectDir2, jars, sources, ""); err != nil {
		t.Fatal(err)
	}
	settings2 := readJSON(t, filepath.Join(projectDir2, ".vscode", "settings.json"))
	if _, ok := settings2["java.configuration.runtimes"]; ok {
		t.Fatal("runtimes key present with empty jdkHome")
	}
}

func TestJavaRuntimeNameRealJDK(t *testing.T) {
	jdkHome := os.Getenv("JAVA_HOME")
	if jdkHome == "" {
		t.Skip("JAVA_HOME not set; cannot verify java -version parsing")
	}
	if got := javaRuntimeName(jdkHome); !strings.HasPrefix(got, "JavaSE-") {
		t.Fatalf("javaRuntimeName(%q) = %q", jdkHome, got)
	}
	if major, err := jdkMajorVersion(jdkHome); err != nil || major < 8 {
		t.Fatalf("jdkMajorVersion(%q) = %d, %v", jdkHome, major, err)
	}
}

// TestJdkMajorVersionTimesOut (B-P2-25): a hung `java -version`
// used to hang `aixfy ide` forever — the probe is now bounded by
// javaVersionProbeTimeout.
func TestJdkMajorVersionTimesOut(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A fake java that never answers. exec replaces the shell with
	// sleep, so the sleeper IS the direct child: CommandContext
	// kills the direct child, and the probe returns promptly. (A
	// plain `sleep` call would leave the sleeper as a grandchild
	// holding the pipe open past the kill — Go only kills the
	// direct child — and the probe would wait out the sleep.)
	if err := os.WriteFile(filepath.Join(binDir, "java"), []byte("#!/bin/sh\nexec /bin/sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := javaVersionProbeTimeout
	javaVersionProbeTimeout = 100 * time.Millisecond
	defer func() { javaVersionProbeTimeout = old }()
	start := time.Now()
	if _, err := jdkMajorVersion(dir); err == nil {
		t.Fatal("jdkMajorVersion with a hung java: want an error, got none")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("jdkMajorVersion with a hung java took %v, want it bounded", elapsed)
	}
}

func TestUpdateVSCodeExtensions(t *testing.T) {
	projectDir := t.TempDir()
	extPath := filepath.Join(projectDir, ".vscode", "extensions.json")
	if err := os.MkdirAll(filepath.Dir(extPath), 0755); err != nil {
		t.Fatal(err)
	}
	// Existing recommendations + an unrelated key, both must survive.
	if err := os.WriteFile(extPath, []byte("{\n  \"recommendations\": [\"foo.bar\", \"redhat.java\"],\n  \"unwantedRecommendations\": [\"spam.ext\"]\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := updateVSCodeExtensions(projectDir, true); err != nil {
		t.Fatal(err)
	}
	ext := readJSON(t, extPath)
	recs, ok := ext["recommendations"].([]any)
	if !ok {
		t.Fatal("recommendations is not an array")
	}
	want := map[string]bool{
		"foo.bar": true, "redhat.java": true,
		"vscjava.vscode-java-pack": true, "JetBrains.kotlin-server": true,
	}
	if len(recs) != len(want) {
		t.Fatalf("recommendations = %v, want exactly %v (deduped)", recs, want)
	}
	for _, r := range recs {
		if !want[r.(string)] {
			t.Fatalf("unexpected recommendation %q", r)
		}
	}
	if got := ext["unwantedRecommendations"]; len(got.([]any)) != 1 {
		t.Fatalf("unrelated key lost: unwantedRecommendations = %v", got)
	}

	// Without Kotlin, the kotlin server is not recommended.
	projectDir2 := t.TempDir()
	if err := updateVSCodeExtensions(projectDir2, false); err != nil {
		t.Fatal(err)
	}
	ext2 := readJSON(t, filepath.Join(projectDir2, ".vscode", "extensions.json"))
	recs2 := ext2["recommendations"].([]any)
	if len(recs2) != 2 {
		t.Fatalf("recommendations without Kotlin = %v, want 2 entries", recs2)
	}
	for _, r := range recs2 {
		if r == "JetBrains.kotlin-server" {
			t.Fatal("kotlin server recommended without Kotlin")
		}
	}
}

func TestUpdateKotlinWorkspace(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, projectDir)
	cfg := config.NewDefaultConfig()
	jars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srcJar := filepath.Join(t.TempDir(), "AndroidRuntime-sources.jar")
	makeTestJar(t, srcJar, "com/google/appinventor/components/runtime/Foo.java")
	var binJar string
	for _, j := range jars {
		if filepath.Base(j) == "AndroidRuntime.jar" {
			binJar = j
			break
		}
	}
	sources := map[string]string{binJar: srcJar}
	jdkHome := filepath.Join(t.TempDir(), "jdk-21")
	if err := os.MkdirAll(jdkHome, 0755); err != nil {
		t.Fatal(err)
	}

	if err := updateKotlinWorkspace(projectDir, jars, sources, jdkHome); err != nil {
		t.Fatal(err)
	}
	wsPath := filepath.Join(projectDir, "workspace.json")
	data, err := os.ReadFile(wsPath)
	if err != nil {
		t.Fatal(err)
	}
	var ws kotlinWorkspace
	if err := json.Unmarshal(data, &ws); err != nil {
		t.Fatalf("workspace.json does not parse: %v", err)
	}
	if len(ws.Modules) != 1 {
		t.Fatalf("modules = %d, want 1", len(ws.Modules))
	}
	mod := ws.Modules[0]
	if mod.Name != filepath.Base(projectDir) || mod.Type != "JAVA_MODULE" {
		t.Fatalf("module = %+v, want name %s type JAVA_MODULE", mod, filepath.Base(projectDir))
	}
	if len(mod.Dependencies) != len(jars)+1 {
		t.Fatalf("dependencies = %d, want %d (jars + inheritedSdk)", len(mod.Dependencies), len(jars)+1)
	}
	last := mod.Dependencies[len(mod.Dependencies)-1]
	if last.Type != "inheritedSdk" {
		t.Fatalf("last dependency = %+v, want inheritedSdk", last)
	}
	for _, d := range mod.Dependencies[:len(mod.Dependencies)-1] {
		// kotlin-lsp 271.2085.0 rejects "COMPILE": its
		// DependencyDataScope enum has lowercase @SerialName values.
		if d.Type != "library" || d.Scope != "compile" || d.Name == "" {
			t.Fatalf("dependency = %+v, want library/compile", d)
		}
	}
	// Content roots are project-relative: the src dir lives inside
	// the project, so it is "src", not an absolute path.
	if len(mod.ContentRoots) != 1 || mod.ContentRoots[0].Path != "src" {
		t.Fatalf("contentRoots = %+v, want path src", mod.ContentRoots)
	}
	// "JAVA_SOURCE" parsed fine but put the file in no source root,
	// so Kotlin analysis silently never ran; the server wants
	// "java-source".
	if len(mod.ContentRoots[0].SourceRoots) != 1 || mod.ContentRoots[0].SourceRoots[0].Type != "java-source" {
		t.Fatalf("sourceRoots = %+v, want java-source", mod.ContentRoots[0].SourceRoots)
	}
	if len(ws.Libraries) != len(jars) {
		t.Fatalf("libraries = %d, want %d", len(ws.Libraries), len(jars))
	}
	for _, libEntry := range ws.Libraries {
		if libEntry.Name == "" || strings.HasSuffix(libEntry.Name, ".jar") {
			t.Fatalf("library name = %q, want jar name minus .jar", libEntry.Name)
		}
		for _, root := range libEntry.Roots {
			p := root.Path
			if !filepath.IsAbs(p) {
				p = filepath.Join(projectDir, p)
			}
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("library %s root does not exist: %s", libEntry.Name, root.Path)
			}
		}
		if libEntry.Name == "AndroidRuntime" {
			if len(libEntry.Roots) != 2 || libEntry.Roots[1].Type != "SOURCES" {
				t.Fatalf("AndroidRuntime roots = %+v, want CLASSES + SOURCES", libEntry.Roots)
			}
		}
	}
	if len(ws.SDKs) != 1 || ws.SDKs[0].Name != "JavaSE-21" || ws.SDKs[0].Type != "JDK" {
		t.Fatalf("sdks = %+v, want one JavaSE-21 JDK", ws.SDKs)
	}
	// The remaining format corrections are only visible in the raw
	// JSON (a missing key and an explicit null unmarshal the same
	// into the struct): library "type" must be present-null,
	// SDK "version" present-null + "additionalData" "", and
	// kotlinSettings must be [] (a list), not {}.
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	libsRaw, ok := raw["libraries"].([]any)
	if !ok || len(libsRaw) == 0 {
		t.Fatal("libraries missing from raw workspace.json")
	}
	for i, l := range libsRaw {
		lm, ok := l.(map[string]any)
		if !ok {
			t.Fatalf("libraries[%d] is not an object", i)
		}
		v, present := lm["type"]
		if !present || v != nil {
			t.Fatalf("libraries[%d].type = %v (present=%v), want present null (LibraryData.type is required)", i, v, present)
		}
	}
	sdksRaw, ok := raw["sdks"].([]any)
	if !ok || len(sdksRaw) != 1 {
		t.Fatalf("sdks = %v, want one entry", raw["sdks"])
	}
	sdkRaw := sdksRaw[0].(map[string]any)
	if v, present := sdkRaw["version"]; !present || v != nil {
		t.Fatalf("sdks[0].version = %v (present=%v), want present null", v, present)
	}
	if got := sdkRaw["additionalData"]; got != "" {
		t.Fatalf("sdks[0].additionalData = %v, want \"\"", got)
	}
	ks, ok := raw["kotlinSettings"].([]any)
	if !ok {
		t.Fatalf("kotlinSettings = %v (%T), want a list", raw["kotlinSettings"], raw["kotlinSettings"])
	}
	if len(ks) != 0 {
		t.Fatalf("kotlinSettings = %v, want []", ks)
	}
	if ws.KotlinSettings == nil {
		t.Fatal("kotlinSettings missing")
	}
}

func TestRefreshIDEFiles(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	// Reuse the real-repo lib fixture, but refreshIDEFiles needs the
	// FileService for the same project dir.
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, projectDir)
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.NewDefaultConfig()
	// refreshIDEFiles needs a JDK for workspace.json; point it at a
	// real JDK when one is available (JAVA_HOME may be unset in the
	// test env — the sandbox keeps one under ~/workspace/tools).
	if jdk := os.Getenv("JAVA_HOME"); jdk == "" {
		if home, err := os.UserHomeDir(); err == nil {
			if cand := filepath.Join(home, "workspace", "tools", "jdk-17"); dirExists(cand) {
				t.Setenv("JAVA_HOME", cand)
			}
		}
	}

	if err := refreshIDEFiles(fs, lib, cfg, nil); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	libs := settings["java.project.referencedLibraries"].(map[string]any)
	include := libs["include"].([]any)
	if len(include) < 50 {
		t.Fatalf("settings include has %d entries, want the full classpath", len(include))
	}
	for _, v := range include {
		p := v.(string)
		if !filepath.IsAbs(p) {
			p = filepath.Join(projectDir, p)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("include entry does not exist: %s", v)
		}
	}
	ext := readJSON(t, filepath.Join(projectDir, ".vscode", "extensions.json"))
	recs := ext["recommendations"].([]any)
	for _, r := range recs {
		if r == "JetBrains.kotlin-server" {
			t.Fatal("kotlin server recommended with no Kotlin in the project")
		}
	}
	if _, err := os.Stat(filepath.Join(projectDir, "workspace.json")); err != nil {
		t.Fatalf("workspace.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(projectDir, ".vscode", "aixfy.code-snippets")); err != nil {
		t.Fatalf("aixfy.code-snippets missing: %v", err)
	}

	// Enabling Kotlin in the config turns the Kotlin server
	// recommendation on. (A bare .kt file alone used to do it, but
	// the recommendation and the stdlib now share one condition:
	// cfg.Kotlin.Enabled — a .kt file without Kotlin enabled gets
	// neither the server nor the stdlib.)
	cfg.Kotlin.Enabled = true
	if err := refreshIDEFiles(fs, lib, cfg, nil); err != nil {
		t.Fatal(err)
	}
	ext = readJSON(t, filepath.Join(projectDir, ".vscode", "extensions.json"))
	recs = ext["recommendations"].([]any)
	found := false
	for _, r := range recs {
		if r == "JetBrains.kotlin-server" {
			found = true
		}
	}
	if !found {
		t.Fatalf("kotlin server not recommended after adding a .kt file: %v", recs)
	}
}

func TestIdeCommandAbortsBeforePruneOnResolveError(t *testing.T) {
	// A resolution failure must abort BEFORE any IDE file is touched:
	// updateIntellijLibIndex prunes stale library files and rewrites
	// provided-deps.xml, so resolving first and failing late would
	// wipe good files and only fail afterwards.
	projectDir := t.TempDir()

	// Fake JDK dir: JavaHomeDir requires bin/java AND bin/javac
	// (a JRE is not a JDK).
	jdkDir := filepath.Join(t.TempDir(), "jdk-17")
	if err := os.MkdirAll(filepath.Join(jdkDir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{"java", "javac"} {
		if err := os.WriteFile(filepath.Join(jdkDir, "bin", exe), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	yml := "java_home: '" + filepath.ToSlash(jdkDir) + "'\ndependencies:\n  - 'bad.aar'\n"
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	// A local .aar that is not a valid zip: ExtensionDependencies
	// fails extracting it, so resolution errors.
	depsDir := filepath.Join(projectDir, "deps")
	if err := os.MkdirAll(depsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(depsDir, "bad.aar"), []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}

	// Pre-existing IDE files with sentinel contents: the prune step
	// would delete the per-dep xml and rewrite the other two.
	sentinels := map[string]string{
		filepath.Join(projectDir, ".idea", "libraries", "com_example_foo_1_0_0.xml"): "KEEP-ME",
		filepath.Join(projectDir, ".idea", "libraries", "provided-deps.xml"):         "KEEP-ME",
		filepath.Join(projectDir, ".classpath"):                                      "KEEP-ME",
		filepath.Join(projectDir, ".idea", "test.iml"):                               "KEEP-ME",
	}
	for p, content := range sentinels {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ide := NewIdeCommand(fs, services.NewLogger(), lib)
	if code := ide.Run(); code != 1 {
		t.Fatalf("ide.Run() = %d, want 1 (resolution failure)", code)
	}
	for p, want := range sentinels {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("sentinel file %s is gone after the failed run: %v", p, err)
		}
		if string(got) != want {
			t.Errorf("sentinel file %s was rewritten by the failed run: %q", p, got)
		}
	}
}

func TestIdeSyncDrift(t *testing.T) {
	// `aixfy ide` regenerates from the last synced resolution, so a
	// dependency added to or removed from aixfy.yml after the last
	// sync must produce a warning naming it — otherwise the editor
	// files silently keep the old set (a removed dep stays listed:
	// the Gradle-shaped branch of ExtensionDependencies collects
	// the whole cached box).
	projectDir := t.TempDir()
	yml := "dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n"
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(projectDir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	writeLastSync := func(t *testing.T, deps []string) {
		t.Helper()
		// The recorded metadata must match the config on every
		// field ideSyncDrift compares (B2-L8: all ten sync inputs,
		// not just the dep lists) — a partial record would report
		// drift for fields the test never changed.
		meta := SyncMetadata{
			Dependencies: deps, SharedDeps: cfg.SharedDeps,
			ProvidedDependencies: cfg.ProvidedDependencies, CompileTime: cfg.CompileTime,
			Overrides: cfg.Override, Excludes: cfg.Excludes,
			KotlinEnabled: cfg.Kotlin.Enabled, KotlinVersion: cfg.Kotlin.CompilerVersion,
			XtendEnabled: cfg.Xtend, Resolver: cfg.Resolver, Repositories: cfg.Repositories,
		}
		b, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json"), b, 0644); err != nil {
			t.Fatal(err)
		}
	}

	// No last_sync.json yet: nothing stale to warn about.
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift without last_sync.json = %q, want empty", got)
	}
	// Last sync matches the yml: no drift.
	writeLastSync(t, []string{"com.google.code.gson:gson:2.10.1"})
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift in sync = %q, want empty", got)
	}
	// The yml lost a dep the last sync had: removed is named.
	writeLastSync(t, []string{"com.google.code.gson:gson:2.10.1", "org.jetbrains.kotlin:kotlin-stdlib:2.4.21"})
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "removed") || !strings.Contains(got, "kotlin-stdlib:2.4.21") {
		t.Errorf("ideSyncDrift after removal = %q, want it to name the removed kotlin-stdlib", got)
	}
	// The yml gained a dep the last sync lacks: added is named.
	writeLastSync(t, []string{"org.jetbrains.kotlin:kotlin-stdlib:2.4.21"})
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "added") || !strings.Contains(got, "gson:2.10.1") {
		t.Errorf("ideSyncDrift after addition = %q, want it to name the added gson", got)
	}
	// Reordering alone is not drift (same set, different order).
	cfg.Dependencies = append(cfg.Dependencies, "org.jetbrains.kotlin:kotlin-stdlib:2.4.21")
	writeLastSync(t, []string{"org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "com.google.code.gson:gson:2.10.1"})
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift after reorder = %q, want empty", got)
	}
}

func TestEditorRelPath(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "proj")
	// An absolute path outside the project stays absolute — on
	// Windows filepath.Abs prepends the current drive, so derive
	// the expectation from Abs instead of hard-coding a Unix path.
	elsewhereAbs, err := filepath.Abs("/elsewhere/x.jar")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(projectDir, "deps", "x.jar"), "deps/x.jar"},
		{filepath.Join(projectDir, ".AIXFY", "build", "raw", "classes.jar"), ".AIXFY/build/raw/classes.jar"},
		{filepath.Join(projectDir, "src"), "src"},
		{"/elsewhere/x.jar", filepath.ToSlash(elsewhereAbs)},
		{filepath.Join(filepath.Dir(projectDir), "other", "y.jar"), filepath.ToSlash(filepath.Join(filepath.Dir(projectDir), "other", "y.jar"))},
	}
	for _, c := range cases {
		if got := editorRelPath(projectDir, c.path); got != c.want {
			t.Errorf("editorRelPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestRelativePathsInEditorFiles(t *testing.T) {
	projectDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectDir, "src"), 0755); err != nil {
		t.Fatal(err)
	}
	// One jar inside the project (a local dep) with an in-project
	// sources jar, one jar outside it (the real runtime jar).
	inJar := filepath.Join(projectDir, "deps", "local-1.0.jar")
	makeTestJar(t, inJar, "com/example/Local.class")
	inSrc := filepath.Join(projectDir, "deps", "local-1.0-sources.jar")
	makeTestJar(t, inSrc, "com/example/Local.java")
	root := ideRepoRoot(t)
	outJar := filepath.Join(root, "runtime", "AndroidRuntime.jar")
	jars := []string{inJar, outJar}
	sources := map[string]string{inJar: inSrc}

	if err := updateVSCodeSettings(projectDir, jars, sources, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	libs := settings["java.project.referencedLibraries"].(map[string]any)
	include := libs["include"].([]any)
	if len(include) != 2 || include[0] != "deps/local-1.0.jar" {
		t.Fatalf("include = %v, want [deps/local-1.0.jar <absolute AndroidRuntime>]", include)
	}
	if include[1] != filepath.ToSlash(outJar) {
		t.Fatalf("outside jar must stay absolute: include[1] = %v", include[1])
	}
	sourcesMap := libs["sources"].(map[string]any)
	if got := sourcesMap["deps/local-1.0.jar"]; got != "deps/local-1.0-sources.jar" {
		t.Fatalf("sources = %v, want deps/local-1.0.jar -> deps/local-1.0-sources.jar", sourcesMap)
	}
	exclude := libs["exclude"].([]any)
	if len(exclude) != 1 || exclude[0] != "deps/local-1.0-sources.jar" {
		t.Fatalf("exclude = %v, want [deps/local-1.0-sources.jar]", exclude)
	}
	// Every include entry resolves to a real file from the project dir.
	for _, v := range include {
		p := v.(string)
		if !filepath.IsAbs(p) {
			p = filepath.Join(projectDir, p)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("include entry does not resolve: %s", v)
		}
	}

	// No JDK means no workspace.json at all now (an SDK-less
	// workspace declares inheritedSdk but no SDK).
	if err := updateKotlinWorkspace(projectDir, jars, sources, ""); err == nil {
		t.Fatal("updateKotlinWorkspace with no JDK must fail instead of writing an SDK-less workspace")
	}
	jdkHome := filepath.Join(t.TempDir(), "jdk-21")
	if err := os.MkdirAll(jdkHome, 0755); err != nil {
		t.Fatal(err)
	}
	if err := updateKotlinWorkspace(projectDir, jars, sources, jdkHome); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, "workspace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	libsRaw := raw["libraries"].([]any)
	first := libsRaw[0].(map[string]any)
	if first["name"] != "local-1.0" {
		t.Fatalf("first library = %v, want local-1.0", first["name"])
	}
	roots := first["roots"].([]any)
	if len(roots) != 2 {
		t.Fatalf("local-1.0 roots = %v, want CLASSES + SOURCES", roots)
	}
	if roots[0].(map[string]any)["path"] != "deps/local-1.0.jar" || roots[0].(map[string]any)["type"] != "CLASSES" {
		t.Fatalf("CLASSES root = %v, want deps/local-1.0.jar", roots[0])
	}
	if roots[1].(map[string]any)["path"] != "deps/local-1.0-sources.jar" || roots[1].(map[string]any)["type"] != "SOURCES" {
		t.Fatalf("SOURCES root = %v, want deps/local-1.0-sources.jar", roots[1])
	}
	mod := raw["modules"].([]any)[0].(map[string]any)
	cr := mod["contentRoots"].([]any)[0].(map[string]any)
	if cr["path"] != "src" {
		t.Fatalf("contentRoot path = %v, want src", cr["path"])
	}
	sr := cr["sourceRoots"].([]any)[0].(map[string]any)
	if sr["path"] != "src" || sr["type"] != "java-source" {
		t.Fatalf("sourceRoot = %v, want src/java-source", sr)
	}
}

func TestUpdateVSCodeSnippets(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSnippets(projectDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(projectDir, ".vscode", "aixfy.code-snippets")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The file must be legal JSON (VS Code reads it as JSONC, but we
	// write strict JSON so any JSON reader accepts it).
	var snippets map[string]vscodeSnippet
	if err := json.Unmarshal(data, &snippets); err != nil {
		t.Fatalf("aixfy.code-snippets is not valid JSON: %v", err)
	}
	// The @Uses* annotations ship in annotations.jar since 2026-11-21,
	// so they are snippet-ized with their real MIT member names —
	// array members `{...}` in Java, `[...]` in Kotlin.
	if !strings.Contains(string(data), "UsesPermissions") {
		t.Fatal("snippets must include UsesPermissions now that it ships in annotations.jar")
	}
	// Prefixes start with `@`: VS Code only offers a snippet once a
	// word character is typed, and the typed `@` is consumed by the
	// replace range only when the prefix itself starts with it — a
	// bare prefix leaves the typed `@` in place and the body (which
	// starts with `@`) inserts a second one (`@@SimpleFunction...`).
	// The file-level skeleton keeps its bare prefix (no `@` involved).
	wantPrefixes := map[string]string{
		"DesignerComponent annotation":           "@DesignerComponent",
		"Component annotation":                   "@Component",
		"Extension":                              "@Extension",
		"SimpleFunction":                         "@SimpleFunction",
		"Function":                               "@Function",
		"SimpleFunction (Kotlin)":                "@SimpleFunction",
		"Function (Kotlin)":                      "@Function",
		"SimpleProperty getter":                  "@SimpleProperty",
		"Property getter":                        "@Property",
		"SimpleProperty getter (Kotlin)":         "@SimpleProperty",
		"Property getter (Kotlin)":               "@Property",
		"SimpleProperty setter":                  "@SimpleProperty setter",
		"Property setter":                        "@Property setter",
		"SimpleProperty setter (Kotlin)":         "@SimpleProperty setter",
		"Property setter (Kotlin)":               "@Property setter",
		"SimpleEvent":                            "@SimpleEvent",
		"Event":                                  "@Event",
		"SimpleEvent (Kotlin)":                   "@SimpleEvent",
		"Event (Kotlin)":                         "@Event",
		"DesignerProperty":                       "@DesignerProperty",
		"Designer":                               "@Designer",
		"Options":                                "@Options",
		"Options (Kotlin)":                       "@Options",
		"Asset":                                  "@Asset",
		"UsesNativeLibraries":                    "@UsesNativeLibraries",
		"UsesPermissions":                        "@UsesPermissions",
		"UsesPermissions (Kotlin)":               "@UsesPermissions",
		"UsesPermissions (conditional)":          "@UsesPermissions",
		"UsesPermissions (conditional) (Kotlin)": "@UsesPermissions",
		"UsesLibraries":                          "@UsesLibraries",
		"UsesAssets":                             "@UsesAssets",
		"UsesActivities":                         "@UsesActivities",
		"UsesActivities (Kotlin)":                "@UsesActivities",
		"UsesApplicationMetadata":                "@UsesApplicationMetadata",
		"UsesApplicationMetadata (Kotlin)":       "@UsesApplicationMetadata",
		"UsesActivityMetadata":                   "@UsesActivityMetadata",
		"UsesActivityMetadata (Kotlin)":          "@UsesActivityMetadata",
		"UsesBroadcastReceivers":                 "@UsesBroadcastReceivers",
		"UsesBroadcastReceivers (Kotlin)":        "@UsesBroadcastReceivers",
		"UsesQueries":                            "@UsesQueries",
		"UsesQueries (Kotlin)":                   "@UsesQueries",
		"UsesServices":                           "@UsesServices",
		"UsesServices (Kotlin)":                  "@UsesServices",
		"UsesContentProviders":                   "@UsesContentProviders",
		"UsesContentProviders (Kotlin)":          "@UsesContentProviders",
		"UsesXmls":                               "@UsesXmls",
		"UsesXmls (Kotlin)":                      "@UsesXmls",
		"UsesFeatures":                           "@UsesFeatures",
		"UsesFeatures (Kotlin)":                  "@UsesFeatures",
		"SimpleBroadcastReceiver":                "@SimpleBroadcastReceiver",
		"Component class skeleton":               "aixfy-component",
		"Component class skeleton (Kotlin)":      "aixfy-component",
	}
	// Java and Kotlin bodies are separate entries scoped to their
	// language; the single-line annotations are valid in both.
	wantScopes := map[string]string{
		"DesignerComponent annotation":           "java,kotlin",
		"Component annotation":                   "java,kotlin",
		"Extension":                              "java,kotlin",
		"SimpleFunction":                         "java",
		"Function":                               "java",
		"SimpleFunction (Kotlin)":                "kotlin",
		"Function (Kotlin)":                      "kotlin",
		"SimpleProperty getter":                  "java",
		"Property getter":                        "java",
		"SimpleProperty getter (Kotlin)":         "kotlin",
		"Property getter (Kotlin)":               "kotlin",
		"SimpleProperty setter":                  "java",
		"Property setter":                        "java",
		"SimpleProperty setter (Kotlin)":         "kotlin",
		"Property setter (Kotlin)":               "kotlin",
		"SimpleEvent":                            "java",
		"Event":                                  "java",
		"SimpleEvent (Kotlin)":                   "kotlin",
		"Event (Kotlin)":                         "kotlin",
		"DesignerProperty":                       "java,kotlin",
		"Designer":                               "java,kotlin",
		"Options":                                "java",
		"Options (Kotlin)":                       "kotlin",
		"Asset":                                  "java,kotlin",
		"UsesNativeLibraries":                    "java,kotlin",
		"UsesPermissions":                        "java",
		"UsesPermissions (Kotlin)":               "kotlin",
		"UsesPermissions (conditional)":          "java",
		"UsesPermissions (conditional) (Kotlin)": "kotlin",
		"UsesLibraries":                          "java,kotlin",
		"UsesAssets":                             "java,kotlin",
		"UsesActivities":                         "java",
		"UsesActivities (Kotlin)":                "kotlin",
		"UsesApplicationMetadata":                "java",
		"UsesApplicationMetadata (Kotlin)":       "kotlin",
		"UsesActivityMetadata":                   "java",
		"UsesActivityMetadata (Kotlin)":          "kotlin",
		"UsesBroadcastReceivers":                 "java",
		"UsesBroadcastReceivers (Kotlin)":        "kotlin",
		"UsesQueries":                            "java",
		"UsesQueries (Kotlin)":                   "kotlin",
		"UsesServices":                           "java",
		"UsesServices (Kotlin)":                  "kotlin",
		"UsesContentProviders":                   "java",
		"UsesContentProviders (Kotlin)":          "kotlin",
		"UsesXmls":                               "java",
		"UsesXmls (Kotlin)":                      "kotlin",
		"UsesFeatures":                           "java",
		"UsesFeatures (Kotlin)":                  "kotlin",
		"SimpleBroadcastReceiver":                "java,kotlin",
		"Component class skeleton":               "java",
		"Component class skeleton (Kotlin)":      "kotlin",
	}
	if len(snippets) != len(wantPrefixes) {
		t.Fatalf("got %d snippets, want %d: %v", len(snippets), len(wantPrefixes), snippets)
	}
	for name, prefix := range wantPrefixes {
		s, ok := snippets[name]
		if !ok {
			t.Fatalf("missing snippet %q", name)
		}
		if s.Prefix != prefix {
			t.Fatalf("snippet %q prefix = %q, want %q", name, s.Prefix, prefix)
		}
		if s.Scope != wantScopes[name] {
			t.Fatalf("snippet %q scope = %q, want %q", name, s.Scope, wantScopes[name])
		}
		if len(s.Body) == 0 || s.Description == "" {
			t.Fatalf("snippet %q has empty body or description", name)
		}
		// Every `@`-prefixed snippet's body starts with a single
		// `@`, and its prefix starts with `@` too, so accepting it
		// after typing `@` replaces the typed `@` instead of
		// doubling it — no body may produce `@@`.
		if strings.HasPrefix(s.Prefix, "@") {
			if len(s.Body) == 0 || !strings.HasPrefix(s.Body[0], "@") || strings.HasPrefix(s.Body[0], "@@") {
				t.Fatalf("snippet %q body %q does not start with a single @ — accepting it after typing @ would produce @@", name, s.Body)
			}
		}
	}
	joined := func(name string) string { return strings.Join(snippets[name].Body, "\n") }
	if !strings.Contains(joined("DesignerComponent annotation"), "@DesignerComponent(") ||
		!strings.Contains(joined("DesignerComponent annotation"), "ComponentCategory.") {
		t.Error("DesignerComponent snippet body is missing the annotation or category")
	}
	if !strings.Contains(joined("SimpleFunction"), "@SimpleFunction(description") {
		t.Error("SimpleFunction snippet body is missing the annotation")
	}
	// The Kotlin function body is a `fun` form: no `public`, no
	// semicolons, return type after the parameter list.
	ktFun := joined("SimpleFunction (Kotlin)")
	if !strings.Contains(ktFun, "@SimpleFunction(description") ||
		!strings.Contains(ktFun, "fun ") ||
		strings.Contains(ktFun, "public ") || strings.Contains(ktFun, ";") {
		t.Errorf("Kotlin SimpleFunction snippet body is wrong:\n%s", ktFun)
	}
	if !strings.Contains(joined("SimpleProperty getter"), "@SimpleProperty(description") ||
		!strings.Contains(joined("SimpleProperty getter"), "() {") {
		t.Error("SimpleProperty getter snippet body is wrong")
	}
	ktGet := joined("SimpleProperty getter (Kotlin)")
	if !strings.Contains(ktGet, "@SimpleProperty(description") ||
		!strings.Contains(ktGet, "fun ") ||
		strings.Contains(ktGet, "public ") || strings.Contains(ktGet, ";") {
		t.Errorf("Kotlin SimpleProperty getter snippet body is wrong:\n%s", ktGet)
	}
	if !strings.Contains(joined("SimpleProperty setter"), "@SimpleProperty(description") ||
		!strings.Contains(joined("SimpleProperty setter"), "value)") {
		t.Error("SimpleProperty setter snippet body is wrong")
	}
	ktSet := joined("SimpleProperty setter (Kotlin)")
	if !strings.Contains(ktSet, "@SimpleProperty(description") ||
		!strings.Contains(ktSet, "fun ") || !strings.Contains(ktSet, "value: ") ||
		strings.Contains(ktSet, "public ") || strings.Contains(ktSet, ";") {
		t.Errorf("Kotlin SimpleProperty setter snippet body is wrong:\n%s", ktSet)
	}
	if !strings.Contains(joined("SimpleEvent"), "EventDispatcher.dispatchEvent") {
		t.Error("SimpleEvent snippet body is missing the dispatchEvent call")
	}
	ktEv := joined("SimpleEvent (Kotlin)")
	if !strings.Contains(ktEv, "EventDispatcher.dispatchEvent(this,") ||
		strings.Contains(ktEv, "public ") || strings.Contains(ktEv, ";") {
		t.Errorf("Kotlin SimpleEvent snippet body is wrong:\n%s", ktEv)
	}
	// @Uses* bodies use the real MIT member names, with Java `{...}`
	// arrays and Kotlin `[...]` arrays.
	if !strings.Contains(joined("UsesPermissions"), `@UsesPermissions(value = {"`) {
		t.Error("UsesPermissions snippet body is wrong")
	}
	if !strings.Contains(joined("UsesPermissions (Kotlin)"), `@UsesPermissions(value = ["`) {
		t.Error("Kotlin UsesPermissions snippet body is wrong")
	}
	// The conditional form shows the constraints member, with the
	// nested @PermissionConstraint — the plain form only shows value.
	if !strings.Contains(joined("UsesPermissions (conditional)"), "@PermissionConstraint(name = ") ||
		!strings.Contains(joined("UsesPermissions (conditional)"), "maxSdkVersion = ") {
		t.Error("UsesPermissions (conditional) snippet body is wrong")
	}
	if !strings.Contains(joined("UsesPermissions (conditional) (Kotlin)"), "@PermissionConstraint(name = ") ||
		!strings.Contains(joined("UsesPermissions (conditional) (Kotlin)"), "constraints = [") {
		t.Error("Kotlin UsesPermissions (conditional) snippet body is wrong")
	}
	if !strings.Contains(joined("UsesQueries"), "packageNames = {") || !strings.Contains(joined("UsesQueries (Kotlin)"), "packageNames = [") {
		t.Error("UsesQueries snippet bodies are wrong")
	}
	// @UsesQueries shows all three members, not just packageNames.
	if !strings.Contains(joined("UsesQueries"), "intents = {@IntentFilterElement") ||
		!strings.Contains(joined("UsesQueries"), "providers = {@ProviderElement") ||
		!strings.Contains(joined("UsesQueries (Kotlin)"), "intents = [@IntentFilterElement") ||
		!strings.Contains(joined("UsesQueries (Kotlin)"), "providers = [@ProviderElement") {
		t.Error("UsesQueries snippet bodies are missing the intents/providers members")
	}
	// @UsesNativeLibraries shows the unsuffixed all-ABI member too.
	if !strings.Contains(joined("UsesNativeLibraries"), `libraries = "`) ||
		!strings.Contains(joined("UsesNativeLibraries"), "v7aLibraries = ") {
		t.Error("UsesNativeLibraries snippet body is wrong")
	}
	if !strings.Contains(joined("UsesXmls"), `@XmlElement(dir = "xml"`) || !strings.Contains(joined("UsesXmls (Kotlin)"), `@XmlElement(dir = "xml"`) {
		t.Error("UsesXmls snippet bodies are wrong")
	}
	if !strings.Contains(joined("UsesFeatures"), `@FeatureElement(name = "`) {
		t.Error("UsesFeatures snippet body is wrong")
	}
	if !strings.Contains(joined("SimpleBroadcastReceiver"), "@SimpleBroadcastReceiver(className = ") {
		t.Error("SimpleBroadcastReceiver snippet body is wrong")
	}
	// DesignerProperty must reference the constant, not insert it as
	// a quoted string literal (which is neither the constant nor its
	// value): the placeholder sits on the constant name only.
	dp := joined("DesignerProperty")
	if strings.Contains(dp, `"PropertyTypeConstants.`) {
		t.Errorf("DesignerProperty snippet quotes the constant: %s", dp)
	}
	if !strings.Contains(dp, "@DesignerProperty(editorType = PropertyTypeConstants.${1:PROPERTY_TYPE_STRING}, defaultValue = \"${2:}\")") {
		t.Errorf("DesignerProperty snippet body is wrong: %s", dp)
	}
	if !strings.Contains(joined("Options"), "@Options(${1:MyOptions}.class)") {
		t.Errorf("Options snippet body is wrong: %s", joined("Options"))
	}
	if !strings.Contains(joined("Asset"), `@Asset("${1:…}")`) {
		t.Errorf("Asset snippet body is wrong: %s", joined("Asset"))
	}
	skel := joined("Component class skeleton")
	for _, want := range []string{
		"@DesignerComponent(", "extends AndroidNonvisibleComponent",
		"container.$form()", "@SimpleFunction(description",
	} {
		if !strings.Contains(skel, want) {
			t.Errorf("component skeleton is missing %q", want)
		}
	}
	ktSkel := joined("Component class skeleton (Kotlin)")
	for _, want := range []string{
		"@DesignerComponent(", "AndroidNonvisibleComponent(container.`$form`())",
		"@SimpleFunction(description", "fun ",
	} {
		if !strings.Contains(ktSkel, want) {
			t.Errorf("Kotlin component skeleton is missing %q", want)
		}
	}
	// Short aliases: same bodies as the long forms, with the short
	// annotation name — and the Kotlin ones stay Kotlin-only syntax.
	if !strings.Contains(joined("Component annotation"), "@Component(") ||
		!strings.Contains(joined("Component annotation"), "ComponentCategory.") {
		t.Error("Component snippet body is missing the annotation or category")
	}
	if !strings.Contains(joined("Function"), "@Function(description") {
		t.Error("Function snippet body is missing the annotation")
	}
	ktShortFun := joined("Function (Kotlin)")
	if !strings.Contains(ktShortFun, "@Function(description") ||
		!strings.Contains(ktShortFun, "fun ") ||
		strings.Contains(ktShortFun, "public ") || strings.Contains(ktShortFun, ";") {
		t.Errorf("Kotlin Function snippet body is wrong:\n%s", ktShortFun)
	}
	if !strings.Contains(joined("Property getter"), "@Property(description") ||
		!strings.Contains(joined("Property getter"), "() {") {
		t.Error("Property getter snippet body is wrong")
	}
	if !strings.Contains(joined("Property setter"), "@Property(description") ||
		!strings.Contains(joined("Property setter"), "value)") {
		t.Error("Property setter snippet body is wrong")
	}
	if !strings.Contains(joined("Event"), "EventDispatcher.dispatchEvent") {
		t.Error("Event snippet body is missing the dispatchEvent call")
	}
	dsg := joined("Designer")
	if !strings.Contains(dsg, "@Designer(editorType = PropertyTypeConstants.${1:PROPERTY_TYPE_STRING}, defaultValue = \"${2:}\")") {
		t.Errorf("Designer snippet body is wrong: %s", dsg)
	}
	if strings.Contains(ktSkel, "public ") || strings.Contains(ktSkel, ";") {
		t.Errorf("Kotlin component skeleton has Java-only syntax:\n%s", ktSkel)
	}
}

// TestJdkMajorVersionEA (A-P2-6): the `aixfy ide` probe shares the
// split+Atoi parsing, so an Early Access JDK ("22-ea") failed it
// the same way as the build probe.
func TestJdkMajorVersionEA(t *testing.T) {
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFakeExe(t, binDir, "java", fakeExeBehavior{Stderr: `openjdk version "22-ea" 2024-03-19`})
	if major, err := jdkMajorVersion(dir); err != nil || major != 22 {
		t.Fatalf("jdkMajorVersion with java \"22-ea\" = %d, %v — want 22", major, err)
	}
}

// TestJdkMajorVersionReleaseFile (T6): the major comes from the
// JDK's release file with no `java -version` spawn — a JDK home
// with a release file and no bin/java at all still answers, and
// the legacy 1.8 shape parses to 8. This is what removes the two
// plain probe spawns editor-file regeneration used to pay per
// sync (VS Code runtimes + kotlin-lsp workspace SDK).
func TestJdkMajorVersionReleaseFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("JAVA_VERSION=\"17.0.21\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if major, err := jdkMajorVersion(dir); err != nil || major != 17 {
		t.Fatalf("jdkMajorVersion(release 17.0.21, no bin/java) = %d, %v — want 17", major, err)
	}
	legacy := t.TempDir()
	if err := os.WriteFile(filepath.Join(legacy, "release"), []byte("JAVA_VERSION=\"1.8.0_392\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if major, err := jdkMajorVersion(legacy); err != nil || major != 8 {
		t.Fatalf("jdkMajorVersion(release 1.8.0_392) = %d, %v — want 8", major, err)
	}
	if got := javaRuntimeName(dir); got != "JavaSE-17" {
		t.Fatalf("javaRuntimeName(release-only JDK) = %q, want JavaSE-17", got)
	}
}

// TestIdeCommandSucceedsWithoutJDK (R2-N8): `aixfy ide` failed
// outright on a JDK-less machine — JavaHomeDir errors when no JDK
// resolves at all, and Run blamed "java_home" and exited 1 — even
// though the VS Code path tolerates no JDK (refreshIDEFiles warns
// and continues with an empty java.home). With no java_home
// configured, a missing JDK must warn and continue, not fail.
func TestIdeCommandSucceedsWithoutJDK(t *testing.T) {
	// Scrub every JDK source: no JAVA_HOME, no java on PATH.
	emptyBin := filepath.Join(t.TempDir(), "empty-bin")
	if err := os.MkdirAll(emptyBin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", "")
	t.Setenv("PATH", emptyBin)

	projectDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte("version: '1.0'\nmin_sdk: 21\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// The lib service needs a tool tree to resolve the provided
	// runtime jars; symlink the real checkout's tree in.
	symlinkRepoToolTree(t, ideRepoRoot(t), projectDir)
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ide := NewIdeCommand(fs, services.NewLogger(), lib)
	if code := ide.Run(); code != 0 {
		t.Fatalf("ide.Run() without a JDK = %d, want 0 (warn and continue, not fail)", code)
	}
	if _, err := os.Stat(filepath.Join(projectDir, ".vscode", "settings.json")); err != nil {
		t.Errorf("ide.Run() without a JDK wrote no .vscode/settings.json: %v", err)
	}
}

// TestIdeCommandStillFailsOnInvalidJavaHome (R2-N8): the
// warn-and-continue above applies only when java_home is NOT
// configured — an explicitly configured java_home that names no
// JDK must still fail fast.
func TestIdeCommandStillFailsOnInvalidJavaHome(t *testing.T) {
	emptyBin := filepath.Join(t.TempDir(), "empty-bin")
	if err := os.MkdirAll(emptyBin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", "")
	t.Setenv("PATH", emptyBin)

	projectDir := t.TempDir()
	yml := "version: '1.0'\nmin_sdk: 21\njava_home: '/nonexistent/jdk-17'\n"
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ide := NewIdeCommand(fs, services.NewLogger(), lib)
	if code := ide.Run(); code != 1 {
		t.Fatalf("ide.Run() with an invalid java_home = %d, want 1 (fail fast)", code)
	}
}
