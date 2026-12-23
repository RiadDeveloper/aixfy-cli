package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
	Authors          []string `yaml:"authors"`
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

// fastParsed is fast.yml read exactly: the struct fields the
// migration routes through the scaffold, plus the generic tree
// carrying live pass-through keys and preserved keys.
type fastParsed struct {
	cfg           FastConfig
	yml           *migrateYML
	extras        *ScaffoldExtras
	authors       []string
	provided      []string
	minSdkSet     bool
	versionSet    bool
	kotlinSet     bool // kotlin: declared at all
	kotlinVersion string
}

// parseFastYML reads fast.yml however it was written. Known
// Fast keys map to their Aixfy equivalents (including the
// premium keys: compile_sdk, target_platform, excludes,
// shared_deps, xmls, app_assets, override, jni_libs/target_abis
// -> native:, java_home, resolver, xtend, ...), keys with no
// Aixfy equivalent (default_args — Fast's CLI-flags key, not
// Aixfy's method-defaults key — R8_fullMode, shader, minimizer,
// aars, manifests, mock_js/css) are preserved as comments in
// aixfy.yml with a loud warning, and unknown keys likewise.
// Nothing is silently dropped or silently changed.
func parseFastYML(data []byte) (*fastParsed, error) {
	m, err := parseMigrateYML(data, "fast.yml")
	if err != nil {
		return nil, err
	}
	aliases := map[string]string{}
	kinds := map[string]ymlKind{}
	add := func(key string, kind ymlKind) {
		aliases[strings.ToLower(key)] = key
		kinds[key] = kind
	}
	add("author", kindString)
	add("authors", kindList)
	add("version", kindString)
	add("min_sdk", kindInt)
	add("proguard", kindBool)
	add("R8", kindBool)
	add("desugar", kindBool)
	add("desugar_dex", kindBool)
	add("gen_docs", kindBool)
	add("shadow_blocks", kindBool)
	add("auto_version", kindBool)
	add("deannonate", kindBool)
	add("filter_mit_classes", kindBool)
	add("omit_provided_classes", kindBool)
	add("dependencies", kindList)
	add("deps", kindList)
	add("compile_time", kindList)
	add("provided_dependencies", kindList)
	add("repositories", kindList)
	add("assets", kindList)
	add("kotlin", kindAny)
	add("kotlin_version", kindString)
	add("jni_libs", kindList)
	add("target_abis", kindAny)
	add("description", kindString)
	add("default_args", kindAny)
	add("R8_fullMode", kindAny)
	add("shader", kindAny)
	add("minimizer", kindAny)
	add("aars", kindAny)
	add("manifests", kindAny)
	add("mock_js", kindAny)
	add("mock_css", kindAny)
	add("apply_rules", kindAny)
	add("desugar_core", kindAny)
	add("fastguard", kindAny)
	add("syntax", kindAny)
	for key, kind := range aixfyPassthrough {
		add(key, kind)
	}
	if err := m.normalize(aliases, kinds); err != nil {
		return nil, err
	}

	fp := &fastParsed{yml: m, extras: &ScaffoldExtras{}}
	handled := map[string]bool{
		"author": true, "authors": true, "version": true,
		"min_sdk": true, "proguard": true, "dependencies": true,
		"deps": true, "compile_time": true,
		"provided_dependencies": true, "repositories": true,
		"assets": true, "kotlin": true, "kotlin_version": true,
		"desugar": true, "jni_libs": true, "target_abis": true,
	}

	// Keys with no Aixfy equivalent: preserved verbatim, warned.
	m.preserve("description", "Aixfy reads the description from @DesignerComponent in the source")
	m.preserve("default_args", "Fast's default_args means CLI flags for build/sync; Aixfy's default_args means method-parameter defaults — not carried live")
	m.preserve("R8_fullMode", "Aixfy's R8 has no fullMode setting")
	m.preserve("shader", "Aixfy's equivalent is relocate: (package names); the shader format is not carried live")
	m.preserve("minimizer", "Aixfy has no minimizer setting")
	m.preserve("aars", "attach the .aar through dependencies: or shared_deps: instead")
	m.preserve("manifests", "Aixfy merges src/AndroidManifest.xml and AAR manifests itself")
	m.preserve("mock_js", "Aixfy has no mock_js setting")
	m.preserve("mock_css", "Aixfy has no mock_css setting")

	// Renamed equivalents, with conflict checks.
	renameBool := func(from, to string) {
		node := m.get(from)
		if node == nil {
			return
		}
		if err := coerceNode(node, kindBool, m.label, from); err != nil {
			m.preserve(from, err.Error())
			return
		}
		if existing := m.get(to); existing != nil {
			ev, _ := nodeBool(existing)
			nv, _ := nodeBool(node)
			if ev != nv {
				m.preserve(from, fmt.Sprintf("conflicts with %s: %t already in fast.yml", to, ev))
			} else {
				mapDelete(m.root, from)
				m.note("fast.yml %s and %s agree (%t) — migrated as %s", from, to, nv, to)
			}
			return
		}
		mapDelete(m.root, from)
		mapSet(m.root, to, node)
		m.note("fast.yml %s migrated as Aixfy %s", from, to)
	}
	renameBool("omit_provided_classes", "filter_mit_classes")
	renameBool("apply_rules", "collect_rules")
	renameBool("desugar_core", "desugar_jdk_libs")
	renameBool("fastguard", "obfuscate_strings")

	// syntax: <java level> -> java_version (11/17/21 only in Aixfy).
	if node := m.get("syntax"); node != nil {
		if err := coerceNode(node, kindInt, m.label, "syntax"); err != nil {
			m.preserve("syntax", err.Error())
		} else if v, _ := nodeInt(node); v == 8 {
			mapDelete(m.root, "syntax")
			m.note("fast.yml syntax: 8 is Aixfy's default Java level — no java_version written")
		} else if v == 11 || v == 17 || v == 21 {
			if m.get("java_version") != nil {
				m.preserve("syntax", "java_version is also set in fast.yml")
			} else {
				mapDelete(m.root, "syntax")
				mapSet(m.root, "java_version", node)
				m.note("fast.yml syntax: %d migrated as Aixfy java_version: %d", v, v)
			}
		} else {
			m.preserve("syntax", fmt.Sprintf("Aixfy java_version accepts only 11, 17 or 21, not %d", v))
		}
	}

	// jni_libs / target_abis -> native: (Fast lists .so files
	// relative to assets/, Aixfy lists project-relative paths
	// with the ABI as parent directory).
	if m.get("jni_libs") != nil || m.get("target_abis") != nil {
		native := m.get("native")
		if native != nil && !isNullNode(native) && native.Kind != yaml.MappingNode {
			m.preserve("jni_libs", "native: is also set and is not a mapping")
			m.preserve("target_abis", "native: is also set and is not a mapping")
		} else {
			if native == nil || isNullNode(native) {
				native = emptyMapping()
				mapSet(m.root, "native", native)
			}
			if jni := m.get("jni_libs"); jni != nil {
				items, _ := nodeList(jni)
				for i, it := range items {
					if !strings.HasPrefix(it, "assets/") && !strings.HasPrefix(it, "../") && !filepath.IsAbs(it) {
						items[i] = "assets/" + it
					}
				}
				if mapGet(native, "jni_libs") != nil {
					m.preserve("jni_libs", "native.jni_libs is also set in fast.yml")
				} else {
					mapSet(native, "jni_libs", listNode(items))
					mapDelete(m.root, "jni_libs")
					m.note("fast.yml jni_libs migrated as Aixfy native.jni_libs (paths now assets/-prefixed)")
				}
			}
			if abis := m.get("target_abis"); abis != nil {
				items, ok := nodeList(abis)
				if !ok {
					m.preserve("target_abis", "must be a list or a comma-separated string")
				} else if mapGet(native, "target_abis") != nil {
					m.preserve("target_abis", "native.target_abis is also set in fast.yml")
				} else {
					mapSet(native, "target_abis", listNode(splitCommaList(items)))
					mapDelete(m.root, "target_abis")
					m.note("fast.yml target_abis migrated as Aixfy native.target_abis")
				}
			}
		}
	}

	// kotlin: bool, quoted bool, or {enabled, compiler_version}.
	if node := m.get("kotlin"); node != nil && !isNullNode(node) {
		fp.kotlinSet = true
		switch node.Kind {
		case yaml.MappingNode:
			if err := m.preserveNested("kotlin", map[string]string{
				"enabled": "enabled", "compiler_version": "compiler_version",
			}, map[string]ymlKind{"enabled": kindBool, "compiler_version": kindString}); err != nil {
				return nil, err
			}
			if v, ok := nodeBool(mapGet(node, "enabled")); ok {
				fp.cfg.Kotlin = v
			} else {
				fp.cfg.Kotlin = true // a map means on, like Aixfy
			}
			if v, ok := nodeString(mapGet(node, "compiler_version")); ok {
				fp.kotlinVersion = v
			}
		default:
			if err := coerceNode(node, kindBool, m.label, "kotlin"); err != nil {
				return nil, err
			}
			fp.cfg.Kotlin, _ = nodeBool(node)
		}
	}
	if v, ok := nodeString(m.get("kotlin_version")); ok {
		if fp.kotlinVersion != "" && fp.kotlinVersion != v {
			m.preserve("kotlin_version", fmt.Sprintf("conflicts with kotlin.compiler_version: %s", fp.kotlinVersion))
		} else {
			fp.kotlinVersion = v
		}
	}

	// Scalar/list fields routed through the scaffold.
	if v, ok := nodeString(m.get("author")); ok && strings.TrimSpace(v) != "" {
		fp.authors = append(fp.authors, v)
	}
	if items, ok := nodeList(m.get("authors")); ok {
		fp.authors = append(fp.authors, items...)
	}
	fp.cfg.Author = ""
	if len(fp.authors) > 0 {
		fp.cfg.Author = fp.authors[0]
	}
	if v, ok := nodeString(m.get("version")); ok && strings.TrimSpace(v) != "" {
		fp.cfg.Version = v
		fp.versionSet = true
	}
	if v, ok := nodeInt(m.get("min_sdk")); ok {
		if v < 1 || v > 37 {
			return nil, fmt.Errorf("invalid fast.yml: min_sdk %d is out of range (1-37)", v)
		}
		fp.cfg.MinSDK = v
		fp.minSdkSet = true
	}
	if v, ok := nodeBool(m.get("proguard")); ok {
		vv := v
		fp.cfg.Proguard = &vv
	}
	deps, _ := nodeList(m.get("dependencies"))
	extraDeps, _ := nodeList(m.get("deps"))
	fp.cfg.Dependencies = append(deps, extraDeps...)
	compileTime, _ := nodeList(m.get("compile_time"))
	providedDeps, _ := nodeList(m.get("provided_dependencies"))
	fp.provided = append(compileTime, providedDeps...)
	fp.cfg.Repositories, _ = nodeList(m.get("repositories"))
	fp.cfg.Assets, _ = nodeList(m.get("assets"))

	// Boolean build settings + desugar.
	m.boolExtras(fp.extras, handled)
	fp.cfg.R8 = fp.extras.R8
	fp.cfg.DesugarDex = fp.extras.DesugarDex
	fp.cfg.GenDocs = fp.extras.GenDocs
	fp.cfg.ShadowBlocks = fp.extras.ShadowBlocks
	fp.cfg.AutoVersion = fp.extras.AutoVersion
	fp.cfg.Deannonate = fp.extras.Deannonate
	fp.cfg.FilterMitClasses = fp.extras.FilterMitClasses
	if v, ok := nodeBool(m.get("desugar")); ok {
		vv := v
		fp.extras.Desugar = &vv
	} else if fp.extras.DesugarDex != nil {
		// desugar_dex drives desugar in Aixfy's loader too.
		fp.extras.Desugar = fp.extras.DesugarDex
	} else {
		// Fast's desugar_dex defaults to true; carry that
		// default explicitly instead of Aixfy's false.
		on := true
		fp.extras.DesugarDex = &on
		fp.extras.Desugar = &on
		m.note("fast.yml declares no desugar_dex — Fast's default (true) carried into aixfy.yml")
	}

	if fp.minSdkSet {
		m.minSdk = fp.cfg.MinSDK
	} else {
		m.minSdk = 14
	}
	if bad := validRepositories(fp.cfg.Repositories); bad != "" {
		m.preserve("repositories", fmt.Sprintf("entry %q is not an http(s):// or file:// URL Aixfy accepts", bad))
		fp.cfg.Repositories = nil
	}
	if err := m.finish(handled); err != nil {
		return nil, err
	}
	return fp, nil
}

