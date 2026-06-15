package utils

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ComponentMetadata represents the component structure in components.json
type ComponentMetadata struct {
	Name          string `json:"name"`
	IconName      string `json:"iconName"`
	HelpUrl       string `json:"helpUrl"`
	LicenseName   string `json:"licenseName"`
	VersionName   string `json:"versionName"`
	Version       int    `json:"version"`
	HelpString    string `json:"helpString"`
	AndroidMinSdk int    `json:"androidMinSdk"`
}

// ComponentBuildInfo represents the build info in component_build_infos.json
type ComponentBuildInfo struct {
	Type               string   `json:"type"`
	AndroidMinSdk      []string `json:"androidMinSdk"`
	Permissions        []string `json:"permissions"`
	Activities         []string `json:"activities"`
	BroadcastReceiver  []string `json:"broadcastReceiver"`
	BroadcastReceivers []string `json:"broadcastReceivers"`
	ContentProviders   []string `json:"contentProviders"`
	Metadata           []string `json:"metadata"`
	Services           []string `json:"services"`
	ActivityMetadata   []string `json:"activityMetadata"`
	Queries            []string `json:"queries"`
}

// Ant XML structures for build.xml parsing
type AntCopy struct {
	File   string `xml:"file,attr"`
	ToFile string `xml:"toFile,attr"`
}

type AntTarget struct {
	Name   string    `xml:"name,attr"`
	Copies []AntCopy `xml:"copy"`
}

type AntProject struct {
	Targets []AntTarget `xml:"target"`
}

// ReadAixMetadata extracts metadata from AIX ZIP
func ReadAixMetadata(aixPath string) ([]ComponentMetadata, []ComponentBuildInfo, error) {
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()

	if len(r.File) == 0 {
		return nil, nil, fmt.Errorf("empty aix zip file")
	}

	// Get root directory from the first entry
	firstParts := strings.Split(r.File[0].Name, "/")
	if len(firstParts) == 0 {
		return nil, nil, fmt.Errorf("invalid entry in aix zip")
	}
	rootDir := firstParts[0]

	var components []ComponentMetadata
	var buildInfos []ComponentBuildInfo

	for _, f := range r.File {
		if f.Name == rootDir+"/components.json" {
			rc, err := f.Open()
			if err != nil {
				return nil, nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, nil, err
			}
			if err := json.Unmarshal(data, &components); err != nil {
				return nil, nil, fmt.Errorf("failed to parse components.json: %v", err)
			}
		}

		if f.Name == rootDir+"/files/component_build_infos.json" {
			rc, err := f.Open()
			if err != nil {
				return nil, nil, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, nil, err
			}
			if err := json.Unmarshal(data, &buildInfos); err != nil {
				return nil, nil, fmt.Errorf("failed to parse component_build_infos.json: %v", err)
			}
		}
	}

	return components, buildInfos, nil
}

// ExtractAixAssets extracts assets/ and aiwebres/ from AIX to destination directory
func ExtractAixAssets(aixPath string, destAssetsDir string) error {
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return err
	}
	defer r.Close()

	firstParts := strings.Split(r.File[0].Name, "/")
	rootDir := firstParts[0]

	assetsPrefix := rootDir + "/assets/"
	aiwebresPrefix := rootDir + "/aiwebres/"

	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}

		var relPath string
		if strings.HasPrefix(f.Name, assetsPrefix) {
			relPath = f.Name[len(assetsPrefix):]
		} else if strings.HasPrefix(f.Name, aiwebresPrefix) {
			relPath = f.Name[len(aiwebresPrefix):]
		} else {
			continue
		}

		destPath := filepath.Join(destAssetsDir, relPath)
		if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
			return err
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}

		out, err := os.Create(destPath)
		if err != nil {
			rc.Close()
			return err
		}

		_, err = io.Copy(out, rc)
		rc.Close()
		out.Close()
		if err != nil {
			return err
		}
	}

	return nil
}

