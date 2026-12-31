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
	vers := aiaExtensionVersions(aia)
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
	infos := aixBuildInfos(aix)
	if len(infos) != 1 || permissionNotes["android.permission.CAMERA"] == "" {
		t.Fatalf("infos %v", infos)
	}
	if fileHash(aix) == "" {
		t.Fatal("empty hash")
	}
}
