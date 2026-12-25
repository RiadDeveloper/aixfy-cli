package commands

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Fixture shell template: a minimal but complete template dir
// (manifest + one shell activity + res + Termux files +
// version.txt) in a temp dir, so template resolution and the
// signing refusals can be tested without the real apk/ tree.
func writePackageApkFixtureTemplate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.shelltest">
    <uses-sdk android:minSdkVersion="24" android:targetSdkVersion="36" />
    <application android:label="Shell">
        <activity android:name=".MainActivity" android:exported="true">
            <intent-filter>
                <action android:name="android.intent.action.MAIN" />
                <category android:name="android.intent.category.LAUNCHER" />
            </intent-filter>
        </activity>
        <activity android:name="com.example.shelltest.SecondActivity" android:exported="false" />
        <service android:name=".ShellService" android:exported="false" />
    </application>
</manifest>
`
	writePackageApkFixtureFile(t, dir, "shell/AndroidManifest.xml", manifest)
	writePackageApkFixtureFile(t, dir, "shell/MainActivity.java", "package com.example.shelltest;\npublic class MainActivity {}\n")
	writePackageApkFixtureFile(t, dir, "shell/res/values/strings.xml", "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources><string name=\"app_name\">Shell</string></resources>\n")
	writePackageApkFixtureFile(t, dir, "termux/TermuxSetup.java", "package com.example.shelltest;\npublic class TermuxSetup {}\n")
	writePackageApkFixtureFile(t, dir, "termux/bootstrap/bootstrap-aarch64.zip", "PK\x03\x04fake bootstrap")
	// first-run.sh / packages.txt are gone (prefix exec is blocked,
	// so first-run apt can never run); the template now requires
	// the aapt2-libs dir instead (an empty one satisfies the
	// resolver; the collector test uses the real one).
	if err := os.MkdirAll(filepath.Join(dir, "aapt2-libs"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "terminal-libs"), 0755); err != nil {
		t.Fatal(err)
	}
	writePackageApkFixtureFile(t, dir, "shell/libs/xz.jar", "PK\x03\x04fake xz")
	writePackageApkFixtureFile(t, dir, "native-toolchain/toolchain.zip", "PK\x03\x04fake toolchain")
	writePackageApkFixtureFile(t, dir, "packaging/version.txt", "versionCode=1\nversionName=1.0.0\n")
	return dir
}

func writePackageApkFixtureFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func testPackageApkFileService(t *testing.T) *services.FileService {
	t.Helper()
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return fs
}

func TestPackageApkManifestParse(t *testing.T) {
	dir := writePackageApkFixtureTemplate(t)
	data, err := os.ReadFile(filepath.Join(dir, "shell", "AndroidManifest.xml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := parsePackageApkManifest(data, "AndroidManifest.xml")
	if err != nil {
		t.Fatalf("parsePackageApkManifest: %v", err)
	}
	if m.pkg != "com.example.shelltest" {
		t.Errorf("package = %q, want com.example.shelltest", m.pkg)
	}
	if m.minSdk != 24 || m.targetSdk != 36 {
		t.Errorf("SDKs = %d/%d, want 24/36", m.minSdk, m.targetSdk)
	}
	if m.launchable != "com.example.shelltest.MainActivity" {
		t.Errorf("launchable = %q, want com.example.shelltest.MainActivity", m.launchable)
	}
	want := []string{
		"com.example.shelltest.MainActivity",
		"com.example.shelltest.SecondActivity",
		"com.example.shelltest.ShellService",
	}
	if len(m.classes) != len(want) {
		t.Fatalf("classes = %v, want %v", m.classes, want)
	}
	for i, c := range want {
		if m.classes[i] != c {
			t.Errorf("classes[%d] = %q, want %q", i, m.classes[i], c)
		}
	}
	// No package: loud, not a silent empty package.
	if _, err := parsePackageApkManifest([]byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android"></manifest>`), "bad.xml"); err == nil {
		t.Error("a manifest with no package must fail")
	}
	// Bad SDK number: loud.
	if _, err := parsePackageApkManifest([]byte(`<manifest package="com.x"><uses-sdk android:minSdkVersion="xx" /></manifest>`), "bad.xml"); err == nil {
		t.Error("a manifest with a non-numeric minSdk must fail")
	}
}

func TestPackageApkVersionParse(t *testing.T) {
	code, name, err := parsePackageApkVersion([]byte("# comment\nversionCode=3\nversionName=1.0.1\n"), "version.txt")
	if err != nil {
		t.Fatalf("parsePackageApkVersion: %v", err)
	}
	if code != 3 || name != "1.0.1" {
		t.Errorf("got (%d, %q), want (3, \"1.0.1\")", code, name)
	}
	for _, bad := range []string{
		"versionName=1.0.0\n",            // no versionCode
		"versionCode=1\n",                // no versionName
		"versionCode=0\nversionName=x\n", // not positive
		"versionCode=abc\nversionName=x\n",
		"versionCode=1\nversionName=\n",
		"versionCode=1\nversionName=x\nbogus=1\n", // unknown key
		"not-key-value\n",
	} {
		if _, _, err := parsePackageApkVersion([]byte(bad), "version.txt"); err == nil {
			t.Errorf("version file %q must fail", bad)
		}
	}
}

func TestPackageApkTemplateResolve(t *testing.T) {
	dir := writePackageApkFixtureTemplate(t)
	fs := testPackageApkFileService(t)
	tpl, err := resolvePackageApkTemplate(fs, dir, 0)
	if err != nil {
		t.Fatalf("resolvePackageApkTemplate: %v", err)
	}
	if tpl.manifest.pkg != "com.example.shelltest" {
		t.Errorf("package = %q", tpl.manifest.pkg)
	}
	if tpl.versionCode != 1 || tpl.versionName != "1.0.0" {
		t.Errorf("version = (%d, %q), want (1, \"1.0.0\")", tpl.versionCode, tpl.versionName)
	}
	if len(tpl.javaFiles) != 2 {
		t.Errorf("java files = %d, want 2 (shell + termux)", len(tpl.javaFiles))
	}
	if tpl.resDir == "" {
		t.Error("fixture res/ must be detected")
	}
	// --version-code overrides the file.
	tpl, err = resolvePackageApkTemplate(fs, dir, 7)
	if err != nil {
		t.Fatal(err)
	}
	if tpl.versionCode != 7 {
		t.Errorf("--version-code override = %d, want 7", tpl.versionCode)
	}
	if _, err := resolvePackageApkTemplate(fs, dir, -1); err == nil {
		t.Error("a negative --version-code must fail")
	}
	// Missing manifest: loud, naming the file.
	noManifest := t.TempDir()
	if _, err := resolvePackageApkTemplate(fs, noManifest, 0); err == nil || !strings.Contains(err.Error(), "AndroidManifest.xml") {
		t.Errorf("missing manifest must fail naming AndroidManifest.xml, got: %v", err)
	}
	// Missing bootstrap: loud, naming the file.
	noBootstrap := writePackageApkFixtureTemplate(t)
	if err := os.Remove(filepath.Join(noBootstrap, "termux", "bootstrap", "bootstrap-aarch64.zip")); err != nil {
		t.Fatal(err)
	}
	if _, err := resolvePackageApkTemplate(fs, noBootstrap, 0); err == nil || !strings.Contains(err.Error(), "bootstrap-aarch64.zip") {
		t.Errorf("missing bootstrap must fail naming bootstrap-aarch64.zip, got: %v", err)
	}
}

