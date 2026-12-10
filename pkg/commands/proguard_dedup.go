package commands

// ProGuard/R8 rules dedup (speed round item 15, 2026-12-10).
//
// The gathered rules list is the tool's defaults plus the author's
// src/proguard-rules.pro plus every dependency AAR's proguard.txt,
// and the same rule routinely arrives twice: the create template
// used to ship "-keeppackagenames gnu.kawa**, gnu.expr**" (removed
// from the template in item 3, but every project created before
// then still carries it) while the tool's own defaults carried the
// same line, and AAR proguard.txt files repeat each other's rules
// (play-services-basement repeats -keep @androidx.annotation.Keep
// rules three times in one file). The kept rules file therefore
// listed the same rule two, three, four times — and the "(N rules)"
// line next to it counted slice elements, not rules, so a whole
// local file or AAR file counted as one whatever it held (AdMob
// printed 89 for a file holding 134 rules).
//
// deduplicateProguardRules drops exact-duplicate rules (first
// occurrence wins, order and provenance comments preserved) and
// drops a "# --- ... ---" section wholesale when every rule under
// it was a duplicate. Only EXACT duplicates go: two rules with
// different bodies (the template's "-keepnames ... OptionList
// { *; }" vs the default's fuller enum body) are different rules
// and both stay — deciding subsumption would be guessing at the
// shrinker's semantics. A duplicate rule is semantically the same
// rule twice, so dropping it cannot change shrink output (the pins
// prove it); -v names what was dropped.

import (
	"strings"
)

// proguardRuleUnit is one parsed piece of a gathered rules list:
// a rule (a directive plus its { } body, or a -if condition plus
// its guarded rule), a "# --- ... ---" section header, or any
// other line (comment, blank). Non-rule units carry no key.
type proguardRuleUnit struct {
	lines  []string // original lines, verbatim
	rule   bool     // true when this unit is a rule
	header bool     // true when this unit is a "# --- ... ---" section header
	key    string   // normalized rule text; "" for non-rules
}

// proguardStripComment cuts a ProGuard line at the first '#':
// '#' starts a comment to end of line, and no ProGuard construct
// puts a '#' inside a pattern or a string (same rule as
// validateProguardRules).
func proguardStripComment(line string) string {
	if idx := strings.Index(line, "#"); idx >= 0 {
		return line[:idx]
	}
	return line
}

// proguardNormalizeRule renders one rule unit as its dedup key:
// each line comment-stripped, trimmed, internal whitespace
// collapsed, empty lines dropped, joined with "\n". Two rules
// that differ only in spacing or comments are the same rule.
func proguardNormalizeRule(lines []string) string {
	var parts []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(proguardStripComment(line))
		if trimmed == "" {
			continue
		}
		parts = append(parts, strings.Join(strings.Fields(trimmed), " "))
	}
	return strings.Join(parts, "\n")
}

