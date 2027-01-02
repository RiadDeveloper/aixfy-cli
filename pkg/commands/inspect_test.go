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

// writeZipEntries keeps entry order and allows duplicate names,
// which the map-based writeZip cannot express.
func writeZipEntries(t *testing.T, name string, entries [][2]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		w, _ := zw.Create(e[0])
		w.Write([]byte(e[1]))
	}
	zw.Close()
	f.Close()
	return path
}

func TestInspectMalformedJSONIsAnError(t *testing.T) {
	aia := writeZip(t, "Demo.aia", map[string]string{
		"assets/external_comps/com.example.ext/components.json": `[{"name":`,
	})
	if _, err := aiaExtensionVersions(aia); err == nil ||
		!strings.Contains(err.Error(), "components.json") {
		t.Fatalf("malformed components.json not reported: %v", err)
	}
	aix := writeZip(t, "Ext.aix", map[string]string{
		"com.example.ext/files/component_build_infos.json": `not json`,
	})
	if _, err := aixBuildInfos(aix); err == nil ||
		!strings.Contains(err.Error(), "component_build_infos.json") {
		t.Fatalf("malformed component_build_infos.json not reported: %v", err)
	}
}

func TestZipEntriesDuplicateAndDamagedEntries(t *testing.T) {
	same := writeZipEntries(t, "Same.aia", [][2]string{
		{"assets/logo.png", "png"},
		{"assets/logo.png", "png"},
		{"src/x/Screen1.scm", `{"Properties":{"$Name":"Screen1"}}`},
		{"src/x/Screen1.scm", `{"Properties":{"$Name":"Screen1"}}`},
	})
	_, names, err := zipEntries(same)
	if err != nil || len(names) != 2 {
		t.Fatalf("identical duplicates: names %v err %v", names, err)
	}
	diff := writeZipEntries(t, "Diff.aia", [][2]string{
		{"src/x/Screen1.scm", `{"Properties":{"$Name":"Screen1"}}`},
		{"src/x/Screen1.scm", `{"Properties":{"$Name":"Other"}}`},
	})
	if _, _, err := zipEntries(diff); err == nil ||
		!strings.Contains(err.Error(), "twice") {
		t.Fatalf("differing duplicates not reported: %v", err)
	}

	// Flip bytes inside the compressed text entry: reading it
	// must fail loudly instead of yielding an empty entry.
	damaged := writeZip(t, "Damaged.aia", map[string]string{
		"src/x/Screen1.bky": strings.Repeat(`<block type="controls_if"></block>`, 50),
	})
	raw, err := os.ReadFile(damaged)
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(raw), "Screen1.bky")
	for j := i + len("Screen1.bky"); j < i+len("Screen1.bky")+16 && j < len(raw); j++ {
		raw[j] ^= 0xff
	}
	if err := os.WriteFile(damaged, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := zipEntries(damaged); err == nil {
		t.Fatal("damaged entry read as empty")
	}
}

func TestAssetDiffSeesSameCountSwap(t *testing.T) {
	added, removed := assetDiff(
		[]string{"assets/logo.png", "assets/sound.mp3"},
		[]string{"assets/logo.png", "assets/banner.png"})
	if len(added) != 1 || added[0] != "assets/banner.png" ||
		len(removed) != 1 || removed[0] != "assets/sound.mp3" {
		t.Fatalf("added %v removed %v", added, removed)
	}
}

func TestShadowBlocksCountedApart(t *testing.T) {
	aia := writeZip(t, "Demo.aia", map[string]string{
		"src/x/Screen1.scm": `{"Properties":{"$Name":"Screen1","$Type":"Form"}}`,
		"src/x/Screen1.bky": `<xml><block type="controls_if"><value><shadow type="math_number"></shadow></value></block><shadow type="text"></shadow></xml>`,
	})
	info, err := parseAia(aia)
	if err != nil {
		t.Fatal(err)
	}
	sc := info.Screens[0]
	if sc.Blocks != 1 || sc.Shadows != 2 ||
		sc.ShadowTypes["math_number"] != 1 || sc.ShadowTypes["text"] != 1 {
		t.Fatalf("blocks %d shadows %d types %v", sc.Blocks, sc.Shadows, sc.ShadowTypes)
	}
}

func TestSortedBlockTypesTieBreaksByName(t *testing.T) {
	rows := sortedBlockTypes(map[string]int{"zeta": 2, "alpha": 2, "mid": 5})
	if len(rows) != 3 || rows[0].name != "mid" ||
		rows[1].name != "alpha" || rows[2].name != "zeta" {
		t.Fatalf("rows %v", rows)
	}
}

func TestFileSizeMissingFileIsAnError(t *testing.T) {
	if _, err := fileSize(filepath.Join(t.TempDir(), "nope.aia")); err == nil {
		t.Fatal("missing file reported a size")
	}
}
