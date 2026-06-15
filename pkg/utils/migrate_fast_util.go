package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// FastConfig represents the structure of fast.yml
type FastConfig struct {
	Author        string   `yaml:"author"`
	MinSDK        int      `yaml:"min_sdk"`
	DesugarDex    bool     `yaml:"desugar_dex"`
	Proguard      *bool    `yaml:"proguard"`
	Dependencies  []string `yaml:"dependencies"`
	CompileTime   []string `yaml:"compile_time"`
	Repositories  []string `yaml:"repositories"`
	Assets        []string `yaml:"assets"`
	Kotlin        bool     `yaml:"kotlin"`
	KotlinVersion string   `yaml:"kotlin_version"`
}

// MigrateFast migrates a legacy FAST extension project to the AIXFY layout.
func MigrateFast(fastYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (string, error) {
	// 1. Read fast.yml
	data, err := os.ReadFile(fastYmlPath)
	if err != nil {
		return "", fmt.Errorf("failed to read fast.yml: %v", err)
	}

	var fastCfg FastConfig
	if err := yaml.Unmarshal(data, &fastCfg); err != nil {
		return "", fmt.Errorf("failed to parse fast.yml: %v", err)
	}

	sourceDir := filepath.Dir(fastYmlPath)
	projectName := filepath.Base(sourceDir)

	var destProjectDir string
	var srcSrc, srcAssets, srcDeps, srcOut string

	if inPlace {
		destProjectDir = sourceDir
		backupDir := filepath.Join(sourceDir, "Fast-LegacySource")

		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Fast-LegacySource folder: %v", err)
		}

		// Move dirs to FastBackup
		subDirs := []string{"src", "assets", "deps", "out"}
		for _, d := range subDirs {
			p := filepath.Join(sourceDir, d)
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

		// Move fast.yml to FastBackup
		if err := CopyFile(fastYmlPath, filepath.Join(backupDir, "fast.yml")); err == nil {
			os.Remove(fastYmlPath)
		}

		srcSrc = filepath.Join(backupDir, "src")
		srcAssets = filepath.Join(backupDir, "assets")
		srcDeps = filepath.Join(backupDir, "deps")
		srcOut = filepath.Join(backupDir, "out")
	} else {
		destProjectDir = filepath.Join(cwd, projectName)
		if _, err := os.Stat(destProjectDir); err == nil {
			if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
				return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
			}
		}

		if err := os.MkdirAll(destProjectDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create destination dir: %v", err)
		}

		srcSrc = filepath.Join(sourceDir, "src")
		srcAssets = filepath.Join(sourceDir, "assets")
		srcDeps = filepath.Join(sourceDir, "deps")
		srcOut = filepath.Join(sourceDir, "out")
	}

	// Copy folders to output project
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

	// 2. Map dependencies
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

	// Add remote dependencies from fast.yml
	for _, dep := range fastCfg.Dependencies {
		if strings.Contains(dep, ":") || strings.HasSuffix(dep, ".jar") || strings.HasSuffix(dep, ".aar") {
			// Ensure no duplicates
			exists := false
			for _, d := range projectDeps {
				if d == dep {
					exists = true
					break
				}
			}
			if !exists {
				projectDeps = append(projectDeps, dep)
			}
		}
	}

	// 3. Map provided dependencies
	var providedDeps []string
	for _, dep := range fastCfg.CompileTime {
		providedDeps = append(providedDeps, dep)
	}

	minSdk := fastCfg.MinSDK
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}
	if minSdk < 7 {
		minSdk = 7
	}

	// Check if Kotlin is used in src/
	isKotlin := fastCfg.Kotlin
	if !isKotlin {
		filepath.Walk(filepath.Join(destProjectDir, "src"), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && strings.HasSuffix(info.Name(), ".kt") {
				isKotlin = true
			}
			return nil
		})
	}

	// 4. Scaffold configuration files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{fastCfg.Author},
		"1.0.0",
		minSdk,
		isKotlin,
		projectDeps,
		providedDeps,
		providedJars,
		providedSources,
		fastCfg.Proguard,
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}
