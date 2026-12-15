package commands

// Tests for the ProGuard/R8 rules dedup (speed round item 15).

import (
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// The gathered list mixes one-line rules, multi-line blocks and
// whole-file strings; an exact duplicate arriving from a later
// section drops, the first copy stays in place, and everything
// else comes back byte-identical.
func TestDeduplicateProguardRulesDropsExactDuplicates(t *testing.T) {
	rules := []string{
		"# Default rules provided by AIXFY",
		"-keeppackagenames gnu.kawa**, gnu.expr**",
		"-keep class com.example.Foo { *; }",
		"# --- Your rules: src/proguard-rules.pro ---",
		"-keeppackagenames gnu.kawa**, gnu.expr**",
		"-keep class com.example.Bar { *; }",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	joined := strings.Join(deduped, "\n")
	if strings.Count(joined, "-keeppackagenames gnu.kawa**, gnu.expr**") != 1 {
		t.Fatalf("kawa rule should appear exactly once; got:\n%s", joined)
	}
	if len(dropped) != 1 || dropped[0] != "-keeppackagenames gnu.kawa**, gnu.expr**" {
		t.Fatalf("dropped = %q, want the one kawa rule", dropped)
	}
	for _, want := range []string{
		"# Default rules provided by AIXFY",
		"-keep class com.example.Foo { *; }",
		"# --- Your rules: src/proguard-rules.pro ---",
		"-keep class com.example.Bar { *; }",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("deduped list lost %q:\n%s", want, joined)
		}
	}
	// First occurrence wins: the kept copy sits in the defaults,
	// before the Foo rule — not in the local section.
	if strings.Index(joined, "-keeppackagenames") > strings.Index(joined, "-keep class com.example.Foo") {
		t.Errorf("first occurrence did not win:\n%s", joined)
	}
}

// A brace inside a '#' comment is not a block delimiter: two
// rules each carrying a '}' in an inner comment must both survive
// whole. Before the fix the splitter counted the raw line, so the
// comment closed the block early and the second rule's "*;" and
// "}" fragments — exact duplicates of the first rule's — were
// dropped, leaving Bar's rule as "-keep class Bar { }" with its
// members no longer kept.
func TestDeduplicateProguardRulesBraceInComment(t *testing.T) {
	rules := []string{
		"-keep class com.example.Foo {",
		"  # } note",
		"  *;",
		"}",
		"-keep class com.example.Bar {",
		"  # } note",
		"  *;",
		"}",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	joined := strings.Join(deduped, "\n")
	if len(dropped) != 0 {
		t.Fatalf("dropped = %q, want nothing dropped:\n%s", dropped, joined)
	}
	for _, want := range []string{
		"-keep class com.example.Foo {",
		"-keep class com.example.Bar {",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("deduped list lost %q:\n%s", want, joined)
		}
	}
	if strings.Count(joined, "*;") != 2 {
		t.Errorf("want both member lines kept, got:\n%s", joined)
	}
}

// Two rules with different bodies are different rules, even when
// the directive and class pattern match: the template's
// "-keepnames ... OptionList { *; }" and the default's fuller
// enum body both stay.
func TestDeduplicateProguardRulesKeepsDifferentBodies(t *testing.T) {
	rules := []string{
		"-keepnames class * implements com.google.appinventor.components.common.OptionList {",
		"    enum *;",
		"    public protected *;",
		"    public static **[] values();",
		"    public static ** valueOf(java.lang.String);",
		"}",
		"-keepnames class * implements com.google.appinventor.components.common.OptionList {",
		"  *;",
		"}",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	if len(dropped) != 0 {
		t.Fatalf("dropped = %q, want none — the bodies differ", dropped)
	}
	if got := strings.Join(deduped, "\n"); got != strings.Join(rules, "\n") {
		t.Fatalf("list with different bodies must come back byte-identical; got:\n%s", got)
	}
}

// A list with no duplicates comes back byte-identical, including
// whole-file elements (a local rules file appended as one string).
func TestDeduplicateProguardRulesNoOpWithoutDuplicates(t *testing.T) {
	rules := []string{
		"# Default rules provided by AIXFY",
		"-keep class com.example.Foo { *; }",
		"# --- Your rules: src/proguard-rules.pro ---",
		"-keep class com.example.KeepMe { *; }\n-dontwarn com.example.**\n",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	if len(dropped) != 0 {
		t.Fatalf("dropped = %q, want none", dropped)
	}
	if got := strings.Join(deduped, "\n"); got != strings.Join(rules, "\n") {
		t.Fatalf("no-duplicate list must come back byte-identical; got:\n%s", got)
	}
}

// A whole-file local element dedups against the defaults: the
// local copy of a default rule drops, the local-only rules stay.
func TestDeduplicateProguardRulesWholeFileElement(t *testing.T) {
	rules := []string{
		"-keeppackagenames gnu.kawa**, gnu.expr**",
		"# --- Your rules: src/proguard-rules.pro ---",
		"-keep class com.example.KeepMe { *; }\n-keeppackagenames gnu.kawa**, gnu.expr**\n-dontwarn com.example.**\n",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	if len(dropped) != 1 {
		t.Fatalf("dropped = %q, want the one duplicate kawa rule", dropped)
	}
	joined := strings.Join(deduped, "\n")
	if strings.Count(joined, "-keeppackagenames gnu.kawa**, gnu.expr**") != 1 {
		t.Fatalf("kawa rule should appear exactly once; got:\n%s", joined)
	}
	for _, want := range []string{"-keep class com.example.KeepMe { *; }", "-dontwarn com.example.**"} {
		if !strings.Contains(joined, want) {
			t.Errorf("deduped list lost local-only rule %q:\n%s", want, joined)
		}
	}
}

// A section whose every rule duplicates an earlier one drops
// wholesale — header and all — instead of dangling over nothing;
// a section with at least one surviving rule keeps its header.
func TestDeduplicateProguardRulesDropsEmptySections(t *testing.T) {
	rules := []string{
		"-keep @androidx.annotation.Keep class *",
		"# --- Rules from com.example:lib:1.0 (proguard.txt) ---",
		"-keep @androidx.annotation.Keep class *",
		"# --- Rules from com.example:other:2.0 (proguard.txt) ---",
		"-keep @androidx.annotation.Keep class *",
		"-keep class com.example.Other { *; }",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	joined := strings.Join(deduped, "\n")
	if len(dropped) != 2 {
		t.Fatalf("dropped = %q, want both duplicate keeps", dropped)
	}
	if strings.Contains(joined, "com.example:lib:1.0") {
		t.Errorf("empty section header should have dropped with its rules:\n%s", joined)
	}
	if !strings.Contains(joined, "com.example:other:2.0") || !strings.Contains(joined, "-keep class com.example.Other { *; }") {
		t.Errorf("section with a surviving rule lost its header or rule:\n%s", joined)
	}
}

// A -if condition plus its guarded rule is one unit: the pair
// survives intact, and a duplicate pair dedups as one, never
// leaving a condition behind without its rule.
func TestDeduplicateProguardRulesIfCondition(t *testing.T) {
	rules := []string{
		"-if class com.example.Foo",
		"-keep class com.example.Bar { *; }",
		"-if class com.example.Foo",
		"-keep class com.example.Bar { *; }",
		"-keep class com.example.Baz { *; }",
	}
	deduped, dropped := deduplicateProguardRules(rules)
	if len(dropped) != 1 {
		t.Fatalf("dropped = %q, want the one duplicate -if pair", dropped)
	}
	joined := strings.Join(deduped, "\n")
	if strings.Count(joined, "-if class com.example.Foo") != 1 || strings.Count(joined, "-keep class com.example.Bar { *; }") != 1 {
		t.Fatalf("-if pair should appear exactly once; got:\n%s", joined)
	}
	if !strings.Contains(joined, "-keep class com.example.Baz { *; }") {
		t.Fatalf("unrelated rule lost:\n%s", joined)
	}
}

// countShrinkerRules counts rules, not lines or slice elements:
// a three-line block is one rule, and a whole-file element counts
// the rules inside it.
func TestCountShrinkerRulesCountsRules(t *testing.T) {
	rules := []string{
		"# Default rules provided by AIXFY",
		"-keep class com.example.Foo {",
		"    public *;",
		"}",
		"-dontwarn com.example.**",
		"# --- Your rules: src/proguard-rules.pro ---",
		"-keep class com.example.KeepMe { *; }\n-dontwarn com.example.**\n",
	}
	if got := countShrinkerRules(rules); got != 4 {
		t.Errorf("countShrinkerRules = %d, want 4 (block + dontwarn + local keep + local dontwarn)", got)
	}
}

// The tool's own defaults no longer ship the dead kawa rule:
// kawa/expr classes live in runtime/kawa*.jar as library jars,
// never as program classes, so the rule matched nothing in any
// merged jar — while the tool warned authors about their own copy
// of it. (The local-file warning for projects that still carry
// the rule is unchanged: their file is theirs to clean.)
func TestGatherProguardRulesNoDeadKawaDefault(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if joined := strings.Join(rules, "\n"); strings.Contains(joined, "keeppackagenames gnu.kawa") {
		t.Fatalf("defaults still ship the dead kawa keeppackagenames rule:\n%s", joined)
	}
}
