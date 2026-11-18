package commands

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// repoRoot returns the aixfy-cli-go checkout root (tests run in
// pkg/commands, two levels down).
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

// realRepoLib wires a LibService at a temp project dir whose lib/
// symlinks to the real checkout lib/, so ProvidedDependencies(nil)
// returns the real appinventor jars and android.jar.
func realRepoLib(t *testing.T, projectDir string) *services.LibService {
	t.Helper()
	root := ideRepoRoot(t)
	if err := os.Symlink(filepath.Join(root, "lib"), filepath.Join(projectDir, "lib")); err != nil {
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
		t.Fatalf("expected most of lib/appinventor on the classpath, got %d jars", len(jars))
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

func TestClasspathSourcesSeededCache(t *testing.T) {
	home := t.TempDir()
	projectDir := t.TempDir()

	// Seed the provided-deps cache with one artifact that carries a
	// sources jar pointing at a real jar in the checkout.
	root := ideRepoRoot(t)
	realJar := filepath.Join(root, "lib", "appinventor", "AndroidRuntime.jar")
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

	sources, err := classpathSources(lib, cfg)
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
	sources, err = classpathSources(lib2, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sources) != 0 {
		t.Fatalf("expected no sources for a missing sources jar, got %v", sources)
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
		if _, err := os.Stat(s); err != nil {
			t.Fatalf("include entry does not exist: %s", s)
		}
	}
	wantBin := filepath.ToSlash(binJar)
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
	if got := sourcesMap[wantBin]; got != filepath.ToSlash(srcJar) {
		t.Fatalf("sources[%s] = %v, want %s", wantBin, got, srcJar)
	}
	exclude, ok := libs["exclude"].([]any)
	if !ok || len(exclude) != 1 || exclude[0] != filepath.ToSlash(srcJar) {
		t.Fatalf("exclude = %v, want [%s]", exclude, srcJar)
	}

	if got := settings["java.project.sourcePaths"]; len(got.([]any)) != 1 || got.([]any)[0] != "src" {
		t.Fatalf("sourcePaths = %v, want [src]", got)
	}
	if got := settings["java.project.outputPath"]; got != ".AIXFY/bin" {
		t.Fatalf("outputPath = %v, want .AIXFY/bin", got)
	}
	if got := settings["java.completion.filteredTypes"]; len(got.([]any)) != 1 || got.([]any)[0] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [java.awt.*]", got)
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
		if d.Type != "library" || d.Scope != "COMPILE" || d.Name == "" {
			t.Fatalf("dependency = %+v, want library/COMPILE", d)
		}
	}
	if len(mod.ContentRoots) != 1 || mod.ContentRoots[0].Path != filepath.ToSlash(filepath.Join(projectDir, "src")) {
		t.Fatalf("contentRoots = %+v", mod.ContentRoots)
	}
	if len(mod.ContentRoots[0].SourceRoots) != 1 || mod.ContentRoots[0].SourceRoots[0].Type != "JAVA_SOURCE" {
		t.Fatalf("sourceRoots = %+v", mod.ContentRoots[0].SourceRoots)
	}
	if len(ws.Libraries) != len(jars) {
		t.Fatalf("libraries = %d, want %d", len(ws.Libraries), len(jars))
	}
	for _, libEntry := range ws.Libraries {
		if libEntry.Name == "" || strings.HasSuffix(libEntry.Name, ".jar") {
			t.Fatalf("library name = %q, want jar name minus .jar", libEntry.Name)
		}
		for _, root := range libEntry.Roots {
			if _, err := os.Stat(root.Path); err != nil {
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
	if err := os.Symlink(filepath.Join(root, "lib"), filepath.Join(projectDir, "lib")); err != nil {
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
	cfg := config.NewDefaultConfig()

	if err := refreshIDEFiles(fs, lib, cfg); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	libs := settings["java.project.referencedLibraries"].(map[string]any)
	include := libs["include"].([]any)
	if len(include) < 50 {
		t.Fatalf("settings include has %d entries, want the full classpath", len(include))
	}
	for _, v := range include {
		if _, err := os.Stat(v.(string)); err != nil {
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

	// A .kt file under src/ turns Kotlin on.
	if err := os.WriteFile(filepath.Join(projectDir, "src", "Main.kt"), []byte("class Main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := refreshIDEFiles(fs, lib, cfg); err != nil {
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
