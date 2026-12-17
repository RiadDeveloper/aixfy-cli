package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Worker C (2026-12-07): the four NEEDS-fix exec items from the
// apk exec audit, plus the U1/U3 follow-ups. Every test here pins a
// decision that only fires on Android, through the goos-parameter
// seam (or the real JDK, for the keystore) — the suite runs on
// desktop, where runtime.GOOS never says android.

// N1 (superseded 2026-12-17): Gradle is no longer refused on
// Android — it runs embedded in the launcher JVM, so no daemon
// ever spawns <java.home>/bin/java for Android to refuse. The
// routing decision: embedded on Android and in the app
// environment (AIXFY_TERMUX_ENV=1, which also makes the phone
// path exercisable on desktop), daemon everywhere else.
func TestGradleEmbeddedMode(t *testing.T) {
	cases := []struct {
		goos   string
		appEnv bool
		want   bool
	}{
		{"android", false, true},
		{"android", true, true},
		{"linux", true, true},
		{"darwin", true, true},
		{"windows", true, true},
		{"linux", false, false},
		{"darwin", false, false},
		{"windows", false, false},
	}
	for _, c := range cases {
		if got := gradleEmbeddedMode(c.goos, c.appEnv); got != c.want {
			t.Errorf("gradleEmbeddedMode(%q, %v) = %v, want %v", c.goos, c.appEnv, got, c.want)
		}
	}
	// The app environment is exactly AIXFY_TERMUX_ENV=1.
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	if !gradleEmbeddedMode("linux", isAppTermuxEnv()) {
		t.Error("AIXFY_TERMUX_ENV=1 must route Gradle to embedded mode")
	}
	t.Setenv("AIXFY_TERMUX_ENV", "")
	if gradleEmbeddedMode("linux", isAppTermuxEnv()) {
		t.Error("desktop without AIXFY_TERMUX_ENV must keep the daemon path")
	}
}

// Embedded mode never shares the daemon's Gradle user home: an
// idle daemon holds the journal cache lock there and an embedded
// run sharing it dies on LockTimeoutException.
func TestGradleUserHomeDir(t *testing.T) {
	if got, want := gradleUserHomeDir("/home/u", false), filepath.Join("/home/u", ".aixfy-gradle"); got != want {
		t.Errorf("desktop gradle home = %q, want %q", got, want)
	}
	if got, want := gradleUserHomeDir("/home/u", true), filepath.Join("/home/u", ".aixfy-gradle-embedded"); got != want {
		t.Errorf("embedded gradle home = %q, want %q", got, want)
	}
}

// The embedded heap knob: same default and validation as the
// daemon heap, so a typo cannot smuggle JVM flags in.
func TestGradleEmbeddedHeap(t *testing.T) {
	cases := []struct {
		raw  string
		heap string
		ok   bool
	}{
		{"", "2g", true},
		{"512m", "512m", true},
		{"1G", "1G", true},
		{" 768M ", "768M", true},
		{"2g -XX:+UseG1GC", "2g", false},
		{"huge", "2g", false},
		{"-Xmx4g", "2g", false},
	}
	for _, c := range cases {
		heap, ok := gradleEmbeddedHeap(c.raw)
		if heap != c.heap || ok != c.ok {
			t.Errorf("gradleEmbeddedHeap(%q) = (%q, %v), want (%q, %v)", c.raw, heap, ok, c.heap, c.ok)
		}
	}
}

