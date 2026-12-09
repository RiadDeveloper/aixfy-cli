package commands

// ProGuard/R8 rule rewriting through the relocation map (audit item (c),
// 2026-11-23).
//
// Relocation runs before R8/ProGuard and renames the merged jar's
// classes, but `gatherProguardRules` used to hand the shrinker the
// rules verbatim — so a local `src/proguard-rules.pro` rule naming
// `com.google.gson.JsonParser` matched nothing after the class had
// moved to `<ext>.repacked.com.google.gson.JsonParser`, and R8
// silently dropped the class. The shrinker treats a non-matching
// -keep as a silent no-op, so the author's keep just stopped
// working with no warning.
//
// The fix rewrites the WHOLE final rule list through the relocation
// map at the end of gatherProguardRules (local rules, collected AAR
// rules and generated keeps alike). The rewriter is
// ProGuard-grammar-aware, not a blind string replace: it rewrites
// only class-name positions — the class pattern of a -keep*
// directive, the class after `extends`/`implements`, the patterns of
// -dontwarn/-dontnote/-assumenosideeffects/-whyareyoukeeping, and
// the package patterns of -keeppackagenames, plus the class-name
// tokens of member specs inside `{ ... }` (FIMP-5: a keep rule whose
// member signature names a relocated class — e.g. `-keep class X {
// void m(com.google.gson.Gson); }` — used to stop matching after
// relocation, so the member could be removed or renamed) — and never
// touches -repackageclasses (a *target* package, not a class
// reference), -keepattributes values, or comment text.
//
// A token is rewritten only when it exactly names a relocated class,
// names a relocated class's inner class (`Outer$Inner`, `Outer$*`),
// or is a wildcard/package pattern whose base is a package that
// holds relocated classes (`com.google.gson.**`). A wildcard over a
// package that only *partly* relocated (say `com.google.**` when
// only `com.google.gson` moved) is left alone: rewriting it would
// also move the classes that stayed put.
//
// Scope note: repackaged AARs have their own per-AAR specs
// (aarrename.go, `relocation-<stem>.txt`), but their classes are not
// R8 inputs — shipped AARs are not shrunk — so their maps are out
// of scope for this rewrite. Collected AAR `proguard.txt` rules that
// name classes of an AAR whose classes *were* merged into
// AndroidRuntime.jar are covered by the main-jar map.
//
// The reorder alternative (shrink-then-relocate) was proven
// unworkable and is not attempted: both shrinkers obfuscate by
// default, so after shrinking the classes no longer carry their
// package prefixes and `relocate:` would match nothing.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// relocationInfo is what relocateArtJar records about one build's
// relocation: the map from original dotted class name to relocated
// dotted class name, the dotted relocation prefix, the packages
// that hold relocated classes, and every class name in the merged
// jar before relocation (for the matches-nothing warning).
type relocationInfo struct {
	// prefix is the dotted relocation prefix, with a trailing dot
	// (e.g. "com.riaddeveloper.relocate.repacked.").
	prefix string
	// classes maps original dotted name -> relocated dotted name.
	classes map[string]string
	// packages is the set of packages holding relocated classes.
	packages map[string]bool
	// preClasses is every dotted class name in the merged jar
	// before relocation. Nil when the info came from parsing
	// relocation.txt (which lists only the moved classes).
	preClasses map[string]bool
}

// parseRelocationSpec parses the relocation.txt written by
// relocateArtJar: one `prefix <internal>/` line plus one `class
// <internal-name>` line per moved class. It returns an info with
// preClasses nil — the spec does not list the classes that stayed.
func parseRelocationSpec(data []byte) *relocationInfo {
	info := &relocationInfo{classes: make(map[string]string), packages: make(map[string]bool)}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "prefix "); ok {
			info.prefix = strings.ReplaceAll(strings.TrimSpace(rest), "/", ".")
			continue
		}
		if rest, ok := strings.CutPrefix(line, "class "); ok {
			internal := strings.TrimSpace(rest)
			dotted := strings.ReplaceAll(internal, "/", ".")
			info.classes[dotted] = info.prefix + dotted
			if i := strings.LastIndex(dotted, "."); i > 0 {
				info.packages[dotted[:i]] = true
			}
		}
	}
	if len(info.classes) == 0 {
		return nil
	}
	return info
}

