package utils

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// CopyFile copies a file from src to dst.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// Ensure the parent directory exists
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	if err != nil {
		return err
	}
	return out.Sync()
}

// CopyDir copies a directory recursively.
func CopyDir(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dst, srcInfo.Mode()); err != nil {
		return err
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		if entry.IsDir() {
			// Skip self-referential or backup directories to avoid infinite loop
			if entry.Name() == "Rush-LegacySource" || entry.Name() == "Fast-LegacySource" || entry.Name() == "LegacySource" || entry.Name() == "RushBackup" || entry.Name() == "FastBackup" || entry.Name() == "LegacyBackup" || entry.Name() == ".git" {
				continue
			}
			if err := CopyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			if err := CopyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}
	return nil
}

// Helper to check if string contains case-insensitive substring
func ContainsIgnoreCase(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

// toParamCase formats a name into parameter case (hyphenated lowercase)
func ToParamCase(s string) string {
	var words []string
	var current strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '-' || c == '_' || c == ' ' {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
			continue
		}
		if i > 0 && c >= 'A' && c <= 'Z' && !(s[i-1] >= 'A' && s[i-1] <= 'Z') {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
		}
		current.WriteByte(c)
	}
	if current.Len() > 0 {
		words = append(words, current.String())
	}
	for i := range words {
		words[i] = strings.ToLower(words[i])
	}
	return strings.Join(words, "-")
}

// TitleCase uppercases the first letter of s (replaces the deprecated
// strings.Title, which also mishandles non-ASCII input).
func TitleCase(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// relativizeForProject returns path as a project-relative
// forward-slash path when it lives inside projectDir, absolute
// otherwise — the same rule the editor files in pkg/commands use.
func relativizeForProject(projectDir, path string) string {
	abs := path
	if a, err := filepath.Abs(path); err == nil {
		abs = a
	}
	projAbs := projectDir
	if a, err := filepath.Abs(projectDir); err == nil {
		projAbs = a
	}
	if rel, err := filepath.Rel(projAbs, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(abs)
}

// yamlQuote renders one scalar as YAML, quoting it when it contains
// characters that would break a plain scalar (`:`, `#`, quotes...).
func yamlQuote(v string) string {
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%q", v)
	}
	return strings.TrimSpace(string(b))
}

// backupIfExists copies an existing file to <path>.pre-aixfy.bak before
// it is overwritten, so an in-place migration never silently destroys
// a hand-written README.md, .gitignore or editor file. No-op when the
// file does not exist yet (fresh destination).
func backupIfExists(path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	bak := path + ".pre-aixfy.bak"
	if _, err := os.Stat(bak); err == nil {
		return // keep the first backup; do not overwrite it
	}
	if data, err := os.ReadFile(path); err == nil {
		_ = os.WriteFile(bak, data, 0644)
	}
}

// writeScaffoldFile backs up an existing file, then writes content.
func writeScaffoldFile(path string, content []byte) error {
	backupIfExists(path)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0644)
}

