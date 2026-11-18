// VS Code / JetBrains kotlin-lsp editor support.
//
// `aixfy create` already generates IntelliJ .idea/ and Eclipse
// .project/.classpath, refreshed by `aixfy sync`. This file adds the
// same for VS Code (Red Hat Java) and for the free JetBrains kotlin-lsp
// server, driven off the exact classpath javac compiles against.
//
// No R.java stub is generated anywhere here: R cannot compile in
// extension code — the App Inventor build server generates the real R
// at app-build time.

package commands

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// compileClasspath returns the jars the extension compiles against:
// project dependencies in compile/provided scope, plus the Kotlin
// runtime when the project uses Kotlin. This is the shared logic behind
// BuildCommand.buildCompileClasspath; the javac classpath is this list
// plus the annotation processor jar (compileJavaFiles appends it — see
// build.go), which is a build tool, not a compile dependency, so it is
// deliberately not part of the editor classpath. On Kotlin runtime
// resolution failure warn is called if non-nil and compilation continues
// without the runtime jars, mirroring the old build behaviour.
func compileClasspath(lib *services.LibService, cfg *config.Config, warn func(string)) ([]string, error) {
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return nil, err
	}

	var compileClasspath []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range deps {
		idx[deps[i].Coordinate] = &deps[i]
	}

	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeProvided {
			jars := art.ClasspathJars(idx)
			for _, jar := range jars {
				if !seen[jar] && jar != "" {
					seen[jar] = true
					compileClasspath = append(compileClasspath, jar)
				}
			}
		}
	}
	compileClasspath = dedupeClasspathJars(compileClasspath)

	if cfg.Kotlin.Enabled {
		ktRuntimeJars, err := lib.KotlinRuntimeJars(cfg.Kotlin.CompilerVersion)
		if err == nil {
			for _, jar := range ktRuntimeJars {
				if !seen[jar] && jar != "" {
					seen[jar] = true
					compileClasspath = append(compileClasspath, jar)
				}
			}
		} else if warn != nil {
			warn(fmt.Sprintf("Failed to resolve Kotlin runtime JARs for compilation: %v", err))
		}
	}

	return compileClasspath, nil
}

// dedupeClasspathJars mirrors BuildCommand.deduplicateClasspathJars (same
// >90% class-overlap rule): a jar whose classes are almost all already
// covered by an earlier jar is dropped. It has no logger, so dropped jars
// are not reported — the build path keeps its own logging version.
func dedupeClasspathJars(jarPaths []string) []string {
	type jarInfo struct {
		path    string
		classes []string
	}

	var jars []jarInfo
	for _, path := range jarPaths {
		r, err := zip.OpenReader(path)
		if err != nil {
			jars = append(jars, jarInfo{path: path, classes: nil})
			continue
		}
		var classes []string
		for _, f := range r.File {
			if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
				classes = append(classes, f.Name)
			}
		}
		r.Close()
		jars = append(jars, jarInfo{path: path, classes: classes})
	}

	seenClasses := make(map[string]string)
	var finalJars []string

	for _, jar := range jars {
		if len(jar.classes) == 0 {
			finalJars = append(finalJars, jar.path)
			continue
		}

		dupCount := 0
		for _, cls := range jar.classes {
			if _, exists := seenClasses[cls]; exists {
				dupCount++
			}
		}

		if float64(dupCount)/float64(len(jar.classes)) > 0.9 {
			continue
		}

		for _, cls := range jar.classes {
			seenClasses[cls] = jar.path
		}
		finalJars = append(finalJars, jar.path)
	}

	return finalJars
}

// classpathSources maps each compile-classpath jar to its sources jar,
// for the same artifact set compileClasspath uses. An AAR contributes
// its extracted classes.jar (Artifact.ClasspathJars already resolves
// AARs that way), so callers must extract AARs first — refreshIDEFiles
// does, exactly as RunSync does. Only artifacts with a SourcesJar that
// exists on disk are included.
func classpathSources(lib *services.LibService, cfg *config.Config) (map[string]string, error) {
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return nil, err
	}

	idx := make(map[string]*resolver.Artifact)
	for i := range deps {
		idx[deps[i].Coordinate] = &deps[i]
	}

	sources := make(map[string]string)
	for _, art := range deps {
		if art.Scope != resolver.ScopeCompile && art.Scope != resolver.ScopeProvided {
			continue
		}
		if art.SourcesJar == "" {
			continue
		}
		if _, err := os.Stat(art.SourcesJar); err != nil {
			continue
		}
		for _, jar := range art.ClasspathJars(idx) {
			if jar != "" {
				sources[jar] = art.SourcesJar
			}
		}
	}
	return sources, nil
}

