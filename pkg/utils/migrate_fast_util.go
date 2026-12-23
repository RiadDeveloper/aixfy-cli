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
	Author           string   `yaml:"author"`
	Version          string   `yaml:"version"`
	MinSDK           int      `yaml:"min_sdk"`
	DesugarDex       *bool    `yaml:"desugar_dex"`
	Proguard         *bool    `yaml:"proguard"`
	R8               *bool    `yaml:"R8"`
	GenDocs          *bool    `yaml:"gen_docs"`
	ShadowBlocks     *bool    `yaml:"shadow_blocks"`
	AutoVersion      *bool    `yaml:"auto_version"`
	Deannonate       *bool    `yaml:"deannonate"`
	FilterMitClasses *bool    `yaml:"filter_mit_classes"`
	Dependencies     []string `yaml:"dependencies"`
	CompileTime      []string `yaml:"compile_time"`
	Repositories     []string `yaml:"repositories"`
	Assets           []string `yaml:"assets"`
	Kotlin           bool     `yaml:"kotlin"`
	KotlinVersion    string   `yaml:"kotlin_version"`
}

// stripMissingFastIconNames applies the Rush icon rule (M8R4-02)
// to a migrated Fast project (B8R6-03): Fast copies sources
// verbatim, so a @DesignerComponent naming an icon that never
// landed in the destination's assets/ must lose the member, or
// the migrated project fails its first build. Each dropped icon
// warns with the same wording Rush uses.
func stripMissingFastIconNames(destProjectDir string) error {
	srcDir := filepath.Join(destProjectDir, "src")
	if _, err := os.Stat(srcDir); err != nil {
		return nil
	}
	return filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !hasExtFold(d.Name(), ".java") && !hasExtFold(d.Name(), ".kt") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("failed to read migrated source %s: %v", path, err)
		}
		stripped, dropped := stripMissingRushIconName(string(data), destProjectDir)
		if dropped == "" {
			return nil
		}
		fmt.Fprintf(os.Stderr, "warning: @DesignerComponent iconName %q not found in the migrated project — the migrated extension will have no icon\n", dropped)
		if err := os.WriteFile(path, []byte(stripped), 0644); err != nil {
			return fmt.Errorf("failed to strip missing iconName from %s: %v", path, err)
		}
		return nil
	})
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
		destProjectDir = outOfPlaceDest(cwd, projectName, sourceDir)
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

	// B8R6-03: Fast copies sources verbatim, so a source declaring
	// iconName = "icon.png" with no icon in the migrated assets/
	// used to migrate as-is and fail its first build — the Rush
	// rule (M8R4-02) applied to the copied sources. Strip the
	// member from every migrated source whose named icon is absent
	// from the destination's assets/, with the same "will have no
	// icon" warning Rush prints. The copies above already landed,
	// so the check reads the destination, not the Fast original.
	if err := stripMissingFastIconNames(destProjectDir); err != nil {
		return "", err
	}
	if err := FixupMigratedProguardRules(destProjectDir); err != nil {
		return "", err
	}
	if notes, err := RewriteFastStyleAnnotationsInTree(filepath.Join(destProjectDir, "src")); err != nil {
		return "", err
	} else {
		for _, n := range notes {
			fmt.Fprintf(os.Stderr, "note: %s (Fast annotation style, rewritten during migration)\n", n)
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

	// Fast allows proguard: true and R8: true together (R8 is
	// the shrinker that runs); Aixfy requires picking one, so a
	// migrated project with both keeps R8 and drops proguard,
	// with a note — carrying both over made the first build
	// fail in Prepare (LabelView, 2026-12-23).
	proguard := fastCfg.Proguard
	if fastCfg.R8 != nil && *fastCfg.R8 && proguard != nil && *proguard {
		off := false
		proguard = &off
		fmt.Fprintln(os.Stderr, "note: fast.yml had both proguard: true and R8: true — migrated with R8 only (Aixfy runs one shrinker)")
	}

	// 4. Scaffold configuration files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{fastCfg.Author},
		fastVersion(fastCfg.Version),
		minSdk,
		isKotlin,
		projectDeps,
		providedDeps,
		providedJars,
		providedSources,
		proguard,
		fastCfg.Repositories,
		fastCfg.Assets,
		nil,
		fastCfg.KotlinVersion,
		&ScaffoldExtras{
			R8:               fastCfg.R8,
			DesugarDex:       fastCfg.DesugarDex,
			GenDocs:          fastCfg.GenDocs,
			ShadowBlocks:     fastCfg.ShadowBlocks,
			AutoVersion:      fastCfg.AutoVersion,
			Deannonate:       fastCfg.Deannonate,
			FilterMitClasses: fastCfg.FilterMitClasses,
		},
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}

// fastVersion keeps the version fast.yml declared; Fast projects
// that declare none keep the historical 1.0.0 scaffold default.
func fastVersion(v string) string {
	if strings.TrimSpace(v) == "" {
		return "1.0.0"
	}
	return v
}
