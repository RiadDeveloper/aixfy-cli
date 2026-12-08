package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// `aixfy apk` tests: the pure pieces (slug, manifest, screen
// source, main-dex rules, AAR package reading, class filtering,
// APK assembly) run here without the SDK; the live pipeline is
// verified end-to-end against PropTest and AdMob (see the
// features-round log 02-apk.md).

func TestApkSlug(t *testing.T) {
	cases := map[string]string{
		"com.example.props.proptest-v1.0.aix": "com_dexample_dprops_dproptest_hv1_d0",
		"com.other.proptest-v2.0.aix":         "com_dother_dproptest_hv2_d0",
		"com.riaddeveloper.admob-v1.0.0.aix":  "com_driaddeveloper_dadmob_hv1_d0_d0",
		"com.example.myext.aix":               "com_dexample_dmyext",
		"MyExt-v2.3.aix":                      "myext_hv2_d3",
		"com.example.9lives-v1.0.aix":         "com_dexample_d9lives_hv1_d0",
		"a.aix":                               "a",
		".aix":                                "ext",
	}
	for in, want := range cases {
		if got := apkSlugFromAixName(in); got != want {
			t.Errorf("apkSlugFromAixName(%q) = %q, want %q", in, got, want)
		}
	}
}

// R-29: the old derivation stripped a "-v<digit>" suffix and
// deleted all dots, so these pairs all collided onto one slug
// (one app package, one work dir, one output file). Each pair
// must map to two distinct slugs now — and a literal "_d"/"_h"
// in a name must not masquerade as an encoded dot/hyphen.
func TestApkSlugCollidingPairsStayDistinct(t *testing.T) {
	pairs := [][2]string{
		{"com.example.x", "comexample.x"},
		{"foo-v2.aix", "foo.aix"},
		{"foo-v2.aix", "foo_v2.aix"},
		{"a.b", "a_d_b"},
		{"a-b", "a_h_b"},
		{"com.example.props.proptest-v1.0.aix", "com.other.proptest-v2.0.aix"},
	}
	for _, p := range pairs {
		a, b := apkSlugFromAixName(p[0]), apkSlugFromAixName(p[1])
		if a == b {
			t.Errorf("apkSlugFromAixName(%q) == apkSlugFromAixName(%q) == %q, want distinct slugs", p[0], p[1], a)
		}
	}
}

