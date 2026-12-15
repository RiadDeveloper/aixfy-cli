package commands

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// makeTestJar writes a jar with one empty entry per class name and
// returns its path.
func makeTestClassJar(t *testing.T, classes ...string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.jar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test jar: %v", err)
	}
	zw := zip.NewWriter(f)
	for _, cls := range classes {
		w, err := zw.Create(cls)
		if err != nil {
			t.Fatalf("create entry %s: %v", cls, err)
		}
		if _, err := w.Write([]byte("fake-class-bytes")); err != nil {
			t.Fatalf("write entry %s: %v", cls, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test jar: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test jar file: %v", err)
	}
	return path
}

func newTestBuildCommand() *BuildCommand {
	return &BuildCommand{lgr: services.NewLogger()}
}

// TestDedupBoundary: a jar that is 90% duplicate but keeps 10% unique
// classes must be KEPT (the old >90% rule dropped it and lost those
// classes); a jar that is 100% duplicate is dropped.
func TestDeduplicateClasspathJarsBoundary(t *testing.T) {
	bc := newTestBuildCommand()
	// 10 classes in the first jar.
	var first []string
	for i := 0; i < 10; i++ {
		first = append(first, filepath.Join("com", "example", "A"+string(rune('0'+i))+".class"))
	}
	jarA := makeTestClassJar(t, first...)
	// 9 duplicates + 1 unique class: 90% overlap, must be kept.
	almost := append(append([]string{}, first[:9]...), "com/example/Unique.class")
	jarB := makeTestClassJar(t, almost...)
	// 100% duplicate: must be dropped.
	jarC := makeTestClassJar(t, first...)

	got := bc.deduplicateClasspathJars([]string{jarA, jarB, jarC})
	if len(got) != 2 || got[0] != jarA || got[1] != jarB {
		t.Fatalf("expected [jarA jarB] (90%%-overlap jar kept, 100%% jar dropped), got %v", got)
	}
}

// TestDedupeClasspathJarsMirrorBoundary is the same boundary for the
// ide.go mirror: the two implementations must stay identical.
func TestDedupeClasspathJarsMirrorBoundary(t *testing.T) {
	var first []string
	for i := 0; i < 10; i++ {
		first = append(first, filepath.Join("com", "example", "A"+string(rune('0'+i))+".class"))
	}
	jarA := makeTestClassJar(t, first...)
	almost := append(append([]string{}, first[:9]...), "com/example/Unique.class")
	jarB := makeTestClassJar(t, almost...)
	jarC := makeTestClassJar(t, first...)

	got := dedupeClasspathJars(nil, []string{jarA, jarB, jarC})
	if len(got) != 2 || got[0] != jarA || got[1] != jarB {
		t.Fatalf("mirror: expected [jarA jarB], got %v", got)
	}
}

// TestFilterJarsAgainstLibJarBoundary: a jar overlapping android.jar
// by 10% (1 of 10 classes) must be KEPT — the old >10% rule dropped
// it and lost its 9 unique classes.
func TestFilterJarsAgainstLibJarBoundary(t *testing.T) {
	bc := newTestBuildCommand()
	var libClasses []string
	for i := 0; i < 10; i++ {
		libClasses = append(libClasses, filepath.Join("android", "A"+string(rune('0'+i))+".class"))
	}
	libJar := makeTestClassJar(t, libClasses...)
	// 1 overlapping class + 9 unique: must be kept.
	partial := append([]string{"android/A0.class"}, []string{
		"com/example/U0.class", "com/example/U1.class", "com/example/U2.class",
		"com/example/U3.class", "com/example/U4.class", "com/example/U5.class",
		"com/example/U6.class", "com/example/U7.class", "com/example/U8.class",
	}...)
	jarB := makeTestClassJar(t, partial...)
	// Fully shadowed: must be dropped.
	jarC := makeTestClassJar(t, libClasses[:5]...)

	got := bc.filterJarsAgainstLibJar([]string{jarB, jarC}, libJar)
	if len(got) != 1 || got[0] != jarB {
		t.Fatalf("expected [jarB] (10%%-overlap jar kept, fully-shadowed jar dropped), got %v", got)
	}
}

// TestGetManifestClasses verifies relative-name expansion and the
// extra element types (activity-alias, instrumentation, application
// android:name, parentActivityName, targetActivity).
func TestGetManifestClasses(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <instrumentation android:name=".TestRunner" android:targetPackage="com.example.app" />
    <application android:name=".MyApp">
        <activity android:name=".MainActivity" android:parentActivityName="com.example.app.ParentActivity" />
        <activity-alias android:name="AliasActivity" android:targetActivity=".MainActivity" />
        <service android:name="com.example.app.MyService" />
        <receiver android:name=".MyReceiver" />
        <provider android:name="MyProvider" />
    </application>
</manifest>`
	if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	got, err := bc.getManifestClasses()
	if err != nil {
		t.Fatalf("getManifestClasses: %v", err)
	}
	want := []string{
		"com.example.app.MyApp",
		"com.example.app.MainActivity",
		"com.example.app.ParentActivity",
		"com.example.app.AliasActivity",
		"com.example.app.MainActivity",
		"com.example.app.MyService",
		"com.example.app.MyReceiver",
		"com.example.app.MyProvider",
		"com.example.app.TestRunner",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d classes %v, got %v", len(want), want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("class %d: expected %q, got %q", i, want[i], got[i])
		}
	}
	for _, c := range got {
		if strings.HasPrefix(c, ".") {
			t.Errorf("unexpanded relative name in keep list: %q", c)
		}
	}
}

// TestNormalizeArgs checks the known-flag-only rewrite: combined
// short flags and positional values starting with "-" are left alone.
func TestNormalizeArgs(t *testing.T) {
	cases := []struct {
		in, want []string
	}{
		{[]string{"aixfy", "build", "-debug"}, []string{"aixfy", "build", "--debug"}},
		{[]string{"aixfy", "build", "-minSdk=24"}, []string{"aixfy", "build", "--minSdk=24"}},
		{[]string{"aixfy", "build", "-vd"}, []string{"aixfy", "build", "-vd"}},
		{[]string{"aixfy", "build", "-d"}, []string{"aixfy", "build", "-d"}},
		{[]string{"aixfy", "create", "MyExt", "-unknown"}, []string{"aixfy", "create", "MyExt", "-unknown"}},
		{[]string{"aixfy", "build", "--", "-debug"}, []string{"aixfy", "build", "--", "-debug"}},
		{[]string{"aixfy", "build", "--color=false"}, []string{"aixfy", "build", "--color=false"}},
		{[]string{"aixfy", "upgrade", "-to", "1.0.1"}, []string{"aixfy", "upgrade", "--to", "1.0.1"}},
		{[]string{"aixfy", "upgrade", "-to=v1.0.1"}, []string{"aixfy", "upgrade", "--to=v1.0.1"}},
		// P2 T1 1a: -no-upgrade-check is a real long flag, so it must
		// normalize like the others.
		{[]string{"aixfy", "sync", "-no-upgrade-check"}, []string{"aixfy", "sync", "--no-upgrade-check"}},
		{[]string{"aixfy", "sync", "build", "-no-upgrade-check"}, []string{"aixfy", "sync", "build", "--no-upgrade-check"}},
	}
	for _, c := range cases {
		got := normalizeArgs(c.in)
		if len(got) != len(c.want) {
			t.Errorf("normalizeArgs(%v) = %v, want %v", c.in, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("normalizeArgs(%v) = %v, want %v", c.in, got, c.want)
				break
			}
		}
	}
}

// TestIncrementComponentVersionsFilename checks that the returned
// version is the bumped one (the .aix filename must use it, not the
// pre-bump aixfy.yml version).
func TestIncrementComponentVersionsFilename(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	infos := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(infos), 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "2" {
		t.Fatalf("expected bumped version %q, got %q", "2", ver)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "components.json"))
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	if !strings.Contains(string(data), `"version": 2`) {
		t.Fatalf("components.json was not bumped: %s", data)
	}
}

// TestIncrementComponentVersionsCumulative checks the P1-1 fix: the
// processor regenerates components.json from the base version on
// every build, so without the last-built version as a floor the bump
// always yields base+1 (1 -> 2, 2, 2, ...). With a last build at
// version 5, a fresh version 1 must bump to 6, not 2.
// A8-02: the floor is the recorded COMPONENT version, not the
// package version — the record here carries package version "1.0"
// alongside component version 5, and the bump must still count
// from 5.
func TestIncrementComponentVersionsCumulative(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": 1}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	if err := buildstate.WriteLastBuild(fs, buildstate.LastBuild{Version: "1.0", ComponentVersion: "5", Fingerprint: "x"}); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	ver, _, err := bc.incrementComponentVersions("1.0")
	if err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	if ver != "6" {
		t.Fatalf("expected cumulative bumped version %q, got %q", "6", ver)
	}
}

// TestCompareVersions pins the dotted-numeric ordering used by the
// auto_version floor.
func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1", "2", -1}, {"2", "2", 0}, {"2", "1", 1},
		{"1.10", "1.9", 1}, {"1.9", "1.10", -1},
		{"1.0", "1", 1}, {"1", "1.0", -1},
		{"1.0-beta", "1.0", 1},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Fatalf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// TestCopyFileAtomic: a copy that fails midway must not truncate the
// destination (the previous good file stays intact).
func TestCopyFileAtomic(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst.jar")
	if err := os.WriteFile(dst, []byte("previous-good"), 0644); err != nil {
		t.Fatalf("write dst: %v", err)
	}
	// Missing source: copyFile must fail and leave dst untouched.
	if err := copyFile(filepath.Join(dir, "missing.jar"), dst); err == nil {
		t.Fatalf("expected copyFile to fail for a missing source")
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(data) != "previous-good" {
		t.Fatalf("failed copy corrupted the destination: %q", data)
	}
	// A successful copy replaces the destination.
	src := filepath.Join(dir, "src.jar")
	if err := os.WriteFile(src, []byte("new-content"), 0644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	data, err = os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read dst: %v", err)
	}
	if string(data) != "new-content" {
		t.Fatalf("successful copy wrote %q", data)
	}
}

// TestCopyFilePreservesExecBits verifies the P1-1 fix: copyFile used
// to chmod every copy to 0644, stripping the exec bit off executable
// tool files (tools/aixfy-jvm-runner) on upgrade install and rollback.
func TestCopyFilePreservesExecBits(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "runner")
	if err := os.WriteFile(src, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("write src: %v", err)
	}
	dst := filepath.Join(dir, "dst-runner")
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat dst: %v", err)
	}
	// Windows has no Unix permission bits — no exec bit exists
	// there, so a copied file's mode always reads back 0666.
	// The exec-bit assertion only runs on Unix; the content
	// check below runs everywhere.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0 {
		t.Fatalf("copyFile stripped the exec bit: dst mode %o, want executable", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(dst); string(data) != "#!/bin/sh\n" {
		t.Fatalf("copied content = %q", data)
	}
	// A plain file stays 0644.
	plain := filepath.Join(dir, "plain.jar")
	if err := os.WriteFile(plain, []byte("jar"), 0644); err != nil {
		t.Fatalf("write plain: %v", err)
	}
	plainDst := filepath.Join(dir, "plain-dst.jar")
	if err := copyFile(plain, plainDst); err != nil {
		t.Fatalf("copyFile plain: %v", err)
	}
	if info, err := os.Stat(plainDst); err != nil {
		t.Fatalf("stat plain dst: %v", err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0644 {
		t.Fatalf("plain copy mode %o, want 0644", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(plainDst); string(data) != "jar" {
		t.Fatalf("plain copy content = %q", data)
	}
}

// TestGatherProguardRulesKeepsUmpAndAdsIdentifier verifies the tool
// keeps Google's UMP consent SDK and the Advertising ID client: R8
// drops them even though extension code calls them directly (their
// AARs ship no keep rule for their own API), so without these rules
// the Consent component and the auto test-device ID silently do
// nothing at runtime (AdMob, 2026-11-20).
func TestGatherProguardRulesKeepsUmpAndAdsIdentifier(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	cfg := &config.Config{CollectRules: false}
	rules, err := bc.gatherProguardRules(cfg, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	for _, want := range []string{
		"-keep class com.google.android.ump.** { *; }",
		"-keep class com.google.android.gms.ads.identifier.** { *; }",
		"-keep class com.google.android.gms.ads.preload.** { *; }",
		"-keep class com.google.android.gms.ads.interstitial.InterstitialAdPreloader { *; }",
		"-keep class com.google.android.gms.ads.rewarded.RewardedAdPreloader { *; }",
		"-keep class com.google.android.gms.ads.appopen.AppOpenAdPreloader { *; }",
		"-keep class com.google.android.gms.ads.rewarded.ServerSideVerificationOptions { *; }",
		"-keep class com.google.android.gms.ads.AdValue { *; }",
		"-keep class com.google.android.gms.ads.OnPaidEventListener { *; }",
		"-keep class com.google.android.gms.ads.ResponseInfo { *; }",
		"-keep class com.google.android.gms.ads.AdapterResponseInfo { *; }",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("gatherProguardRules missing %q;\n got:\n%s", want, joined)
		}
	}
}

// FP2-1: a src/proguard-rules.pro that exists but cannot be read
// (here: a directory of that name — ReadFile fails even as root,
// where chmod 000 would not) used to be swallowed: the shrinker
// ran without the author's keep rules and the build exited 0.
// Now gatherProguardRules fails loudly instead.
func TestGatherProguardRulesUnreadableLocalRulesFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.SrcDir(), "proguard-rules.pro"), 0755); err != nil {
		t.Fatalf("mkdir proguard-rules.pro dir: %v", err)
	}
	if _, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil); err == nil {
		t.Fatalf("gatherProguardRules with an unreadable src/proguard-rules.pro should fail, got nil error")
	}
}

// FP2-1 (happy path): a readable src/proguard-rules.pro is still
// appended to the rule set verbatim.
func TestGatherProguardRulesLocalRulesIncluded(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "proguard-rules.pro"), []byte("-keep class com.example.KeepMe { *; }\n"), 0644); err != nil {
		t.Fatalf("write proguard-rules.pro: %v", err)
	}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if !strings.Contains(strings.Join(rules, "\n"), "-keep class com.example.KeepMe { *; }") {
		t.Errorf("gatherProguardRules missing local keep rule; got:\n%s", strings.Join(rules, "\n"))
	}
}

// J12 (2026-11-22): error_prone_annotations arrives transitively
// via guava's listenablefuture in the appcompat/material tree, and
// its IncompatibleModifiers / RequiredModifiers annotations reference
// javax.lang.model.element.Modifier — a JDK compiler API that never
// exists in android.jar — so ProGuard refused to run ("Please
// correct the above warnings first"). The annotations are
// compile-time-only, so the reference is silenced like the other
// optional references in gatherProguardRules.
func TestGatherProguardRulesDontwarnErrorProne(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	cfg := &config.Config{CollectRules: false}
	rules, err := bc.gatherProguardRules(cfg, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	if !strings.Contains(joined, "-dontwarn com.google.errorprone.**") {
		t.Errorf("gatherProguardRules missing %q;\n got:\n%s", "-dontwarn com.google.errorprone.**", joined)
	}
}

// A4-L2: the reflect detector behind the strip hatch and the
// ProGuard keep rules — a jar counts when it carries a
// kotlin-reflect implementation class (jvm/internal or full); the
// stdlib's own kotlin/reflect interfaces do not count, and an
// unreadable jar counts as no-reflect.
func TestRefOnlyHasKotlinReflect(t *testing.T) {
	bc := &BuildCommand{}
	if bc.refOnlyHasKotlinReflect() {
		t.Fatal("empty refOnlyJars must not report reflect")
	}
	plain := makeTestClassJar(t, "com/example/Plain.class", "kotlin/reflect/KClass.class")
	bc.refOnlyJars = []string{plain}
	if bc.refOnlyHasKotlinReflect() {
		t.Fatal("a ship-whole jar with only the stdlib's kotlin/reflect interfaces must not report reflect")
	}
	reflect := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc.refOnlyJars = []string{plain, reflect}
	if !bc.refOnlyHasKotlinReflect() {
		t.Fatal("a ship-whole jar with kotlin/reflect/jvm/internal must report reflect")
	}
	full := makeTestClassJar(t, "kotlin/reflect/full/KClasses.class")
	bc.refOnlyJars = []string{full}
	if !bc.refOnlyHasKotlinReflect() {
		t.Fatal("a ship-whole jar with kotlin/reflect/full must report reflect")
	}
	bc.refOnlyJars = []string{filepath.Join(t.TempDir(), "missing.jar")}
	if bc.refOnlyHasKotlinReflect() {
		t.Fatal("an unreadable ship-whole jar must not report reflect")
	}
}

// A4-L2: kotlin-reflect shipping whole (shared_deps / resource AAR
// shipped as-is) must keep the @Metadata rules even when
// keepKotlin is false — the merged jar's Kotlin classes then came
// only from the stdlib fallback, so the flip never fired, but
// ProGuard still strips their @Metadata by default while a working
// reflect implementation ships in the same .aix.
func TestGatherProguardRulesKeepsKotlinMetadataWhenReflectShipsWhole(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	reflectJar := makeTestClassJar(t, "kotlin/reflect/jvm/internal/ReflectionFactory.class")
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc.refOnlyJars = []string{reflectJar}
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	for _, want := range []string{
		"-keepattributes RuntimeVisibleAnnotations",
		"-keep class kotlin.Metadata { *; }",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("gatherProguardRules missing %q with reflect in a ship-whole jar;\n got:\n%s", want, joined)
		}
	}
	// Negative: a ship-whole jar without reflect adds nothing
	// when keepKotlin is false.
	plainJar := makeTestClassJar(t, "com/example/Plain.class")
	bc2 := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	bc2.refOnlyJars = []string{plainJar}
	rules2, err := bc2.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	if strings.Contains(strings.Join(rules2, "\n"), "-keep class kotlin.Metadata") {
		t.Errorf("gatherProguardRules kept kotlin.Metadata with no reflect anywhere and keepKotlin false;\n got:\n%s", strings.Join(rules2, "\n"))
	}
}

// R3-P1-1: with no dependency manifests the extension's own manifest
// components must still get keep rules. getManifestClasses falls back
// to src/AndroidManifest.xml when no merged manifest exists, and
// collects the application-level class attributes (backupAgent,
// manageSpaceActivity, appComponentFactory) that rewriteManifestXML
// already treats as class names.
func TestGetManifestClassesFallbackToSrcManifest(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	// Only the extension's own manifest exists: no merged manifest
	// in the build dir (the no-dependency case).
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MyApp" android:backupAgent=".MyBackupAgent" android:manageSpaceActivity=".ManageSpace" android:appComponentFactory="com.example.app.MyFactory">
        <activity android:name=".MainActivity" />
        <service android:name="com.example.app.MyService" />
    </application>
</manifest>`
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
		t.Fatalf("write src manifest: %v", err)
	}
	got, err := bc.getManifestClasses()
	if err != nil {
		t.Fatalf("getManifestClasses via src fallback: %v", err)
	}
	want := []string{
		"com.example.app.MyApp",
		"com.example.app.MyBackupAgent",
		"com.example.app.ManageSpace",
		"com.example.app.MyFactory",
		"com.example.app.MainActivity",
		"com.example.app.MyService",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d classes %v, got %v", len(want), want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("class %d: expected %q, got %q", i, want[i], got[i])
		}
	}
	// And the keep rules actually carry them: this is the rule set
	// ProGuard/R8 runs with.
	rules, err := bc.gatherProguardRules(&config.Config{CollectRules: false}, "", nil)
	if err != nil {
		t.Fatalf("gatherProguardRules: %v", err)
	}
	joined := strings.Join(rules, "\n")
	for _, cls := range want {
		rule := "-keep class " + cls + " { *; }"
		if !strings.Contains(joined, rule) {
			t.Errorf("gatherProguardRules missing %q", rule)
		}
	}
}

