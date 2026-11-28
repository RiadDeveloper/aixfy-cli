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

// R3-P1-7: a library manifest carrying uses-sdk, uses-native-library,
// uses-permission-sdk-m, supports-gl-texture, uses-configuration and
// compatible-screens must not lose them in the merge. uses-sdk bounds
// widen to satisfy both manifests (lower min, higher target).
func TestMergeKeepsUsesSdkAndFriends(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-sdk android:minSdkVersion="24" android:targetSdkVersion="33" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-sdk android:minSdkVersion="21" android:targetSdkVersion="34" />
    <uses-native-library android:name="libfoo.so" android:required="false" />
    <uses-permission-sdk-m android:name="android.permission.POST_NOTIFICATIONS" />
    <supports-gl-texture android:name="GL_OES_compressed_ETC1_RGB8_texture" />
    <uses-configuration android:reqFiveWayNav="true" />
    <compatible-screens>
        <screen android:screenSize="normal" android:screenDensity="hdpi" />
    </compatible-screens>
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	for _, want := range []string{
		`android:minSdkVersion="21"`,
		`android:targetSdkVersion="34"`,
		`android:name="libfoo.so"`,
		`android:name="android.permission.POST_NOTIFICATIONS"`,
		`android:name="GL_OES_compressed_ETC1_RGB8_texture"`,
		`android:reqFiveWayNav="true"`,
		`<compatible-screens>`,
		`android:screenSize="normal"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
	// The widened bounds must not duplicate the element.
	if n := strings.Count(out, "<uses-sdk"); n != 1 {
		t.Errorf("expected exactly one <uses-sdk>, got %d in:\n%s", n, out)
	}
}

// R3-P1-7: with no <uses-sdk> in the main manifest, the library's is
// taken whole.
func TestMergeUsesSdkFromLibraryWhenMainHasNone(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-sdk android:minSdkVersion="21" android:targetSdkVersion="34" />
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	if !strings.Contains(out, `android:minSdkVersion="21"`) || !strings.Contains(out, `android:targetSdkVersion="34"`) {
		t.Errorf("library <uses-sdk> was not carried over:\n%s", out)
	}
}

// R3-P1-8: the merged manifest must write a plain <application>
// element, never <android:application>.
func TestMergeApplicationNotNamespaced(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application android:name=".LibApp">
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	if strings.Contains(out, "android:application") {
		t.Errorf("merged manifest still has a namespaced <android:application>:\n%s", out)
	}
	if !strings.Contains(out, "<application ") || !strings.Contains(out, "</application>") {
		t.Errorf("merged manifest has no plain <application> element:\n%s", out)
	}
	// A main manifest with no <application> at all gets a plain one
	// created, not a namespaced one either.
	bareMain := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
</manifest>`
	out2 := mergeForTest(t, bareMain, lib)
	if strings.Contains(out2, "android:application") {
		t.Errorf("created <application> is namespaced:\n%s", out2)
	}
	if !strings.Contains(out2, "<application") {
		t.Errorf("no <application> element created:\n%s", out2)
	}
}

// TestMergeNonRootNamespacePrefix pins the C-P1-2 fix: a namespace
// declared on a non-root element (xmlns:app on <application>)
// kept its prefix after serialization — the old code built the
// prefix map from the root element's attrs only, so app:foo came
// out as plain foo.
func TestMergeNonRootNamespacePrefix(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application xmlns:app="http://schemas.android.com/apk/res-auto">
        <activity android:name=".LibActivity" app:customAttr="1" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	if !strings.Contains(out, `app:customAttr="1"`) {
		t.Errorf("non-root namespace prefix was lost:\n%s", out)
	}
}

// TestMergeUsesPermissionSdkMaxSdk pins the C-P2-7 fix: the dedup key
// for <uses-permission-sdk-23> / <uses-permission-sdk-m> is the
// permission name AND android:maxSdkVersion. The same permission with
// a different maxSdkVersion applies to a different SDK range, so both
// entries survive; an identical pair still dedups to one.
func TestMergeUsesPermissionSdkMaxSdk(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-permission-sdk-23 android:name="android.permission.CAMERA" android:maxSdkVersion="30" />
    <uses-permission-sdk-m android:name="android.permission.POST_NOTIFICATIONS" android:maxSdkVersion="32" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-permission-sdk-23 android:name="android.permission.CAMERA" android:maxSdkVersion="28" />
    <uses-permission-sdk-23 android:name="android.permission.CAMERA" android:maxSdkVersion="30" />
    <uses-permission-sdk-m android:name="android.permission.POST_NOTIFICATIONS" />
    <uses-permission android:name="android.permission.INTERNET" />
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	// Same permission, different maxSdkVersion: both survive.
	if n := strings.Count(out, `android:name="android.permission.CAMERA"`); n != 2 {
		t.Errorf("expected 2 CAMERA sdk-23 entries (maxSdk 30 + 28), got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, `android:maxSdkVersion="28"`) || !strings.Contains(out, `android:maxSdkVersion="30"`) {
		t.Errorf("a maxSdkVersion value was lost in:\n%s", out)
	}
	// sdk-m: maxSdk 32 in main, uncapped in lib — both survive.
	if n := strings.Count(out, `android:name="android.permission.POST_NOTIFICATIONS"`); n != 2 {
		t.Errorf("expected 2 POST_NOTIFICATIONS sdk-m entries, got %d in:\n%s", n, out)
	}
	// The identical (name + maxSdkVersion 30) pair dedups to one.
	if n := strings.Count(out, `android:maxSdkVersion="30"`); n != 1 {
		t.Errorf("expected exactly one maxSdkVersion=\"30\" entry, got %d in:\n%s", n, out)
	}
	// Plain <uses-permission> dedups by name + maxSdkVersion too
	// (FP2-9): INTERNET has no cap on either side, so it still
	// dedups to one.
	if n := strings.Count(out, `android:name="android.permission.INTERNET"`); n != 1 {
		t.Errorf("expected exactly one INTERNET entry, got %d in:\n%s", n, out)
	}
}

// TestMergeUsesPermissionMaxSdk pins the FP2-9 fix: the dedup key
// for plain <uses-permission> is the permission name AND
// android:maxSdkVersion, like the sdk-23/sdk-m elements (C-P2-7).
// Main caps CAMERA at 28, the library declares it uncapped — both
// entries survive, or the app loses a grant the library expected
// on SDK 29+. An identical (name + cap) pair still dedups to one.
func TestMergeUsesPermissionMaxSdk(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-permission android:name="android.permission.CAMERA" android:maxSdkVersion="28" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-permission android:name="android.permission.CAMERA" />
    <uses-permission android:name="android.permission.CAMERA" android:maxSdkVersion="28" />
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	if n := strings.Count(out, `android:name="android.permission.CAMERA"`); n != 2 {
		t.Errorf("expected 2 CAMERA uses-permission entries (capped 28 + uncapped), got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, `android:maxSdkVersion="28"`) {
		t.Errorf("the capped CAMERA entry lost its maxSdkVersion in:\n%s", out)
	}
	if n := strings.Count(out, `android:maxSdkVersion="28"`); n != 1 {
		t.Errorf("expected exactly one maxSdkVersion=\"28\" entry, got %d in:\n%s", n, out)
	}
}

// TestMergeKeepsUnhandledTopLevelElements pins the FP2-10 fix:
// unhandled top-level library elements used to vanish with only a
// stderr warning. <overlay> (RRO), <attribution>, <uses-split> and
// <key-sets> now survive the merge; a structurally identical
// element still dedups to one.
func TestMergeKeepsUnhandledTopLevelElements(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <overlay android:name="com.example.overlay" android:targetPackage="com.example.app" android:priority="1" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <overlay android:name="com.example.overlay" android:targetPackage="com.example.app" android:priority="1" />
    <overlay android:name="com.example.overlay2" android:targetPackage="com.example.other" android:priority="2" />
    <attribution android:name="com.example.attribution" android:label="Example" />
    <uses-split android:name="com.example.split" />
    <key-sets>
        <key-set android:name="com.example.keys">
            <public-key android:name="key1" android:value="abc" />
        </key-set>
    </key-sets>
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	for _, want := range []string{
		`android:name="com.example.overlay2"`,
		`<attribution android:name="com.example.attribution" android:label="Example" />`,
		`<uses-split android:name="com.example.split" />`,
		`<key-sets>`,
		`android:name="com.example.keys"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("unhandled library element lost from the merged manifest, missing %s in:\n%s", want, out)
		}
	}
	// The overlay identical to the main manifest's dedups to one.
	if n := strings.Count(out, `android:name="com.example.overlay"`); n != 1 {
		t.Errorf("expected exactly one com.example.overlay entry, got %d in:\n%s", n, out)
	}
}

// TestMergeSameNameApplicationChild pins the C-P2-8 fix: when the
// library declares an application child with the same android:name
// as the main manifest but different attributes, the library's extra
// attributes and children are merged in — the old code dropped the
// whole element silently. Attributes the main manifest already sets
// still win.
func TestMergeSameNameApplicationChild(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp">
        <activity android:name="com.example.shared.MainActivity" android:exported="false">
            <intent-filter>
                <action android:name="android.intent.action.MAIN" />
            </intent-filter>
        </activity>
        <service android:name="com.example.shared.LibService" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name="com.example.shared.MainActivity" android:exported="true" android:configChanges="orientation" android:theme="@style/LibTheme">
            <intent-filter>
                <action android:name="android.intent.action.VIEW" />
            </intent-filter>
        </activity>
        <service android:name="com.example.shared.LibService" android:enabled="true" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	// One activity only — the duplicate was merged, not duplicated.
	// (Both manifests use the same fully-qualified name: relative
	// ".Foo" names resolve against each manifest's own package, so
	// they never collide — the bug only bites on identical names.)
	if n := strings.Count(out, `android:name="com.example.shared.MainActivity"`); n != 1 {
		t.Errorf("expected exactly one shared MainActivity, got %d in:\n%s", n, out)
	}
	// Main wins on conflict: exported stays false.
	if !strings.Contains(out, `android:exported="false"`) {
		t.Errorf("main manifest's exported=false was overwritten in:\n%s", out)
	}
	// Library-only attributes survive.
	for _, want := range []string{
		`android:configChanges="orientation"`,
		`android:enabled="true"`,
		`android:name="android.intent.action.VIEW"`,
		`android:name="android.intent.action.MAIN"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing merged attribute/child %s in:\n%s", want, out)
		}
	}
	// A library theme on the merged activity is rewritten like any
	// other library-contributed theme.
	if strings.Contains(out, `@style/LibTheme`) {
		t.Errorf("library theme was not rewritten in:\n%s", out)
	}
	if !strings.Contains(out, `@android:style/Theme.Translucent.NoTitleBar`) {
		t.Errorf("rewritten theme missing in:\n%s", out)
	}
}

// TestGetAttrNamespaceStrict pins the C-P2-9 fix: a namespaced lookup
// must not match an unprefixed attribute. A bare required="false"
// (author forgot the android: prefix) is not android:required —
// reading it as such changed merge decisions (a uses-feature that
// should dedup as required=true was kept as a second entry).
func TestGetAttrNamespaceStrict(t *testing.T) {
	root, err := ParseXML([]byte(`<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-feature android:name="android.hardware.camera" required="false" />
    <uses-feature android:name="android.hardware.microphone" android:required="false" />
</manifest>`))
	if err != nil {
		t.Fatalf("ParseXML: %v", err)
	}
	camera := root.Children[0]
	if got := camera.GetAttr(AndroidNS, "required"); got != "" {
		t.Errorf("unprefixed required must not read as android:required, got %q", got)
	}
	if got := camera.GetAttr("*", "required"); got != "false" {
		t.Errorf("wildcard lookup must still see the bare attribute, got %q", got)
	}
	if got := camera.GetAttr("", "required"); got != "false" {
		t.Errorf("unprefixed lookup must see the bare attribute, got %q", got)
	}
	mic := root.Children[1]
	if got := mic.GetAttr(AndroidNS, "required"); got != "false" {
		t.Errorf("android:required must read as android:required, got %q", got)
	}
	if got := mic.GetAndroidName(); got != "android.hardware.microphone" {
		t.Errorf("GetAndroidName: got %q", got)
	}
	if got := camera.GetAndroidName(); got != "android.hardware.camera" {
		t.Errorf("GetAndroidName: got %q", got)
	}
}

// The merge-level consequence: a library <uses-feature> with a bare
// required="false" dedups against the main manifest's default-true
// entry instead of surviving as a second feature.
func TestMergeUsesFeatureBareRequiredDedups(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-feature android:name="android.hardware.camera" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-feature android:name="android.hardware.camera" required="false" />
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	if n := strings.Count(out, `android:name="android.hardware.camera"`); n != 1 {
		t.Errorf("expected exactly one camera feature (bare required is not android:required), got %d in:\n%s", n, out)
	}
}
