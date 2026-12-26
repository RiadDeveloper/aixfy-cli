package commands

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

var (
	// validExtName is the component name after casing: a Java class
	// name, so it must start with a letter.
	validExtNameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	// validPkgSegmentRe is one lower-case Java package segment.
	validPkgSegmentRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// validPkgSegmentCaseSensitiveRe is one package segment with
	// --case-sensitive: the typed case is kept, so an upper-case
	// letter is legal (unconventional, but valid Java). It still
	// has to start with a letter.
	validPkgSegmentCaseSensitiveRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)
	// javaKeywords are the reserved words that can never be a
	// package segment or a class name — `com.class.foo` scaffolds
	// uncompilable Java.
	javaKeywords = map[string]bool{
		"abstract": true, "assert": true, "boolean": true, "break": true,
		"byte": true, "case": true, "catch": true, "char": true,
		"class": true, "const": true, "continue": true, "default": true,
		"do": true, "double": true, "else": true, "enum": true,
		"extends": true, "false": true, "final": true, "finally": true,
		"float": true, "for": true, "goto": true, "if": true,
		"implements": true, "import": true, "instanceof": true,
		"int": true, "interface": true, "long": true, "native": true,
		"new": true, "null": true, "package": true, "private": true,
		"protected": true, "public": true, "return": true, "short": true,
		"static": true, "strictfp": true, "super": true, "switch": true,
		"synchronized": true, "this": true, "throw": true, "throws": true,
		"transient": true, "true": true, "try": true, "void": true,
		"volatile": true, "while": true, "var": true, "record": true,
		"sealed": true, "permits": true, "yield": true,
	}
	// windowsReservedDeviceNames are the DOS device names Windows
	// refuses as a file or directory name, with or without an
	// extension: CON, PRN, AUX, NUL, COM1–COM9, LPT1–LPT9. A
	// project or package segment with one of these names scaffolds
	// fine on Linux/macOS and fails only at the final rename (or a
	// MkdirAll for a package segment) on Windows, with a bare OS
	// error ("Access is denied") after all files were written — so
	// they are rejected up front, here, with the name in the error.
	// The match is case-insensitive and exact: COM1 is reserved,
	// COM10 and myCOM1 are not.
	windowsReservedDeviceNames = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true,
		"com5": true, "com6": true, "com7": true, "com8": true,
		"com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true,
		"lpt5": true, "lpt6": true, "lpt7": true, "lpt8": true,
		"lpt9": true,
	}
)

// isWindowsReservedDeviceName reports whether s is a Windows
// reserved device name (see windowsReservedDeviceNames).
func isWindowsReservedDeviceName(s string) bool {
	return windowsReservedDeviceNames[strings.ToLower(s)]
}

// validateCreateArgs rejects names/packages that would escape the cwd
// or scaffold invalid Java, BEFORE anything is written. With
// caseSensitive the typed case is kept: package segments may contain
// upper-case letters (valid Java, just unconventional), and the class
// name is the typed name when it is already a valid identifier. The
// validity checks still apply either way — the flag skips case
// folding, not the checks: scaffolding uncompilable Java helps
// nobody, and Fast's own changelog says the default path validates
// the class name (post 499), with no evidence -case drops that.
func validateCreateArgs(name, orgName, lang string, caseSensitive bool) error {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." || strings.Contains(name, "..") {
		return fmt.Errorf("invalid extension name %q — use letters, digits, '-' or '_' (no slashes or '..')", name)
	}
	if !validExtNameRe.MatchString(toPascalCase(name)) || toPascalCase(name) == "" {
		return fmt.Errorf("invalid extension name %q — it must start with a letter and contain only letters, digits, '-' or '_'", name)
	}
	if javaKeywords[strings.ToLower(toPascalCase(name))] {
		return fmt.Errorf("invalid extension name %q — %q is a Java keyword and cannot be a class name", name, strings.ToLower(toPascalCase(name)))
	}
	if isWindowsReservedDeviceName(name) {
		return fmt.Errorf("invalid extension name %q — %q is a Windows reserved device name (CON, PRN, AUX, NUL, COM1–COM9, LPT1–LPT9) and cannot be used as a file or directory name on Windows", name, name)
	}
	if orgName == "" {
		return fmt.Errorf("package name is empty — pass --package com.example")
	}
	pkgRe := validPkgSegmentRe
	if caseSensitive {
		pkgRe = validPkgSegmentCaseSensitiveRe
	}
	for _, seg := range strings.Split(orgName, ".") {
		// The reserved-name check comes first: a reserved segment
		// is unusable on Windows whatever its case, so it gets
		// the reserved-name error even when it also violates the
		// lower-case rule (e.g. "COM1" without --case-sensitive).
		if isWindowsReservedDeviceName(seg) {
			return fmt.Errorf("invalid package segment %q in %q — %q is a Windows reserved device name (CON, PRN, AUX, NUL, COM1–COM9, LPT1–LPT9) and cannot be used as a directory name on Windows", seg, orgName, seg)
		}
		if !pkgRe.MatchString(seg) {
			if caseSensitive {
				return fmt.Errorf("invalid package segment %q in %q — each part must start with a letter and contain only letters, digits or '_'", seg, orgName)
			}
			return fmt.Errorf("invalid package segment %q in %q — each part must start with a lower-case letter and contain only lower-case letters, digits or '_'", seg, orgName)
		}
		if javaKeywords[strings.ToLower(seg)] {
			return fmt.Errorf("invalid package segment %q in %q — %q is a Java keyword", seg, orgName, seg)
		}
	}
	switch strings.ToLower(lang) {
	case "java", "kotlin", "xtend":
	default:
		return fmt.Errorf("invalid language %q — use java, kotlin or xtend", lang)
	}
	return nil
}

type CreateCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewCreateCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *CreateCommand {
	return &CreateCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

func (c *CreateCommand) Run(name string, orgName string, author string, lang string, editor int, caseSensitive bool, all bool) int {
	// Validate before writing anything: `create '../Evil'` used to
	// escape the cwd, and `create '123abc'` scaffolded invalid Java
	// after a success banner.
	if err := validateCreateArgs(name, orgName, lang, caseSensitive); err != nil {
		c.lgr.Err(err.Error())
		return 1
	}
	lang = strings.ToLower(lang)

	projectDir := filepath.Join(c.fs.Cwd, name)

	// Check if project directory already exists and is not empty
	if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
		entries, err := os.ReadDir(projectDir)
		if err == nil && len(entries) > 0 {
			c.lgr.Err(fmt.Sprintf("Cannot create %s because it already exists and is not empty.", projectDir))
			return 1
		}
	} else if err == nil {
		// A pre-existing FILE (or anything that is not a directory)
		// with the project name: the rename below used to silently
		// delete it (os.Remove on a file) and replace it with the
		// project directory. Refuse instead — deleting user data
		// on a `create` is never acceptable.
		c.lgr.Err(fmt.Sprintf("Cannot create %s because a file with that name already exists.", projectDir))
		return 1
	}

	camelCasedName := toCamelCase(name)
	// The class name: by default the PascalCase form of the project
	// name (my-extension -> MyExtension). With --case-sensitive the
	// typed name is kept verbatim when it is already a valid Java
	// identifier (myExtension stays myExtension, MyExtension stays
	// MyExtension); a name with separators still PascalCases, since
	// '-' and '_' cannot appear in a class name.
	className := toPascalCase(name)
	if caseSensitive && validExtNameRe.MatchString(name) && !javaKeywords[strings.ToLower(name)] {
		className = name
	}
	pascalCasedName := className

	// Append extension name to orgName if not ending with it.
	// By default the appended segment is lower-cased (the package
	// is lower-case); with --case-sensitive the typed case is kept,
	// including the appended segment.
	parts := strings.Split(orgName, ".")
	lastPart := parts[len(parts)-1]
	appendSegment := strings.ToLower(camelCasedName)
	if caseSensitive {
		appendSegment = className
	}
	sameLastPart := strings.EqualFold(lastPart, camelCasedName)
	if caseSensitive {
		sameLastPart = lastPart == className
	}
	if !sameLastPart {
		// The appended segment is derived from the extension name,
		// so it can be a reserved device name even when the typed
		// name and package are not ("c-o-n" appends "con") — check
		// it too, before anything is written.
		if isWindowsReservedDeviceName(appendSegment) {
			c.lgr.Err(fmt.Sprintf("invalid extension name %q — its package segment %q is a Windows reserved device name (CON, PRN, AUX, NUL, COM1–COM9, LPT1–LPT9) and cannot be used as a directory name on Windows", name, appendSegment))
			return 1
		}
		if caseSensitive {
			orgName = orgName + "." + appendSegment
		} else {
			orgName = strings.ToLower(orgName) + "." + appendSegment
		}
	}

	c.lgr.StartTaskWhy("Create", "writing your new extension project")

	extPath := filepath.Join(projectDir, "src")
	for _, p := range strings.Split(orgName, ".") {
		extPath = filepath.Join(extPath, p)
	}
	ideaDir := filepath.Join(projectDir, ".idea")

	// Get provided deps for IDE configuration. For a Kotlin project
	// the stdlib is not a provided dep (the CLI bundles it and the
	// build merges it automatically — the template does not declare
	// it) — it reaches the initial IDE files through the
	// KotlinRuntimeJars fallback below instead.
	isKotlin := lang == "kotlin"
	isXtend := lang == "xtend"
	var createCfg *config.Config
	if isKotlin {
		createCfg = kotlinCreateConfig()
	}
	artifacts, err := c.lib.ProvidedDependencies(createCfg)
	var providedDepJars []string
	var providedDepSources []string
	// Binary jar -> its -sources jar, for sourcepath attributes.
	providedDepSourcesMap := make(map[string]string)
	var kotlinStdlibJar string
	if err != nil {
		// A broken/absent tool tree used to fail silently here and
		// scaffold editor files with no provided jars at all.
		c.lgr.Warn(fmt.Sprintf("Could not resolve provided dependencies: %v — editor files will omit provided libraries; run `aixfy ide` after fixing the toolchain.", err))
	} else {
		for _, art := range artifacts {
			jar, err := art.ClassesJar()
			if err == nil {
				// B8-03: the shared provided-deps box can hold
				// stale entries (a deleted cache, an interrupted
				// sync, a test temp dir). A jar that no longer
				// exists must never land in the editor files —
				// skip it and say so, naming the coordinate and
				// the dead path, instead of scaffolding broken
				// IDE completion into a fresh project.
				if _, statErr := os.Stat(jar); statErr != nil {
					c.lgr.Warn(fmt.Sprintf("skipping provided %s: %s does not exist — run `aixfy sync`", art.Coordinate, jar))
					jar = ""
				} else {
					providedDepJars = append(providedDepJars, jar)
					if art.Coordinate == services.KotlinGroupId+":kotlin-stdlib:"+utils.DefaultKtVersion {
						kotlinStdlibJar = jar
					}
				}
			}
			if art.SourcesJar != "" {
				// A sources jar is only useful when it is on
				// disk: a stale one is skipped the same way (the
				// ide refresh already skips missing sources jars
				// in classpathSources).
				if _, statErr := os.Stat(art.SourcesJar); statErr != nil {
					c.lgr.Warn(fmt.Sprintf("skipping provided %s sources jar: %s does not exist — run `aixfy sync`", art.Coordinate, art.SourcesJar))
				} else {
					if jar != "" {
						providedDepSourcesMap[filepath.ToSlash(jar)] = filepath.ToSlash(art.SourcesJar)
						providedDepSources = append(providedDepSources, art.SourcesJar)
					}
				}
			}
		}
	}
	// The Kotlin runtime jars for a fresh project's editor files
	// come from the local kotlinc install (the same source the
	// build uses), not from cache state: at create time there is
	// no aixfy.yml yet, so the per-project cache box is not even
	// open and ProvidedDependencies only finds the stdlib when it
	// was already cached by an earlier sync. Both runtime jars
	// go in: the compile classpath carries kotlin-stdlib.jar AND
	// annotations-13.0.jar (the kapt-stub javac pass needs the
	// annotations), so the editor files must list both, or the
	// VS Code include list diverges from the exact javac
	// classpath. The stdlib is appended only when
	// ProvidedDependencies did not already supply it (same file
	// twice would list it twice); the annotations jar is never a
	// declared dependency, so it always comes from here.
	if isKotlin && c.lib != nil {
		if jars, err := c.lib.KotlinRuntimeJars(utils.DefaultKtVersion); err == nil {
			for _, j := range jars {
				switch filepath.Base(j) {
				case "kotlin-stdlib.jar":
					if kotlinStdlibJar == "" {
						kotlinStdlibJar = j
						providedDepJars = append(providedDepJars, j)
					}
				case "annotations-13.0.jar":
					providedDepJars = append(providedDepJars, j)
				}
			}
		}
	}
	// VS Code lists the exact compile classpath: the provided set
	// without the processor jar (not on the compile classpath), plus
	// kotlin-stdlib when Kotlin.
	vscodeJars := append([]string(nil), providedDepJars...)
	if isKotlin && kotlinStdlibJar != "" {
		found := false
		for _, j := range vscodeJars {
			if j == kotlinStdlibJar {
				found = true
				break
			}
		}
		if !found {
			vscodeJars = append(vscodeJars, kotlinStdlibJar)
		}
	}
	// The annotation processor jar is a build tool, not a compile
	// dependency: it is deliberately NOT in any editor list (VS Code
	// never listed it, and IntelliJ/Eclipse no longer do either —
	// ProvidedDependencies() never returns it, so a sync would drop
	// it from the IntelliJ/Eclipse lists anyway).

	// B8R5-02: the scaffolded source must only declare iconName
	// when the default icon actually lands in assets/ — the same
	// rule migrate follows (M8R4-02). Check up front, before the
	// templates are rendered: when AIXFY_HOME/icon.png is missing
	// the copy below fails and a source that still declares
	// iconName = "icon.png" fails its first build naming the
	// missing icon, even though create just reported success.
	srcIcon := filepath.Join(c.fs.AIXFYHomeDir, "icon.png")
	_, iconStatErr := os.Stat(srcIcon)
	// The embedded default icon (icon_preflight.go) always
	// lands even when the install root has no icon.png — the
	// release bundle/tools zip never shipped one (2026-12-21),
	// so fresh installs scaffolded iconless projects.
	hasIcon := iconStatErr == nil || len(defaultIconPNG) > 0

	filesToCreate := make(map[string]string)

	if lang == "java" {
		src := getExtensionTempJava(pascalCasedName, orgName)
		if !hasIcon {
			src = stripScaffoldIconName(src)
		}
		filesToCreate[filepath.Join(extPath, pascalCasedName+".java")] = src
	} else if lang == "kotlin" {
		src := getExtensionTempKt(pascalCasedName, orgName)
		if !hasIcon {
			src = stripScaffoldIconName(src)
		}
		filesToCreate[filepath.Join(extPath, pascalCasedName+".kt")] = src
	} else {
		src := getExtensionTempXtend(pascalCasedName, orgName)
		if !hasIcon {
			src = stripScaffoldIconName(src)
		}
		filesToCreate[filepath.Join(extPath, pascalCasedName+".xtend")] = src
	}

	filesToCreate[filepath.Join(projectDir, "src", "AndroidManifest.xml")] = androidManifestXml(orgName)
	filesToCreate[filepath.Join(projectDir, "src", "proguard-rules.pro")] = pgRules(orgName)
	ymlContent := configYml(isKotlin, isXtend, orgName, author)
	if all {
		ymlContent = expandConfigYmlAll(ymlContent, isKotlin, isXtend)
	}
	filesToCreate[filepath.Join(projectDir, "aixfy.yml")] = ymlContent
	filesToCreate[filepath.Join(projectDir, "README.md")] = readmeMd(pascalCasedName)
	filesToCreate[filepath.Join(projectDir, ".gitignore")] = dotGitignore
	// Keep project images (icon, later the block PNGs) out of the
	// Android gallery; the project lives in shared storage there.
	filesToCreate[filepath.Join(projectDir, ".nomedia")] = ""
	filesToCreate[filepath.Join(projectDir, "deps", ".placeholder")] = "This directory stores your extension's local dependencies."

	var normalizedJars []string
	for _, j := range providedDepJars {
		normalizedJars = append(normalizedJars, filepath.ToSlash(j))
	}
	var normalizedSources []string
	for _, s := range providedDepSources {
		normalizedSources = append(normalizedSources, filepath.ToSlash(s))
	}
	var normalizedVSCodeJars []string
	for _, j := range vscodeJars {
		normalizedVSCodeJars = append(normalizedVSCodeJars, filepath.ToSlash(j))
	}

	// The category check runs at typing time through the editors'
	// annotation-processing config (see apt.go). A missing jar only
	// warns: the project is still created, and `aixfy ide` wires
	// the check in once the jar is there — the build enforces the
	// rule either way.
	checkJar := categoryCheckJar(c.lib, func(msg string) { c.lgr.Warn(msg) })

	// IntelliJ IDEA files
	if editor == 0 || editor == 2 || editor == 4 {
		paramName := toParamCase(name)
		// A-IMP-4: no config exists yet for a fresh project, so the
		// level falls back to the detected JDK major.
		ijLevel := intellijJavaLevel(nil, c.fs)
		filesToCreate[filepath.Join(ideaDir, "misc.xml")] = ijMiscXml(ijLevel)
		filesToCreate[filepath.Join(ideaDir, "libraries", "local-deps.xml")] = ijLocalDepsXml
		filesToCreate[filepath.Join(ideaDir, "libraries", "provided-deps.xml")] = ijProvidedDepsXml(normalizedJars, normalizedSources)
		filesToCreate[filepath.Join(ideaDir, paramName+".iml")] = ijImlXml([]string{"provided-deps", "local-deps"}, isKotlin, ijLevel)
		filesToCreate[filepath.Join(ideaDir, "modules.xml")] = ijModulesXml(paramName)
		if checkJar != "" {
			filesToCreate[filepath.Join(ideaDir, "compiler.xml")] = ijCompilerXml(checkJar, paramName)
		}
	}

	// Eclipse files
	if editor == 1 || editor == 2 || editor == 4 {
		paramName := toParamCase(name)
		filesToCreate[filepath.Join(projectDir, ".project")] = dotProject(paramName)
		// .classpath lib entries are project-relative by format: jars
		// inside the project stay relative, outside ones absolute.
		filesToCreate[filepath.Join(projectDir, ".classpath")] = dotClasspath(relativizePaths(projectDir, normalizedJars), relativizePathMap(projectDir, providedDepSourcesMap))
		if checkJar != "" {
			filesToCreate[filepath.Join(projectDir, ".factorypath")] = dotFactorypath(checkJar)
			filesToCreate[filepath.Join(projectDir, ".settings", "org.eclipse.jdt.apt.core.prefs")] = aptPrefsContent
		}
	}

	// Write files into a temp dir first, then rename it into place,
	// so a failure mid-write never leaves a half-written project.
	// The temp dir name carries a random suffix: the old fixed
	// `.aixfy-create-<name>.tmp` name collided between two
	// concurrent creates for the same name, and the unconditional
	// RemoveAll below it could delete another run's temp dir.
	tmpDir, err := os.MkdirTemp(c.fs.Cwd, ".aixfy-create-*")
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to create temp directory: %v", err))
		return 1
	}
	writeErr := func() error {
		for path, content := range filesToCreate {
			rel, err := filepath.Rel(projectDir, path)
			if err != nil {
				return err
			}
			tmpPath := filepath.Join(tmpDir, rel)
			if err := os.MkdirAll(filepath.Dir(tmpPath), 0755); err != nil {
				return fmt.Errorf("failed to create folder %s: %v", filepath.Dir(tmpPath), err)
			}
			if err := os.WriteFile(tmpPath, []byte(content), 0644); err != nil {
				return fmt.Errorf("failed to write file %s: %v", tmpPath, err)
			}
		}
		return nil
	}()
	if writeErr != nil {
		_ = os.RemoveAll(tmpDir)
		c.lgr.StopTask(false)
		c.lgr.Err(writeErr.Error())
		return 1
	}
	if info, err := os.Stat(projectDir); err == nil {
		// Empty pre-existing dir (checked above): rename needs it
		// gone. Only a directory is ever removed here — a file
		// that appeared between the guard and this point must
		// never be deleted by a `create`.
		if info.IsDir() {
			_ = os.Remove(projectDir)
		}
	}
	if err := os.Rename(tmpDir, projectDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to create project directory %s: %v", projectDir, err))
		return 1
	}

	// VS Code files (written directly; full dep list arrives at first sync/build)
	vscodeFailed := false
	iconFailed := false
	if editor == 3 || editor == 4 {
		// The workspace file needs a JDK, but a bad JAVA_HOME must
		// not hide the JDK on PATH: JavaHomeDir errors on a JRE /
		// stale JAVA_HOME before any PATH lookup, and the old code
		// swallowed that error into "" — so create warned "no JDK
		// found" on machines that had a JDK all along (seen under
		// a scripted pty, where JAVA_HOME often points at a JRE).
		// Fall back to the PATH JDK here; only when no JDK exists
		// anywhere does the workspace write fail, and then the
		// warning names the actual cause (jdkErr) instead of the
		// bare "no JDK found" updateKotlinWorkspace reports.
		jdkHome, jdkErr := c.fs.JavaHomeDirWithPATHFallback()
		if jdkErr != nil {
			jdkHome = ""
		}
		if err := updateVSCodeSettings(projectDir, normalizedVSCodeJars, providedDepSourcesMap, jdkHome); err != nil {
			vscodeFailed = true
			c.lgr.Warn(fmt.Sprintf("Could not write VS Code settings: %v", err))
		}
		if err := updateVSCodeExtensions(projectDir, isKotlin); err != nil {
			vscodeFailed = true
			c.lgr.Warn(fmt.Sprintf("Could not write VS Code extensions: %v", err))
		}
		if err := updateVSCodeSnippets(projectDir); err != nil {
			vscodeFailed = true
			c.lgr.Warn(fmt.Sprintf("Could not write VS Code snippets: %v", err))
		}
		// workspace.json is written for Java projects too, not just
		// Kotlin: it describes the module for the kotlin-lsp server
		// whenever Kotlin is added later, and `aixfy ide` writes it
		// unconditionally — create matches that.
		if err := updateKotlinWorkspace(projectDir, normalizedVSCodeJars, providedDepSourcesMap, jdkHome); err != nil {
			vscodeFailed = true
			if jdkErr != nil {
				// updateKotlinWorkspace only knows jdkHome is
				// empty, so its "no JDK found" hides whether
				// JAVA_HOME pointed at a JRE, a stale path, or
				// nothing was on PATH at all — report the cause
				// the resolver actually found.
				c.lgr.Warn(fmt.Sprintf("Could not write VS Code Kotlin workspace: %v — run `aixfy ide` once a JDK is installed to regenerate it", jdkErr))
			} else {
				c.lgr.Warn(fmt.Sprintf("Could not write VS Code Kotlin workspace: %v", err))
			}
		}
	}

	// Copy icon.png (srcIcon was resolved up front for the
	// B8R5-02 template decision above).
	os.MkdirAll(filepath.Join(projectDir, "assets"), 0755)
	destIcon := filepath.Join(projectDir, "assets", "icon.png")
	if err := copyFile(srcIcon, destIcon); err != nil {
		if werr := os.WriteFile(destIcon, defaultIconPNG, 0644); werr != nil {
			iconFailed = true
			c.lgr.Warn(fmt.Sprintf("Could not copy default icon.png: %v", err))
		}
	}
	if iconFailed {
		// B8R6-01: the up-front stat only proves the icon path
		// exists, not that the copy landed — a directory at
		// AIXFY_HOME/icon.png (or any other copy failure) left
		// hasIcon true, so the scaffold still declared iconName
		// while assets/ stayed empty and the first build failed
		// naming the missing icon. The copy outcome is the
		// signal that matters: re-strip iconName from the
		// already-written source when the copy failed. A
		// failure here only warns — the project is otherwise
		// complete, and the banner below already tells the
		// user to add their own assets/icon.png.
		ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
		srcPath := filepath.Join(extPath, pascalCasedName+"."+ext)
		if data, err := os.ReadFile(srcPath); err == nil {
			if stripped := stripScaffoldIconName(string(data)); stripped != string(data) {
				if err := os.WriteFile(srcPath, []byte(stripped), 0644); err != nil {
					c.lgr.Warn(fmt.Sprintf("Could not remove iconName from the scaffolded source: %v", err))
				}
			}
		} else {
			c.lgr.Warn(fmt.Sprintf("Could not read the scaffolded source to remove iconName: %v", err))
		}
	}

	// The project itself is fully scaffolded at this point — the
	// editor files are optional extras, regenerable with
	// `aixfy ide`. A failure writing them (e.g. workspace.json
	// needs a JDK the machine does not have yet) must not fail
	// the whole command: the banner above says so, and a scripted
	// `create && build` chain would otherwise break on a machine
	// that simply has no JDK yet.
	c.lgr.StopTask(true)

	// Warm the build daemons in the background so the first
	// build does not pay every cold JVM phase (see
	// spawnCreateDaemonWarmers). Detached and best-effort:
	// create returns instantly either way.
	spawnCreateDaemonWarmers(c.fs, c.lgr, projectDir, lang)

	// Print success info — downgraded when the editor files did not
	// all land: the old code printed SUCCESS even then.
	relDir, _ := filepath.Rel(c.fs.Cwd, projectDir)
	rule := color.New(color.FgHiBlack).Sprint(strings.Repeat("─", 56))
	fmt.Println()
	fmt.Println(rule)
	if vscodeFailed {
		fmt.Println(color.YellowString("⚠") + " " + color.New(color.Bold).Sprint("Extension created with warnings"))
	} else {
		fmt.Println(color.GreenString("✓") + " " + color.New(color.Bold).Sprint("Extension created"))
	}
	fmt.Printf("  %s%s\n", color.New(color.FgHiBlack).Sprint("Directory   "), color.BlueString(relDir))
	if vscodeFailed {
		fmt.Println("  ⚠ Some VS Code files could not be written (see warnings above).")
		fmt.Println("    Run `aixfy ide` inside the project to regenerate them.")
	}
	if iconFailed {
		fmt.Println("  ⚠ The default icon.png could not be copied — add your own assets/icon.png.")
	}
	fmt.Println("  Next steps:")
	fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	fmt.Printf("    2. Run %s to build your starter extension\n", color.YellowString("aixfy build"))
	fmt.Println(rule)

	// The project landed; only optional editor files may have
	// failed (warned about above, regenerable with `aixfy ide`).
	// That is a warning, not a failed creation — return 0.
	return 0
}

