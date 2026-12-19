package analyzer

import (
	"strings"
	"testing"
)

// Naming-convention warnings (gap 27) and dispatchEvent checks
// (gap 28), driven through the real source scanner so the parameter
// names and event bodies come from the same code the build uses.

func scanTestFile(t *testing.T, path, lang, src string) SourceFile {
	t.Helper()
	sf := SourceFile{Path: path, Lang: lang, Lines: strings.Split(src, "\n")}
	sf.Imports = extractImports(sf.Lines)
	return sf
}

func TestNamingConventionRule(t *testing.T) {
	src := `package com.example;
import com.google.appinventor.components.annotations.*;
import com.google.appinventor.components.common.OptionList;
@DesignerComponent(version = 1, description = "")
public class mycomp extends AndroidNonvisibleComponent {
  public mycomp(ComponentContainer container) { super(container); }
  @SimpleFunction(description = "")
  public String getvalue(String User_Name) { return ""; }
  @SimpleFunction(description = "")
  public String GetValue(String userName) { return ""; }
  @SimpleEvent(description = "")
  public void onDone(String result_text) { }
  @SimpleProperty(description = "")
  public String my_prop() { return ""; }
  public enum Size implements OptionList<String> {
    small, MEDIUM, Large_Size
  }
  public enum Color {
    red, BLUE
  }
}`
	sf := scanTestFile(t, "MyComp.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&NamingConventionRule{}).Check(ctx)
	var got []string
	for _, d := range diags {
		if d.Level != "WARNING" {
			t.Fatalf("naming diagnostics must be warnings, got %+v", d)
		}
		got = append(got, d.Message)
	}
	joined := strings.Join(got, "\n")
	for _, want := range []string{
		`Component name "mycomp" should be UpperCamelCase`,
		`Method name "getvalue" should be UpperCamelCase`,
		`Parameter "User_Name" of Method "getvalue" should be lowerCamelCase`,
		`Event name "onDone" should be UpperCamelCase`,
		`Parameter "result_text" of Event "onDone" should be lowerCamelCase`,
		`Property name "my_prop" should be UpperCamelCase`,
		// Helper-block choices group into one diagnostic per
		// enum (not one per choice): both bad choices of Size
		// appear in the single warning, with their renames.
		`2 choices in helper block "Size" should be written in upper case`,
		`"small" → "SMALL"`,
		`"Large_Size" → "LARGE_SIZE"`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing naming warning %q; got:\n%s", want, joined)
		}
	}
	for _, notWant := range []string{
		`Method "GetValue"`, `Parameter "userName"`, `Choice "MEDIUM"`,
		`"red"`, `"BLUE"`,
	} {
		// Note: the suggestions inside other warnings legitimately
		// mention the good forms ("Getvalue", "userName"), so this
		// checks the flagged-name positions, not bare substrings.
		if strings.Contains(joined, notWant) {
			t.Fatalf("good name %s must not warn; got:\n%s", notWant, joined)
		}
	}
}

func TestNamingConventionRuleKotlin(t *testing.T) {
	src := `package com.example
import com.google.appinventor.components.annotations.*
@DesignerComponent(version = 1, description = "")
class KtComp(container: ComponentContainer) : AndroidNonvisibleComponent(container) {
  @SimpleFunction(description = "")
  fun SayHello(user_name: String): String { return "" }
}`
	sf := scanTestFile(t, "KtComp.kt", "kotlin", src)
	ctx := &SourceContext{Files: []SourceFile{sf}, Decls: scanBlocks(sf)}
	diags := (&NamingConventionRule{}).Check(ctx)
	if len(diags) != 1 || !strings.Contains(diags[0].Message, `Parameter "user_name"`) {
		t.Fatalf("want exactly the user_name param warning, got %+v", diags)
	}
}