var designerVersionNameRe = regexp.MustCompile(`versionName\s*=\s*"([^"]*)"`)

// annotationVersionName finds @DesignerComponent's versionName
// in the migrated sources, so a fast.yml with no version: does
// not silently invent 1.0.0 next to a source that already
// declares its version (LabelView: versionName = "1.1").
func annotationVersionName(srcDir string) string {
	found := ""
	_ = filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || found != "" {
			return nil
		}
		if !hasExtFold(d.Name(), ".java") && !hasExtFold(d.Name(), ".kt") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		code := stripJavaLiterals(stripJavaComments(string(data)))
		idx := strings.Index(code, "@DesignerComponent")
		if idx < 0 {
			return nil
		}
		end := idx + 4096
		if end > len(data) {
			end = len(data)
		}
		if mm := designerVersionNameRe.FindSubmatch(data[idx:end]); mm != nil {
			found = string(mm[1])
		}
		return nil
	})
	return found
}

// MigrateFast migrates a legacy FAST extension project to the AIXFY layout.
func MigrateFast(fastYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (dest string, err error) {
	// 1. Read and parse fast.yml exactly, before moving anything.
	data, err := os.ReadFile(fastYmlPath)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %v", filepath.Base(fastYmlPath), err)
	}
	fp, err := parseFastYML(data)
	if err != nil {
		return "", err
	}
	fastCfg := fp.cfg
	ymlName := filepath.Base(fastYmlPath)

	sourceDir := filepath.Dir(fastYmlPath)
	projectName := filepath.Base(sourceDir)

	var destProjectDir string
	var srcSrc, srcAssets, srcDeps, srcOut string

	if inPlace {
		destProjectDir = sourceDir
		backupDir := filepath.Join(sourceDir, "Fast-LegacySource")

		if err := checkBackupDirFree(backupDir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Fast-LegacySource folder: %v", err)
		}

		subDirs := []string{"src", "assets", "deps", "out"}
		if err := copyBackupSubDirs(sourceDir, backupDir, subDirs); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("%v (nothing was moved; the original project is untouched)", err)
		}
		if err := CopyFile(fastYmlPath, filepath.Join(backupDir, ymlName)); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("failed to backup %s: %v (nothing was moved; the original project is untouched)", ymlName, err)
		}

		scaffoldPreexisting := snapshotScaffoldTargets(sourceDir)
		defer func() {
			if err != nil {
				if rerr := rollbackInPlaceMigration(sourceDir, backupDir, ymlName, scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()

		for _, d := range subDirs {
			p := filepath.Join(sourceDir, d)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				if err := os.RemoveAll(p); err != nil {
					return "", fmt.Errorf("failed to remove original directory %s after backup: %v", d, err)
				}
			}
		}
		if err := os.Remove(fastYmlPath); err != nil {
			return "", fmt.Errorf("failed to remove original %s after backup: %v", ymlName, err)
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
	// cpp/ (native), res/, aidl/, jni/, xml/, app_assets/ ride
	// along out of place; anything else left behind is named.
	if err := copyExtraProjectDirs(sourceDir, destProjectDir, ymlName); err != nil {
		return "", err
	}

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

	// Dependencies: local jars/aars plus declared coordinates,
	// de-duplicated exactly (case variants are different
	// libraries/files and both stay).
	var projectDeps []string
	seenDeps := make(map[string]bool)
	addDep := func(dep string) {
		if seenDeps[dep] {
			return
		}
		seenDeps[dep] = true
		projectDeps = append(projectDeps, dep)
	}
	localDeps, err := collectLocalDeps(filepath.Join(destProjectDir, "deps"))
	if err != nil {
		return "", err
	}
	for _, dep := range localDeps {
		addDep(dep)
	}
	for _, dep := range fastCfg.Dependencies {
		if strings.Contains(dep, ":") || hasExtFold(dep, ".jar") || hasExtFold(dep, ".aar") {
			addDep(dep)
			continue
		}
		return "", fmt.Errorf("malformed dependency %q in fast.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
	}
	var providedDeps []string
	seenProvided := make(map[string]bool)
	for _, dep := range fp.provided {
		if !strings.Contains(dep, ":") && !hasExtFold(dep, ".jar") && !hasExtFold(dep, ".aar") {
			return "", fmt.Errorf("malformed compile_time/provided dependency %q in fast.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
		}
		if !seenProvided[dep] {
			seenProvided[dep] = true
			providedDeps = append(providedDeps, dep)
		}
	}

	minSdk := fastCfg.MinSDK
	if !fp.minSdkSet {
		minSdk = 14 // Fast's documented default
		fp.yml.note("fast.yml declares no min_sdk — Fast's default (14) carried into aixfy.yml")
	}
	if minSdkOverride > 0 {
		if minSdkOverride != minSdk {
			fp.yml.note("--min-sdk %d overrides fast.yml min_sdk %d", minSdkOverride, minSdk)
		}
		minSdk = minSdkOverride
	}

	// .xtend sources need xtend: true live, or the first build
	// fails on them; add it loudly when the sources demand it.
	hasXtend := false
	_ = filepath.Walk(filepath.Join(destProjectDir, "src"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && hasExtFold(info.Name(), ".xtend") {
			hasXtend = true
		}
		return nil
	})
	if hasXtend {
		xtendLive := false
		for _, line := range fp.yml.live {
			if strings.HasPrefix(line, "xtend:") {
				xtendLive = true
			}
		}
		if !xtendLive {
			fp.extras.LiveLines = append(fp.extras.LiveLines, "xtend: true")
			fp.yml.note("src/ holds .xtend files but fast.yml does not enable xtend — migrated with xtend: true")
		}
	}

	isKotlin := fastCfg.Kotlin
	hasKt := false
	_ = filepath.Walk(filepath.Join(destProjectDir, "src"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && hasExtFold(info.Name(), ".kt") {
			hasKt = true
		}
		return nil
	})
	if hasKt && !isKotlin {
		if fp.kotlinSet {
			fp.yml.note("fast.yml says kotlin: false but src/ holds .kt files — migrated as a Kotlin project")
		}
		isKotlin = true
	}
	kotlinVersion := fp.kotlinVersion
	if kotlinVersion != "" && !isKotlin {
		// A live kotlin_version alone would switch Kotlin ON in
		// Aixfy's loader; preserve the pin instead.
		fp.yml.preserveNode("kotlin_version", "kotlin_version", stringNode(kotlinVersion),
			"Kotlin is not enabled in this project; a live pin would switch it on")
		fmt.Fprintf(os.Stderr, "warning: fast.yml kotlin_version %q preserved as a comment in aixfy.yml (Kotlin not enabled)\n", kotlinVersion)
		kotlinVersion = ""
	} else if kotlinVersion != "" && !validKotlinPin(kotlinVersion) {
		fp.yml.preserveNode("kotlin_version", "kotlin_version", stringNode(kotlinVersion),
			fmt.Sprintf("Aixfy's bundled Kotlin compiler is %s and rejects this pin; the bundled version is used", DefaultKtVersion))
		fmt.Fprintf(os.Stderr, "warning: fast.yml kotlin_version %q cannot be used by Aixfy's bundled Kotlin %s — preserved as a comment in aixfy.yml, bundled version used\n", kotlinVersion, DefaultKtVersion)
		kotlinVersion = ""
	}

	// Version: declared, else the source annotation's, else
	// 1.0.0 — each fallback said out loud.
	version := fastCfg.Version
	annVersion := annotationVersionName(filepath.Join(destProjectDir, "src"))
	if !fp.versionSet {
		if annVersion != "" {
			version = annVersion
			fp.yml.note("fast.yml declares no version — using @DesignerComponent versionName %q from the source", annVersion)
		} else {
			version = "1.0.0"
			fp.yml.note("fast.yml declares no version and the source has no versionName — aixfy.yml version set to 1.0.0")
		}
	} else if annVersion != "" && annVersion != version {
		fp.yml.note("fast.yml version %q differs from @DesignerComponent versionName %q — both kept as written", version, annVersion)
	}

	// Declared assets that are not in assets/ will fail the
	// first build; say so now instead of silently carrying a
	// broken list.
	for _, a := range fastCfg.Assets {
		if _, err := os.Stat(filepath.Join(destProjectDir, "assets", filepath.FromSlash(a))); err != nil {
			fmt.Fprintf(os.Stderr, "warning: fast.yml assets entry %q not found in the migrated assets/ — the first build will fail on it\n", a)
		}
	}

	// Fast allows proguard + R8 together; Aixfy runs one
	// shrinker, so R8 wins and proguard is written false.
	proguard := fastCfg.Proguard
	if fp.extras.R8 != nil && *fp.extras.R8 && proguard != nil && *proguard {
		off := false
		proguard = &off
		fmt.Fprintln(os.Stderr, "note: fast.yml had both proguard: true and R8: true — migrated with R8 only (Aixfy runs one shrinker)")
	}

	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		fp.authors,
		version,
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
		kotlinVersion,
		fp.yml.extras(fp.extras),
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}
	return destProjectDir, nil
}
