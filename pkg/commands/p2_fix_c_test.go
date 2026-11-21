package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2 T2 (commands/UX): the VS Code snippets offered two setter
// prefixes for annotations that do not exist in MIT —
// @SimplePropertySetter and @PropertySetter are in NO bundled jar
// (annotations.jar has SimpleProperty and Property only; a setter is
// just @SimpleProperty/@Property on a void method). Typing one
// inserted an annotation that can never compile. The setter
// snippets now trigger on the real annotation with a " setter"
// suffix, so they still pop up after typing @SimpleProperty.
func TestP2C_SnippetSetterPrefixesAreRealAnnotations(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSnippets(projectDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, ".vscode", "aixfy.code-snippets"))
	if err != nil {
		t.Fatal(err)
	}
	var snippets map[string]vscodeSnippet
	if err := json.Unmarshal(data, &snippets); err != nil {
		t.Fatalf("aixfy.code-snippets is not valid JSON: %v", err)
	}
	for _, bad := range []string{"SimplePropertySetter", "PropertySetter"} {
		if strings.Contains(string(data), bad) {
			t.Fatalf("snippets still mention %q, an annotation that does not exist in MIT", bad)
		}
	}
	want := map[string]string{
		"SimpleProperty setter":          "@SimpleProperty setter",
		"Property setter":                "@Property setter",
		"SimpleProperty setter (Kotlin)": "@SimpleProperty setter",
		"Property setter (Kotlin)":       "@Property setter",
	}
	for name, prefix := range want {
		s, ok := snippets[name]
		if !ok {
			t.Fatalf("snippet %q missing", name)
		}
		if s.Prefix != prefix {
			t.Errorf("snippet %q prefix = %q, want %q", name, s.Prefix, prefix)
		}
	}
	// The setter bodies still use the real annotations.
	for name, ann := range map[string]string{
		"SimpleProperty setter":          "@SimpleProperty(",
		"Property setter":                "@Property(",
		"SimpleProperty setter (Kotlin)": "@SimpleProperty(",
		"Property setter (Kotlin)":       "@Property(",
	} {
		if !strings.Contains(strings.Join(snippets[name].Body, "\n"), ann) {
			t.Errorf("snippet %q body lost its %q annotation", name, ann)
		}
	}
}

// P2 T2 (commands/UX): the @DesignerComponent/@Component snippets
// and the class skeletons defaulted iconName to
// "images/extension.png" — a path that never exists in a scaffolded
// project (`aixfy create` writes assets/icon.png and
// iconName = "icon.png"; the build resolves the name relative to
// assets/). A user accepting the snippet got a build warning about
// a missing icon. The default is now "icon.png".
func TestP2C_SnippetIconDefaultMatchesScaffold(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSnippets(projectDir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, ".vscode", "aixfy.code-snippets"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "images/extension.png") {
		t.Fatal("snippets still default iconName to images/extension.png, which never exists in a scaffolded project")
	}
	var snippets map[string]vscodeSnippet
	if err := json.Unmarshal(data, &snippets); err != nil {
		t.Fatalf("aixfy.code-snippets is not valid JSON: %v", err)
	}
	for _, name := range []string{
		"DesignerComponent annotation",
		"Component annotation",
		"Component class skeleton",
		"Component class skeleton (Kotlin)",
	} {
		body := strings.Join(snippets[name].Body, "\n")
		if !strings.Contains(body, "icon.png") {
			t.Errorf("snippet %q lost its iconName default:\n%s", name, body)
		}
		if strings.Contains(body, "images/extension.png") {
			t.Errorf("snippet %q still uses images/extension.png", name)
		}
	}
}
