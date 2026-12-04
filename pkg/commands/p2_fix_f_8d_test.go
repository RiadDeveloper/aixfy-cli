package commands

// P2 fix-F repro tests (2026-11-21, T5 8d):
// incrementComponentVersions bumped plain integers ("1" -> "2") but
// left a dotted version string ("1.0") untouched: strconv.Atoi
// failed and the value was returned as-is, so auto_version silently
// did nothing for dotted versions. A dotted version must bump its
// last numeric segment ("1.0" -> "1.1", "1.2.3" -> "1.2.4").

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

func TestFixF_AutoVersionBumpsDottedVersion(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": "1.0"}, {"type": "com.example.Bar", "version": "1.2.3"}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	infos := `[{"type": "com.example.Foo", "version": "1.0"}, {"type": "com.example.Bar", "version": "1.2.3"}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(infos), 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "1.1" {
		t.Fatalf("expected bumped version %q, got %q", "1.1", ver)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "components.json"))
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	if !strings.Contains(string(data), `"version": "1.1"`) {
		t.Fatalf("components.json Foo was not bumped to 1.1: %s", data)
	}
	if !strings.Contains(string(data), `"version": "1.2.4"`) {
		t.Fatalf("components.json Bar was not bumped to 1.2.4: %s", data)
	}
	infoData, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"))
	if err != nil {
		t.Fatalf("read build infos: %v", err)
	}
	if !strings.Contains(string(infoData), `"version": "1.1"`) || !strings.Contains(string(infoData), `"version": "1.2.4"`) {
		t.Fatalf("build infos were not bumped the same way: %s", infoData)
	}
}

func TestFixF_AutoVersionLeavesNonNumericSuffixAlone(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// "1.0-beta" has no numeric last segment: auto_version cannot
	// know what a bump means there, so it must leave it unchanged
	// (and still not error).
	comps := `[{"type": "com.example.Foo", "version": "1.0-beta"}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "1.0-beta" {
		t.Fatalf("expected version left at %q, got %q", "1.0-beta", ver)
	}
}
