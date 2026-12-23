// ProGuard/R8 rules validation for the project's own rules file.
//
// The shrinker reads the effective rules only after the whole
// compile+merge ran, so a typo in src/proguard-rules.pro used to
// cost a full build before failing as a raw shrinker error with
// no file:line pointing at the author's file. validateProguardRules
// runs before compilation (see runPreCompileChecks) and again
// inside gatherProguardRules as a backstop for gathers outside a
// build, so a bad rule fails fast, naming the exact line.
//
// The check is deliberately light: unknown top-level directives
// and unbalanced braces. It never judges class patterns, member
// specs or whether a rule matches anything — that is the
// shrinker's job (and warnProguardRulesMatchingNothing covers
// the matches-nothing case). A valid ProGuard file must pass:
// every line at brace depth 0 is either a comment, a known
// directive, or a continuation of a preceding `-if` condition.
package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
)

// knownProguardDirectives is every top-level option ProGuard
// 7.10 and R8's --pg-compat mode accept. The list is generous on
// purpose: a false positive here would reject a rule the shrinker
// accepts, so anything documented in either tool is allowed.
var knownProguardDirectives = map[string]bool{
	// Keep rules.
	"keep": true, "keepclassmembers": true, "keepclasseswithmembers": true,
	"keepnames": true, "keepclassmembernames": true, "keepclasseswithmembernames": true,
	"keeppackagenames": true, "keepdirectories": true, "keepattributes": true,
	"keepparameternames": true, "keepkotlinmetadata": true,
	// Conditional keep.
	"if": true,
	// Warnings / notes.
	"dontwarn": true, "dontnote": true,
	// Shrinking / obfuscation / optimization switches.
	"dontshrink": true, "dontoptimize": true, "dontobfuscate": true,
	"dontpreverify": true, "dontusemixedcaseclassnames": true,
	"dontskipnonpubliclibraryclasses": true, "dontskipnonpubliclibraryclassmembers": true,
	"skipnonpubliclibraryclasses": true, "skipnonpubliclibraryclassmembers": true,
	"repackageclasses": true, "flattenpackagehierarchy": true,
	"overloadaggressively": true, "useuniqueclassmembernames": true,
	"allowaccessmodification": true, "mergeinterfacesaggressively": true,
	"adaptclassstrings": true, "adaptresourcefilenames": true, "adaptresourcefilecontents": true,
	"assumenosideeffects": true, "assumenoexternalsideeffects": true,
	"assumenoescapingparameters": true,
	"optimizationpasses":         true, "optimizations": true,
	"forceprocessing": true, "defaultpackage": true,
	// Input / output (the CLI sets these itself, but a user rule
	// naming them was accepted before — validation is about
	// typos, not policy, so they stay allowed).
	"injars": true, "outjars": true, "libraryjars": true,
	"basedirectory": true, "include": true,
	// Dictionaries / mapping / output files.
	"obfuscationdictionary": true, "classobfuscationdictionary": true,
	"packageobfuscationdictionary": true, "applymapping": true,
	"renamesourcefileattribute": true,
	"printmapping":              true, "printseeds": true, "printusage": true,
	"printconfiguration": true, "dump": true,
	// Diagnostics.
	"whyareyoukeeping": true, "verbose": true,
	"addconfigurationdebugging": true, "checkdiscard": true,
	"identifiernamestring": true,
	// Compatibility / platform.
	"android": true, "microedition": true, "target": true,
}

// keepRuleModifiers are the comma-suffixed modifiers ProGuard
// allows after a -keep family directive: -keep,allowshrinking.
var keepRuleModifiers = map[string]bool{
	"allowshrinking": true, "allowoptimization": true, "allowobfuscation": true,
}