// relocationForGather returns the relocation info for this build:
// the map relocateArtJar stored on the BuildCommand, falling back
// to parsing <BuildDir>/relocation.txt. Nil when there is no
// relocation (no `relocate:`, or gather called outside a build),
// in which case the rules pass through byte-identical.
//
// The file fallback is only for gathers outside a build: inside a
// build, gatherProguardRules deletes a stale relocation.txt first
// when the current build does no relocation (R2-B2), and
// relocateArtJar deletes it when nothing matched — so the fallback
// never sees a spec from an earlier build.
func (bc *BuildCommand) relocationForGather() *relocationInfo {
	if bc.relocation != nil {
		return bc.relocation
	}
	data, err := os.ReadFile(filepath.Join(bc.fs.BuildDir(), "relocation.txt"))
	if err != nil {
		return nil
	}
	return parseRelocationSpec(data)
}

// removeStaleRelocationSpec deletes <BuildDir>/relocation.txt when
// the current build does no relocation (R2-B2): the file is only
// ever written by relocateArtJar, and relocationForGather falls
// back to parsing it — so a spec left by an earlier build that DID
// relocate would otherwise rewrite this build's keep rules through
// a map that no longer describes the merged jar. Best-effort: a
// missing file is the normal case, and a removal failure only
// leaves the stale file for the next build's sweep.
func (bc *BuildCommand) removeStaleRelocationSpec() {
	specPath := filepath.Join(bc.fs.BuildDir(), "relocation.txt")
	if err := os.Remove(specPath); err == nil {
		bc.lgr.Info("Relocation: removed stale relocation.txt — this build does no relocation.")
	}
}

// proguardToken is one whitespace-separated token of a rule head,
// with its byte offsets so edits can be applied without disturbing
// the surrounding spacing.
type proguardToken struct {
	start, end int
	text       string
}

// proguardTokens splits a rule head on whitespace, keeping offsets.
func proguardTokens(head string) []proguardToken {
	var toks []proguardToken
	i := 0
	for i < len(head) {
		for i < len(head) && (head[i] == ' ' || head[i] == '\t') {
			i++
		}
		if i >= len(head) {
			break
		}
		j := i
		for j < len(head) && head[j] != ' ' && head[j] != '\t' {
			j++
		}
		toks = append(toks, proguardToken{start: i, end: j, text: head[i:j]})
		i = j
	}
	return toks
}

// proguardClassPosition is a token of a rule head that names a class
// (or package) in a class-name position: the class pattern of a
// -keep* directive, the class after extends/implements, an
// annotation class, or a -dontwarn/-dontnote/-keeppackagenames
// pattern. `annotation` marks an `@...` token.
type proguardClassPosition struct {
	start, end int
	text       string
	annotation bool
}

