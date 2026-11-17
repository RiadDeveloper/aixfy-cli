package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
			if len(prop.Name) > 0 && !strings.Contains("ABCDEFGHIJKLMNOPQRSTUVWXYZ", string(prop.Name[0])) {
				diags = append(diags, Diagnostic{
					Level:      "WARNING",
					Message:    fmt.Sprintf("Component '%s', Property '%s' should start with an uppercase letter (PascalCase).", comp.Name, prop.Name),
					File:       comp.Name,
					Suggestion: "Rename the property to start with a capital letter (e.g. " + utils.TitleCase(prop.Name) + ").",
				})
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
				}
			}
		}
	}

	return diags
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
					diags = append(diags, Diagnostic{
						Level:      "ERROR",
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

	seen := make(map[string]string) // maps lowercase name to original package type
	for _, comp := range comps {
		lowerName := strings.ToLower(comp.Name)
		if fqcn, exists := seen[lowerName]; exists {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Duplicate component name conflict detected! Both '%s' and '%s' use the component name '%s'.", fqcn, comp.Type, comp.Name),
				File:       comp.Name,
				Suggestion: "Rename one of the component classes to be unique across your package.",
			})
		} else {
			seen[lowerName] = comp.Type
		}
	}

	return diags
}

// ==========================================
// 4. Type Compatibility Rule
// ==========================================

type TypeCompatibilityRule struct{}

func (r *TypeCompatibilityRule) Name() string {
	return "Type Compatibility Check"
}

func (r *TypeCompatibilityRule) Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diags []Diagnostic

	checkType := func(typeName, context, file string) {
		lowerType := strings.ToLower(typeName)
		if strings.HasSuffix(lowerType, "hashmap") || strings.HasSuffix(lowerType, ".map") {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("%s uses unsupported type '%s'. App Inventor does not support this type at runtime.", context, typeName),
				File:       file,
				Suggestion: "Change it to 'YailDictionary' (or 'com.google.appinventor.components.runtime.util.YailDictionary').",
			})
		} else if strings.HasSuffix(lowerType, "arraylist") || strings.HasSuffix(lowerType, ".list") {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("%s uses unsupported type '%s'. App Inventor does not support this type at runtime.", context, typeName),
				File:       file,
				Suggestion: "Change it to 'YailList' (or 'com.google.appinventor.components.runtime.util.YailList').",
			})
		}
	}

	for _, comp := range comps {
		for _, method := range comp.Methods {
			if method.ReturnType != "" && method.ReturnType != "void" {
				checkType(method.ReturnType, fmt.Sprintf("Component '%s', Method '%s' return type", comp.Name, method.Name), comp.Name)
			}
			for _, param := range method.Params {
				checkType(param.Type, fmt.Sprintf("Component '%s', Method '%s', Parameter '%s'", comp.Name, method.Name, param.Name), comp.Name)
			}
		}

		for _, event := range comp.Events {
			for _, param := range event.Params {
				checkType(param.Type, fmt.Sprintf("Component '%s', Event '%s', Parameter '%s'", comp.Name, event.Name, param.Name), comp.Name)
			}
		}

		for _, prop := range comp.BlockProperties {
			if prop.Type != "" {
				checkType(prop.Type, fmt.Sprintf("Component '%s', Property '%s'", comp.Name, prop.Name), comp.Name)
			}
		}
	}

	return diags
}