func toCamelCase(s string) string {
	parts := splitWords(s)
	for i := range parts {
		if i > 0 {
			parts[i] = utils.TitleCase(strings.ToLower(parts[i]))
		} else {
			parts[i] = strings.ToLower(parts[i])
		}
	}
	return strings.Join(parts, "")
}

func toPascalCase(s string) string {
	parts := splitWords(s)
	for i := range parts {
		parts[i] = utils.TitleCase(strings.ToLower(parts[i]))
	}
	return strings.Join(parts, "")
}

func toParamCase(s string) string {
	parts := splitWords(s)
	for i := range parts {
		parts[i] = strings.ToLower(parts[i])
	}
	return strings.Join(parts, "-")
}

// splitWords splits on '-', '_' and spaces and on lower->Upper
// boundaries. It works on runes, not bytes, so a multi-byte character
// is never split in half.
func splitWords(s string) []string {
	var words []string
	var current strings.Builder
	var prev rune
	for i, c := range s {
		if c == '-' || c == '_' || c == ' ' {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
			prev = c
			continue
		}
		if i > 0 && unicode.IsUpper(c) && !unicode.IsUpper(prev) {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
		}
		current.WriteRune(c)
		prev = c
	}
	if current.Len() > 0 {
		words = append(words, current.String())
	}
	return words
}