// GenerateAndroidManifest creates AndroidManifest.xml from build info
func GenerateAndroidManifest(buildInfos []ComponentBuildInfo, destProjectDir string) error {
	var sb strings.Builder
	sb.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	sb.WriteString("<manifest xmlns:android=\"http://schemas.android.com/apk/res/android\"\n")

	if len(buildInfos) == 0 {
		return fmt.Errorf("no component build info found")
	}
	firstType := buildInfos[0].Type
	lastDot := strings.LastIndex(firstType, ".")
	if lastDot == -1 {
		return fmt.Errorf("invalid build info component type: %s", firstType)
	}
	packageName := firstType[:lastDot]

	sb.WriteString("  package=\"")
	sb.WriteString(packageName)
	sb.WriteString("\">\n\n")

	isMulti := len(buildInfos) > 1

	for _, info := range buildInfos {
		componentName := info.Type[strings.LastIndex(info.Type, ".")+1:]
		if isMulti {
			sb.WriteString("  <component name=\"")
			sb.WriteString(componentName)
			sb.WriteString("\"> \n")
		}

		if isMulti {
			sb.WriteString("    <application>\n")
		} else {
			sb.WriteString("  <application>\n")
		}

		var tags []string
		tags = append(tags, info.Activities...)
		tags = append(tags, info.BroadcastReceiver...)
		tags = append(tags, info.BroadcastReceivers...)
		tags = append(tags, info.ContentProviders...)
		tags = append(tags, info.Metadata...)
		tags = append(tags, info.Services...)
		tags = append(tags, info.ActivityMetadata...)

		indent := "    "
		if isMulti {
			indent = "      "
		}

		if len(tags) == 0 {
			sb.WriteString(indent)
			sb.WriteString("<!-- You can use any manifest tag that goes inside the <application> tag -->\n")
			sb.WriteString(indent)
			sb.WriteString("<!-- <service android:name=\"com.example.MyService\"> ... </service> -->\n")
		} else {
			for _, tag := range tags {
				cleaned := strings.TrimSpace(tag)
				cleaned = strings.ReplaceAll(cleaned, "\n", "")
				cleaned = strings.ReplaceAll(cleaned, "\\", "")
				sb.WriteString(indent)
				sb.WriteString(cleaned)
				sb.WriteString("\n")
			}
		}

		if isMulti {
			sb.WriteString("    </application>\n\n")
		} else {
			sb.WriteString("  </application>\n\n")
		}

		if len(info.Permissions) == 0 {
			if isMulti {
				sb.WriteString("    <!-- <uses-permission android:name=\"android.permission.INTERNET\"/> -->\n")
			} else {
				sb.WriteString("  <!-- <uses-permission android:name=\"android.permission.INTERNET\"/> -->\n")
			}
		} else {
			for _, perm := range info.Permissions {
				if isMulti {
					sb.WriteString("    <uses-permission android:name=\"")
					sb.WriteString(perm)
					sb.WriteString("\"/>\n")
				} else {
					sb.WriteString("  <uses-permission android:name=\"")
					sb.WriteString(perm)
					sb.WriteString("\"/>\n")
				}
			}
			sb.WriteString("\n")
		}

		if len(info.Queries) == 0 {
			if isMulti {
				sb.WriteString("    <!-- <queries> ... </queries> -->\n")
			} else {
				sb.WriteString("  <!-- <queries> ... </queries> -->\n")
			}
		} else {
			if isMulti {
				sb.WriteString("    <queries>\n")
			} else {
				sb.WriteString("  <queries>\n")
			}
			for _, q := range info.Queries {
				cleaned := strings.TrimSpace(q)
				cleaned = strings.ReplaceAll(cleaned, "\\/", "")
				cleaned = strings.ReplaceAll(cleaned, "\n", "")
				cleaned = strings.ReplaceAll(cleaned, "\\", "")
				cleaned = strings.ReplaceAll(cleaned, "<intent / >", "<intent>")
				if isMulti {
					sb.WriteString("      ")
					sb.WriteString(cleaned)
					sb.WriteString("\n")
				} else {
					sb.WriteString("    ")
					sb.WriteString(cleaned)
					sb.WriteString("\n")
				}
			}
			if isMulti {
				sb.WriteString("    </queries>\n")
			} else {
				sb.WriteString("  </queries>\n")
			}
		}

		if isMulti {
			sb.WriteString("  </component>\n")
		}
	}

	sb.WriteString("</manifest>")

	manifestPath := filepath.Join(destProjectDir, "src", "AndroidManifest.xml")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		return err
	}
	return os.WriteFile(manifestPath, []byte(sb.String()), 0644)
}

