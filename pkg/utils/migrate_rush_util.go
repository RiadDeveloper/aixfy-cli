package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// RushConfig represents the structure of rush.yml (both the
// Rush 1 shape — name/version{number,name}/build/assets{icon,
// other}/deps — and the Rush 2 shape — version scalar, assets
// list, dependencies, libraries, repositories, kotlin map).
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
		fmt.Fprintf(os.Stderr, "warning: assets.icon %q is a URL — no local icon file to copy; the migrated extension will have no icon (the URL is preserved in aixfy.yml)\n", icon)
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

// rushParsed is rush.yml read exactly (Rush 1 and Rush 2
// shapes), with live pass-through and preserved keys in the
// generic tree.
type rushParsed struct {
	cfg           RushConfig
	yml           *migrateYML
	extras        *ScaffoldExtras
	authors       []string
	deps          []string
	provided      []string
	repositories  []string
	assetsOther   []string
	version       int
	versionName   string
	versionSet    bool
	minSdkSet     bool
	kotlinVersion string
	kotlinOn      bool
	proguard      *bool
	rush2         bool
}

// parseRushYML reads rush.yml however it was written. Rush 1
// keys (name, version{number,name}, build.release.optimize,
// build.kotlin.enable, assets{icon,other}, deps) and Rush 2
// keys (version scalar, assets list, dependencies, libraries
// placement map, repositories, kotlin{compiler_version},
// desugar, original_names, provided_dependencies) all map to
// Aixfy; anything else Aixfy understands is written live, and
// anything it does not is preserved as a comment in aixfy.yml
// with a loud warning. Nothing is silently dropped.
func parseRushYML(data []byte) (*rushParsed, error) {
	m, err := parseMigrateYML(data, "rush.yml")
	if err != nil {
		return nil, err
	}
	aliases := map[string]string{}
	kinds := map[string]ymlKind{}
	add := func(key string, kind ymlKind) {
		aliases[strings.ToLower(key)] = key
		kinds[key] = kind
	}
	add("name", kindString)
	add("description", kindString)
	add("min_sdk", kindInt)
	add("version", kindAny)
	add("authors", kindList)
	add("author", kindString)
	add("build", kindAny)
	add("assets", kindAny)
	add("deps", kindList)
	add("dependencies", kindList)
	add("libraries", kindAny)
	add("repositories", kindList)
	add("kotlin", kindAny)
	add("kotlin_version", kindString)
	add("desugar", kindBool)
	add("proguard", kindBool)
	add("R8", kindBool)
	add("gen_docs", kindBool)
	add("shadow_blocks", kindBool)
	add("auto_version", kindBool)
	add("deannonate", kindBool)
	add("desugar_dex", kindBool)
	add("filter_mit_classes", kindBool)
	add("provided_dependencies", kindList)
	add("compile_time", kindList)
	add("jni_libs", kindList)
	add("target_abis", kindAny)
	for key, kind := range aixfyPassthrough {
		add(key, kind)
	}
	if err := m.normalize(aliases, kinds); err != nil {
		return nil, err
	}

	rp := &rushParsed{yml: m, extras: &ScaffoldExtras{}, version: 1, versionName: "1.0.0"}
	handled := map[string]bool{
		"name": true, "description": true, "min_sdk": true,
		"version": true, "authors": true, "author": true,
		"build": true, "assets": true, "deps": true,
		"dependencies": true, "libraries": true,
		"repositories": true, "kotlin": true,
		"kotlin_version": true, "desugar": true, "proguard": true,
		"provided_dependencies": true, "compile_time": true,
		"jni_libs": true, "target_abis": true,
	}

	rp.cfg.Name, _ = nodeString(m.get("name"))
	rp.cfg.Description, _ = nodeString(m.get("description"))
	rp.cfg.Homepage, _ = nodeString(m.get("homepage"))
	rp.cfg.License, _ = nodeString(m.get("license"))
	if v, ok := nodeString(m.get("author")); ok && strings.TrimSpace(v) != "" {
		rp.authors = append(rp.authors, v)
	}
	if items, ok := nodeList(m.get("authors")); ok {
		rp.authors = append(rp.authors, items...)
	}
	rp.cfg.Authors = rp.authors
	if v, ok := nodeInt(m.get("min_sdk")); ok {
		if v < 1 || v > 37 {
			return nil, fmt.Errorf("invalid rush.yml: min_sdk %d is out of range (1-37)", v)
		}
		rp.cfg.MinSDK = v
		rp.minSdkSet = true
	}
	rp.repositories, _ = nodeList(m.get("repositories"))
	deps, _ := nodeList(m.get("dependencies"))
	legacyDeps, _ := nodeList(m.get("deps"))
	rp.deps = append(deps, legacyDeps...)
	providedDeps, _ := nodeList(m.get("provided_dependencies"))
	compileTime, _ := nodeList(m.get("compile_time"))
	rp.provided = append(providedDeps, compileTime...)
	if m.get("dependencies") != nil || m.get("libraries") != nil || m.get("desugar") != nil || m.get("original_names") != nil {
		rp.rush2 = true
	}

	// version: Rush 1 map {number, name} or Rush 2 scalar.
	if node := m.get("version"); node != nil && !isNullNode(node) {
		rp.versionSet = true
		if node.Kind == yaml.MappingNode {
			if err := m.preserveNested("version", map[string]string{
				"number": "number", "name": "name",
			}, map[string]ymlKind{"name": kindString}); err != nil {
				return nil, err
			}
			if v, ok := nodeString(mapGet(node, "name")); ok && v != "" {
				rp.versionName = v
				rp.cfg.Version.Name = v
			}
			if num := mapGet(node, "number"); num != nil && !isNullNode(num) {
				rp.cfg.Version.Number = num.Value
				if strings.EqualFold(num.Value, "auto") {
					on := true
					rp.extras.AutoVersion = &on
					m.note("rush.yml version number is \"auto\" — migrated with auto_version: true")
				} else if err := coerceNode(num, kindInt, m.label, "version.number"); err != nil {
					return nil, err
				} else {
					rp.version, _ = nodeInt(num)
				}
			}
		} else if node.Kind == yaml.ScalarNode {
			rp.rush2 = true
			rp.versionName = node.Value
			rp.cfg.Version.Name = node.Value
			m.note("rush.yml version %q carried into aixfy.yml; @DesignerComponent version stays %d (Rush derives the numeric version itself)", rp.versionName, rp.version)
		} else {
			return nil, fmt.Errorf("invalid rush.yml: version must be a value like '1.2.0' or a mapping with number/name")
		}
	}

	// assets: Rush 1 map {icon, other} or Rush 2 list.
	if node := m.get("assets"); node != nil && !isNullNode(node) {
		if node.Kind == yaml.MappingNode {
			if err := m.preserveNested("assets", map[string]string{
				"icon": "icon", "other": "other",
			}, map[string]ymlKind{"icon": kindString, "other": kindList}); err != nil {
				return nil, err
			}
			rp.cfg.Assets.Icon, _ = nodeString(mapGet(node, "icon"))
			rp.assetsOther, _ = nodeList(mapGet(node, "other"))
		} else {
			rp.rush2 = true
			if err := coerceNode(node, kindList, m.label, "assets"); err != nil {
				return nil, err
			}
			rp.assetsOther, _ = nodeList(node)
		}
		rp.cfg.Assets.Other = rp.assetsOther
	}

	// build: Rush 1 {release: {optimize}, kotlin: {enable}}.
	optimizeSet := false
	if node := m.get("build"); node != nil && !isNullNode(node) {
		if node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("invalid rush.yml: build must be a mapping")
		}
		if err := m.preserveNested("build", map[string]string{
			"release": "release", "kotlin": "kotlin",
		}, map[string]ymlKind{}); err != nil {
			return nil, err
		}
		for _, sub := range []string{"release", "kotlin"} {
			subNode := mapGet(node, sub)
			if subNode == nil || isNullNode(subNode) {
				continue
			}
			if subNode.Kind != yaml.MappingNode {
				return nil, fmt.Errorf("invalid rush.yml: build.%s must be a mapping", sub)
			}
			known := map[string]string{"optimize": "optimize"}
			subKinds := map[string]ymlKind{"optimize": kindBool}
			if sub == "kotlin" {
				known = map[string]string{"enable": "enable", "compiler_version": "compiler_version"}
				subKinds = map[string]ymlKind{"enable": kindBool, "compiler_version": kindString}
			}
			if err := m.normalizeMap(subNode, "build."+sub, known, subKinds); err != nil {
				return nil, err
			}
			var unknown []*yaml.Node
			for i := 0; i+1 < len(subNode.Content); i += 2 {
				if _, ok := known[strings.ToLower(subNode.Content[i].Value)]; !ok {
					unknown = append(unknown, subNode.Content[i], subNode.Content[i+1])
				}
			}
			if len(unknown) > 0 {
				inner := emptyMapping()
				inner.Content = unknown
				mid := emptyMapping()
				mid.Content = []*yaml.Node{stringNode(sub), inner}
				m.preserveNode("build."+sub, "build", mid, "unknown sub-key(s) under build."+sub)
			}
		}
		if rel := mapGet(node, "release"); rel != nil {
			if v, ok := nodeBool(mapGet(rel, "optimize")); ok {
				rp.cfg.Build.Release.Optimize = v
				optimizeSet = true
			}
		}
		if kt := mapGet(node, "kotlin"); kt != nil {
			if v, ok := nodeBool(mapGet(kt, "enable")); ok {
				rp.cfg.Build.Kotlin.Enable = v
				rp.kotlinOn = v
			}
			if v, ok := nodeString(mapGet(kt, "compiler_version")); ok {
				rp.kotlinVersion = v
			}
		}
	}

	// kotlin: bool or {enabled, compiler_version} (Rush 2).
	if node := m.get("kotlin"); node != nil && !isNullNode(node) {
		if node.Kind == yaml.MappingNode {
			rp.rush2 = true
			if err := m.preserveNested("kotlin", map[string]string{
				"enabled": "enabled", "compiler_version": "compiler_version",
			}, map[string]ymlKind{"enabled": kindBool, "compiler_version": kindString}); err != nil {
				return nil, err
			}
			if v, ok := nodeBool(mapGet(node, "enabled")); ok {
				rp.kotlinOn = v
			} else {
				rp.kotlinOn = true
			}
			if v, ok := nodeString(mapGet(node, "compiler_version")); ok {
				rp.kotlinVersion = v
			}
		} else {
			if err := coerceNode(node, kindBool, m.label, "kotlin"); err != nil {
				return nil, err
			}
			rp.kotlinOn, _ = nodeBool(node)
		}
	}
	if v, ok := nodeString(m.get("kotlin_version")); ok {
		if rp.kotlinVersion != "" && rp.kotlinVersion != v {
			m.preserve("kotlin_version", fmt.Sprintf("conflicts with kotlin.compiler_version: %s", rp.kotlinVersion))
		} else {
			rp.kotlinVersion = v
		}
	}

	// libraries: Rush 2 placement map group:artifact ->
	// exclude|provided|shared|private.
	if node := m.get("libraries"); node != nil && !isNullNode(node) {
		if node.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("invalid rush.yml: libraries must be a mapping of group:artifact to exclude/provided/shared/private")
		}
		findDep := func(ga string) string {
			for _, d := range rp.deps {
				parts := strings.Split(d, ":")
				if len(parts) >= 2 && parts[0]+":"+parts[1] == ga {
					return d
				}
				if d == ga {
					return d
				}
			}
			return ""
		}
		appendLiveList := func(key, item string) {
			existing := m.get(key)
			var items []string
			if existing != nil {
				items, _ = nodeList(existing)
			}
			for _, it := range items {
				if it == item {
					return
				}
			}
			mapSet(m.root, key, listNode(append(items, item)))
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			ga := node.Content[i].Value
			placement := strings.ToLower(strings.TrimSpace(node.Content[i+1].Value))
			single := emptyMapping()
			single.Content = []*yaml.Node{stringNode(ga), cloneNode(node.Content[i+1])}
			switch placement {
			case "exclude":
				appendLiveList("excludes", ga)
				m.note("rush.yml libraries %s: exclude migrated as Aixfy excludes", ga)
			case "provided":
				if dep := findDep(ga); dep != "" {
					rp.deps = removeString(rp.deps, dep)
					rp.provided = append(rp.provided, dep)
					m.note("rush.yml libraries %s: provided migrated as a provided dependency (%s)", ga, dep)
				} else {
					m.preserveNode("libraries."+ga, "libraries", single, "no matching dependency to move to provided_dependencies")
				}
			case "shared":
				if dep := findDep(ga); dep != "" {
					appendLiveList("shared_deps", dep)
					m.note("rush.yml libraries %s: shared migrated as Aixfy shared_deps (%s)", ga, dep)
				} else {
					m.preserveNode("libraries."+ga, "libraries", single, "no matching dependency to add to shared_deps")
				}
			case "private":
				m.preserveNode("libraries."+ga, "libraries", single,
					"Rush private placement (relocated under the extension package) has no direct Aixfy equivalent; see relocate:")
				m.note("rush.yml libraries %s: private placement is not carried live — preserved in aixfy.yml; Aixfy merges the library unrelocated unless you add relocate: packages", ga)
			default:
				m.preserveNode("libraries."+ga, "libraries", single, "unknown placement "+placement)
			}
		}
	}

	// jni_libs / target_abis -> native:, as in Fast.
	if m.get("jni_libs") != nil || m.get("target_abis") != nil {
		native := m.get("native")
		if native == nil || isNullNode(native) {
			native = emptyMapping()
			mapSet(m.root, "native", native)
		}
		if native.Kind == yaml.MappingNode {
			if jni := m.get("jni_libs"); jni != nil && mapGet(native, "jni_libs") == nil {
				items, _ := nodeList(jni)
				for i, it := range items {
					if !strings.HasPrefix(it, "assets/") && !strings.HasPrefix(it, "../") && !filepath.IsAbs(it) {
						items[i] = "assets/" + it
					}
				}
				mapSet(native, "jni_libs", listNode(items))
				mapDelete(m.root, "jni_libs")
			}
			if abis := m.get("target_abis"); abis != nil && mapGet(native, "target_abis") == nil {
				if items, ok := nodeList(abis); ok {
					mapSet(native, "target_abis", listNode(splitCommaList(items)))
					mapDelete(m.root, "target_abis")
				}
			}
		}
	}

	// Boolean settings, desugar, shrinker choice.
	m.boolExtras(rp.extras, handled)
	if v, ok := nodeBool(m.get("desugar")); ok {
		vv := v
		rp.extras.Desugar = &vv
	}
	if v, ok := nodeBool(m.get("proguard")); ok {
		vv := v
		rp.proguard = &vv
	}
	if optimizeSet {
		opt := rp.cfg.Build.Release.Optimize
		if rp.proguard != nil && *rp.proguard != opt {
			m.note("rush.yml build.release.optimize (%t) and proguard (%t) disagree — proguard kept", opt, *rp.proguard)
		} else if rp.proguard == nil {
			rp.proguard = &opt
		}
	}
	if rp.rush2 && rp.extras.R8 == nil && rp.proguard == nil {
		// Rush 2 shrinks with R8 in every build.
		on, off := true, false
		rp.extras.R8 = &on
		rp.proguard = &off
		m.note("Rush 2 shrinks with R8 in every build — migrated with R8: true")
	}
	if rp.extras.R8 != nil && *rp.extras.R8 && rp.proguard != nil && *rp.proguard {
		off := false
		rp.proguard = &off
		m.note("rush.yml had both proguard: true and R8: true — migrated with R8 only (Aixfy runs one shrinker)")
	}
	if rp.proguard == nil {
		off := false
		rp.proguard = &off
	}

	if rp.version < 1 {
		return nil, fmt.Errorf("invalid rush.yml: version number %d must be at least 1", rp.version)
	}
	if rp.minSdkSet {
		m.minSdk = rp.cfg.MinSDK
	} else {
		m.minSdk = 7
	}
	if bad := validRepositories(rp.repositories); bad != "" {
		m.preserve("repositories", fmt.Sprintf("entry %q is not an http(s):// or file:// URL Aixfy accepts", bad))
		rp.repositories = nil
	}
	if err := m.finish(handled); err != nil {
		return nil, err
	}
	return rp, nil
}