// readJSONMap reads a JSON object file into a map, returning an empty map
// when the file does not exist. A present but malformed file is an error:
// silently overwriting it would destroy user settings we could not read.
func readJSONMap(path string) (map[string]any, error) {
	m := make(map[string]any)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return m, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %v", path, err)
	}
	return m, nil
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0644)
}

// absSlash returns path as an absolute forward-slash path, for settings
// files VS Code reads on every platform.
func absSlash(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.ToSlash(path)
}

// jdkMajorVersion runs <jdkHome>/bin/java -version and returns the major
// version (17 for "17.0.21", 8 for "1.8.x").
func jdkMajorVersion(jdkHome string) (int, error) {
	javaExe := filepath.Join(jdkHome, "bin", "java")
	if runtime.GOOS == "windows" {
		javaExe += ".exe"
	}
	cmd := exec.Command(javaExe, "-version")
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return 0, err
	}
	output := out.String()
	idx := strings.Index(output, "version \"")
	if idx == -1 {
		return 0, fmt.Errorf("no version in java -version output")
	}
	start := idx + len("version \"")
	end := strings.Index(output[start:], "\"")
	if end == -1 {
		return 0, fmt.Errorf("no version in java -version output")
	}
	verStr := output[start : start+end]
	if strings.HasPrefix(verStr, "1.") {
		parts := strings.Split(verStr, ".")
		if len(parts) > 1 {
			if v, err := strconv.Atoi(parts[1]); err == nil {
				return v, nil
			}
		}
	} else {
		parts := strings.Split(verStr, ".")
		if len(parts) > 0 {
			if v, err := strconv.Atoi(parts[0]); err == nil {
				return v, nil
			}
		}
	}
	return 0, fmt.Errorf("unparsable java version %q", verStr)
}

// javaRuntimeName returns the "JavaSE-<major>" runtime name for a JDK
// home, falling back to the home directory's base name when the version
// cannot be run (e.g. a JDK that is not installed on this machine).
func javaRuntimeName(jdkHome string) string {
	if major, err := jdkMajorVersion(jdkHome); err == nil && major > 0 {
		return fmt.Sprintf("JavaSE-%d", major)
	}
	base := filepath.Base(filepath.Clean(jdkHome))
	// "jdk-17" / "jdk17" / "java-21-openjdk" -> just the number.
	for i := 0; i < len(base); i++ {
		if base[i] >= '0' && base[i] <= '9' {
			j := i
			for j < len(base) && base[j] >= '0' && base[j] <= '9' {
				j++
			}
			return fmt.Sprintf("JavaSE-%s", base[i:j])
		}
	}
	return "JavaSE-" + base
}