// validateProguardRules checks the author's rules text and
// returns an error naming the first bad line (path:line), or nil.
// Empty content is fine.
func validateProguardRules(content, path string) error {
	depth := 0
	openLine := 0
	inIf := false
	lines := strings.Split(content, "\n")
	for i, raw := range lines {
		lineNo := i + 1
		// '#' starts a comment to end of line; no ProGuard
		// construct puts a '#' inside a pattern or a string.
		if idx := strings.Index(raw, "#"); idx >= 0 {
			raw = raw[:idx]
		}
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if depth == 0 && !inIf {
			if strings.HasPrefix(line, "}") {
				return fmt.Errorf("%s:%d: unmatched \"}\" — no \"{\" is open here", path, lineNo)
			}
			if !strings.HasPrefix(line, "-") {
				return fmt.Errorf("%s:%d: %q is not a ProGuard rule — a line outside a { } block must start with an option like -keep or -dontwarn", path, lineNo, line)
			}
			if err := validateProguardDirective(line, path, lineNo); err != nil {
				return err
			}
			if directiveName(line) == "if" {
				inIf = true
			}
		} else if depth == 0 && inIf {
			// Continuation of the -if condition: anything until
			// the guarded rule, which starts with '-'.
			if strings.HasPrefix(line, "-") {
				inIf = false
				if err := validateProguardDirective(line, path, lineNo); err != nil {
					return err
				}
				if directiveName(line) == "if" {
					inIf = true
				}
			}
		}
		// Brace balance, counted on every line including member
		// lines (a one-line rule "-keep class X { *; }" opens
		// and closes on the same line).
		for _, ch := range line {
			switch ch {
			case '{':
				if depth == 0 {
					openLine = lineNo
				}
				depth++
			case '}':
				depth--
				if depth < 0 {
					return fmt.Errorf("%s:%d: unmatched \"}\" — no \"{\" is open here", path, lineNo)
				}
			}
		}
	}
	if depth > 0 {
		return fmt.Errorf("%s:%d: unclosed \"{\" — the block opened here never closes (add a \"}\" at the end of the rule)", path, openLine)
	}
	return nil
}

// directiveName returns the option name of a directive line
// ("keep" for "-keep class X {", "if" for "-if class X").
func directiveName(line string) string {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	token := strings.TrimPrefix(fields[0], "-")
	if idx := strings.Index(token, ","); idx >= 0 {
		token = token[:idx]
	}
	return token
}

// validateProguardDirective checks the first token of a
// directive line against the known options, allowing the
// -keep,allowshrinking family of comma modifiers.
func validateProguardDirective(line, path string, lineNo int) error {
	fields := strings.Fields(line)
	token := strings.TrimPrefix(fields[0], "-")
	parts := strings.Split(token, ",")
	name := parts[0]
	if !knownProguardDirectives[name] {
		hint := ""
		if near := closestDirective(name); near != "" {
			hint = fmt.Sprintf(" — did you mean \"-%s\"?", near)
		}
		return fmt.Errorf("%s:%d: unknown ProGuard option \"-%s\"%s", path, lineNo, name, hint)
	}
	for _, mod := range parts[1:] {
		if !keepRuleModifiers[mod] {
			return fmt.Errorf("%s:%d: unknown modifier \",%s\" after \"-%s\" — the keep-rule modifiers are ,allowshrinking ,allowoptimization ,allowobfuscation", path, lineNo, mod, name)
		}
	}
	return nil
}

// closestDirective returns the known directive within edit
// distance 2 of name, or "" — the "did you mean" hint for a
// mistyped option.
func closestDirective(name string) string {
	best := ""
	bestDist := 3
	for known := range knownProguardDirectives {
		if d := editDistance(name, known); d < bestDist {
			bestDist = d
			best = known
		}
	}
	return best
}

// editDistance is the plain Levenshtein distance over runes.
// (min3 lives in manifest_classes.go.)
func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur := make([]int, len(br)+1)
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min3(cur[j-1]+1, prev[j]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(br)]
}

// countShrinkerRules counts the actual rules in a gathered rules
// list — one per directive (a { } block counts once, however many
// lines it spans) — the number printed next to the kept rules file
// so the author sees at a glance how much the shrinker was told.
// The old version counted slice elements, so a whole local file or
// AAR proguard.txt appended as one element counted as one rule
// whatever it held (AdMob printed 89 for a file holding 134).
func countShrinkerRules(rules []string) int {
	n := 0
	for _, u := range splitProguardRuleUnits(rules) {
		if u.rule {
			n++
		}
	}
	return n
}

// projectManifestPackage resolves the package the Fast
// %packageName% placeholder in src/proguard-rules.pro stands
// for: aixfy.yml's package when set, else the src manifest's
// package attribute. "" when neither names one — the placeholder
// then stays and the shrinker error names it, as before.
func (bc *BuildCommand) projectManifestPackage(cfg *config.Config) string {
	if cfg != nil && cfg.Package != "" {
		return cfg.Package
	}
	data, err := os.ReadFile(filepath.Join(bc.fs.SrcDir(), "AndroidManifest.xml"))
	if err != nil {
		return ""
	}
	m := manifestPackageRe.FindSubmatch(data)
	if m == nil {
		return ""
	}
	if len(m[1]) > 0 {
		return string(m[1])
	}
	return string(m[2])
}
