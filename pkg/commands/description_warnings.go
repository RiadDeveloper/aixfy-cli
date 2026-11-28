// Empty-description warnings: after a build, list every block (and
// component) whose description is empty, in one collected warning
// block. Warning only — never a build failure.
//
// Why this matters (grounded in MIT's own code, appinventor-sources):
// ComponentProcessor.Feature.setDescription falls back to a useless
// "<Type> for <Name>" placeholder — "Method for Foo", "Property for
// Bar", "Component for Baz" — when a description is empty, and that
// placeholder is what the Designer shows as the block's help text.
// A description counts as empty the way MIT resolves it: the
// annotation's description() when non-empty, else the Javadoc
// comment above the member (processMethods / processEvents /
// executableElementToProperty), and for the component the
// @DesignerComponent description when non-empty, else the class
// Javadoc. A property documented on only one side of a getter/setter
// pair counts as described (the processor merges the two). What the
// Designer actually displays is the plain-text form of that
// description — Feature.toPlainDescription strips {@link}/{@code},
// cuts everything from the first block tag (@param, @author, ...)
// onward, and strips markup — so a Javadoc that is only "@param ..."
// tags displays as the placeholder too, and warns here as well.
//
// Source of truth: the fresh build's components.json, the data the
// annotation processor already produced — it reads the
// @SimpleFunction / @SimpleProperty / @SimpleEvent /
// @DesignerComponent annotations and the Javadocs, merges
// getter/setter descriptions, and emits one resolved "description"
// per block (emit/Docs.kt, block/Funcs.kt, block/Events.kt,
// block/Props.kt). Reading that file means this check never
// re-parses source and never re-implements MIT's
// annotation-vs-Javadoc resolution in Go; it covers Java, Kotlin
// and Xtend uniformly, because the processor already handled all
// three. The one thing components.json does NOT carry is a
// component-level "description" key — the processor emits only
// "helpString" (HTML from designerHelpDescription, else the
// @DesignerComponent description) — so the component check reads
// that: a blank helpString means both are empty. If a future
// processor ever emits a "description" key for the component, it
// is used instead. Designer-only properties ("properties" in
// components.json) are not blocks and are out of scope — only
// blockProperties warn.
package commands

import (
	"fmt"
	"html"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// undescribedItem is one block — or one whole component — with no
// description. Kind is "method", "event", "property" or "component";
// Name is the block name, "" for a component.
type undescribedItem struct {
	Component string
	Name      string
	Kind      string
}

// plainLinkRe, plainCodeRe, plainKramdownRe and the two markup
// patterns below are a direct port of MIT's
// Feature.toPlainDescription (ComponentProcessor.java): inline
// {@link ...} / {@linkplain ...} tags become their label,
// {@code ...} becomes its text, everything from the first
// unescaped @ onward is dropped, kramdown attribute lists ({:...})
// are removed, and the remaining markup is unescaped.
var (
	plainLinkRe     = regexp.MustCompile(`\{@link(?:plain)?\s+([A-Za-z0-9_.]*)#?([A-Za-z0-9_]*)(?:\([^)]*\))?(?:\s+([^}]*))?\}`)
	plainCodeRe     = regexp.MustCompile(`\{@code ([^}]*)\}`)
	plainKramdownRe = regexp.MustCompile(`\{:[^}]*\}`)
	plainEscapeRe   = regexp.MustCompile(`\\(.)`)
	plainMdLinkRe   = regexp.MustCompile(`\[([a-zA-Z0-9]*)\]\(#.*\)`)
	helpTagRe       = regexp.MustCompile(`<[^>]*>`)
)

// plainDescription renders a components.json description the way
// MIT displays it as a tooltip: inline tags replaced by their
// text, everything from the first block tag (@param, @author, ...)
// onward cut, kramdown attributes and markup stripped, trimmed.
// A description that renders to nothing — empty, whitespace-only,
// or only block tags — is what MIT replaces with its
// "Method for Foo" placeholder.
func plainDescription(description string) string {
	result := plainLinkRe.ReplaceAllStringFunc(description, func(match string) string {
		parts := plainLinkRe.FindStringSubmatch(match)
		label := ""
		if len(parts) > 3 && parts[3] != "" {
			label = parts[3]
		} else if len(parts) > 2 && parts[2] != "" {
			label = parts[2]
		} else if len(parts) > 1 {
			label = parts[1]
		}
		if label == "Form" {
			label = "Screen"
		}
		return strings.TrimSpace(label)
	})
	result = plainCodeRe.ReplaceAllString(result, "$1")
	result = plainCutAtBlockTag(result)
	result = plainKramdownRe.ReplaceAllString(result, "")
	result = plainEscapeRe.ReplaceAllString(result, "$1")
	result = plainMdLinkRe.ReplaceAllString(result, "$1")
	return strings.TrimSpace(result)
}

// plainCutAtBlockTag is MIT's `result.split("(?<!\\\\)@")[0]`:
// everything from the first @ that is not escaped by a backslash
// onward is dropped. (Go's regexp has no lookbehind, so this is a
// plain scan instead of a pattern.)
func plainCutAtBlockTag(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] != '@' {
			continue
		}
		if i > 0 && s[i-1] == '\\' {
			continue
		}
		return s[:i]
	}
	return s
}

