package docs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
)

// Generate builds a beautiful documentation.md file using components.json in buildRawDir
// and saves it inside the out directory under cwd, matching the exact style requested by the user.
// targetPlatform selects the builder the docs are written for
// (appinventor, kodular, niotron or androidbuilder; "" means
// appinventor): the per-block images embedded inline come from that
// builder's block renders, and its combined image is listed first.
// Block images are still rendered for all four builders, so the
// other builders' combined images stay linked too. An unknown
// platform fails loudly. The compile classpath does NOT follow
// target_platform (see config.TargetPlatform).
func Generate(buildRawDir string, cwd string, targetPlatform string) error {
	platform, err := config.NormalizeTargetPlatform(targetPlatform)
	if err != nil {
		return err
	}
	platformName := config.TargetPlatformDisplayName(platform)
	componentsFile := filepath.Join(buildRawDir, "components.json")
	if _, err := os.Stat(componentsFile); os.IsNotExist(err) {
		// A missing components.json used to be a silent success
		// (nil error, no docs written) — the build then shipped
		// an extension whose documentation.md was simply absent.
		// Fail loudly instead: docs cannot be generated without
		// component metadata.
		return fmt.Errorf("components.json not found in %s — docs cannot be generated without component metadata", buildRawDir)
	}

	bytes, err := os.ReadFile(componentsFile)
	if err != nil {
		return err
	}

	var comps []map[string]interface{}
	if err := json.Unmarshal(bytes, &comps); err != nil {
		return err
	}

	if len(comps) == 0 {
		return nil
	}

	// The package name is only used for primary-component
	// selection, which already falls back to comps[0] — so a
	// malformed first entry must not abort the whole docs run.
	// Scan for the first well-formed type; when none is
	// well-formed, packageName stays "" and primaryComponent
	// falls back to comps[0].
	packageName := ""
	for _, comp := range comps {
		if fullType, _ := comp["type"].(string); strings.LastIndex(fullType, ".") != -1 {
			packageName = fullType[:strings.LastIndex(fullType, ".")]
			break
		}
	}

	outDir := filepath.Join(cwd, "out")
	// C-P2-5: the MkdirAll error used to be ignored — an
	// unwritable output directory only surfaced later as a
	// confusing write failure. Fail here, naming the directory.
	if err := os.MkdirAll(outDir, 0755); err != nil {
		return fmt.Errorf("docs: cannot create output directory %s: %w", outDir, err)
	}
	docFile := filepath.Join(outDir, "documentation.md")

	var lines []string
	isMulti := len(comps) > 1

	formatType := func(t string) string {
		if strings.HasSuffix(t, "Enum") && strings.Contains(t, ".helpers.") {
			lastDot := strings.LastIndex(t, ".")
			name := t[lastDot+1:]
			// C-P2-4: an enum literally named "Enum" has
			// nothing before the suffix — name[:0] is "",
			// an empty type in the docs. Only strip when
			// something remains.
			if len(name) > 4 {
				return name[:len(name)-4]
			}
		}
		return t
	}

	getString := func(m map[string]interface{}, key string) string {
		if val, ok := m[key]; ok {
			if s, ok := val.(string); ok {
				return s
			}
		}
		return ""
	}

	getBool := func(m map[string]interface{}, key string) bool {
		if val, ok := m[key]; ok {
			if b, ok := val.(bool); ok {
				return b
			}
			if s, ok := val.(string); ok {
				return s == "true"
			}
		}
		return false
	}

	getList := func(m map[string]interface{}, key string) []interface{} {
		if val, ok := m[key]; ok {
			if lst, ok := val.([]interface{}); ok {
				return lst
			}
		}
		return nil
	}

	getMap := func(m map[string]interface{}, key string) map[string]interface{} {
		if val, ok := m[key]; ok {
			if mp, ok := val.(map[string]interface{}); ok {
				return mp
			}
		}
		return nil
	}

	enumMap := make(map[string][]string)
	// filterKeys marks the enumMap keys that are param filters
	// (trackParamFilter below). Filters used to be recognised in
	// the render loop by a "-" suffix on the tag — which also
	// matched any real option-list tag ending in "-".
	filterKeys := make(map[string]bool)
	// enumComp records which component each option-list tag belongs to,
	// so the Helper section links the block image from the owning
	// component's directory. (It used to link every helper image from
	// comps[0]'s directory, which broke the image whenever the enum
	// lived on another component of a multi-component extension.)
	enumComp := make(map[string]string)
	addedEnums := make(map[string]bool)

	addEnumHelper := func(param map[string]interface{}, compName string) string {
		helper := getMap(param, "helper")
		if helper != nil {
			helperType := getString(helper, "type")
			data := getMap(helper, "data")
			if data != nil {
				if helperType == "OPTION_LIST" {
					key := getString(data, "key")
					tag := getString(data, "tag")
					options := getList(data, "options")
					var optNames []string
					for _, optVal := range options {
						if optMap, ok := optVal.(map[string]interface{}); ok {
							optName := getString(optMap, "name")
							isDeprecated := getBool(optMap, "deprecated")
							if isDeprecated {
								optNames = append(optNames, "<del>"+optName+"</del>")
							} else {
								optNames = append(optNames, optName)
							}
						}
					}
					// Keyed by component + enum class + tag: two
					// enums with the same simple-name tag in
					// different packages (same component or
					// different ones) used to overwrite each
					// other in enumMap. className is the
					// fully-qualified enum class; fall back to
					// the tag when it is absent (old
					// components.json files).
					enumClass := getString(data, "className")
					if enumClass == "" {
						enumClass = tag
					}
					enumKey := compName + "\x00" + enumClass + "\x00" + tag
					enumMap[enumKey] = optNames
					enumComp[enumKey] = compName
					if key == "" {
						key = formatType(getString(param, "type"))
					}
					return key + " (Option List)"
				} else if helperType == "ASSET" {
					key := getString(data, "key")
					if key == "" {
						key = formatType(getString(param, "type"))
					}
					return key + " (Asset)"
				}
			}
		}
		return ""
	}

	trackParamFilter := func(param map[string]interface{}, compName, owner, paramName string) {
		helper := getMap(param, "helper")
		if helper != nil {
			data := getMap(helper, "data")
			if data != nil {
				filter := getList(data, "filter")
				if len(filter) > 0 {
					var fltNames []string
					for _, f := range filter {
						fltNames = append(fltNames, fmt.Sprintf("%v", f))
					}
					// Keyed by component + owner (method/event
					// name) + param name: same-named params in
					// different methods of one component used to
					// overwrite each other's filter list.
					filterKey := compName + "\x00" + owner + "\x00" + paramName + "-"
					enumMap[filterKey] = fltNames
					filterKeys[filterKey] = true
				}
			}
		}
	}

	appendComponentDetails := func(comp map[string]interface{}, compName string) {
		// Methods
		methods := getList(comp, "methods")
		if len(methods) > 0 {
			lines = append(lines, "### Methods")
			lines = append(lines, "")
			// A running counter, not the raw index: a skipped malformed
			// entry used to leave a gap in the numbering (1., 3., ...).
			// Properties already count this way (propIdx below).
			methodIdx := 0
			for _, mVal := range methods {
				m, ok := mVal.(map[string]interface{})
				if !ok {
					continue
				}
				methodIdx++
				mName := getString(m, "name")
				isDep := getBool(m, "deprecated")

				nameStr := mName
				if isDep {
					nameStr = "<del>" + mName + "</del>"
				}
				lines = append(lines, fmt.Sprintf("#### %d. %s", methodIdx, nameStr))

				desc := getString(m, "description")
				if desc != "" {
					lines = append(lines, fmt.Sprintf("**Description**: %s", desc))
					lines = append(lines, "")
				}

				params := getList(m, "params")
				if len(params) > 0 {
					paramLabel := "Parameter"
					if len(params) > 1 {
						paramLabel = "Parameters"
					}
					lines = append(lines, fmt.Sprintf("- **%s**:", paramLabel))
					for _, pVal := range params {
						pMap, ok := pVal.(map[string]interface{})
						if !ok {
							continue
						}
						pName := getString(pMap, "name")
						pType := formatType(getString(pMap, "type"))
						helperStr := addEnumHelper(pMap, compName)
						trackParamFilter(pMap, compName, mName, pName)

						displayType := pType
						if helperStr != "" {
							displayType = helperStr
						}

						// A default from aixfy.yml `default_args:` (or
						// from @DefaultValue in the source) shows next
						// to the parameter, like properties show theirs
						// below.
						paramLine := fmt.Sprintf("  - `%s` (%s)", pName, displayType)
						if def := getString(pMap, "defaultValue"); def != "" {
							paramLine += fmt.Sprintf(", default: `%s`", def)
						}
						lines = append(lines, paramLine)
					}
				}

				retType := getString(m, "returnType")
				if helperStr := addEnumHelper(m, compName); helperStr != "" {
					// The method's return type carries a helper (native
					// enum return, or @Options on the return type) — show
					// it instead of the raw type.
					lines = append(lines, fmt.Sprintf("- **Returns**: (%s)", helperStr))
				} else if retType != "" && retType != "void" {
					lines = append(lines, fmt.Sprintf("- **Returns**: (%s)", formatType(retType)))
				}

				lines = append(lines, "")
				lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Method/%s.png)", mName, platform, compName, mName))
				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}

		// Events
		events := getList(comp, "events")
		if len(events) > 0 {
			lines = append(lines, "### Events")
			lines = append(lines, "")
			// Running counter, not the raw index — same gap problem as
			// methods above.
			eventIdx := 0
			for _, evVal := range events {
				ev, ok := evVal.(map[string]interface{})
				if !ok {
					continue
				}
				eventIdx++
				evName := getString(ev, "name")
				isDep := getBool(ev, "deprecated")

				nameStr := evName
				if isDep {
					nameStr = "<del>" + evName + "</del>"
				}
				lines = append(lines, fmt.Sprintf("#### %d. %s", eventIdx, nameStr))

				desc := getString(ev, "description")
				if desc != "" {
					lines = append(lines, fmt.Sprintf("**Description**: %s", desc))
					lines = append(lines, "")
				}

				params := getList(ev, "params")
				if len(params) > 0 {
					paramLabel := "Parameter"
					if len(params) > 1 {
						paramLabel = "Parameters"
					}
					lines = append(lines, fmt.Sprintf("- **%s**:", paramLabel))
					for _, pVal := range params {
						pMap, ok := pVal.(map[string]interface{})
						if !ok {
							continue
						}
						pName := getString(pMap, "name")
						pType := formatType(getString(pMap, "type"))
						helperStr := addEnumHelper(pMap, compName)
						trackParamFilter(pMap, compName, evName, pName)

						displayType := pType
						if helperStr != "" {
							displayType = helperStr
						}

						lines = append(lines, fmt.Sprintf("  - `%s` (%s)", pName, displayType))
					}
				}

				lines = append(lines, "")
				lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Event/%s.png)", evName, platform, compName, evName))
				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}

		// Properties
		blockProperties := getList(comp, "blockProperties")
		if len(blockProperties) > 0 {
			lines = append(lines, "### Properties")
			lines = append(lines, "")
			propIdx := 0
			for _, bpVal := range blockProperties {
				bp, ok := bpVal.(map[string]interface{})
				if !ok {
					continue
				}
				// An option-list enum used only by a property still gets a
				// Helper block image (see blocks_generator.go), so it must
				// also be listed in the Helper section below. The
				// helper string is also the displayed type, as in
				// the method/event loops — a property restricted
				// by @Options is an option list, not a plain String.
				helperStr := addEnumHelper(bp, compName)
				rw := getString(bp, "rw")
				if rw == "invisible" {
					continue
				}

				bpName := getString(bp, "name")
				isDep := getBool(bp, "deprecated")

				propIdx++
				nameStr := bpName
				if isDep {
					nameStr = "<del>" + bpName + "</del>"
				}
				lines = append(lines, fmt.Sprintf("#### %d. %s", propIdx, nameStr))

				desc := getString(bp, "description")
				if desc != "" {
					lines = append(lines, fmt.Sprintf("**Description**: %s", desc))
					lines = append(lines, "")
				}

				// Type, access and default used to be missing here even
				// though components.json carries them.
				if bpType := getString(bp, "type"); bpType != "" {
					displayType := formatType(bpType)
					if helperStr != "" {
						displayType = helperStr
					}
					lines = append(lines, fmt.Sprintf("- **Type**: (%s)", displayType))
				}
				if rw != "" {
					lines = append(lines, fmt.Sprintf("- **Read/Write**: %s", rw))
				}
				if def := getString(bp, "defaultValue"); def != "" {
					lines = append(lines, fmt.Sprintf("- **Default**: `%s`", def))
				}

				// A read-write property has both a getter and a setter
				// block: link both, matching what blocks/ contains.
				// Write-only links only the setter, read-only only
				// the getter.
				if rw == "read-write" {
					lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Getter/%s.png)", bpName, platform, compName, bpName))
					lines = append(lines, "")
					lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Setter/%s.png)", bpName, platform, compName, bpName))
				} else {
					blockType := "Getter"
					if rw == "write-only" {
						blockType = "Setter"
					}

					lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/%s/%s.png)", bpName, platform, compName, blockType, bpName))
				}
				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}

		// Designer Properties: comp["properties"] was never read, so
		// the Designer section was missing entirely although Designer
		// block images are generated for these properties.
		designerProps := getList(comp, "properties")
		if len(designerProps) > 0 {
			lines = append(lines, "### Designer Properties")
			lines = append(lines, "")
			// Running counter, not the raw index — same gap problem as
			// methods and events above.
			designerIdx := 0
			for _, dpVal := range designerProps {
				dp, ok := dpVal.(map[string]interface{})
				if !ok {
					continue
				}
				designerIdx++
				dpName := getString(dp, "name")
				lines = append(lines, fmt.Sprintf("#### %d. %s", designerIdx, dpName))
				if editorType := getString(dp, "editorType"); editorType != "" {
					lines = append(lines, fmt.Sprintf("- **Editor**: %s", editorType))
				}
				if def := getString(dp, "defaultValue"); def != "" {
					lines = append(lines, fmt.Sprintf("- **Default**: `%s`", def))
				}
				lines = append(lines, "")
				lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Designer/%s.png)", dpName, platform, compName, dpName))
				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}

		// Block images are generated for all four builders, not just
		// the target one: link the combined image for each platform,
		// with the target platform first.
		var combined []string
		ordered := append([]string{platform}, config.ValidTargetPlatforms...)
		seenPlatform := map[string]bool{}
		for _, p := range ordered {
			if seenPlatform[p] {
				continue
			}
			seenPlatform[p] = true
			combined = append(combined, fmt.Sprintf("[%s](blocks/%s/%s/blocks.png)", config.TargetPlatformDisplayName(p), p, compName))
		}
		lines = append(lines, "All blocks in one image — "+strings.Join(combined, " · "))
		lines = append(lines, "")
	}

	// primaryComponent picks the component the docs are about: the one
	// whose name matches the last segment of the package (e.g. PropTest
	// in com.example.props.proptest), falling back to the first entry.
	// The header, author and help text used to come from comps[0] even
	// when that was a helper component, so PropTest docs were titled
	// "Helper extension".
	primaryComp, primaryIdx := primaryComponent(comps, packageName)
	comp := primaryComp
	compName := getString(comp, "name")
	versionName := getString(comp, "versionName")
	if versionName == "" {
		versionName = "1.0"
	}
	author := getString(comp, "author")
	if author == "" {
		author = "Riad Developer"
	}

	lines = append(lines, fmt.Sprintf("## The new version has already been released, version : %s", versionName))
	lines = append(lines, "---")
	lines = append(lines, fmt.Sprintf("**%s** extension, developed by %s for %s. This documentation will guide you through each block's functionality, parameters, and use cases with a clear and concise style.", compName, author, platformName))
	lines = append(lines, "")
	lines = append(lines, "---")

	helpText := getString(comp, "helpString")
	helpText = strings.TrimSpace(helpText)
	helpText = strings.TrimPrefix(helpText, "<p>")
	helpText = strings.TrimSuffix(helpText, "</p>")
	helpText = strings.TrimSpace(helpText)

	if helpText != "" {
		lowerHelp := strings.ToLower(helpText)
		if strings.HasPrefix(lowerHelp, "the ") {
			lines = append(lines, helpText)
		} else if strings.HasPrefix(lowerHelp, "extension ") || strings.HasPrefix(lowerHelp, "an extension ") || strings.HasPrefix(lowerHelp, "a component ") {
			// strip leading "an " or "a " if any to avoid double articles
			cleanHelp := helpText
			if strings.HasPrefix(lowerHelp, "an extension ") {
				cleanHelp = helpText[13:]
			} else if strings.HasPrefix(lowerHelp, "extension ") {
				cleanHelp = helpText[10:]
			} else if strings.HasPrefix(lowerHelp, "a component ") {
				cleanHelp = helpText[12:]
			}
			lines = append(lines, fmt.Sprintf("The **%s** extension is an extension %s", compName, cleanHelp))
		} else if !strings.HasPrefix(lowerHelp, "is ") && !strings.HasPrefix(lowerHelp, "provides ") && !strings.HasPrefix(lowerHelp, "allows ") {
			lines = append(lines, fmt.Sprintf("The **%s** extension is %s", compName, helpText))
		} else {
			lines = append(lines, fmt.Sprintf("The **%s** extension %s", compName, helpText))
		}
	} else {
		lines = append(lines, fmt.Sprintf("The **%s** extension provides tools for %s projects.", compName, platformName))
	}
	lines = append(lines, "")

	if !isMulti {
		appendComponentDetails(comp, compName)
	} else {
		// The primary component gets a heading like every other
		// component (it used to get none).
		primaryName := getString(primaryComp, "name")
		lines = append(lines, fmt.Sprintf("## 🧩 %s Component Reference", primaryName))
		lines = append(lines, "")
		appendComponentDetails(primaryComp, primaryName)

		for idx, compVal := range comps {
			if idx == primaryIdx {
				continue
			}
			comp := compVal
			compName := getString(comp, "name")
			lines = append(lines, fmt.Sprintf("## 🧩 %s Component Reference", compName))
			lines = append(lines, "")
			appendComponentDetails(comp, compName)
		}
	}

	if len(enumMap) > 0 {
		lines = append(lines, "### Helper Enums & Option Lists")
		lines = append(lines, "")

		var keys []string
		for key := range enumMap {
			keys = append(keys, key)
		}
		// simple sort
		for i := 0; i < len(keys); i++ {
			for j := i + 1; j < len(keys); j++ {
				if keys[i] > keys[j] {
					keys[i], keys[j] = keys[j], keys[i]
				}
			}
		}

		enumIdx := 0
		for _, key := range keys {
			if !addedEnums[key] {
				addedEnums[key] = true
				// Keys are component + "\x00" + enum class +
				// "\x00" + tag (see addEnumHelper), or component
				// + "\x00" + owner + "\x00" + paramName + "-"
				// for filters (see trackParamFilter); the tag
				// is the LAST segment in both shapes.
				tag := key
				if i := strings.LastIndex(key, "\x00"); i >= 0 {
					tag = key[i+1:]
				}
				items := enumMap[key]
				var formattedItems []string
				for _, item := range items {
					if strings.HasPrefix(item, "<del>") {
						formattedItems = append(formattedItems, item)
					} else {
						formattedItems = append(formattedItems, "`"+item+"`")
					}
				}

				// Whether this entry is a param filter is decided
				// by the explicit filterKeys set, not by the tag:
				// a real option-list tag may end in "-".
				isFilter := filterKeys[key]
				cleanTag := tag
				if isFilter {
					cleanTag = strings.TrimSuffix(tag, "-")
				}

				enumIdx++
				lines = append(lines, fmt.Sprintf("#### %d. %s", enumIdx, cleanTag))
				if isFilter {
					lines = append(lines, fmt.Sprintf("**Description**: Acceptable types for parameter `%s`.", cleanTag))
				} else {
					lines = append(lines, fmt.Sprintf("**Description**: Allowed choices for the `%s` option list.", cleanTag))
				}
				lines = append(lines, "")

				if len(formattedItems) > 0 {
					label := "Options"
					if isFilter {
						label = "Types"
					}
					lines = append(lines, fmt.Sprintf("- **%s**:", label))
					for _, item := range formattedItems {
						lines = append(lines, "  - "+item)
					}
				}

				if !isFilter {
					lines = append(lines, "")
					lines = append(lines, fmt.Sprintf("![%s Block](blocks/%s/%s/Helper/%s.png)", cleanTag, platform, enumComp[key], cleanTag))
				}

				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}
	}

	lines = append(lines, "```")
	lines = append(lines, "Extension Size: :aix-size: KB")
	lines = append(lines, fmt.Sprintf("Extension Version: %s", versionName))
	lines = append(lines, "Click on the Download Now button and download it")
	lines = append(lines, "If there is any problem you must replay I will surely reply to you")
	lines = append(lines, "```")
	lines = append(lines, "")
	lines = append(lines, "")

	// No download link is emitted here: the old one fabricated a
	// GitHub raw/main URL from the author name and the package
	// (github.com/<Author>/<Comp>/raw/main/<package>.aix), which
	// pointed at a repository that does not exist, and the download
	// button image was a Discourse upload:// ID that is broken
	// outside the forum. The .aix is attached to the release / forum
	// post alongside these docs instead. (Both upload:// GIFs — this
	// one and the one at the top of the docs — were removed for the
	// same reason.)

	outputContent := strings.Join(lines, "\n")
	return writeFileAtomic(docFile, []byte(outputContent))
}

// writeFileAtomic writes documentation.md via a temp file + rename,
// so a failed or interrupted docs step never leaves a half-written
// file behind (C-P2-5). Mirrors replaceFileAtomic in pkg/commands.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".documentation-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed file ends up 0600. Preserve the mode the file
	// already had, or 0644 for a new file, so a replace never
	// silently changes who can read it.
	mode := os.FileMode(0644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// primaryComponent selects the component the docs are about: the one
// whose name matches the last segment of the package, or the first
// component when none matches.
func primaryComponent(comps []map[string]interface{}, packageName string) (map[string]interface{}, int) {
	pkgParts := strings.Split(packageName, ".")
	lastPkgPart := pkgParts[len(pkgParts)-1]
	for idx, comp := range comps {
		if name, _ := comp["name"].(string); strings.EqualFold(name, lastPkgPart) {
			return comp, idx
		}
	}
	return comps[0], 0
}