// scanProguardHead calls fn for every class-name position in a rule
// head (the part of a rule line before any `{`). Lines that are not
// a directive (no leading `-...`) have no positions.
func scanProguardHead(head string, fn func(pos proguardClassPosition)) {
	toks := proguardTokens(head)
	if len(toks) == 0 || !strings.HasPrefix(toks[0].text, "-") {
		return
	}
	// emit splits a possibly comma-joined token into its parts.
	emit := func(t proguardToken) {
		parts := strings.Split(t.text, ",")
		off := t.start
		for _, p := range parts {
			if p != "" {
				fn(proguardClassPosition{start: off, end: off + len(p), text: p, annotation: strings.HasPrefix(p, "@")})
			}
			off += len(p) + 1 // the comma
		}
	}
	switch toks[0].text {
	case "-keeppackagenames", "-dontwarn", "-dontnote":
		// Every argument is a class/package pattern.
		for _, t := range toks[1:] {
			emit(t)
		}
	case "-keep", "-keepclassmembers", "-keepclasseswithmembers", "-keepnames", "-keepclassmembernames":
		// [-keep] [modifiers] [access flags] [@annotation] class|interface|enum <name>
		// [extends <name>] [implements <name>] — skip everything up
		// to the class keyword, rewriting @annotation tokens on
		// the way; then the class pattern, then extends/implements.
		i := 1
		for i < len(toks) {
			t := toks[i]
			switch t.text {
			case "class", "interface", "enum", "@interface":
				i++
				if i < len(toks) {
					emit(toks[i])
					i++
				}
				// extends/implements clauses after the class.
				for i < len(toks) {
					if toks[i].text == "extends" || toks[i].text == "implements" {
						i++
						if i < len(toks) {
							emit(toks[i])
							i++
						}
						continue
					}
					i++
				}
				return
			default:
				if strings.HasPrefix(t.text, "@") {
					emit(t)
				}
				i++
			}
		}
	case "-assumenosideeffects", "-whyareyoukeeping":
		// class <name> — the class after the `class` keyword.
		for i := 1; i < len(toks); i++ {
			if toks[i].text == "class" || toks[i].text == "interface" || toks[i].text == "enum" {
				if i+1 < len(toks) {
					emit(toks[i+1])
				}
				return
			}
		}
	default:
		// Every other directive (-repackageclasses, -keepattributes,
		// -dontoptimize, ...) names no class: never touched.
	}
}

// longestMappedInnerPrefix returns the longest $-separated
// prefix of tok that is a relocated class in the map, or "".
// For "Outer$Inner$Deep" with Outer$Inner mapped it returns
// "Outer$Inner"; with only Outer mapped, "Outer". The longest
// prefix wins because a deeper inner class belongs to the
// deepest relocated enclosing class.
func longestMappedInnerPrefix(tok string, info *relocationInfo) string {
	best := ""
	for i := 0; i < len(tok); i++ {
		if tok[i] == '$' && i > 0 {
			if _, ok := info.classes[tok[:i]]; ok {
				best = tok[:i]
			}
		}
	}
	return best
}

// rewriteProguardPattern rewrites one class/package pattern token
// through the relocation map. It returns the rewritten token and
// whether it changed.
func rewriteProguardPattern(tok string, info *relocationInfo) (string, bool) {
	// A trailing comma/semicolon is punctuation, not part of the
	// name (the comma case is normally split by the caller, but a
	// lone trailing one is cheap to tolerate).
	suffix := ""
	for strings.HasSuffix(tok, ",") || strings.HasSuffix(tok, ";") {
		suffix = tok[len(tok)-1:] + suffix
		tok = tok[:len(tok)-1]
	}
	if tok == "" {
		return tok + suffix, false
	}
	rewrite := func(newTok string) (string, bool) {
		return newTok + suffix, true
	}
	// Exact relocated class (inner classes included: the map keys
	// are dotted internal names, so Outer$Inner is a key too).
	if mapped, ok := info.classes[tok]; ok {
		return rewrite(mapped)
	}
	// Inner class of a relocated class, e.g. Outer$Inner$Deep
	// where Outer$Inner (or Outer) is in the map. The LONGEST
	// $-prefix in the map wins: checking only the part before
	// the FIRST $ missed Outer$Inner$Deep when the map held
	// Outer$Inner but not Outer.
	if longestMappedInnerPrefix(tok, info) != "" {
		return rewrite(info.prefix + tok)
	}
	if strings.ContainsAny(tok, "*?") {
		// Wildcard pattern: look at the literal part before the
		// first wildcard. If its base is a relocated class (the
		// $-branch above) or a package holding relocated classes,
		// the whole pattern moves under the prefix.
		lit := tok[:strings.IndexAny(tok, "*?")]
		if longestMappedInnerPrefix(lit, info) != "" {
			return rewrite(info.prefix + tok)
		}
		base := wildcardBasePackage(lit)
		if base != "" && info.packages[base] {
			return rewrite(info.prefix + tok)
		}
		return tok + suffix, false
	}
	// A bare package name (a -keeppackagenames / -dontwarn position):
	// move it when it is a package holding relocated classes.
	if info.packages[tok] {
		return rewrite(info.prefix + tok)
	}
	return tok + suffix, false
}

