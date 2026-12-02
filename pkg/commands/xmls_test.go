package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
)

// writeXmlTestFile writes content under dir/rel (creating parent
// dirs) and fails the test on error.
func writeXmlTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func TestValidateXmlsEmpty(t *testing.T) {
	entries, err := ValidateXmls(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("empty xmls must not error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("empty xmls must return no entries, got %d", len(entries))
	}
}

func TestValidateXmlsValidAndBuildInfoString(t *testing.T) {
	dir := t.TempDir()
	content := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<layout><item name=\"a\"/></layout>\n"
	writeXmlTestFile(t, dir, "xml/my_layout.xml", content)
	entries, err := ValidateXmls(dir, []string{"xml/my_layout.xml"})
	if err != nil {
		t.Fatalf("ValidateXmls: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if entries[0].RelPath != "xml/my_layout.xml" {
		t.Fatalf("RelPath = %q, want %q", entries[0].RelPath, "xml/my_layout.xml")
	}
	if entries[0].Content != content {
		t.Fatalf("Content was changed: got %q", entries[0].Content)
	}
	// MIT's format: "dir/name:content", split on the first ':' by
	// the build server.
	got := XmlsBuildInfoStrings(entries)
	if len(got) != 1 || got[0] != "xml/my_layout.xml:"+content {
		t.Fatalf("build-info string = %q, want %q", got, "xml/my_layout.xml:"+content)
	}
}

func TestValidateXmlsWellFormedShapes(t *testing.T) {
	dir := t.TempDir()
	shapes := map[string]string{
		"xml/nested.xml":     "<root><child attr=\"v\"><grand/></child><child>text</child></root>",
		"xml/ns.xml":         "<root xmlns:android=\"http://schemas.android.com/apk/res/android\" android:id=\"@+id/x\"/>",
		"xml/comments.xml":   "<!-- a comment --><root><!-- inner --><![CDATA[some <raw> text]]></root>",
		"xml/empty_el.xml":   "<root/>",
		"values/strings.xml": "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources><string name=\"app_name\">Test</string></resources>",
	}
	var list []string
	for rel, content := range shapes {
		writeXmlTestFile(t, dir, rel, content)
		list = append(list, rel)
	}
	entries, err := ValidateXmls(dir, list)
	if err != nil {
		t.Fatalf("ValidateXmls: %v", err)
	}
	if len(entries) != len(shapes) {
		t.Fatalf("expected %d entries, got %d", len(shapes), len(entries))
	}
}

func TestValidateXmlsMalformed(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"xml/unclosed.xml":  "<root><child></root>",
		"xml/mismatch.xml":  "<root></other>",
		"xml/two_roots.xml": "<a/><b/>",
		"xml/empty.xml":     "",
		"xml/text_only.xml": "just some text",
		"xml/bad_attr.xml":  "<root attr=unquoted/>",
	}
	for rel, content := range cases {
		writeXmlTestFile(t, dir, rel, content)
		if _, err := ValidateXmls(dir, []string{rel}); err == nil {
			t.Errorf("ValidateXmls(%q) must fail on malformed XML, got nil", rel)
		} else if !strings.Contains(err.Error(), rel) {
			t.Errorf("ValidateXmls(%q) error must name the file: %v", rel, err)
		}
	}
}

func TestValidateXmlsMissingFile(t *testing.T) {
	dir := t.TempDir()
	_, err := ValidateXmls(dir, []string{"xml/gone.xml"})
	if err == nil {
		t.Fatal("missing file must fail the validation, got nil")
	}
	if !strings.Contains(err.Error(), "xml/gone.xml") || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("error must name the file and say it does not exist: %v", err)
	}
}

func TestValidateXmlsNonXmlFile(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "xml/data.json", `{"a": 1}`)
	if _, err := ValidateXmls(dir, []string{"xml/data.json"}); err == nil {
		t.Fatal("non-.xml file must fail the validation, got nil")
	} else if !strings.Contains(err.Error(), "must end in .xml") {
		t.Fatalf("error must say the file must end in .xml: %v", err)
	}
}

func TestValidateXmlsAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "xml/abs.xml", "<root/>")
	abs := filepath.Join(dir, "xml", "abs.xml")
	if _, err := ValidateXmls(dir, []string{abs}); err == nil {
		t.Fatal("absolute path must fail the validation, got nil")
	} else if !strings.Contains(err.Error(), "not absolute") {
		t.Fatalf("error must say the path must not be absolute: %v", err)
	}
}

func TestValidateXmlsTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, entry := range []string{"../outside.xml", "xml/../../outside.xml", "..\\outside.xml"} {
		if _, err := ValidateXmls(dir, []string{entry}); err == nil {
			t.Errorf("ValidateXmls(%q) must fail on path traversal, got nil", entry)
		} else if !strings.Contains(err.Error(), "escapes the project directory") {
			t.Errorf("ValidateXmls(%q) error must say the path escapes the project: %v", entry, err)
		}
	}
}

func TestValidateXmlsDuplicate(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "xml/dup.xml", "<root/>")
	// Same path twice, and the same file spelled two ways.
	for _, list := range [][]string{
		{"xml/dup.xml", "xml/dup.xml"},
		{"xml/dup.xml", "xml/./dup.xml"},
	} {
		if _, err := ValidateXmls(dir, list); err == nil {
			t.Errorf("ValidateXmls(%v) must fail on duplicates, got nil", list)
		} else if !strings.Contains(err.Error(), "more than once") {
			t.Errorf("ValidateXmls(%v) error must say the file is listed more than once: %v", list, err)
		}
	}
}

// E-L1 (review 2026-12-02-late): the duplicate check is case-folded —
// two entries differing only by case stage to the same file on
// Windows/macOS, so the second copy silently overwrites the first
// while component_build_infos.json lists both. Same pattern as the
// case-fold dedup already in place for `assets:`, `app_assets:` and
// `res/`.
func TestValidateXmlsCaseDifferingDuplicate(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "xml/fooBar.xml", "<root/>")
	writeXmlTestFile(t, dir, "xml/foobar.xml", "<root/>")
	if _, err := ValidateXmls(dir, []string{"xml/fooBar.xml", "xml/foobar.xml"}); err == nil {
		t.Fatalf("ValidateXmls must fail on entries differing only by case")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the entries differ only by case: %v", err)
	}
	// A qualifier dir differing only by case is the same collision.
	writeXmlTestFile(t, dir, "layout-V21/main.xml", "<root/>")
	writeXmlTestFile(t, dir, "layout-v21/main.xml", "<root/>")
	if _, err := ValidateXmls(dir, []string{"layout-V21/main.xml", "layout-v21/main.xml"}); err == nil {
		t.Fatalf("ValidateXmls must fail on qualifier dirs differing only by case")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the entries differ only by case: %v", err)
	}
}

func TestValidateXmlsMitPathRule(t *testing.T) {
	dir := t.TempDir()
	// A directory MIT does not allow, and a file name starting with
	// an uppercase letter — both are rejected by the build server,
	// so they must be rejected here.
	writeXmlTestFile(t, dir, "foo/bar.xml", "<root/>")
	writeXmlTestFile(t, dir, "xml/Upper.xml", "<root/>")
	// A qualified dir (values-v21) is allowed by MIT's rule.
	writeXmlTestFile(t, dir, "values-v21/theme.xml", "<root/>")
	for _, entry := range []string{"foo/bar.xml", "xml/Upper.xml"} {
		if _, err := ValidateXmls(dir, []string{entry}); err == nil {
			t.Errorf("ValidateXmls(%q) must fail MIT's res-path rule, got nil", entry)
		} else if !strings.Contains(err.Error(), "not a valid Android resource path") {
			t.Errorf("ValidateXmls(%q) error must cite the resource-path rule: %v", entry, err)
		}
	}
	if _, err := ValidateXmls(dir, []string{"values-v21/theme.xml"}); err != nil {
		t.Errorf("ValidateXmls(values-v21/theme.xml) must pass: %v", err)
	}
}

func TestLoadConfigXmls(t *testing.T) {
	dir := t.TempDir()
	yml := "version: '1.0'\nmin_sdk: 7\nxmls:\n  - 'xml/my_layout.xml'\n  - 'xml/prefs.xml'\n"
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	cfg, err := config.LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if len(cfg.Xmls) != 2 || cfg.Xmls[0] != "xml/my_layout.xml" || cfg.Xmls[1] != "xml/prefs.xml" {
		t.Fatalf("cfg.Xmls = %v, want [xml/my_layout.xml xml/prefs.xml]", cfg.Xmls)
	}
}
