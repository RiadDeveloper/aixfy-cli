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
