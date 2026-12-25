package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/services"
)

// Batch F4 (review round 2026-11-30, domain D — Android/apk):
// D-R1 AAR .so 16 KB alignment, D-R2 conditionals, D-R3
// permissionConstraints, D-R4 Android build-tools error, D-R5 AAR
// asset copy failures, D-R6 name+glEsVersion uses-feature, D-R7
// NearField singleTask, D-R8 runTool timeout, D-R9 unknown-ABI
// .so drops, D-R10 bundled theme/support AARs.

func TestApkFeatureInvalid(t *testing.T) {
	// name + glEsVersion together: invalid, aapt2 rejects it.
	if !apkFeatureInvalid(`<uses-feature android:name="android.hardware.nfc" android:required="false" android:glEsVersion="131072" />`) {
		t.Errorf("name+glEsVersion must be invalid")
	}
	// The UsesFull fragment, with spaces around '=' like the
	// processor emits it.
	if !apkFeatureInvalid(`<uses-feature android:name = "android.hardware.nfc" android:required = "false" android:glEsVersion = "131072" />`) {
		t.Errorf("name+glEsVersion with spaced '=' must be invalid")
	}
	// Each half alone is fine: name-only is the hardware form,
	// glEsVersion-only is the valid OpenGL ES requirement form.
	if apkFeatureInvalid(`<uses-feature android:name="android.hardware.camera" android:required="true" />`) {
		t.Errorf("name-only must be valid")
	}
	if apkFeatureInvalid(`<uses-feature android:glEsVersion="131072" android:required="true" />`) {
		t.Errorf("glEsVersion-only must be valid")
	}
	if apkFeatureInvalid(`<uses-feature android:required="true" />`) {
		t.Errorf("bare fragment must be valid")
	}
}

func TestApkManifestPermissionConstraints(t *testing.T) {
	// D-R3: a declared maxSdkVersion replaces the hardcoded 29.
	ext := testApkExt()
	ext.permissions = append(append([]string{}, ext.permissions...), "android.permission.WRITE_EXTERNAL_STORAGE")
	ext.permConstraints = map[string]apkPermConstraint{
		"android.permission.WRITE_EXTERNAL_STORAGE": {MaxSdkVersion: 28},
		"android.permission.CAMERA":                 {UsesPermissionFlags: "neverForLocation"},
	}
	ext.permissions = append(ext.permissions, "android.permission.CAMERA")
	m := apkManifestForTest(ext)
	if !strings.Contains(m, `<uses-permission android:name="android.permission.WRITE_EXTERNAL_STORAGE" android:maxSdkVersion="28" />`) {
		t.Errorf("declared maxSdkVersion 28 must be in the manifest:\n%s", m)
	}
	if strings.Contains(m, `maxSdkVersion="29"`) {
		t.Errorf("hardcoded 29 must not survive a declared constraint:\n%s", m)
	}
	if !strings.Contains(m, `<uses-permission android:name="android.permission.CAMERA" android:usesPermissionFlags="neverForLocation" />`) {
		t.Errorf("declared usesPermissionFlags must be in the manifest:\n%s", m)
	}
	// Without a declared constraint the old 29 rule still applies.
	ext2 := testApkExt()
	ext2.permissions = append(append([]string{}, ext2.permissions...), "android.permission.WRITE_EXTERNAL_STORAGE")
	m2 := apkManifestForTest(ext2)
	if !strings.Contains(m2, `<uses-permission android:name="android.permission.WRITE_EXTERNAL_STORAGE" android:maxSdkVersion="29" />`) {
		t.Errorf("no declared constraint must keep the 29 default:\n%s", m2)
	}
}

func TestApkUnionPermissionFlags(t *testing.T) {
	if got := apkUnionPermissionFlags("neverForLocation", ""); got != "neverForLocation" {
		t.Errorf("union with empty = %q", got)
	}
	if got := apkUnionPermissionFlags("b", "a|b"); got != "a|b" {
		t.Errorf("union must dedupe and sort, got %q", got)
	}
}