// defaultPackageFor derives the package a fresh project gets when
// the user does not pass --package: com.example.<name>, with the
// name lower-cased the way create lower-cases the appended package
// segment. It reports false when the name cannot become a valid
// package segment (starts with a digit, or is a Java keyword like
// `class`) — then the caller asks instead of scaffolding a project
// that could never build.
func defaultPackageFor(name string) (string, bool) {
	seg := strings.ToLower(toCamelCase(name))
	if seg == "" || !validPkgSegmentRe.MatchString(seg) || javaKeywords[seg] {
		return "", false
	}
	return "com.example." + seg, true
}

// createNonTTYError names exactly the create flags still missing
// AFTER derivation (defaultPackageFor, gitUserName), for the
// non-TTY refusal: a flag that was given, or derived, must never
// be named. It returns "" when nothing is missing. The reasons
// say why each flag could not be derived — the name is not a
// valid package segment, or no git user.name is configured.
func createNonTTYError(packageOpt, authorOpt string) string {
	var missing, reasons []string
	if packageOpt == "" {
		missing = append(missing, "--package")
		reasons = append(reasons, "the project name is not a valid package segment")
	}
	if authorOpt == "" {
		missing = append(missing, "--author")
		reasons = append(reasons, "no git user.name is configured")
	}
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("create needs %s in scripts (no terminal to prompt on, and %s).", strings.Join(missing, " and "), strings.Join(reasons, " and "))
}