// updateVSCodeSettings writes/merges .vscode/settings.json. Only the five
// aixfy-owned keys are overwritten; every other user key is preserved.
// Sources jars are never listed as binary libraries: they go in
// referencedLibraries.sources and .exclude instead.
func updateVSCodeSettings(projectDir string, jars []string, sources map[string]string, jdkHome string) error {
	vscodeDir := filepath.Join(projectDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		return err
	}
	settingsPath := filepath.Join(vscodeDir, "settings.json")
	settings, err := readJSONMap(settingsPath)
	if err != nil {
		return err
	}

	sourceSet := make(map[string]bool)
	for _, src := range sources {
		sourceSet[absSlash(src)] = true
	}

	var include []string
	seen := make(map[string]bool)
	for _, jar := range jars {
		p := absSlash(jar)
		if p == "" || seen[p] || sourceSet[p] {
			continue
		}
		seen[p] = true
		include = append(include, p)
	}
	if include == nil {
		include = []string{}
	}

	var exclude []string
	seenExclude := make(map[string]bool)
	sourcesMap := make(map[string]string)
	for _, jar := range include {
		if src, ok := sources[jar]; ok {
			s := absSlash(src)
			sourcesMap[jar] = s
			if !seenExclude[s] {
				seenExclude[s] = true
				exclude = append(exclude, s)
			}
			continue
		}
		// Sources keys may be un-normalised; match on the absolute form.
		for bin, src := range sources {
			if absSlash(bin) == jar {
				s := absSlash(src)
				sourcesMap[jar] = s
				if !seenExclude[s] {
					seenExclude[s] = true
					exclude = append(exclude, s)
				}
				break
			}
		}
	}
	if exclude == nil {
		exclude = []string{}
	}

	settings["java.project.referencedLibraries"] = map[string]any{
		"include": include,
		"exclude": exclude,
		"sources": sourcesMap,
	}
	settings["java.project.sourcePaths"] = []string{"src"}
	settings["java.project.outputPath"] = ".AIXFY/bin"
	if jdkHome != "" {
		settings["java.configuration.runtimes"] = []any{
			map[string]any{
				"name":    javaRuntimeName(jdkHome),
				"path":    absSlash(jdkHome),
				"default": true,
			},
		}
	}
	// java.awt has no place in an App Inventor extension: hide it from
	// completion so it never gets imported by accident.
	settings["java.completion.filteredTypes"] = []string{"java.awt.*"}

	return writeJSONFile(settingsPath, settings)
}

// updateVSCodeExtensions writes/merges .vscode/extensions.json, keeping
// existing recommendations and any other keys. The Kotlin recommendation
// is the free JetBrains kotlin-lsp server — not the deprecated
// fwcd kotlin-language-server, and not the paid JetBrains intellij-server.
func updateVSCodeExtensions(projectDir string, kotlin bool) error {
	vscodeDir := filepath.Join(projectDir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		return err
	}
	extPath := filepath.Join(vscodeDir, "extensions.json")
	ext, err := readJSONMap(extPath)
	if err != nil {
		return err
	}

	want := []string{"redhat.java", "vscjava.vscode-java-pack"}
	if kotlin {
		want = append(want, "JetBrains.kotlin-server")
	}

	var recs []string
	seen := make(map[string]bool)
	if existing, ok := ext["recommendations"].([]any); ok {
		for _, r := range existing {
			if s, ok := r.(string); ok && s != "" && !seen[s] {
				seen[s] = true
				recs = append(recs, s)
			}
		}
	}
	for _, r := range want {
		if !seen[r] {
			seen[r] = true
			recs = append(recs, r)
		}
	}
	ext["recommendations"] = recs

	return writeJSONFile(extPath, ext)
}

// kotlin workspace.json types (JetBrains kotlin-lsp, undocumented format,
// community-proven). The file is fully generated — it is overwritten on
// every call, so no user edits survive a sync.
type kotlinWorkspace struct {
	Modules        []kotlinModule  `json:"modules"`
	Libraries      []kotlinLibrary `json:"libraries"`
	SDKs           []kotlinSDK     `json:"sdks"`
	KotlinSettings map[string]any  `json:"kotlinSettings"`
}

type kotlinModule struct {
	Name         string              `json:"name"`
	Type         string              `json:"type"`
	Dependencies []kotlinDependency  `json:"dependencies"`
	ContentRoots []kotlinContentRoot `json:"contentRoots"`
}

type kotlinDependency struct {
	Type  string `json:"type"`
	Name  string `json:"name,omitempty"`
	Scope string `json:"scope,omitempty"`
}

type kotlinContentRoot struct {
	Path        string             `json:"path"`
	SourceRoots []kotlinSourceRoot `json:"sourceRoots"`
}

type kotlinSourceRoot struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

type kotlinLibrary struct {
	Name  string       `json:"name"`
	Roots []kotlinRoot `json:"roots"`
}

type kotlinRoot struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

type kotlinSDK struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	HomePath string `json:"homePath"`
	Roots    []any  `json:"roots"`
}

// libraryName is the jar file name minus ".jar".
func libraryName(jarPath string) string {
	return strings.TrimSuffix(filepath.Base(jarPath), filepath.Ext(jarPath))
}

