package analyzer

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// NamingConventionRule — MIT's naming conventions for extensions
// (community topic 22186, Taifun): UpperCamelCase for the component
// and for property, method and event names, lowerCamelCase for
// parameter names, no underscores anywhere. Fast prints these as
// warnings (v1.2.1, extended v1.2.2 to helper blocks, choice
// arguments and fn/event parameters; moved into the annotation
// processor in v4.5.0) — so this rule warns only, and the build
// continues.
//
// Scope (Fast's posts 117 + 122): component / property / method /
// event names, helper-block names, arguments of choices, parameters
// of functions and events. The exact warning text is aixfy's own
// (Fast publishes none), and two predicates are aixfy's own because
// Fast's are UNKNOWN: helper-block names are the OptionList enum
// TYPE names (UpperCamelCase, like every other block-visible name),
// and choice arguments are the enum CONSTANT names, checked for the
// standard Java enum-constant style (all caps, digits, underscores)
// — MIT's own option enums are written that way, and the constant
// shows verbatim in the dropdown, so a lowercase constant is a
// visible mistake, not a style nit.
type NamingConventionRule struct{}

func (r *NamingConventionRule) Name() string { return "NamingConvention" }

// isUpperCamelCase reports whether name follows MIT's UpperCamelCase:
// first letter capital, no underscores. Acronyms (URL, HTTP) pass —
// they are capitalised throughout, which is the convention's own
// allowance for initialisms. The check is Unicode-aware: Java and
// Kotlin identifiers may hold Unicode letters (café is a valid name),
// so an ASCII-only regex would warn about a correct name with the
// identical string as its own suggestion.
func isUpperCamelCase(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if !unicode.IsUpper(r) {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// isLowerCamelCase reports whether name follows MIT's lowerCamelCase:
// first letter lower-case, no underscores. Unicode-aware, like
// isUpperCamelCase.
func isLowerCamelCase(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if !unicode.IsLower(r) {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// isSizeX reports whether runes[i] is the small "x" of a size like
// 320x50 — flanked by digits on both sides. That x reads as
// "by" (320 by 50), not as a letter of a word, so it stays small
// even in an otherwise upper-case constant: BANNER_320x50 is
// already correct and must not be flagged or "fixed" to 320X50.
// An x anywhere else (x50, sizeX) is an ordinary letter.
func isSizeX(runes []rune, i int) bool {
	return (runes[i] == 'x' || runes[i] == 'X') &&
		i > 0 && unicode.IsDigit(runes[i-1]) &&
		i+1 < len(runes) && unicode.IsDigit(runes[i+1])
}

// isEnumConst reports whether name follows the standard Java
// enum-constant style: all caps, digits, single underscores between
// words (CAFÉ counts — É is an upper-case letter). The small x of a
// size (BANNER_320x50) also counts. A doubled, leading or trailing
// underscore does not: ADAPTIVE__FULL_WIDTH is exactly the wrong
// rename an earlier version of this warning suggested, so it is
// flagged and the suggestion cleans it back to one underscore.
func isEnumConst(name string) bool {
	runes := []rune(name)
	if len(runes) == 0 || !unicode.IsUpper(runes[0]) {
		return false
	}
	for i, r := range runes {
		switch {
		case unicode.IsUpper(r) || unicode.IsDigit(r):
		case r == 'x' && isSizeX(runes, i):
		case r == '_' && i > 0 && i+1 < len(runes) && runes[i-1] != '_':
		default:
			return false
		}
	}
	return true
}

// toUpperCamel converts a name to its UpperCamelCase form: split on
// underscores and on lower->Upper boundaries, TitleCase each word.
// An acronym boundary (URLFetcher -> URL + Fetcher) splits too, and
// a word that is already all-caps (URL, HTTP) is preserved as-is —
// lowercasing it wholesale used to suggest GetUrl for getURL, when
// MIT's own convention keeps the initialism (GetURL).
func toUpperCamel(name string) string {
	runes := []rune(name)
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = nil
		}
	}
	for i, c := range runes {
		if c == '_' {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsUpper(c) && (unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower)) {
				flush()
			}
		}
		cur = append(cur, c)
	}
	flush()
	var b strings.Builder
	for _, w := range words {
		if w == "" {
			continue
		}
		if isAllCapsWord(w) {
			b.WriteString(w)
			continue
		}
		r := []rune(strings.ToLower(w))
		r[0] = unicode.ToUpper(r[0])
		b.WriteString(string(r))
	}
	return b.String()
}

// isAllCapsWord reports whether w is more than one character and all
// upper-case letters (digits allowed): an acronym to preserve.
func isAllCapsWord(w string) bool {
	runes := []rune(w)
	if len(runes) <= 1 {
		return false
	}
	for _, r := range runes {
		if !unicode.IsUpper(r) && !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// toLowerCamel converts a name to its lowerCamelCase form.
func toLowerCamel(name string) string {
	up := toUpperCamel(name)
	if up == "" {
		return up
	}
	r := []rune(up)
	r[0] = unicode.ToLower(r[0])
	return string(r)
}

// toUpperSnake converts an enum constant name to UPPER_SNAKE_CASE.
// Words are split on underscores and on camel-case boundaries, then
// joined with single underscores, so the suggestion never contains
// a double underscore: ADAPTIVE_FullWidth becomes
// ADAPTIVE_FULL_WIDTH (the old conversion kept the existing
// underscore and added another before the capital F, suggesting
// ADAPTIVE__FULL_WIDTH). A segment that is already upper case is
// left untouched, and the small x of a size stays small:
// banner_320X50 becomes BANNER_320x50, never BANNER_320X50.
func toUpperSnake(name string) string {
	runes := []rune(name)
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, string(cur))
			cur = nil
		}
	}
	var prev rune // previous rune as written (cur holds upper-cased)
	for i, c := range runes {
		if c == '_' {
			flush()
			prev = 0
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(c) && !isSizeX(runes, i) {
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1]) && !isSizeX(runes, i+1)
			// lower->Upper (FullWidth), acronym->Word
			// (URLFetcher), and digit->Word (320x50Full)
			// are word boundaries. A capital that merely
			// starts a segment (the F in _FullWidth, cur
			// empty) or continues an acronym (the R in
			// URL) is not.
			if unicode.IsLower(prev) || (unicode.IsUpper(prev) && nextLower) || (unicode.IsDigit(prev) && nextLower) {
				flush()
			}
		}
		if isSizeX(runes, i) {
			cur = append(cur, 'x')
		} else {
			cur = append(cur, unicode.ToUpper(c))
		}
		prev = c
	}
	flush()
	return strings.Join(words, "_")
}