// gitUserName returns the git user.name when one is configured
// (repo, else global), or "" when git is absent or nothing is set.
// A fresh `create` offers it as the author default so the user is not
// asked for a name they have already told git. It is a variable so
// tests can stub the ambient git config.
var gitUserName = func() string {
	out, err := exec.Command("git", "config", "user.name").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// errCreateInterrupted words a closed stdin during a create prompt:
// the user closed the input instead of answering, so create cannot
// continue — scripts must pass the values instead.
var errCreateInterrupted = fmt.Errorf("create was interrupted (EOF on stdin) — run it with a terminal, or pass the project name and --package/--author flags in scripts")

// promptWithDefault asks one question on reader, showing def as the
// default the user accepts by pressing Enter: `label [def]: `.
// With no default it prints the plain `label: ` form and an empty
// answer returns "". The answer is trimmed. A read error (EOF) is
// returned as-is; the caller words it for the user. All prompts of
// one invocation must share a single reader (a fresh reader per
// prompt swallows buffered lines).
func promptWithDefault(reader *bufio.Reader, label, def string) (string, error) {
	if def != "" {
		fmt.Printf("%s [%s]: ", label, def)
	} else {
		fmt.Printf("%s: ", label)
	}
	input, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	input = strings.TrimSpace(input)
	if input == "" {
		return def, nil
	}
	return input, nil
}

// createInputs is the resolved set of values `aixfy create` scaffolds with.
type createInputs struct {
	name        string
	packageName string
	author      string
	language    string
}

// resolveCreateInputs resolves the values `aixfy create` scaffolds
// with. Flags win and never prompt. On a terminal the rest are
// asked, in order: the project name (only when no argument was
// given), the package name (the derived com.example.<name> shown as
// the default — the user types their own package to use it instead),
// and the author name (the git user.name shown as the default). An
// invalid answer prints why and asks again; closing stdin fails
// loudly. Without a terminal nothing is asked: derivable values are
// derived and anything still missing fails naming exactly the flag
// (createNonTTYError). The language never prompts and defaults to
// Java. This reverses the zero-questions change of 8421bf7
// (2026-12-02): the user ordered the questions back.
func resolveCreateInputs(args []string, packageOpt, authorOpt, languageOpt string, stdin io.Reader, isTTY bool, caseSensitive bool) (createInputs, error) {
	reader := bufio.NewReader(stdin)
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	if name == "" {
		if !isTTY {
			return createInputs{}, fmt.Errorf("create needs a project name in scripts (no terminal to prompt on) — pass `aixfy create <name>`")
		}
		for {
			v, err := promptWithDefault(reader, "Project name", "")
			if err != nil {
				return createInputs{}, errCreateInterrupted
			}
			if err := validateCreateArgs(v, "com.example", "java", caseSensitive); err != nil {
				fmt.Println(err.Error() + " — try again.")
				continue
			}
			name = v
			break
		}
	}
	if !isTTY {
		// Scripts: derive silently (no "Using …" prints — scripts
		// must not get chatty stdout) and fail loudly naming
		// exactly what is still missing.
		if packageOpt == "" {
			if def, ok := defaultPackageFor(name); ok {
				packageOpt = def
			}
		}
		if authorOpt == "" {
			if gitName := gitUserName(); gitName != "" {
				authorOpt = gitName
			}
		}
		if packageOpt == "" || authorOpt == "" {
			return createInputs{}, fmt.Errorf("%s", createNonTTYError(packageOpt, authorOpt))
		}
	} else {
		if packageOpt == "" {
			for {
				var v string
				var err error
				if def, ok := defaultPackageFor(name); ok {
					v, err = promptWithDefault(reader, "Package name", def)
				} else {
					v, err = promptWithDefault(reader, "Package name (e.g. com.example)", "")
				}
				if err != nil {
					return createInputs{}, errCreateInterrupted
				}
				if err := validateCreateArgs(name, v, "java", caseSensitive); err != nil {
					fmt.Println(err.Error() + " — try again.")
					continue
				}
				packageOpt = v
				break
			}
		}
		if authorOpt == "" {
			for {
				v, err := promptWithDefault(reader, "Author name", gitUserName())
				if err != nil {
					return createInputs{}, errCreateInterrupted
				}
				if v == "" {
					fmt.Println("Author name is empty — try again.")
					continue
				}
				authorOpt = v
				break
			}
		}
	}
	if languageOpt == "" {
		languageOpt = "java"
	}
	return createInputs{name: name, packageName: packageOpt, author: authorOpt, language: languageOpt}, nil
}

// stripScaffoldIconName removes the iconName member from a
// scaffolded @DesignerComponent annotation (B8R5-02). All three
// language templates emit the member on its own line as
// `,\n        iconName = "icon.png"`, so removing that exact
// segment leaves the description as the last member with no
// trailing comma — valid in Java, Kotlin and Xtend alike. The
// caller keeps the member only when the default icon was found
// (hasIcon); without an icon file the fresh project must build
// out of the box, and the user re-adds the member when they add
// their own assets/icon.png. B8R6-01: the same strip runs again
// after the copy attempt when the copy failed — the stat only
// proves the icon path exists, the copy outcome proves it
// landed.
func stripScaffoldIconName(src string) string {
	return strings.Replace(src, ",\n        iconName = \"icon.png\"", "", 1)
}

// Templates

func getExtensionTempJava(name string, org string) string {
	return `package ` + org + `;
 
import com.google.appinventor.components.annotations.DesignerComponent;
import com.google.appinventor.components.annotations.SimpleFunction;
import com.google.appinventor.components.runtime.util.YailList;
import com.google.appinventor.components.runtime.ComponentContainer;
import com.google.appinventor.components.runtime.errors.YailRuntimeError;
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent;
 
@DesignerComponent(
        version = 1,
        description = "Extension component for ` + name + `. Built with <3 and AIXFY.",
        iconName = "icon.png"
)
public class ` + name + ` extends AndroidNonvisibleComponent {

    public ` + name + `(ComponentContainer container) {
        super(container.$form());
    }

    @SimpleFunction(description = "Returns the sum of the given list of integers.")
    public int SumAll(YailList listOfInts) {
        int sum = 0;

        for (final Object o : listOfInts.toArray()) {
            try {
                sum += Integer.parseInt(o.toString());
            } catch (NumberFormatException e) {
                throw new YailRuntimeError(e.toString(), "NumberFormatException");
            }
        }

        return sum;
    }
}
`
}

func getExtensionTempKt(name string, org string) string {
	return `package ` + org + `
 
import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer
import com.google.appinventor.components.runtime.errors.YailRuntimeError
import com.google.appinventor.components.runtime.util.YailList
 
@DesignerComponent(
        version = 1,
        description = "Extension component for ` + name + `. Built with <3 and AIXFY.",
        iconName = "icon.png"
)
class ` + name + `(
    private val container: ComponentContainer
) : AndroidNonvisibleComponent(container.` + "`$form`" + `()) {

    @SimpleFunction(description = "Returns the sum of the given list of integers.")
    fun SumAll(listOfInts: YailList): Int {
        var sum = 0
        for (o in listOfInts.toArray()) {
            try {
                sum += o.toString().toInt()
            } catch (e: NumberFormatException) {
                throw YailRuntimeError(e.toString(), "NumberFormatException")
            }
        }
        return sum
    }
}
`
}

func getExtensionTempXtend(name string, org string) string {
	return `package ` + org + `
 
import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer
import com.google.appinventor.components.runtime.errors.YailRuntimeError
import com.google.appinventor.components.runtime.util.YailList
 
@DesignerComponent(
        version = 1,
        description = "Extension component for ` + name + `. Built with <3 and AIXFY.",
        iconName = "icon.png"
)
class ` + name + ` extends AndroidNonvisibleComponent {

    new(ComponentContainer container) {
        super(container.$form())
    }

    @SimpleFunction(description = "Returns the sum of the given list of integers.")
    def int SumAll(YailList listOfInts) {
        var sum = 0
        for (o : listOfInts.toArray()) {
            try {
                sum += Integer.parseInt(o.toString())
            } catch (NumberFormatException e) {
                throw new YailRuntimeError(e.toString(), "NumberFormatException")
            }
        }
        return sum
    }
}
`
}

func androidManifestXml(org string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="` + org + `">

    <application>
        <!-- You can use any manifest tag that goes inside the <application> tag -->
        <!-- <service android:name="com.example.MyService"> ... </service> -->
    </application>

    <!-- Other than <application> level tags, you can use <uses-permission> & <queries> tags -->
    <!-- <uses-permission android:name="android.permission.SEND_SMS"/> -->
    <!-- <queries> ... </queries> -->

</manifest>
`
}

func pgRules(org string) string {
	return `# Prevents extension classes (annotated with @DesignerComponent or its short alias @Component) from being removed, renamed or repackged.
-keep @com.google.appinventor.components.annotations.DesignerComponent public class * {
  public *;
}
-keep @com.google.appinventor.components.annotations.Component public class * {
  public *;
}

# Prevents helper classes from being removed, renamed or repackaged
-keepnames class * implements com.google.appinventor.components.common.OptionList {
  *;
}

# The kawa keeppackagenames rule used to live here, but it is gone
# on purpose: kawa/gnu.expr classes ship in runtime/kawa*.jar as
# library jars, never as program classes, so "-keeppackagenames
# gnu.kawa**, gnu.expr**" matched nothing in any merged jar — and
# the tool's own defaults carried the same dead rule until item 15
# of the 2026-12-10 speed round removed it there too. Projects that
# already carry the rule keep working; the build warns that it
# matches nothing, so the line can simply be deleted.
#
# Repackages all the optimized classes into ` + org + `.repackaged package in resulting
# AIX. Repackaging is necessary to avoid clashes with the other extensions that
# might be using same libraries as you.
-repackageclasses ` + org + `.repacked
`
}

// yamlSingleQuoted escapes a value for a single-quoted YAML scalar:
// a single quote doubles (O'Brien -> O”Brien). Without this, an
// author name containing ' broke the generated aixfy.yml
// (author: 'O'Brien' is invalid YAML) and the project could never
// build.
func yamlSingleQuoted(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func configYml(enableKt bool, enableXtend bool, pkg string, author string) string {
	ktPart := ""
	if enableKt {
		ktPart = `
# ---------------------------------------------------------------------------
# Kotlin
# ---------------------------------------------------------------------------

# Kotlin compiler version to use.
kotlin_version: '` + utils.DefaultKtVersion + `'
`
	}
	xtPart := ""
	if enableXtend {
		xtPart = `
# ---------------------------------------------------------------------------
# Xtend
# ---------------------------------------------------------------------------

# Xtend sources (.xtend files under src/) are compiled with the
# Xtend compiler to generated Java, which then feeds the normal
# build. The two small runtime libraries the generated code may
# need are fetched automatically at build time — never list them
# in aixfy.yml yourself.
xtend: true
`
	}

	var depLines string
	if enableKt {
		depLines = `# Runtime dependencies [Remote and Local].
# The Kotlin standard library is NOT provided by the App Inventor
# runtime (MIT's nb207 ships no kotlin anywhere), so the extension
# must bundle it — but you do not declare it here: the CLI ships
# the stdlib itself (compilers/kotlinc/<version>/lib/kotlin-stdlib.jar)
# and the build merges it into the .aix automatically, so a fresh
# Kotlin project builds with no download at all. Declare it
# explicitly only to pin a different version than kotlin_version:
# then it downloads once, like any other declared dependency.
# (Declaring it under compile_time: would only put it on the compile
# classpath — it would never reach the .aix, and the extension would
# crash with NoClassDefFoundError on first use.)
# dependencies:
#   - 'com.squareup.okhttp3:okhttp:4.10.0'   # Remote Maven artifact
#   - 'my-library.jar'                        # Local JAR in the "deps" directory
#   - 'my-library.aar'                        # Local AAR in the "deps" directory
#
# Dependencies to bundle whole, unoptimized, with the extension
# (an AAR ships under <package>/aars/, a plain JAR under
# <package>/files/); their classes never merge into
# AndroidRuntime.jar, so several extensions in one app can share
# one copy of the same library without duplicate classes.
# shared_deps:
#   - 'com.google.code.gson:gson:2.10.1'`
	} else {
		depLines = `# Runtime dependencies [Remote and Local].
# dependencies:
#   - 'com.squareup.okhttp3:okhttp:4.10.0'   # Remote Maven artifact
#   - 'my-library.jar'                        # Local JAR in the "deps" directory
#   - 'my-library.aar'                        # Local AAR in the "deps" directory
#
# Dependencies to bundle whole, unoptimized, with the extension
# (an AAR ships under <package>/aars/, a plain JAR under
# <package>/files/); their classes never merge into
# AndroidRuntime.jar, so several extensions in one app can share
# one copy of the same library without duplicate classes.
# shared_deps:
#   - 'com.google.code.gson:gson:2.10.1'`
	}

	if author == "" {
		author = "AIXFY"
	}

	return `# aixfy.yml — AIXFY extension project configuration.
# Lines starting with '#' are comments. Every setting below is optional;
# anything left out uses the default shown in the comment.

# ---------------------------------------------------------------------------
# About the extension
# ---------------------------------------------------------------------------

# The name of the extension developer.
author: '` + yamlSingleQuoted(author) + `'

# The extension version. Used for the output file name when versioned_aix
# is on, e.g. com.example.myext-v1.0.aix.
version: '1.0'

# Path to the license file of your extension (optional).
# license: 'LICENSE.txt'

# ---------------------------------------------------------------------------
# Android
# ---------------------------------------------------------------------------

# The minimum Android SDK API level your extension supports.
min_sdk: 7

# The Android API level to compile against (which android.jar javac
# sees). Leave it out to use the bundled android.jar. Set e.g.
# compile_sdk: 36 to use another level: a level with a bundled jar
# (platform/android-<level>/) uses that jar; otherwise Aixfy
# downloads com.google.android:android for the level from Maven
# Central when one is published there (only old levels, up to API 16)
# and the build fails loudly with the available levels when there is
# none. Must be at least min_sdk.
# compile_sdk: 36

# The builder the extension targets: appinventor (default), kodular,
# niotron or androidbuilder. It only selects which builder's block
# images the generated docs embed inline (and list first). It does
# NOT switch the compile classpath: the Kodular/Niotron/AndroidBuilder
# runtime jars are not publicly downloadable from a stable source, so
# the extension still compiles against the MIT App Inventor runtime.
# target_platform: appinventor

# ---------------------------------------------------------------------------
# Build
# ---------------------------------------------------------------------------

# If enabled, the extension is optimized using R8 (shrinks the AIX).
R8: false

# If enabled, the extension is optimized using ProGuard (shrinks the AIX).
proguard: false

# Collect ProGuard keep rules that dependencies ship for
# themselves (AAR proguard.txt, jar META-INF/proguard rules).
# On by default; set false only if a library rule breaks you.
# collect_rules: true

# If enabled, the D8 tool generates a desugared jar (classes.dex), so the
# extension can use newer Java APIs on old Android versions.
` + selectComment(!enableKt) + `desugar_dex: true

# Desugar the extension sources (default false).
# desugar: false

# Desugar the extension sources only (default false).
# desugar_sources: false

# Desugar the dependencies only (default false).
# desugar_deps: false

# Enable to remove @annotations from the extension (default true in code,
# but new projects start with false so annotations stay visible).
deannonate: false

# Enable to skip classes already provided by App Inventor.
filter_mit_classes: false

# Enable to ship resource-bearing AARs without their classes (the
# classes join AndroidRuntime.jar instead, so each class is carried
# once, not twice). Shrinks big-SDK extensions a lot — the .aix of an
# AdMob-style extension drops by most of its AAR weight. App Inventor
# already handles AARs without classes.jar (its own bundled libraries
# ship that way).
# optimize_aars: false

# ---------------------------------------------------------------------------
# Output
# ---------------------------------------------------------------------------

# Enable to write docs in Markdown (out/documentation.md) plus block
# images during every build. Off by default so a plain build only
# builds the extension; use 'aixfy build --docs' for a one-off, or
# 'aixfy build -b' for block images only.
gen_docs: false

# Enable to increment the version number of each component during build.
# (Code default when the line is left out: true.)
auto_version: false

# Enable to name the output <package>-v<version>.aix instead of
# <package>.aix, so older versions are not overwritten.
# (Code default when the line is left out: false.)
versioned_aix: true

# Draw a value into every method-parameter and setter socket in the
# generated block images: the parameter's existing default value when
# it has one, else a type-based placeholder (text "text", number 0,
# boolean true, ...). PNG-only: it changes the generated docs images,
# never the .aix itself.
# shadow_blocks: false

# Default values for method parameters, keyed by Component.Method.
# Each entry is checked against the real method signature at build
# time (unknown component/method/parameter or a wrong-typed value
# fails the build), and written into components.json as the
# parameter's defaultValue, so it shows in the block images and in
# documentation.md. Supported types: text, number, boolean, list,
# dictionary (and option-list / asset parameters). The Java method
# itself is unchanged: App Inventor has no "call with fewer
# arguments", so the default documents the block, it does not fill
# the socket at runtime. (Note: Fast's default_args means
# something else — CLI flags for build/sync. This key is aixfy's
# own, for method parameters.)
# default_args:
#   MyComponent.MyMethod:
#     message: 'Hello'
#     count: 42

# Pin the JDK that compiles this project (javac, kotlinc, desugar, D8/R8).
# Use it when a project needs a different JDK than the one on your PATH,
# e.g. an older project that must build with JDK 11. Leave it commented
# out to use JAVA_HOME or the JDK on PATH. The Gradle daemon that
# resolves dependencies always uses the system JDK (it needs 17+), so
# java_home never breaks dependency sync.
# java_home: '/usr/lib/jvm/java-17-openjdk-amd64'

# ---------------------------------------------------------------------------
# Dependencies
# ---------------------------------------------------------------------------

# Which engine fetches transitive dependencies: gradle or maven.
# Gradle needs the Gradle launcher jar (git lfs pull);
# without it, Aixfy falls back to the built-in Maven.
# resolver: gradle

# Default repositories are Maven Central, Google Maven and Maven Local.
# If the library you want is not in those, add its URL here.
# repositories:
#   - 'https://jitpack.io'

` + depLines + `

# Library relocation (shading): rename bundled libraries under your own
# package, so two extensions shipping the same library can never clash.
# Every class of a listed package moves to
# <your-package>.repacked.<original-package> at build time.
# relocate:
#   - 'com.google.gson'

# AAR repackaging: repackage whole resource-bearing AARs under your own
# package, so two extensions shipping different versions of the same
# AAR can never clash at app build time (App Inventor de-duplicates
# AARs by package name). Each entry is a Maven coordinate WITHOUT the
# version (group:artifact), or a file name for a local AAR in deps/.
# A repackaged AAR ships as <your-package>.repacked.<file>.aar.
# repackage_aars:
#   - 'androidx.appcompat:appcompat'

# Packages whose classes keep their original names inside a repackaged
# AAR, because native code finds them by name (JNI). Keep as few as
# possible — kept classes can still clash.
# original_names:
#   - 'androidx.datastore.core'

# Compile-time dependencies [Remote and Local]. Available at build time,
# but NOT bundled into the final AIX.
# compile_time:
#   - 'com.example:foo-bar:1.2.3'

# Libraries declared as provided are not included in the final AIX.
# Useful for libraries already bundled with App Inventor.
# provided_dependencies:
#   - 'com.example:foo-bar:1.2.3'

# Dependencies to skip during resolve [Remote only]. An entry is
# "group:artifact" (every version) or a bare "group" — the Gradle
# resolver (the default) has no version dimension in its exclude
# rules, so a versioned or classifier entry ("group:artifact:1.2.3")
# fails the sync loudly. Version-scoped excludes need
# resolver: maven.
# excludes:
#   - 'com.example:foo-bar'

# ---------------------------------------------------------------------------
# Libraries and assets
# ---------------------------------------------------------------------------

# Extension assets (must be present inside the "assets" directory).
# assets:
#   - 'data.json'

# Custom XML files to bundle with the app: each entry is a path
# relative to the project directory (e.g. 'xml/my_layout.xml'),
# and it doubles as the Android resource path — the directory must
# be one of layout, values, drawable, mipmap, xml, color, menu,
# animator, anim (with an optional qualifier such as values-v21),
# and the file name must start with a lowercase letter. The file
# must exist and be well-formed XML, or the build fails. At
# app-build time App Inventor writes each file's contents to
# res/<path> (the same mechanism as MIT's @UsesXmls annotation).
# xmls:
#   - 'xml/my_layout.xml'

# Android resource files: put them in a res/ directory at the
# project root (res/layout/main.xml, res/values/strings.xml, ...).
# XML files are embedded in component_build_infos.json and become
# the app's res/<path> at app-build time (the same mechanism as
# xmls: above — a file listed in both places fails the build).
# Non-XML files ship in the .aix at <package>/res/<path> for
# reference only: MIT's build server has no way to merge non-XML
# extension resources into the app.

# App-level assets: files that land in the app's APK assets under
# the extension's package (assets/<package>/<basename>). Each
# entry is a path relative to the project directory; the staged
# name is the file's base name, so two entries with the same base
# name — or a base name already provided by assets: above — fail
# the build. MIT has no way for an extension to add a top-level
# assets/<name> file; this is the closest real destination.
# app_assets:
#   - 'app_assets/logo.png'
` + ktPart + xtPart
}

