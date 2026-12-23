package utils

import (
	"fmt"
	"math"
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

// rushIconDestExists reports whether the icon named by rush.yml's
// assets.icon (default icon.png) exists in the migrated project's
// assets/ dir — i.e. whether the migrated @DesignerComponent may
// name it. It mirrors copyRushIcon's resolution (a leading
// "assets/" is a directory marker, not part of the name); a URL
// icon, an absolute path, or one escaping the project has no local
// file and counts as absent.
func rushIconDestExists(destProjectDir, icon string) bool {
	if icon == "" {
		icon = "icon.png"
	}
	if strings.HasPrefix(icon, "http://") || strings.HasPrefix(icon, "https://") {
		return false
	}
	clean := filepath.Clean(icon)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return false
	}
	rel := strings.TrimPrefix(filepath.ToSlash(clean), "assets/")
	if _, err := os.Stat(filepath.Join(destProjectDir, "assets", filepath.FromSlash(rel))); err != nil {
		return false
	}
	return true
}

// stripMissingRushIconName removes the iconName member from a
// @DesignerComponent annotation already in the migrated source
// when the file it names is not in the migrated project's assets/
// dir, and returns the new source plus the dropped icon name ("" when
// nothing was dropped). A migrated project naming a missing icon
// fails its first build (M8R4-02), so the member goes — the same
// "will have no icon" outcome copyRushIcon already warns about.
// Only the one-member-per-line form is stripped (the shape the
// migration itself writes and hand-written sources use); an
// iconName sharing a line with other members is left alone rather
// than risk corrupting the annotation, and the build then fails
// loudly on it as before. The presence check runs on the
// comment- and literal-stripped source (as MigrateRush's own
// presence checks do), so a comment or string mentioning iconName
// never counts; the edit itself applies to the original lines.
// When the dropped member was the last one (no trailing comma),
// the trailing comma on the previous member goes with it, so the
// annotation never ends with a dangling comma before ")".
func stripMissingRushIconName(src, destProjectDir string) (string, string) {
	lines := strings.Split(src, "\n")
	codeLines := strings.Split(stripJavaLiterals(stripJavaComments(src)), "\n")
	// The stripped lines have every literal blanked (quotes and
	// contents become spaces), so the member shape is matched
	// there — `iconName = "icon.png"` reads as `iconName =` plus
	// spaces — and the value itself is read back from the
	// original line.
	iconMemberRe := regexp.MustCompile(`^iconName\s*=\s*,?\s*$`)
	iconValueRe := regexp.MustCompile(`iconName\s*=\s*"([^"]*)"`)
	start := -1
	for i, l := range codeLines {
		if strings.Contains(l, "@DesignerComponent") {
			start = i
			break
		}
	}
	if start == -1 {
		return src, ""
	}
	end := -1
	for j := start; j < len(codeLines); j++ {
		if strings.Contains(codeLines[j], ")") {
			end = j
			break
		}
	}
	if end == -1 {
		return src, ""
	}
	for k := start; k <= end; k++ {
		if !iconMemberRe.MatchString(strings.TrimSpace(codeLines[k])) {
			continue
		}
		m := iconValueRe.FindStringSubmatch(lines[k])
		if m == nil {
			// Not a string literal (a constant reference?) —
			// leave it; the build fails loudly on it as before.
			return src, ""
		}
		name := m[1]
		if rushIconDestExists(destProjectDir, name) {
			return src, ""
		}
		hadComma := strings.HasSuffix(strings.TrimSpace(lines[k]), ",")
		lines = append(lines[:k], lines[k+1:]...)
		if !hadComma {
			// Last member: the previous member's trailing
			// comma would dangle before ")".
			for p := k - 1; p >= start; p-- {
				if strings.TrimSpace(lines[p]) == "" {
					continue
				}
				lines[p] = strings.TrimSuffix(lines[p], ",")
				break
			}
		}
		return strings.Join(lines, "\n"), name
	}
	return src, ""
}

