package commands

import (
	"bufio"
	"strings"
	"testing"
)

// stubGitUserName replaces gitUserName for one test and restores it
// afterwards, so prompt tests never depend on the ambient git config.
func stubGitUserName(t *testing.T, name string) {
	t.Helper()
	orig := gitUserName
	gitUserName = func() string { return name }
	t.Cleanup(func() { gitUserName = orig })
}

func TestPromptWithDefault(t *testing.T) {
	cases := []struct {
		name  string
		input string
		def   string
		want  string
	}{
		{"empty accepts default", "\n", "com.example.myext", "com.example.myext"},
		{"typed value wins", "com.riaddeveloper.foo\n", "com.example.myext", "com.riaddeveloper.foo"},
		{"trims whitespace", "  Riad Dev  \n", "Git Author", "Riad Dev"},
		{"empty with no default stays empty", "\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := promptWithDefault(bufio.NewReader(strings.NewReader(tc.input)), "Label", tc.def)
			if err != nil {
				t.Fatalf("promptWithDefault returned error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("promptWithDefault = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPromptWithDefaultEOF(t *testing.T) {
	if _, err := promptWithDefault(bufio.NewReader(strings.NewReader("")), "Label", "def"); err == nil {
		t.Fatal("promptWithDefault on empty input should return an error")
	}
}

func TestResolveCreateInputsTTYAllTyped(t *testing.T) {
	in, err := resolveCreateInputs(nil, "", "", "", strings.NewReader("MyExt\ncom.test.myext\nRiad\n"), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.name != "MyExt" || in.packageName != "com.test.myext" || in.author != "Riad" || in.language != "java" {
		t.Fatalf("resolveCreateInputs = %+v, want name MyExt, package com.test.myext, author Riad, language java", in)
	}
}

func TestResolveCreateInputsTTYAcceptDefaults(t *testing.T) {
	stubGitUserName(t, "Git Author")
	in, err := resolveCreateInputs(nil, "", "", "", strings.NewReader("MyExt\n\n\n"), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.name != "MyExt" || in.packageName != "com.example.myext" || in.author != "Git Author" {
		t.Fatalf("resolveCreateInputs = %+v, want name MyExt, package com.example.myext, author Git Author", in)
	}
}

func TestResolveCreateInputsTTYRepromptInvalidName(t *testing.T) {
	in, err := resolveCreateInputs(nil, "", "", "", strings.NewReader("123abc\nMyExt\n\nRiad\n"), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.name != "MyExt" {
		t.Fatalf("resolveCreateInputs name = %q, want MyExt", in.name)
	}
}

func TestResolveCreateInputsTTYRepromptInvalidPackage(t *testing.T) {
	in, err := resolveCreateInputs(nil, "", "", "", strings.NewReader("MyExt\nBAD PKG\ncom.test.myext\nRiad\n"), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.packageName != "com.test.myext" {
		t.Fatalf("resolveCreateInputs package = %q, want com.test.myext", in.packageName)
	}
}

func TestResolveCreateInputsTTYRepromptEmptyAuthor(t *testing.T) {
	stubGitUserName(t, "")
	in, err := resolveCreateInputs(nil, "", "", "", strings.NewReader("MyExt\n\n\nRiad\n"), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.author != "Riad" {
		t.Fatalf("resolveCreateInputs author = %q, want Riad", in.author)
	}
}

func TestResolveCreateInputsNonTTYDerives(t *testing.T) {
	stubGitUserName(t, "Git Author")
	in, err := resolveCreateInputs([]string{"MyExt"}, "", "", "", strings.NewReader(""), false, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.packageName != "com.example.myext" || in.author != "Git Author" {
		t.Fatalf("resolveCreateInputs = %+v, want package com.example.myext, author Git Author", in)
	}
}

func TestResolveCreateInputsNonTTYMissing(t *testing.T) {
	stubGitUserName(t, "")
	_, err := resolveCreateInputs([]string{"123abc"}, "", "", "", strings.NewReader(""), false, false)
	if err == nil {
		t.Fatal("resolveCreateInputs should fail when the package cannot be derived and no author is configured")
	}
	if !strings.Contains(err.Error(), "--package") || !strings.Contains(err.Error(), "--author") {
		t.Fatalf("resolveCreateInputs error = %q, want it to name --package and --author", err.Error())
	}
}

func TestResolveCreateInputsNonTTYNoName(t *testing.T) {
	_, err := resolveCreateInputs(nil, "", "", "", strings.NewReader(""), false, false)
	if err == nil {
		t.Fatal("resolveCreateInputs should fail when no project name is given in scripts")
	}
	if !strings.Contains(err.Error(), "project name") {
		t.Fatalf("resolveCreateInputs error = %q, want it to name the project name", err.Error())
	}
}

func TestResolveCreateInputsFlagsSkipPrompts(t *testing.T) {
	// Empty stdin: any prompt attempt would fail with EOF, so
	// success proves no prompt was shown.
	in, err := resolveCreateInputs([]string{"MyExt"}, "com.flag.pkg", "Flag Author", "kotlin", strings.NewReader(""), true, false)
	if err != nil {
		t.Fatalf("resolveCreateInputs returned error: %v", err)
	}
	if in.packageName != "com.flag.pkg" || in.author != "Flag Author" || in.language != "kotlin" {
		t.Fatalf("resolveCreateInputs = %+v, want the flag values untouched", in)
	}
}

func TestResolveCreateInputsEOF(t *testing.T) {
	_, err := resolveCreateInputs(nil, "", "", "", strings.NewReader(""), true, false)
	if err == nil {
		t.Fatal("resolveCreateInputs should fail when stdin closes mid-prompt")
	}
	if !strings.Contains(err.Error(), "interrupted") {
		t.Fatalf("resolveCreateInputs error = %q, want it to say the input was interrupted", err.Error())
	}
}