// StripLegacyAnnotations removes legacy class annotations
func StripLegacyAnnotations(filePath string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	var newLines []string
	skipping := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if skipping && strings.Contains(trimmed, "public class") && strings.Contains(trimmed, "extends") && strings.Contains(trimmed, "AndroidNonvisibleComponent") {
			skipping = false
		}

		isLegacyImport := strings.HasPrefix(trimmed, "import") && (strings.Contains(trimmed, "com.google.appinventor.components.annotations.androidmanifest.") ||
			strings.Contains(trimmed, "com.google.appinventor.components.common.ComponentCategory") ||
			(strings.Contains(trimmed, "com.google.appinventor.components.annotations.") && (strings.Contains(trimmed, "PermissionConstraint") ||
				strings.Contains(trimmed, "SimpleBroadcastReceiver") ||
				strings.Contains(trimmed, "SimpleObject") ||
				strings.Contains(trimmed, "SimplePropertyCopier") ||
				strings.Contains(trimmed, "UsesActivities") ||
				strings.Contains(trimmed, "UsesActivityMetadata") ||
				strings.Contains(trimmed, "UsesApplicationMetadata") ||
				strings.Contains(trimmed, "UsesInfoMetaData") ||
				strings.Contains(trimmed, "UsesAssets") ||
				strings.Contains(trimmed, "UsesBroadcastReceivers") ||
				strings.Contains(trimmed, "UsesContentProviders") ||
				strings.Contains(trimmed, "UsesLibraries") ||
				strings.Contains(trimmed, "UsesNativeLibraries") ||
				strings.Contains(trimmed, "UsesPermissions") ||
				strings.Contains(trimmed, "UsesQueries") ||
				strings.Contains(trimmed, "UsesServices") ||
				strings.Contains(trimmed, "UsesCoreLibraryDesugaring") ||
				strings.Contains(trimmed, "UsesApplicationAttributes") ||
				strings.Contains(trimmed, "UsesFeatures") ||
				strings.Contains(trimmed, "package-info"))))

		isLegacyAnnotation := strings.HasPrefix(trimmed, "@") && (strings.HasPrefix(trimmed, "@DesignerComponent") ||
			strings.HasPrefix(trimmed, "@PermissionConstraint") ||
			strings.HasPrefix(trimmed, "@SimpleBroadcastReceiver") ||
			strings.HasPrefix(trimmed, "@SimpleObject") ||
			strings.HasPrefix(trimmed, "@SimplePropertyCopier") ||
			strings.HasPrefix(trimmed, "@UsesActivities") ||
			strings.HasPrefix(trimmed, "@UsesActivityMetadata") ||
			strings.HasPrefix(trimmed, "@UsesApplicationMetadata") ||
			strings.Contains(trimmed, "@UsesInfoMetaData") ||
			strings.HasPrefix(trimmed, "@UsesAssets") ||
			strings.HasPrefix(trimmed, "@UsesBroadcastReceivers") ||
			strings.HasPrefix(trimmed, "@UsesContentProviders") ||
			strings.HasPrefix(trimmed, "@UsesLibraries") ||
			strings.HasPrefix(trimmed, "@UsesNativeLibraries") ||
			strings.HasPrefix(trimmed, "@UsesPermissions") ||
			strings.HasPrefix(trimmed, "@UsesQueries") ||
			strings.HasPrefix(trimmed, "@UsesServices") ||
			strings.HasPrefix(trimmed, "@package-info") ||
			strings.Contains(trimmed, "@UsesCoreLibraryDesugaring") ||
			strings.Contains(trimmed, "@UsesApplicationAttributes") ||
			strings.Contains(trimmed, "@UsesFeatures"))

		if isLegacyImport {
			continue
		}

		if isLegacyAnnotation {
			skipping = true
			continue
		}

		if !skipping {
			newLines = append(newLines, line)
		}
	}

	return os.WriteFile(filePath, []byte(strings.Join(newLines, "\n")), 0644)
}