// The test app's package keeps the extension's dots:
// com.riaddeveloper.devicetools.aix must NOT become the
// mangled com_driaddeveloper_ddevicetools of the old slug
// derivation — dots are legal package separators. Only a dot
// before a digit is encoded ("-v1.0" → "_hv1_d0"), and a name
// whose segment would not start with a letter falls back to
// the encoded slug.
func TestApkPackage(t *testing.T) {
	cases := map[string]string{
		"com.riaddeveloper.devicetools.aix":   "com.riaddeveloper.devicetools",
		"com.example.props.proptest-v1.0.aix": "com.example.props.proptest_hv1_d0",
		"com.riaddeveloper.admob-v1.0.0.aix":  "com.riaddeveloper.admob_hv1_d0_d0",
		"com.example.myext.aix":               "com.example.myext",
		"MyExt-v2.3.aix":                      "myext_hv2_d3",
		"com.example.9lives-v1.0.aix":         "com.example_d9lives_hv1_d0",
		"a.aix":                               "a",
		"9lives.aix":                          "ext9lives",
		".aix":                                "ext",
		"_foo.aix":                            "__foo",
	}
	for in, want := range cases {
		if got := apkPackageFromAixName(in); got != want {
			t.Errorf("apkPackageFromAixName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The same colliding pairs as the slug test must stay distinct
// as packages too.
func TestApkPackageCollidingPairsStayDistinct(t *testing.T) {
	pairs := [][2]string{
		{"com.example.x", "comexample.x"},
		{"foo-v2.aix", "foo.aix"},
		{"foo-v2.aix", "foo_v2.aix"},
		{"a.b", "a_d_b"},
		{"a-b", "a_h_b"},
		{"com.example.props.proptest-v1.0.aix", "com.other.proptest-v2.0.aix"},
	}
	for _, p := range pairs {
		a, b := apkPackageFromAixName(p[0]), apkPackageFromAixName(p[1])
		if a == b {
			t.Errorf("apkPackageFromAixName(%q) == apkPackageFromAixName(%q) == %q, want distinct packages", p[0], p[1], a)
		}
	}
}

// testApkExt builds a synthetic apkExt shaped like AdMob's:
// every fragment repeated per component, a custom permission,
// a feature declared both ways, queries, and a low minSdk.
func testApkExt() *apkExt {
	act := `<activity android:configChanges = "keyboard" android:exported = "false" android:name = "com.google.android.gms.ads.AdActivity" android:theme = "@android:style/Theme.Translucent" />`
	return &apkExt{
		slug:       "admob",
		appPackage: "aixfy.test.admob",
		label:      "AdMobSdk test",
		components: []checkComponent{
			{name: "AdMobSdk", typ: "com.riaddeveloper.admob.AdMobSdk"},
			{name: "AdMobBanner", typ: "com.riaddeveloper.admob.AdMobBanner"},
		},
		minSdk:      21,
		permissions: []string{"android.permission.INTERNET", "aixfy.test.admob.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION"},
		customPermissions: []string{
			"aixfy.test.admob.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION",
		},
		activities: []string{act},
		receivers: []string{
			`<receiver android:exported = "false" android:name = "androidx.work.impl.utils.ForceStopRunnable$BroadcastReceiver" />`,
		},
		providers: []string{
			`<provider android:authorities = "aixfy.test.admob.mobileadsinitprovider" android:exported = "false" android:name = "com.google.android.gms.ads.MobileAdsInitProvider" />`,
		},
		services: []string{
			`<service android:exported = "false" android:name = "androidx.room.MultiInstanceInvalidationService" />`,
		},
		metadata: []string{
			`<meta-data android:name = "com.google.android.gms.ads.APPLICATION_ID" android:value = "ca-app-pub-3940256099942544~3347511713" />`,
		},
		features: []string{
			`<uses-feature android:name="android.hardware.camera" android:required="false" />`,
		},
		queries: []string{
			`<intent><action android:name = "android.intent.action.VIEW" /></intent>`,
		},
	}
}

func TestApkManifest(t *testing.T) {
	ext := testApkExt()
	m := apkManifestForTest(ext)
	checks := []string{
		`package="aixfy.test.admob"`,
		`android:minSdkVersion="21"`,
		`android:targetSdkVersion="36"`,
		`android:name="com.google.appinventor.components.runtime.multidex.MultiDexApplication"`,
		`android:name=".Screen1"`,
		`android.intent.action.MAIN`,
		`android.intent.category.LAUNCHER`,
		`<uses-permission android:name="android.permission.INTERNET" />`,
		`<permission android:name="aixfy.test.admob.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION" android:protectionLevel="signature" />`,
		`<uses-feature android:name="android.hardware.camera" android:required="false" />`,
		`<queries>`,
		`android.support.FILE_PROVIDER_PATHS`,
		`@xml/provider_paths`,
		`@xml/network_security_config`,
		`android:debuggable="true"`,
		// The theme MIT's runtime requires: without an
		// AppCompat theme the AppCompatDelegate throws at
		// setContentView and the app crashes on launch.
		`android:theme="@style/AppTheme"`,
	}
	for _, want := range checks {
		if !strings.Contains(m, want) {
			t.Errorf("manifest missing %q:\n%s", want, m)
		}
	}
	// The AdActivity fragment must appear exactly once, even
	// though every component declares it.
	if n := strings.Count(m, "AdActivity"); n != 1 {
		t.Errorf("manifest holds AdActivity %d times, want 1 (fragments must dedupe across components)", n)
	}
	// No %packageName% placeholder may survive into the manifest.
	if strings.Contains(m, "%packageName%") {
		t.Errorf("manifest still holds a %%packageName%% placeholder")
	}
}

func TestApkThemeAarMissing(t *testing.T) {
	// No AARs at all: all three theme AARs are missing.
	if !apkThemeAarMissing(nil, "androidx.appcompat") {
		t.Errorf("apkThemeAarMissing(nil, appcompat) = false, want true — nothing provides the appcompat resources yet")
	}
	if !apkThemeAarMissing(nil, "androidx.appcompat.resources") {
		t.Errorf("apkThemeAarMissing(nil, appcompat-resources) = false, want true — nothing provides its resources yet")
	}
	if !apkThemeAarMissing(nil, "androidx.core") {
		t.Errorf("apkThemeAarMissing(nil, core) = false, want true — nothing provides the alpha attribute yet")
	}
	// Only unrelated AARs: all three still missing.
	other := []apkAar{{name: "play-services-ads-25.5.0.aar", pkg: "com.google.android.gms.ads"}}
	if !apkThemeAarMissing(other, "androidx.appcompat") {
		t.Errorf("apkThemeAarMissing(other AARs, appcompat) = false, want true — no appcompat AAR among them")
	}
	// An extension AAR with the appcompat package already
	// attached (AdMob's case): its own res/ provides the
	// appcompat theme, so no second copy may be added (aapt2
	// would see the same resources twice) — but
	// appcompat-resources and core are still missing.
	withAppcompat := append(other, apkAar{name: "appcompat-1.6.1.aar", pkg: "androidx.appcompat"})
	if apkThemeAarMissing(withAppcompat, "androidx.appcompat") {
		t.Errorf("apkThemeAarMissing(with appcompat AAR, appcompat) = true, want false — its res/ already provides the theme")
	}
	if !apkThemeAarMissing(withAppcompat, "androidx.appcompat.resources") {
		t.Errorf("apkThemeAarMissing(with appcompat AAR, appcompat-resources) = false, want true — only appcompat is attached, not its resources")
	}
	if !apkThemeAarMissing(withAppcompat, "androidx.core") {
		t.Errorf("apkThemeAarMissing(with appcompat AAR, core) = false, want true — only appcompat is attached, not core")
	}
	// All three attached: nothing missing.
	all := append(withAppcompat,
		apkAar{name: "appcompat-resources-1.6.1.aar", pkg: "androidx.appcompat.resources"},
		apkAar{name: "core-1.9.0.aar", pkg: "androidx.core"})
	for _, pkg := range []string{"androidx.appcompat", "androidx.appcompat.resources", "androidx.core"} {
		if apkThemeAarMissing(all, pkg) {
			t.Errorf("apkThemeAarMissing(all attached, %s) = true, want false — all three theme AARs are already there", pkg)
		}
	}
}

func TestApkManifestLegacyReceiver(t *testing.T) {
	ext := testApkExt()
	ext.receivers = []string{"legacy:com.example.MyReceiver,android.intent.action.BOOT_COMPLETED"}
	m := apkManifestForTest(ext)
	if !strings.Contains(m, `<receiver android:name="com.example.MyReceiver" android:exported="true">`) {
		t.Errorf("legacy receiver not rendered as a <receiver>:\n%s", m)
	}
	if !strings.Contains(m, `<action android:name="android.intent.action.BOOT_COMPLETED" />`) {
		t.Errorf("legacy receiver action missing:\n%s", m)
	}
}

func TestApkManifestMinSdkFloor(t *testing.T) {
	// An extension declaring minSdk 7 gets the 21 floor (see
	// apkMinSdkFloor); readApkExt applies it, but the manifest
	// must also render whatever minSdk it is given.
	ext := testApkExt()
	ext.minSdk = 7
	if !strings.Contains(apkManifestForTest(ext), `android:minSdkVersion="7"`) {
		t.Errorf("manifest must render the minSdk it is given (the floor lives in readApkExt)")
	}
}

func TestApkScreenSource(t *testing.T) {
	ext := testApkExt()
	src := apkScreenSource(ext)
	for _, want := range []string{
		"package aixfy.test.admob;",
		"public class Screen1 extends Form",
		"protected void $define()",
		`Class.forName("com.riaddeveloper.admob.AdMobSdk")`,
		`Class.forName("com.riaddeveloper.admob.AdMobBanner")`,
		"loaded OK",
		"FAILED",
		"new Label(this)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("screen source missing %q:\n%s", want, src)
		}
	}
	// A component name with a quote must not break the Java.
	ext.components = []checkComponent{{name: `We"ird`, typ: "com.example.Weird"}}
	src = apkScreenSource(ext)
	if strings.Contains(src, `We"ird (`) {
		t.Errorf("screen source holds an unescaped quote:\n%s", src)
	}
	if !strings.Contains(src, `We\"ird (`) {
		t.Errorf("screen source must escape the quote in the component name:\n%s", src)
	}
}

func TestApkMainDexRules(t *testing.T) {
	ext := testApkExt()
	rules := apkMainDexRules(ext)
	for _, want := range []string{
		"-keep class com.google.appinventor.components.runtime.*",
		"-keep class kawa.**.*",
		"-keep class androidx.appcompat.**.*",
		"-keep class aixfy.test.admob.Screen1",
		"-keep class com.riaddeveloper.admob.AdMobSdk",
		"-keep class com.riaddeveloper.admob.AdMobBanner",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("main-dex rules missing %q:\n%s", want, rules)
		}
	}
}

func TestApkFeatureNameAndRequired(t *testing.T) {
	if got := apkFeatureName(`<uses-feature android:name="android.hardware.camera" android:required="false" />`); got != "android.hardware.camera" {
		t.Errorf("apkFeatureName = %q", got)
	}
	if apkFeatureRequired(`<uses-feature android:name="x" android:required="false" />`) {
		t.Errorf("required=false must report false")
	}
	if !apkFeatureRequired(`<uses-feature android:name="x" />`) {
		t.Errorf("absent required must count as true")
	}
	if !apkFeatureRequired(`<uses-feature android:name="x" android:required="true" />`) {
		t.Errorf("required=true must report true")
	}
}

func TestFindBuildToolsBinary(t *testing.T) {
	dir := t.TempDir()
	// Isolate HOME: the build-tools lookup also probes aixfy's
	// bundled-SDK location under the real home
	// (~/workspace/tools/android-sdk), so without this the
	// "missing apksigner" case below would find the real one.
	t.Setenv("HOME", dir)
	// Isolate PATH the same way: some machines (e.g. a Debian
	// android-sdk install) carry aapt2/apksigner/zipalign on
	// PATH, and the "missing tool" case must not find those.
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	sdk := filepath.Join(dir, "sdk")
	for _, v := range []string{"35.0.0", "36.0.0"} {
		if err := os.MkdirAll(filepath.Join(sdk, "build-tools", v), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sdk, "build-tools", v, "aapt2"), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Only 35.0.0 holds zipalign: the highest version WITH the
	// tool wins, not the highest version dir.
	if err := os.WriteFile(filepath.Join(sdk, "build-tools", "35.0.0", "zipalign"), []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, err := findBuildToolsBinary(fs, "aapt2", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, filepath.Join("build-tools", "36.0.0", "aapt2")) {
		t.Errorf("aapt2 resolved to %q, want the 36.0.0 one", got)
	}
	got, err = findBuildToolsBinary(fs, "zipalign", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, filepath.Join("build-tools", "35.0.0", "zipalign")) {
		t.Errorf("zipalign resolved to %q, want the 35.0.0 one (36.0.0 has none)", got)
	}
	// Missing tool: loud, naming the tool and how to install it.
	_, err = findBuildToolsBinary(fs, "apksigner", "linux")
	if err == nil {
		t.Errorf("missing apksigner must fail")
	} else if !strings.Contains(err.Error(), "apksigner") || !strings.Contains(err.Error(), "sdkmanager") {
		t.Errorf("missing-tool error must name the tool and the install: %v", err)
	}
}

func TestApkAarPackage(t *testing.T) {
	dir := t.TempDir()
	// Text manifest, like every real AAR ships.
	aar := filepath.Join(dir, "core-1.10.1.aar")
	writeTestZip(t, aar, map[string]string{
		"AndroidManifest.xml": `<?xml version="1.0" encoding="utf-8"?><manifest xmlns:android="http://schemas.android.com/apk/res/android" package="androidx.core" />`,
		"classes.jar":         "x",
	})
	pkg, err := apkAarPackage(aar)
	if err != nil {
		t.Fatal(err)
	}
	if pkg != "androidx.core" {
		t.Errorf("package = %q, want androidx.core", pkg)
	}
	// No manifest: loud, like MIT.
	bad := filepath.Join(dir, "nomanifest.aar")
	writeTestZip(t, bad, map[string]string{"classes.jar": "x"})
	if _, err := apkAarPackage(bad); err == nil || !strings.Contains(err.Error(), "no AndroidManifest.xml") {
		t.Errorf("manifest-less AAR must fail naming the manifest: %v", err)
	}
	// Binary manifest: loud, never guessed.
	bin := filepath.Join(dir, "binary.aar")
	f, err := os.Create(bin)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("AndroidManifest.xml")
	_, _ = w.Write([]byte{0x03, 0x00, 0x08, 0x00, 0x00})
	_ = zw.Close()
	_ = f.Close()
	if _, err := apkAarPackage(bin); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Errorf("binary manifest must fail naming it: %v", err)
	}
}

// R-07: the provided-classes set must include the extension's
// plain-jar libraries, not just the runtime/support jars —
// otherwise an AAR embedding the same classes as a shipped
// plain jar (gson in files/) is dexed twice and D8 fails on
// the duplicate.
func TestApkDexProvidedClassesIncludesPlainJars(t *testing.T) {
	dir := t.TempDir()
	writeJar := func(name string, entries map[string][]byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, buildJarBytes(t, entries), 0644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	class := func() []byte { return []byte{0xCA, 0xFE, 0xBA, 0xBE} }
	tools := &apkTools{
		runtimeJar:  writeJar("runtime.jar", map[string][]byte{"com/example/Runtime.class": class()}),
		kawaJar:     writeJar("kawa.jar", map[string][]byte{}),
		supportJars: []string{writeJar("support.jar", map[string][]byte{"androidx/core/Core.class": class()})},
	}
	extRT := writeJar("AndroidRuntime.jar", map[string][]byte{"com/example/check/Ext.class": class()})
	plainJar := writeJar("gson.jar", map[string][]byte{
		"com/google/gson/Gson.class":        class(),
		"com/google/gson/JsonElement.class": class(),
	})
	provided, err := apkDexProvidedClasses(tools, extRT, []string{plainJar})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"com.example.Runtime", "androidx.core.Core", "com.example.check.Ext",
		"com.google.gson.Gson", "com.google.gson.JsonElement",
	} {
		if !provided[want] {
			t.Errorf("provided is missing %q: %v", want, provided)
		}
	}
	// The plain-jar class must now be filtered out of an AAR's
	// classes.jar, while the AAR-only class survives.
	aarJar := filepath.Join(dir, "aar-classes.jar")
	if err := os.WriteFile(aarJar, buildJarBytes(t, map[string][]byte{
		"com/google/gson/Gson.class": class(),
		"com/example/aar/Only.class": class(),
	}), 0644); err != nil {
		t.Fatal(err)
	}
	_, kept, dropped, err := apkFilterClassesJar(aarJar, provided, filepath.Join(dir, "filtered.jar"))
	if err != nil {
		t.Fatal(err)
	}
	if kept != 1 || dropped != 1 {
		t.Errorf("filter kept=%d dropped=%d, want 1/1 (the gson dup filtered, the AAR-only class kept)", kept, dropped)
	}
}

func TestApkPlainJarPaths(t *testing.T) {
	ext := &apkExt{
		pkgDir:    "com.example.dup",
		libraries: []string{"gson-2.10.1.jar", "core-1.0.aar", "other.JAR", "notes.txt"},
	}
	got := apkPlainJarPaths(filepath.Join("ext"), ext)
	want := []string{
		filepath.Join("ext", "com.example.dup", "files", "gson-2.10.1.jar"),
		filepath.Join("ext", "com.example.dup", "files", "other.JAR"),
	}
	if len(got) != len(want) {
		t.Fatalf("apkPlainJarPaths = %v, want %v (only the .jar libraries, under files/)", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("apkPlainJarPaths = %v, want %v", got, want)
		}
	}
}

func TestApkFilterClassesJar(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "in.jar")
	writeTestZip(t, jar, map[string]string{
		"com/example/Keep.class":        "k",
		"com/example/Dup.class":         "d",
		"META-INF/services/x":           "s",
		"com/example/nested/Deep.class": "n",
	})
	provided := map[string]bool{"com.example.Dup": true}
	out, kept, dropped, err := apkFilterClassesJar(jar, provided, filepath.Join(dir, "out.jar"))
	if err != nil {
		t.Fatal(err)
	}
	if kept != 2 || dropped != 1 {
		t.Errorf("filter kept=%d dropped=%d, want 2/1", kept, dropped)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	names, err := jarBytesClassNames(data)
	if err != nil {
		t.Fatal(err)
	}
	if !names["com.example.Keep"] || !names["com.example.nested.Deep"] || names["com.example.Dup"] {
		t.Errorf("filtered jar classes = %v", names)
	}
	// Non-class entries survive the filter.
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	found := false
	for _, f := range zr.File {
		if f.Name == "META-INF/services/x" {
			found = true
		}
	}
	if !found {
		t.Errorf("filtered jar lost its META-INF/services entry")
	}
}

func TestApkAssemble(t *testing.T) {
	dir := t.TempDir()
	// A fake linked package: manifest + one resource.
	linked := filepath.Join(dir, "app.ap_")
	writeTestZip(t, linked, map[string]string{
		"AndroidManifest.xml": "manifest",
		"res/layout/x.xml":    "layout",
	})
	dexDir := filepath.Join(dir, "dex")
	if err := os.MkdirAll(dexDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dexDir, "classes.dex"), []byte("dex1"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dexDir, "classes2.dex"), []byte("dex2"), 0644); err != nil {
		t.Fatal(err)
	}
	soPath := filepath.Join(dir, "libfoo.so")
	if err := os.WriteFile(soPath, []byte("so-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := testApkExt()
	ext.nativeLibs = []apkNativeLib{{abi: "arm64-v8a", name: "libfoo.so", zipPath: "x"}}
	// Assemble reads the .so through extDir = <dexDir>/../ext,
	// so stage it where the path points.
	extDir := filepath.Join(dir, "ext")
	if err := os.MkdirAll(filepath.Join(extDir, "x"), 0755); err != nil {
		t.Fatal(err)
	}
	// The native lib path is extDir + zipPath; point zipPath at
	// the staged file instead.
	ext.nativeLibs[0].zipPath = "libfoo.so"
	if err := os.WriteFile(filepath.Join(extDir, "libfoo.so"), []byte("so-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out.apk")
	if err := assembleApk(linked, dexDir, ext, nil, out); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	entries := make(map[string]*zip.File)
	for _, f := range zr.File {
		entries[f.Name] = f
	}
	for _, want := range []string{"AndroidManifest.xml", "res/layout/x.xml", "classes.dex", "classes2.dex", "lib/arm64-v8a/libfoo.so"} {
		if entries[want] == nil {
			t.Errorf("assembled APK missing %q (has %v)", want, keysOf(entries))
		}
	}
	if entries["lib/arm64-v8a/libfoo.so"] != nil && entries["lib/arm64-v8a/libfoo.so"].Method != zip.Store {
		t.Errorf("native lib must be STORED, got method %d", entries["lib/arm64-v8a/libfoo.so"].Method)
	}
}

func keysOf(m map[string]*zip.File) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// writeTestZip writes a zip with the given text entries.
func writeTestZip(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestLocateApkToolsMissingSDK is the negative test: with the
// SDK pointed at an empty directory and no build-tools on PATH,
// locating the tools fails loudly naming aapt2 (the first
// build-tools binary needed) and how to install it — never a
// fake success.
func TestLocateApkToolsMissingSDK(t *testing.T) {
	dir := t.TempDir()
	// Isolate HOME: the build-tools lookup also probes aixfy's
	// bundled-SDK location under the real home
	// (~/workspace/tools/android-sdk), so without this the
	// locator would find the real aapt2 and succeed.
	t.Setenv("HOME", dir)
	emptySDK := filepath.Join(dir, "sdk")
	if err := os.MkdirAll(emptySDK, 0755); err != nil {
		t.Fatal(err)
	}
	// A fake JDK (existence-checked only) and a minimal tool
	// tree, so the failure lands on the build-tools, not the JDK.
	// The tools carry the names the locator stats (java.exe on
	// Windows).
	jdk := filepath.Join(dir, "jdk")
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"java", "javac", "keytool"} {
		if err := os.WriteFile(filepath.Join(jdk, "bin", exeNameFor(name)), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	// Tool tree: platform/android-36/android.jar marks it, plus
	// every runtime jar the locator checks.
	for _, rel := range append([]string{
		"platform/android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"runtime/kawa-1.11-modified.jar",
		"optimizers/r8/d8.jar",
	}, apkSupportJarPaths()...) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", jdk)
	t.Setenv("ANDROID_HOME", emptySDK)
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	_, err = locateApkTools(fs, lib)
	if err == nil {
		t.Fatalf("locateApkTools with no build-tools must fail")
	}
	if !strings.Contains(err.Error(), "aapt2") || !strings.Contains(err.Error(), "sdkmanager") {
		t.Errorf("missing-SDK error must name aapt2 and the install: %v", err)
	}
}

func apkSupportJarPaths() []string {
	out := make([]string, 0, len(apkSupportJars))
	for _, name := range apkSupportJars {
		out = append(out, "runtime/"+name)
	}
	return out
}

// The R-class check: a referenced R class the dex does not
// define kills the app on launch, so the check must catch
// every R shape and never flag the framework's own android.R
// (which resolves against the device, not the dex).

func TestIsApkRClass(t *testing.T) {
	cases := map[string]bool{
		"com.example.R":               true,
		"androidx.startup.R$string":   true,
		"androidx.appcompat.R$layout": true,
		"com.google.android.gms.R$id": true,
		"android.R":                   false,
		"android.R$drawable":          false,
		"com.example.Foo":             false,
		"com.example.RFoo":            false,
		"androidx.work.impl.Worker":   false,
	}
	for name, want := range cases {
		if got := isApkRClass(name); got != want {
			t.Errorf("isApkRClass(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestMissingRClasses(t *testing.T) {
	defined := map[string]bool{
		"com.example.Foo":             true,
		"androidx.appcompat.R$layout": true,
	}
	referenced := map[string]bool{
		"com.example.Foo":                    true,
		"androidx.appcompat.R$layout":        true,
		"androidx.startup.R$string":          true,
		"androidx.appcompat.R$drawable":      true,
		"android.R$drawable":                 true, // framework — never missing
		"androidx.work.impl.WorkManagerImpl": true, // not an R class
	}
	got := missingRClasses(defined, referenced)
	want := []string{"androidx.appcompat.R$drawable", "androidx.startup.R$string"}
	if len(got) != len(want) {
		t.Fatalf("missingRClasses = %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("missingRClasses = %v, want %v", got, want)
		}
	}
}

func TestMissingRClasses_NoneMissing(t *testing.T) {
	defined := map[string]bool{"androidx.startup.R$string": true}
	referenced := map[string]bool{"androidx.startup.R$string": true, "android.R$drawable": true}
	if got := missingRClasses(defined, referenced); len(got) != 0 {
		t.Fatalf("missingRClasses = %v, want none", got)
	}
}

func TestApkLinkArgs_IncludesJavaGen(t *testing.T) {
	tools := &apkTools{androidJar: "/sdk/platform/android-36/android.jar"}
	args := apkLinkArgs(tools, "/w/AndroidManifest.xml", []string{"/w/res1.zip"}, "/w/assets", "/w/app.ap_", "/w/gen", "/w/symbols/R.txt")
	// --java <genDir> must be present, so the link writes the
	// app's R.java; --output-text-symbols <symbolsFile> must
	// be present, so the link writes the app's R.txt, which
	// the library R classes resolve their values from.
	foundJava, foundSymbols := false, false
	for i, a := range args {
		if a == "--java" && i+1 < len(args) && args[i+1] == "/w/gen" {
			foundJava = true
		}
		if a == "--output-text-symbols" && i+1 < len(args) && args[i+1] == "/w/symbols/R.txt" {
			foundSymbols = true
		}
	}
	if !foundJava {
		t.Fatalf("apkLinkArgs = %v, want --java /w/gen", args)
	}
	if !foundSymbols {
		t.Fatalf("apkLinkArgs = %v, want --output-text-symbols /w/symbols/R.txt", args)
	}
	if args[0] != "link" || args[1] != "-o" {
		t.Fatalf("apkLinkArgs = %v, want link -o first", args)
	}
}

func TestCollectRJavaFiles(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{
		"androidx/appcompat/R.java",
		"androidx/startup/R.java",
		"aixfy/test/admob/R.java",
		"androidx/appcompat/notes.txt",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x;"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := collectRJavaFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(dir, "aixfy/test/admob/R.java"),
		filepath.Join(dir, "androidx/appcompat/R.java"),
		filepath.Join(dir, "androidx/startup/R.java"),
	}
	if len(got) != len(want) {
		t.Fatalf("collectRJavaFiles = %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("collectRJavaFiles = %v, want %v (sorted)", got, want)
		}
	}
}

func TestCompileApkRClasses_NoRJavaFails(t *testing.T) {
	// An empty gen dir means the link wrote no R.java: the
	// build must fail loudly instead of shipping an APK whose
	// code reads resources through missing R fields. No javac
	// is needed — the failure happens before any compile.
	if err := compileApkRClasses(&apkTools{}, t.TempDir(), t.TempDir(), nil); err == nil {
		t.Fatal("compileApkRClasses accepted an empty gen dir")
	} else if !strings.Contains(err.Error(), "R.java") {
		t.Errorf("empty-gen-dir error must name R.java: %v", err)
	}
}

// The library R generation: one R.java per AAR package,
// values resolved from the app's R.txt (the final merged
// IDs), fields non-final so the library code reads them
// with sget at runtime.

func TestParseApkRTxt(t *testing.T) {
	data := []byte(`# comment
int drawable abc_foo 0x7f080000
int string app_name 0x7f0e0001
int[] styleable AppCompatTheme { 0x7f030000, 0x7f030001 }
int styleable AppCompatTheme_windowActionBar 0
int styleable AppCompatTheme_windowNoTitle 1
int[] styleable EmptyStyleable { }
`)
	symbols, err := parseApkRTxt(data, "R.txt")
	if err != nil {
		t.Fatal(err)
	}
	if len(symbols) != 6 {
		t.Fatalf("symbols = %d, want 6", len(symbols))
	}
	if symbols[0] != (apkRTxtSymbol{typ: "drawable", name: "abc_foo", value: "0x7f080000"}) {
		t.Errorf("symbols[0] = %+v", symbols[0])
	}
	if !symbols[2].array || symbols[2].typ != "styleable" || symbols[2].name != "AppCompatTheme" || symbols[2].value != "{ 0x7f030000, 0x7f030001 }" {
		t.Errorf("symbols[2] = %+v, want the styleable array", symbols[2])
	}
	if symbols[3].typ != "styleable" || symbols[3].name != "AppCompatTheme_windowActionBar" || symbols[3].value != "0" {
		t.Errorf("symbols[3] = %+v, want the styleable index", symbols[3])
	}
	// An empty styleable array is valid R.txt (a styleable
	// with no attributes) and must parse.
	if !symbols[5].array || symbols[5].name != "EmptyStyleable" || symbols[5].value != "{ }" {
		t.Errorf("symbols[5] = %+v, want the empty styleable array", symbols[5])
	}
}

func TestParseApkRTxt_BadLineFails(t *testing.T) {
	for _, bad := range []string{
		"float drawable abc_foo 0x7f080000\n",
		"int drawable abc-foo 0x7f080000\n",
		"int drawable abc_foo not-a-value\n",
		"int[] drawable abc_foo { 0x7f080000 }\n",
		"int[] styleable Foo { not-a-value }\n",
	} {
		if _, err := parseApkRTxt([]byte(bad), "R.txt"); err == nil {
			t.Errorf("parseApkRTxt accepted %q", bad)
		}
	}
}

func TestGenerateApkLibraryRClasses(t *testing.T) {
	dir := t.TempDir()
	// The app's R.txt: final merged IDs from the link.
	appRTxt := filepath.Join(dir, "R.txt")
	if err := os.WriteFile(appRTxt, []byte(`int drawable abc_foo 0x7f080000
int string app_name 0x7f0e0001
int[] styleable AppCompatTheme { 0x7f030000, 0x7f030001 }
int styleable AppCompatTheme_windowActionBar 0
int styleable AppCompatTheme_windowNoTitle 1
`), 0644); err != nil {
		t.Fatal(err)
	}
	// One AAR's exploded dir: its R.txt holds placeholder
	// values (0x0) — the generated R.java must carry the
	// app's final values instead.
	aarDir := filepath.Join(dir, "aars", "appcompat-1.6.1")
	if err := os.MkdirAll(aarDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aarDir, "AndroidManifest.xml"), []byte(`<manifest package="androidx.appcompat"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aarDir, "R.txt"), []byte(`int drawable abc_foo 0x0
int[] styleable AppCompatTheme { 0x1010196, 0x101011c }
int styleable AppCompatTheme_windowActionBar 0
`), 0644); err != nil {
		t.Fatal(err)
	}
	aars := []apkAar{{name: "appcompat-1.6.1.aar", pkg: "androidx.appcompat", dir: aarDir}}
	genDir := filepath.Join(dir, "gen")
	if err := generateApkLibraryRClasses(aars, "aixfy.test.admob", appRTxt, genDir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(genDir, "androidx/appcompat/R.java"))
	if err != nil {
		t.Fatal(err)
	}
	want := `/* AUTO-GENERATED FILE. DO NOT MODIFY.
 *
 * This class was automatically generated by aixfy apk
 * from the AAR's R.txt and the app's R.txt (the final
 * merged resource IDs from the aapt2 link), mirroring
 * MIT's AARLibraries.writeRClasses. It should not be
 * modified by hand.
 */

package androidx.appcompat;

public final class R {
  public static final class drawable {
    public static int abc_foo = 0x7f080000;
  }
  public static final class styleable {
    public static int[] AppCompatTheme = { 0x7f030000, 0x7f030001 };
    public static int AppCompatTheme_windowActionBar = 0;
  }
}
`
	if string(got) != want {
		t.Fatalf("R.java =\n%s\nwant:\n%s", got, want)
	}
}

func TestGenerateApkLibraryRClasses_SkipsMissingSymbol(t *testing.T) {
	dir := t.TempDir()
	appRTxt := filepath.Join(dir, "R.txt")
	if err := os.WriteFile(appRTxt, []byte("int string app_name 0x7f0e0001\nint drawable abc_foo 0x7f080000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aarDir := filepath.Join(dir, "aars", "appcompat-1.6.1")
	if err := os.MkdirAll(aarDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aarDir, "AndroidManifest.xml"), []byte(`<manifest package="androidx.appcompat"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	// The AAR declares one resource the merged app table does
	// not have (a dead entry from its own merged R.txt) and
	// one it does: the missing one is skipped with a warning,
	// the present one is written with the app's final value.
	// The R-field check in verifyApk is the backstop that
	// fails the build if a skipped symbol IS read by code.
	if err := os.WriteFile(filepath.Join(aarDir, "R.txt"), []byte("int drawable abc_gone 0x0\nint drawable abc_foo 0x0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aars := []apkAar{{name: "appcompat-1.6.1.aar", pkg: "androidx.appcompat", dir: aarDir}}
	genDir := filepath.Join(dir, "gen")
	if err := generateApkLibraryRClasses(aars, "aixfy.test.admob", appRTxt, genDir); err != nil {
		t.Fatalf("generateApkLibraryRClasses must skip an unresolvable symbol, not fail: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(genDir, "androidx/appcompat/R.java"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "abc_gone") {
		t.Errorf("R.java must not contain the skipped symbol abc_gone:\n%s", got)
	}
	if !strings.Contains(string(got), "public static int abc_foo = 0x7f080000;") {
		t.Errorf("R.java must carry abc_foo with the app's final value:\n%s", got)
	}
}

func TestMissingRFields(t *testing.T) {
	defined := map[string]map[string]bool{
		"androidx.appcompat.R$drawable": {"abc_foo": true},
		"com.example.Foo":               {"count": true},
	}
	referenced := map[string]map[string]bool{
		"androidx.appcompat.R$drawable": {"abc_foo": true, "abc_missing": true},
		"androidx.startup.R$string":     {"androidx_startup": true},
		"com.example.Foo":               {"count": true, "other": true},
		"android.R$drawable":            {"ic_dialog": true}, // framework — never missing
	}
	got := missingRFields(defined, referenced)
	want := []string{"androidx.appcompat.R$drawable.abc_missing", "androidx.startup.R$string.androidx_startup"}
	if len(got) != len(want) {
		t.Fatalf("missingRFields = %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("missingRFields = %v, want %v", got, want)
		}
	}
}

func TestApkRPackage(t *testing.T) {
	cases := map[string]string{
		"com.example.R":               "com.example",
		"androidx.appcompat.R$layout": "androidx.appcompat",
		"com.example.Foo":             "",
		"android.R$drawable":          "android",
	}
	for name, want := range cases {
		if got := apkRPackage(name); got != want {
			t.Errorf("apkRPackage(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestApkSupportAars(t *testing.T) {
	// The three MIT support AARs whose resources the runtime
	// jars' code reads (see apkSupportAars): exact coords and
	// packages, so a typo in either fails the test instead of
	// the apk build.
	want := map[string]string{
		"androidx.appcompat:appcompat:1.0.0":                 "androidx.appcompat",
		"androidx.constraintlayout:constraintlayout:1.1.3":   "androidx.constraintlayout.widget",
		"androidx.coordinatorlayout:coordinatorlayout:1.0.0": "androidx.coordinatorlayout",
	}
	if len(apkSupportAars) != len(want) {
		t.Fatalf("apkSupportAars = %d entries, want %d", len(apkSupportAars), len(want))
	}
	for _, sup := range apkSupportAars {
		pkg, ok := want[sup.coord]
		if !ok {
			t.Errorf("unexpected support AAR %q", sup.coord)
			continue
		}
		if sup.pkg != pkg {
			t.Errorf("support AAR %q has package %q, want %q", sup.coord, sup.pkg, pkg)
		}
	}
}

func TestApkDeclaredRSymbols(t *testing.T) {
	dir := t.TempDir()
	appRTxt := filepath.Join(dir, "R.txt")
	if err := os.WriteFile(appRTxt, []byte("int drawable abc_foo 0x7f080000\nint string app_name 0x7f0e0001\nint[] styleable AppCompatTheme { 0x7f030000 }\nint styleable AppCompatTheme_windowActionBar 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aarDir := filepath.Join(dir, "aars", "appcompat-1.0.0")
	if err := os.MkdirAll(aarDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aarDir, "AndroidManifest.xml"), []byte(`<manifest package="androidx.appcompat"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	// The AAR declares one symbol the merged app has (abc_foo),
	// one it does not (abc_gone — a dead entry from the AAR's
	// own merged R.txt), and the styleable pair.
	if err := os.WriteFile(filepath.Join(aarDir, "R.txt"), []byte("int drawable abc_foo 0x0\nint drawable abc_gone 0x0\nint[] styleable AppCompatTheme { 0x1010196 }\nint styleable AppCompatTheme_windowActionBar 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// An AAR with no R.txt declares nothing.
	bareDir := filepath.Join(dir, "aars", "bare-1.0.0")
	if err := os.MkdirAll(bareDir, 0755); err != nil {
		t.Fatal(err)
	}
	aars := []apkAar{
		{name: "appcompat-1.0.0.aar", pkg: "androidx.appcompat", dir: aarDir},
		{name: "bare-1.0.0.aar", pkg: "com.example.bare", dir: bareDir},
	}
	decl, err := apkDeclaredRSymbols(aars, "aixfy.test.admob", appRTxt)
	if err != nil {
		t.Fatal(err)
	}
	// A (type, name) is declared when ANY R.txt lists it —
	// the app's or an AAR's — even when the merged app does
	// not have it (abc_gone is declared, just unresolvable).
	for _, key := range []string{"drawable\x00abc_foo", "drawable\x00abc_gone", "string\x00app_name", "styleable\x00AppCompatTheme_windowActionBar"} {
		if !decl.symbols[key] {
			t.Errorf("symbols[%q] = false, want true", key)
		}
	}
	if decl.symbols["drawable\x00abc_missing"] {
		t.Errorf("symbols[drawable abc_missing] = true, want false")
	}
	// Per-package types come from each package's own R.txt:
	// appcompat declares drawable + styleable, the app
	// package declares all three types in its merged table,
	// the bare AAR declares none.
	if !decl.declaresClass("androidx.appcompat", "drawable") || !decl.declaresClass("androidx.appcompat", "styleable") {
		t.Errorf("declaresClass(androidx.appcompat, drawable/styleable) = false, want true")
	}
	if decl.declaresClass("androidx.appcompat", "string") {
		t.Errorf("declaresClass(androidx.appcompat, string) = true, want false")
	}
	if !decl.declaresClass("aixfy.test.admob", "string") || !decl.declaresClass("aixfy.test.admob", "drawable") {
		t.Errorf("declaresClass(app package, string/drawable) = false, want true")
	}
	if decl.declaresClass("com.example.bare", "drawable") {
		t.Errorf("declaresClass(bare AAR, drawable) = true, want false")
	}
	// The bare R class: generatable when the package declares
	// any symbol at all.
	if !decl.declaresClass("androidx.appcompat", "") || decl.declaresClass("com.example.bare", "") {
		t.Errorf("declaresClass(pkg, \"\") wrong for appcompat/bare")
	}
}

func TestPartitionMissingRClasses(t *testing.T) {
	decl := &apkRDeclarations{
		symbols: map[string]bool{"drawable\x00abc_foo": true},
		typesByPackage: map[string]map[string]bool{
			"androidx.appcompat":               {"drawable": true, "styleable": true},
			"aixfy.test.admob":                 {"drawable": true, "string": true},
			"androidx.constraintlayout.widget": {"styleable": true},
		},
	}
	missing := []string{
		"androidx.appcompat.R$drawable",                // declared type -> fail
		"androidx.appcompat.R$string",                  // type not declared for this package -> warn
		"androidx.constraintlayout.widget.R$styleable", // declared (support AAR) -> fail
		"com.example.bare.R$drawable",                  // no R.txt at all -> warn
		"aixfy.test.admob.R",                           // bare R, app declares types -> fail
		"com.example.bare.R",                           // bare R, nothing declared -> warn
	}
	failed, warned := partitionMissingRClasses(missing, decl)
	if len(failed) != 3 || len(warned) != 3 {
		t.Fatalf("partition = failed %v, warned %v", failed, warned)
	}
	for _, w := range []string{"androidx.appcompat.R$drawable", "androidx.constraintlayout.widget.R$styleable", "aixfy.test.admob.R"} {
		found := false
		for _, x := range failed {
			if x == w {
				found = true
			}
		}
		if !found {
			t.Errorf("failed = %v, want %q in it", failed, w)
		}
	}
	for _, w := range []string{"androidx.appcompat.R$string", "com.example.bare.R$drawable", "com.example.bare.R"} {
		found := false
		for _, x := range warned {
			if x == w {
				found = true
			}
		}
		if !found {
			t.Errorf("warned = %v, want %q in it", warned, w)
		}
	}
}

func TestPartitionMissingRFields(t *testing.T) {
	decl := &apkRDeclarations{
		symbols: map[string]bool{
			"drawable\x00abc_foo":                         true,
			"styleable\x00AppCompatTheme_windowActionBar": true,
		},
		typesByPackage: map[string]map[string]bool{},
	}
	missing := []string{
		"androidx.appcompat.R$drawable.abc_foo",                                // declared -> fail
		"androidx.appcompat.R$drawable.abc_gone",                               // declared nowhere -> warn
		"androidx.appcompat.R$styleable.AppCompatTheme_windowActionBar",        // declared -> fail
		"androidx.constraintlayout.widget.R$styleable.ConstraintLayout_Layout", // declared nowhere -> warn
	}
	failed, warned := partitionMissingRFields(missing, decl)
	if len(failed) != 2 || len(warned) != 2 {
		t.Fatalf("partition = failed %v, warned %v", failed, warned)
	}
	for _, w := range []string{"androidx.appcompat.R$drawable.abc_foo", "androidx.appcompat.R$styleable.AppCompatTheme_windowActionBar"} {
		found := false
		for _, x := range failed {
			if x == w {
				found = true
			}
		}
		if !found {
			t.Errorf("failed = %v, want %q in it", failed, w)
		}
	}
}

func TestGenerateApkLibraryRClasses_AggregatesSamePackage(t *testing.T) {
	// Two AARs of one package (the support appcompat 1.0.0 and
	// the theme appcompat 1.6.1): their symbols aggregate into
	// one R.java, each resolved from the app's R.txt. A symbol
	// only the old AAR declares (the _dark drawable MIT's
	// support AAR still ships) lands in the same class as the
	// new AAR's symbols.
	dir := t.TempDir()
	appRTxt := filepath.Join(dir, "R.txt")
	if err := os.WriteFile(appRTxt, []byte("int drawable abc_foo 0x7f080000\nint drawable abc_text_select_handle_left_mtrl_dark 0x7f080001\n"), 0644); err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(dir, "aars", "appcompat-1.0.0")
	if err := os.MkdirAll(oldDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "AndroidManifest.xml"), []byte(`<manifest package="androidx.appcompat"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "R.txt"), []byte("int drawable abc_text_select_handle_left_mtrl_dark 0x0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	newDir := filepath.Join(dir, "aars", "appcompat-1.6.1")
	if err := os.MkdirAll(newDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "AndroidManifest.xml"), []byte(`<manifest package="androidx.appcompat"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "R.txt"), []byte("int drawable abc_foo 0x0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aars := []apkAar{
		{name: "appcompat-1.0.0.aar", pkg: "androidx.appcompat", dir: oldDir},
		{name: "appcompat-1.6.1.aar", pkg: "androidx.appcompat", dir: newDir},
	}
	genDir := filepath.Join(dir, "gen")
	if err := generateApkLibraryRClasses(aars, "aixfy.test.admob", appRTxt, genDir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(genDir, "androidx/appcompat/R.java"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "public static int abc_foo = 0x7f080000;") {
		t.Errorf("R.java must carry abc_foo with the app's final value:\n%s", got)
	}
	if !strings.Contains(string(got), "public static int abc_text_select_handle_left_mtrl_dark = 0x7f080001;") {
		t.Errorf("R.java must carry the support AAR's _dark drawable with the app's final value:\n%s", got)
	}
}

func TestGenerateApkLibraryRClasses_SkipsNoRTxtAndAppPackage(t *testing.T) {
	dir := t.TempDir()
	appRTxt := filepath.Join(dir, "R.txt")
	if err := os.WriteFile(appRTxt, []byte("int string app_name 0x7f0e0001\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// An AAR with no R.txt (no resources) and one whose
	// package is the app package (covered by the app's own
	// R.java) must both be skipped silently.
	bareDir := filepath.Join(dir, "aars", "bare-1.0.0")
	if err := os.MkdirAll(bareDir, 0755); err != nil {
		t.Fatal(err)
	}
	appPkgDir := filepath.Join(dir, "aars", "apppkg-1.0.0")
	if err := os.MkdirAll(appPkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appPkgDir, "AndroidManifest.xml"), []byte(`<manifest package="aixfy.test.admob"></manifest>`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(appPkgDir, "R.txt"), []byte("int string app_name 0x0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	aars := []apkAar{
		{name: "bare-1.0.0.aar", pkg: "com.example.bare", dir: bareDir},
		{name: "apppkg-1.0.0.aar", pkg: "aixfy.test.admob", dir: appPkgDir},
	}
	genDir := filepath.Join(dir, "gen")
	if err := generateApkLibraryRClasses(aars, "aixfy.test.admob", appRTxt, genDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(genDir); !os.IsNotExist(err) {
		t.Fatalf("gen dir must not exist when nothing was generated: %v", err)
	}
}