// wildcardBasePackage derives the package a wildcard pattern's
// literal prefix refers to: the literal up to its trailing dot, or
// — when the literal ends mid-segment — the package part when the
// last segment looks like a class name (UpperCamelCase), or the
// whole literal when it looks like a package name (lowercase).
// Examples: "com.google.gson." -> "com.google.gson",
// "com.google.gson.Json" -> "com.google.gson", "gnu.kawa" ->
// "gnu.kawa", "kotlin" -> "kotlin".
func wildcardBasePackage(lit string) string {
	if lit == "" {
		return ""
	}
	if strings.HasSuffix(lit, ".") {
		return strings.TrimSuffix(lit, ".")
	}
	idx := strings.LastIndex(lit, ".")
	if idx < 0 {
		return lit
	}
	seg := lit[idx+1:]
	if seg != "" && seg[0] >= 'A' && seg[0] <= 'Z' {
		return lit[:idx]
	}
	return lit
}

// rewriteProguardRules rewrites a whole ProGuard/R8 rule list
// through the relocation map. Rules are separate strings, but a
// multi-line keep spans several of them, and a local rules file is
// one string holding many lines — so brace depth is tracked across
// the whole list, the part of a line before its opening `{` is
// rewritten as a rule head, and the part inside the braces (the
// tail after `{`, and every line until the closing `}`) is rewritten
// as member specs (FIMP-5); comments are untouched.
// It returns the rewritten list and, for logging, the changed lines
// as before/after pairs.
func rewriteProguardRules(rules []string, info *relocationInfo) ([]string, [][2]string) {
	out := make([]string, len(rules))
	var changed [][2]string
	depth := 0
	for ri, rule := range rules {
		lines := strings.Split(rule, "\n")
		for li, line := range lines {
			orig := line
			// A `#` starts a comment to end of line (class names
			// never contain `#`); keep it verbatim.
			comment := ""
			if idx := strings.Index(line, "#"); idx >= 0 {
				comment = line[idx:]
				line = line[:idx]
			}
			if depth == 0 {
				head, tail := line, ""
				if idx := strings.Index(line, "{"); idx >= 0 {
					head, tail = line[:idx], line[idx:]
				}
				head = rewriteProguardHead(head, info)
				// FIMP-5: the tail after `{` is inside the braces
				// — a member spec on the same line (e.g. `-keep
				// class X { void m(com.google.gson.Gson); }`)
				// gets the same rewrite as a member line of its
				// own. Braces pass through the member rewriter
				// as separators, so the depth count below still
				// sees them.
				tail = rewriteProguardMemberSpec(tail, info)
				line = head + tail
			} else {
				// Inside `{ ... }`: a member-spec line. Only
				// class-name tokens move (return/param/field
				// types, annotations); method/field names,
				// primitives and wildcards pass through.
				line = rewriteProguardMemberSpec(line, info)
			}
			depth += strings.Count(line, "{") - strings.Count(line, "}")
			if depth < 0 {
				depth = 0
			}
			lines[li] = line + comment
			if lines[li] != orig {
				changed = append(changed, [2]string{orig, lines[li]})
			}
		}
		out[ri] = strings.Join(lines, "\n")
	}
	return out, changed
}

