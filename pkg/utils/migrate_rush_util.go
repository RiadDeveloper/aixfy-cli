package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// RushConfig represents the structure of rush.yml
type RushConfig struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Homepage    string `yaml:"homepage"`
	License     string `yaml:"license"`
	MinSDK      int    `yaml:"min_sdk"`
	Version     struct {
		Number interface{} `yaml:"number"` // can be int or string "auto"
		Name   string      `yaml:"name"`
	} `yaml:"version"`
	Authors []string `yaml:"authors"`
	Build   struct {
		Release struct {
			Optimize bool `yaml:"optimize"`
		} `yaml:"release"`
		Kotlin struct {
			Enable bool `yaml:"enable"`
		} `yaml:"kotlin"`
	} `yaml:"build"`
	Assets struct {
		Icon  string   `yaml:"icon"`
		Other []string `yaml:"other"`
	} `yaml:"assets"`
	Deps []string `yaml:"deps"`
}

// MigrateRush handles the migration of a Rush extension project to the AIXFY layout.
func MigrateRush(rushYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (string, error) {
	// 1. Read rush.yml
	data, err := os.ReadFile(rushYmlPath)
	if err != nil {
		return "", fmt.Errorf("failed to read rush.yml: %v", err)
	}

	var rushCfg RushConfig
	if err := yaml.Unmarshal(data, &rushCfg); err != nil {
		return "", fmt.Errorf("failed to parse rush.yml: %v", err)
	}

	if rushCfg.Name == "" {
		return "", fmt.Errorf("invalid rush.yml: 'name' field is missing")
	}

	rushDir := filepath.Dir(rushYmlPath)

	// Determine output directory
	var destProjectDir string
	var srcSrc, srcAssets, srcDeps, srcOut string

	if inPlace {
		destProjectDir = rushDir
		backupDir := filepath.Join(rushDir, "Rush-LegacySource")

		// Create backup directory
		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Rush-LegacySource folder: %v", err)
		}

		// Move dirs to RushBackup
		subDirs := []string{"src", "assets", "deps", "out"}
		for _, d := range subDirs {
			p := filepath.Join(rushDir, d)
			if fi, err := os.Stat(p); err == nil {
				target := filepath.Join(backupDir, d)
				if fi.IsDir() {
					if err := CopyDir(p, target); err != nil {
						return "", fmt.Errorf("failed to backup directory %s: %v", d, err)
					}
					os.RemoveAll(p)
				}
			}
		}

		// Backup rush.yml
		if err := CopyFile(rushYmlPath, filepath.Join(backupDir, "rush.yml")); err == nil {
			os.Remove(rushYmlPath)
		}

		srcSrc = filepath.Join(backupDir, "src")
		srcAssets = filepath.Join(backupDir, "assets")
		srcDeps = filepath.Join(backupDir, "deps")
		srcOut = filepath.Join(backupDir, "out")
	} else {
		destProjectDir = filepath.Join(cwd, rushCfg.Name)
		if _, err := os.Stat(destProjectDir); err == nil {
			// Check if not empty
			if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
				return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
			}
		}

		if err := os.MkdirAll(destProjectDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create destination project dir: %v", err)
		}

		srcSrc = filepath.Join(rushDir, "src")
		srcAssets = filepath.Join(rushDir, "assets")
		srcDeps = filepath.Join(rushDir, "deps")
		srcOut = filepath.Join(rushDir, "out")
	}

	// 2. Copy folders to output project
	if _, err := os.Stat(srcSrc); err == nil {
		if err := CopyDir(srcSrc, filepath.Join(destProjectDir, "src")); err != nil {
			return "", fmt.Errorf("failed to copy src folder: %v", err)
		}
	}
	if _, err := os.Stat(srcAssets); err == nil {
		if err := CopyDir(srcAssets, filepath.Join(destProjectDir, "assets")); err != nil {
			return "", fmt.Errorf("failed to copy assets folder: %v", err)
		}
	} else {
		os.MkdirAll(filepath.Join(destProjectDir, "assets"), 0755)
	}
	if _, err := os.Stat(srcDeps); err == nil {
		if err := CopyDir(srcDeps, filepath.Join(destProjectDir, "deps")); err != nil {
			return "", fmt.Errorf("failed to copy deps folder: %v", err)
		}
	} else {
		os.MkdirAll(filepath.Join(destProjectDir, "deps"), 0755)
	}
	if _, err := os.Stat(srcOut); err == nil {
		if err := CopyDir(srcOut, filepath.Join(destProjectDir, "out")); err != nil {
			return "", fmt.Errorf("failed to copy out folder: %v", err)
		}
	}

	// 3. Parse AndroidManifest.xml package name
	manifestPath := filepath.Join(destProjectDir, "src", "AndroidManifest.xml")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", fmt.Errorf("AndroidManifest.xml is absent or unreadable: %v", err)
	}

	rePkg := regexp.MustCompile(`package="([^"]+)"`)
	pkgMatches := rePkg.FindStringSubmatch(string(manifestData))
	if len(pkgMatches) < 2 {
		return "", fmt.Errorf("could not find 'package' attribute in AndroidManifest.xml")
	}
	packageName := pkgMatches[1]
	packagePath := filepath.Join(strings.Split(packageName, ".")...)

	// 4. Locate main source file
	mainFileBase := filepath.Join(destProjectDir, "src", packagePath, rushCfg.Name)
	mainSrcPath := mainFileBase + ".java"
	isKotlin := false
	if _, err := os.Stat(mainSrcPath); err != nil {
		mainSrcPath = mainFileBase + ".kt"
		if _, err := os.Stat(mainSrcPath); err != nil {
			return "", fmt.Errorf("main component source file (%s.java or %s.kt) not found under package path", rushCfg.Name, rushCfg.Name)
		}
		isKotlin = true
	}

	// 5. Rewrite main source file to inject DesignerComponent
	srcBytes, err := os.ReadFile(mainSrcPath)
	if err != nil {
		return "", fmt.Errorf("failed to read main source file: %v", err)
	}
	srcContent := string(srcBytes)

	// Prepare DesignerComponent string
	version := 1
	if rushCfg.Version.Number != nil {
		if rushCfg.Version.Number == "auto" {
			version = 1
		} else {
			switch v := rushCfg.Version.Number.(type) {
			case int:
				version = v
			case float64:
				version = int(v)
			case string:
				if parsed, err := strconv.Atoi(v); err == nil {
					version = parsed
				}
			}
		}
	}
	versionName := "1.0.0"
	if rushCfg.Version.Name != "" {
		versionName = rushCfg.Version.Name
	}
	description := strings.ReplaceAll(rushCfg.Description, `"`, `\"`)
	licenseName := strings.ReplaceAll(rushCfg.License, `"`, `\"`)
	helpUrl := strings.ReplaceAll(rushCfg.Homepage, `"`, `\"`)
	iconName := rushCfg.Assets.Icon
	if iconName == "" {
		iconName = "icon.png"
	}

	designerComponent := fmt.Sprintf(`@DesignerComponent(
        version = %d,
        versionName = "%s",
        description = "%s",`, version, versionName, description)

	if licenseName != "" {
		designerComponent += fmt.Sprintf(`
        licenseName = "%s",`, licenseName)
	}
	if helpUrl != "" {
		designerComponent += fmt.Sprintf(`
        helpUrl = "%s",`, helpUrl)
	}
	designerComponent += fmt.Sprintf(`
        iconName = "%s"
)`, iconName)

	// Check if import needs to be added
	importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
	if isKotlin {
		importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
	}

	lines := strings.Split(srcContent, "\n")
	var newLines []string
	importAdded := false
	componentAdded := false

	// If the file already has DesignerComponent import, skip adding it
	if strings.Contains(srcContent, "annotations.DesignerComponent") {
		importAdded = true
	}
	// If the file already has @DesignerComponent, skip adding it
	if strings.Contains(srcContent, "@DesignerComponent") {
		componentAdded = true
	}

	for _, line := range lines {
		trimmedLine := strings.TrimSpace(line)

		if !importAdded && strings.HasPrefix(trimmedLine, "import com.google.appinventor.components") {
			newLines = append(newLines, importStr)
			importAdded = true
		}

		if !componentAdded && (strings.HasPrefix(trimmedLine, "public class ") || strings.HasPrefix(trimmedLine, "class ") || strings.Contains(trimmedLine, "class "+rushCfg.Name)) {
			newLines = append(newLines, designerComponent)
			componentAdded = true
		}

		newLines = append(newLines, line)
	}

	// Fallback if no import block or class match was found
	if !importAdded {
		// Insert after package declaration
		for i, line := range newLines {
			if strings.HasPrefix(strings.TrimSpace(line), "package ") {
				newLines = append(newLines[:i+1], append([]string{"", importStr}, newLines[i+1:]...)...)
				break
			}
		}
	}

	err = os.WriteFile(mainSrcPath, []byte(strings.Join(newLines, "\n")), 0644)
	if err != nil {
		return "", fmt.Errorf("failed to write main source file: %v", err)
	}

	// 6. Gather dependencies
	var projectDeps []string
	// Add all local jar/aar files from deps folder
	entries, err := os.ReadDir(filepath.Join(destProjectDir, "deps"))
	if err == nil {
		for _, entry := range entries {
			if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".jar") || strings.HasSuffix(entry.Name(), ".aar")) {
				projectDeps = append(projectDeps, entry.Name())
			}
		}
	}

	// Add remote dependencies from rush.yml
	for _, dep := range rushCfg.Deps {
		if strings.Contains(dep, ":") {
			projectDeps = append(projectDeps, dep)
		}
	}

	minSdk := rushCfg.MinSDK
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}
	if minSdk < 7 {
		minSdk = 7
	}

	// 7. Scaffold config files
	err = ScaffoldConfigs(
		destProjectDir,
		rushCfg.Name,
		rushCfg.Authors,
		versionName,
		minSdk,
		rushCfg.Build.Kotlin.Enable || isKotlin,
		projectDeps,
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