// expandConfigYmlAll turns the starter aixfy.yml into the full key
// set with defaults (create --all, gap 24).
//
// What --all is: Fast's wiki documents `-all` as writing all
// attributes into fast.yml, but the page failed to load and no topic
// post mentions it — the exact key set is UNVERIFIED for Fast. So
// this is aixfy's own interpretation, fixed from aixfy's own Config
// struct: every supported key, live with its default where a default
// value is meaningful, and the starter template's commented examples
// flipped to live lines. A project created with --all builds
// identically to one created without it — the live values ARE the
// defaults the build uses when the key is absent.
//
// Deliberately NOT written live: name/package/language/authors/
// homepage (parsed for compatibility, never read by the build —
// writing them would suggest they work); java_version (only 11, 17
// or 21 are valid values, so omitting it IS the 1.8 default);
// native: (off when absent; any live value changes what ships —
// shown commented as an example instead); the kotlin: map form
// (kotlin_version above is the form this template uses).
func expandConfigYmlAll(yml string, enableKt bool, enableXtend bool) string {
	// Single commented lines flipped to live lines with the default.
	scalar := map[string]string{
		"# license: 'LICENSE.txt'":                          "license: ''",
		"# compile_sdk: 36":                                 "compile_sdk: 0  # 0 = the bundled android.jar",
		"# target_platform: appinventor":                    "target_platform: appinventor",
		"# collect_rules: true":                             "collect_rules: true",
		"# desugar: false":                                  "desugar: false",
		"# desugar_sources: false":                          "desugar_sources: false",
		"# desugar_deps: false":                             "desugar_deps: false",
		"# optimize_aars: false":                            "optimize_aars: false",
		"# shadow_blocks: false":                            "shadow_blocks: false",
		"# resolver: gradle":                                "resolver: gradle",
		"# java_home: '/usr/lib/jvm/java-17-openjdk-amd64'": "java_home: ''",
	}
	if !enableKt {
		// The starter comments desugar_dex out for Java (its code
		// default is false); --all writes the default live. For
		// Kotlin it is already live (true) in the starter.
		scalar["#desugar_dex: true"] = "desugar_dex: false"
	}
	// Commented list/map keys flipped to live empty values; the
	// commented example items after the key line are dropped.
	lists := map[string]string{
		"# dependencies:":          "dependencies: []",
		"# shared_deps:":           "shared_deps: []",
		"# repositories:":          "repositories: []",
		"# relocate:":              "relocate: []",
		"# repackage_aars:":        "repackage_aars: []",
		"# original_names:":        "original_names: []",
		"# compile_time:":          "compile_time: []",
		"# provided_dependencies:": "provided_dependencies: []",
		"# excludes:":              "excludes: []",
		"# assets:":                "assets: []",
		"# xmls:":                  "xmls: []",
		"# app_assets:":            "app_assets: []",
		"# default_args:":          "default_args: {}",
	}

	lines := strings.Split(yml, "\n")
	// Keys already live in the starter (e.g. compile_time with the
	// Kotlin stdlib): never flip a commented duplicate of one —
	// that would write the key twice and the file would not parse.
	liveKeys := make(map[string]bool)
	for _, line := range lines {
		if i := strings.Index(line, ":"); i > 0 && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "-") {
			liveKeys[line[:i]] = true
		}
	}
	var out []string
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		if line == "# aixfy.yml — AIXFY extension project configuration." {
			out = append(out, "# aixfy.yml — AIXFY extension project configuration (generated with --all: every supported key, live with its default).")
			continue
		}
		if live, ok := scalar[line]; ok {
			if liveKeys[commentedKey(line)] {
				out = append(out, line)
				continue
			}
			out = append(out, live)
			continue
		}
		if live, ok := lists[line]; ok {
			if liveKeys[commentedKey(line)] {
				out = append(out, line)
				continue
			}
			out = append(out, live)
			// Drop the commented example that followed the key:
			// list items ("#   - '...'") and, for default_args,
			// nested map entries ("#   Name.Method:" /
			// "#     key: value"). The first line that is not one
			// of those is prose or the next key — keep it.
			for i+1 < len(lines) && isCommentedExampleLine(lines[i+1]) {
				i++
			}
			continue
		}
		out = append(out, line)
	}
	// With Xtend on, the starter already writes `xtend: true` live
	// above, so the extras' `xtend: false` must not land as well —
	// a duplicate key would make the file unparseable. (Kotlin has
	// no such clash: the extras carry no kotlin key.)
	extras := allExtrasYml
	if enableXtend {
		extras = strings.Replace(extras, "xtend: false\n", "", 1)
	}
	return strings.Join(out, "\n") + extras
}