// rewriteProguardHead rewrites the class-name positions of one rule
// head (no `{`, no comment) through the relocation map.
func rewriteProguardHead(head string, info *relocationInfo) string {
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	scanProguardHead(head, func(pos proguardClassPosition) {
		if rewritten, ok := rewriteProguardPattern(pos.text, info); ok {
			edits = append(edits, edit{start: pos.start, end: pos.end, text: rewritten})
		}
	})
	if len(edits) == 0 {
		return head
	}
	// Rebuild forwards from the edit list.
	var out strings.Builder
	pos := 0
	for _, e := range edits {
		out.WriteString(head[pos:e.start])
		out.WriteString(e.text)
		pos = e.end
	}
	out.WriteString(head[pos:])
	return out.String()
}

// isProguardMemberSep reports whether b can never appear inside a
// class name in a ProGuard member spec, so it separates tokens:
// whitespace and the member-spec punctuation — parentheses, commas,
// semicolons, angle brackets (generics never appear in member specs,
// but a stray `<init>` or `<methods>` must not glue to its neighbours),
// array brackets and braces. `*`, `?`, `.`, `$` and `@` stay inside
// tokens: `*`/`?` belong to wildcard patterns (rewriteProguardPattern
// handles them), `.`/`$` to dotted/inner names, `@` to annotations.
func isProguardMemberSep(b byte) bool {
	switch b {
	case ' ', '\t', '(', ')', ',', ';', '<', '>', '[', ']', '{', '}':
		return true
	}
	return false
}

// rewriteProguardMemberSpec rewrites the class-name tokens of one
// member-spec fragment (a whole member line, or the tail after `{`
// on a head line) through the relocation map. Each token is tried
// through rewriteProguardPattern, so only tokens that exactly name
// a relocated class (or an inner class of one, or a wildcard over a
// package holding relocated classes) move — primitives, method and
// field names, `<init>`/`<methods>`/`<fields>` and bare `*`/`***`
// pass through unchanged, and so does every separator, so spacing
// and punctuation survive byte-for-byte.
func rewriteProguardMemberSpec(line string, info *relocationInfo) string {
	if info == nil || line == "" {
		return line
	}
	var out strings.Builder
	out.Grow(len(line))
	i := 0
	for i < len(line) {
		j := i
		for j < len(line) && isProguardMemberSep(line[j]) {
			j++
		}
		out.WriteString(line[i:j])
		i = j
		if i >= len(line) {
			break
		}
		j = i
		for j < len(line) && !isProguardMemberSep(line[j]) {
			j++
		}
		out.WriteString(rewriteProguardMemberToken(line[i:j], info))
		i = j
	}
	return out.String()
}

// rewriteProguardMemberToken rewrites one token of a member spec: a
// leading `@` marks an annotation type (rewrite the name behind
// it), a trailing `...` is varargs syntax (not part of the type).
// Anything rewriteProguardPattern leaves alone comes back verbatim.
func rewriteProguardMemberToken(tok string, info *relocationInfo) string {
	at := ""
	if strings.HasPrefix(tok, "@") {
		at, tok = "@", tok[1:]
	}
	ellipsis := ""
	if strings.HasSuffix(tok, "...") {
		ellipsis, tok = "...", tok[:len(tok)-3]
	}
	if tok == "" {
		return at + ellipsis
	}
	if rewritten, ok := rewriteProguardPattern(tok, info); ok {
		return at + rewritten + ellipsis
	}
	return at + tok + ellipsis
}

// proguardPatternCache holds the compiled regexp for each ProGuard
// class pattern seen so far (B-IMP-2): proguardPatternMatches used to
// regexp.Compile the same pattern on every call, and the
// matches-nothing warning checks every rule pattern against the whole
// pre-relocation class set. Patterns are few and repeat across rules,
// so the cache stays tiny; a pattern that fails to compile is never
// cached (each call re-attempts it and reports no match, as before).
// sync.Map: the matcher is called from the build path, and a compiled
// *regexp.Regexp is safe for concurrent use.
var proguardPatternCache sync.Map // map[string]*regexp.Regexp