// N2: on Android the javac args need the explicit --javac marker
// (they start with -encoding, not @file, so the runner cannot
// infer javac); elsewhere they pass through untouched.
func TestApkJavacArgs(t *testing.T) {
	args := []string{"-encoding", "UTF-8", "-d", "classes", "Screen1.java"}
	got := apkJavacArgs("android", args)
	want := []string{"--javac", "-encoding", "UTF-8", "-d", "classes", "Screen1.java"}
	if len(got) != len(want) {
		t.Fatalf("apkJavacArgs(android, %v) = %v, want %v", args, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("apkJavacArgs(android, %v) = %v, want %v", args, got, want)
		}
	}
	for _, goos := range []string{"linux", "darwin", "windows"} {
		got := apkJavacArgs(goos, args)
		if len(got) != len(args) {
			t.Fatalf("apkJavacArgs(%q) = %v, want args unchanged", goos, got)
		}
		for i := range args {
			if got[i] != args[i] {
				t.Fatalf("apkJavacArgs(%q) = %v, want args unchanged", goos, got)
			}
		}
	}
}

// N2 (locator half): locateApkTools resolves javac through
// fs.JavacExe() — the runner on Android, the real javac here —
// and no longer needs a keytool binary at all: the fake JDK below
// has no keytool, and the locator must still succeed.
func TestLocateApkToolsJavacViaJavacExe(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, dir)
	jdk := filepath.Join(dir, "jdk")
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	// javac + java only — deliberately NO keytool.
	for _, name := range []string{"java", "javac"} {
		if err := os.WriteFile(filepath.Join(jdk, "bin", exeNameFor(name)), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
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
	// Fake SDK build-tools: aapt2 + zipalign + apksigner.jar.
	sdk := filepath.Join(dir, "sdk", "build-tools", "36.0.0")
	if err := os.MkdirAll(filepath.Join(sdk, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"aapt2", "zipalign", filepath.Join("lib", "apksigner.jar")} {
		if err := os.WriteFile(filepath.Join(sdk, rel), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", jdk)
	t.Setenv("ANDROID_HOME", filepath.Join(dir, "sdk"))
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
	tools, err := locateApkTools(fs, lib)
	if err != nil {
		t.Fatalf("locateApkTools with a keytool-less JDK must succeed: %v", err)
	}
	if tools.javac != fs.JavacExe() {
		t.Errorf("tools.javac = %q, want fs.JavacExe() %q", tools.javac, fs.JavacExe())
	}
	if tools.java != fs.JavaExe() {
		t.Errorf("tools.java = %q, want fs.JavaExe() %q", tools.java, fs.JavaExe())
	}
	if tools.apksignerJar == "" {
		t.Errorf("apksigner.jar must resolve from the fake SDK build-tools")
	}
}

// Item 3 audit: on Android no zipalign binary exists anywhere —
// no Termux package ships one (verified against the termux-main
// Packages file), the app bundles no build-tools/ — so
// locateApkTools must fall back to the pure-Go aligner instead
// of failing the whole `aixfy apk` run. On desktop the same
// setup must still fail loudly: a missing zipalign there means
// the SDK build-tools are not installed.
func TestLocateApkToolsAndroidGoZipalign(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, dir)
	jdk := filepath.Join(dir, "jdk")
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"java", "javac"} {
		if err := os.WriteFile(filepath.Join(jdk, "bin", exeNameFor(name)), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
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
	// Bundled build-tools: the apksigner jar only — no
	// binaries at all, like the app on the phone.
	bundled := filepath.Join(dir, "build-tools", "36.0.0", "lib", "apksigner.jar")
	if err := os.MkdirAll(filepath.Dir(bundled), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundled, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	// aapt2 arrives through AIXFY_AAPT2, like the app ships it.
	fakeAapt2 := filepath.Join(dir, "fakebin", "aapt2")
	if err := os.MkdirAll(filepath.Dir(fakeAapt2), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeAapt2, []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}
	// A fake SDK with aapt2 + apksigner.jar but NO zipalign:
	// the desktop control case must reach the zipalign step.
	sdk := filepath.Join(dir, "sdk", "build-tools", "36.0.0")
	if err := os.MkdirAll(filepath.Join(sdk, "lib"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"aapt2", filepath.Join("lib", "apksigner.jar")} {
		if err := os.WriteFile(filepath.Join(sdk, rel), []byte("x"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", jdk)
	t.Setenv("ANDROID_HOME", filepath.Join(dir, "sdk"))
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("AIXFY_AAPT2", fakeAapt2)
	t.Setenv("PREFIX", filepath.Join(dir, "usr"))
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	tools, err := locateApkToolsForGOOS(fs, lib, "android")
	if err != nil {
		t.Fatalf("locateApkTools(android) with no zipalign anywhere must fall back to the Go aligner, not fail: %v", err)
	}
	if !tools.goZipalign {
		t.Error("locateApkTools(android) must set goZipalign when no zipalign binary exists")
	}
	if tools.zipalign != "" {
		t.Errorf("tools.zipalign = %q, want empty when the Go aligner is in use", tools.zipalign)
	}
	if tools.aapt2 != fakeAapt2 {
		t.Errorf("tools.aapt2 = %q, want the AIXFY_AAPT2 value %q", tools.aapt2, fakeAapt2)
	}
	// Same tree on desktop: no zipalign anywhere, so the
	// locator must still fail loudly, naming the tool.
	if _, err := locateApkToolsForGOOS(fs, lib, "linux"); err == nil {
		t.Error("locateApkTools(linux) with no zipalign anywhere must fail")
	} else if !strings.Contains(err.Error(), "zipalign") {
		t.Errorf("locateApkTools(linux) error must name zipalign: %v", err)
	}
}

// alignApk takes the Go branch when goZipalign is set (the
// output then passes the pure-Go check) and the external-tool
// branch otherwise (a missing binary fails loudly).
func TestAlignApkGoZipalign(t *testing.T) {
	in, _ := zipTestInput(t)
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.zip")
	outPath := filepath.Join(dir, "out.zip")
	if err := os.WriteFile(inPath, in, 0644); err != nil {
		t.Fatal(err)
	}
	if err := alignApk(&apkTools{goZipalign: true}, inPath, outPath, nil); err != nil {
		t.Fatalf("alignApk (Go aligner): %v", err)
	}
	if err := zipAlignCheckFile(outPath); err != nil {
		t.Fatalf("Go-aligned output must pass the Go check: %v", err)
	}
	if err := alignApk(&apkTools{zipalign: filepath.Join(dir, "no-such-zipalign")}, inPath, outPath, nil); err == nil {
		t.Error("alignApk with a missing external zipalign must fail")
	}
}

// N3: the debug keystore is generated by invoking keytool's main
// class through tools.java — no keytool binary anywhere. Runs the
// real JDK (skipped when none is on PATH / JAVA_HOME).
func TestEnsureApkKeystoreViaKeytoolMain(t *testing.T) {
	javaExe := ""
	if jh := strings.TrimSpace(os.Getenv("JAVA_HOME")); jh != "" {
		if cand := filepath.Join(jh, "bin", exeNameFor("java")); fileExistsInTest(cand) {
			javaExe = cand
		}
	}
	if javaExe == "" {
		if p, err := exec.LookPath("java"); err == nil {
			javaExe = p
		}
	}
	if javaExe == "" {
		t.Skip("no java available to run the keytool main class")
	}
	dir := t.TempDir()
	tools := &apkTools{java: javaExe}
	keystorePath := filepath.Join(dir, "debug.keystore")
	if err := ensureApkKeystore(tools, keystorePath, dir, nil); err != nil {
		t.Fatalf("ensureApkKeystore via the keytool main class failed: %v", err)
	}
	fi, err := os.Stat(keystorePath)
	if err != nil {
		t.Fatalf("keystore was not created: %v", err)
	}
	if fi.Size() == 0 {
		t.Fatalf("keystore is empty")
	}
	// The keystore must list the AndroidKey entry: proves the
	// main-class invocation generated a real keystore, not just
	// a file.
	keytool := filepath.Join(filepath.Dir(javaExe), exeNameFor("keytool"))
	if !fileExistsInTest(keytool) {
		t.Logf("no sibling keytool to verify the listing; creation alone passed")
		return
	}
	out, err := exec.Command(keytool, "-list", "-keystore", keystorePath, "-storepass", "android").CombinedOutput()
	if err != nil {
		t.Fatalf("keytool -list on the generated keystore failed: %v\n%s", err, out)
	}
	if !strings.Contains(strings.ToLower(string(out)), "androidkey") {
		t.Fatalf("generated keystore must contain the AndroidKey entry, got:\n%s", out)
	}
	// Second call reuses the existing keystore.
	if err := ensureApkKeystore(tools, keystorePath, dir, nil); err != nil {
		t.Fatalf("ensureApkKeystore on an existing keystore must succeed: %v", err)
	}
}

func fileExistsInTest(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// U1: on Android, findBuildToolsJar also probes Termux's
// $PREFIX/share/java — where the apksigner package installs its
// jar — because LookPath("apksigner.jar") never matches it.
func TestFindBuildToolsJarAndroidPrefixShareJava(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, dir)
	prefix := filepath.Join(dir, "usr")
	jar := filepath.Join(prefix, "share", "java", "apksigner.jar")
	if err := os.MkdirAll(filepath.Dir(jar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jar, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", prefix)
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, err := findBuildToolsJar(fs, "apksigner.jar", "android")
	if err != nil {
		t.Fatalf("apksigner.jar under $PREFIX/share/java must resolve on Android: %v", err)
	}
	if got != jar {
		t.Errorf("apksigner.jar resolved to %q, want %q", got, jar)
	}
	// Without the jar anywhere, the failure names the jar.
	if err := os.Remove(jar); err != nil {
		t.Fatal(err)
	}
	if _, err := findBuildToolsJar(fs, "apksigner.jar", "android"); err == nil {
		t.Errorf("missing apksigner.jar must fail on Android")
	} else if !strings.Contains(err.Error(), "apksigner.jar") {
		t.Errorf("missing-jar error must name apksigner.jar: %v", err)
	}
}

// U3: the doctor's Termux-env probe resolves its java through the
// JVM bridge on Android (never PATH java) and through PATH java
// elsewhere.
func TestTermuxEnvJavaPath(t *testing.T) {
	// Build the fake java FIRST, while `go` is still on PATH
	// (see TestCheckTermuxEnv: emptying PATH first breaks the
	// fake-exe build).
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "java", fakeExeBehavior{Stderr: "openjdk version \"17.0.9\" 2023-10-17"})

	// Android with a bridge: the bridge, even with no java on PATH.
	t.Setenv("PATH", t.TempDir())
	if got, err := termuxEnvJavaPath("android", "/nativelib/libaixfy_jvm_runner.so"); err != nil || got != "/nativelib/libaixfy_jvm_runner.so" {
		t.Fatalf("android with a bridge = %q, %v; want the bridge path", got, err)
	}
	// Android without a bridge: a bridge error, not a PATH error.
	if _, err := termuxEnvJavaPath("android", ""); err == nil || !strings.Contains(err.Error(), "jvm-runner") {
		t.Fatalf("android without a bridge must fail naming the jvm-runner, got: %v", err)
	}
	// Desktop: PATH java, and an error when there is none.
	t.Setenv("PATH", binDir)
	got, err := termuxEnvJavaPath("linux", "")
	if err != nil {
		t.Fatalf("desktop with java on PATH must resolve: %v", err)
	}
	if got != filepath.Join(binDir, exeNameFor("java")) {
		t.Fatalf("desktop java resolved to %q, want the PATH one", got)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := termuxEnvJavaPath("linux", ""); err == nil {
		t.Fatalf("desktop with no java on PATH must fail")
	}
}

// U3 (doctor, Android branch): with a java that runs, the Android
// check probes the bridge and reports ok — it must never demand a
// Termux JDK install in the app.
func TestCheckTermuxEnvForAndroid(t *testing.T) {
	d := testDoctorCommand(t, t.TempDir())
	fullDir := t.TempDir()
	writeFakeExe(t, fullDir, "java", fakeExeBehavior{Stderr: "openjdk version \"17.0.9\" 2023-10-17"})
	writeFakeExe(t, fullDir, "clang", fakeExeBehavior{})
	writeFakeExe(t, fullDir, "cmake", fakeExeBehavior{})
	t.Setenv("JAVA_HOME", "")
	t.Setenv("AIXFY_JVM_RUNNER", "")
	t.Setenv("PATH", fullDir)
	check := d.checkTermuxEnvFor("android")
	if check.status != "ok" {
		t.Fatalf("android with a runnable bridge + native tools: expected ok, got %+v", check)
	}
	if strings.Contains(check.fix, "pkg install openjdk-17") {
		t.Fatalf("android check must never prescribe a Termux JDK install, got fix: %q", check.fix)
	}
}

// AIXFY_AAPT2 (2026-12-08): on Android, aapt2 checks the app-set env
// var first — <nativeLibraryDir>/libaapt2.so (TermuxSetup.env()), the
// native-lib seam — before the bundled build-tools / PATH probes.
// The file must exist and be executable; anything else falls through
// to the probes below, and the var is ignored for other tools and
// off Android entirely.
func TestFindBuildToolsBinaryAndroidAapt2Env(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, dir)
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	t.Setenv("AIXFY_AAPT2", "")
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// Unset (empty) falls through and fails, naming AIXFY_AAPT2.
	if _, err := findBuildToolsBinary(fs, "aapt2", "android"); err == nil {
		t.Errorf("aapt2 with no AIXFY_AAPT2 anywhere must fail on Android")
	} else if !strings.Contains(err.Error(), "AIXFY_AAPT2") {
		t.Errorf("aapt2 failure must name AIXFY_AAPT2: %v", err)
	}
	// An existing executable file wins.
	aapt2 := filepath.Join(dir, "libaapt2.so")
	if err := os.WriteFile(aapt2, []byte("x"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_AAPT2", aapt2)
	got, err := findBuildToolsBinary(fs, "aapt2", "android")
	if err != nil {
		t.Fatalf("AIXFY_AAPT2 pointing at an executable aapt2 must resolve: %v", err)
	}
	if got != aapt2 {
		t.Errorf("aapt2 resolved to %q, want %q", got, aapt2)
	}
	// A missing target falls through and fails.
	t.Setenv("AIXFY_AAPT2", filepath.Join(dir, "nope.so"))
	if _, err := findBuildToolsBinary(fs, "aapt2", "android"); err == nil {
		t.Errorf("AIXFY_AAPT2 pointing at a missing file must fall through and fail")
	}
	// A non-executable file falls through too.
	plain := filepath.Join(dir, "plain.so")
	if err := os.WriteFile(plain, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_AAPT2", plain)
	if _, err := findBuildToolsBinary(fs, "aapt2", "android"); err == nil {
		t.Errorf("AIXFY_AAPT2 pointing at a non-executable file must fall through and fail")
	}
	// Other tools never consult the var.
	t.Setenv("AIXFY_AAPT2", aapt2)
	if got, err := findBuildToolsBinary(fs, "zipalign", "android"); err == nil {
		t.Errorf("AIXFY_AAPT2 must be ignored for zipalign, got %q", got)
	}
	// Off Android the var is ignored as well.
	if got, err := findBuildToolsBinary(fs, "aapt2", "linux"); err == nil {
		t.Errorf("AIXFY_AAPT2 must be ignored off Android, got %q", got)
	}
}

// Bundled build-tools (2026-12-08): a build-tools/<ver>/lib/
// apksigner.jar in the tool tree resolves on Android — and wins over
// $PREFIX/share/java — so `aixfy apk` signs with the jar release.sh
// bundles into the app instead of depending on apt having installed
// the apksigner package.
func TestFindBuildToolsJarAndroidBundledBuildTools(t *testing.T) {
	dir := t.TempDir()
	setTestHome(t, dir)
	// The dir must count as a tool tree for ResolveLibPath.
	if err := os.MkdirAll(filepath.Join(dir, "platform"), 0755); err != nil {
		t.Fatal(err)
	}
	bundled := filepath.Join(dir, "build-tools", "36.0.0", "lib", "apksigner.jar")
	if err := os.MkdirAll(filepath.Dir(bundled), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundled, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(dir, "usr")
	prefixJar := filepath.Join(prefix, "share", "java", "apksigner.jar")
	if err := os.MkdirAll(filepath.Dir(prefixJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prefixJar, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PREFIX", prefix)
	t.Setenv("PATH", filepath.Join(dir, "nopath"))
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	got, err := findBuildToolsJar(fs, "apksigner.jar", "android")
	if err != nil {
		t.Fatalf("bundled build-tools apksigner.jar must resolve on Android: %v", err)
	}
	if got != bundled {
		t.Errorf("apksigner.jar resolved to %q, want the bundled %q", got, bundled)
	}
	// Without the bundled jar the $PREFIX one is still found.
	if err := os.Remove(bundled); err != nil {
		t.Fatal(err)
	}
	got, err = findBuildToolsJar(fs, "apksigner.jar", "android")
	if err != nil {
		t.Fatalf("apksigner.jar under $PREFIX/share/java must resolve once the bundled jar is gone: %v", err)
	}
	if got != prefixJar {
		t.Errorf("apksigner.jar resolved to %q, want %q", got, prefixJar)
	}
	// With neither, the failure names the jar.
	if err := os.Remove(prefixJar); err != nil {
		t.Fatal(err)
	}
	if _, err := findBuildToolsJar(fs, "apksigner.jar", "android"); err == nil {
		t.Errorf("missing apksigner.jar must fail on Android")
	} else if !strings.Contains(err.Error(), "apksigner.jar") {
		t.Errorf("missing-jar error must name apksigner.jar: %v", err)
	}
}

// TestApkAapt2Env: on the phone the aapt2 child gets LD_LIBRARY_PATH
// with the closure dir first (AIXFY_AAPT2_LIBS) and the ambient value
// after it -- as ONE entry, not two, because the loader reads the
// first LD_LIBRARY_PATH it sees. On desktop (unset) the environment
// is the plain one: no LD_LIBRARY_PATH is invented.
func TestApkAapt2Env(t *testing.T) {
	t.Setenv("AIXFY_AAPT2_LIBS", "/files/usr/lib/aapt2")
	t.Setenv("LD_LIBRARY_PATH", "/files/usr/lib")
	env := apkAapt2Env([]string{"TMPDIR=/tmp/work"})
	ld := ""
	count := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "LD_LIBRARY_PATH=") {
			ld = strings.TrimPrefix(kv, "LD_LIBRARY_PATH=")
			count++
		}
	}
	if count != 1 {
		t.Fatalf("aapt2 env holds %d LD_LIBRARY_PATH entries, want exactly 1", count)
	}
	if ld != "/files/usr/lib/aapt2:/files/usr/lib" {
		t.Errorf("LD_LIBRARY_PATH = %q, want the closure dir first, then the ambient value", ld)
	}
	found := false
	for _, kv := range env {
		if kv == "TMPDIR=/tmp/work" {
			found = true
		}
	}
	if !found {
		t.Error("javaEnv entries must survive into the aapt2 env")
	}

	t.Setenv("AIXFY_AAPT2_LIBS", "")
	t.Setenv("LD_LIBRARY_PATH", "/files/usr/lib")
	env = apkAapt2Env(nil)
	ld = ""
	count = 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "LD_LIBRARY_PATH=") {
			ld = strings.TrimPrefix(kv, "LD_LIBRARY_PATH=")
			count++
		}
	}
	if count != 1 || ld != "/files/usr/lib" {
		t.Errorf("unset AIXFY_AAPT2_LIBS must keep the ambient LD_LIBRARY_PATH untouched, got %d entries %q", count, ld)
	}
}
