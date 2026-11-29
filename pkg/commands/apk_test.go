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
		"com.example.props.proptest-v1.0.aix": "proptest",
		"com.riaddeveloper.admob-v1.0.0.aix":  "admob",
		"com.example.myext.aix":               "myext",
		"MyExt-v2.3.aix":                      "myext",
		"com.example.9lives-v1.0.aix":         "ext9lives",
		"a.aix":                               "a",
		".aix":                                "ext",
	}
	for in, want := range cases {
		if got := apkSlugFromAixName(in); got != want {
			t.Errorf("apkSlugFromAixName(%q) = %q, want %q", in, got, want)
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
	emptySDK := filepath.Join(dir, "sdk")
	if err := os.MkdirAll(emptySDK, 0755); err != nil {
		t.Fatal(err)
	}
	// A fake JDK (existence-checked only) and a minimal tool
	// tree, so the failure lands on the build-tools, not the JDK.
	jdk := filepath.Join(dir, "jdk")
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"java", "javac", "keytool"} {
		if err := os.WriteFile(filepath.Join(jdk, "bin", name), []byte("x"), 0755); err != nil {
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