func TestNamingCaseHelpers(t *testing.T) {
	if got := toUpperCamel("get_value"); got != "GetValue" {
		t.Fatalf("toUpperCamel(get_value) = %q", got)
	}
	if got := toUpperCamel("getvalue"); got != "Getvalue" {
		t.Fatalf("toUpperCamel(getvalue) = %q", got)
	}
	if got := toLowerCamel("User_Name"); got != "userName" {
		t.Fatalf("toLowerCamel(User_Name) = %q", got)
	}
	if got := toUpperSnake("bannerSize"); got != "BANNER_SIZE" {
		t.Fatalf("toUpperSnake(bannerSize) = %q", got)
	}
	// P2-4 (2026-11-23 audit): acronyms are preserved, not mangled.
	if got := toUpperCamel("getURL"); got != "GetURL" {
		t.Fatalf("toUpperCamel(getURL) = %q, want GetURL", got)
	}
	if got := toUpperCamel("myURLFetcher"); got != "MyURLFetcher" {
		t.Fatalf("toUpperCamel(myURLFetcher) = %q, want MyURLFetcher", got)
	}
	if got := toUpperCamel("URLFetcher"); got != "URLFetcher" {
		t.Fatalf("toUpperCamel(URLFetcher) = %q, want URLFetcher", got)
	}
	if got := toLowerCamel("getURL"); got != "getURL" {
		t.Fatalf("toLowerCamel(getURL) = %q, want getURL", got)
	}
}

// Regression (2026-12-19): the BannerSize helper block of a real
// AdMob extension. The warning suggested ADAPTIVE__FULL_WIDTH
// (double underscore) for ADAPTIVE_FullWidth and BANNER_320X50 for
// BANNER_320x50. The FullWidth choices must suggest single
// underscores, and the size choices (320x50) are already correct —
// the small x stays and they are not flagged at all.
func TestNamingBannerSizeChoices(t *testing.T) {
	cases := []struct {
		name    string
		flagged bool
		want    string // suggested rename (== name when not flagged)
	}{
		{"ADAPTIVE_FullWidth", true, "ADAPTIVE_FULL_WIDTH"},
		{"BANNER_320x50", false, "BANNER_320x50"},
		{"LARGE_BANNER_320x100", false, "LARGE_BANNER_320x100"},
		{"MEDIUM_RECTANGLE_300x250", false, "MEDIUM_RECTANGLE_300x250"},
		{"FULL_BANNER_468x60", false, "FULL_BANNER_468x60"},
		{"LEADERBOARD_728x90", false, "LEADERBOARD_728x90"},
		{"LARGE_ADAPTIVE_FullWidth", true, "LARGE_ADAPTIVE_FULL_WIDTH"},
		{"LARGE_PORTRAIT_ADAPTIVE_FullWidth", true, "LARGE_PORTRAIT_ADAPTIVE_FULL_WIDTH"},
		{"LARGE_LANDSCAPE_ADAPTIVE_FullWidth", true, "LARGE_LANDSCAPE_ADAPTIVE_FULL_WIDTH"},
		{"INLINE_ADAPTIVE_FullWidth", true, "INLINE_ADAPTIVE_FULL_WIDTH"},
		{"PORTRAIT_ADAPTIVE_FullWidth", true, "PORTRAIT_ADAPTIVE_FULL_WIDTH"},
		{"LANDSCAPE_ADAPTIVE_FullWidth", true, "LANDSCAPE_ADAPTIVE_FULL_WIDTH"},
	}
	for _, c := range cases {
		if got := isEnumConst(c.name); got == c.flagged {
			t.Fatalf("isEnumConst(%q) = %v, want flagged=%v", c.name, got, c.flagged)
		}
		if got := toUpperSnake(c.name); got != c.want {
			t.Fatalf("toUpperSnake(%q) = %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(toUpperSnake(c.name), "__") {
			t.Fatalf("toUpperSnake(%q) contains a double underscore", c.name)
		}
	}

	// End to end through Check: one grouped warning naming only
	// the 7 FullWidth choices, with the corrected renames; the 5
	// size choices do not appear at all.
	src := `package com.example;
import com.google.appinventor.components.common.OptionList;
public class AdMob {
  public enum BannerSize implements OptionList<String> {
    ADAPTIVE_FullWidth, BANNER_320x50, LARGE_BANNER_320x100,
    MEDIUM_RECTANGLE_300x250, FULL_BANNER_468x60, LEADERBOARD_728x90,
    LARGE_ADAPTIVE_FullWidth, LARGE_PORTRAIT_ADAPTIVE_FullWidth,
    LARGE_LANDSCAPE_ADAPTIVE_FullWidth, INLINE_ADAPTIVE_FullWidth,
    PORTRAIT_ADAPTIVE_FullWidth, LANDSCAPE_ADAPTIVE_FullWidth
  }
}`
	sf := scanTestFile(t, "AdMob.java", "java", src)
	ctx := &SourceContext{Files: []SourceFile{sf}}
	diags := (&NamingConventionRule{}).Check(ctx)
	if len(diags) != 1 {
		t.Fatalf("want exactly one grouped warning, got %+v", diags)
	}
	msg := diags[0].Message
	for _, want := range []string{
		`7 choices in helper block "BannerSize"`,
		`"ADAPTIVE_FullWidth" → "ADAPTIVE_FULL_WIDTH"`,
		`"LARGE_PORTRAIT_ADAPTIVE_FullWidth" → "LARGE_PORTRAIT_ADAPTIVE_FULL_WIDTH"`,
		`"LANDSCAPE_ADAPTIVE_FullWidth" → "LANDSCAPE_ADAPTIVE_FULL_WIDTH"`,
	} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning missing %q; got %q", want, msg)
		}
	}
	for _, notWant := range []string{"__", "320", "728x90", "X50"} {
		if strings.Contains(msg, notWant) {
			t.Fatalf("warning must not contain %q; got %q", notWant, msg)
		}
	}
	if !strings.Contains(diags[0].Suggestion, `"ADAPTIVE_FULL_WIDTH"`) {
		t.Fatalf("Fix line must show the corrected example, got %q", diags[0].Suggestion)
	}
}

