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

func TestEditorRelPath(t *testing.T) {
	projectDir := filepath.Join(t.TempDir(), "proj")
	cases := []struct {
		path string
		want string
	}{
		{filepath.Join(projectDir, "deps", "x.jar"), "deps/x.jar"},
		{filepath.Join(projectDir, ".AIXFY", "build", "raw", "classes.jar"), ".AIXFY/build/raw/classes.jar"},
		{filepath.Join(projectDir, "src"), "src"},
		{"/elsewhere/x.jar", "/elsewhere/x.jar"},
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
	outJar := filepath.Join(root, "lib", "appinventor", "AndroidRuntime.jar")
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

	if err := updateKotlinWorkspace(projectDir, jars, sources, ""); err != nil {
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
	// @UsesPermissions is NOT in any bundled jar (permissions go
	// through AndroidManifest.xml) — it must never be snippet-ized.
	if strings.Contains(string(data), "UsesPermissions") {
		t.Fatal("snippets mention UsesPermissions, which is not in the bundled jars")
	}
	wantPrefixes := map[string]string{
		"DesignerComponent annotation": "DesignerComponent",
		"SimpleFunction":               "SimpleFunction",
		"SimpleProperty getter":        "SimpleProperty",
		"SimpleProperty setter":        "SimplePropertySetter",
		"SimpleEvent":                  "SimpleEvent",
		"DesignerProperty":             "DesignerProperty",
		"Component class skeleton":     "aixfy-component",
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
		if len(s.Body) == 0 || s.Description == "" {
			t.Fatalf("snippet %q has empty body or description", name)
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
	if !strings.Contains(joined("SimpleProperty getter"), "@SimpleProperty(description") ||
		!strings.Contains(joined("SimpleProperty getter"), "() {") {
		t.Error("SimpleProperty getter snippet body is wrong")
	}
	if !strings.Contains(joined("SimpleProperty setter"), "@SimpleProperty(description") ||
		!strings.Contains(joined("SimpleProperty setter"), "value)") {
		t.Error("SimpleProperty setter snippet body is wrong")
	}
	if !strings.Contains(joined("SimpleEvent"), "EventDispatcher.dispatchEvent") {
		t.Error("SimpleEvent snippet body is missing the dispatchEvent call")
	}
	if !strings.Contains(joined("DesignerProperty"), "@DesignerProperty(editorType") {
		t.Error("DesignerProperty snippet body is missing the annotation")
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
}
