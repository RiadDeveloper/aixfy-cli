package commands

// FP1-2 (2026-11-28): renameBuildInfosClasses is a no-op on real
// build infos. The processor never emits bare class names: the
// element keys carry full XML element strings (manifest path writes
// `android:name = "..."` with spaces around `=`, annotation path
// writes MIT's exact `android:name="..."`), and the legacy
// "broadcastReceiver" key carries "ClassName,action1,action2".
// The old walk only replaced exact whole-string matches, so nothing
// was ever renamed. These fixtures are the real shapes (cf. the
// shipped DepTestRepack .aix: the startup provider string).

import (
	"aixfy/pkg/services"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fp12Infos = `[{"name":"Fp12","type":"com.example.fp12.Fp12",` +
	`"activities":["<activity android:name = \"com.lib.Foo\" android:exported = \"true\" />\n","<activity android:name=\"com.lib.Bar\"><intent-filter><action android:name=\"android.intent.action.MAIN\" /></intent-filter></activity>\n"],` +
	`"services":["<service android:name = \".LibService\" android:exported = \"false\" />\n"],` +
	`"broadcastReceivers":["<receiver android:name = \"com.lib.LibReceiver\" android:exported = \"true\" >\n<intent-filter><action android:name = \"com.lib.ACTION\" /></intent-filter></receiver>\n"],` +
	`"contentProviders":["<provider android:authorities = \"%packageName%.lib12\" android:exported = \"false\" android:name = \"com.lib.LibProvider\" >\n<meta-data android:name = \"com.lib.LibInitializer\" android:value = \"lib12\" />\n</provider>\n"],` +
	`"broadcastReceiver":["com.lib.LegacyReceiver,com.lib.ACTION_ONE,com.lib.ACTION_TWO"],` +
	`"metadata":["<meta-data android:name = \"com.lib.notaclass\" android:value = \"x\" />\n"],` +
	`"queries":["<intent><action android:name=\"com.lib.ACTION\" /></intent>"],` +
	`"xmls":["layout/main.xml:<resources><string name=\"x\">y</string></resources>"],` +
	`"conditionals":{"cond1":{"services":["<service android:name = \"com.lib.Foo\" />\n"]}}}]`

var fp12ClassMap = map[string]string{
	"com.lib.Foo":            "com.example.fp12.repacked.com.lib.Foo",
	"com.lib.Bar":            "com.example.fp12.repacked.com.lib.Bar",
	"com.lib.LibService":     "com.example.fp12.repacked.com.lib.LibService",
	"com.lib.LibReceiver":    "com.example.fp12.repacked.com.lib.LibReceiver",
	"com.lib.LibProvider":    "com.example.fp12.repacked.com.lib.LibProvider",
	"com.lib.LibInitializer": "com.example.fp12.repacked.com.lib.LibInitializer",
	"com.lib.LegacyReceiver": "com.example.fp12.repacked.com.lib.LegacyReceiver",
}

func TestRenameBuildInfosClassesFP12(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	filesDir := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filesDir, "component_build_infos.json"), []byte(fp12Infos), 0644); err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.renameBuildInfosClasses(fp12ClassMap, []string{"com.lib"}); err != nil {
		t.Fatalf("renameBuildInfosClasses: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(filesDir, "component_build_infos.json"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	// Every repacked name must appear, and the original must survive
	// only as the suffix of its repacked form (never on its own).
	for orig, repacked := range fp12ClassMap {
		if !strings.Contains(s, repacked) {
			t.Errorf("repacked name %q missing from build infos:\n%s", repacked, s)
		}
		if n := strings.Count(s, orig); n != strings.Count(s, repacked) {
			t.Errorf("original name %q appears %d times but its repacked form %d (want equal — original only inside repacked):\n%s", orig, n, strings.Count(s, repacked), s)
		}
	}
	// The relative service name must be resolved against the AAR
	// package and repacked (not left as ".LibService").
	if strings.Contains(s, `".LibService"`) {
		t.Errorf("relative service name .LibService was not resolved and repacked:\n%s", s)
	}
	// Non-class names must be untouched: the meta-data name, the
	// intent action, and the xmls contents (still literal "<").
	if !strings.Contains(s, "com.lib.notaclass") {
		t.Errorf("meta-data name com.lib.notaclass must stay untouched:\n%s", s)
	}
	if !strings.Contains(s, "com.lib.ACTION") {
		t.Errorf("intent action com.lib.ACTION must stay untouched:\n%s", s)
	}
	if strings.Contains(s, `\u003c`) || !strings.Contains(s, "<resources>") {
		t.Errorf("xmls contents must stay literal, not HTML-escaped:\n%s", s)
	}
	// Actions after the legacy receiver's class name stay intact.
	if !strings.Contains(s, "com.lib.ACTION_ONE,com.lib.ACTION_TWO") {
		t.Errorf("legacy receiver actions must stay after the renamed class:\n%s", s)
	}
}