// The command is hidden: `./aixfy --help` must not list it, but
// `./aixfy package-apk --help` must work.
func TestPackageApkHidden(t *testing.T) {
	root := newRootCmd()
	cmd, _, err := root.Find([]string{"package-apk"})
	if err != nil {
		t.Fatalf("root.Find(package-apk): %v", err)
	}
	if cmd == nil || cmd.Name() != "package-apk" {
		t.Fatalf("package-apk not in the command tree (found %v)", cmd)
	}
	if !cmd.Hidden {
		t.Error("package-apk must be Hidden")
	}
	var help bytes.Buffer
	root.SetOut(&help)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aixfy --help: %v", err)
	}
	if strings.Contains(help.String(), "package-apk") {
		t.Errorf("aixfy --help lists package-apk:\n%s", help.String())
	}
	sub := newRootCmd()
	var subHelp bytes.Buffer
	sub.SetOut(&subHelp)
	sub.SetErr(&subHelp)
	sub.SetArgs([]string{"package-apk", "--help"})
	if err := sub.Execute(); err != nil {
		t.Fatalf("aixfy package-apk --help: %v", err)
	}
	if !strings.Contains(subHelp.String(), "package-apk") {
		t.Errorf("package-apk --help does not describe the command:\n%s", subHelp.String())
	}
}

// Signing is decided before anything builds: no keystore and no
// --debug refuses in seconds, naming the two options — it must
// never start a build that ends unsigned.
func TestPackageApkSignRefusal(t *testing.T) {
	t.Setenv("AIXFY_APK_KEYSTORE_PASS", "")
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	fixture := writePackageApkFixtureTemplate(t)
	_, err = buildPackageApk(fs, lib, packageApkOptions{template: fixture})
	if err == nil || !strings.Contains(err.Error(), "unsigned") {
		t.Errorf("no signing mode must refuse as unsigned, got: %v", err)
	}
	_, err = buildPackageApk(fs, lib, packageApkOptions{template: fixture, keystore: "x.keystore", debug: true})
	if err == nil || !strings.Contains(err.Error(), "contradict") {
		t.Errorf("--keystore + --debug must refuse as contradictory, got: %v", err)
	}
	ks := filepath.Join(dir, "release.keystore")
	if err := os.WriteFile(ks, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err = buildPackageApk(fs, lib, packageApkOptions{template: fixture, keystore: ks})
	if err == nil || !strings.Contains(err.Error(), "password") {
		t.Errorf("--keystore without a password must refuse, got: %v", err)
	}
	_, err = buildPackageApk(fs, lib, packageApkOptions{template: fixture, keystore: filepath.Join(dir, "missing.keystore"), keystorePass: "secret"})
	if err == nil || !strings.Contains(err.Error(), "missing.keystore") {
		t.Errorf("a missing --keystore file must fail naming it, got: %v", err)
	}
}

// termuxLikeEnv: the marker alone is enough; otherwise Termux
// itself counts only with a real java on PATH.
func TestTermuxLikeEnv(t *testing.T) {
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "java", fakeExeBehavior{})
	t.Setenv("AIXFY_TERMUX_ENV", "")
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "/usr")
	if termuxLikeEnv() {
		t.Error("a plain desktop machine must not be Termux-like")
	}
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	if !termuxLikeEnv() {
		t.Error("AIXFY_TERMUX_ENV=1 must be Termux-like")
	}
	t.Setenv("AIXFY_TERMUX_ENV", "")
	t.Setenv("TERMUX_VERSION", "0.118.0")
	t.Setenv("PATH", binDir)
	if !termuxLikeEnv() {
		t.Error("Termux with a real java on PATH must be Termux-like")
	}
	t.Setenv("PATH", t.TempDir())
	if termuxLikeEnv() {
		t.Error("Termux with no java on PATH must not be Termux-like")
	}
}

