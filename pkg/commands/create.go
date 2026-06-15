package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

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

func (c *CreateCommand) Run(name string, orgName string, lang string, editor int) int {
	projectDir := filepath.Join(c.fs.Cwd, name)

	// Check if project directory already exists and is not empty
	if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
		entries, err := os.ReadDir(projectDir)
		if err == nil && len(entries) > 0 {
			c.lgr.Err(fmt.Sprintf("Cannot create %s because it already exists and is not empty.", projectDir))
			return 1
		}
	}

	camelCasedName := toCamelCase(name)
	pascalCasedName := toPascalCase(name)

	// Append extension name to orgName if not ending with it
	parts := strings.Split(orgName, ".")
	lastPart := parts[len(parts)-1]
	if !strings.EqualFold(lastPart, camelCasedName) {
		orgName = strings.ToLower(orgName) + "." + strings.ToLower(camelCasedName)
	}

	c.lgr.StartTask("Getting things ready")

	extPath := filepath.Join(projectDir, "src")
	for _, p := range strings.Split(orgName, ".") {
		extPath = filepath.Join(extPath, p)
	}
	ideaDir := filepath.Join(projectDir, ".idea")

	// Get provided deps for IDE configuration
	artifacts, err := c.lib.ProvidedDependencies(nil)
	var providedDepJars []string
	var providedDepSources []string
	if err == nil {
		for _, art := range artifacts {
			jar, err := art.ClassesJar()
			if err == nil {
				providedDepJars = append(providedDepJars, jar)
			}
			if art.SourcesJar != "" {
				providedDepSources = append(providedDepSources, art.SourcesJar)
			}
		}
	}
	procJar, errProc := c.lib.ProcessorJar()
	if errProc == nil && procJar != "" {
		providedDepJars = append(providedDepJars, procJar)
	}

	filesToCreate := make(map[string]string)

	if strings.ToLower(lang) == "java" {
		filesToCreate[filepath.Join(extPath, pascalCasedName+".java")] = getExtensionTempJava(pascalCasedName, orgName)
	} else {
		filesToCreate[filepath.Join(extPath, pascalCasedName+".kt")] = getExtensionTempKt(pascalCasedName, orgName)
	}

	filesToCreate[filepath.Join(projectDir, "src", "AndroidManifest.xml")] = androidManifestXml(orgName)
	filesToCreate[filepath.Join(projectDir, "src", "proguard-rules.pro")] = pgRules(orgName)
	filesToCreate[filepath.Join(projectDir, "aixfy.yml")] = configYml(strings.ToLower(lang) == "kotlin")
	filesToCreate[filepath.Join(projectDir, "README.md")] = readmeMd(pascalCasedName)
	filesToCreate[filepath.Join(projectDir, ".gitignore")] = dotGitignore
	filesToCreate[filepath.Join(projectDir, "deps", ".placeholder")] = "This directory stores your extension's local dependencies."

	// IntelliJ IDEA files
	if editor == 0 || editor == 2 {
		paramName := toParamCase(name)
		filesToCreate[filepath.Join(ideaDir, "misc.xml")] = ijMiscXml
		filesToCreate[filepath.Join(ideaDir, "libraries", "local-deps.xml")] = ijLocalDepsXml
		filesToCreate[filepath.Join(ideaDir, "libraries", "provided-deps.xml")] = ijProvidedDepsXml(providedDepJars, providedDepSources)
		filesToCreate[filepath.Join(ideaDir, paramName+".iml")] = ijImlXml([]string{"provided-deps", "local-deps"})
		filesToCreate[filepath.Join(ideaDir, "modules.xml")] = ijModulesXml(paramName)
	}

	// Eclipse files
	if editor == 1 || editor == 2 {
		paramName := toParamCase(name)
		filesToCreate[filepath.Join(projectDir, ".project")] = dotProject(paramName)
		filesToCreate[filepath.Join(projectDir, ".classpath")] = dotClasspath(providedDepJars, []string{})
	}

	// Write files
	for path, content := range filesToCreate {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to create folder %s: %v", filepath.Dir(path), err))
			return 1
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to write file %s: %v", path, err))
			return 1
		}
	}

	// Copy icon.png
	os.MkdirAll(filepath.Join(projectDir, "assets"), 0755)
	srcIcon := filepath.Join(c.fs.AIXFYHomeDir, "icon.png")
	destIcon := filepath.Join(projectDir, "assets", "icon.png")
	if err := copyFile(srcIcon, destIcon); err != nil {
		c.lgr.Warn(fmt.Sprintf("Could not copy default icon.png: %v", err))
	}

	c.lgr.StopTask(true)

	// Print success info
	relDir, _ := filepath.Rel(c.fs.Cwd, projectDir)
	fmt.Println()
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  🎉        %s\n", color.New(color.FgGreen, color.Bold).Sprint("EXTENSION GENERATED SUCCESSFULLY!"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  📁 Directory: %s\n\n", color.BlueString(relDir))
	fmt.Println("  👉 Next steps:")
	fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	fmt.Printf("    2. Run %s to compile your starter extension!\n", color.YellowString("aixfy build"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Println()

	return 0
}

func toCamelCase(s string) string {
	parts := splitWords(s)
	for i := range parts {
		if i > 0 {
			parts[i] = strings.Title(strings.ToLower(parts[i]))
		} else {
			parts[i] = strings.ToLower(parts[i])
		}
	}
	return strings.Join(parts, "")
}

func toPascalCase(s string) string {
	parts := splitWords(s)
	for i := range parts {
		parts[i] = strings.Title(strings.ToLower(parts[i]))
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

func splitWords(s string) []string {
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
		if i > 0 && unicode.IsUpper(rune(c)) && !unicode.IsUpper(rune(s[i-1])) {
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
	return words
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
        return listOfInts.sumOf {
            it.toString().toIntOrNull() ?: 0
        }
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
	return `# Prevents extension classes (annotated with @DesignerComponent) from being removed, renamed or repackged.
-keep @com.google.appinventor.components.annotations.DesignerComponent public class * {
  public *;
}

# Prevents helper classes from being removed, renamed or repackaged
-keepnames class * implements com.google.appinventor.components.common.OptionList {
  *;
}

# ProGuard sometimes (randomly) renames references to the following classes in 
# the extensions, this rule prevents that from happening. Keep this rule even
# if you don't use these classes in your extension.
-keeppackagenames gnu.kawa**, gnu.expr**

# Repackages all the optimized classes into ` + org + `.repackaged package in resulting
# AIX. Repackaging is necessary to avoid clashes with the other extensions that
# might be using same libraries as you.
-repackageclasses ` + org + `.repacked
`
}

func configYml(enableKt bool) string {
	ktPart := ""
	depPart := ""
	if enableKt {
		ktPart = `
# Kotlin specific configuration.
kotlin:
  compiler_version: '` + utils.DefaultKtVersion + `'
`
		depPart = `dependencies:
- ` + services.KotlinGroupId + `:kotlin-stdlib:` + utils.DefaultKtVersion
	} else {
		depPart = `#dependencies:
#- example.jar                 # Local JAR or AAR file stored in "deps" directory
#- com.example:foo-bar:1.2.3   # Coordinate of some remote Maven artifact`
	}

	return `# This is the version name of your extension. You should update it everytime you
# publish a new version of your extension.
version: '1.0.0'

# The minimum Android SDK level your extension supports. Minimum SDK defined in
# AndroidManifest.xml is ignored, you should always define it here.
min_sdk: 7

# Desuagring allows you to use Java 8 language features in your extension. You 
# also need to enable desugaring if any of your dependencies use Java 8 language
# features.
` + selectComment(!enableKt) + `desugar: true

# If enabled, extension will be optimized using ProGuard.
proguard: true
` + ktPart + `
# External libraries your extension depends on. These can be local JARs / AARs
# stored in the "deps" directory or coordinates of remote Maven artifacts in
# <groupId>:<artifactId>:<version> format. 
` + depPart + `

# Default Maven repositories includes Maven Central, Google Maven, JitPack and 
# JCenter. If the library you want to use is not available in these repositories,
# you can add additional repositories by specifying their URLs here.
#repositories:
#- https://jitpack.io

# Assets that your extension needs. Every asset file must be stored in the assets
# directory as well as declared here. Assets can be of any type.
#assets:
#- data.json

# Homepage of your extension. This may be the announcement thread on community 
# forums or a link to your GitHub repository.
#homepage: https://github.com/RiadDeveloper/aixfy-cli

# Path to the license file of your extension. This should be a path to a local
# file or link to something hosted online.
#license: LICENSE.txt

# Similar to dependencies, except libraries defined as provided are not included
# in the final AIX. This is useful when you want to use a library in your
# extension but don't want to include it in the final AIX because it's already
# included in the App Inventor.
#provided_dependencies:
#- com.example:foo-bar:1.2.3
`
}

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
`

const ijMiscXml = `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectRootManager" version="2" languageLevel="JDK_8" project-jdk-name="8" project-jdk-type="JavaSDK">
        <output url="file://$PROJECT_DIR$/classes" />
    </component>
</project>
`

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

func ijProvidedDepsXml(classesJars []string, sourcesJars []string) string {
	var classes []string
	for _, c := range classesJars {
		classes = append(classes, `            <root url="jar://`+c+`!/"/>`)
	}
	var sources []string
	for _, s := range sourcesJars {
		sources = append(sources, `            <root url="jar://`+s+`!/"/>`)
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

func ijImlXml(libs []string) string {
	var entries []string
	for _, l := range libs {
		entries = append(entries, `        <orderEntry type="library" name="`+l+`" level="project" />`)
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
    </component>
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

func dotClasspath(classesJars []string, sourcesJars []string) string {
	var classes []string
	for _, c := range classesJars {
		classes = append(classes, `    <classpathentry kind="lib" path="`+c+`"/>`)
	}
	var sources []string
	for _, s := range sourcesJars {
		sources = append(sources, `    <classpathentry kind="lib" path="`+s+`"/>`)
	}

	return `<?xml version="1.0" encoding="UTF-8"?>
<classpath>
    <classpathentry kind="src" path="src/" />
	  <classpathentry kind="output" path=".AIXFY/bin"/>
` + strings.Join(classes, "\n") + `
` + strings.Join(sources, "\n") + `
</classpath>
`
}
