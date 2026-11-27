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
func MigrateFast(fastYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (dest string, err error) {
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

		// A stale non-empty backup dir from an earlier failed run
		// fails loudly instead of merging with the fresh backup.
		if err := checkBackupDirFree(backupDir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Fast-LegacySource folder: %v", err)
		}

		// Copy phase: copy every subdir and fast.yml into the
		// backup WITHOUT removing any original yet — a copy
		// failure leaves every original in place and the partial
		// backup is removed (see MigrateRush; D-P2-25/D-P2-36).
		subDirs := []string{"src", "assets", "deps", "out"}
		if err := copyBackupSubDirs(sourceDir, backupDir, subDirs); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("%v (nothing was moved; the original project is untouched)", err)
		}
		// Move fast.yml to FastBackup. A failed backup copy used
		// to be ignored (`if err == nil { Remove }`) and the
		// migration reported success with the original fast.yml
		// left behind and no backup of it — fail loudly instead.
		if err := CopyFile(fastYmlPath, filepath.Join(backupDir, "fast.yml")); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("failed to backup fast.yml: %v (nothing was moved; the original project is untouched)", err)
		}

		// The backup is complete: arm the rollback BEFORE
		// removing the originals, so a failure in the removal
		// loop below — or in any later step — restores the
		// project from the backup instead of leaving it
		// half-moved (see MigrateRush).
		scaffoldPreexisting := snapshotScaffoldTargets(sourceDir)
		defer func() {
			if err != nil {
				if rerr := rollbackInPlaceMigration(sourceDir, backupDir, "fast.yml", scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()

		// Remove phase: the originals go only now that a
		// complete backup exists and the rollback is armed.
		for _, d := range subDirs {
			p := filepath.Join(sourceDir, d)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				if err := os.RemoveAll(p); err != nil {
					return "", fmt.Errorf("failed to remove original directory %s after backup: %v", d, err)
				}
			}
		}
		if err := os.Remove(fastYmlPath); err != nil {
			return "", fmt.Errorf("failed to remove original fast.yml after backup: %v", err)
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
		if err := os.MkdirAll(filepath.Join(destProjectDir, "assets"), 0755); err != nil {
			return "", fmt.Errorf("failed to create assets folder: %v", err)
		}
	}
	if _, err := os.Stat(srcDeps); err == nil {
		if err := CopyDir(srcDeps, filepath.Join(destProjectDir, "deps")); err != nil {
			return "", fmt.Errorf("failed to copy deps folder: %v", err)
		}
	} else {
		if err := os.MkdirAll(filepath.Join(destProjectDir, "deps"), 0755); err != nil {
			return "", fmt.Errorf("failed to create deps folder: %v", err)
		}
	}
	if _, err := os.Stat(srcOut); err == nil {
		if err := CopyDir(srcOut, filepath.Join(destProjectDir, "out")); err != nil {
			return "", fmt.Errorf("failed to copy out folder: %v", err)
		}
	}

	// 2. Map dependencies
	var projectDeps []string
	// Add all local jar/aar files from deps folder, including
	// subdirectories (a dep in deps/nested/foo.jar used to be ignored).
	seenDeps := make(map[string]bool)
	addDep := func(dep string) {
		key := strings.ToLower(dep)
		if seenDeps[key] {
			return
		}
		seenDeps[key] = true
		projectDeps = append(projectDeps, dep)
	}
	localDeps, err := collectLocalDeps(filepath.Join(destProjectDir, "deps"))
	if err != nil {
		return "", err
	}
	for _, dep := range localDeps {
		addDep(dep)
	}

	// Add remote dependencies from fast.yml (deduped against local
	// files AND against other remote entries). A malformed entry —
	// no ":", not a .jar/.aar — used to be silently dropped, so the
	// migrated project built without a library the author declared.
	for _, dep := range fastCfg.Dependencies {
		if strings.Contains(dep, ":") || hasExtFold(dep, ".jar") || hasExtFold(dep, ".aar") {
			addDep(dep)
			continue
		}
		return "", fmt.Errorf("malformed dependency %q in fast.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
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
		err := filepath.Walk(filepath.Join(destProjectDir, "src"), func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if !info.IsDir() && hasExtFold(info.Name(), ".kt") {
				isKotlin = true
			}
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("failed to scan src for Kotlin files: %v", err)
		}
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
		fastCfg.Repositories,
		fastCfg.Assets,
		nil,
		fastCfg.KotlinVersion,
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}