// commentedKey returns the key name of a commented key line
// ("# dependencies:" -> "dependencies").
func commentedKey(line string) string {
	rest := strings.TrimPrefix(line, "#")
	rest = strings.TrimPrefix(rest, " ")
	if i := strings.Index(rest, ":"); i > 0 {
		return rest[:i]
	}
	return ""
}

// isCommentedExampleLine reports whether a commented line is part
// of a commented example under a key — a list item ("#   - '...'")
// or a nested map entry ("#   Name.Method:", "#     key: value") —
// as opposed to prose, which uses a single space after '#'.
func isCommentedExampleLine(line string) bool {
	if strings.HasPrefix(line, "#   - ") || strings.HasPrefix(line, "#     ") {
		return true
	}
	if !strings.HasPrefix(line, "#   ") {
		return false
	}
	return strings.Contains(strings.TrimPrefix(line, "#   "), ":")
}

const allExtrasYml = `
# ---------------------------------------------------------------------------
# Everything else (--all)
# ---------------------------------------------------------------------------
#
# Keys the starter template never mentions, written live here with their
# defaults. Left out on purpose: name/package/language/authors/homepage
# (parsed for compatibility, never read by the build), java_version
# (only 11, 17 or 21 are valid values — omitting it IS the 1.8
# default), and the kotlin: map form (kotlin_version above is the form
# this template uses). native: stays commented: it is off when absent,
# and any live value changes what ships.
obfuscate_strings: false
desugar_jdk_libs: false
xtend: false
components: []
override: []
# native:
#   jni_libs:
#     - 'jni/arm64-v8a/libfoo.so'
#   target_abis:
#     - 'arm64-v8a'
#   strip: true
`