// InjectDesignerComponent prepends DesignerComponent annotation and handles imports
func InjectDesignerComponent(filePath string, designerComponent string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	var newLines []string
	injected := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !injected && (strings.HasPrefix(trimmed, "public class ") || strings.HasPrefix(trimmed, "class ")) {
			newLines = append(newLines, designerComponent)
			injected = true
		}
		newLines = append(newLines, line)
	}

	srcContent := strings.Join(newLines, "\n")
	if !strings.Contains(srcContent, "annotations.DesignerComponent") {
		importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
		if strings.HasSuffix(filePath, ".kt") {
			importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
		}
		// Insert after package
		lines = strings.Split(srcContent, "\n")
		var finalLines []string
		importAdded := false
		for _, l := range lines {
			finalLines = append(finalLines, l)
			if !importAdded && strings.HasPrefix(strings.TrimSpace(l), "package ") {
				finalLines = append(finalLines, "", importStr)
				importAdded = true
			}
		}
		srcContent = strings.Join(finalLines, "\n")
	}

	return os.WriteFile(filePath, []byte(srcContent), 0644)
}

// ParseUsesLibraries parses @UsesLibraries annotation from code
func ParseUsesLibraries(filePath string) (map[string]bool, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	content := string(data)
	libs := make(map[string]bool)

	idx := strings.Index(content, "@UsesLibraries")
	for idx != -1 {
		start := strings.Index(content[idx:], "(")
		if start == -1 {
			break
		}
		start = idx + start

		parenCount := 1
		end := -1
		for i := start + 1; i < len(content); i++ {
			if content[i] == '(' {
				parenCount++
			} else if content[i] == ')' {
				parenCount--
				if parenCount == 0 {
					end = i
					break
				}
			}
		}

		if end != -1 {
			decl := content[start+1 : end]
			reStr := regexp.MustCompile(`"([^"]+)"`)
			matches := reStr.FindAllStringSubmatch(decl, -1)
			for _, m := range matches {
				libName := strings.TrimSpace(strings.ToLower(m[1]))
				if libName != "" {
					libs[libName] = true
				}
			}
			content = content[end+1:]
			idx = strings.Index(content, "@UsesLibraries")
		} else {
			break
		}
	}
	return libs, nil
}

// BuildDesignerComponentString creates the @DesignerComponent annotation block
func BuildDesignerComponentString(meta ComponentMetadata) string {
	icon := strings.ReplaceAll(meta.IconName, "aiwebres/", "")
	if icon == "" {
		icon = "icon.png"
	}
	desc := strings.ReplaceAll(meta.HelpString, `"`, `\"`)
	license := strings.ReplaceAll(meta.LicenseName, `"`, `\"`)
	help := strings.ReplaceAll(meta.HelpUrl, `"`, `\"`)

	sb := fmt.Sprintf(`@DesignerComponent(
        version = %d,
        versionName = "%s",
        description = "%s",`, meta.Version, meta.VersionName, desc)

	if license != "" {
		sb += fmt.Sprintf(`
        licenseName = "%s",`, license)
	}
	if help != "" {
		sb += fmt.Sprintf(`
        helpUrl = "%s",`, help)
	}
	sb += fmt.Sprintf(`
        iconName = "%s"
)`, icon)

	return sb
}

