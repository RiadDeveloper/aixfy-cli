package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ==========================================
// 1. Property Alignment Rule
// ==========================================

type PropertyAlignmentRule struct{}

func (r *PropertyAlignmentRule) Name() string {
	return "Property Alignment Check"
}

func (r *PropertyAlignmentRule) Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diags []Diagnostic

	for _, comp := range comps {
		for _, prop := range comp.BlockProperties {
			// Validate if property Name is capitalized properly (App Inventor properties should be PascalCase)
			// First rune, not first byte: string(prop.Name[0]) breaks
			// on a multi-byte first character.
			if prop.Name != "" {
				first, _ := utf8.DecodeRuneInString(prop.Name)
				if !unicode.IsUpper(first) {
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("Component '%s', Property '%s' should start with an uppercase letter (PascalCase).", comp.Name, prop.Name),
						File:       comp.Name,
						Suggestion: "Rename the property to start with a capital letter (e.g. " + utils.TitleCase(prop.Name) + ").",
					})
				}
			}

			// Validate Default Values
			if prop.DefaultValue != "" {
				if prop.Type == "boolean" {
					lower := strings.ToLower(prop.DefaultValue)
					if lower != "true" && lower != "false" {
						diags = append(diags, Diagnostic{
							Level:      "WARNING",
							Message:    fmt.Sprintf("Component '%s', Property '%s' has default value '%s' but type is boolean.", comp.Name, prop.Name, prop.DefaultValue),
							File:       comp.Name,
							Suggestion: "Change default value to 'true' or 'false'.",
						})
					}
				} else if isNumericPropertyType(prop.Type) {
					// A numeric property with a non-numeric
					// default used to pass silently and the
					// Designer showed a broken default. Text,
					// list, component and color defaults are
					// left alone — only numbers are checked.
					if _, err := strconv.ParseFloat(prop.DefaultValue, 64); err != nil {
						diags = append(diags, Diagnostic{
							Level:      "WARNING",
							Message:    fmt.Sprintf("Component '%s', Property '%s' has default value '%s' but type is %s.", comp.Name, prop.Name, prop.DefaultValue, prop.Type),
							File:       comp.Name,
							Suggestion: fmt.Sprintf("Change default value to a number."),
						})
					}
				}
			}
		}
	}

	return diags
}

// isNumericPropertyType reports whether a Designer property type
// takes a numeric default value.
func isNumericPropertyType(typ string) bool {
	switch strings.ToLower(typ) {
	case "number", "integer", "int", "long", "float", "double", "short", "byte":
		return true
	default:
		return false
	}
}

// ==========================================
// 2. Asset Integrity Rule
// ==========================================

type AssetIntegrityRule struct{}

func (r *AssetIntegrityRule) Name() string {
	return "Asset Integrity Check"
}

func (r *AssetIntegrityRule) Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diags []Diagnostic

	assetsDir := filepath.Join(fs.Cwd, "assets")

	// 1. Validate designer component icons
	for _, comp := range comps {
		if comp.IconName != "" && !strings.HasPrefix(comp.IconName, "http://") && !strings.HasPrefix(comp.IconName, "https://") {
			// Strip compilation prefix aiwebres/ if it's prepended
			cleanIcon := strings.TrimPrefix(comp.IconName, "aiwebres/")
			// Ensure it's not empty and not a directory reference
			if cleanIcon != "" && !strings.HasSuffix(cleanIcon, "/") {
				iconPath := filepath.Join(assetsDir, cleanIcon)
				if _, err := os.Stat(iconPath); os.IsNotExist(err) {
					// A missing icon is a WARNING, not an ERROR: the
					// extension compiles and imports fine without
					// one, so it must not block the build. (No
					// documented intent for ERROR was found in git
					// history or AGENTS.md.)
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("Component '%s' declares icon '%s' in @DesignerComponent but it does not exist in the assets/ directory.", comp.Name, cleanIcon),
						File:       "assets/" + cleanIcon,
						Suggestion: fmt.Sprintf("Place '%s' inside the 'assets/' directory of your project.", cleanIcon),
					})
				}
			}
		}
	}

	// 2. Validate configuration assets declared in aixfy.yml
	if cfg != nil && len(cfg.Assets) > 0 {
		for _, asset := range cfg.Assets {
			assetPath := filepath.Join(assetsDir, asset)
			if _, err := os.Stat(assetPath); os.IsNotExist(err) {
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("Asset '%s' is declared in aixfy.yml but does not exist in the assets/ directory.", asset),
					File:       "aixfy.yml",
					Suggestion: fmt.Sprintf("Place '%s' inside the 'assets/' directory or remove it from aixfy.yml.", asset),
				})
			}
		}
	}

	return diags
}

// ==========================================
// 3. Namespace Conflict Rule
// ==========================================

type NamespaceConflictRule struct{}

func (r *NamespaceConflictRule) Name() string {
	return "Namespace Conflict Check"
}

func (r *NamespaceConflictRule) Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diags []Diagnostic

	// MIT's ComponentDatabase keys components by exact name
	// (HashMap<String, ComponentDefinition>, components.get(name)) —
	// Foo and foo are different components there, so only an exact
	// duplicate is an error. Names differing only by case are still
	// confusing in the blocks editor, so they get a warning.
	seenExact := make(map[string]string) // exact name -> package type
	seenLower := make(map[string]string) // lowercase name -> first exact name
	for _, comp := range comps {
		if fqcn, exists := seenExact[comp.Name]; exists {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Duplicate component name conflict detected! Both '%s' and '%s' use the component name '%s'.", fqcn, comp.Type, comp.Name),
				File:       comp.Name,
				Suggestion: "Rename one of the component classes to be unique across your package.",
			})
			continue
		}
		seenExact[comp.Name] = comp.Type
		lowerName := strings.ToLower(comp.Name)
		if first, exists := seenLower[lowerName]; exists && first != comp.Name {
			diags = append(diags, Diagnostic{
				Level:      "WARNING",
				Message:    fmt.Sprintf("Components '%s' and '%s' differ only by case, which is confusing in the blocks editor.", first, comp.Name),
				File:       comp.Name,
				Suggestion: "Give them clearly different names.",
			})
		} else {
			seenLower[lowerName] = comp.Name
		}
	}

	return diags
}

// (The old section 4, TypeCompatibilityRule, was removed: it operated
// on already-YAIL-converted types from components.json, where HashMap /
// ArrayList can never appear — the annotation processor has already
// converted or rejected them. The same types are checked on the raw
// sources by BlockReturnTypeRule in sources.go, so nothing is lost.)