func TestApkManifestNearFieldSingleTask(t *testing.T) {
	// D-R7: MIT writes singleTask on the main activity when the
	// project contains NearField (CreateManifest.java:290-297).
	ext := testApkExt()
	ext.components = append(append([]checkComponent{}, ext.components...),
		checkComponent{name: "NearField", typ: "com.google.appinventor.components.runtime.NearField"})
	m := apkManifestForTest(ext)
	if !strings.Contains(m, `android:launchMode="singleTask"`) {
		t.Errorf("NearField component must get singleTask launchMode:\n%s", m)
	}
	// Without NearField, no launchMode at all.
	if strings.Contains(apkManifestForTest(testApkExt()), "launchMode") {
		t.Errorf("no NearField must mean no launchMode")
	}
}

// writeFakeAix writes a minimal .aix: components.json plus the
// given component_build_infos.json, plus any extra entries.
func writeFakeAix(t *testing.T, path, infos string, extra map[string]string) {
	t.Helper()
	entries := map[string]string{
		"com.example.foo/components.json":                  `[{"type":"com.example.foo.Foo","name":"Foo","version":1}]`,
		"com.example.foo/files/component_build_infos.json": infos,
	}
	for k, v := range extra {
		entries[k] = v
	}
	writeTestZip(t, path, entries)
}

func TestReadApkExtConditionals(t *testing.T) {
	// D-R2 + D-R3, shaped like the UsesFull .aix: conditional
	// receivers/services/permissions, a conditional constraint,
	// and a top-level permissionConstraint.
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "test.aix")
	infos := `[{
		"type": "com.example.foo.Foo",
		"androidMinSdk": ["21"],
		"permissions": ["android.permission.CAMERA", "android.permission.RECORD_AUDIO", "android.permission.WRITE_EXTERNAL_STORAGE"],
		"permissionConstraints": {"android.permission.WRITE_EXTERNAL_STORAGE": {"maxSdkVersion": 28}},
		"conditionals": {
			"broadcastReceivers": {"ConditionalHappened": ["<receiver android:name=\"com.example.foo.CondReceiver\" android:exported=\"false\">\n    </receiver>"]},
			"services": {"DoConditionalThing": ["<service android:name=\"com.example.foo.CondService\" android:exported=\"false\">\n    </service>"]},
			"permissions": {"ConditionalHappened": ["android.permission.RECORD_AUDIO"], "DoConditionalThing": ["android.permission.CAMERA"], "ConditionalValue": ["android.permission.ACCESS_FINE_LOCATION"]},
			"permissionConstraints": {"ConditionalHappened": {"android.permission.RECORD_AUDIO": {"maxSdkVersion": 30}}},
			"contentProviders": {}, "queries": {}
		},
		"features": ["<uses-feature android:name=\"android.hardware.camera\" android:required=\"true\" />"],
		"libraries": []
	}]`
	writeFakeAix(t, aixPath, infos, nil)
	ext, err := readApkExt(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := ext.permConstraints["android.permission.WRITE_EXTERNAL_STORAGE"]; !ok || c.MaxSdkVersion != 28 {
		t.Errorf("permissionConstraints not read: %v", ext.permConstraints)
	}
	if len(ext.conditionalDropped) != 2 {
		t.Errorf("conditionalDropped = %v, want the receiver and the service", ext.conditionalDropped)
	}
	if len(ext.conditionalPermissions) != 2 {
		t.Errorf("conditionalPermissions = %v, want RECORD_AUDIO and CAMERA", ext.conditionalPermissions)
	}
	// ACCESS_FINE_LOCATION is conditional-only (not in the
	// top-level permissions), so it is dropped, not included.
	if len(ext.conditionalPermissionsDropped) != 1 || !strings.Contains(ext.conditionalPermissionsDropped[0], "ACCESS_FINE_LOCATION") {
		t.Errorf("conditionalPermissionsDropped = %v, want ACCESS_FINE_LOCATION", ext.conditionalPermissionsDropped)
	}
	if len(ext.conditionalConstraintBlocks) != 1 || ext.conditionalConstraintBlocks[0] != "ConditionalHappened" {
		t.Errorf("conditionalConstraintBlocks = %v", ext.conditionalConstraintBlocks)
	}
	w := apkConditionalWarning(ext)
	for _, want := range []string{"DROPPED", "INCLUDED", "ConditionalHappened", "DoConditionalThing"} {
		if !strings.Contains(w, want) {
			t.Errorf("conditional warning must mention %q:\n%s", want, w)
		}
	}
	// The manifest applies the declared 28, not the hardcoded 29.
	m := apkManifestForTest(ext)
	if !strings.Contains(m, `maxSdkVersion="28"`) || strings.Contains(m, `maxSdkVersion="29"`) {
		t.Errorf("manifest must carry the declared 28, not 29:\n%s", m)
	}
	if apkConditionalWarning(testApkExt()) != "" {
		t.Errorf("an .aix with no conditionals must warn about none")
	}
}

