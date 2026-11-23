package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the 2026-11-21 full-audit validation/security
// batch: xmls/app_assets/assets symlink escapes (B2 F1/F2 + copyAssets),
// nested assets: (B2 F3 / D6), bare xmls/res filenames (D5), res/*.XML
// (OS P1-1), the xmls `..` traversal message (B2 F8), and the
// case-insensitive res symlink check (B2 F9). Each test failed (or the
// code under test did not exist yet) before the fix.

// auditSymlinkOutside creates a file outside dir and a symlink to it
// at dir/rel, and fails the test on error.
func auditSymlinkOutside(t *testing.T, dir, rel, content string) {
	t.Helper()
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.xml")
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	link := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(link), 0755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(link), err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
}

func TestAuditFixXmlsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	auditSymlinkOutside(t, dir, "xml/link.xml", "<outside>SECRET</outside>")
	if _, err := ValidateXmls(dir, []string{"xml/link.xml"}); err == nil {
		t.Fatal("an xmls: symlink escaping the project must fail, got nil")
	} else if !strings.Contains(err.Error(), "escapes the project directory") {
		t.Fatalf("error must say the path escapes the project: %v", err)
	}
}

func TestAuditFixXmlsSymlinkInsideProjectOK(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "xml/real.xml", "<root/>")
	link := filepath.Join(dir, "xml", "link.xml")
	if err := os.Symlink(filepath.Join(dir, "xml", "real.xml"), link); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	if _, err := ValidateXmls(dir, []string{"xml/link.xml"}); err != nil {
		t.Fatalf("a symlink to a file inside the project must pass: %v", err)
	}
}

func TestAuditFixAppAssetsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	auditSymlinkOutside(t, dir, "app_assets/link.txt", "<outside>SECRET</outside>")
	if _, err := ValidateAppAssets(dir, []string{"app_assets/link.txt"}, nil); err == nil {
		t.Fatal("an app_assets: symlink escaping the project must fail, got nil")
	} else if !strings.Contains(err.Error(), "escapes the project directory") {
		t.Fatalf("error must say the path escapes the project: %v", err)
	}
}

func TestAuditFixAppAssetsSymlinkInsideProjectOK(t *testing.T) {
	dir := t.TempDir()
	writeAppAssetTestFile(t, dir, "app_assets/real.txt", "data")
	link := filepath.Join(dir, "app_assets", "link.txt")
	if err := os.Symlink(filepath.Join(dir, "app_assets", "real.txt"), link); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	if _, err := ValidateAppAssets(dir, []string{"app_assets/link.txt"}, nil); err != nil {
		t.Fatalf("a symlink to a file inside the project must pass: %v", err)
	}
}

func TestAuditFixAssetsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	auditSymlinkOutside(t, dir, "assets/link.txt", "<outside>SECRET</outside>")
	if err := ValidateAssets(dir, []string{"link.txt"}); err == nil {
		t.Fatal("an assets: symlink escaping the project must fail, got nil")
	} else if !strings.Contains(err.Error(), "escapes the project directory") {
		t.Fatalf("error must say the path escapes the project: %v", err)
	}
}

func TestAuditFixAssetsSymlinkInsideProjectOK(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "real.txt"), []byte("data"), 0644); err != nil {
		t.Fatalf("write real.txt: %v", err)
	}
	if err := os.Symlink(filepath.Join(assetsDir, "real.txt"), filepath.Join(assetsDir, "link.txt")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	if err := ValidateAssets(dir, []string{"link.txt"}); err != nil {
		t.Fatalf("a symlink to a file inside the project must pass: %v", err)
	}
}

func TestAuditFixAssetsNestedRejected(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets", "data", "nested")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "file.json"), []byte(`{"k":1}`), 0644); err != nil {
		t.Fatalf("write file.json: %v", err)
	}
	if err := ValidateAssets(dir, []string{"data/nested/file.json"}); err == nil {
		t.Fatal("a nested assets: entry must fail, got nil")
	} else if !strings.Contains(err.Error(), "nested") {
		t.Fatalf("error must say the entry is nested: %v", err)
	}
}

func TestAuditFixAssetsValid(t *testing.T) {
	dir := t.TempDir()
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "config.json"), []byte(`{"k":1}`), 0644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	if err := ValidateAssets(dir, []string{"config.json"}); err != nil {
		t.Fatalf("a top-level assets: entry must pass: %v", err)
	}
	if err := ValidateAssets(dir, nil); err != nil {
		t.Fatalf("empty assets: must pass: %v", err)
	}
}