func removeString(items []string, target string) []string {
	out := items[:0]
	for _, it := range items {
		if it != target {
			out = append(out, it)
		}
	}
	return out
}

var (
	extensionAnnRe = regexp.MustCompile(`(?s)@Extension\s*\((.*?)\)\s*\n`)
	extensionStrRe = regexp.MustCompile(`"([^"]*)"`)
)

// rushExtensionAnnotation extracts description/icon from a Rush
// 2 @Extension(...) annotation and returns the source with the
// annotation (and its import) removed, so the migrated source
// compiles against Aixfy's annotations. ok is false when the
// file carries no @Extension.
func rushExtensionAnnotation(src string) (desc, icon, cleaned string, ok bool) {
	code := stripJavaLiterals(stripJavaComments(src))
	idx := strings.Index(code, "@Extension")
	if idx < 0 {
		return "", "", src, false
	}
	rest := src[idx:]
	mm := extensionAnnRe.FindStringSubmatch(rest)
	if mm == nil {
		// Bare @Extension with no arguments.
		cleaned = src[:idx] + strings.TrimPrefix(rest, "@Extension")
		return "", "", stripExtensionImport(cleaned), true
	}
	args := mm[1]
	if dm := regexp.MustCompile(`description\s*=\s*"([^"]*)"`).FindStringSubmatch(args); dm != nil {
		desc = dm[1]
	}
	if im := regexp.MustCompile(`icon\s*=\s*"([^"]*)"`).FindStringSubmatch(args); im != nil {
		icon = im[1]
	}
	if desc == "" && icon == "" {
		strs := extensionStrRe.FindAllStringSubmatch(args, -1)
		if len(strs) > 0 {
			desc = strs[0][1]
		}
		if len(strs) > 1 {
			icon = strs[1][1]
		}
	}
	cleaned = src[:idx] + rest[len(mm[0]):]
	return desc, icon, stripExtensionImport(cleaned), true
}

