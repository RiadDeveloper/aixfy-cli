package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeZip(t *testing.T, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for n, body := range files {
		w, _ := zw.Create(n)
		w.Write([]byte(body))
	}
	zw.Close()
	f.Close()
	return path
}

func TestParseAiaAndExtensions(t *testing.T) {
	aia := writeZip(t, "Demo.aia", map[string]string{
		"youngandroidproject/project.properties":                "name=Demo\n",
		"src/x/Screen1.scm":                                     "#|\n$JSON\n" + `{"Properties":{"$Name":"Screen1","$Type":"Form","$Components":[{"$Name":"Button1","$Type":"Button"},{"$Name":"Clock1","$Type":"Clock"}]}}` + "\n|#",
		"src/x/Screen1.bky":                                     `<xml><block type="component_event"></block><block type="controls_if"></block><block type="component_event"></block></xml>`,
		"assets/logo.png":                                       "png",
		"assets/external_comps/com.example.ext/components.json": `[{"name":"Ext","type":"com.example.Ext","version":3}]`,
	})
	info, err := parseAia(aia)
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "Demo" || len(info.Screens) != 1 || len(info.Screens[0].Components) != 2 || info.Screens[0].Blocks != 3 {
		t.Fatalf("bad parse: %+v", info)
	}
	vers, err := aiaExtensionVersions(aia)
	if err != nil {
		t.Fatal(err)
	}
	if len(vers) != 1 || !strings.Contains(vers[0], "version 3") {
		t.Fatalf("bad versions: %v", vers)
	}
}

func TestAixBuildInfos(t *testing.T) {
	aix := writeZip(t, "Ext.aix", map[string]string{
		"com.example.ext/components.json":                  `[{"name":"Ext","version":2,"events":[{"name":"Done"}],"methods":[{"name":"Run"}],"properties":[{"name":"Speed"}]}]`,
		"com.example.ext/files/component_build_infos.json": `[{"type":"com.example.Ext","androidMinSdk":[21],"permissions":["android.permission.CAMERA"]}]`,
	})
	comps, err := componentsFromAix(aix)
	if err != nil || len(comps) != 1 {
		t.Fatalf("comps %v %v", comps, err)
	}
	infos, err := aixBuildInfos(aix)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || permissionNotes["android.permission.CAMERA"] == "" {
		t.Fatalf("infos %v", infos)
	}
	if fileHash(aix) == "" {
		t.Fatal("empty hash")
	}
}

func TestInspectBadFileIsAnErrorNotEmpty(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "broken.aia")
	if err := os.WriteFile(bad, []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := aiaExtensionVersions(bad); err == nil {
		t.Fatal("broken .aia reported as no extensions")
	}
	if _, err := aixBuildInfos(bad); err == nil {
		t.Fatal("broken .aix reported as no permissions")
	}
}

func TestZipEntriesSkipsBinaryAssets(t *testing.T) {
	aia := writeZip(t, "Big.aia", map[string]string{
		"assets/movie.mp4":  strings.Repeat("x", 1<<20),
		"assets/lib.jar":    strings.Repeat("y", 1<<20),
		"src/x/Screen1.scm": `{"Properties":{"$Name":"Screen1","$Type":"Form"}}`,
	})
	entries, names, err := zipEntries(aia)
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 3 {
		t.Fatalf("names %v", names)
	}
	if _, ok := entries["assets/movie.mp4"]; ok {
		t.Fatal("binary asset read into memory")
	}
	if _, ok := entries["src/x/Screen1.scm"]; !ok {
		t.Fatal("screen file not read")
	}
}