// Edge cases for the enum-constant conversion: leading capitals,
// consecutive capitals (acronyms), digits, sizes, and underscores
// that are already wrong.
func TestToUpperSnakeEdgeCases(t *testing.T) {
	cases := []struct{ in, want string }{
		{"BannerSize", "BANNER_SIZE"}, // leading capital
		{"bannerSize", "BANNER_SIZE"}, // leading lower
		{"URLFetcher", "URL_FETCHER"}, // acronym then word
		{"fetchURL", "FETCH_URL"},     // word then acronym
		{"myURLFetcher", "MY_URL_FETCHER"},
		{"URL", "URL"}, // already correct
		{"A", "A"},
		{"Ab", "AB"},
		{"ABCd", "AB_CD"},
		{"Large_Size", "LARGE_SIZE"},                    // capital after underscore
		{"ADAPTIVE__FULL_WIDTH", "ADAPTIVE_FULL_WIDTH"}, // doubled underscore cleaned
		{"_small", "SMALL"},                             // leading underscore dropped
		{"small_", "SMALL"},                             // trailing underscore dropped
		{"size320x50", "SIZE320x50"},                    // size keeps small x
		{"banner_320X50", "BANNER_320x50"},              // capital X in a size lowered
		{"banner320x50Full", "BANNER320x50_FULL"},
		{"v2Beta", "V2_BETA"}, // digit then word
		{"beta2", "BETA2"},
		{"x50", "X50"},            // x not between digits is a letter
		{"caféSize", "CAFÉ_SIZE"}, // Unicode letters
	}
	for _, c := range cases {
		if got := toUpperSnake(c.in); got != c.want {
			t.Fatalf("toUpperSnake(%q) = %q, want %q", c.in, got, c.want)
		}
		if strings.Contains(toUpperSnake(c.in), "__") {
			t.Fatalf("toUpperSnake(%q) contains a double underscore", c.in)
		}
	}
	// Genuinely mixed-case names stay flagged — the size-x
	// allowance must not weaken the warning.
	for _, bad := range []string{"small", "Large_Size", "ADAPTIVE_FullWidth",
		"ADAPTIVE__FULL_WIDTH", "BANNER_320x50Full", "banner_320x50", "_SMALL", "SMALL_"} {
		if isEnumConst(bad) {
			t.Fatalf("isEnumConst(%q) = true, want flagged", bad)
		}
	}
	for _, good := range []string{"SMALL", "BANNER_320x50", "CAFÉ", "A", "SIZE_2"} {
		if !isEnumConst(good) {
			t.Fatalf("isEnumConst(%q) = false, want accepted", good)
		}
	}
}