// ScaffoldConfigs creates standard project files (aixfy.yml, .gitignore, README.md, IntelliJ IDEA & Eclipse configurations)
func ScaffoldConfigs(projectDir string, name string, authors []string, version string, minSdk int, isKotlin bool, deps []string, providedDeps []string, providedJars []string, providedSources []string, proguard *bool, repositories []string, assets []string, xmls []string, kotlinVersion string) error {
	paramName := ToParamCase(name)

	// 1. .gitignore
	dotGitignore := "/out\n/.AIXFY\n"
	if err := writeScaffoldFile(filepath.Join(projectDir, ".gitignore"), []byte(dotGitignore)); err != nil {
		return err
	}

	// 2. README.md
	readmeMd := fmt.Sprintf("# %s\n\nAn App Inventor 2 extension migrated using AIXFY.\n", name)
	if err := writeScaffoldFile(filepath.Join(projectDir, "README.md"), []byte(readmeMd)); err != nil {
		return err
	}

	// 3. aixfy.yml — every interpolated string is YAML-quoted, so an
	// author like `John: Doe` or a dep containing `#` cannot break
	// the file.
	depHeader := "dependencies:"
	var depLines []string
	if len(deps) > 0 {
		for _, dep := range deps {
			depLines = append(depLines, fmt.Sprintf("- %s", yamlQuote(dep)))
		}
	} else {
		depHeader = "#dependencies:"
		depLines = append(depLines, "#- example.jar")
	}

	provHeader := "provided_dependencies:"
	var provLines []string
	if len(providedDeps) > 0 {
		for _, dep := range providedDeps {
			provLines = append(provLines, fmt.Sprintf("- %s", yamlQuote(dep)))
		}
	} else {
		provHeader = "#provided_dependencies:"
		provLines = append(provLines, "#- com.example:foo-bar:1.2.3")
	}

	var authorLines []string
	for _, a := range authors {
		if strings.TrimSpace(a) == "" {
			continue
		}
		authorLines = append(authorLines, fmt.Sprintf("  - %s", yamlQuote(a)))
	}
	if len(authorLines) == 0 {
		authorLines = append(authorLines, "  - migrated")
	}

	ktVer := kotlinVersion
	if ktVer == "" {
		ktVer = DefaultKtVersion
	}
	ktPart := ""
	if isKotlin {
		ktPart = fmt.Sprintf("\nkotlin:\n  compiler_version: %s\n", yamlQuote(ktVer))
		if len(deps) == 0 || (len(deps) == 1 && deps[0] == "#- example.jar") {
			depLines = []string{fmt.Sprintf("- org.jetbrains.kotlin:kotlin-stdlib:%s", ktVer)}
			depHeader = "dependencies:"
		}
	}

	// proguard defaults to FALSE when nil, like `aixfy create`
	// (the old default of true shrank migrated extensions that the
	// author never asked to shrink).
	proguardVal := false
	if proguard != nil {
		proguardVal = *proguard
	}

	var extraLines []string
	if len(repositories) > 0 {
		extraLines = append(extraLines, "repositories:")
		for _, r := range repositories {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(r)))
		}
	}
	if len(assets) > 0 {
		extraLines = append(extraLines, "assets:")
		for _, a := range assets {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(a)))
		}
	}
	if len(xmls) > 0 {
		extraLines = append(extraLines, "xmls:")
		for _, x := range xmls {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(x)))
		}
	}
	extra := ""
	if len(extraLines) > 0 {
		extra = strings.Join(extraLines, "\n") + "\n"
	}

	aixfyYml := fmt.Sprintf(`version: %s
min_sdk: %d
desugar: true
proguard: %t
deannonate: false
authors:
%s
%s
%s
%s
%s
%s
%s`, yamlQuote(version), minSdk, proguardVal, strings.Join(authorLines, "\n"), depHeader, strings.Join(depLines, "\n"), provHeader, strings.Join(provLines, "\n"), extra, ktPart)

	if err := writeScaffoldFile(filepath.Join(projectDir, "aixfy.yml"), []byte(aixfyYml)); err != nil {
		return err
	}

	// 4. IntelliJ IDEA files
	ideaDir := filepath.Join(projectDir, ".idea")
	if err := os.MkdirAll(filepath.Join(ideaDir, "libraries"), 0755); err != nil {
		return err
	}

	ijMiscXml := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectRootManager" version="2" languageLevel="JDK_8" project-jdk-name="8" project-jdk-type="JavaSDK">
        <output url="file://$PROJECT_DIR$/classes" />
    </component>