// MigrateTemplateLegacy migrates a legacy template project to the AIXFY layout
func MigrateTemplateLegacy(buildXmlPath, extensionAixPath string, minSdkOverride int, cwd string, providedJars, providedSources []string) (string, error) {
	// 1. Read aix metadata
	components, buildInfos, err := ReadAixMetadata(extensionAixPath)
	if err != nil {
		return "", fmt.Errorf("failed to parse AIX metadata: %v", err)
	}

	if len(components) == 0 {
		return "", fmt.Errorf("no components found in AIX")
	}

	// 2. Determine target project directory name (using first component name)
	projectName := components[0].Name
	destProjectDir := filepath.Join(cwd, projectName)

	if _, err := os.Stat(destProjectDir); err == nil {
		if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
			return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
		}
	}

	if err := os.MkdirAll(destProjectDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create destination dir: %v", err)
	}

	templateDir := filepath.Dir(buildXmlPath)

	// 3. Copy src files
	templateSrc := filepath.Join(templateDir, "src")
	destSrc := filepath.Join(destProjectDir, "src")
	if fi, err := os.Stat(templateSrc); err == nil && fi.IsDir() {
		if err := CopyDir(templateSrc, destSrc); err != nil {
			return "", fmt.Errorf("failed to copy src files: %v", err)
		}
	} else {
		return "", fmt.Errorf("source template does not have a 'src' directory")
	}

	// 4. Extract assets/aiwebres
	destAssets := filepath.Join(destProjectDir, "assets")
	os.MkdirAll(destAssets, 0755)
	if err := ExtractAixAssets(extensionAixPath, destAssets); err != nil {
		// Log or warn but do not fail
	}

	// 5. Parse components and clean up files
	firstType := buildInfos[0].Type
	lastDot := strings.LastIndex(firstType, ".")
	packageName := firstType[:lastDot]
	packagePath := filepath.Join(strings.Split(packageName, ".")...)

	compMap := make(map[string]ComponentMetadata)
	for _, comp := range components {
		compMap[comp.Name] = comp
	}

	allUsesLibs := make(map[string]bool)
	isKotlin := false

	srcPkgDir := filepath.Join(destSrc, packagePath)
	entries, err := os.ReadDir(srcPkgDir)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			nameNoExt := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			if meta, ok := compMap[nameNoExt]; ok {
				filePath := filepath.Join(srcPkgDir, entry.Name())

				if strings.HasSuffix(entry.Name(), ".kt") {
					isKotlin = true
				}

				// Parse uses libraries
				libs, err := ParseUsesLibraries(filePath)
				if err == nil {
					for lib := range libs {
						allUsesLibs[lib] = true
					}
				}

				// Strip annotations
				if err := StripLegacyAnnotations(filePath); err != nil {
					return "", fmt.Errorf("failed to strip annotations from %s: %v", entry.Name(), err)
				}

				// Inject DesignerComponent
				designerCompStr := BuildDesignerComponentString(meta)
				if err := InjectDesignerComponent(filePath, designerCompStr); err != nil {
					return "", fmt.Errorf("failed to inject DesignerComponent into %s: %v", entry.Name(), err)
				}
			}
		}
	}

	// Delete template aiwebres if copied
	os.RemoveAll(filepath.Join(srcPkgDir, "aiwebres"))

	// 6. Copy dependencies
	templateDeps := filepath.Join(templateDir, "lib", "deps")
	destDeps := filepath.Join(destProjectDir, "deps")
	os.MkdirAll(destDeps, 0755)
	if fi, err := os.Stat(templateDeps); err == nil && fi.IsDir() {
		CopyDir(templateDeps, destDeps)
	}

	// 7. Reconstruct AndroidManifest.xml
	if err := GenerateAndroidManifest(buildInfos, destProjectDir); err != nil {
		return "", fmt.Errorf("failed to generate AndroidManifest.xml: %v", err)
	}

	// Determine minSdk
	minSdk := 14
	for _, comp := range components {
		if comp.AndroidMinSdk > minSdk {
			minSdk = comp.AndroidMinSdk
		}
	}
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}

	// Collect dependencies filenames
	var depsList []string
	for lib := range allUsesLibs {
		// Verify if it exists in destDeps
		if _, err := os.Stat(filepath.Join(destDeps, lib)); err == nil {
			depsList = append(depsList, lib)
		} else if _, err := os.Stat(filepath.Join(destDeps, lib+".jar")); err == nil {
			depsList = append(depsList, lib+".jar")
		} else if _, err := os.Stat(filepath.Join(destDeps, lib+".aar")); err == nil {
			depsList = append(depsList, lib+".aar")
		} else {
			// Fallback: list as is
			if strings.HasSuffix(lib, ".jar") || strings.HasSuffix(lib, ".aar") {
				depsList = append(depsList, lib)
			} else {
				depsList = append(depsList, lib+".jar")
			}
		}
	}

	// 8. Scaffold IDE config files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{"migrated"},
		components[0].VersionName,
		minSdk,
		isKotlin,
		depsList,
		nil,
		providedJars,
		providedSources,
		nil,
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}

