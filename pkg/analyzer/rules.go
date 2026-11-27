package analyzer

import (
	"aixfy/pkg/blocks"
	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ==========================================
// 1. Property Alignment Rule
// ==========================================

// findComponentSource locates a component's source file under src/
// by simple class name and returns its project-relative path plus
// the line of the member named member (a method/property, matched
// as `member(` or a Kotlin `var/val member`), or — when member is
// "" — the line of the class declaration. It reports false when no
// source file matches, so callers can say so instead of pointing
// at a bare component name.
func findComponentSource(fs *services.FileService, compName, member string) (string, int, bool) {
	if fs == nil {
		return "", 0, false
	}
	srcDir := fs.SrcDir()
	var foundPath string
	err := filepath.WalkDir(srcDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || foundPath != "" {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".java" && ext != ".kt" && ext != ".xtend" {
			return nil
		}
		if strings.TrimSuffix(d.Name(), ext) != compName {
			return nil
		}
		foundPath = path
		return nil
	})
	if err != nil || foundPath == "" {
		return "", 0, false
	}
	data, err := os.ReadFile(foundPath)
	if err != nil {
		return "", 0, false
	}
	rel, err := filepath.Rel(fs.Cwd, foundPath)
	if err != nil {
		rel = foundPath
	}
	rel = filepath.ToSlash(rel)
	lines := strings.Split(string(data), "\n")
	classRe := regexp.MustCompile(`\b(?:class|object)\s+` + regexp.QuoteMeta(compName) + `\b`)
	var memberRe *regexp.Regexp
	if member != "" {
		memberRe = regexp.MustCompile(`\b(?:var|val)\s+` + regexp.QuoteMeta(member) + `\b|\b` + regexp.QuoteMeta(member) + `\s*\(`)
	}
	classLine := 0
	for i, line := range lines {
		if classLine == 0 && classRe.MatchString(line) {
			classLine = i + 1
		}
		if memberRe != nil && i+1 >= classLine && memberRe.MatchString(line) {
			return rel, i + 1, true
		}
	}
	if classLine > 0 {
		return rel, classLine, true
	}
	return rel, 1, true
}

// sourceRef formats a file:line for a component diagnostic, or ""
// when the source cannot be resolved (the caller then says so in
// the message instead of pointing at a bare component name).
func sourceRef(fs *services.FileService, compName, member string) string {
	if path, line, ok := findComponentSource(fs, compName, member); ok {
		return fmt.Sprintf("%s:%d", path, line)
	}
	return ""
}

type PropertyAlignmentRule struct{}

func (r *PropertyAlignmentRule) Name() string {
	return "Property Alignment Check"
}

func (r *PropertyAlignmentRule) Check(fs *services.FileService, cfg *config.Config, comps []blocks.ComponentMetadata, buildInfos []utils.ComponentBuildInfo) []Diagnostic {
	var diags []Diagnostic

	for _, comp := range comps {
		for _, prop := range comp.BlockProperties {
			// The diagnostic points at the property's source
			// line, not at the bare component name: the source
			// file is resolved by class name under src/.
			ref := sourceRef(fs, comp.Name, prop.Name)
			unresolved := ""
			if ref == "" {
				unresolved = fmt.Sprintf(" (no source file found under src/ for component '%s')", comp.Name)
			}
			// Validate if property Name is capitalized properly (App Inventor properties should be PascalCase)
			// First rune, not first byte: string(prop.Name[0]) breaks
			// on a multi-byte first character.
			if prop.Name != "" {
				first, _ := utf8.DecodeRuneInString(prop.Name)
				if !unicode.IsUpper(first) {
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("Component '%s', Property '%s' should start with an uppercase letter (PascalCase).%s", comp.Name, prop.Name, unresolved),
						File:       ref,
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
							Message:    fmt.Sprintf("Component '%s', Property '%s' has default value '%s' but type is boolean.%s", comp.Name, prop.Name, prop.DefaultValue, unresolved),
							File:       ref,
							Suggestion: "Change default value to 'true' or 'false'.",
						})
					}
				} else if isNumericPropertyType(prop.Type) {
					// A numeric property with a non-numeric
					// default used to pass silently and the
					// Designer showed a broken default. Text,
					// list, component and color defaults are
					// left alone — only numbers are checked.
					// ParseFloat alone is not enough: it
					// accepts "NaN", "Inf", "+Inf" and
					// "-Inf", none of which the Designer can
					// use as a default, so non-finite values
					// are rejected too.
					if f, err := strconv.ParseFloat(prop.DefaultValue, 64); err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
						diags = append(diags, Diagnostic{
							Level:      "WARNING",
							Message:    fmt.Sprintf("Component '%s', Property '%s' has default value '%s' but type is %s.%s", comp.Name, prop.Name, prop.DefaultValue, prop.Type, unresolved),
							File:       ref,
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

// assetEscapesAssets reports whether an assets-relative entry escapes
// the assets/ directory: an absolute path or any ".." segment. Such
// an entry must never be resolved with filepath.Join — Join would
// silently point outside assets/ (e.g. "../aixfy.yml" resolves to a
// file that exists, so the check would pass something that is not an
// asset at all). The build's ValidateAssets rejects these too; the
// analyzer must not bless them first.
func assetEscapesAssets(entry string) bool {
	if filepath.IsAbs(entry) || (len(entry) >= 2 && entry[1] == ':') {
		return true
	}
	slashed := strings.ReplaceAll(entry, "\\", "/")
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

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
				if assetEscapesAssets(cleanIcon) {
					diags = append(diags, Diagnostic{
						Level:      "WARNING",
						Message:    fmt.Sprintf("Component '%s' declares icon '%s' in @DesignerComponent but the path escapes the assets/ directory.", comp.Name, cleanIcon),
						File:       "assets/" + cleanIcon,
						Suggestion: "Use a plain file name inside the 'assets/' directory of your project.",
					})
					continue
				}
				iconPath := filepath.Join(assetsDir, cleanIcon)
				if _, err := os.Stat(iconPath); err != nil {
					if os.IsNotExist(err) {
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
					} else {
						// Any other Stat failure (permissions, I/O)
						// is not "the file exists" — say the check
						// itself could not run, instead of passing
						// silently.
						diags = append(diags, Diagnostic{
							Level:      "WARNING",
							Message:    fmt.Sprintf("Component '%s' declares icon '%s' in @DesignerComponent but it could not be checked: %v.", comp.Name, cleanIcon, err),
							File:       "assets/" + cleanIcon,
							Suggestion: fmt.Sprintf("Check that '%s' is readable inside the 'assets/' directory of your project.", cleanIcon),
						})
					}
				}
			}
		}
	}

	// 2. Validate configuration assets declared in aixfy.yml
	if cfg != nil && len(cfg.Assets) > 0 {
		for _, asset := range cfg.Assets {
			if assetEscapesAssets(asset) {
				diags = append(diags, Diagnostic{
					Level:      "ERROR",
					Message:    fmt.Sprintf("Asset '%s' is declared in aixfy.yml but the path escapes the assets/ directory.", asset),
					File:       "aixfy.yml",
					Suggestion: "Use a plain file name inside the 'assets/' directory.",
				})
				continue
			}
			assetPath := filepath.Join(assetsDir, asset)
			if _, err := os.Stat(assetPath); err != nil {
				if os.IsNotExist(err) {
					diags = append(diags, Diagnostic{
						Level:      "ERROR",
						Message:    fmt.Sprintf("Asset '%s' is declared in aixfy.yml but does not exist in the assets/ directory.", asset),
						File:       "aixfy.yml",
						Suggestion: fmt.Sprintf("Place '%s' inside the 'assets/' directory or remove it from aixfy.yml.", asset),
					})
				} else {
					// Any other Stat failure (permissions, I/O)
					// is not "the file exists" — fail loudly
					// instead of passing silently.
					diags = append(diags, Diagnostic{
						Level:      "ERROR",
						Message:    fmt.Sprintf("Asset '%s' is declared in aixfy.yml but it could not be checked: %v.", asset, err),
						File:       "aixfy.yml",
						Suggestion: fmt.Sprintf("Check that '%s' is readable inside the 'assets/' directory.", asset),
					})
				}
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
		// The diagnostic points at the component's source file,
		// not at the bare component name.
		ref := sourceRef(fs, comp.Name, "")
		unresolved := ""
		if ref == "" {
			unresolved = fmt.Sprintf(" (no source file found under src/ for component '%s')", comp.Name)
		}
		if fqcn, exists := seenExact[comp.Name]; exists {
			diags = append(diags, Diagnostic{
				Level:      "ERROR",
				Message:    fmt.Sprintf("Duplicate component name conflict detected! Both '%s' and '%s' use the component name '%s'.%s", fqcn, comp.Type, comp.Name, unresolved),
				File:       ref,
				Suggestion: "Rename one of the component classes to be unique across your package.",
			})
			continue
		}
		seenExact[comp.Name] = comp.Type
		lowerName := strings.ToLower(comp.Name)
		if first, exists := seenLower[lowerName]; exists && first != comp.Name {
			diags = append(diags, Diagnostic{
				Level:      "WARNING",
				Message:    fmt.Sprintf("Components '%s' and '%s' differ only by case, which is confusing in the blocks editor.%s", first, comp.Name, unresolved),
				File:       ref,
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