func selectComment(b bool) string {
	if b {
		return "#"
	}
	return ""
}

func readmeMd(name string) string {
	return `# ` + name + `

An App Inventor 2 extension created using AIXFY.
`
}

const dotGitignore = `/out
/.AIXFY
/.nomedia
`

// intellijJavaLevel resolves the Java level for generated IntelliJ
// files (A-IMP-4): the project's configured java_version when there
// is one (cfg.JavaRelease(): 8 when unset — the build default —
// else 11/17/21), else the detected JDK major, else 8.
func intellijJavaLevel(cfg *config.Config, fs *services.FileService) int {
	if cfg != nil {
		return cfg.JavaRelease()
	}
	if fs != nil {
		if home, err := fs.JavaHomeDir(); err == nil {
			if major, err := jdkMajorVersion(home); err == nil && major >= 8 {
				return major
			}
		}
	}
	return 8
}

func ijMiscXml(level int) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectRootManager" version="2" languageLevel="` + utils.IntelliJLanguageLevel(level) + `" project-jdk-name="` + strconv.Itoa(level) + `" project-jdk-type="JavaSDK">
        <output url="file://$PROJECT_DIR$/classes" />
    </component>
</project>
`
}

const ijLocalDepsXml = `<component name="libraryTable">
    <library name="local-deps">
        <CLASSES>
            <root url="file://$PROJECT_DIR$/deps" />
        </CLASSES>
        <JAVADOC />
        <SOURCES />
        <jarDirectory url="file://$PROJECT_DIR$/deps" recursive="false" />
    </library>
</component>
`

// kotlinCreateConfig is the minimal config a fresh Kotlin project gets:
// Kotlin on, at the default compiler version. It carries no stdlib
// entry: the template no longer declares the stdlib under
// `dependencies:` (item 8 — the build bundles it instead), and the
// stdlib for the editor files resolves from the Kotlin runtime jars
// instead (see the KotlinRuntimeJars fallback in the create flow).
func kotlinCreateConfig() *config.Config {
	return &config.Config{
		Kotlin: config.KotlinConfig{
			Enabled:         true,
			CompilerVersion: utils.DefaultKtVersion,
		},
	}
}

func ijProvidedDepsXml(classesJars []string, sourcesJars []string) string {
	var classes []string
	for _, c := range classesJars {
		classes = append(classes, `            <root url="jar://`+xmlEscape(c)+`!/"/>`)
	}
	var sources []string
	for _, s := range sourcesJars {
		sources = append(sources, `            <root url="jar://`+xmlEscape(s)+`!/"/>`)
	}

	return `<component name="libraryTable">
    <library name="provided-deps">
        <CLASSES>
` + strings.Join(classes, "\n") + `
        </CLASSES>
        <SOURCES>
` + strings.Join(sources, "\n") + `
        </SOURCES>
        <JAVADOC />
    </library>
</component>
`
}

func ijImlXml(libs []string, kotlin bool, level int) string {
	var entries []string
	for _, l := range libs {
		entries = append(entries, `        <orderEntry type="library" name="`+xmlEscape(l)+`" level="project" />`)
	}

	// Kotlin projects get the standard Kotlin facet; Java projects do not.
	facet := ""
	if kotlin {
		facet = `
    <component name="FacetManager">
        <facet type="kotlin-language" name="Kotlin">
            <configuration version="5" platform="` + utils.IntelliJJvmPlatform(level) + `" useProjectSettings="false">
                <compilerSettings />
                <compilerArguments />
            </configuration>
        </facet>
    </component>`
	}

	return `<?xml version="1.0" encoding="UTF-8"?>
<module type="JAVA_MODULE" version="4">
    <component name="NewModuleRootManager" inherit-compiler-output="true">
        <exclude-output />
        <content url="file://$MODULE_DIR$">
            <sourceFolder url="file://$MODULE_DIR$/src" isTestSource="false" />
        </content>
        <orderEntry type="inheritedJdk" />
        <orderEntry type="sourceFolder" forTests="false" />
` + strings.Join(entries, "\n") + `
    </component>` + facet + `
</module>
`
}

func ijModulesXml(name string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectModuleManager">
        <modules>
            <module fileurl="file://$PROJECT_DIR$/.idea/` + name + `.iml" filepath="$PROJECT_DIR$/.idea/` + name + `.iml" />
        </modules>
    </component>
</project>
`
}

func dotProject(name string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<projectDescription>
    <name>` + name + `</name>
    <comment></comment>
    <projects></projects>
    <buildSpec>
        <buildCommand>
            <name>org.eclipse.jdt.core.javabuilder</name>
            <arguments></arguments>
        </buildCommand>
    </buildSpec>
    <natures>
        <nature>org.eclipse.jdt.core.javanature</nature>
    </natures>
</projectDescription>
`
}

// dotClasspath renders the Eclipse .classpath. sources maps a binary jar
// to its -sources jar: a sources jar is attached as a sourcepath
// attribute on its binary entry, never as an entry of its own.
// Duplicate jar paths are emitted once (seen-map, like
// buildCompileClasspath).
func dotClasspath(classesJars []string, sources map[string]string) string {
	var entries []string
	seen := make(map[string]bool)
	for _, c := range classesJars {
		if seen[c] {
			continue
		}
		seen[c] = true
		if s, ok := sources[c]; ok && s != "" {
			entries = append(entries, `    <classpathentry kind="lib" path="`+xmlEscape(c)+`" sourcepath="`+xmlEscape(s)+`"/>`)
		} else {
			entries = append(entries, `    <classpathentry kind="lib" path="`+xmlEscape(c)+`"/>`)
		}
	}

	return `<?xml version="1.0" encoding="UTF-8"?>
<classpath>
    <classpathentry kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"/>
    <classpathentry kind="src" path="src/" />
	  <classpathentry kind="output" path=".AIXFY/build/classes"/>
` + strings.Join(entries, "\n") + `
</classpath>
`
}