func stripExtensionImport(src string) string {
	lines := strings.Split(src, "\n")
	out := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "import ") && strings.HasSuffix(strings.TrimSuffix(trimmed, ";"), ".Extension") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// findRushComponent locates the component class file under
// src/: the manifest package path first, then anywhere in the
// tree (Rush 2 projects need not name the component in
// rush.yml). Returns path, class name and whether it is Kotlin.
func findRushComponent(rushDir, packagePath, name string) (string, string, bool, error) {
	if name != "" {
		base := filepath.Join(rushDir, "src", packagePath, name)
		if _, err := os.Stat(base + ".java"); err == nil {
			if _, err := os.Stat(base + ".kt"); err == nil {
				fmt.Fprintf(os.Stderr, "warning: both %s.java and %s.kt exist — migrating the .java file\n", name, name)
			}
			return base + ".java", name, false, nil
		}
		if _, err := os.Stat(base + ".kt"); err == nil {
			return base + ".kt", name, true, nil
		}
		var found string
		var foundKt bool
		_ = filepath.WalkDir(filepath.Join(rushDir, "src"), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || found != "" {
				return nil
			}
			if d.Name() == name+".java" || d.Name() == name+".kt" {
				found = path
				foundKt = strings.HasSuffix(d.Name(), ".kt")
			}
			return nil
		})
		if found != "" {
			return found, name, foundKt, nil
		}
		return "", "", false, fmt.Errorf("main component source file (%s.java or %s.kt) not found under src/ (nothing was moved)", name, name)
	}
	// No name in rush.yml (Rush 2): the @Extension class is the
	// component; fall back to a lone class file under the
	// manifest package.
	var extFile, extName string
	var extKt bool
	_ = filepath.WalkDir(filepath.Join(rushDir, "src"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || extFile != "" {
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
		if strings.Contains(code, "@Extension") || strings.Contains(code, "@DesignerComponent") {
			extFile = path
			extName = strings.TrimSuffix(strings.TrimSuffix(d.Name(), ".java"), ".kt")
			extKt = hasExtFold(d.Name(), ".kt")
		}
		return nil
	})
	if extFile != "" {
		return extFile, extName, extKt, nil
	}
	return "", "", false, fmt.Errorf("invalid rush.yml: 'name' field is missing and no @Extension component class was found under src/ (nothing was moved)")
}

