package manifest

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mergeForTest(t *testing.T, main, lib string) string {
	t.Helper()
	dir, err := ioutil.TempDir("", "manifest-fix-test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	mainPath := filepath.Join(dir, "main.xml")
	libPath := filepath.Join(dir, "lib.xml")
	outPath := filepath.Join(dir, "out.xml")
	if err := ioutil.WriteFile(mainPath, []byte(main), 0644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	if err := ioutil.WriteFile(libPath, []byte(lib), 0644); err != nil {
		t.Fatalf("write lib: %v", err)
	}
	if err := Merge(mainPath, []string{libPath}, outPath); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	out, err := ioutil.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	return string(out)
}

const mergerTestMain = `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp" android:theme="@style/Theme.Main">
        <activity android:name=".MainActivity" android:theme="@style/Theme.MainActivity" />
    </application>
</manifest>`

// TestMergeDropsNothing covers the elements Merge used to silently
// drop: <permission>, <permission-group>, <uses-library>,
// <instrumentation>, manifest-level <meta-data> and
// <supports-screens>, plus the library's <application> attributes
// (main wins on conflict).
func TestMergeKeepsLibraryElements(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <permission android:name="com.example.lib.CUSTOM" android:protectionLevel="signature" />
    <permission-group android:name="com.example.lib.GROUP" />
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <instrumentation android:name="com.example.lib.TestRunner" android:targetPackage="com.example.app" />
    <meta-data android:name="com.example.lib.key" android:value="v" />
    <supports-screens android:smallScreens="true" />
    <uses-feature android:name="android.hardware.camera" />
    <uses-permission-sdk-23 android:name="android.permission.CAMERA" />
    <queries>
        <package android:name="com.example.other" />
    </queries>
    <application android:name=".LibApp" android:usesCleartextTraffic="true" android:networkSecurityConfig="@xml/network_config">
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	for _, want := range []string{
		`android:name="com.example.lib.CUSTOM"`,
		`android:name="com.example.lib.GROUP"`,
		`android:name="org.apache.http.legacy"`,
		`android:name="com.example.lib.TestRunner"`,
		`android:name="com.example.lib.key"`,
		`<supports-screens android:smallScreens="true" />`,
		`android:name="android.hardware.camera"`,
		`android:name="android.permission.CAMERA"`,
		`android:name="com.example.other"`,
		`android:name="com.example.lib.LibActivity"`,
		// Library application attributes are merged in (main sets
		// neither of these)...
		`android:usesCleartextTraffic="true"`,
		`android:networkSecurityConfig="@xml/network_config"`,
		// ...but the main manifest's own android:name wins.
		`android:name=".MainApp"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `android:name=".LibApp"`) {
		t.Errorf("library android:name overwrote the main manifest's:\n%s", out)
	}
	// The library's elements are deduplicated on a second merge of
	// the same library: merging twice must not duplicate them.
	dir, err := ioutil.TempDir("", "manifest-dedup-test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(dir)
	mainPath := filepath.Join(dir, "main.xml")
	libPath := filepath.Join(dir, "lib.xml")
	outPath := filepath.Join(dir, "out.xml")
	_ = ioutil.WriteFile(mainPath, []byte(mergerTestMain), 0644)
	_ = ioutil.WriteFile(libPath, []byte(lib), 0644)
	if err := Merge(mainPath, []string{libPath, libPath}, outPath); err != nil {
		t.Fatalf("Merge twice: %v", err)
	}
	out2, _ := ioutil.ReadFile(outPath)
	if n := strings.Count(string(out2), `android:name="com.example.lib.CUSTOM"`); n != 1 {
		t.Errorf("permission duplicated on double merge: %d", n)
	}
}

// TestMergeMainThemeUntouched: the theme rewrite applies only to
// library-contributed nodes; the main manifest's own themes stay.
func TestMergeMainThemeUntouched(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name=".LibActivity" android:theme="@style/Theme.Lib" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	// Main manifest themes: untouched.
	for _, want := range []string{
		`android:theme="@style/Theme.Main"`,
		`android:theme="@style/Theme.MainActivity"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("main manifest theme was rewritten (want it kept): %s\n%s", want, out)
		}
	}
	// Library activity theme: rewritten (library node).
	if !strings.Contains(out, `android:theme="@android:style/Theme.Translucent.NoTitleBar"`) {
		t.Errorf("library activity theme was not rewritten:\n%s", out)
	}
	if strings.Contains(out, `@style/Theme.Lib`) {
		t.Errorf("library theme survived unrewritten:\n%s", out)
	}
}

// TestMergeUnknownNamespacePrefix: a namespace the merger does not
// know (e.g. res-auto) keeps its declared prefix when serialized.
func TestMergeUnknownNamespacePrefix(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:app="http://schemas.android.com/apk/res-auto" package="com.example.lib">
    <application>
        <activity android:name=".LibActivity" app:customAttr="1" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	if !strings.Contains(out, `app:customAttr="1"`) {
		t.Errorf("unknown namespace prefix was lost:\n%s", out)
	}
}

// TestParseXMLEmptyReturnsError (round 3, R3-P0-2): an empty file, or
// one holding only a declaration/comments, used to return (nil, nil)
// and Merge then panicked dereferencing the nil root.
func TestParseXMLEmptyReturnsError(t *testing.T) {
	for _, data := range []string{
		``,
		`<?xml version="1.0" encoding="utf-8"?>`,
		`<?xml version="1.0"?><!-- only a comment -->`,
		"   \n  ",
	} {
		if _, err := ParseXML([]byte(data)); err == nil {
			t.Errorf("ParseXML(%q) must return an error, got (nil, nil)", data)
		}
	}
}

// TestMergeEmptyMainManifestReturnsError: Merge on an empty main
// manifest must return an error, never panic.
func TestMergeEmptyMainManifestReturnsError(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.xml")
	outPath := filepath.Join(dir, "out.xml")
	if err := os.WriteFile(mainPath, []byte(``), 0644); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Merge panicked on an empty manifest: %v", r)
		}
	}()
	if err := Merge(mainPath, nil, outPath); err == nil {
		t.Fatalf("Merge on an empty main manifest must return an error")
	}
}

// TestMergeEmptyLibraryManifestReturnsError: same for an empty
// library manifest.
func TestMergeEmptyLibraryManifestReturnsError(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.xml")
	libPath := filepath.Join(dir, "lib.xml")
	outPath := filepath.Join(dir, "out.xml")
	if err := os.WriteFile(mainPath, []byte(mergerTestMain), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(libPath, []byte(`<?xml version="1.0"?>`), 0644); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Merge panicked on an empty library manifest: %v", r)
		}
	}()
	if err := Merge(mainPath, []string{libPath}, outPath); err == nil {
		t.Fatalf("Merge on an empty library manifest must return an error")
	}
}