</project>
`
	if err := writeScaffoldFile(filepath.Join(ideaDir, "misc.xml"), []byte(ijMiscXml)); err != nil {
		return err
	}

	ijLocalDepsXml := `<component name="libraryTable">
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
	if err := writeScaffoldFile(filepath.Join(ideaDir, "libraries", "local-deps.xml"), []byte(ijLocalDepsXml)); err != nil {
		return err
	}

	var classes []string
	for _, c := range providedJars {
		classes = append(classes, `            <root url="jar://`+filepath.ToSlash(c)+`!/"/>`)
	}
	var sources []string
	for _, s := range providedSources {
		sources = append(sources, `            <root url="jar://`+filepath.ToSlash(s)+`!/"/>`)
	}

	ijProvidedDepsXml := fmt.Sprintf(`<component name="libraryTable">
    <library name="provided-deps">
        <CLASSES>
%s
        </CLASSES>
        <SOURCES>
%s
        </SOURCES>
        <JAVADOC />
    </library>
</component>
`, strings.Join(classes, "\n"), strings.Join(sources, "\n"))

	if err := writeScaffoldFile(filepath.Join(ideaDir, "libraries", "provided-deps.xml"), []byte(ijProvidedDepsXml)); err != nil {
		return err
	}

	ijImlXml := `<?xml version="1.0" encoding="UTF-8"?>
<module type="JAVA_MODULE" version="4">
    <component name="NewModuleRootManager" inherit-compiler-output="true">
        <exclude-output />
        <content url="file://$MODULE_DIR$">
            <sourceFolder url="file://$MODULE_DIR$/src" isTestSource="false" />
        </content>
        <orderEntry type="inheritedJdk" />
        <orderEntry type="sourceFolder" forTests="false" />
        <orderEntry type="library" name="provided-deps" level="project" />
        <orderEntry type="library" name="local-deps" level="project" />
    </component>`
	if isKotlin {
		ijImlXml += `
    <component name="FacetManager">
        <facet type="kotlin-language" name="Kotlin">
            <configuration version="5" platform="JVM 1.8" useProjectSettings="false">
                <compilerSettings />
                <compilerArguments />
            </configuration>
        </facet>
    </component>`
	}
	ijImlXml += `
</module>
`
	if err := writeScaffoldFile(filepath.Join(ideaDir, paramName+".iml"), []byte(ijImlXml)); err != nil {
		return err
	}

	ijModulesXml := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectModuleManager">
        <modules>
            <module fileurl="file://$PROJECT_DIR$/.idea/%s.iml" filepath="$PROJECT_DIR$/.idea/%s.iml" />
        </modules>
    </component>
</project>
`, paramName, paramName)
	if err := writeScaffoldFile(filepath.Join(ideaDir, "modules.xml"), []byte(ijModulesXml)); err != nil {
		return err
	}

	// 5. Eclipse files
	dotProject := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<projectDescription>
    <name>%s</name>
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
`, paramName)
	if err := writeScaffoldFile(filepath.Join(projectDir, ".project"), []byte(dotProject)); err != nil {
		return err
	}

	// .classpath lib entries are project-relative by format (same as
	// create.go's dotClasspath): jars inside the project stay
	// relative, outside ones absolute. Sources jars attach as a
	// sourcepath attribute on their binary entry, never as entries of
	// their own. The binary for a sources jar is found by stripping
	// "-sources" from its file name.
	sourcesByBinary := make(map[string]string)
	for _, s := range providedSources {
		bin := strings.TrimSuffix(s, ".jar")
		bin = strings.TrimSuffix(bin, "-sources") + ".jar"
		sourcesByBinary[filepath.Base(bin)] = s
	}
	var classpathentry []string
	seenClasspath := make(map[string]bool)
	for _, c := range providedJars {
		rel := relativizeForProject(projectDir, c)
		if seenClasspath[rel] {
			continue
		}
		seenClasspath[rel] = true
		if s, ok := sourcesByBinary[filepath.Base(c)]; ok && s != "" {
			classpathentry = append(classpathentry, `    <classpathentry kind="lib" path="`+rel+`" sourcepath="`+relativizeForProject(projectDir, s)+`"/>`)
		} else {
			classpathentry = append(classpathentry, `    <classpathentry kind="lib" path="`+rel+`"/>`)
		}
	}
	dotClasspath := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<classpath>
    <classpathentry kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"/>
    <classpathentry kind="src" path="src/" />
	<classpathentry kind="output" path=".AIXFY/bin"/>
%s
</classpath>
`, strings.Join(classpathentry, "\n"))
	if err := writeScaffoldFile(filepath.Join(projectDir, ".classpath"), []byte(dotClasspath)); err != nil {
		return err
	}

	return nil
}
