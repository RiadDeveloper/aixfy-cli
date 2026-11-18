package docs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Generate builds a beautiful documentation.md file using components.json in buildRawDir
// and saves it inside the out directory under cwd, matching the exact style requested by the user.
func Generate(buildRawDir string, cwd string) error {
	componentsFile := filepath.Join(buildRawDir, "components.json")
	if _, err := os.Stat(componentsFile); os.IsNotExist(err) {
		return nil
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

	fullType, _ := comps[0]["type"].(string)
	idx := strings.LastIndex(fullType, ".")
	if idx == -1 {
		return fmt.Errorf("invalid package type format")
	}
	packageName := fullType[:idx]

	outDir := filepath.Join(cwd, "out")
	os.MkdirAll(outDir, 0755)
	docFile := filepath.Join(outDir, "documentation.md")

	var lines []string
	isMulti := len(comps) > 1

	formatType := func(t string) string {
		if strings.HasSuffix(t, "Enum") && strings.Contains(t, ".helpers.") {
			lastDot := strings.LastIndex(t, ".")
			name := t[lastDot+1:]
			return name[:len(name)-4]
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
							desc := getString(optMap, "description")
							display := optName
							if desc != "" {
								display = optName + " (" + desc + ")"
							}
							isDeprecated := getBool(optMap, "deprecated")
							if isDeprecated {
								optNames = append(optNames, "<del>"+display+"</del>")
							} else {
								optNames = append(optNames, display)
							}
						}
					}
					enumMap[tag] = optNames
					enumComp[tag] = compName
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

	trackParamFilter := func(param map[string]interface{}, paramName string) {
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
					enumMap[paramName+"-"] = fltNames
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
			for idx, mVal := range methods {
				m := mVal.(map[string]interface{})
				mName := getString(m, "name")
				isDep := getBool(m, "deprecated")

				nameStr := mName
				if isDep {
					nameStr = "<del>" + mName + "</del>"
				}
				lines = append(lines, fmt.Sprintf("#### %d. %s", idx+1, nameStr))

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
						pMap := pVal.(map[string]interface{})
						pName := getString(pMap, "name")
						pType := formatType(getString(pMap, "type"))
						helperStr := addEnumHelper(pMap, compName)
						trackParamFilter(pMap, pName)

						displayType := pType
						if helperStr != "" {
							displayType = helperStr
						}

						lines = append(lines, fmt.Sprintf("  - `%s` (%s)", pName, displayType))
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
				lines = append(lines, fmt.Sprintf("![%s Block](blocks/appinventor/%s/Method/%s.png)", mName, compName, mName))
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
			for idx, evVal := range events {
				ev := evVal.(map[string]interface{})
				evName := getString(ev, "name")
				isDep := getBool(ev, "deprecated")

				nameStr := evName
				if isDep {
					nameStr = "<del>" + evName + "</del>"
				}
				lines = append(lines, fmt.Sprintf("#### %d. %s", idx+1, nameStr))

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
						pMap := pVal.(map[string]interface{})
						pName := getString(pMap, "name")
						pType := formatType(getString(pMap, "type"))
						helperStr := addEnumHelper(pMap, compName)
						trackParamFilter(pMap, pName)

						displayType := pType
						if helperStr != "" {
							displayType = helperStr
						}

						lines = append(lines, fmt.Sprintf("  - `%s` (%s)", pName, displayType))
					}
				}

				lines = append(lines, "")
				lines = append(lines, fmt.Sprintf("![%s Block](blocks/appinventor/%s/Event/%s.png)", evName, compName, evName))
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
				bp := bpVal.(map[string]interface{})
				// An option-list enum used only by a property still gets a
				// Helper block image (see blocks_generator.go), so it must
				// also be listed in the Helper section below.
				_ = addEnumHelper(bp, compName)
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

				blockType := "Getter"
				if rw == "write-only" || rw == "read-write" {
					blockType = "Setter"
				}

				lines = append(lines, fmt.Sprintf("![%s Block](blocks/appinventor/%s/%s/%s.png)", bpName, compName, blockType, bpName))
				lines = append(lines, "")
				lines = append(lines, "---")
				lines = append(lines, "")
			}
		}
	}

	comp := comps[0]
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
	lines = append(lines, fmt.Sprintf("**%s** extension, developed by %s for MIT App Inventor. This documentation will guide you through each block's functionality, parameters, and use cases with a clear and concise style.", compName, author))
	lines = append(lines, "")
	lines = append(lines, "---")
	lines = append(lines, "![](upload://edbJwzhquBstmiCVFtvp09qb5II.gif)")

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
		lines = append(lines, fmt.Sprintf("The **%s** extension provides tools for MIT App Inventor projects.", compName))
	}
	lines = append(lines, "")

	if !isMulti {
		appendComponentDetails(comp, compName)
	} else {
		var primaryComp map[string]interface{}
		primaryIdx := -1
		pkgParts := strings.Split(packageName, ".")
		lastPkgPart := pkgParts[len(pkgParts)-1]

		for idx, compVal := range comps {
			comp := compVal
			compName := getString(comp, "name")
			if strings.EqualFold(compName, lastPkgPart) {
				primaryComp = comp
				primaryIdx = idx
				break
			}
		}

		if primaryComp == nil {
			primaryComp = comps[0]
			primaryIdx = 0
		}

		primaryName := getString(primaryComp, "name")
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

		var tags []string
		for tag := range enumMap {
			tags = append(tags, tag)
		}
		// simple sort
		for i := 0; i < len(tags); i++ {
			for j := i + 1; j < len(tags); j++ {
				if tags[i] > tags[j] {
					tags[i], tags[j] = tags[j], tags[i]
				}
			}
		}

		enumIdx := 0
		for _, tag := range tags {
			if !addedEnums[tag] {
				addedEnums[tag] = true
				items := enumMap[tag]
				var formattedItems []string
				for _, item := range items {
					if strings.HasPrefix(item, "<del>") {
						formattedItems = append(formattedItems, item)
					} else {
						formattedItems = append(formattedItems, "`"+item+"`")
					}
				}

				isFilter := strings.HasSuffix(tag, "-")
				cleanTag := tag
				if isFilter {
					cleanTag = tag[:len(tag)-1]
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
					lines = append(lines, fmt.Sprintf("![%s Block](blocks/appinventor/%s/Helper/%s.png)", cleanTag, enumComp[tag], cleanTag))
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

	downloadUrl := fmt.Sprintf("https://github.com/%s/%s/raw/main/%s.aix", strings.ReplaceAll(author, " ", ""), compName, packageName)
	lines = append(lines, fmt.Sprintf("<a href=\"%s\" download>", downloadUrl))
	lines = append(lines, "  <img src=\"upload://3r5lVKfS8pgzwdNv80mICdu6pdH.gif\" alt=\"Click to Download\" style=\"width:200px;height:auto;\">")
	lines = append(lines, "</a>")
	lines = append(lines, "")

	outputContent := strings.Join(lines, "\n")
	return os.WriteFile(docFile, []byte(outputContent), 0644)
}