// isUndescribedBlock reports whether one components.json
// "description" value leaves MIT with nothing to show: missing,
// not a string, empty, whitespace-only, or blank once rendered
// as plain text (see plainDescription).
func isUndescribedBlock(description interface{}) bool {
	text, ok := description.(string)
	if !ok {
		return true
	}
	return plainDescription(text) == ""
}

// isUndescribedComponent reports whether a component descriptor
// has no description of its own. The processor writes no
// component-level "description" key (see the package comment), so
// the check reads "helpString" — HTML from
// designerHelpDescription, else the @DesignerComponent
// description — stripped of tags and unescaped: blank means both
// are empty. A "description" key, when present, is used directly
// instead (a component with help text but no description still
// warns then, because its palette tooltip is empty).
func isUndescribedComponent(comp map[string]interface{}) bool {
	if raw, ok := comp["description"]; ok {
		if text, isStr := raw.(string); isStr {
			return plainDescription(text) == ""
		}
	}
	raw, _ := comp["helpString"].(string)
	text := html.UnescapeString(helpTagRe.ReplaceAllString(raw, ""))
	return strings.TrimSpace(text) == ""
}

// findUndescribed collects every undescribed block and component
// out of a parsed components.json, in file order by component; a
// component's own missing description comes first, then its
// methods, events and block properties, each sorted by name, so
// the warning reads the same every time regardless of block order
// in the file.
func findUndescribed(comps []map[string]interface{}) []undescribedItem {
	var out []undescribedItem
	for _, comp := range comps {
		name, _ := comp["name"].(string)
		if name == "" {
			typ, _ := comp["type"].(string)
			name = guardSimpleName(typ)
		}
		if name == "" {
			name = "(unnamed component)"
		}
		if isUndescribedComponent(comp) {
			out = append(out, undescribedItem{Component: name, Kind: "component"})
		}
		for _, kind := range []struct {
			key  string
			kind string
		}{
			{"methods", "method"},
			{"events", "event"},
			{"blockProperties", "property"},
		} {
			blocks := guardBlockList(comp, kind.key)
			sort.Slice(blocks, func(i, j int) bool {
				ni, _ := blocks[i]["name"].(string)
				nj, _ := blocks[j]["name"].(string)
				return ni < nj
			})
			for _, b := range blocks {
				blockName, _ := b["name"].(string)
				if blockName == "" {
					continue
				}
				if isUndescribedBlock(b["description"]) {
					out = append(out, undescribedItem{Component: name, Name: blockName, Kind: kind.kind})
				}
			}
		}
	}
	return out
}

// descriptionWarningText renders the one collected warning block
// for a build: a single heading naming the count and the fix,
// then one line per undescribed block — component and exact block
// name, so the developer can fix them all in one pass. "" when
// nothing is undescribed.
func descriptionWarningText(items []undescribedItem) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	if len(items) == 1 {
		b.WriteString("MISSING DESCRIPTIONS: 1 block/component has no description, so the Designer shows no help text for it — MIT fills in a useless \"Method for Foo\" placeholder when a description is empty. Add description=\"...\" to the annotation, or a Javadoc comment above the member, and rebuild:\n")
	} else {
		fmt.Fprintf(&b, "MISSING DESCRIPTIONS: %d blocks/components have no description, so the Designer shows no help text for them — MIT fills in a useless \"Method for Foo\" placeholder when a description is empty. Add description=\"...\" to the annotation, or a Javadoc comment above the member, and rebuild:\n", len(items))
	}
	for _, it := range items {
		if it.Kind == "component" {
			fmt.Fprintf(&b, "  - %s (component)\n", it.Component)
		} else {
			fmt.Fprintf(&b, "  - %s.%s (%s)\n", it.Component, it.Name, it.Kind)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// runDescriptionWarnings reads the fresh build's components.json
// and prints the one collected missing-description warning. It
// never fails the build: an unreadable or unparsable
// components.json is a debug line, because the build itself
// already succeeded and the warning is advisory.
func (bc *BuildCommand) runDescriptionWarnings() {
	comps, err := readGuardComponentsFile(filepath.Join(bc.fs.BuildRawDir(), "components.json"))
	if err != nil {
		bc.lgr.Dbg(fmt.Sprintf("description warnings skipped: %v", err))
		return
	}
	if warn := descriptionWarningText(findUndescribed(comps)); warn != "" {
		bc.lgr.Warn(warn)
	}
}