func TestAuditFixAssetsTraversal(t *testing.T) {
	dir := t.TempDir()
	for _, entry := range []string{"../outside.txt", "data/../../outside.txt"} {
		if err := ValidateAssets(dir, []string{entry}); err == nil {
			t.Errorf("ValidateAssets(%q) must fail on path traversal, got nil", entry)
		} else if !strings.Contains(err.Error(), "escapes the project directory") {
			t.Errorf("ValidateAssets(%q) error must say the path escapes the project: %v", entry, err)
		}
	}
}

func TestAuditFixXmlsBareFilename(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "foo.xml", "<root/>")
	if _, err := ValidateXmls(dir, []string{"foo.xml"}); err == nil {
		t.Fatal("a bare xmls: filename must fail (MIT's XmlConfig.createXmls throws NPE on it), got nil")
	} else if !strings.Contains(err.Error(), "not a valid Android resource path") {
		t.Fatalf("error must cite the resource-path rule: %v", err)
	}
}

func TestAuditFixResBareFilename(t *testing.T) {
	dir := t.TempDir()
	writeResTestFile(t, dir, "foo.xml", []byte("<root/>"))
	if _, err := ValidateResDir(dir, nil); err == nil {
		t.Fatal("a bare res/ filename must fail (MIT's XmlConfig.createXmls throws NPE on it), got nil")
	} else if !strings.Contains(err.Error(), "not a valid Android resource path") {
		t.Fatalf("error must cite the resource-path rule: %v", err)
	}
}

func TestAuditFixResUppercaseXML(t *testing.T) {
	dir := t.TempDir()
	writeResTestFile(t, dir, "layout/upper.XML", []byte("<root/>"))
	if _, err := ValidateResDir(dir, nil); err == nil {
		t.Fatal("a res/ file with an uppercase .XML extension must fail loudly, got nil")
	} else if !strings.Contains(err.Error(), "uppercase") {
		t.Fatalf("error must say the extension is uppercase and MIT needs lowercase .xml: %v", err)
	}
}

func TestAuditFixResLowercaseXMLStillOK(t *testing.T) {
	dir := t.TempDir()
	writeResTestFile(t, dir, "layout/main.xml", []byte("<root/>"))
	entries, err := ValidateResDir(dir, nil)
	if err != nil {
		t.Fatalf("a lowercase .xml file under res/ must pass: %v", err)
	}
	if len(entries) != 1 || !entries[0].IsXML {
		t.Fatalf("expected one XML entry, got %+v", entries)
	}
}

func TestAuditFixXmlsTraversalDotDot(t *testing.T) {
	dir := t.TempDir()
	writeXmlTestFile(t, dir, "evil.xml", "<root><evil/></root>")
	// `..` is a traversal attempt even though Clean would
	// neutralise it to "evil.xml" — it must be flagged as such,
	// not reported as a missing file.
	if _, err := ValidateXmls(dir, []string{`xml\..\evil.xml`}); err == nil {
		t.Fatal("an xmls: entry with a .. segment must fail, got nil")
	} else if !strings.Contains(err.Error(), "escapes the project directory") {
		t.Fatalf("error must say the path escapes the project: %v", err)
	}
}

func TestAuditFixPathInsideDirCaseFold(t *testing.T) {
	// On Windows/macOS the filesystem is case-insensitive, so a
	// resolved path that differs from the project dir only by case
	// is still inside it — the symlink check must not cry "escapes"
	// there (B2 F9). On Linux the comparison stays case-sensitive.
	if !pathInsideDirFold("/tmp/Proj", "/tmp/proj/layout/x.xml", true) {
		t.Fatal("case-folded comparison must treat /tmp/proj/... as inside /tmp/Proj")
	}
	if pathInsideDirFold("/tmp/Proj", "/tmp/proj/layout/x.xml", false) {
		t.Fatal("case-sensitive comparison must treat /tmp/proj/... as outside /tmp/Proj")
	}
	if !pathInsideDirFold("/tmp/Proj", "/tmp/Proj/layout/x.xml", false) {
		t.Fatal("an exact-case path must be inside")
	}
	if pathInsideDirFold("/tmp/Proj", "/tmp/Proj2/layout/x.xml", true) {
		t.Fatal("a sibling directory sharing a prefix must not be inside")
	}
}
