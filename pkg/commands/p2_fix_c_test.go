package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// P2 T2 (commands/UX): the Eclipse .classpath and the VS Code
// java.project.outputPath pointed at ".AIXFY/bin", but the build
// compiles classes to .AIXFY/build/classes (BuildClassesDir,
// the javac/kotlinc -d target). Editor-compiled classes went to a
// directory the build never reads, so the editor's output was dead.
func TestP2C_EditorOutputPathIsBuildClassesDir(t *testing.T) {
	if out := dotClasspath(nil, nil); !strings.Contains(out, `<classpathentry kind="output" path=".AIXFY/build/classes"/>`) {
		t.Fatalf("dotClasspath output path is not .AIXFY/build/classes:\n%s", out)
	}
	if out := dotClasspath(nil, nil); strings.Contains(out, ".AIXFY/bin") {
		t.Fatalf("dotClasspath still references dead .AIXFY/bin:\n%s", out)
	}
	projectDir := t.TempDir()
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	if got := settings["java.project.outputPath"]; got != ".AIXFY/build/classes" {
		t.Fatalf("java.project.outputPath = %v, want .AIXFY/build/classes", got)
	}
}

// P2 T2 (commands/UX): updateVSCodeSettings overwrote the user's
// own java.completion.filteredTypes and editor.tabCompletion on
// every `aixfy ide`/sync, even though the function promises to
// preserve user keys. A user who filtered their own packages (or
// turned tab completion off on purpose) lost the setting silently.
// The aixfy defaults are now applied only when the key is absent;
// an existing filteredTypes list keeps the user's entries with
// "java.awt.*" merged in.
func TestP2C_UpdateVSCodeSettingsKeepsUserValues(t *testing.T) {
	projectDir := t.TempDir()
	settingsPath := filepath.Join(projectDir, ".vscode", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0755); err != nil {
		t.Fatal(err)
	}
	userSettings := "{\n" +
		"  \"java.completion.filteredTypes\": [\"com.example.*\"],\n" +
		"  \"editor.tabCompletion\": \"off\"\n" +
		"}\n"
	if err := os.WriteFile(settingsPath, []byte(userSettings), 0644); err != nil {
		t.Fatal(err)
	}
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, settingsPath)
	filtered, ok := settings["java.completion.filteredTypes"].([]any)
	if !ok {
		t.Fatalf("filteredTypes lost its list form: %v", settings["java.completion.filteredTypes"])
	}
	var got []string
	for _, v := range filtered {
		s, _ := v.(string)
		got = append(got, s)
	}
	if len(got) != 2 || got[0] != "com.example.*" || got[1] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [com.example.* java.awt.*] (user entry kept, aixfy default merged in)", got)
	}
	if tab := settings["editor.tabCompletion"]; tab != "off" {
		t.Fatalf("editor.tabCompletion = %v, want \"off\" (the user's own setting)", tab)
	}
}

// The aixfy defaults still apply to a fresh settings.json that has
// neither key.
func TestP2C_UpdateVSCodeSettingsDefaultsForFreshProject(t *testing.T) {
	projectDir := t.TempDir()
	if err := updateVSCodeSettings(projectDir, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	settings := readJSON(t, filepath.Join(projectDir, ".vscode", "settings.json"))
	filtered, ok := settings["java.completion.filteredTypes"].([]any)
	if !ok || len(filtered) != 1 || filtered[0] != "java.awt.*" {
		t.Fatalf("filteredTypes = %v, want [java.awt.*]", settings["java.completion.filteredTypes"])
	}
	if tab := settings["editor.tabCompletion"]; tab != "on" {
		t.Fatalf("editor.tabCompletion = %v, want \"on\"", tab)
	}
}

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