func TestFindTermuxToolchainFile(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("AIXFY_HOME", "")
	if got := findTermuxToolchainFile(); got != "" {
		t.Errorf("no apk/ tree, got %q", got)
	}
	// Found by file name alone, however deep under apk/ it sits.
	want := filepath.Join(root, "apk", "Aixfy APK", "termux", "cmake", "aarch64-termux.cmake")
	if err := os.MkdirAll(filepath.Dir(want), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("# toolchain"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := findTermuxToolchainFile(); got != want {
		t.Errorf("findTermuxToolchainFile = %q, want %q", got, want)
	}
}

func TestTermuxPrefix(t *testing.T) {
	t.Setenv("TERMUX_PREFIX", "")
	t.Setenv("PREFIX", "")
	if got := termuxPrefix(); got != "" {
		t.Errorf("no prefix set, got %q", got)
	}
	t.Setenv("PREFIX", "/data/data/com.termux/files/usr")
	if got := termuxPrefix(); got != "/data/data/com.termux/files/usr" {
		t.Errorf("PREFIX fallback = %q", got)
	}
	t.Setenv("TERMUX_PREFIX", "/other/prefix")
	if got := termuxPrefix(); got != "/other/prefix" {
		t.Errorf("TERMUX_PREFIX must win over PREFIX, got %q", got)
	}
}

// checkTermuxEnv: no java fails, java without native tools warns,
// java + clang + cmake passes.
func TestCheckTermuxEnv(t *testing.T) {
	d := testDoctorCommand(t, t.TempDir())
	// Build every fake FIRST, while `go` is still on PATH.
	fullDir := t.TempDir()
	writeFakeExe(t, fullDir, "java", fakeExeBehavior{Stderr: "openjdk version \"17.0.9\" 2023-10-17"})
	writeFakeExe(t, fullDir, "clang", fakeExeBehavior{})
	writeFakeExe(t, fullDir, "cmake", fakeExeBehavior{})
	javaOnlyDir := t.TempDir()
	writeFakeExe(t, javaOnlyDir, "java", fakeExeBehavior{Stderr: "openjdk version \"17.0.9\" 2023-10-17"})

	t.Setenv("PATH", t.TempDir())
	check := d.checkTermuxEnv()
	if check.status != "fail" {
		t.Fatalf("no java: expected fail, got %+v", check)
	}
	if !strings.Contains(check.fix, "pkg install openjdk-17") {
		t.Fatalf("no-java fix must name the Termux install, got: %q", check.fix)
	}

	t.Setenv("PATH", javaOnlyDir)
	check = d.checkTermuxEnv()
	if check.status != "warn" {
		t.Fatalf("java without native tools: expected warn, got %+v", check)
	}
	if !strings.Contains(check.detail, "clang") || !strings.Contains(check.detail, "cmake") {
		t.Fatalf("warn detail must name the missing tools, got: %q", check.detail)
	}

	t.Setenv("PATH", fullDir)
	check = d.checkTermuxEnv()
	if check.status != "ok" {
		t.Fatalf("java + clang + cmake: expected ok, got %+v", check)
	}
	if !strings.Contains(check.detail, "17") {
		t.Fatalf("ok detail must name the java version, got: %q", check.detail)
	}
}

// assemblePackageApk: dex deflated, .so and assets stored, all
// entries present with their contents.
func TestPackageApkAssemble(t *testing.T) {
	dir := t.TempDir()
	linked := filepath.Join(dir, "app.ap_")
	func() {
		f, err := os.Create(linked)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, e := range []struct {
			name, body string
		}{
			{"AndroidManifest.xml", "<manifest/>"},
			{"resources.arsc", "arsc"},
		} {
			w, err := zw.Create(e.name)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(w, e.body)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}()
	dexDir := filepath.Join(dir, "dex")
	if err := os.MkdirAll(dexDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dexDir, "classes.dex"), []byte("dex\n035\x00fake"), 0644); err != nil {
		t.Fatal(err)
	}
	soPath := filepath.Join(dir, "libaixfy.so")
	if err := os.WriteFile(soPath, []byte("\x7fELF fake so"), 0644); err != nil {
		t.Fatal(err)
	}
	runnerPath := filepath.Join(dir, "aixfy-jvm-runner")
	if err := os.WriteFile(runnerPath, []byte("\x7fELF fake runner"), 0644); err != nil {
		t.Fatal(err)
	}
	aapt2Path := filepath.Join(dir, "aapt2")
	if err := os.WriteFile(aapt2Path, []byte("\x7fELF fake aapt2"), 0644); err != nil {
		t.Fatal(err)
	}
	bundlePath := filepath.Join(dir, "bundle.zip")
	if err := os.WriteFile(bundlePath, []byte("PK\x03\x04fake bundle"), 0644); err != nil {
		t.Fatal(err)
	}
	gradlePath := filepath.Join(dir, "gradle.jar")
	if err := os.WriteFile(gradlePath, []byte("PK\x03\x04fake gradle"), 0644); err != nil {
		t.Fatal(err)
	}
	assets := []packageApkAsset{
		{name: "cli/aixfy-android-bundle.zip", path: bundlePath},
		{name: "tools/aixfy-gradle-9.9.4.jar", path: gradlePath},
		{name: "termux/native-toolchain.zip", path: bundlePath},
	}
	nativeLibs := []packageApkAsset{
		{name: packageApkClangLib, path: aapt2Path},
		{name: packageApkLldLib, path: aapt2Path},
		{name: packageApkStripLib, path: aapt2Path},
	}
	out := filepath.Join(dir, "out.apk")
	if err := assemblePackageApk(linked, dexDir, soPath, runnerPath, aapt2Path, nativeLibs, assets, out); err != nil {
		t.Fatalf("assemblePackageApk: %v", err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("cannot read the assembled APK: %v", err)
	}
	defer zr.Close()
	methods := map[string]uint16{}
	contents := map[string]string{}
	for _, f := range zr.File {
		methods[f.Name] = f.Method
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		contents[f.Name] = buf.String()
	}
	want := map[string]uint16{
		"AndroidManifest.xml":                  zip.Deflate,
		"resources.arsc":                       zip.Deflate,
		"classes.dex":                          zip.Deflate,
		"lib/arm64-v8a/libaixfy.so":            zip.Store,
		"lib/arm64-v8a/libaixfy_jvm_runner.so": zip.Store,
		"lib/arm64-v8a/libaapt2.so":            zip.Store,
		"lib/arm64-v8a/libaixfy_clang.so":      zip.Store,
		"lib/arm64-v8a/libaixfy_lld.so":        zip.Store,
		"lib/arm64-v8a/libaixfy_llvm_strip.so": zip.Store,
		"assets/termux/native-toolchain.zip":   zip.Store,
		"assets/cli/aixfy-android-bundle.zip":  zip.Store,
		"assets/tools/aixfy-gradle-9.9.4.jar":  zip.Deflate,
	}
	if len(methods) != len(want) {
		t.Fatalf("assembled entries = %v, want %v", methods, want)
	}
	for name, method := range want {
		if methods[name] != method {
			t.Errorf("entry %q method = %d, want %d", name, methods[name], method)
		}
	}
	if contents["lib/arm64-v8a/libaixfy.so"] != "\x7fELF fake so" {
		t.Error("the .so content did not survive assembly")
	}
	if contents["lib/arm64-v8a/libaixfy_jvm_runner.so"] != "\x7fELF fake runner" {
		t.Error("the JVM runner .so content did not survive assembly")
	}
	if contents["lib/arm64-v8a/libaapt2.so"] != "\x7fELF fake aapt2" {
		t.Error("the aapt2 .so content did not survive assembly")
	}
	if contents["assets/cli/aixfy-android-bundle.zip"] != "PK\x03\x04fake bundle" {
		t.Error("the bundle asset content did not survive assembly")
	}
}

// TestPackageApkAapt2Libs: the real aapt2-libs closure in the
// repo collects into termux/aapt2-libs/ assets, every file a
// 16 KB aligned arm64 ELF. An empty dir and a non-ELF file both
// fail loudly instead of shipping a broken closure.
func TestPackageApkAapt2Libs(t *testing.T) {
	root := packageApkRepoRoot(t)
	libsDir := filepath.Join(root, "apk", "Aixfy APK", "aapt2-libs")
	assets, err := collectPackageApkAapt2Libs(libsDir)
	if err != nil {
		t.Fatalf("collectPackageApkAapt2Libs(real closure): %v", err)
	}
	if len(assets) == 0 {
		t.Fatal("the real aapt2-libs closure collected zero assets")
	}
	seen := map[string]bool{}
	for _, a := range assets {
		if !strings.HasPrefix(a.name, "termux/aapt2-libs/") {
			t.Errorf("asset name %q lacks the termux/aapt2-libs/ prefix", a.name)
		}
		if seen[a.name] {
			t.Errorf("duplicate asset %q", a.name)
		}
		seen[a.name] = true
		if fi, err := os.Stat(a.path); err != nil || fi.Size() == 0 {
			t.Errorf("asset %q unreadable or empty: %v", a.name, err)
		}
	}
	// The closure must hold the libraries aapt2 actually loads:
	// its biggest ones (protobuf, libc++) and the versioned
	// SONAMEs, which ship under their SONAME, never as symlinks.
	for _, want := range []string{
		"termux/aapt2-libs/libprotobuf.so",
		"termux/aapt2-libs/libc++_shared.so",
		"termux/aapt2-libs/libz.so.1",
		"termux/aapt2-libs/libexpat.so.1",
		"termux/aapt2-libs/libpng16.so",
	} {
		if !seen[want] {
			t.Errorf("closure is missing %q", want)
		}
	}

	empty := t.TempDir()
	if _, err := collectPackageApkAapt2Libs(empty); err == nil {
		t.Error("empty aapt2-libs dir must fail, got no error")
	}
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "libbogus.so"), []byte("not an ELF"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := collectPackageApkAapt2Libs(bad); err == nil {
		t.Error("non-ELF file in the closure must fail, got no error")
	}
}

// The real terminal closure collects cleanly: every asset under
// termux/terminal-libs/, SONAME-named, 16 KB aligned (the
// collector checks), holding the libraries bash/busybox load.
func TestPackageApkTerminalLibs(t *testing.T) {
	root := packageApkRepoRoot(t)
	libsDir := filepath.Join(root, "apk", "Aixfy APK", "terminal-libs")
	assets, err := collectPackageApkTerminalLibs(libsDir)
	if err != nil {
		t.Fatalf("collectPackageApkTerminalLibs(real closure): %v", err)
	}
	seen := map[string]bool{}
	for _, a := range assets {
		if !strings.HasPrefix(a.name, "termux/terminal-libs/") {
			t.Errorf("asset name %q lacks the termux/terminal-libs/ prefix", a.name)
		}
		if seen[a.name] {
			t.Errorf("duplicate asset %q", a.name)
		}
		seen[a.name] = true
	}
	for _, want := range []string{
		"termux/terminal-libs/libandroid-support.so",
		"termux/terminal-libs/libreadline.so.8",
		"termux/terminal-libs/libncursesw.so.6",
		"termux/terminal-libs/libiconv.so",
		"termux/terminal-libs/libandroid-selinux.so",
		"termux/terminal-libs/libpcre2-8.so",
	} {
		if !seen[want] {
			t.Errorf("terminal closure is missing %q", want)
		}
	}
	empty := t.TempDir()
	if _, err := collectPackageApkTerminalLibs(empty); err == nil {
		t.Error("empty terminal-libs dir must fail, got no error")
	}
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "libbogus.so"), []byte("not an ELF"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := collectPackageApkTerminalLibs(bad); err == nil {
		t.Error("non-ELF file in the terminal closure must fail, got no error")
	}
	// The exec'd binaries resolve and pass the ELF check.
	libs, err := resolvePackageApkTerminalTools()
	if err != nil {
		t.Fatalf("resolvePackageApkTerminalTools: %v", err)
	}
	if len(libs) != 3 {
		t.Fatalf("terminal tools = %d, want 3 (bash, busybox, pty)", len(libs))
	}
}

// TestPackageApkSeam is the removability seam: the APK's
// identifiers may appear ONLY in (a) package_apk.go + this
// test, (b) the runner.go registration line, (c) the release.sh
// step, (d) files under apk/. Anything elsewhere means APK
// code leaked into the core CLI, and deleting the APK folder +
// the seam files would no longer remove it cleanly.
// TestPackageApkDexComplete_AllPresent passes when every
// javac class has a dex def: the happy path the build must
// take every time.
func TestPackageApkDexComplete_AllPresent(t *testing.T) {
	classesDir := t.TempDir()
	dexDir := t.TempDir()
	classFiles := writeTestClassFiles(t, classesDir,
		"com/riaddeveloper/aixfy/EditorActivity.class",
		"com/riaddeveloper/aixfy/EditorActivity$1.class",
		"com/riaddeveloper/aixfy/R$string.class",
	)
	dex := buildTestDex(t,
		[]string{"com.riaddeveloper.aixfy.EditorActivity", "com.riaddeveloper.aixfy.EditorActivity$1", "com.riaddeveloper.aixfy.R$string"},
		[]string{"java.lang.Object"},
	)
	if err := os.WriteFile(filepath.Join(dexDir, "classes.dex"), dex, 0644); err != nil {
		t.Fatal(err)
	}
	if err := verifyPackageApkDexComplete(classFiles, classesDir, dexDir); err != nil {
		t.Fatalf("verifyPackageApkDexComplete: %v", err)
	}
}

// TestPackageApkDexComplete_MissingClassFails fails loudly
// naming the class D8 dropped — the exact failure the check
// exists to catch before the APK ships.
func TestPackageApkDexComplete_MissingClassFails(t *testing.T) {
	classesDir := t.TempDir()
	dexDir := t.TempDir()
	classFiles := writeTestClassFiles(t, classesDir,
		"com/riaddeveloper/aixfy/EditorActivity.class",
		"com/riaddeveloper/aixfy/SyntaxHighlighter.class",
	)
	dex := buildTestDex(t,
		[]string{"com.riaddeveloper.aixfy.EditorActivity"},
		[]string{"java.lang.Object"},
	)
	if err := os.WriteFile(filepath.Join(dexDir, "classes.dex"), dex, 0644); err != nil {
		t.Fatal(err)
	}
	err := verifyPackageApkDexComplete(classFiles, classesDir, dexDir)
	if err == nil {
		t.Fatal("verifyPackageApkDexComplete passed with SyntaxHighlighter missing from the dex")
	}
	if !strings.Contains(err.Error(), "com.riaddeveloper.aixfy.SyntaxHighlighter") {
		t.Fatalf("error %q does not name the missing class", err)
	}
}

// TestPackageApkDexComplete_NoDexFails: D8 writing nothing
// is a build failure, not an empty APK.
func TestPackageApkDexComplete_NoDexFails(t *testing.T) {
	classesDir := t.TempDir()
	dexDir := t.TempDir()
	classFiles := writeTestClassFiles(t, classesDir,
		"com/riaddeveloper/aixfy/EditorActivity.class",
	)
	if err := verifyPackageApkDexComplete(classFiles, classesDir, dexDir); err == nil {
		t.Fatal("verifyPackageApkDexComplete passed with no dex file at all")
	}
}

// TestMissingDexClasses_SortedAndComplete: the missing list
// is sorted and holds every absent class, so the error names
// them all deterministically.
func TestMissingDexClasses_SortedAndComplete(t *testing.T) {
	missing := missingDexClasses(
		[]string{"com.example.B", "com.example.A", "com.example.C"},
		map[string]bool{"com.example.B": true},
	)
	if len(missing) != 2 || missing[0] != "com.example.A" || missing[1] != "com.example.C" {
		t.Fatalf("missing = %v, want [com.example.A com.example.C]", missing)
	}
	if got := missingDexClasses([]string{"com.example.A"}, map[string]bool{"com.example.A": true}); len(got) != 0 {
		t.Fatalf("missing = %v, want none", got)
	}
}

// TestIcuUnsafeBrace pins the ICU/desktop split: a lone '}'
// and a '{' starting no quantifier are literals on desktop
// OpenJDK but PatternSyntaxException under Android's ICU
// engine. The two 2026-12-08 failures are the first two bad
// cases; the good cases are the fixed patterns plus every
// brace form the app legitimately uses.
func TestIcuUnsafeBrace(t *testing.T) {
	bad := []string{
		`\$\{\d+:([^}]*)}`, // CompletionHelper PLACEHOLDER_DEFAULT, before the fix
		`\$\{\d+}|\$\d+`,   // CompletionHelper PLACEHOLDER_BARE, before the fix
		`foo}`,             // lone closing brace
		`a{b`,              // '{' starting no quantifier
		`a{2x}`,            // malformed quantifier
		`a{,3}`,            // quantifier with no lower bound
	}
	for _, s := range bad {
		if got := icuUnsafeBrace(s); got == "" {
			t.Errorf("icuUnsafeBrace(%q) = clean, want a violation", s)
		}
	}
	good := []string{
		`\$\{\d+:([^}]*)\}`, // fixed PLACEHOLDER_DEFAULT
		`\$\{\d+\}|\$\d+`,   // fixed PLACEHOLDER_BARE
		`a{2}`,              // exact quantifier
		`a{2,}`,             // open quantifier
		`a{1,3}`,            // ranged quantifier
		`[^}]*`,             // brace inside a character class
		`\{literal\}`,       // escaped braces
		`\Q}\E`,             // quoted brace
		`[A-Za-z_][A-Za-z0-9_]*`,
		`^(?:ERROR|error):\s*(.+)$`,
	}
	for _, s := range good {
		if got := icuUnsafeBrace(s); got != "" {
			t.Errorf("icuUnsafeBrace(%q) = %q, want clean", s, got)
		}
	}
}

// TestVerifyAppRegexIcuSafe_BadPatternFails: the exact 2026-12-08
// failure must fail the check loudly, naming the file and the
// offending brace.
func TestVerifyAppRegexIcuSafe_BadPatternFails(t *testing.T) {
	dir := t.TempDir()
	src := "package com.riaddeveloper.aixfy;\n" +
		"import java.util.regex.Pattern;\n" +
		"public class CompletionHelper {\n" +
		"    private static final Pattern PLACEHOLDER_DEFAULT = Pattern.compile(\"\\\\$\\\\{\\\\d+:([^}]*)}\");\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(dir, "CompletionHelper.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := verifyAppRegexIcuSafe(dir)
	if err == nil {
		t.Fatal("verifyAppRegexIcuSafe passed with the pre-fix placeholder pattern")
	}
	if !strings.Contains(err.Error(), "CompletionHelper.java") || !strings.Contains(err.Error(), "unescaped '}'") {
		t.Fatalf("error %q does not name the file and the brace", err)
	}
}

// TestVerifyAppRegexIcuSafe_GoodPatternsPass: the fixed
// patterns, a concatenated literal and a dynamically built
// pattern (variable part, Pattern.quote'd by the caller) all
// pass, and the check reports how many literals it scanned.
func TestVerifyAppRegexIcuSafe_GoodPatternsPass(t *testing.T) {
	dir := t.TempDir()
	src := "package com.riaddeveloper.aixfy;\n" +
		"import java.util.regex.Pattern;\n" +
		"public class CompletionHelper {\n" +
		"    private static final Pattern A = Pattern.compile(\"\\\\$\\\\{\\\\d+:([^}]*)\\\\}\");\n" +
		"    private static final Pattern B = Pattern.compile(\"\\\\$\\\\{\\\\d+\\\\}|\\\\$\\\\d+\");\n" +
		"    private static final Pattern C = Pattern.compile(\n" +
		"            \"<!--.*?-->|\\\"(?:[^\\\"\\\\\\\\\\\\n]|\\\\\\\\.)*\\\"\",\n" +
		"            Pattern.DOTALL);\n" +
		"    static final Pattern D = Pattern.compile(\"\\\\b(\" + kw + \")\\\\b\");\n" +
		"}\n"
	if err := os.WriteFile(filepath.Join(dir, "CompletionHelper.java"), []byte(src), 0644); err != nil {
		t.Fatal(err)
	}
	n, err := verifyAppRegexIcuSafe(dir)
	if err != nil {
		t.Fatalf("verifyAppRegexIcuSafe: %v", err)
	}
	if n < 3 {
		t.Fatalf("checked %d literals, want at least 3 (fixed patterns + concatenated literal)", n)
	}
}

// TestVerifyAppRegexIcuSafe_RealShell runs the check over the
// actual app template: it must pass on the fixed tree and must
// find real patterns (a zero count means the scanner missed
// the tree, not that the tree is clean).
func TestVerifyAppRegexIcuSafe_RealShell(t *testing.T) {
	root := packageApkRepoRoot(t)
	n, err := verifyAppRegexIcuSafe(filepath.Join(root, "apk", "Aixfy APK"))
	if err != nil {
		t.Fatalf("verifyAppRegexIcuSafe on the real shell: %v", err)
	}
	if n < 10 {
		t.Fatalf("checked %d literals in the real shell, want at least 10", n)
	}
}

// writeTestClassFiles creates empty .class files at the given
// paths under dir (only the paths matter: the check derives
// class names from them) and returns their absolute paths.
func writeTestClassFiles(t *testing.T, dir string, rels ...string) []string {
	t.Helper()
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		path := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte{0xCA, 0xFE, 0xBA, 0xBE}, 0644); err != nil {
			t.Fatal(err)
		}
		out = append(out, path)
	}
	return out
}

func TestPackageApkSeam(t *testing.T) {
	root := packageApkRepoRoot(t)
	needles := []string{"packageApk", "package-apk", "Aixfy APK"}
	// Fetched/generated trees, not source: the Maven store, the
	// caches, and the release outputs. The seam constrains
	// source; these trees hold built artifacts, never references
	// written by hand.
	skipDirs := map[string]bool{
		".git": true, "dependencies": true, "cache": true,
		"dist": true, "dist-release": true, "temp": true, ".AIXFY": true,
	}
	textExts := map[string]bool{
		".go": true, ".sh": true, ".md": true, ".txt": true,
		".yml": true, ".yaml": true, ".json": true, ".xml": true,
		".java": true, ".cmake": true, ".gradle": true,
		".properties": true, ".bat": true, ".ps1": true,
	}
	allowed := func(rel, line string) bool {
		if rel == "pkg/commands/package_apk.go" || rel == "pkg/commands/package_apk_test.go" ||
			rel == "pkg/commands/package_apk_payload.go" ||
			rel == "pkg/commands/package_apk_payload_test.go" {
			return true
		}
		// The LD_LIBRARY_PATH contract test lives in the same APK
		// seam as package_apk_test.go: it reads the shell Java
		// and the bootstrap zip, so it names the "Aixfy APK"
		// template dir like the seam files do.
		if rel == "pkg/commands/apk_ld_library_path_test.go" {
			return true
		}
		// The heap-tagging opt-out test lives in the same APK
		// seam: it reads the shell AndroidManifest.xml (for the
		// allowNativeHeapPointerTagging flag) and the JVM runner
		// source, so it names the "Aixfy APK" template dir like
		// the seam files do.
		if rel == "pkg/commands/apk_heap_tagging_test.go" {
			return true
		}
		if rel == "scripts/release.sh" {
			return true
		}
		// The in-app command refusal (app_env.go) must name the
		// hidden command to refuse it inside the app; it is part
		// of the seam — removing the APK means removing that one
		// map entry with it.
		if rel == "pkg/commands/app_env.go" || rel == "pkg/commands/app_env_test.go" {
			return true
		}
		if strings.HasPrefix(rel, "apk/") {
			return true
		}
		// AGENTS.md is the repo's working notes: it documents
		// the APK seam itself (shell layout, package-apk
		// verification), so it names the seam like the seam
		// files do. It is notes, not a code reference.
		if rel == "AGENTS.md" {
			return true
		}
		if rel == "pkg/commands/runner.go" && strings.Contains(line, "AddCommand") {
			return true
		}
		return false
	}
	registered := false
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !textExts[filepath.Ext(path)] {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		for i, line := range strings.Split(string(data), "\n") {
			if rel == "pkg/commands/runner.go" && strings.Contains(line, "AddCommand") && strings.Contains(line, "newPackageApkCmd") {
				registered = true
			}
			for _, needle := range needles {
				if strings.Contains(line, needle) && !allowed(rel, line) {
					t.Errorf("%s:%d: %q outside the APK seam", rel, i+1, needle)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seam walk: %v", err)
	}
	if !registered {
		t.Error("runner.go has no AddCommand line registering newPackageApkCmd()")
	}
}

// TestPackageApkContentIdentity: the identity asset is stable
// for identical payloads (a same-content replace release must
// not re-extract on the phone) and changes exactly in the line
// whose payload changed. The bundle line hashes the bundle's
// signed manifest entry when present, and falls back to the
// whole zip when a hand-packed bundle has none.
func TestPackageApkContentIdentity(t *testing.T) {
	dir := t.TempDir()
	writeBundle := func(name, manifest, extra string) string {
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		if manifest != "" {
			w, err := zw.Create(packageApkBundleManifest)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(w, manifest)
		}
		w, err := zw.Create("tools/x.jar")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(w, extra)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return p
	}
	bootstrap := filepath.Join(dir, "bootstrap.zip")
	if err := os.WriteFile(bootstrap, []byte("bootstrap-v1"), 0644); err != nil {
		t.Fatal(err)
	}
	toolchain := filepath.Join(dir, "toolchain.zip")
	if err := os.WriteFile(toolchain, []byte("toolchain-v1"), 0644); err != nil {
		t.Fatal(err)
	}
	templateAssets := []packageApkAsset{
		{name: "apk-template/shell/Main.java", data: []byte("class Main {}")},
	}
	aapt2Assets := []packageApkAsset{
		{name: "termux/aapt2-libs/libc++.so", data: []byte("elf")},
	}
	terminalAssets := []packageApkAsset{
		{name: "termux/terminal-libs/libreadline.so.8", data: []byte("elf")},
	}
	bundle1 := writeBundle("bundle1.zip", `{"files":{"a":"1"}}`, "jar-v1")
	id1, err := packageApkContentIdentity(bundle1, bootstrap, toolchain, templateAssets, aapt2Assets, terminalAssets)
	if err != nil {
		t.Fatalf("packageApkContentIdentity: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(id1), "\n")
	if len(lines) != 6 {
		t.Fatalf("identity lines = %v, want 6", lines)
	}
	for i, key := range []string{"bundle", "template", "bootstrap", "aapt2libs", "nativetoolchain", "terminallibs"} {
		parts := strings.SplitN(lines[i], "=", 2)
		if len(parts) != 2 || parts[0] != key || len(parts[1]) != 64 {
			t.Errorf("identity line %d = %q, want %s=<64 hex>", i, lines[i], key)
		}
	}
	// Same payloads, different zip bytes around the same
	// manifest: identical identity (the manifest is the bundle
	// content contract).
	bundleSame := writeBundle("bundle-same.zip", `{"files":{"a":"1"}}`, "jar-v1-repacked")
	idSame, err := packageApkContentIdentity(bundleSame, bootstrap, toolchain, templateAssets, aapt2Assets, terminalAssets)
	if err != nil {
		t.Fatal(err)
	}
	if idSame != id1 {
		t.Errorf("same-manifest bundle identity changed:\n%s\nvs\n%s", idSame, id1)
	}
	// Changed bundle manifest: only the bundle line changes.
	bundle2 := writeBundle("bundle2.zip", `{"files":{"a":"2"}}`, "jar-v2")
	id2, err := packageApkContentIdentity(bundle2, bootstrap, toolchain, templateAssets, aapt2Assets, terminalAssets)
	if err != nil {
		t.Fatal(err)
	}
	lines2 := strings.Split(strings.TrimSpace(id2), "\n")
	if lines2[0] == lines[0] {
		t.Error("changed bundle manifest kept the bundle identity")
	}
	for i := 1; i < 6; i++ {
		if lines2[i] != lines[i] {
			t.Errorf("bundle change also changed identity line %d: %q -> %q", i, lines[i], lines2[i])
		}
	}
	// Changed template file: only the template line changes.
	id3, err := packageApkContentIdentity(bundle1, bootstrap, toolchain,
		[]packageApkAsset{{name: "apk-template/shell/Main.java", data: []byte("class Main { int x; }")}},
		aapt2Assets, terminalAssets)
	if err != nil {
		t.Fatal(err)
	}
	lines3 := strings.Split(strings.TrimSpace(id3), "\n")
	if lines3[1] == lines[1] || lines3[0] != lines[0] {
		t.Errorf("template change identity = %v, want only template line changed from %v", lines3, lines)
	}
	// No manifest entry: whole-zip fallback still distinguishes
	// content and is stable for the same file.
	bare1 := writeBundle("bare1.zip", "", "jar-v1")
	bare2 := writeBundle("bare2.zip", "", "jar-v2")
	h1, err := packageApkBundleIdentity(bare1)
	if err != nil {
		t.Fatal(err)
	}
	h1again, err := packageApkBundleIdentity(bare1)
	if err != nil {
		t.Fatal(err)
	}
	h2, err := packageApkBundleIdentity(bare2)
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h1again || h1 == h2 {
		t.Errorf("manifest-less bundle identity: %s / %s / %s, want stable and distinct", h1, h1again, h2)
	}
	// The verify step accepts the identity it computed and
	// rejects a missing or different one.
	apkPath := filepath.Join(dir, "fake.apk")
	f, err := os.Create(apkPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("assets/" + packageApkIdentityAsset)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(w, id1)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := verifyPackageApkIdentity(apkPath, id1); err != nil {
		t.Errorf("verifyPackageApkIdentity(match): %v", err)
	}
	if err := verifyPackageApkIdentity(apkPath, id2); err == nil {
		t.Error("verifyPackageApkIdentity accepted a different identity")
	}
	emptyApk := filepath.Join(dir, "empty.apk")
	ef, err := os.Create(emptyApk)
	if err != nil {
		t.Fatal(err)
	}
	ezw := zip.NewWriter(ef)
	if err := ezw.Close(); err != nil {
		t.Fatal(err)
	}
	ef.Close()
	if err := verifyPackageApkIdentity(emptyApk, id1); err == nil {
		t.Error("verifyPackageApkIdentity accepted an APK with no identity asset")
	}
}

// packageApkRepoRoot finds the repo root (the dir holding go.mod)
// by walking up from the test's working directory.
func packageApkRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("cannot find the repo root (no go.mod above the test directory)")
		}
		dir = parent
	}
}

// TestVerifyShellMinSdkApis: API-26+ spellings fail the gate
// naming the file; the same words in comments/strings and the
// API-24-safe spellings pass.
func TestVerifyShellMinSdkApis(t *testing.T) {
	dir := t.TempDir()
	good := "package x;\n" +
		"// java.nio.file and String.join are banned here (minSdk 24)\n" +
		"class A { String s = \"Files.readAllBytes\"; byte[] b = FileIo.readFileBytes(f); }\n"
	if err := os.WriteFile(filepath.Join(dir, "A.java"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := verifyShellMinSdkApis(dir); err != nil || n != 1 {
		t.Fatalf("clean tree: n=%d err=%v", n, err)
	}
	for name, src := range map[string]string{
		"B.java": "package x;\nimport java.nio.file.Files;\nclass B {}\n",
		"C.java": "package x;\nclass C { String s = String.join(\",\", parts); }\n",
		"D.java": "package x;\nclass D { Object o = List.of(1); }\n",
		"E.java": "package x;\nclass E { boolean b = s.isBlank(); }\n",
	} {
		sub := t.TempDir()
		if err := os.WriteFile(filepath.Join(sub, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyShellMinSdkApis(sub); err == nil {
			t.Errorf("%s: gate passed, want minSdk-24 violation", name)
		} else if !strings.Contains(err.Error(), name) {
			t.Errorf("%s: error %q does not name the file", name, err)
		}
	}
}

// TestPrewarmPlanLaunchSetBothLanguages compiles the shell's
// pure-Java PrewarmPlan (with ProjectMeta, its only dependency)
// on a plain JVM and runs it: the launch set must warm BOTH
// language daemons first (Kotlin, then Xtend), then javac, R8
// and D8 — everything stays set up, whichever project opens
// first. Project sets stay targeted (a Java project queues no
// language daemon ahead of its javac). Skipped without a JDK.
func TestPrewarmPlanLaunchSetBothLanguages(t *testing.T) {
	javacExe, javaExe := "", ""
	if jh := strings.TrimSpace(os.Getenv("JAVA_HOME")); jh != "" {
		if cand := filepath.Join(jh, "bin", exeNameFor("javac")); fileExistsInTest(cand) {
			javacExe = cand
			javaExe = filepath.Join(jh, "bin", exeNameFor("java"))
		}
	}
	if javacExe == "" {
		if p, err := exec.LookPath("javac"); err == nil {
			javacExe = p
			javaExe, _ = exec.LookPath("java")
		}
	}
	if javacExe == "" || javaExe == "" {
		t.Skip("no JDK available to compile PrewarmPlan")
	}
	root := packageApkRepoRoot(t)
	shellDir := filepath.Join(root, "apk", "Aixfy APK", "shell")
	dir := t.TempDir()
	harness := `package com.riaddeveloper.aixfy;
public class PrewarmPlanHarness {
    private static void check(String name, Object got, String want) {
        String g = String.valueOf(got).replaceAll("[\\[\\] ]", "");
        if (!g.equals(want)) {
            System.out.println("FAIL " + name + " got=" + g + " want=" + want);
            System.exit(1);
        }
        System.out.println("OK " + name + "=" + g);
    }
    public static void main(String[] args) {
        check("launch", PrewarmPlan.launchDaemons(),
            "kotlin-daemon,xtend-daemon,javac-daemon,r8-daemon,d8-daemon");
        PrewarmPlan.Inputs java = new PrewarmPlan.Inputs();
        java.hasJavaSrc = true;
        check("javaProject", PrewarmPlan.neededDaemons(java),
            "javac-daemon,d8-daemon");
        PrewarmPlan.Inputs kotlin = new PrewarmPlan.Inputs();
        kotlin.hasKotlinSrc = true;
        check("kotlinProject", PrewarmPlan.neededDaemons(kotlin),
            "kotlin-daemon,javac-daemon,r8-daemon,d8-daemon");
        PrewarmPlan.Inputs xtend = new PrewarmPlan.Inputs();
        xtend.hasXtendSrc = true;
        xtend.cfgXtend = Boolean.TRUE;
        check("xtendProject", PrewarmPlan.neededDaemons(xtend),
            "xtend-daemon,javac-daemon,r8-daemon,d8-daemon");
    }
}
`
	harnessPath := filepath.Join(dir, "PrewarmPlanHarness.java")
	if err := os.WriteFile(harnessPath, []byte(harness), 0644); err != nil {
		t.Fatal(err)
	}
	classes := filepath.Join(dir, "classes")
	if out, err := exec.Command(javacExe, "-encoding", "UTF-8", "-d", classes,
		filepath.Join(shellDir, "PrewarmPlan.java"),
		filepath.Join(shellDir, "ProjectMeta.java"),
		harnessPath).CombinedOutput(); err != nil {
		t.Fatalf("javac PrewarmPlan: %v\n%s", err, out)
	}
	out, err := exec.Command(javaExe, "-cp", classes,
		"com.riaddeveloper.aixfy.PrewarmPlanHarness").CombinedOutput()
	if err != nil {
		t.Fatalf("PrewarmPlan harness: %v\n%s", err, out)
	}
	for _, want := range []string{
		"OK launch=kotlin-daemon,xtend-daemon,javac-daemon,r8-daemon,d8-daemon",
		"OK javaProject=javac-daemon,d8-daemon",
		"OK kotlinProject=kotlin-daemon,javac-daemon,r8-daemon,d8-daemon",
		"OK xtendProject=xtend-daemon,javac-daemon,r8-daemon,d8-daemon",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("harness output missing %q:\n%s", want, out)
		}
	}
}

// jdkForShellHarness finds javac/java for the plain-JVM shell
// harnesses, or skips the test when no JDK is available.
func jdkForShellHarness(t *testing.T) (javacExe, javaExe string) {
	t.Helper()
	if jh := strings.TrimSpace(os.Getenv("JAVA_HOME")); jh != "" {
		if cand := filepath.Join(jh, "bin", exeNameFor("javac")); fileExistsInTest(cand) {
			return cand, filepath.Join(jh, "bin", exeNameFor("java"))
		}
	}
	if p, err := exec.LookPath("javac"); err == nil {
		java, _ := exec.LookPath("java")
		if java != "" {
			return p, java
		}
	}
	t.Skip("no JDK available to compile the shell harness")
	return "", ""
}

// writeHarnessZip writes a zip with Unix modes, for the
// BundleExtract harnesses. entries maps name to content; modes
// maps name to its Unix mode (default 0644, dirs end in /).
func writeHarnessZip(t *testing.T, path string, entries map[string]string, modes map[string]os.FileMode) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	// Deterministic entry order.
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	for _, name := range names {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		mode := modes[name]
		if mode == 0 {
			mode = 0644
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entries[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestBundleExtractFreshAndSymlinks compiles the pure-Java
// extraction core (BundleExtract + FileIo) on a plain JVM and
// runs it: a fresh parallel extraction lands every file with its
// mode, empty dirs survive, progress reaches 100%, SYMLINKS.txt
// links are created, and a zip-slip entry is refused.
func TestBundleExtractFreshAndSymlinks(t *testing.T) {
	javacExe, javaExe := jdkForShellHarness(t)
	root := packageApkRepoRoot(t)
	dir := t.TempDir()
	bundleZip := filepath.Join(dir, "bundle.zip")
	writeHarnessZip(t, bundleZip, map[string]string{
		"aixfy":                              "binary-bytes",
		"bin/tool":                           "tool-bytes",
		"jdk/lib/server/libjvm.so":           "jvm-bytes",
		"dir/small.txt":                      "hello",
		"dependencies/":                      "",
		"SYMLINKS.txt":                       "aixfy\u2190./link-aixfy\n../aixfy\u2190./dir/link2\n",
		"aixfy-android-bundle.manifest.json": "{\"files\":{}}",
	}, map[string]os.FileMode{"aixfy": 0755, "bin/tool": 0755})
	slipZip := filepath.Join(dir, "slip.zip")
	writeHarnessZip(t, slipZip, map[string]string{"../evil.txt": "x"}, nil)

	harness := `package com.riaddeveloper.aixfy;
import java.io.*;
import java.nio.file.*;
import java.util.*;
public class BundleExtractHarness {
    static void check(String name, boolean ok) {
        System.out.println((ok ? "OK " : "FAIL ") + name);
        if (!ok) System.exit(1);
    }
    static String read(File f) throws Exception {
        return new String(Files.readAllBytes(f.toPath()), "UTF-8");
    }
    public static void main(String[] args) throws Exception {
        File zip = new File(args[0]);
        File dest = new File(args[1]);
        final List<String> lines = Collections.synchronizedList(new ArrayList<String>());
        BundleExtract.Progress progress = new BundleExtract.Progress() {
            public void onProgress(String line) { lines.add(line); }
        };
        BundleExtract.extractZip(zip, dest, null,
            BundleExtract.manifestLastEntries(), "Extracting CLI bundle", progress);
        check("aixfy-content", "binary-bytes".equals(read(new File(dest, "aixfy"))));
        check("aixfy-exec", new File(dest, "aixfy").canExecute());
        check("tool-exec", new File(dest, "bin/tool").canExecute());
        check("jvm-content", "jvm-bytes".equals(read(new File(dest, "jdk/lib/server/libjvm.so"))));
        check("small-content", "hello".equals(read(new File(dest, "dir/small.txt"))));
        check("empty-dir", new File(dest, "dependencies").isDirectory());
        boolean saw100 = false;
        for (String line : lines) { if (line.contains("100%")) saw100 = true; }
        check("progress-100", saw100);
        check("progress-lines", lines.size() >= 2);
        int created = BundleExtract.applySymlinks(dest,
            new BundleExtract.LinkCreator() {
                public boolean create(String target, File link) throws IOException {
                    try {
                        Files.createSymbolicLink(link.toPath(), Paths.get(target));
                        return true;
                    } catch (IOException e) { return false; }
                }
            }, progress);
        check("symlinks-created", created == 2);
        check("symlink-target", "aixfy".equals(
            Files.readSymbolicLink(new File(dest, "link-aixfy").toPath()).toString()));
        check("symlink-resolves", "binary-bytes".equals(read(new File(dest, "dir/link2"))));
        boolean refused = false;
        try {
            BundleExtract.extractZip(new File(args[2]), new File(args[1] + "-slip"),
                null, null, "Slip", progress);
        } catch (IOException e) {
            refused = e.getMessage().contains("escapes");
        }
        check("zip-slip-refused", refused);
        check("zip-slip-no-file", !new File(args[1] + "-evil.txt").exists()
            && !new File(new File(args[1]).getParentFile(), "evil.txt").exists());
    }
}
`
	harnessPath := filepath.Join(dir, "BundleExtractHarness.java")
	if err := os.WriteFile(harnessPath, []byte(harness), 0644); err != nil {
		t.Fatal(err)
	}
	classes := filepath.Join(dir, "classes")
	if out, err := exec.Command(javacExe, "-encoding", "UTF-8", "-d", classes,
		filepath.Join(root, "apk", "Aixfy APK", "termux", "BundleExtract.java"),
		filepath.Join(root, "apk", "Aixfy APK", "shell", "FileIo.java"),
		harnessPath).CombinedOutput(); err != nil {
		t.Fatalf("javac BundleExtract: %v\n%s", err, out)
	}
	out, err := exec.Command(javaExe, "-cp", classes,
		"com.riaddeveloper.aixfy.BundleExtractHarness",
		bundleZip, filepath.Join(dir, "dest"), slipZip).CombinedOutput()
	if err != nil {
		t.Fatalf("BundleExtract harness: %v\n%s", err, out)
	}
	for _, want := range []string{
		"OK aixfy-content", "OK aixfy-exec", "OK tool-exec",
		"OK jvm-content", "OK small-content", "OK empty-dir",
		"OK progress-100", "OK symlinks-created", "OK symlink-target",
		"OK symlink-resolves", "OK zip-slip-refused",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("harness output missing %q:\n%s", want, out)
		}
	}
}

// bundleManifestJSON builds a bundle manifest (files map of
// SHA-256) for the given contents, the release.sh shape.
func bundleManifestJSON(entries map[string]string) string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	for i := 0; i < len(names); i++ {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	var b strings.Builder
	b.WriteString("{\n  \"version\": \"1.0.0\",\n  \"files\": {\n")
	for i, name := range names {
		if i > 0 {
			b.WriteString(",\n")
		}
		sum := sha256.Sum256([]byte(entries[name]))
		fmt.Fprintf(&b, "    %q: %q", name, hex.EncodeToString(sum[:]))
	}
	b.WriteString("\n  }\n}\n")
	return b.String()
}

// TestBundleDeltaUpdate compiles BundleExtract on a plain JVM
// and simulates an update: v1 extracts fully, v2 differs in a
// few files, and the delta must extract only changed/new files
// (unchanged mtime untouched), delete removed files, keep user
// data, land the new manifest last -- and a failure mid-delta
// must leave the old manifest in place so a retry redoes the
// delta correctly.
func TestBundleDeltaUpdate(t *testing.T) {
	javacExe, javaExe := jdkForShellHarness(t)
	root := packageApkRepoRoot(t)
	dir := t.TempDir()

	v1 := map[string]string{
		"aixfy":      "binary-v1",
		"keep.jar":   "unchanged-jar-bytes",
		"change.jar": "old-jar-bytes",
		"remove.txt": "gone-in-v2",
	}
	v2 := map[string]string{
		"aixfy":      "binary-v1",
		"keep.jar":   "unchanged-jar-bytes",
		"change.jar": "new-jar-bytes-longer",
		"new.txt":    "added-in-v2",
	}
	v3 := map[string]string{
		"aixfy":      "binary-v1",
		"keep.jar":   "keep-changed-in-v3",
		"change.jar": "v3-jar-bytes",
		"new.txt":    "added-in-v2",
	}
	zips := map[string]string{}
	for name, entries := range map[string]map[string]string{"v1": v1, "v2": v2, "v3": v3} {
		full := map[string]string{}
		for k, v := range entries {
			full[k] = v
		}
		full["aixfy-android-bundle.manifest.json"] = bundleManifestJSON(entries)
		full["aixfy-android-bundle.manifest.json.sig"] = "sig-" + name
		path := filepath.Join(dir, name+".zip")
		writeHarnessZip(t, path, full, map[string]os.FileMode{"aixfy": 0755})
		zips[name] = path
	}

	harness := `package com.riaddeveloper.aixfy;
import java.io.*;
import java.nio.file.*;
import java.util.*;
public class BundleDeltaHarness {
    static void check(String name, boolean ok) {
        System.out.println((ok ? "OK " : "FAIL ") + name);
        if (!ok) System.exit(1);
    }
    static String read(File f) throws Exception {
        return new String(Files.readAllBytes(f.toPath()), "UTF-8");
    }
    static Map<String, String> manifestOf(File zip) throws Exception {
        return BundleExtract.parseManifestFiles(BundleExtract.readEntryText(
            zip, "aixfy-android-bundle.manifest.json"));
    }
    public static void main(String[] args) throws Exception {
        File v1 = new File(args[0]), v2 = new File(args[1]), v3 = new File(args[2]);
        File dest = new File(args[3]);
        final List<String> lines = Collections.synchronizedList(new ArrayList<String>());
        BundleExtract.Progress progress = new BundleExtract.Progress() {
            public void onProgress(String line) { lines.add(line); }
        };
        Set<String> prot = new HashSet<String>(Arrays.asList(
            "dependencies", "cache", "temp", "usr", "apk-template", "termux-setup"));

        // Fresh install: full extract.
        BundleExtract.extractZip(v1, dest, null,
            BundleExtract.manifestLastEntries(), "Extracting", progress);
        check("v1-change", "old-jar-bytes".equals(read(new File(dest, "change.jar"))));
        // User data that no manifest lists.
        File user = new File(dest, "dependencies/user.txt");
        user.getParentFile().mkdirs();
        Files.write(user.toPath(), "user-data".getBytes("UTF-8"));
        long oldMtime = 123456789000L;
        check("mtime-set", new File(dest, "keep.jar").setLastModified(oldMtime));

        // Update to v2: delta only.
        Map<String, String> installed = BundleExtract.parseManifestFiles(
            read(new File(dest, "aixfy-android-bundle.manifest.json")));
        check("manifest-parsed", installed.size() == 4);
        BundleExtract.DeltaPlan plan = BundleExtract.applyDelta(
            v2, dest, installed, manifestOf(v2), prot, "Updating", progress);
        check("delta-unchanged-count", plan.unchanged == 2);
        check("delta-delete-count", plan.delete.size() == 1);
        check("keep-mtime-untouched",
            new File(dest, "keep.jar").lastModified() == oldMtime);
        check("change-updated",
            "new-jar-bytes-longer".equals(read(new File(dest, "change.jar"))));
        check("removed-deleted", !new File(dest, "remove.txt").exists());
        check("new-added", "added-in-v2".equals(read(new File(dest, "new.txt"))));
        check("user-data-kept", "user-data".equals(read(user)));
        check("manifest-is-v2", read(new File(dest,
            "aixfy-android-bundle.manifest.json")).equals(
            BundleExtract.readEntryText(v2, "aixfy-android-bundle.manifest.json")));
        boolean sawProgress = false;
        for (String line : lines) { if (line.contains("Updating:")) sawProgress = true; }
        check("delta-progress", sawProgress);

        // Failure mid-delta (a directory where the changed file
        // belongs): old manifest must survive so the retry
        // compares against v2, not v3.
        File change = new File(dest, "change.jar");
        change.delete();
        new File(change, "inner").mkdirs();
        boolean failed = false;
        try {
            BundleExtract.applyDelta(v3, dest, manifestOf(v2), manifestOf(v3),
                prot, "Updating", progress);
        } catch (IOException e) {
            failed = true;
        }
        check("mid-delta-fails", failed);
        check("manifest-still-v2", read(new File(dest,
            "aixfy-android-bundle.manifest.json")).equals(
            BundleExtract.readEntryText(v2, "aixfy-android-bundle.manifest.json")));
        new File(change, "inner").delete();
        change.delete();
        BundleExtract.applyDelta(v3, dest, manifestOf(v2), manifestOf(v3),
            prot, "Updating", progress);
        check("retry-change", "v3-jar-bytes".equals(read(change)));
        check("retry-keep", "keep-changed-in-v3".equals(
            read(new File(dest, "keep.jar"))));
        check("retry-manifest-v3", read(new File(dest,
            "aixfy-android-bundle.manifest.json")).equals(
            BundleExtract.readEntryText(v3, "aixfy-android-bundle.manifest.json")));
        check("retry-user-kept", "user-data".equals(read(user)));
    }
}
`
	harnessPath := filepath.Join(dir, "BundleDeltaHarness.java")
	if err := os.WriteFile(harnessPath, []byte(harness), 0644); err != nil {
		t.Fatal(err)
	}
	classes := filepath.Join(dir, "classes")
	if out, err := exec.Command(javacExe, "-encoding", "UTF-8", "-d", classes,
		filepath.Join(root, "apk", "Aixfy APK", "termux", "BundleExtract.java"),
		filepath.Join(root, "apk", "Aixfy APK", "shell", "FileIo.java"),
		harnessPath).CombinedOutput(); err != nil {
		t.Fatalf("javac BundleExtract delta: %v\n%s", err, out)
	}
	out, err := exec.Command(javaExe, "-cp", classes,
		"com.riaddeveloper.aixfy.BundleDeltaHarness",
		zips["v1"], zips["v2"], zips["v3"], filepath.Join(dir, "dest")).CombinedOutput()
	if err != nil {
		t.Fatalf("BundleDelta harness: %v\n%s", err, out)
	}
	for _, want := range []string{
		"OK delta-unchanged-count", "OK keep-mtime-untouched",
		"OK change-updated", "OK removed-deleted", "OK new-added",
		"OK user-data-kept", "OK manifest-is-v2", "OK delta-progress",
		"OK mid-delta-fails", "OK manifest-still-v2",
		"OK retry-change", "OK retry-keep", "OK retry-manifest-v3",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("harness output missing %q:\n%s", want, out)
		}
	}
}
