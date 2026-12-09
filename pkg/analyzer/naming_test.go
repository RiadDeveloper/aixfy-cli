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
		`"Large_Size" → "LARGE__SIZE"`,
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