// MigrateTemplateAI2 migrates an AI2 source-style project using the build.xml libraries mapping
func MigrateTemplateAI2(buildXmlPath, extensionAixPath string, minSdkOverride int, cwd string, providedJars, providedSources []string) (string, error) {
	// 1. Read aix metadata
	components, buildInfos, err := ReadAixMetadata(extensionAixPath)
	if err != nil {
		return "", fmt.Errorf("failed to parse AIX metadata: %v", err)
	}

	if len(components) == 0 {
		return "", fmt.Errorf("no components found in AIX")
	}

	// 2. Determine target project directory name (using first component name)
	projectName := components[0].Name
	destProjectDir := filepath.Join(cwd, projectName)

	if _, err := os.Stat(destProjectDir); err == nil {
		if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
			return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
		}
	}

	if err := os.MkdirAll(destProjectDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create destination dir: %v", err)
	}

	templateDir := filepath.Dir(buildXmlPath)

	// Determine where components/src or root src is
	var templateSrc string
	var libDir string
	if _, err := os.Stat(filepath.Join(templateDir, "components")); err == nil {
		templateSrc = filepath.Join(templateDir, "components", "src")
		libDir = filepath.Join(templateDir, "lib")
	} else {
		templateSrc = filepath.Join(templateDir, "src")
		libDir = filepath.Join(filepath.Dir(templateDir), "lib")
	}

	// 3. Copy src files
	destSrc := filepath.Join(destProjectDir, "src")
	if fi, err := os.Stat(templateSrc); err == nil && fi.IsDir() {
		if err := CopyDir(templateSrc, destSrc); err != nil {
			return "", fmt.Errorf("failed to copy src files: %v", err)
		}
	} else {
		return "", fmt.Errorf("source template does not have a 'src' directory at %s", templateSrc)
	}

	// 4. Extract assets/aiwebres
	destAssets := filepath.Join(destProjectDir, "assets")
	os.MkdirAll(destAssets, 0755)
	if err := ExtractAixAssets(extensionAixPath, destAssets); err != nil {
		// Log or warn but do not fail
	}

	// 5. Parse components and clean up files
	firstType := buildInfos[0].Type
	lastDot := strings.LastIndex(firstType, ".")
	packageName := firstType[:lastDot]
	packagePath := filepath.Join(strings.Split(packageName, ".")...)

	compMap := make(map[string]ComponentMetadata)
	for _, comp := range components {
		compMap[comp.Name] = comp
	}

	allUsesLibs := make(map[string]bool)
	isKotlin := false

	srcPkgDir := filepath.Join(destSrc, packagePath)
	entries, err := os.ReadDir(srcPkgDir)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			nameNoExt := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
			if meta, ok := compMap[nameNoExt]; ok {
				filePath := filepath.Join(srcPkgDir, entry.Name())

				if strings.HasSuffix(entry.Name(), ".kt") {
					isKotlin = true
				}

				// Parse uses libraries
				libs, err := ParseUsesLibraries(filePath)
				if err == nil {
					for lib := range libs {
						allUsesLibs[lib] = true
					}
				}

				// Strip annotations
				if err := StripLegacyAnnotations(filePath); err != nil {
					return "", fmt.Errorf("failed to strip annotations from %s: %v", entry.Name(), err)
				}

				// Inject DesignerComponent
				designerCompStr := BuildDesignerComponentString(meta)
				if err := InjectDesignerComponent(filePath, designerCompStr); err != nil {
					return "", fmt.Errorf("failed to inject DesignerComponent into %s: %v", entry.Name(), err)
				}
			}
		}
	}

	// Delete template aiwebres if copied
	os.RemoveAll(filepath.Join(srcPkgDir, "aiwebres"))

	// 6. Copy libraries using build.xml copy mappings
	destDeps := filepath.Join(destProjectDir, "deps")
	os.MkdirAll(destDeps, 0755)

	if len(allUsesLibs) > 0 {
		if _, err := os.Stat(libDir); err != nil {
			return "", fmt.Errorf("lib directory is absent at: %s", libDir)
		}

		buildXmlBytes, err := os.ReadFile(buildXmlPath)
		if err != nil {
			return "", fmt.Errorf("failed to read build.xml: %v", err)
		}

		var antProject AntProject
		if err := xml.Unmarshal(buildXmlBytes, &antProject); err != nil {
			return "", fmt.Errorf("failed to parse build.xml: %v", err)
		}

		// Parse copy mappings inside CopyComponentLibraries target
		copyMap := make(map[string]string)
		for _, target := range antProject.Targets {
			if target.Name == "CopyComponentLibraries" {
				for _, cp := range target.Copies {
					toFileFilename := filepath.Base(strings.ReplaceAll(cp.ToFile, "\\", "/"))
					sourceRelPath := strings.ReplaceAll(cp.File, "\\", "/")
					sourceRelPath = strings.ReplaceAll(sourceRelPath, "${public.deps.dir}/", "")
					sourceRelPath = strings.ReplaceAll(sourceRelPath, "${lib.dir}/", "")

					if toFileFilename != "" && sourceRelPath != "" {
						copyMap[strings.ToLower(toFileFilename)] = sourceRelPath
					}
				}
			}
		}

		// Copy mapped libraries
		for lib := range allUsesLibs {
			var mappedKey string
			if strings.HasSuffix(lib, ".jar") || strings.HasSuffix(lib, ".aar") {
				mappedKey = lib
			} else {
				mappedKey = lib + ".jar" // default fallback
			}

			if relPath, ok := copyMap[mappedKey]; ok {
				// Relpath could be split by '/'
				parts := strings.Split(relPath, "/")
				srcLibPath := filepath.Join(append([]string{libDir}, parts...)...)
				destLibPath := filepath.Join(destDeps, mappedKey)

				if _, err := os.Stat(srcLibPath); err == nil {
					CopyFile(srcLibPath, destLibPath)
				} else {
					// Check without suffix or search
					return "", fmt.Errorf("library %s mapped from build.xml is absent at: %s", mappedKey, srcLibPath)
				}
			}
		}
	}

	// 7. Reconstruct AndroidManifest.xml
	if err := GenerateAndroidManifest(buildInfos, destProjectDir); err != nil {
		return "", fmt.Errorf("failed to generate AndroidManifest.xml: %v", err)
	}

	// Determine minSdk
	minSdk := 14
	for _, comp := range components {
		if comp.AndroidMinSdk > minSdk {
			minSdk = comp.AndroidMinSdk
		}
	}
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}

	// Collect dependencies filenames
	var depsList []string
	for lib := range allUsesLibs {
		var mappedKey string
		if strings.HasSuffix(lib, ".jar") || strings.HasSuffix(lib, ".aar") {
			mappedKey = lib
		} else {
			mappedKey = lib + ".jar"
		}
		if _, err := os.Stat(filepath.Join(destDeps, mappedKey)); err == nil {
			depsList = append(depsList, mappedKey)
		}
	}

	// 8. Scaffold IDE config files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{"migrated"},
		components[0].VersionName,
		minSdk,
		isKotlin,
		depsList,
		nil,
		providedJars,
		providedSources,
		nil,
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}