// copyRushIcon copies the extension icon named by rush.yml's
// assets.icon into the migrated project's assets/ dir.
//
// Rush names the icon relative to the project root, and the
// migration's folder copies only move src/assets/deps/out — so a
// root icon never reached the migrated project and the built
// extension shipped without the icon its @DesignerComponent names
// (D-P2-26). The destination is assets/<icon> with a leading
// "assets/" stripped: the annotation names the icon relative to
// the extension's assets dir, so "assets/icon.png" in rush.yml
// still lands at assets/icon.png (and when the file already sits
// under assets/ it came along with the assets-dir copy, so there
// is nothing more to do). A URL icon has no local file to copy
// and is skipped; an absolute path or one escaping the project
// fails loudly; a missing file warns and the migration continues
// (the build fails loudly later if the icon matters — same tone
// as the template migration's missing-icon warning).
func copyRushIcon(rushDir, destProjectDir, icon string) error {
	if icon == "" {
		icon = "icon.png"
	}
	if strings.HasPrefix(icon, "http://") || strings.HasPrefix(icon, "https://") {
		return nil
	}
	clean := filepath.Clean(icon)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid assets.icon %q: absolute paths and paths escaping the project are not allowed", icon)
	}
	rel := strings.TrimPrefix(filepath.ToSlash(clean), "assets/")
	src := filepath.Join(rushDir, clean)
	dst := filepath.Join(destProjectDir, "assets", rel)
	if absSrc, err := filepath.Abs(src); err == nil {
		if absDst, err := filepath.Abs(dst); err == nil && absSrc == absDst {
			return nil
		}
	}
	if _, err := os.Stat(src); err != nil {
		// Already under assets/? The assets-dir copy staged it.
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		fmt.Fprintf(os.Stderr, "warning: assets.icon %q not found in the Rush project — the migrated extension will have no icon\n", icon)
		return nil
	}
	if err := CopyFile(src, dst); err != nil {
		return fmt.Errorf("failed to copy icon %s: %v", icon, err)
	}
	return nil
}