func (r *NamingConventionRule) Check(ctx *SourceContext) []Diagnostic {
	var diags []Diagnostic
	warn := func(file string, line int, suggestion, format string, args ...any) {
		diags = append(diags, Diagnostic{
			Level:      "WARNING",
			Message:    fmt.Sprintf(format, args...),
			File:       fmt.Sprintf("%s:%d", file, line),
			Suggestion: suggestion,
		})
	}

	// Component names: one component per file in practice — the
	// class carrying the block declarations. Checked once per
	// class, not once per member.
	seenClass := make(map[string]bool)
	for _, d := range ctx.Decls {
		if seenClass[d.Class] {
			continue
		}
		seenClass[d.Class] = true
		if !isUpperCamelCase(d.Class) {
			warn(d.File, d.Line, fmt.Sprintf("Rename it to %q.", toUpperCamel(d.Class)), "Component name %q should be UpperCamelCase (e.g. %q) — MIT's naming conventions (community topic 22186) ask for a capital first letter and no underscores.", d.Class, toUpperCamel(d.Class))
		}
	}

	for _, d := range ctx.Decls {
		kindName := d.Kind
		switch d.Kind {
		case "method":
			kindName = "Method"
		case "event":
			kindName = "Event"
		case "property":
			kindName = "Property"
		}
		if !isUpperCamelCase(d.Name) {
			diags = append(diags, Diagnostic{
				Level:      "WARNING",
				Message:    fmt.Sprintf("%s name %q should be UpperCamelCase (e.g. %q) — MIT's naming conventions (community topic 22186) ask for a capital first letter and no underscores.", kindName, d.Name, toUpperCamel(d.Name)),
				File:       fmt.Sprintf("%s:%d", d.File, d.Line),
				Suggestion: fmt.Sprintf("Rename it to %q.", toUpperCamel(d.Name)),
			})
		}
		for i, p := range d.ParamNames {
			if p == "" {
				continue
			}
			// A parameter named `_` (or only underscores) is the
			// conventional unused name in Kotlin: warning about it
			// suggests renaming it to "" — an empty suggestion
			// that cannot be followed (P2-05).
			if strings.Trim(p, "_") == "" {
				continue
			}
			if !isLowerCamelCase(p) {
				diags = append(diags, Diagnostic{
					Level:      "WARNING",
					Message:    fmt.Sprintf("Parameter %q of %s %q should be lowerCamelCase (e.g. %q) — MIT's naming conventions (community topic 22186) ask for a lower-case first letter and no underscores.", p, kindName, d.Name, toLowerCamel(p)),
					File:       fmt.Sprintf("%s:%d", d.File, d.Line),
					Suggestion: fmt.Sprintf("Rename parameter %d to %q.", i+1, toLowerCamel(p)),
				})
			}
		}
	}

	// Helper blocks: the OptionList enums behind @Options dropdowns.
	// Their type names are block-visible, so they follow the same
	// UpperCamelCase rule; their constants are the choice arguments
	// shown in the dropdown, checked for enum-constant style.
	_, depIfaces := ctx.DepOptionEnums()
	optionEnums, _ := collectOptionListEnums(ctx.Files, depIfaces)
	for _, f := range ctx.Files {
		for _, e := range scanOptionEnums(f) {
			if !optionEnums[e.name] && !optionEnums[e.fqName] {
				continue // not an OptionList enum — not a helper block
			}
			if !isUpperCamelCase(e.name) {
				warn(f.Path, e.line, fmt.Sprintf("Rename it to %q.", toUpperCamel(e.name)), "Helper-block enum %q should be UpperCamelCase (e.g. %q) — it names the dropdown shown in the Designer.", e.name, toUpperCamel(e.name))
			}
			var bad []enumConst
			for _, c := range e.consts {
				if !isEnumConst(c.name) {
					bad = append(bad, c)
				}
			}
			if len(bad) == 0 {
				continue
			}
			// One diagnostic per helper block, not one per
			// choice: an enum like BannerSize has 12 mixed-case
			// choices, and 12 near-identical 4-line warnings
			// drowned every build. The single warning lists
			// every offending choice with its suggested rename.
			var pairs []string
			for _, c := range bad {
				pairs = append(pairs, fmt.Sprintf("%q → %q", c.name, toUpperSnake(c.name)))
			}
			choiceWord := "choice"
			if len(bad) > 1 {
				choiceWord = "choices"
			}
			diags = append(diags, Diagnostic{
				Level:      "WARNING",
				Message:    fmt.Sprintf("%d %s in helper block %q should be written in upper case — the names show verbatim in the dropdown: %s.", len(bad), choiceWord, e.name, strings.Join(pairs, ", ")),
				File:       fmt.Sprintf("%s:%d", f.Path, e.line),
				Suggestion: fmt.Sprintf("Rename the %s to upper case (e.g. %q).", choiceWord, toUpperSnake(bad[0].name)),
			})
		}
	}
	return diags
}

