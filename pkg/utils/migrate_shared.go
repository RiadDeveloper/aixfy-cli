package utils

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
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

// ScaffoldConfigs creates standard project files (aixfy.yml, .gitignore, README.md, IntelliJ IDEA & Eclipse configurations)
func ScaffoldConfigs(projectDir string, name string, authors []string, version string, minSdk int, isKotlin bool, deps []string, providedDeps []string, providedJars []string, providedSources []string, proguard *bool) error {
	paramName := ToParamCase(name)

	// 1. .gitignore
	dotGitignore := "/out\n/.AIXFY\n"
	if err := os.WriteFile(filepath.Join(projectDir, ".gitignore"), []byte(dotGitignore), 0644); err != nil {
		return err
	}

	// 2. README.md
	readmeMd := fmt.Sprintf("# %s\n\nAn App Inventor 2 extension migrated using AIXFY.\n", name)
	if err := os.WriteFile(filepath.Join(projectDir, "README.md"), []byte(readmeMd), 0644); err != nil {
		return err
	}

	// 3. aixfy.yml
	depHeader := "dependencies:"
	var depLines []string
	if len(deps) > 0 {
		for _, dep := range deps {
			depLines = append(depLines, fmt.Sprintf("- %s", dep))
		}
	} else {
		depHeader = "#dependencies:"
		depLines = append(depLines, "#- example.jar")
	}

	provHeader := "provided_dependencies:"
	var provLines []string
	if len(providedDeps) > 0 {
		for _, dep := range providedDeps {
			provLines = append(provLines, fmt.Sprintf("- %s", dep))
		}
	} else {
		provHeader = "#provided_dependencies:"
		provLines = append(provLines, "#- com.example:foo-bar:1.2.3")
	}

	var authorLines []string
	for _, a := range authors {
		authorLines = append(authorLines, fmt.Sprintf("  - %s", a))
	}
	if len(authorLines) == 0 {
		authorLines = append(authorLines, "  - migrated")
	}

	ktPart := ""
	if isKotlin {
		ktPart = fmt.Sprintf("\nkotlin:\n  compiler_version: '%s'\n", DefaultKtVersion)
		if len(deps) == 0 || (len(deps) == 1 && deps[0] == "#- example.jar") {
			depLines = []string{fmt.Sprintf("- org.jetbrains.kotlin:kotlin-stdlib:%s", DefaultKtVersion)}
			depHeader = "dependencies:"
		}
	}

	proguardVal := true
	if proguard != nil {
		proguardVal = *proguard
	}

	aixfyYml := fmt.Sprintf(`version: '%s'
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
`, version, minSdk, proguardVal, strings.Join(authorLines, "\n"), depHeader, strings.Join(depLines, "\n"), provHeader, strings.Join(provLines, "\n"), ktPart)

	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(aixfyYml), 0644); err != nil {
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
	if err := os.WriteFile(filepath.Join(ideaDir, "misc.xml"), []byte(ijMiscXml), 0644); err != nil {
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
	if err := os.WriteFile(filepath.Join(ideaDir, "libraries", "local-deps.xml"), []byte(ijLocalDepsXml), 0644); err != nil {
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

	if err := os.WriteFile(filepath.Join(ideaDir, "libraries", "provided-deps.xml"), []byte(ijProvidedDepsXml), 0644); err != nil {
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
    </component>
</module>
`
	if err := os.WriteFile(filepath.Join(ideaDir, paramName+".iml"), []byte(ijImlXml), 0644); err != nil {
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
	if err := os.WriteFile(filepath.Join(ideaDir, "modules.xml"), []byte(ijModulesXml), 0644); err != nil {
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
	if err := os.WriteFile(filepath.Join(projectDir, ".project"), []byte(dotProject), 0644); err != nil {
		return err
	}

	var classpathentry []string
	for _, c := range providedJars {
		classpathentry = append(classpathentry, `    <classpathentry kind="lib" path="`+filepath.ToSlash(c)+`"/>`)
	}
	dotClasspath := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<classpath>
    <classpathentry kind="src" path="src/" />
	<classpathentry kind="output" path=".AIXFY/bin"/>
%s
</classpath>
`, strings.Join(classpathentry, "\n"))
	if err := os.WriteFile(filepath.Join(projectDir, ".classpath"), []byte(dotClasspath), 0644); err != nil {
		return err
	}

	return nil
}