// R3-P1-1: the same application-level class attributes are collected
// from the merged manifest too, not only via the src fallback.
func TestGetManifestClassesApplicationAttrs(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:backupAgent="BackupAgent" android:appComponentFactory=".Factory">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	got, err := bc.getManifestClasses()
	if err != nil {
		t.Fatalf("getManifestClasses: %v", err)
	}
	want := []string{
		"com.example.app.BackupAgent",
		"com.example.app.Factory",
		"com.example.app.MainActivity",
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d classes %v, got %v", len(want), want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("class %d: expected %q, got %q", i, want[i], got[i])
		}
	}
}

// TestGetManifestClassesMissingManifestFails (A-P2-3): with no
// merged manifest and no source manifest, getManifestClasses must
// fail loudly — returning nil used to drop every component from
// the keep rules and let the manifest-class check pass vacuously.
func TestGetManifestClassesMissingManifestFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if classes, err := bc.getManifestClasses(); err == nil {
		t.Fatalf("getManifestClasses with no manifest at all: got %v, nil error — want a loud failure", classes)
	} else {
		t.Logf("getManifestClasses failed loudly as required: %v", err)
	}
}

// TestGetManifestClassesMalformedManifestFails (A-P2-3): a merged
// manifest that does not parse must fail loudly, not return nil.
func TestGetManifestClassesMalformedManifestFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"), []byte(`<manifest><application><activity name="x"></application>`), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if classes, err := bc.getManifestClasses(); err == nil {
		t.Fatalf("getManifestClasses with a malformed manifest: got %v, nil error — want a loud failure", classes)
	} else {
		t.Logf("getManifestClasses failed loudly as required: %v", err)
	}
}