// MigrateRush handles the migration of a Rush extension project to the AIXFY layout.
func MigrateRush(rushYmlPath string, inPlace bool, minSdkOverride int, cwd string, providedJars []string, providedSources []string) (dest string, err error) {
	data, err := os.ReadFile(rushYmlPath)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %v", filepath.Base(rushYmlPath), err)
	}
	rp, err := parseRushYML(data)
	if err != nil {
		return "", err
	}
	rushCfg := rp.cfg
	ymlName := filepath.Base(rushYmlPath)
	if strings.ContainsAny(rushCfg.Name, `/\`) || rushCfg.Name == "." || rushCfg.Name == ".." {
		return "", fmt.Errorf("invalid rush.yml: 'name' %q contains a path separator", rushCfg.Name)
	}

	rushDir := filepath.Dir(rushYmlPath)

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
	mainSrcPath, compName, isKotlin, err := findRushComponent(rushDir, packagePath, rushCfg.Name)
	if err != nil {
		return "", err
	}
	if rushCfg.Name == "" {
		rushCfg.Name = compName
		rp.yml.note("rush.yml declares no name — using the component class name %q", compName)
	}
	relMain, _ := filepath.Rel(rushDir, mainSrcPath)

	var destProjectDir string
	var srcSrc, srcAssets, srcDeps, srcOut string

	if inPlace {
		destProjectDir = rushDir
		backupDir := filepath.Join(rushDir, "Rush-LegacySource")
		if err := checkBackupDirFree(backupDir); err != nil {
			return "", err
		}
		if err := os.MkdirAll(backupDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create Rush-LegacySource folder: %v", err)
		}
		subDirs := []string{"src", "assets", "deps", "out"}
		if err := copyBackupSubDirs(rushDir, backupDir, subDirs); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("%v (nothing was moved; the original project is untouched)", err)
		}
		if err := CopyFile(rushYmlPath, filepath.Join(backupDir, ymlName)); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("failed to backup %s: %v (nothing was moved; the original project is untouched)", ymlName, err)
		}
		scaffoldPreexisting := snapshotScaffoldTargets(rushDir)
		defer func() {
			if err != nil {
				if rerr := rollbackInPlaceMigration(rushDir, backupDir, ymlName, scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()
		for _, d := range subDirs {
			p := filepath.Join(rushDir, d)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				if err := os.RemoveAll(p); err != nil {
					return "", fmt.Errorf("failed to remove original directory %s after backup: %v", d, err)
				}
			}
		}
		if err := os.Remove(rushYmlPath); err != nil {
			return "", fmt.Errorf("failed to remove original %s after backup: %v", ymlName, err)
		}
		srcSrc = filepath.Join(backupDir, "src")
		srcAssets = filepath.Join(backupDir, "assets")
		srcDeps = filepath.Join(backupDir, "deps")
		srcOut = filepath.Join(backupDir, "out")
	} else {
		destProjectDir = outOfPlaceDest(cwd, rushCfg.Name, rushDir)
		if _, err := os.Stat(destProjectDir); err == nil {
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
	if err := copyExtraProjectDirs(rushDir, destProjectDir, ymlName); err != nil {
		return "", err
	}

	// The icon: rush.yml assets.icon, or @Extension's icon.
	mainSrcPath = filepath.Join(destProjectDir, relMain)
	srcBytes, err := os.ReadFile(mainSrcPath)
	if err != nil {
		return "", fmt.Errorf("failed to read main source file: %v", err)
	}
	srcContent := string(srcBytes)
	extDesc, extIcon, cleaned, hasExtension := rushExtensionAnnotation(srcContent)
	if hasExtension {
		srcContent = cleaned
		if rushCfg.Description == "" {
			rushCfg.Description = extDesc
		} else if extDesc != "" && extDesc != rushCfg.Description {
			rp.yml.preserveNode("description", "description", stringNode(rushCfg.Description),
				"the @Extension description in the source differs and is the one injected")
			fmt.Fprintf(os.Stderr, "warning: rush.yml description differs from @Extension description — the source one is used, rush.yml's is preserved in aixfy.yml\n")
			rushCfg.Description = extDesc
		}
		if rushCfg.Assets.Icon == "" {
			rushCfg.Assets.Icon = extIcon
		}
	}
	if err := copyRushIcon(rushDir, destProjectDir, rushCfg.Assets.Icon); err != nil {
		return "", err
	}
	if icon := rushCfg.Assets.Icon; strings.HasPrefix(icon, "http://") || strings.HasPrefix(icon, "https://") {
		rp.yml.preserveNode("assets.icon", "assets", func() *yaml.Node {
			inner := emptyMapping()
			inner.Content = []*yaml.Node{stringNode("icon"), stringNode(icon)}
			return inner
		}(), "a URL icon has no local file; download it into assets/ and name it in @DesignerComponent")
	}

	if stripped, dropped := stripMissingRushIconName(srcContent, destProjectDir); dropped != "" {
		fmt.Fprintf(os.Stderr, "warning: @DesignerComponent iconName %q not found in the migrated project — the migrated extension will have no icon\n", dropped)
		srcContent = stripped
	}

	version := rp.version
	versionName := rp.versionName
	if !rp.versionSet {
		rp.yml.note("rush.yml declares no version — aixfy.yml version set to %q", versionName)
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
	if rushIconDestExists(destProjectDir, rushCfg.Assets.Icon) {
		designerComponent += fmt.Sprintf(`,
        iconName = "%s"`, EscapeJavaString(iconName))
	}
	designerComponent += "\n)"

	importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
	if isKotlin {
		importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
	}

	lines := strings.Split(srcContent, "\n")
	codeLines := strings.Split(stripJavaLiterals(stripJavaComments(srcContent)), "\n")
	codeContent := strings.Join(codeLines, "\n")
	importAdded := strings.Contains(codeContent, "annotations.DesignerComponent")
	componentAdded := strings.Contains(codeContent, "@DesignerComponent")

	if componentAdded {
		// The source already carries its metadata; rush.yml's
		// description/version/icon must not vanish silently.
		if rushCfg.Description != "" {
			rp.yml.preserveNode("description", "description", stringNode(rushCfg.Description),
				"the source already has @DesignerComponent; check its description against this")
			fmt.Fprintf(os.Stderr, "warning: source already has @DesignerComponent — rush.yml description preserved in aixfy.yml, not injected\n")
		}
		if rushCfg.Assets.Icon != "" && !strings.Contains(srcContent, `iconName = "`+rushCfg.Assets.Icon+`"`) {
			inner := emptyMapping()
			inner.Content = []*yaml.Node{stringNode("icon"), stringNode(rushCfg.Assets.Icon)}
			rp.yml.preserveNode("assets.icon", "assets", inner,
				"the source @DesignerComponent does not name this icon")
		}
	}

	target := -1
	if !componentAdded {
		nameRe := regexp.MustCompile(`\bclass\s+` + regexp.QuoteMeta(compName) + `\b`)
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
	if !importAdded && !componentAdded {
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

	if err := os.WriteFile(mainSrcPath, []byte(strings.Join(newLines, "\n")), 0644); err != nil {
		return "", fmt.Errorf("failed to write main source file: %v", err)
	}

	// Other component files carrying @Extension (Rush 2
	// multi-component projects) get the same conversion.
	if err := convertOtherExtensionFiles(destProjectDir, mainSrcPath, designerComponent); err != nil {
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
	for _, dep := range rp.deps {
		if strings.Contains(dep, ":") || hasExtFold(dep, ".jar") || hasExtFold(dep, ".aar") {
			addDep(dep)
			continue
		}
		return "", fmt.Errorf("malformed dependency %q in rush.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
	}
	var providedDeps []string
	seenProvided := make(map[string]bool)
	for _, dep := range rp.provided {
		if !strings.Contains(dep, ":") && !hasExtFold(dep, ".jar") && !hasExtFold(dep, ".aar") {
			return "", fmt.Errorf("malformed provided dependency %q in rush.yml: expected a Maven coordinate (group:artifact:version) or a .jar/.aar file", dep)
		}
		if !seenProvided[dep] {
			seenProvided[dep] = true
			providedDeps = append(providedDeps, dep)
		}
	}

	minSdk := rushCfg.MinSDK
	if !rp.minSdkSet {
		minSdk = 7
		rp.yml.note("rush.yml declares no min_sdk — Rush's default (7) carried into aixfy.yml")
	}
	if minSdkOverride > 0 {
		if minSdkOverride != minSdk {
			rp.yml.note("--min-sdk %d overrides rush.yml min_sdk %d", minSdkOverride, minSdk)
		}
		minSdk = minSdkOverride
	}

	kotlinVersion := rp.kotlinVersion
	isKt := rp.kotlinOn || isKotlin
	if kotlinVersion != "" && !isKt {
		rp.yml.preserveNode("kotlin.compiler_version", "kotlin_version", stringNode(kotlinVersion),
			"Kotlin is not enabled in this project; a live pin would switch it on")
		fmt.Fprintf(os.Stderr, "warning: rush.yml kotlin compiler_version %q preserved as a comment in aixfy.yml (Kotlin not enabled)\n", kotlinVersion)
		kotlinVersion = ""
	} else if kotlinVersion != "" && !validKotlinPin(kotlinVersion) {
		rp.yml.preserveNode("kotlin.compiler_version", "kotlin_version", stringNode(kotlinVersion),
			fmt.Sprintf("Aixfy's bundled Kotlin compiler is %s and rejects this pin; the bundled version is used", DefaultKtVersion))
		fmt.Fprintf(os.Stderr, "warning: rush.yml kotlin compiler_version %q cannot be used by Aixfy's bundled Kotlin %s — preserved as a comment in aixfy.yml, bundled version used\n", kotlinVersion, DefaultKtVersion)
		kotlinVersion = ""
	}

	for _, a := range rp.assetsOther {
		if _, err := os.Stat(filepath.Join(destProjectDir, "assets", filepath.FromSlash(a))); err != nil {
			fmt.Fprintf(os.Stderr, "warning: rush.yml assets entry %q not found in the migrated assets/ — the first build will fail on it\n", a)
		}
	}

	err = ScaffoldConfigs(
		destProjectDir,
		rushCfg.Name,
		rp.authors,
		versionName,
		minSdk,
		isKt,
		projectDeps,
		providedDeps,
		providedJars,
		providedSources,
		rp.proguard,
		rp.repositories,
		rp.assetsOther,
		nil,
		kotlinVersion,
		rp.yml.extras(rp.extras),
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}
	return destProjectDir, nil
}

// convertOtherExtensionFiles converts @Extension on component
// files other than the main one: strip it and inject the same
// @DesignerComponent (with that file's own description/icon
// when it declares them).
func convertOtherExtensionFiles(destProjectDir, mainSrcPath, designerComponent string) error {
	return filepath.WalkDir(filepath.Join(destProjectDir, "src"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || path == mainSrcPath {
			return nil
		}
		if !hasExtFold(d.Name(), ".java") && !hasExtFold(d.Name(), ".kt") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		desc, icon, cleaned, ok := rushExtensionAnnotation(string(data))
		if !ok {
			return nil
		}
		code := stripJavaLiterals(stripJavaComments(cleaned))
		if strings.Contains(code, "@DesignerComponent") {
			return os.WriteFile(path, []byte(cleaned), 0644)
		}
		ann := designerComponent
		if desc != "" {
			ann = regexp.MustCompile(`description = "[^"]*"`).ReplaceAllString(ann, `description = "`+EscapeJavaString(desc)+`"`)
		}
		if icon != "" && rushIconDestExists(destProjectDir, icon) && !strings.Contains(ann, "iconName") {
			ann = strings.TrimSuffix(ann, "\n)") + fmt.Sprintf(",\n        iconName = \"%s\"\n)", EscapeJavaString(icon))
		}
		lines := strings.Split(cleaned, "\n")
		codeLines := strings.Split(code, "\n")
		target := -1
		for i, line := range codeLines {
			if classLineRe.MatchString(strings.TrimSpace(line)) {
				target = i
				break
			}
		}
		if target == -1 {
			fmt.Fprintf(os.Stderr, "warning: %s carried @Extension but no class declaration was found — @DesignerComponent not injected\n", path)
			return os.WriteFile(path, []byte(cleaned), 0644)
		}
		isKt := hasExtFold(d.Name(), ".kt")
		importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
		if isKt {
			importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
		}
		var out []string
		importAdded := strings.Contains(code, "annotations.DesignerComponent")
		for i, line := range lines {
			if !importAdded && strings.HasPrefix(strings.TrimSpace(line), "package ") {
				out = append(out, line, "", importStr)
				importAdded = true
				continue
			}
			if i == target {
				out = append(out, ann)
			}
			out = append(out, line)
		}
		if !importAdded {
			out = append([]string{importStr, ""}, out...)
		}
		fmt.Fprintf(os.Stderr, "note: converted @Extension to @DesignerComponent in %s\n", filepath.Base(path))
		return os.WriteFile(path, []byte(strings.Join(out, "\n")), 0644)
	})
}