// proguardPatternMatches reports whether a ProGuard class pattern
// matches any class in the given set of dotted class names. `*`
// matches any part of a name except the package separator, `**`
// any part including separators — translated to a regexp. A bare
// `*` or `**` matches any class at all.
func proguardPatternMatches(pattern string, classes map[string]bool) bool {
	if len(classes) == 0 {
		return false
	}
	if pattern == "*" || pattern == "**" {
		return true
	}
	if cached, ok := proguardPatternCache.Load(pattern); ok {
		re := cached.(*regexp.Regexp)
		for cls := range classes {
			if re.MatchString(cls) {
				return true
			}
		}
		return false
	}
	var sb strings.Builder
	sb.WriteString("^")
	for i := 0; i < len(pattern); {
		if strings.HasPrefix(pattern[i:], "**") {
			sb.WriteString(".*")
			i += 2
			continue
		}
		switch pattern[i] {
		case '*':
			sb.WriteString("[^.]*")
			i++
		case '?':
			sb.WriteString("[^.]")
			i++
		default:
			sb.WriteString(regexp.QuoteMeta(string(pattern[i])))
			i++
		}
	}
	sb.WriteString("$")
	re, err := regexp.Compile(sb.String())
	if err != nil {
		return false
	}
	proguardPatternCache.Store(pattern, re)
	for cls := range classes {
		if re.MatchString(cls) {
			return true
		}
	}
	return false
}

// warnProguardRulesMatchingNothing logs a loud warning for every
// local rule whose -keep* class patterns match no class in the
// pre-relocation jar — today that is either a typo or a stale
// name, and the shrinker silently ignores it. Rules from a
// dependency's proguard.txt only log at debug level: the author
// cannot fix a third-party AAR's stale rules (androidx
// versionedparcelable ships three every build), and R8 ignores
// them safely — the debug-level R8 note already counts them.
// Rules with no class positions (-dontwarn, -keepattributes, ...)
// are skipped, as are annotation positions (the annotation type
// need not be a program class). Nothing is warned when the
// pre-relocation class set is unknown (info.preClasses nil, e.g.
// the relocation.txt fallback path).
func (bc *BuildCommand) warnProguardRulesMatchingNothing(local string, collected []collectedProguardRules, info *relocationInfo) {
	if info.preClasses == nil {
		return
	}
	check := func(text, where string, loud bool) {
		lines := strings.Split(text, "\n")
		depth := 0
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if idx := strings.Index(line, "#"); idx >= 0 {
				line = line[:idx]
				trimmed = strings.TrimSpace(line)
			}
			if depth == 0 && trimmed != "" {
				head := line
				if idx := strings.Index(line, "{"); idx >= 0 {
					head = line[:idx]
				}
				var patterns []string
				scanProguardHead(head, func(pos proguardClassPosition) {
					if pos.annotation {
						return
					}
					patterns = append(patterns, pos.text)
				})
				if len(patterns) > 0 {
					matched := false
					for _, p := range patterns {
						if proguardPatternMatches(p, info.preClasses) {
							matched = true
							break
						}
					}
					if !matched {
						msg := fmt.Sprintf("%s: rule %q matches no class in the merged jar — the shrinker ignores it; check the class name", where, strings.TrimSpace(line))
						if loud {
							bc.lgr.Warn(msg)
						} else {
							bc.lgr.Dbg(msg)
						}
					}
				}
			}
			depth += strings.Count(line, "{") - strings.Count(line, "}")
			if depth < 0 {
				depth = 0
			}
		}
	}
	if local != "" {
		check(local, "local proguard-rules.pro", true)
	}
	for _, c := range collected {
		if c.merged {
			check(c.content, fmt.Sprintf("proguard.txt of %s", c.coord), false)
		}
	}
}

// collectedProguardRules is one AAR's collected proguard.txt: its
// text, the AAR coordinate (for warnings), and whether the AAR's
// classes were merged into AndroidRuntime.jar. Rules from AARs
// that ship whole (or are provided-only) name classes outside the
// merged jar, so the matches-nothing warning does not apply to
// them — only their rewriting does.
type collectedProguardRules struct {
	content string
	coord   string
	merged  bool
}