// TestGetManifestClassesEmptyManifestOK (A-P2-3): a manifest that
// parses but declares no components is legitimate — empty list,
// no error. Only a missing or malformed manifest fails.
func TestGetManifestClassesEmptyManifestOK(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application />
</manifest>`
	if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	classes, err := bc.getManifestClasses()
	if err != nil {
		t.Fatalf("getManifestClasses with a component-less manifest: %v — want empty, nil error", err)
	}
	if len(classes) != 0 {
		t.Fatalf("getManifestClasses with a component-less manifest: got %v, want empty", classes)
	}
}

// R3-P1-2: a corrupt component_build_infos.json must fail the version
// bump instead of being silently skipped (which shipped components.json
// at N+1 with the infos still at N).
func TestIncrementComponentVersionsInfosFailure(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(`[{"type": "com.example.Foo", "version": 1}]`), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(`[{"type": "com.example.Foo", "version": 1`), 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	if _, _, err := bc.incrementComponentVersions("1.0"); err == nil {
		t.Fatal("corrupt component_build_infos.json must fail the version bump, got nil error")
	}
}

// R3-P1-2: the happy path still bumps both files together.
func TestIncrementComponentVersionsBumpsInfos(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(`[{"type": "com.example.Foo", "version": 1}]`), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"), []byte(`[{"type": "com.example.Foo", "version": 1}]`), 0644); err != nil {
		t.Fatalf("write build infos: %v", err)
	}
	if _, _, err := bc.incrementComponentVersions("1.0"); err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"))
	if err != nil {
		t.Fatalf("read build infos: %v", err)
	}
	if !strings.Contains(string(data), `"version": 2`) {
		t.Fatalf("component_build_infos.json was not bumped: %s", data)
	}
}

// P2-01 (audit 2026-11-23 CLI): contradictory shrinker /
// resolver choices used to be resolved by a silent if/else
// precedence — `build -r -s` ran R8 and dropped ProGuard, and
// `build --gradle --maven` picked Gradle (only when a sync ran,
// so the same command rejected one day and silently picked
// Gradle the next). All three now fail loudly at the top of
// Run, before any work starts. The rejection fires before the
// sync, so these tests need no tool tree, no JDK tools and no
// network — just a parseable aixfy.yml.
func TestBuildRejectsConflictingShrinkerAndResolver(t *testing.T) {
	cases := []struct {
		name   string
		yml    string
		pg, r8 bool
		gradle bool
		maven  bool
		needle string
	}{
		{
			name:   "proguard plus r8 flags",
			yml:    "name: P201Test\n",
			pg:     true,
			r8:     true,
			needle: "--proguard (-r) and --r8 (-s) cannot be combined",
		},
		{
			name:   "gradle plus maven flags",
			yml:    "name: P201Test\n",
			gradle: true,
			maven:  true,
			needle: "--gradle and --maven cannot be combined",
		},
		{
			name:   "R8 and proguard both on in aixfy.yml",
			yml:    "name: P201Test\nR8: true\nproguard: true\n",
			needle: "aixfy.yml sets both R8: true and proguard: true",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(tc.yml), 0644); err != nil {
				t.Fatal(err)
			}
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			bc := NewBuildCommand(fs, services.NewLogger(), lib)
			var code int
			_, errOut := captureStdoutStderr(t, func() {
				// Run(debug, proguard, r8, zipOptimize, r8Dex,
				// blocks, keepManifest, gradle, maven, minSdk, kt,
				// versionedAix, alphabetical).
				code = bc.Run(false, tc.pg, tc.r8, false, false, false, false, tc.gradle, tc.maven, 0, false, false, false)
			})
			if code == 0 {
				t.Fatalf("build with %s succeeded, want a loud rejection", tc.name)
			}
			if !strings.Contains(errOut, tc.needle) {
				t.Fatalf("build output does not name the conflict %q; stderr was:\n%s", tc.needle, errOut)
			}
		})
	}
}

// P2-06 (audit 2026-11-23 CLI): a --minSdk override used to
// escape the validation aixfy.yml values get — --minSdk -1 was
// silently ignored and --minSdk 99 sailed past the 1-37 range
// check, because LoadConfig validates before the override is
// applied and nothing re-validated after. Both now fail loudly
// at the top of Run. The rejection fires before the sync, so
// these tests need no tool tree, no JDK tools and no network.
func TestBuildRejectsOutOfRangeMinSdk(t *testing.T) {
	for _, minSdk := range []int{-1, 99, 1000} {
		t.Run(fmt.Sprintf("minSdk %d", minSdk), func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: P206Test\n"), 0644); err != nil {
				t.Fatal(err)
			}
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			bc := NewBuildCommand(fs, services.NewLogger(), lib)
			var code int
			_, errOut := captureStdoutStderr(t, func() {
				code = bc.Run(false, false, false, false, false, false, false, false, false, minSdk, false, false, false)
			})
			if code == 0 {
				t.Fatalf("build --minSdk %d succeeded, want a loud rejection", minSdk)
			}
			// The message carries the value: "--minSdk 99 is out
			// of range (1-37)".
			if !strings.Contains(errOut, "is out of range (1-37)") {
				t.Fatalf("build --minSdk %d output does not name the range; stderr was:\n%s", minSdk, errOut)
			}
		})
	}
}

// minSdkFlagError covers the case Run cannot see: the flag
// defaults to 0 ("not passed"), so only the command wiring —
// via cmd.Flags().Changed("minSdk") — can tell an explicit
// --minSdk 0 from an unset flag. 0 is not an API level, so an
// explicit 0 is an error; an unset flag is fine.
func TestMinSdkFlagError(t *testing.T) {
	cases := []struct {
		changed bool
		value   int
		wantErr bool
	}{
		{changed: false, value: 0, wantErr: false},
		{changed: true, value: 24, wantErr: false},
		{changed: true, value: 1, wantErr: false},
		{changed: true, value: 37, wantErr: false},
		{changed: true, value: 0, wantErr: true},
		{changed: true, value: -1, wantErr: true},
		{changed: true, value: 99, wantErr: true},
	}
	for _, tc := range cases {
		err := minSdkFlagError(tc.changed, tc.value)
		if tc.wantErr && err == nil {
			t.Errorf("minSdkFlagError(changed=%v, value=%d) = nil, want an error", tc.changed, tc.value)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("minSdkFlagError(changed=%v, value=%d) = %v, want nil", tc.changed, tc.value, err)
		}
	}
}

// P2-08 (audit 2026-11-23 CLI): --keep-manifest is a dead flag
// — manifest classes are always kept (gatherProguardRules), so
// it cannot change the output — yet it sat in the build
// fingerprint, so toggling it forced a full rebuild for a flag
// documented as a no-op. It is no longer fingerprinted
// (KeepManifest is gone from FingerprintOptions) and stays only
// as an accepted compatibility alias that warns loudly when
// passed. This test pins the warning; the fingerprint side is
// pinned structurally (there is no field left to set) and live
// by building twice, plain then --keep-manifest, and seeing the
// "up to date" skip.
func TestBuildKeepManifestWarnsDeprecated(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: P208Test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	bc := NewBuildCommand(fs, services.NewLogger(), lib)
	out := captureStdout(t, func() {
		// The run fails later (no sources, no synced deps) —
		// the warning prints at the top of Run, before that.
		// keepManifest is the 7th argument.
		_ = bc.Run(false, false, false, false, false, false, true, false, false, 0, false, false, false)
	})
	if !strings.Contains(out, "--keep-manifest is deprecated") {
		t.Fatalf("build --keep-manifest printed no deprecation warning; output was:\n%s", out)
	}
}

// testPreCompileProject builds a minimal project dir with one Java
// source file and returns a BuildCommand wired to it.
func testPreCompileProject(t *testing.T, javaSrc string) (*BuildCommand, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: 'Test'\nversion: '1.0'\nmin_sdk: 21\n"), 0644); err != nil {
		t.Fatalf("write aixfy.yml: %v", err)
	}
	srcDir := filepath.Join(dir, "src", "com", "example", "dup")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Dup.java"), []byte(javaSrc), 0644); err != nil {
		t.Fatalf("write Dup.java: %v", err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cfg, err := config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}, cfg
}

const dupBlockJavaSrc = `package com.example.dup;
public class Dup extends AndroidNonvisibleComponent {
  @SimpleFunction(description = "Does it.")
  public void DoIt() {}
  @SimpleFunction(description = "Does it again.")
  public void DoIt() {}
}
`

const cleanBlockJavaSrc = `package com.example.dup;
public class Dup extends AndroidNonvisibleComponent {
  @SimpleFunction(description = "Does it.")
  public void DoIt() {}
}
`

// TestRunPreCompileChecksRunsWithoutFingerprint (A-P2-2): the
// pre-compile analyzer must run even when the fingerprint could not
// be computed — a fingerprint error used to skip the whole check,
// so a duplicate block sailed through to the compiler. The
// fingerprint only feeds the version-bump rule, which degrades
// gracefully on an empty fingerprint.
func TestRunPreCompileChecksRunsWithoutFingerprint(t *testing.T) {
	bc, cfg := testPreCompileProject(t, dupBlockJavaSrc)
	if !bc.runPreCompileChecks(cfg, "", errors.New("simulated fingerprint failure")) {
		t.Fatalf("runPreCompileChecks with a fingerprint error returned false — the analyzer did not run, the duplicate block was missed")
	}
	// Same sources, valid fingerprint: still fails, as before.
	if !bc.runPreCompileChecks(cfg, "deadbeef", nil) {
		t.Fatalf("runPreCompileChecks with a valid fingerprint missed the duplicate block")
	}
}

// TestRunPreCompileChecksCleanWithoutFingerprint is the control: a
// clean source with a fingerprint error runs the analyzer and finds
// nothing — the empty fingerprint must not itself error or panic.
func TestRunPreCompileChecksCleanWithoutFingerprint(t *testing.T) {
	bc, cfg := testPreCompileProject(t, cleanBlockJavaSrc)
	if bc.runPreCompileChecks(cfg, "", errors.New("simulated fingerprint failure")) {
		t.Fatalf("runPreCompileChecks on a clean source with a fingerprint error reported a failure")
	}
}

// TestCopyLicenseMissingFails (A-P2-4): a configured license file
// that does not exist must fail loudly — it used to return nil and
// ship an .aix without the license the author configured.
func TestCopyLicenseMissingFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyLicense(&config.Config{License: "LICENSE.txt"}); err == nil {
		t.Fatalf("copyLicense with a missing configured license file: want an error, got nil")
	} else {
		t.Logf("copyLicense failed loudly as required: %v", err)
	}
	// Empty license and URL licenses are still fine (nothing to copy).
	if err := bc.copyLicense(&config.Config{}); err != nil {
		t.Fatalf("copyLicense with no license configured: %v", err)
	}
	if err := bc.copyLicense(&config.Config{License: "https://example.com/LICENSE"}); err != nil {
		t.Fatalf("copyLicense with a URL license: %v", err)
	}
}

// TestCopyLicenseCopiesFile (A-P2-4): the control — a configured
// license file that exists is copied to aiwebres/LICENSE.
func TestCopyLicenseCopiesFile(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "LICENSE.txt"), []byte("MIT License"), 0644); err != nil {
		t.Fatalf("write license: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyLicense(&config.Config{License: "LICENSE.txt"}); err != nil {
		t.Fatalf("copyLicense with an existing license file: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "aiwebres", "LICENSE"))
	if err != nil {
		t.Fatalf("license was not copied to aiwebres/LICENSE: %v", err)
	}
	if string(data) != "MIT License" {
		t.Fatalf("aiwebres/LICENSE = %q, want %q", string(data), "MIT License")
	}
}

// TestIncrementComponentVersionsNumberStringConsistent (A-P2-5): a
// numeric version bumps the same way as a string one — the last
// segment. Number 1.0 used to become 2.0 while string "1.0" became
// "1.1"; both are "1.1" now, and the number stays a number.
func TestIncrementComponentVersionsNumberStringConsistent(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`[{"type": "com.example.Foo", "version": 1.0}]`, `"version": 1.1`},
		{`[{"type": "com.example.Foo", "version": "1.0"}]`, `"version": "1.1"`},
		{`[{"type": "com.example.Foo", "version": 1.10}]`, `"version": 1.11`},
		{`[{"type": "com.example.Foo", "version": 2}]`, `"version": 3`},
		{`[{"type": "com.example.Foo", "version": "2"}]`, `"version": "3"`},
		{`[{"type": "com.example.Foo", "version": "1.0-beta"}]`, `"version": "1.0-beta"`},
	}
	for _, tc := range cases {
		dir := t.TempDir()
		fs, err := services.NewFileService(dir, services.NewLogger())
		if err != nil {
			t.Fatalf("NewFileService: %v", err)
		}
		bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
		if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(tc.in), 0644); err != nil {
			t.Fatalf("write components.json: %v", err)
		}
		if _, _, err := bc.incrementComponentVersions("1.0"); err != nil {
			t.Fatalf("incrementComponentVersions(%s): %v", tc.in, err)
		}
		data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "components.json"))
		if err != nil {
			t.Fatalf("read components.json: %v", err)
		}
		if !strings.Contains(string(data), tc.want) {
			t.Fatalf("incrementComponentVersions(%s): got %s, want it to contain %s", tc.in, data, tc.want)
		}
	}
}

// TestIncrementComponentVersionsNoHTMLEscape (A-P2-5): rewriting
// components.json must not HTML-escape <, > or & — the processor
// writes them literally, and MarshalIndent used to turn them into
// \u003c and friends.
func TestIncrementComponentVersionsNoHTMLEscape(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), "files"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	comps := `[{"type": "com.example.Foo", "version": 1, "description": "a<br>b & c"}]`
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "components.json"), []byte(comps), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	if _, _, err := bc.incrementComponentVersions("1.0"); err != nil {
		t.Fatalf("incrementComponentVersions: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "components.json"))
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	if strings.Contains(string(data), `\u003c`) || strings.Contains(string(data), `\u0026`) {
		t.Fatalf("components.json was HTML-escaped: %s", data)
	}
	if !strings.Contains(string(data), `a<br>b & c`) {
		t.Fatalf("description lost its literal < and &: %s", data)
	}
}

// fakeEAJava writes a fake `java` that reports the given version
// string on -version (to stderr, like a real JDK) and returns its
// JDK home dir.
func fakeEAJava(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	writeFakeExe(t, binDir, "java", fakeExeBehavior{Stderr: `openjdk version "` + version + `" 2024-03-19`})
	return dir
}

// TestLeadingMajor (A-P2-6): the segment parser behind
// getJavaMajorVersionE — Early Access and build-number suffixes
// ("22-ea", "22+35") must yield the leading digits.
func TestLeadingMajor(t *testing.T) {
	cases := map[string]int{
		"22": 22, "22-ea": 22, "22+35": 22, "21": 21, "8": 8,
	}
	for in, want := range cases {
		if got, err := leadingMajor(in); err != nil || got != want {
			t.Fatalf("leadingMajor(%q) = %d, %v — want %d", in, got, err, want)
		}
	}
	if _, err := leadingMajor("ea"); err == nil {
		t.Fatalf("leadingMajor(%q): want an error, got none", "ea")
	}
}

// TestGetJavaMajorVersionEA (A-P2-6): an Early Access JDK reports
// `version "22-ea"`, and Atoi("22-ea") used to fail the whole
// build. The major must parse to 22, as must build-numbered
// versions ("22+35") and old-style ones ("1.8.0_392").
func TestGetJavaMajorVersionEA(t *testing.T) {
	cases := map[string]int{
		"22-ea": 22, "22+35": 22, "21.0.2+13": 21, "17.0.9": 17,
		"1.8.0_392": 8, "11.0.21+9-LTS": 11,
	}
	for version, want := range cases {
		dir := t.TempDir()
		fs, err := services.NewFileService(dir, services.NewLogger())
		if err != nil {
			t.Fatalf("NewFileService: %v", err)
		}
		fs.SetJavaHome(fakeEAJava(t, version))
		bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
		got, err := bc.getJavaMajorVersionE()
		if err != nil {
			t.Fatalf("getJavaMajorVersionE with java %q: %v", version, err)
		}
		if got != want {
			t.Fatalf("getJavaMajorVersionE with java %q = %d, want %d", version, got, want)
		}
	}
}

// TestGetJavaMajorVersionCached: the `java -version` probe spawns a
// whole JVM, and a Kotlin build asks for the major twice (kotlinc,
// desugarer) — on the phone each probe is a cold JVM start through
// the jvm-runner. The first call probes; the second must answer
// from the cache even after the JDK behind it breaks (a re-probe
// would fail here), because the JDK cannot change mid-build.
func TestGetJavaMajorVersionCached(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	fs.SetJavaHome(fakeEAJava(t, "17.0.9"))
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	got, err := bc.getJavaMajorVersionE()
	if err != nil || got != 17 {
		t.Fatalf("first getJavaMajorVersionE = %d, %v — want 17, nil", got, err)
	}
	// Swap in a JDK whose probe fails outright: a cached answer
	// must survive it, an uncached one would error here.
	badDir := t.TempDir()
	badBin := filepath.Join(badDir, "bin")
	if err := os.MkdirAll(badBin, 0755); err != nil {
		t.Fatal(err)
	}
	writeFakeExe(t, badBin, "java", fakeExeBehavior{ExitCode: 1})
	fs.SetJavaHome(badDir)
	got, err = bc.getJavaMajorVersionE()
	if err != nil || got != 17 {
		t.Fatalf("second getJavaMajorVersionE = %d, %v — want cached 17, nil", got, err)
	}
}

// TestGetJavaMajorVersionUsesFingerprintMemo (S10): Run already
// ran `java -version` once for the fingerprint, so
// getJavaMajorVersionE must answer from the memo instead of
// spawning a second JVM. The fake JDK's behavior is broken after
// the memo is seeded — a re-probe would fail here.
func TestGetJavaMajorVersionUsesFingerprintMemo(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	javaHome := fakeEAJava(t, "17.0.9")
	fs.SetJavaHome(javaHome)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	memo := &buildstate.FingerprintMemo{}
	if out, ok := memo.JavaVersion(bc.javaExe()); !ok || !strings.Contains(out, "17.0.9") {
		t.Fatalf("memo.JavaVersion = %q, %v — want the fake 17.0.9 output", out, ok)
	}
	bc.fpMemo = memo
	// Break the fake JDK behind the memo: a second spawn would
	// fail outright here.
	behavior := filepath.Join(javaHome, "bin", exeNameFor("java")) + ".behavior"
	if err := os.WriteFile(behavior, []byte("exit=1\n"), 0644); err != nil {
		t.Fatalf("break fake java behavior: %v", err)
	}
	got, err := bc.getJavaMajorVersionE()
	if err != nil || got != 17 {
		t.Fatalf("getJavaMajorVersionE with a memoized probe = %d, %v — want 17, nil", got, err)
	}
}

// TestFastJVMArgsAndroid: the fast JVM flags must reach the JVM
// on the phone too — the jvm-runner passes `-XX:` options
// through as JNI options (is_jvm_option in
// aixfy-jvm-runner/jvm_runner.c), so a `java` invocation gets
// C1-only + SerialGC exactly like on desktop (SerialGC measured
// 2026-12-13, item F — see fastJVMArgs). Only the -J javac form
// stays Android-blocked: the runner runs javac in-process as
// com.sun.tools.javac.Main, which would reject -J flags.
func TestFastJVMArgsAndroid(t *testing.T) {
	want := []string{"-XX:TieredStopAtLevel=1", "-XX:+UseSerialGC"}
	if got := fastJVMArgs(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("fastJVMArgs() = %q, want %q", got, want)
	}
	if got := fastJavacArgsForGOOS("android"); got != nil {
		t.Fatalf("fastJavacArgsForGOOS(android) = %q, want nil (javac runs in-process as Main)", got)
	}
	for _, goos := range []string{"linux", "windows"} {
		got := fastJavacArgsForGOOS(goos)
		if len(got) != 2 || got[0] != "-J-XX:TieredStopAtLevel=1" || got[1] != "-J-XX:+UseSerialGC" {
			t.Fatalf("fastJavacArgsForGOOS(%s) = %q, want [-J-XX:TieredStopAtLevel=1 -J-XX:+UseSerialGC]", goos, got)
		}
	}
}

// TestShrinkerJavaArgs: R8 and ProGuard must run with the capped
// JIT (fastJVMArgs) — on a CPU-starved machine C2's compiler
// threads steal cores from the shrinker's own workers and the run
// takes ~2x longer (AdMob R8: ~65s -> ~32s, byte-identical .aix;
// D8: 22s -> 8s). Both shrinkers used to build their `java` argv
// inline without the flag.
func TestShrinkerJavaArgs(t *testing.T) {
	r8 := r8JavaArgs("/x/d8.jar", "/y/r8.args")
	if len(r8) < 5 || r8[0] != "-XX:TieredStopAtLevel=1" || r8[1] != "-XX:+UseSerialGC" {
		t.Fatalf("r8JavaArgs = %q, want the fast JVM flags first", r8)
	}
	if r8[4] != "com.android.tools.r8.R8" {
		t.Fatalf("r8JavaArgs = %q, want R8 main class at [4]", r8)
	}
	pg := proguardJavaArgs([]string{"/x/pg.jar"}, []string{"/x/lib.jar"}, "/a/in.jar", "/a/out.jar", "/a/rules.pro", "/a/map.txt")
	if len(pg) < 5 || pg[0] != "-XX:TieredStopAtLevel=1" || pg[1] != "-XX:+UseSerialGC" {
		t.Fatalf("proguardJavaArgs = %q, want the fast JVM flags first", pg)
	}
	if pg[4] != "proguard.ProGuard" {
		t.Fatalf("proguardJavaArgs = %q, want ProGuard main class at [4]", pg)
	}
}

// TestListSourceFilesFollowsSymlinkedSubdir (A-P2-7): a symlinked
// src/ subdir must have its sources collected — WalkDir never
// follows symlinked dirs, so they used to be silently skipped and
// never compiled. A symlink cycle back to src/ itself must not
// hang the walk or duplicate the files.
func TestListSourceFilesFollowsSymlinkedSubdir(t *testing.T) {
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared-code")
	if err := os.MkdirAll(shared, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "Helper.java"), []byte("package x; class Helper {}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "Util.kt"), []byte("package x; class Util"), 0644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.MkdirAll(other, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "Extra.java"), []byte("package x; class Extra {}"), 0644); err != nil {
		t.Fatal(err)
	}
	srcDir := filepath.Join(dir, "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Main.java"), []byte("package x; class Main {}"), 0644); err != nil {
		t.Fatal(err)
	}
	// Symlinked subdir, symlink to a single file, and a cycle.
	if err := os.Symlink("../shared-code", filepath.Join(srcDir, "shared")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../other/Extra.java", filepath.Join(srcDir, "Extra.java")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(srcDir, filepath.Join(srcDir, "loop")); err != nil {
		t.Fatal(err)
	}
	javaFiles, ktFiles, _, _, err := listSourceFiles(srcDir)
	if err != nil {
		t.Fatalf("listSourceFiles: %v", err)
	}
	basenames := func(paths []string) []string {
		var out []string
		for _, p := range paths {
			out = append(out, filepath.Base(p))
		}
		return out
	}
	javaNames := basenames(javaFiles)
	for _, want := range []string{"Main.java", "Helper.java", "Extra.java"} {
		found := false
		for _, n := range javaNames {
			if n == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("java files = %v, want them to include %s (symlinked subdir/file skipped?)", javaNames, want)
		}
	}
	if len(javaFiles) != 3 {
		t.Fatalf("java files = %v, want exactly 3 (a duplicate means the cycle re-walked src/)", javaNames)
	}
	if len(ktFiles) != 1 || filepath.Base(ktFiles[0]) != "Util.kt" {
		t.Fatalf("kotlin files = %v, want [Util.kt]", basenames(ktFiles))
	}
}

// TestListSourceFilesSymlinkedSubdirNoDuplicates (A8R7-01): a
// symlinked src/ subdir pointing at a real subdir that is also
// walked must not compile the same file twice. The real-dir branch
// used to only mark seenDirs without checking it, so when the
// symlink sorted before its target dir the files under the target
// were collected twice under two logical paths — Kotlin builds
// failed with a misleading "Redeclaration" naming both paths for
// the same file, Java builds compiled the file redundantly. Three
// shapes: (1) symlink-to-sibling dir, (2) two symlinks to the same
// dir, (3) an A<->B symlink cycle (must terminate, no duplicates).
func TestListSourceFilesSymlinkedSubdirNoDuplicates(t *testing.T) {
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// noCanonicalDupes fails when the same underlying file shows up
	// twice under different logical paths.
	noCanonicalDupes := func(files []string) {
		seen := make(map[string]bool)
		for _, f := range files {
			canon, err := filepath.EvalSymlinks(f)
			if err != nil {
				t.Fatalf("EvalSymlinks(%s): %v", f, err)
			}
			if seen[canon] {
				t.Fatalf("duplicate source file %s (canonical %s) in %v", f, canon, files)
			}
			seen[canon] = true
		}
	}

	// Shape 1: symlink-to-sibling dir under src/ (the live repro:
	// aaa sorts before impl, so the symlink walk runs first).
	dir1 := t.TempDir()
	impl := filepath.Join(dir1, "src", "com", "riaddeveloper", "ktbasic", "impl")
	write(filepath.Join(impl, "KtBasic.java"), "package com.riaddeveloper.ktbasic; class KtBasic {}")
	write(filepath.Join(impl, "KtBasic.kt"), "package com.riaddeveloper.ktbasic\nclass KtBasicKt")
	if err := os.Symlink("impl", filepath.Join(dir1, "src", "com", "riaddeveloper", "ktbasic", "aaa")); err != nil {
		t.Fatal(err)
	}
	javaFiles, ktFiles, _, _, err := listSourceFiles(filepath.Join(dir1, "src"))
	if err != nil {
		t.Fatalf("listSourceFiles (shape 1): %v", err)
	}
	if len(javaFiles) != 1 || len(ktFiles) != 1 {
		t.Fatalf("shape 1: java = %v, kotlin = %v, want exactly 1 of each", javaFiles, ktFiles)
	}
	noCanonicalDupes(javaFiles)
	noCanonicalDupes(ktFiles)

	// Shape 2: two symlinks to the same dir.
	dir2 := t.TempDir()
	real := filepath.Join(dir2, "real")
	write(filepath.Join(real, "Foo.java"), "package x; class Foo {}")
	src2 := filepath.Join(dir2, "src")
	if err := os.MkdirAll(src2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real", filepath.Join(src2, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real", filepath.Join(src2, "b")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err = listSourceFiles(src2)
	if err != nil {
		t.Fatalf("listSourceFiles (shape 2): %v", err)
	}
	if len(javaFiles) != 1 {
		t.Fatalf("shape 2: java = %v, want exactly 1 file", javaFiles)
	}
	noCanonicalDupes(javaFiles)

	// Shape 3: A<->B symlink cycle under src/.
	dir3 := t.TempDir()
	src3 := filepath.Join(dir3, "src")
	write(filepath.Join(src3, "A", "Foo.java"), "package x; class Foo {}")
	write(filepath.Join(src3, "B", "Bar.java"), "package x; class Bar {}")
	if err := os.Symlink("../B", filepath.Join(src3, "A", "toB")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../A", filepath.Join(src3, "B", "toA")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err = listSourceFiles(src3)
	if err != nil {
		t.Fatalf("listSourceFiles (shape 3): %v", err)
	}
	if len(javaFiles) != 2 {
		t.Fatalf("shape 3: java = %v, want exactly 2 files (Foo + Bar, no cycle duplicates)", javaFiles)
	}
	noCanonicalDupes(javaFiles)
}

// TestListSourceFilesSymlinkedFileNoDuplicates (A9R9-01): a
// symlinked src/ *file* pointing at a real file that is also
// walked must be collected once. The A8R7-01 fix dedups symlinked
// *directories* only; a symlink to a file fell through to the
// extension switch and was collected by its logical path while the
// real file was collected separately — the same file twice, so
// Kotlin builds failed with a misleading "Redeclaration" and the
// analyzer failed Java builds first with phantom duplicate blocks.
// Shapes: (1) Java file + symlink to it, (2) Kotlin file + symlink
// to it, (3) symlink to a file outside src/ (collected once, by
// design), (4) two symlinks to the same file.
func TestListSourceFilesSymlinkedFileNoDuplicates(t *testing.T) {
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	noCanonicalDupes := func(files []string) {
		seen := make(map[string]bool)
		for _, f := range files {
			canon, err := filepath.EvalSymlinks(f)
			if err != nil {
				t.Fatalf("EvalSymlinks(%s): %v", f, err)
			}
			if seen[canon] {
				t.Fatalf("duplicate source file %s (canonical %s) in %v", f, canon, files)
			}
			seen[canon] = true
		}
	}

	// Shape 1: Java file + symlink to it in the same dir (the live
	// repro: PropTest.java + PropTestLink.java -> PropTest.java).
	dir1 := t.TempDir()
	pkg1 := filepath.Join(dir1, "src", "com", "example", "props", "proptest")
	write(filepath.Join(pkg1, "PropTest.java"), "package com.example.props.proptest; class PropTest {}")
	if err := os.Symlink("PropTest.java", filepath.Join(pkg1, "PropTestLink.java")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err := listSourceFiles(filepath.Join(dir1, "src"))
	if err != nil {
		t.Fatalf("listSourceFiles (shape 1): %v", err)
	}
	if len(javaFiles) != 1 {
		t.Fatalf("shape 1: java = %v, want exactly 1 file", javaFiles)
	}
	noCanonicalDupes(javaFiles)

	// Shape 2: Kotlin file + symlink to it (the live repro:
	// KtBasic.kt + KtBasicLink.kt -> KtBasic.kt).
	dir2 := t.TempDir()
	pkg2 := filepath.Join(dir2, "src", "com", "riaddeveloper", "ktbasic")
	write(filepath.Join(pkg2, "KtBasic.kt"), "package com.riaddeveloper.ktbasic\nclass KtBasic")
	if err := os.Symlink("KtBasic.kt", filepath.Join(pkg2, "KtBasicLink.kt")); err != nil {
		t.Fatal(err)
	}
	_, ktFiles, _, _, err := listSourceFiles(filepath.Join(dir2, "src"))
	if err != nil {
		t.Fatalf("listSourceFiles (shape 2): %v", err)
	}
	if len(ktFiles) != 1 {
		t.Fatalf("shape 2: kotlin = %v, want exactly 1 file", ktFiles)
	}
	noCanonicalDupes(ktFiles)

	// Shape 3: symlink to a file outside src/ — collected once,
	// by design (that is how a symlinked file is meant to work).
	dir3 := t.TempDir()
	write(filepath.Join(dir3, "shared", "Shared.java"), "package x; class Shared {}")
	src3 := filepath.Join(dir3, "src")
	if err := os.MkdirAll(src3, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../shared/Shared.java", filepath.Join(src3, "Shared.java")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err = listSourceFiles(src3)
	if err != nil {
		t.Fatalf("listSourceFiles (shape 3): %v", err)
	}
	if len(javaFiles) != 1 {
		t.Fatalf("shape 3: java = %v, want exactly 1 file", javaFiles)
	}

	// Shape 4: two symlinks to the same file (neither is the real
	// file itself — both must collapse to one collection).
	dir4 := t.TempDir()
	write(filepath.Join(dir4, "real", "Foo.java"), "package x; class Foo {}")
	src4 := filepath.Join(dir4, "src")
	if err := os.MkdirAll(src4, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/Foo.java", filepath.Join(src4, "a.java")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../real/Foo.java", filepath.Join(src4, "b.java")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err = listSourceFiles(src4)
	if err != nil {
		t.Fatalf("listSourceFiles (shape 4): %v", err)
	}
	if len(javaFiles) != 1 {
		t.Fatalf("shape 4: java = %v, want exactly 1 file", javaFiles)
	}
	noCanonicalDupes(javaFiles)
}

// TestComponentPackages (A-P2-8): the distinct packages of a
// components.json, in first-seen order; entries without a usable
// type are skipped.
func TestComponentPackages(t *testing.T) {
	comps := []map[string]interface{}{
		{"type": "com.example.foo.Foo"},
		{"type": "com.example.foo.Bar"},
		{"type": "org.other.Baz"},
		{"type": "com.example.foo.Qux"},
		{"type": 42},
		{"type": "NoPackage"},
		{"other": "no type key"},
	}
	got := componentPackages(comps)
	want := []string{"com.example.foo", "org.other"}
	if len(got) != len(want) {
		t.Fatalf("componentPackages = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("componentPackages[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if len(componentPackages(nil)) != 0 {
		t.Fatalf("componentPackages(nil) = %v, want empty", componentPackages(nil))
	}
	if len(componentPackages([]map[string]interface{}{{"type": "com.example.foo.Only"}})) != 1 {
		t.Fatalf("single-package components must yield one package")
	}
}

// TestAssembleWarnsOnMixedPackages (A-P2-8): assemble() must WARN
// (not fail) when components.json declares components in more than
// one package. The fixture is a copy of MultiTest with a foreign
// component added to its components.json; the control is the
// unmodified copy, which must assemble with no such warning.
func TestAssembleWarnsOnMixedPackages(t *testing.T) {
	fixture := filepath.Join(testProjectsDir(t), "MultiTest")
	if _, err := os.Stat(filepath.Join(fixture, ".AIXFY", "build", "raw", "components.json")); err != nil {
		t.Skipf("MultiTest fixture has no built components.json at %s (run a build first)", fixture)
	}
	assembleCopy := func(t *testing.T, mixed bool) (string, error) {
		t.Helper()
		tmp := t.TempDir()
		proj := filepath.Join(tmp, "MultiTest")
		copyDir(t, fixture, proj)
		if mixed {
			compsPath := filepath.Join(proj, ".AIXFY", "build", "raw", "components.json")
			data, err := os.ReadFile(compsPath)
			if err != nil {
				t.Fatal(err)
			}
			var comps []map[string]interface{}
			if err := json.Unmarshal(data, &comps); err != nil {
				t.Fatal(err)
			}
			comps = append(comps, map[string]interface{}{"type": "org.other.foreign.Foreign"})
			updated, err := json.MarshalIndent(comps, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(compsPath, updated, 0644); err != nil {
				t.Fatal(err)
			}
		}
		fs, err := services.NewFileService(proj, services.NewLogger())
		if err != nil {
			t.Fatal(err)
		}
		lib, err := services.NewLibService(fs, services.NewLogger())
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfig(fs.ConfigFile())
		if err != nil {
			t.Fatal(err)
		}
		bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
		var asmErr error
		out := captureStdout(t, func() {
			asmErr = bc.assemble(cfg)
		})
		return out, asmErr
	}
	out, err := assembleCopy(t, true)
	if err != nil {
		t.Fatalf("assemble with mixed packages failed: %v — the check must warn, not fail", err)
	}
	if !strings.Contains(out, "different packages") {
		t.Fatalf("assemble with mixed packages did not warn: %q", out)
	}
	ctrlOut, err := assembleCopy(t, false)
	if err != nil {
		t.Fatalf("assemble with a single package failed: %v", err)
	}
	if strings.Contains(ctrlOut, "different packages") {
		t.Fatalf("assemble with a single package warned anyway: %q", ctrlOut)
	}
}

// TestValidComponentTypeUnicode (A-P2-9): Java identifiers may hold
// non-ASCII letters — the old ASCII-only ranges rejected them.
func TestValidComponentTypeUnicode(t *testing.T) {
	valid := []string{
		"com.example.Café",
		"com.example.日本語",
		"com.example.Ünïcode2",
		"com.example.foo.Bar_Baz$Qux",
		"com.example.foo.Bar9",
	}
	for _, tc := range valid {
		if !validComponentType(tc) {
			t.Fatalf("validComponentType(%q) = false, want true", tc)
		}
	}
	invalid := []string{
		"", "Foo", ".DefaultPkg", "com..example.Foo", "com.example.9Foo",
		"com.example.Foo-Bar", "com.example.Foo Bar", "com.example.Foo!",
	}
	for _, tc := range invalid {
		if validComponentType(tc) {
			t.Fatalf("validComponentType(%q) = true, want false", tc)
		}
	}
}

// TestListSourceFilesSymlinkedFilePrefersRealPath (B8R10-01): when a
// symlinked source file and its real target are both walked, the
// kept path must be the REAL file's — whichever order the walk
// visits them in. WalkDir visits in lexical order, so a link whose
// name sorts before its target's (Linked.java -> SymLink.java) used
// to be kept and the real file dropped, and javac failed with
// "class SymLink is public, should be declared in a file named
// SymLink.java" (the Xtend compiler likewise produced no Java for
// the mismatched file). The round-9 live repros (PropTestLink.java,
// KtBasicLink.kt) both had link names sorting AFTER the target, so
// the real path won there — the fix holds for that ordering only.
// Shapes: link sorts before the target (Java, Xtend, Kotlin),
// real file sorts first (control).
func TestListSourceFilesSymlinkedFilePrefersRealPath(t *testing.T) {
	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Link sorts before the target: the real path must win.
	linkFirst := func(realName, linkName string, pick func(java, kt, _, xtend []string) []string) {
		dir := t.TempDir()
		pkg := filepath.Join(dir, "src", "com", "example")
		write(filepath.Join(pkg, realName), "package x; class Foo {}")
		if err := os.Symlink(realName, filepath.Join(pkg, linkName)); err != nil {
			t.Fatal(err)
		}
		javaFiles, ktFiles, _, xtendFiles, err := listSourceFiles(filepath.Join(dir, "src"))
		if err != nil {
			t.Fatalf("listSourceFiles (%s + %s): %v", realName, linkName, err)
		}
		got := pick(javaFiles, ktFiles, nil, xtendFiles)
		if len(got) != 1 || filepath.Base(got[0]) != realName {
			t.Fatalf("%s + %s: files = %v, want exactly [%s] (the real file, not the link)", realName, linkName, got, realName)
		}
	}
	linkFirst("SymLink.java", "Linked.java", func(java, _, _, _ []string) []string { return java })
	linkFirst("LinkX.xtend", "ALink.xtend", func(_, _, _, xtend []string) []string { return xtend })
	linkFirst("LinkK.kt", "ALink.kt", func(_, kt, _, _ []string) []string { return kt })

	// Control: real file sorts first — the real path won even before
	// the fix, and must keep winning.
	dir := t.TempDir()
	pkg := filepath.Join(dir, "src", "com", "example")
	write(filepath.Join(pkg, "SymLink.java"), "package x; class SymLink {}")
	if err := os.Symlink("SymLink.java", filepath.Join(pkg, "ZLinked.java")); err != nil {
		t.Fatal(err)
	}
	javaFiles, _, _, _, err := listSourceFiles(filepath.Join(dir, "src"))
	if err != nil {
		t.Fatalf("listSourceFiles (control): %v", err)
	}
	if len(javaFiles) != 1 || filepath.Base(javaFiles[0]) != "SymLink.java" {
		t.Fatalf("control: java = %v, want exactly [SymLink.java]", javaFiles)
	}
}

// TestExtensionDependenciesMemoizedPerBuild (S15): the sync check,
// the merge, the desugar classpath, the library jars and the
// ProGuard rules each re-resolved the same extension closure from
// the boxes. The second call with the same flags must serve the
// memoized answer even after the box changes; a different flag
// combo recomputes; clearing the memo recomputes too.
func TestExtensionDependenciesMemoizedPerBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: MemoTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	demo := resolver.Artifact{Coordinate: "com.example:demo:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{demo.Coordinate: demo}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"com.example:demo:1.0"}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), lib: lib}
	deps1, err := bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		t.Fatalf("extensionDependencies: %v", err)
	}
	if len(deps1) != 1 || deps1[0].Coordinate != demo.Coordinate {
		t.Fatalf("first call = %v, want [%s]", deps1, demo.Coordinate)
	}
	// A box change after the first call must not leak into the
	// memoized answer for the same flags.
	extra := resolver.Artifact{Coordinate: "com.example:extra:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{extra.Coordinate: extra}); err != nil {
		t.Fatalf("PutAll extra: %v", err)
	}
	deps2, err := bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if len(deps2) != 1 {
		t.Fatalf("second call with same flags = %d deps, want 1 (memoized)", len(deps2))
	}
	// A different flag combo recomputes and sees the new artifact.
	deps3, err := bc.extensionDependencies(cfg, false, false, true)
	if err != nil {
		t.Fatalf("other flags: %v", err)
	}
	found := false
	for _, d := range deps3 {
		if d.Coordinate == extra.Coordinate {
			found = true
		}
	}
	if !found {
		t.Fatalf("other flag combo = %v, want it to see %s", deps3, extra.Coordinate)
	}
	// Clearing the memo recomputes the first combo too.
	bc.extDepsMemo = nil
	deps4, err := bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		t.Fatalf("after clear: %v", err)
	}
	found = false
	for _, d := range deps4 {
		if d.Coordinate == extra.Coordinate {
			found = true
		}
	}
	if !found {
		t.Fatalf("after clear = %v, want it to see %s", deps4, extra.Coordinate)
	}
}

// TestClearDepResolutionCachesAfterSync: the sync check fills
// the extension-closure memo BEFORE the build's auto-sync runs,
// so Run clears the dep-resolution caches once a sync completes.
// Without that, the desugar classpath (same flag combo as the
// sync check) resolves the pre-sync closure — a first build
// misses the deps the sync just fetched, and a cached pre-sync
// error persists for the whole build. The compile-classpath and
// library-jars caches describe the same boxes and clear with it.
func TestClearDepResolutionCachesAfterSync(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: SyncMemoTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	if lib.ExtensionDepsBox == nil {
		t.Fatal("ExtensionDepsBox is nil in a project dir")
	}
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"com.example:demo:1.0", "com.example:extra:1.0"}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), lib: lib}
	// Pre-sync: only demo is in the box (the sync check's view).
	demo := resolver.Artifact{Coordinate: "com.example:demo:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{demo.Coordinate: demo}); err != nil {
		t.Fatalf("PutAll: %v", err)
	}
	deps, err := bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		t.Fatalf("pre-sync extensionDependencies: %v", err)
	}
	if len(deps) != 1 {
		t.Fatalf("pre-sync deps = %v, want only demo", deps)
	}
	// Seed the sibling caches as if they had filled pre-sync,
	// including a cached error in the memo for another combo.
	bc.compileClasspathCache, bc.compileClasspathCacheOK = []string{"stale.jar"}, true
	bc.libraryJarsCache, bc.libraryJarsCacheErr, bc.libraryJarsCacheOK = nil, fmt.Errorf("pre-sync failure"), true
	bc.extDepsMemo[extDepsKey{includeLocal: true}] = extDepsResult{err: fmt.Errorf("pre-sync failure")}
	// The sync runs: extra lands in the box.
	extra := resolver.Artifact{Coordinate: "com.example:extra:1.0", Scope: resolver.ScopeCompile, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{extra.Coordinate: extra}); err != nil {
		t.Fatalf("PutAll extra: %v", err)
	}
	// Still memoized until the clear Run performs after a sync.
	deps, err = bc.extensionDependencies(cfg, false, true, true)
	if err != nil || len(deps) != 1 {
		t.Fatalf("memoized deps = %v, %v; want the stale 1-dep answer", deps, err)
	}
	bc.clearDepResolutionCaches()
	if bc.compileClasspathCacheOK || bc.libraryJarsCacheOK || bc.libraryJarsCacheErr != nil {
		t.Fatal("compile-classpath / library-jars caches survived the clear")
	}
	// Post-sync resolution is fresh: both deps, no cached error.
	deps, err = bc.extensionDependencies(cfg, false, true, true)
	if err != nil {
		t.Fatalf("post-sync extensionDependencies: %v", err)
	}
	if len(deps) != 2 {
		t.Fatalf("post-sync deps = %v, want demo+extra", deps)
	}
	if _, err := bc.extensionDependencies(cfg, false, false, true); err != nil {
		t.Fatalf("cached pre-sync error survived the clear: %v", err)
	}
}

// TestJarScanCacheRoundTrip (S7): the persistent jar listing cache
// survives a save/load cycle with classes and signatures intact,
// prunes entries whose jar changed, and starts empty on a corrupt
// file instead of failing the build.
func TestJarScanCacheRoundTrip(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	fs.AIXFYHomeDir = dir
	jarPath := makeTestClassJar(t, "com/example/Foo.class", "com/example/Bar.class")
	info, err := os.Stat(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	cache := map[string]jarClassScan{
		jarPath: {
			size:    info.Size(),
			mtime:   info.ModTime().UnixNano(),
			classes: []string{"com/example/Foo.class", "com/example/Bar.class"},
			sigList: []classSig{
				{crc: 0x12345678, size: 100},
				{crc: 0x9abcdef0, size: 200},
			},
		},
	}
	saveJarScanCache(fs, cache)
	loaded := loadJarScanCache(fs)
	got, ok := loaded[jarPath]
	if !ok {
		t.Fatalf("round trip lost the entry for %s", jarPath)
	}
	if len(got.classes) != 2 || got.classes[0] != "com/example/Foo.class" || got.classes[1] != "com/example/Bar.class" {
		t.Fatalf("round trip classes = %v, want [Foo Bar]", got.classes)
	}
	bc := &BuildCommand{}
	if sig, ok := bc.jarScanSig(jarPath, got, "com/example/Foo.class"); !ok || sig.crc != 0x12345678 || sig.size != 100 {
		t.Fatalf("round trip Foo sig = %+v, want {crc 0x12345678 size 100}", sig)
	}
	// Load does not stat-prune (speed round 2026-12-16): a
	// changed jar's entry loads but jarScan revalidates
	// size+mtime at first use and rescans.
	if err := os.WriteFile(jarPath, []byte("not a jar anymore, different size"), 0644); err != nil {
		t.Fatal(err)
	}
	if loaded := loadJarScanCache(fs); len(loaded) != 1 {
		t.Fatalf("load must not stat-prune, got %d entries", len(loaded))
	}
	// A corrupt file starts empty, never errors.
	if err := os.WriteFile(jarScanCacheFile(fs), []byte("{not gob"), 0644); err != nil {
		t.Fatal(err)
	}
	if loaded := loadJarScanCache(fs); len(loaded) != 0 {
		t.Fatalf("corrupt cache file loaded %d entries, want 0", len(loaded))
	}
}