// optionEnum is one enum declaration in a source file: its simple and
// fully-qualified names and its constants (name + line each).
type optionEnum struct {
	name   string
	fqName string
	line   int
	consts []enumConst
}

type enumConst struct {
	name string
	line int
}

var (
	// The enum-declaration patterns live in sources.go (javaEnumRe /
	// ktEnumRe) — the same package already compiled them there, so
	// this file reuses them instead of compiling identical copies.
	enumIdentRe = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*`)
)

// scanOptionEnums finds the enum declarations in one file with their
// constants. Constants are the identifiers at the start of the enum
// body, comma-separated, up to the first ';' (or the closing brace):
// `enum Size { SMALL, MEDIUM, LARGE }` and
// `enum Size { SMALL("s"), MEDIUM("m"); ... }` both yield the three
// names. Anything after the first ';' is methods/fields, not choices.
// The scan runs over comment- and string-stripped text, so a '}' in a
// comment before the terminating ';' cannot truncate the list, and a
// ';' inside a constant's class-body method does not end it either:
// the loop stops only at a ';' at depth 1 (the constants'
// terminator), never at one nested inside a class body.
func scanOptionEnums(f SourceFile) []optionEnum {
	text := cleanedSourceText(f.Lines)
	pkg := ""
	if m := enumPkgRe.FindStringSubmatch(text); m != nil {
		pkg = m[1]
	}
	enumRe := javaEnumRe
	if f.Lang == "kotlin" {
		enumRe = ktEnumRe
	}
	var out []optionEnum
	for _, loc := range enumRe.FindAllStringSubmatchIndex(text, -1) {
		name := text[loc[2]:loc[3]]
		line := 1 + strings.Count(text[:loc[0]], "\n")
		fq := name
		if pkg != "" {
			fq = pkg + "." + name
		}
		e := optionEnum{name: name, fqName: fq, line: line}
		// The body opens at the first '{' after the declaration;
		// constants run to the first ';' at depth 0 inside it.
		rest := text[loc[1]:]
		open := strings.Index(rest, "{")
		if open < 0 {
			out = append(out, e)
			continue
		}
		body := rest[open+1:]
		depth := 1
		i := 0
	scanBody:
		for i < len(body) && depth > 0 {
			c := body[i]
			switch c {
			case '{':
				depth++
				i++
			case '}':
				depth--
				i++
			case ';':
				if depth == 1 {
					// The constants' terminator: stop here.
					// (A ';' at a deeper depth — inside a
					// constant's class-body method — is not
					// the terminator and is skipped.)
					break scanBody
				}
				i++
			case '\'':
				// C-P2-2: a char literal must not end the
				// constant list either — `SEMI(';')` holds a
				// ';' at depth 1 that is data, not the
				// terminator. Skip the literal whole.
				end, _ := skipQuoted(body, i)
				if end <= i {
					i++
				} else {
					i = end
				}
			case '"':
				i++
				for i < len(body) && body[i] != '"' {
					if body[i] == '\\' {
						i++
					}
					i++
				}
				if i < len(body) {
					i++
				}
			default:
				i++
			}
		}
		constsText := body[:i]
		baseLine := line + strings.Count(rest[:open+1], "\n")
		e.consts = parseEnumConsts(constsText, baseLine)
		out = append(out, e)
	}
	return out
}

// parseEnumConsts splits an enum constant list on top-level commas and
// takes the leading identifier of each part, with its line number.
// Lines are tracked positionally: a constant's text may be a
// substring of an earlier constant (LARGE_PORTRAIT_ADAPTIVE_FullWidth
// contains PORTRAIT_ADAPTIVE_FullWidth), so locating a part with a
// whole-text search would point at the wrong line.
func parseEnumConsts(list string, baseLine int) []enumConst {
	var consts []enumConst
	cursor := 0
	for _, raw := range splitParams(list) {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		// C-P2-2: a constant may carry annotations
		// (`@Deprecated SMALL`, `@A @B(1) MEDIUM`) — strip
		// them first, or the anchored identifier regex sees
		// the '@' and the constant is silently dropped.
		stripped := stripLeadingAnnotations(part)
		// Skip anything that is not a constant: a stray annotation
		// or a constructor call fragment.
		m := enumIdentRe.FindString(stripped)
		if m == "" {
			continue
		}
		line := baseLine
		if rel := strings.Index(list[cursor:], raw); rel >= 0 {
			abs := cursor + rel + strings.Index(raw, part) + (len(part) - len(stripped))
			line += strings.Count(list[:abs], "\n")
			cursor += rel + len(raw)
		}
		consts = append(consts, enumConst{name: m, line: line})
	}
	return consts
}

// stripLeadingAnnotations removes Java/Kotlin annotations from the
// start of an enum constant part: `@Deprecated SMALL`,
// `@A @B(1, 2) MEDIUM`, `@field:JsonIgnore LARGE`. Each annotation is
// '@' + a dotted name (a Kotlin use-site target such as `field:`
// rides along) + an optional balanced argument list; whitespace
// between annotations and the constant is skipped too.
func stripLeadingAnnotations(s string) string {
	for {
		rest := strings.TrimLeft(s, " \t\r\n")
		if !strings.HasPrefix(rest, "@") {
			return rest
		}
		i := 1
		for i < len(rest) {
			r, w := utf8.DecodeRuneInString(rest[i:])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '.' || r == ':' {
				i += w
				continue
			}
			break
		}
		if i == 1 {
			// '@' with no name — not an annotation; leave it.
			return rest
		}
		if i < len(rest) && rest[i] == '(' {
			depth := 0
			for i < len(rest) {
				c := rest[i]
				if c == '"' || c == '\'' {
					end, _ := skipQuoted(rest, i)
					if end <= i {
						i++
					} else {
						i = end
					}
					continue
				}
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
					i++
					if depth == 0 {
						break
					}
					continue
				}
				i++
			}
		}
		s = rest[i:]
	}
}