// updateKotlinWorkspace writes workspace.json at the project root for the
// JetBrains kotlin-lsp server (its JSON importer reads workspace.json from
// the workspace root). Fully generated: overwritten on every call.
func updateKotlinWorkspace(projectDir string, jars []string, sources map[string]string, jdkHome string) error {
	srcDir := absSlash(filepath.Join(projectDir, "src"))

	var deps []kotlinDependency
	var libs []kotlinLibrary
	seen := make(map[string]bool)
	for _, jar := range jars {
		p := absSlash(jar)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		name := libraryName(p)
		deps = append(deps, kotlinDependency{Type: "library", Name: name, Scope: "COMPILE"})
		roots := []kotlinRoot{{Path: p, Type: "CLASSES"}}
		if src, ok := sources[jar]; ok {
			roots = append(roots, kotlinRoot{Path: absSlash(src), Type: "SOURCES"})
		} else {
			for bin, src := range sources {
				if absSlash(bin) == p {
					roots = append(roots, kotlinRoot{Path: absSlash(src), Type: "SOURCES"})
					break
				}
			}
		}
		libs = append(libs, kotlinLibrary{Name: name, Roots: roots})
	}
	if deps == nil {
		deps = []kotlinDependency{}
	}
	if libs == nil {
		libs = []kotlinLibrary{}
	}
	deps = append(deps, kotlinDependency{Type: "inheritedSdk"})

	sdks := []kotlinSDK{}
	if jdkHome != "" {
		sdks = append(sdks, kotlinSDK{
			Name:     javaRuntimeName(jdkHome),
			Type:     "JDK",
			HomePath: absSlash(jdkHome),
			Roots:    []any{},
		})
	}

	ws := kotlinWorkspace{
		Modules: []kotlinModule{{
			Name:         filepath.Base(filepath.Clean(projectDir)),
			Type:         "JAVA_MODULE",
			Dependencies: deps,
			ContentRoots: []kotlinContentRoot{{
				Path:        srcDir,
				SourceRoots: []kotlinSourceRoot{{Path: srcDir, Type: "JAVA_SOURCE"}},
			}},
		}},
		Libraries:      libs,
		SDKs:           sdks,
		KotlinSettings: map[string]any{},
	}

	return writeJSONFile(filepath.Join(projectDir, "workspace.json"), ws)
}

// hasKotlinSources reports whether any .kt file exists under <dir>/src.
func hasKotlinSources(dir string) bool {
	found := false
	_ = filepath.WalkDir(filepath.Join(dir, "src"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || found || d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(path), ".kt") {
			found = true
		}
		return nil
	})
	return found
}

// refreshIDEFiles is the sync-path entry point for the IDE files: extract
// project AARs (idempotent), compute the compile classpath + sources,
// resolve the JDK, and rewrite the VS Code / kotlin-lsp files for
// fs.Cwd. Called from RunSync and `aixfy ide` (wiring done by the
// caller). Returns the first error encountered.
func refreshIDEFiles(fs *services.FileService, lib *services.LibService, cfg *config.Config) error {
	// AARs must be extracted before ClasspathJars can resolve them to
	// their classes.jar — ExtensionDependencies already extracts local
	// AARs, but provided AARs are only extracted by sync, so do it here
	// too. ExtractAars skips AARs whose destination already exists.
	deps, err := lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return err
	}
	var aars []string
	for _, art := range deps {
		if services.HasExtFold(art.ArtifactFile, ".aar") {
			aars = append(aars, art.ArtifactFile)
		}
	}
	if len(aars) > 0 {
		if err := lib.ExtractAars(aars); err != nil {
			return err
		}
	}

	jars, err := compileClasspath(lib, cfg, nil)
	if err != nil {
		return err
	}
	sources, err := classpathSources(lib, cfg)
	if err != nil {
		return err
	}

	jdkHome, err := fs.JavaHomeDir()
	if err != nil {
		jdkHome = ""
	}

	kotlin := cfg.Kotlin.Enabled || hasKotlinSources(fs.Cwd)

	projectDir := fs.Cwd
	if err := updateVSCodeSettings(projectDir, jars, sources, jdkHome); err != nil {
		return err
	}
	if err := updateVSCodeExtensions(projectDir, kotlin); err != nil {
		return err
	}
	return updateKotlinWorkspace(projectDir, jars, sources, jdkHome)
}