func TestCheckAixBadFeature(t *testing.T) {
	// D-R6: a name+glEsVersion feature fails `aixfy check`
	// (the same fragment the build now rejects before
	// producing the .aix).
	dir := t.TempDir()
	aixPath := filepath.Join(dir, "test.aix")
	infos := `[{
		"type": "com.example.foo.Foo",
		"permissions": [],
		"features": ["<uses-feature android:name=\"android.hardware.nfc\" android:required=\"false\" android:glEsVersion=\"131072\" />"],
		"libraries": []
	}]`
	writeFakeAix(t, aixPath, infos, nil)
	result := checkAix(aixPath)
	found := false
	for _, e := range result.errors {
		if strings.Contains(e, "glEsVersion") {
			found = true
		}
	}
	if !found {
		t.Errorf("bad uses-feature must fail check, errors = %v", result.errors)
	}
	// A glEsVersion-only fragment passes this check.
	aixPath2 := filepath.Join(dir, "test2.aix")
	infos2 := `[{
		"type": "com.example.foo.Foo",
		"permissions": [],
		"features": ["<uses-feature android:glEsVersion=\"131072\" android:required=\"true\" />"],
		"libraries": []
	}]`
	writeFakeAix(t, aixPath2, infos2, nil)
	for _, e := range checkAix(aixPath2).errors {
		if strings.Contains(e, "glEsVersion") {
			t.Errorf("glEsVersion-only must not fail check: %v", e)
		}
	}
}

// misalignSoBytes rewrites every PT_LOAD p_align in a real .so
// to 0x1000, producing the 4 KB-aligned .so an old NDK (or plain
// clang, no page-size flags) emits — the input the 16 KB check
// must reject. The ELF program-header table is walked by hand:
// e_phoff/e_phentsize/e_phnum out of the ELF header, p_type at
// the entry start, p_align at +48 (64-bit) or +28 (32-bit).
func misalignSoBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte(nil), data...)
	if len(out) < 64 || out[0] != 0x7f || out[1] != 'E' || out[2] != 'L' || out[3] != 'F' {
		t.Fatalf("%s is not an ELF file", path)
	}
	is64 := out[4] == 2
	u16 := func(off int) int { return int(out[off]) | int(out[off+1])<<8 }
	u32 := func(off int) uint32 {
		return uint32(out[off]) | uint32(out[off+1])<<8 | uint32(out[off+2])<<16 | uint32(out[off+3])<<24
	}
	u64 := func(off int) uint64 {
		return uint64(u32(off)) | uint64(u32(off+4))<<32
	}
	var phoff uint64
	var phentsize, phnum int
	if is64 {
		phoff = u64(32)
		phentsize = u16(54)
		phnum = u16(56)
	} else {
		phoff = uint64(u32(28))
		phentsize = u16(42)
		phnum = u16(44)
	}
	alignOff := 48
	if !is64 {
		alignOff = 28
	}
	patched := 0
	for i := 0; i < phnum; i++ {
		base := int(phoff) + i*phentsize
		if base+alignOff+8 > len(out) || u32(base) != 1 { // PT_LOAD
			continue
		}
		n := 8
		if !is64 {
			n = 4
		}
		// Write 0x1000 little-endian. (align must be a typed
		// variable: shifting the untyped constant 0x1000
		// inside byte(...) converts it to byte first, which
		// overflows.)
		align := uint64(0x1000)
		for j := 0; j < n; j++ {
			out[base+alignOff+j] = byte(align >> (8 * j))
		}
		patched++
	}
	if patched == 0 {
		t.Fatalf("no PT_LOAD segments in %s", path)
	}
	return out
}