// splitProguardRuleUnits parses a gathered rules list — which
// mixes one-line rules, multi-line { } blocks, and whole-file
// strings (a local rules file or an AAR proguard.txt appended as
// one element) — into rule units and non-rule lines. A rule starts
// at a depth-0 directive line and runs until its block closes, or
// is one line when it has no block (a lone "{" on the next line
// still belongs to it); a "-if" condition plus its guarded rule
// is one unit, so a shared condition is never deduped away from
// the rule it guards. A stray non-directive line outside a block
// is malformed — validateProguardRules already rejects it in a
// real build — so it becomes its own unit and is never dropped
// or merged. The parse is total: unbalanced braces just swallow
// the rest of the list into one unit, and the output stays
// byte-identical when nothing is dropped.
func splitProguardRuleUnits(rules []string) []proguardRuleUnit {
	var lines []string
	for _, r := range rules {
		lines = append(lines, strings.Split(r, "\n")...)
	}
	var units []proguardRuleUnit
	i := 0
	nextIsLoneBrace := func() bool {
		return i < len(lines) && strings.TrimSpace(proguardStripComment(lines[i])) == "{"
	}
	for i < len(lines) {
		line := lines[i]
		// Blank/comment classification uses the raw line: a
		// comment line starts with '#', and stripping the comment
		// first would erase it into a blank line.
		rawTrimmed := strings.TrimSpace(line)
		if rawTrimmed == "" {
			units = append(units, proguardRuleUnit{lines: []string{line}})
			i++
			continue
		}
		if strings.HasPrefix(rawTrimmed, "#") {
			header := strings.HasPrefix(rawTrimmed, "# ---") && strings.HasSuffix(rawTrimmed, "---")
			units = append(units, proguardRuleUnit{lines: []string{line}, header: header})
			i++
			continue
		}
		start := i
		depth := 0
		seenBrace := false
		inIf := false
		first := true
		for i < len(lines) {
			l := lines[i]
			t := strings.TrimSpace(proguardStripComment(l))
			// Braces are counted in the comment-stripped line:
			// a '{' or '}' inside a '#' comment is not a block
			// delimiter (the validator counts the same way), and
			// counting the raw line corrupted unit boundaries —
			// a '}' in a comment closed the block early and the
			// following lines became fragments an exact duplicate
			// could silently drop.
			depth += strings.Count(t, "{") - strings.Count(t, "}")
			if strings.Contains(t, "{") {
				seenBrace = true
			}
			i++
			if first {
				first = false
				if directiveName(t) == "if" {
					// The -if line itself is the condition, not
					// the guarded rule: keep consuming until the
					// guarded rule (a "-" line) completes.
					inIf = true
					continue
				}
				// Otherwise fall through: the head line is
				// consumed and the checks below end the unit
				// if its block closed on this line.
			} else if inIf {
				if strings.HasPrefix(t, "-") {
					// The guarded rule's head line: fall through
					// so the checks below end the unit if its
					// block closed here, or keep consuming it.
					inIf = false
				} else {
					continue // still in the -if condition
				}
			}
			if depth == 0 && seenBrace {
				break // block closed
			}
			if depth == 0 && !seenBrace {
				if nextIsLoneBrace() {
					continue
				}
				break
			}
			// depth > 0: inside a block, keep consuming.
		}
		unitLines := lines[start:i]
		units = append(units, proguardRuleUnit{lines: unitLines, rule: true, key: proguardNormalizeRule(unitLines)})
	}
	return units
}

// deduplicateProguardRules drops exact-duplicate rules from a
// gathered rules list (first occurrence wins) and drops a
// "# --- ... ---" section when every rule under it was a
// duplicate — the header would otherwise dangle over nothing.
// Order, provenance comments and blank lines are preserved, and
// a list with no duplicates comes back byte-identical. It also
// returns the normalized text of every dropped rule, so the caller
// can name them at debug level. Two rules with different bodies
// are never merged (see the file header).
func deduplicateProguardRules(rules []string) (deduped []string, dropped []string) {
	units := splitProguardRuleUnits(rules)
	seen := make(map[string]bool)
	kept := make([]bool, len(units))
	for i, u := range units {
		if !u.rule {
			kept[i] = true
			continue
		}
		if seen[u.key] {
			dropped = append(dropped, u.key)
			continue
		}
		seen[u.key] = true
		kept[i] = true
	}
	// Section pass: a header starts a section that runs to the
	// next header; a section with a header but no kept rule is
	// dropped wholesale (header, comments and blanks with it).
	// Units before the first header are the implicit section and
	// are always kept.
	sectionStart := -1
	flushSection := func(end int) {
		if sectionStart < 0 {
			return
		}
		hasKeptRule := false
		for j := sectionStart; j < end; j++ {
			if units[j].rule && kept[j] {
				hasKeptRule = true
				break
			}
		}
		if !hasKeptRule {
			for j := sectionStart; j < end; j++ {
				kept[j] = false
			}
		}
		sectionStart = -1
	}
	for i, u := range units {
		if u.header {
			flushSection(i)
			sectionStart = i
		}
	}
	flushSection(len(units))
	for i, u := range units {
		if kept[i] {
			deduped = append(deduped, u.lines...)
		}
	}
	return deduped, dropped
}
