package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeResTestFile writes content under dir/res/rel (creating
// parent dirs) and fails the test on error.
func writeResTestFile(t *testing.T, dir, rel string, content []byte) {
	t.Helper()
	p := filepath.Join(dir, "res", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, content, 0644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func TestValidateResDirMissing(t *testing.T) {
	entries, err := ValidateResDir(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("missing res/ must not error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("missing res/ must return no entries, got %d", len(entries))
	}
}

func TestValidateResDirEmpty(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "res"), 0755); err != nil {
		t.Fatalf("mkdir res: %v", err)
	}
	entries, err := ValidateResDir(dir, nil)
	if err != nil {
		t.Fatalf("empty res/ must not error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("empty res/ must return no entries, got %d", len(entries))
	}
}

func TestValidateResDirValid(t *testing.T) {
	dir := t.TempDir()
	layout := "<LinearLayout xmlns:android=\"http://schemas.android.com/apk/res/android\"/>"
	values := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources><string name=\"app_name\">Test</string></resources>"
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x01, 0x02}
	writeResTestFile(t, dir, "layout/main.xml", []byte(layout))
	writeResTestFile(t, dir, "values/strings.xml", []byte(values))
	writeResTestFile(t, dir, "drawable/icon.png", png)
	entries, err := ValidateResDir(dir, nil)
	if err != nil {
		t.Fatalf("ValidateResDir: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected 3 entries, got %d", len(entries))
	}
	// Sorted by res-relative path.
	want := []struct {
		rel   string
		isXML bool
	}{
		{"drawable/icon.png", false},
		{"layout/main.xml", true},
		{"values/strings.xml", true},
	}
	for i, w := range want {
		if entries[i].RelPath != w.rel {
			t.Fatalf("entries[%d].RelPath = %q, want %q", i, entries[i].RelPath, w.rel)
		}
		if entries[i].IsXML != w.isXML {
			t.Fatalf("entries[%d].IsXML = %v, want %v", i, entries[i].IsXML, w.isXML)
		}
	}
	if string(entries[1].Content) != layout {
		t.Fatalf("layout content was changed: got %q", entries[1].Content)
	}
	if string(entries[2].Content) != values {
		t.Fatalf("values content was changed: got %q", entries[2].Content)
	}
	if string(entries[0].Content) != string(png) {
		t.Fatalf("PNG content was changed")
	}
	// Only the XML files render as MIT "dir/name:content" strings.
	got := ResXmlsBuildInfoStrings(entries)
	if len(got) != 2 || got[0] != "layout/main.xml:"+layout || got[1] != "values/strings.xml:"+values {
		t.Fatalf("build-info strings = %q, want the two XML entries only", got)
	}
}

func TestValidateResDirMalformedXML(t *testing.T) {
	dir := t.TempDir()
	writeResTestFile(t, dir, "layout/broken.xml", []byte("<root><child></root>"))
	if _, err := ValidateResDir(dir, nil); err == nil {
		t.Fatal("malformed XML under res/ must fail, got nil")
	} else if !strings.Contains(err.Error(), "layout/broken.xml") {
		t.Fatalf("error must name the file: %v", err)
	}
}

func TestValidateResDirBadPath(t *testing.T) {
	dir := t.TempDir()
	// A directory MIT does not allow, and a file name starting
	// with an uppercase letter — both are rejected by the build
	// server, so they must be rejected here.
	writeResTestFile(t, dir, "foo/bar.png", []byte{0x00})
	writeResTestFile(t, dir, "drawable/Upper.png", []byte{0x00})
	// A qualified dir (values-v21) is allowed by MIT's rule.
	writeResTestFile(t, dir, "values-v21/theme.xml", []byte("<root/>"))
	if _, err := ValidateResDir(dir, []string{}); err == nil {
		t.Fatal("bad res paths must fail, got nil")
	} else if !strings.Contains(err.Error(), "not a valid Android resource path") {
		t.Fatalf("error must cite the resource-path rule: %v", err)
	}
	// With only the valid file present, validation passes.
	if err := os.RemoveAll(filepath.Join(dir, "res", "foo")); err != nil {
		t.Fatalf("remove foo: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, "res", "drawable", "Upper.png")); err != nil {
		t.Fatalf("remove Upper.png: %v", err)
	}
	if _, err := ValidateResDir(dir, nil); err != nil {
		t.Fatalf("values-v21/theme.xml must pass: %v", err)
	}
}

func TestValidateResDirDuplicateWithXmls(t *testing.T) {
	dir := t.TempDir()
	writeResTestFile(t, dir, "layout/main.xml", []byte("<root/>"))
	if _, err := ValidateResDir(dir, []string{"layout/main.xml"}); err == nil {
		t.Fatal("a res/ file also listed in xmls: must fail, got nil")
	} else if !strings.Contains(err.Error(), "also listed in xmls:") {
		t.Fatalf("error must say the file is also listed in xmls:: %v", err)
	}
	// A different file in xmls: is fine.
	if _, err := ValidateResDir(dir, []string{"xml/other.xml"}); err != nil {
		t.Fatalf("a non-overlapping xmls: entry must pass: %v", err)
	}
}

func TestValidateResDirSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.xml")
	if err := os.WriteFile(target, []byte("<root/>"), 0644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	link := filepath.Join(dir, "res", "layout", "link.xml")
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatalf("mkdir layout: %v", err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	if _, err := ValidateResDir(dir, nil); err == nil {
		t.Fatal("a res/ symlink escaping the project must fail, got nil")
	} else if !strings.Contains(err.Error(), "escapes the project directory") {
		t.Fatalf("error must say the path escapes the project: %v", err)
	}
}

func TestStageResFilesLayout(t *testing.T) {
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw")
	layout := "<root><a/></root>"
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x01, 0x02}
	writeResTestFile(t, dir, "layout/main.xml", []byte(layout))
	writeResTestFile(t, dir, "drawable/icon.png", png)
	entries, err := ValidateResDir(dir, nil)
	if err != nil {
		t.Fatalf("ValidateResDir: %v", err)
	}
	if err := stageResFiles(dir, raw, entries); err != nil {
		t.Fatalf("stageResFiles: %v", err)
	}
	// Which paths land where in the .aix: raw res/<path>, mirroring
	// the project layout, byte-identical.
	for rel, want := range map[string][]byte{
		"layout/main.xml":   []byte(layout),
		"drawable/icon.png": png,
	} {
		got, err := os.ReadFile(filepath.Join(raw, "res", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("staged res/%s missing: %v", rel, err)
		}
		if string(got) != string(want) {
			t.Fatalf("staged res/%s differs from the source", rel)
		}
	}
	if err := stageResFiles(dir, raw, nil); err != nil {
		t.Fatalf("staging an empty list must be a no-op: %v", err)
	}
}

func TestAppendToMetadataArrays(t *testing.T) {
	dir := t.TempDir()
	// Two components; the second already has an "xmls" entry.
	orig := `[{"type":"com.example.A","xmls":[]},{"type":"com.example.B","xmls":["layout/old.xml:<old/>"]}]`
	p := filepath.Join(dir, "component_build_infos.json")
	if err := os.WriteFile(p, []byte(orig), 0644); err != nil {
		t.Fatalf("write json: %v", err)
	}
	// Empty values leave the file untouched, byte for byte.
	if err := appendToMetadataArrays(p, "xmls", nil); err != nil {
		t.Fatalf("appendToMetadataArrays with no values: %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != orig {
		t.Fatalf("empty append changed the file: %q", got)
	}
	if err := appendToMetadataArrays(p, "xmls", []string{"layout/main.xml:<root/>", "layout/old.xml:<old/>"}); err != nil {
		t.Fatalf("appendToMetadataArrays: %v", err)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read json: %v", err)
	}
	// "layout/old.xml:<old/>" was already there for B: no duplicate
	// there — but A gains it, so it appears once per component.
	want := `"layout/main.xml:<root/>"`
	if !strings.Contains(string(data), want) {
		t.Fatalf("merged JSON must contain %s: %s", want, data)
	}
	if strings.Count(string(data), "layout/old.xml") != 2 {
		t.Fatalf("an existing value must not be duplicated within a component: %s", data)
	}
	if strings.Count(string(data), "layout/main.xml") != 2 {
		t.Fatalf("the new value must land in both components: %s", data)
	}
	// A missing field is created, not an error.
	p2 := filepath.Join(dir, "components.json")
	if err := os.WriteFile(p2, []byte(`[{"type":"com.example.A"}]`), 0644); err != nil {
		t.Fatalf("write json: %v", err)
	}
	if err := appendToMetadataArrays(p2, "assets", []string{"logo.png"}); err != nil {
		t.Fatalf("appendToMetadataArrays (missing field): %v", err)
	}
	if got, _ := os.ReadFile(p2); !strings.Contains(string(got), `"logo.png"`) {
		t.Fatalf("merged JSON must contain the asset name: %s", got)
	}
}