// fixtureSo returns the NativeTest arm64 .so (built with the
// 16 KB flags, so it passes the check), or skips the test when
// the fixture is not present — same convention as the other
// real-tool tests in this package.
func fixtureSo(t *testing.T) (orig, bad []byte) {
	t.Helper()
	path := "/home/hatch/workspace/aixfy-test-projects/NativeTest/jni/arm64-v8a/libnativetest.so"
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Skip("no NativeTest fixture .so yet, skipping")
	}
	return orig, misalignSoBytes(t, path)
}

// testFakeAar builds an AAR zip (as bytes) holding one .so under
// jni/<abi>/.
func testFakeAar(t *testing.T, abi, soName string, soData []byte) []byte {
	t.Helper()
	entries := map[string][]byte{
		"AndroidManifest.xml":       []byte(`<?xml version="1.0" encoding="utf-8"?><manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.fake" />`),
		"jni/" + abi + "/" + soName: soData,
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestInspectAarSoEntries(t *testing.T) {
	orig, bad := fixtureSo(t)
	dir := t.TempDir()
	// Sanity: the patched file really fails the ELF check and
	// the original really passes it.
	badPath := filepath.Join(dir, "libbad.so")
	if err := os.WriteFile(badPath, bad, 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkELFMatchesABI(badPath, "arm64-v8a"); err == nil || !strings.Contains(err.Error(), "0x1000") {
		t.Fatalf("misaligned .so must fail the ELF check with the alignment: %v", err)
	}
	goodPath := filepath.Join(dir, "libgood.so")
	if err := os.WriteFile(goodPath, orig, 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkELFMatchesABI(goodPath, "arm64-v8a"); err != nil {
		t.Fatalf("aligned fixture .so must pass the ELF check: %v", err)
	}
	// Misaligned .so inside a dependency AAR: loud warning
	// naming it, not a hard error — the author cannot rebuild a
	// third-party library (ML Kit translate 17.0.3, 2026-12-25).
	badAar := testFakeAar(t, "arm64-v8a", "libfake.so", bad)
	zr, err := zip.NewReader(bytes.NewReader(badAar), int64(len(badAar)))
	if err != nil {
		t.Fatal(err)
	}
	badWarns, err := inspectAarSoEntries(zr, "fake.aar")
	if err != nil {
		t.Errorf("misaligned AAR .so must not fail: %v", err)
	}
	if len(badWarns) != 1 || !strings.Contains(badWarns[0], "libfake.so") {
		t.Errorf("misaligned AAR .so must warn naming the library: %v", badWarns)
	}
	// Aligned .so: clean.
	goodAar := testFakeAar(t, "arm64-v8a", "libfake.so", orig)
	zr, err = zip.NewReader(bytes.NewReader(goodAar), int64(len(goodAar)))
	if err != nil {
		t.Fatal(err)
	}
	warns, err := inspectAarSoEntries(zr, "fake.aar")
	if err != nil {
		t.Errorf("aligned AAR .so must pass: %v", err)
	}
	if len(warns) != 0 {
		t.Errorf("aligned AAR .so must warn about nothing: %v", warns)
	}
	// Unknown ABI (armeabi): warning, not an error — the drop
	// is loud (D-R9) instead of silent.
	armeabiAar := testFakeAar(t, "armeabi", "libfake.so", orig)
	zr, err = zip.NewReader(bytes.NewReader(armeabiAar), int64(len(armeabiAar)))
	if err != nil {
		t.Fatal(err)
	}
	warns, err = inspectAarSoEntries(zr, "fake.aar")
	if err != nil {
		t.Errorf("unknown-ABI .so must not fail: %v", err)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "armeabi") || !strings.Contains(warns[0], "dropped") {
		t.Errorf("unknown-ABI .so must warn about the drop: %v", warns)
	}
}

func TestCheckAixMisalignedAarSo(t *testing.T) {
	// D-R1 through `aixfy check`: a misaligned .so inside a
	// shipped AAR fails the check, so `aixfy apk` refuses the
	// .aix before doing any work.
	orig, bad := fixtureSo(t)
	dir := t.TempDir()
	infos := `[{
		"type": "com.example.foo.Foo",
		"permissions": [],
		"features": [],
		"libraries": ["fake.aar"]
	}]`
	badAix := filepath.Join(dir, "bad.aix")
	writeFakeAix(t, badAix, infos, map[string]string{
		"com.example.foo/aars/fake.aar": string(testFakeAar(t, "arm64-v8a", "libfake.so", bad)),
	})
	found := false
	for _, e := range checkAix(badAix).warnings {
		if strings.Contains(e, "libfake.so") {
			found = true
		}
	}
	if !found {
		t.Errorf("misaligned AAR .so must warn in check, warnings = %v", checkAix(badAix).warnings)
	}
	// Aligned control: the same .aix with the good .so must
	// raise no alignment error.
	goodAix := filepath.Join(dir, "good.aix")
	writeFakeAix(t, goodAix, infos, map[string]string{
		"com.example.foo/aars/fake.aar": string(testFakeAar(t, "arm64-v8a", "libfake.so", orig)),
	})
	for _, e := range checkAix(goodAix).errors {
		if strings.Contains(e, "libfake.so") || strings.Contains(e, "LOAD segment") {
			t.Errorf("aligned AAR .so must not fail check: %v", e)
		}
	}
}

func TestFindBuildToolsAndroid(t *testing.T) {
	// D-R4: on Android a missing build-tools binary must not
	// point at sdkmanager or ANDROID_HOME — neither exists on a
	// phone — but at the desktop alternative.
	dir := t.TempDir()
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("PATH", dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	_, err = findBuildToolsBinary(fs, "aapt2", "android")
	if err == nil {
		t.Fatal("missing aapt2 on Android must fail")
	}
	msg := err.Error()
	// The message may NAME sdkmanager/ANDROID_HOME to say they
	// do not apply — but it must never ADVISE using them.
	if strings.Contains(msg, "install them with") || strings.Contains(msg, "set ANDROID_HOME") {
		t.Errorf("Android error must not advise sdkmanager/ANDROID_HOME: %v", err)
	}
	if !strings.Contains(msg, "no sdkmanager") || !strings.Contains(msg, "ANDROID_HOME is ignored") {
		t.Errorf("Android error must say plainly that sdkmanager/ANDROID_HOME do not apply: %v", err)
	}
	if !strings.Contains(msg, "aapt2") || !strings.Contains(msg, "desktop") {
		t.Errorf("Android error must name the tool and the desktop alternative: %v", err)
	}
	// Bundled first: the app's own build-tools/ wins over a
	// stale PATH entry (the aidl order).
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "platform"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tree, "build-tools", "36.0.0"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "build-tools", "36.0.0", "aapt2"), []byte("bundled"), 0755); err != nil {
		t.Fatal(err)
	}
	pathDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(pathDir, "aapt2"), []byte("path"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	fs2, err := services.NewFileService(tree, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, err := findBuildToolsBinary(fs2, "aapt2", "android")
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(tree, "build-tools", "36.0.0", "aapt2") {
		t.Errorf("Android must prefer bundled build-tools, got %q", got)
	}
}

func TestResolveApkAarFileBundled(t *testing.T) {
	// D-R10: the six AARs resolve out of the bundled
	// tools/apk-aars/ copy — no network, no Maven store.
	tree := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tree, "platform"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tree, "tools", "apk-aars"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "tools", "apk-aars", "appcompat-1.6.1.aar"), []byte("fake-aar"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(tree, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveApkAarFile(fs, "androidx.appcompat:appcompat:1.6.1", "test")
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(tree, "tools", "apk-aars", "appcompat-1.6.1.aar") {
		t.Errorf("bundled AAR must win, got %q", got)
	}
	// The name mapping covers all six AARs the pipeline needs.
	for coord, want := range map[string]string{
		"androidx.appcompat:appcompat:1.6.1":                 "appcompat-1.6.1.aar",
		"androidx.appcompat:appcompat-resources:1.6.1":       "appcompat-resources-1.6.1.aar",
		"androidx.core:core:1.9.0":                           "core-1.9.0.aar",
		"androidx.appcompat:appcompat:1.0.0":                 "appcompat-1.0.0.aar",
		"androidx.constraintlayout:constraintlayout:1.1.3":   "constraintlayout-1.1.3.aar",
		"androidx.coordinatorlayout:coordinatorlayout:1.0.0": "coordinatorlayout-1.0.0.aar",
	} {
		name, ok := apkBundledAarName(coord)
		if !ok || name != want {
			t.Errorf("apkBundledAarName(%q) = %q, %v, want %q", coord, name, ok, want)
		}
	}
	if _, ok := apkBundledAarName("not-a-coordinate"); ok {
		t.Errorf("a malformed coordinate must not map to a bundled file")
	}
}

func TestRunToolTimeout(t *testing.T) {
	// D-R8: a hung tool is killed after the timeout and the
	// error says it timed out — not a bare exit status.
	if runtime.GOOS == "windows" {
		t.Skip("sleep is not a Windows builtin")
	}
	old := apkToolTimeout
	apkToolTimeout = 100 * time.Millisecond
	defer func() { apkToolTimeout = old }()
	start := time.Now()
	err := runTool("sleep", []string{"30"}, nil)
	if err == nil {
		t.Fatal("sleep 30 must time out")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error must say so: %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("timeout took %v — the tool was not killed", time.Since(start))
	}
}

func TestPrepareApkResourcesAarAssetFailure(t *testing.T) {
	// D-R5: a failed AAR asset copy must fail the build loudly,
	// naming the AAR — not ship an APK without the asset.
	dir := t.TempDir()
	extDir := filepath.Join(dir, "ext")
	pkgDir := "com.example.foo"
	if err := os.MkdirAll(filepath.Join(extDir, pkgDir), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, pkgDir, "components.json"), []byte(`[]`), 0644); err != nil {
		t.Fatal(err)
	}
	aarDir := filepath.Join(dir, "aar")
	if err := os.MkdirAll(filepath.Join(aarDir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink: the copy must fail.
	if err := os.Symlink("nowhere.txt", filepath.Join(aarDir, "assets", "bad.txt")); err != nil {
		t.Fatal(err)
	}
	ext := &apkExt{pkgDir: pkgDir, label: "Foo test"}
	aars := []apkAar{{name: "fake.aar", dir: aarDir, hasAssets: true}}
	_, _, err := prepareApkResources(ext, &apkTools{}, extDir, aars, filepath.Join(dir, "res"), filepath.Join(dir, "work"), nil)
	if err == nil {
		t.Fatal("a failed AAR asset copy must fail prepareApkResources")
	}
	if !strings.Contains(err.Error(), "fake.aar") {
		t.Errorf("asset-copy error must name the AAR: %v", err)
	}
}