// MigrateRush handles the migration of a Rush extension project to the AIXFY layout.
func MigrateRush(rushYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (dest string, err error) {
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
	// A name containing '/' or '\' escapes the destination via
	// filepath.Join — validate it before it is used as a path.
	if strings.ContainsAny(rushCfg.Name, `/\`) || rushCfg.Name == "." || rushCfg.Name == ".." {
		return "", fmt.Errorf("invalid rush.yml: 'name' %q contains a path separator", rushCfg.Name)
	}

	rushDir := filepath.Dir(rushYmlPath)

	// Validate the manifest and the main source file BEFORE moving
	// anything: the old code ran the destructive in-place backup
	// first, so a missing manifest failed after the original layout
	// was already gone, with no rollback.
	manifestPath := filepath.Join(rushDir, "src", "AndroidManifest.xml")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return "", fmt.Errorf("AndroidManifest.xml is absent or unreadable: %v (nothing was moved; the original project is untouched)", err)
	}
	rePkg := regexp.MustCompile(`package="([^"]+)"`)
	pkgMatches := rePkg.FindStringSubmatch(string(manifestData))
	if len(pkgMatches) < 2 {
		return "", fmt.Errorf("could not find 'package' attribute in AndroidManifest.xml (nothing was moved)")
	}
	packageName := pkgMatches[1]
	packagePath := filepath.Join(strings.Split(packageName, ".")...)
	mainFileBase := filepath.Join(rushDir, "src", packagePath, rushCfg.Name)
	mainSrcPath := mainFileBase + ".java"
	isKotlin := false
	if _, err := os.Stat(mainSrcPath); err != nil {
		mainSrcPath = mainFileBase + ".kt"
		if _, err := os.Stat(mainSrcPath); err != nil {
			return "", fmt.Errorf("main component source file (%s.java or %s.kt) not found under package path (nothing was moved)", rushCfg.Name, rushCfg.Name)
		}
		isKotlin = true
	}
	if _, err := os.Stat(mainFileBase + ".java"); err == nil {
		if _, err := os.Stat(mainFileBase + ".kt"); err == nil {
			// Both exist: .java wins, but say so — silently picking
			// one hides a real ambiguity in the source project.
			fmt.Fprintf(os.Stderr, "warning: both %s.java and %s.kt exist — migrating the .java file\n", rushCfg.Name, rushCfg.Name)
		}
	}

	// Determine output directory
	var destProjectDir string
	var srcSrc, srcAssets, srcDeps, srcOut string

	if inPlace {
		destProjectDir = rushDir
		backupDir := filepath.Join(rushDir, "Rush-LegacySource")

		// A stale non-empty backup dir from an earlier failed run
		// fails loudly instead of merging with the fresh backup.
		if err := checkBackupDirFree(backupDir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Rush-LegacySource folder: %v", err)
		}

		// Copy phase: copy every subdir and rush.yml into the
		// backup WITHOUT removing any original yet. A copy
		// failure here (disk full, unreadable file, a FIFO in
		// the tree) leaves every original in place — the
		// partial backup is removed and the error says nothing
		// was moved, so there is nothing to roll back. The old
		// code copied and removed one dir at a time, so a
		// failure on the second dir left the first already
		// moved and the project half-moved with no rollback
		// (D-P2-25/D-P2-36).
		subDirs := []string{"src", "assets", "deps", "out"}
		if err := copyBackupSubDirs(rushDir, backupDir, subDirs); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("%v (nothing was moved; the original project is untouched)", err)
		}
		// Backup rush.yml. A failed backup copy used to be ignored
		// (`if err == nil { Remove }`) and the migration reported
		// success with the original rush.yml left behind and no
		// backup of it — fail loudly instead.
		if err := CopyFile(rushYmlPath, filepath.Join(backupDir, "rush.yml")); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("failed to backup rush.yml: %v (nothing was moved; the original project is untouched)", err)
		}

		// The backup is complete: arm the rollback BEFORE
		// removing the originals, so a failure in the removal
		// loop below — or in any later step — restores the
		// project from the backup instead of leaving it
		// half-moved (originals deleted, backup sitting in
		// Rush-LegacySource, user restoring by hand).
		// Snapshot which scaffold targets already exist, so the
		// rollback can tell scaffold-created files (remove) from
		// pre-existing ones the scaffold never touched (keep).
		scaffoldPreexisting := snapshotScaffoldTargets(rushDir)
		defer func() {
			if err != nil {
				if rerr := rollbackInPlaceMigration(rushDir, backupDir, "rush.yml", scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()

		// Remove phase: the originals go only now that a
		// complete backup exists and the rollback is armed.
		for _, d := range subDirs {
			p := filepath.Join(rushDir, d)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				if err := os.RemoveAll(p); err != nil {
					return "", fmt.Errorf("failed to remove original directory %s after backup: %v", d, err)
				}
			}
		}
		if err := os.Remove(rushYmlPath); err != nil {
			return "", fmt.Errorf("failed to remove original rush.yml after backup: %v", err)
		}

		srcSrc = filepath.Join(backupDir, "src")
		srcAssets = filepath.Join(backupDir, "assets")
		srcDeps = filepath.Join(backupDir, "deps")
		srcOut = filepath.Join(backupDir, "out")
	} else {
		destProjectDir = outOfPlaceDest(cwd, rushCfg.Name, rushDir)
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

	// 2b. The extension icon (D-P2-26): Rush names it root-relative
	// (`rush create` puts icon.png at the project root), but the
	// folder copies above only move src/assets/deps/out — so a root
	// icon never reached the migrated project's assets/ and the
	// built extension shipped without the icon its
	// @DesignerComponent names. Copy it into the destination's
	// assets/ now (in place this runs under the armed rollback, so
	// a failure here restores the project).
	if err := copyRushIcon(rushDir, destProjectDir, rushCfg.Assets.Icon); err != nil {
		return "", err
	}

	// 3. Manifest + main file were already validated (before any
	// move) above; re-resolve the main file under the destination
	// (in-place: same dir; copy: the new project dir).
	mainSrcPath = filepath.Join(destProjectDir, "src", packagePath, rushCfg.Name)
	if isKotlin {
		mainSrcPath += ".kt"
	} else {
		mainSrcPath += ".java"
	}

	// 5. Rewrite main source file to inject DesignerComponent
	srcBytes, err := os.ReadFile(mainSrcPath)
	if err != nil {
		return "", fmt.Errorf("failed to read main source file: %v", err)
	}
	srcContent := string(srcBytes)

	// M8R4-02: a @DesignerComponent already in the source keeps
	// its iconName only when the file it names migrated into
	// assets/ — otherwise the migrated project fails its first
	// build on the missing icon. The injected annotation below
	// is gated the same way.
	if stripped, dropped := stripMissingRushIconName(srcContent, destProjectDir); dropped != "" {
		fmt.Fprintf(os.Stderr, "warning: @DesignerComponent iconName %q not found in the migrated project — the migrated extension will have no icon\n", dropped)
		srcContent = stripped
	}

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
				// A fractional number (2.5) used to be silently
				// truncated to 2 by int(v); a whole float (2.0)
				// is fine.
				if v != math.Trunc(v) {
					return "", fmt.Errorf("invalid rush.yml: version number %v is not a whole number", v)
				}
				version = int(v)
			case string:
				// An unparsable string ("2.5") used to silently
				// fall back to 1.
				if parsed, err := strconv.Atoi(v); err == nil {
					version = parsed
				} else {
					return "", fmt.Errorf("invalid rush.yml: version number %q is not a whole number", v)
				}
			default:
				return "", fmt.Errorf("invalid rush.yml: version number %v has unexpected type %T", rushCfg.Version.Number, rushCfg.Version.Number)
			}
		}
	}
	versionName := "1.0.0"
	if rushCfg.Version.Name != "" {
		versionName = rushCfg.Version.Name
	}
	description := EscapeJavaString(rushCfg.Description)
	licenseName := EscapeJavaString(rushCfg.License)
	helpUrl := EscapeJavaString(rushCfg.Homepage)
	iconName := rushCfg.Assets.Icon
	if iconName == "" {
		iconName = "icon.png"
	}

	designerComponent := fmt.Sprintf(`@DesignerComponent(
        version = %d,
        versionName = "%s",
        description = "%s"`, version, EscapeJavaString(versionName), description)

	if licenseName != "" {
		designerComponent += fmt.Sprintf(`,
        licenseName = "%s"`, licenseName)
	}
	if helpUrl != "" {
		designerComponent += fmt.Sprintf(`,
        helpUrl = "%s"`, helpUrl)
	}
	// M8R4-02: name the icon only when its file migrated into
	// assets/ — otherwise the migrated project fails its first
	// build on the missing file, despite the "will have no icon"
	// warning in copyRushIcon. Members are joined with a leading
	// comma each, so omitting the last one leaves no trailing
	// comma before ")".
	if rushIconDestExists(destProjectDir, rushCfg.Assets.Icon) {
		designerComponent += fmt.Sprintf(`,
        iconName = "%s"`, EscapeJavaString(iconName))
	}
	designerComponent += "\n)"

	// Check if import needs to be added
	importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
	if isKotlin {
		importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
	}

	lines := strings.Split(srcContent, "\n")
	// Presence checks run on comment- and literal-stripped source:
	// a comment mentioning @DesignerComponent or its import used to
	// count as the real thing, so the injection was skipped and the
	// migrated extension had no annotation at all — and a string
	// literal mentioning either is the same blind spot (D-P2-27).
	codeLines := strings.Split(stripJavaLiterals(stripJavaComments(srcContent)), "\n")
	codeContent := strings.Join(codeLines, "\n")
	importAdded := strings.Contains(codeContent, "annotations.DesignerComponent")
	componentAdded := strings.Contains(codeContent, "@DesignerComponent")

	// The annotation belongs on the component class itself, not on
	// the first class-like line: a helper/inner class declared above
	// it used to get @DesignerComponent while the component got
	// none. Prefer the class named after the extension; fall back to
	// the first class declaration.
	target := -1
	if !componentAdded {
		nameRe := regexp.MustCompile(`\bclass\s+` + regexp.QuoteMeta(rushCfg.Name) + `\b`)
		for i, line := range codeLines {
			if nameRe.MatchString(line) {
				target = i
				break
			}
		}
		if target == -1 {
			for i, line := range codeLines {
				if classLineRe.MatchString(strings.TrimSpace(line)) {
					target = i
					break
				}
			}
		}
		if target == -1 {
			return "", fmt.Errorf("no class declaration found in %s — cannot inject @DesignerComponent", mainSrcPath)
		}
	}

	var newLines []string
	for i, line := range lines {
		if !importAdded && strings.HasPrefix(strings.TrimSpace(codeLines[i]), "import com.google.appinventor.components") {
			newLines = append(newLines, importStr)
			importAdded = true
		}
		if i == target {
			newLines = append(newLines, designerComponent)
		}
		newLines = append(newLines, line)
	}

	// Fallback if no import block was found: insert after the package
	// declaration, or at the top of the file when there is none (a
	// default-package file) — the old code silently added no import
	// in that case, so the injected annotation failed to compile.
	if !importAdded {
		inserted := false
		for i, line := range newLines {
			if strings.HasPrefix(strings.TrimSpace(line), "package ") {
				newLines = append(newLines[:i+1], append([]string{"", importStr}, newLines[i+1:]...)...)
				inserted = true
				break
			}
		}
		if !inserted {
			newLines = append([]string{importStr, ""}, newLines...)
		}
	}

	err = os.WriteFile(mainSrcPath, []byte(strings.Join(newLines, "\n")), 0644)
	if err != nil {
		return "", fmt.Errorf("failed to write main source file: %v", err)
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

	// 6. Gather dependencies
	var projectDeps []string
	seenDeps := make(map[string]bool)
	addDep := func(dep string) {
		key := strings.ToLower(dep)
		if seenDeps[key] {
			return
		}
		seenDeps[key] = true
		projectDeps = append(projectDeps, dep)
	}
	// Add all local jar/aar files from deps folder, including
	// subdirectories (a dep in deps/nested/foo.jar used to be ignored).
	localDeps, err := collectLocalDeps(filepath.Join(destProjectDir, "deps"))
	if err != nil {
		return "", err
	}
	for _, dep := range localDeps {
		addDep(dep)
	}

	// Add remote dependencies from rush.yml (deduped, like Fast). A
	// malformed entry — no ":", not a .jar/.aar — used to be silently
	// dropped, so the migrated project built without a library the
	// author declared.
	for _, dep := range rushCfg.Deps {
		if strings.Contains(dep, ":") || hasExtFold(dep, ".jar") || hasExtFold(dep, ".aar") {
			addDep(dep)
			continue
		}
		return "", fmt.Errorf("malformed dependency %q in rush.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
	}

	minSdk := rushCfg.MinSDK
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}
	if minSdk < 7 {
		minSdk = 7
	}

	// 7. Scaffold config files. proguard comes from the source
	// project's build.release.optimize (default false) — the old code
	// passed nil, which ScaffoldConfigs used to read as true.
	optimize := rushCfg.Build.Release.Optimize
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
		&optimize,
		nil,
		rushCfg.Assets.Other,
		nil,
		"",
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}
