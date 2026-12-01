package commands

// P2 fix-E repro test (2026-11-21, T4 aar.go HTML):
// updateBuildInfosLibraries re-wrote component_build_infos.json with
// MarshalIndent (HTML escaping ON), turning xmls "<" into \u003c
// after the no-escape merge steps had written it literally.

import (
	"aixfy/pkg/services"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixE_UpdateBuildInfosLibrariesNoEscapeHTML(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	filesDir := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		t.Fatal(err)
	}
	infos := `[{"name":"Comp","xmls":["layout/main.xml:<resources><string name=\"x\">y</string></resources>"]}]`
	if err := os.WriteFile(filepath.Join(filesDir, "component_build_infos.json"), []byte(infos), 0644); err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAars: []string{"foo.aar"}}
	if err := bc.updateBuildInfosLibraries(); err != nil {
		t.Fatalf("updateBuildInfosLibraries: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(filesDir, "component_build_infos.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `\u003c`) {
		t.Fatalf("build infos must not HTML-escape xmls contents (\\u003c):\n%s", out)
	}
	if !strings.Contains(string(out), "<resources>") {
		t.Fatalf("xmls contents must stay literal:\n%s", out)
	}
}

// FIMP-11: updateBuildInfosLibraries must write
// component_build_infos.json atomically (temp file + rename), like
// the other metadata writers since C-P2-26. A plain os.WriteFile
// truncates in place, so a kill mid-write leaves torn JSON. The
// identity is captured with File.Stat() on a handle opened BEFORE
// the write — NOT with os.Stat(): on Windows Go loads the file ID
// lazily by path, so an os.Stat FileInfo from before the rename
// resolves to the NEW file's ID afterwards and os.SameFile always
// says "same". The handle is closed right after the Stat, so it
// never blocks the rename (Go opens files on Windows without
// FILE_SHARE_DELETE).
func TestFixE_UpdateBuildInfosLibrariesWriteIsAtomic(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	filesDir := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filesDir, "component_build_infos.json")
	if err := os.WriteFile(path, []byte(`[{"name":"Comp"}]`), 0644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := f.Stat()
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAars: []string{"foo.aar"}}
	if err := bc.updateBuildInfosLibraries(); err != nil {
		t.Fatalf("updateBuildInfosLibraries: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatalf("component_build_infos.json was truncated in place — the write must replace the file atomically")
	}
}
