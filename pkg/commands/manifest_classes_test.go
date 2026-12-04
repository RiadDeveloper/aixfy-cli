package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// Manifest class check tests: the jar listing, the "did you
// mean" suggestions, and the build-time validation itself — a
// typo'd declared class must fail loudly naming the class and
// suggesting the real one, and a correct declaration must pass.

func writeManifestTestJar(t *testing.T, path string, entries []string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE}); err != nil {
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

func TestJarClassNames_ListsClassesOnly(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "test.jar")
	writeManifestTestJar(t, jar, []string{
		"com/example/MainActivity.class",
		"com/example/MainActivity$Inner.class",
		"META-INF/versions/9/com/example/MultiRelease.class",
		"module-info.class",
		"com/example/readme.txt",
		"META-INF/MANIFEST.MF",
	})
	got, err := listJarClasses(jar)
	if err != nil {
		t.Fatalf("jarClassNames: %v", err)
	}
	want := []string{"com.example.MainActivity", "com.example.MainActivity$Inner", "com.example.MultiRelease"}
	if len(got) != len(want) {
		t.Fatalf("classes = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Fatalf("classes = %v, want %v", got, want)
		}
	}
}

func TestAarClassNames_WithAndWithoutClassesJar(t *testing.T) {
	dir := t.TempDir()
	// AAR carrying a classes.jar.
	classesJar := filepath.Join(dir, "classes.jar")
	writeManifestTestJar(t, classesJar, []string{"com/lib/AdActivity.class", "com/lib/Helper.class"})
	aar := filepath.Join(dir, "lib.aar")
	f, err := os.Create(aar)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(classesJar)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Create("AndroidManifest.xml"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got, err := aarClassNames(aar)
	if err != nil {
		t.Fatalf("aarClassNames: %v", err)
	}
	if !got["com.lib.AdActivity"] || !got["com.lib.Helper"] || len(got) != 2 {
		t.Fatalf("classes = %v, want AdActivity + Helper", got)
	}
	// Code-less AAR: no classes.jar at all — empty set, no error.
	empty := filepath.Join(dir, "empty.aar")
	writeManifestTestJar(t, empty, []string{"AndroidManifest.xml"})
	got, err = aarClassNames(empty)
	if err != nil {
		t.Fatalf("aarClassNames (code-less): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("classes = %v, want empty", got)
	}
}

// TestAixClassNames_UppercaseJarAndAarSuffixes (E8R4-02a):
// aixClassNames matched .jar/.aar suffixes case-sensitively, so
// `aixfy classes` on an .aix staging files/Foo.JAR or
// aars/Foo.AAR listed 0 classes with no warning — while
// aixHasCodeEntries (which lowercases) still saw a code jar, so
// even the "holds no .jar/.aar entries" warning never fired.
func TestAixClassNames_UppercaseJarAndAarSuffixes(t *testing.T) {
	dir := t.TempDir()
	classBytes := []byte{0xCA, 0xFE, 0xBA, 0xBE}
	lowerJar := buildJarBytes(t, map[string][]byte{"com/example/Lower.class": classBytes})
	upperJar := buildJarBytes(t, map[string][]byte{"com/example/Upper.class": classBytes})
	aarClasses := buildJarBytes(t, map[string][]byte{"com/lib/AarClass.class": classBytes})
	var aarBuf bytes.Buffer
	zw := zip.NewWriter(&aarBuf)
	w, err := zw.Create("classes.jar")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(aarClasses); err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Create("AndroidManifest.xml"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(dir, "upper.aix")
	f, err := os.Create(aix)
	if err != nil {
		t.Fatal(err)
	}
	azw := zip.NewWriter(f)
	for name, data := range map[string][]byte{
		"files/lower.jar": lowerJar,
		"files/Foo.JAR":   upperJar,
		"aars/Foo.AAR":    aarBuf.Bytes(),
	} {
		w, err := azw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := azw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := aixClassNames(aix)
	if err != nil {
		t.Fatalf("aixClassNames: %v", err)
	}
	want := []string{"com.example.Lower", "com.example.Upper", "com.lib.AarClass"}
	if len(got) != len(want) {
		t.Fatalf("classes = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Fatalf("classes = %v, want %v", got, want)
		}
	}
}

func TestSuggestClasses(t *testing.T) {
	classes := []string{
		"com.example.MainActivity",
		"com.example.TypoActivity",
		"com.other.TypoActivity",
		"com.example.HelperService",
		"com.example.Unrelated",
	}
	cases := []struct {
		missing string
		want    []string // exact order
	}{
		// Same simple name in another package wins.
		{"com.foo.TypoActivity", []string{"com.example.TypoActivity", "com.other.TypoActivity"}},
		// One-letter typo in the same package.
		{"com.example.TypoActivty", []string{"com.example.TypoActivity", "com.other.TypoActivity"}},
		// Case-insensitive simple name.
		{"com.example.typoactivity", []string{"com.example.TypoActivity", "com.other.TypoActivity"}},
		// Nothing close at all.
		{"com.example.ZzzQux", nil},
		// Typo'd name starts with the real one (prefix tier).
		{"com.example.MainActivty", []string{"com.example.MainActivity"}},
		// Real name starts with the typo'd one.
		{"com.example.HelperServiceX", []string{"com.example.HelperService"}},
	}
	for _, tc := range cases {
		got := suggestClasses(tc.missing, classes)
		if len(got) != len(tc.want) {
			t.Fatalf("suggestClasses(%q) = %v, want %v", tc.missing, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("suggestClasses(%q) = %v, want %v", tc.missing, got, tc.want)
			}
		}
	}
}

func writeTestMergedManifest(t *testing.T, fs *services.FileService, content string) {
	t.Helper()
	if err := os.MkdirAll(fs.BuildFilesDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildFilesDir(), "AndroidManifest.xml"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestValidateManifestClasses_ValidPassesTypoFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// The merged jar carries the extension's classes and one
	// same-simple-name class in another package.
	jar := filepath.Join(dir, "AndroidRuntime.jar")
	writeManifestTestJar(t, jar, []string{
		"com/example/MainActivity.class",
		"com/example/HelperService.class",
		"com/other/TypoActivity.class",
		"com/example/TypoActivity.class",
	})
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example">
    <application>
        <activity android:name=".MainActivity" />
        <service android:name="com.example.HelperService" />
    </application>
</manifest>`
	writeTestMergedManifest(t, fs, manifest)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}

	// Valid declarations pass.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":["<activity android:name=\"com.example.MainActivity\" />"]}]`)
	if err := bc.validateManifestClasses(nil, jar); err != nil {
		t.Fatalf("valid declarations must pass, got: %v", err)
	}

	// A one-letter typo in an @UsesActivities declaration fails
	// loudly, naming the class and suggesting the real one.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":["<activity android:name=\"com.example.TypoActivty\" />"]}]`)
	err = bc.validateManifestClasses(nil, jar)
	if err == nil {
		t.Fatal("typo'd activity must fail the check")
	}
	msg := err.Error()
	if !strings.Contains(msg, "com.example.TypoActivty") {
		t.Fatalf("error must name the missing class, got: %s", msg)
	}
	if !strings.Contains(msg, "did you mean") || !strings.Contains(msg, "com.example.TypoActivity") {
		t.Fatalf("error must suggest the real class, got: %s", msg)
	}
	if !strings.Contains(msg, "@Uses* annotations") {
		t.Fatalf("error must say where it was declared, got: %s", msg)
	}

	// A class declared in the manifest itself (not an
	// annotation) with no similar name anywhere fails with the
	// no-suggestion wording, and names the manifest as source.
	writeTestMergedManifest(t, fs, `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example">
    <application>
        <activity android:name="com.example.ZzzQux" />
    </application>
</manifest>`)
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":[]}]`)
	err = bc.validateManifestClasses(nil, jar)
	if err == nil {
		t.Fatal("missing manifest activity must fail the check")
	}
	msg = err.Error()
	if !strings.Contains(msg, "com.example.ZzzQux") || !strings.Contains(msg, "merged AndroidManifest.xml") {
		t.Fatalf("error must name the class and the manifest, got: %s", msg)
	}
	if !strings.Contains(msg, "no class with a similar name") {
		t.Fatalf("error must say there is no similar class, got: %s", msg)
	}
}

func TestManifestClassesFromData_ResolvesRelativeNames(t *testing.T) {
	data := []byte(`<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application android:name=".LibApp" android:backupAgent="BackupAgent">
        <activity android:name=".MainActivity" android:parentActivityName="com.example.lib.ParentActivity" />
        <activity-alias android:name="AliasActivity" android:targetActivity=".MainActivity" />
        <service android:name="com.example.lib.HelperService" />
        <receiver android:name=".BootReceiver" />
        <provider android:name="com.example.lib.DataProvider" />
    </application>
    <instrumentation android:name=".TestRunner" />
</manifest>`)
	got, err := manifestClassesFromData(data)
	if err != nil {
		t.Fatalf("manifestClassesFromData: %v", err)
	}
	want := []string{
		"com.example.lib.LibApp",
		"com.example.lib.BackupAgent",
		"com.example.lib.MainActivity",
		"com.example.lib.ParentActivity",
		"com.example.lib.AliasActivity",
		// The alias's targetActivity names MainActivity again:
		// the parser lists every declaration, it does not dedup.
		"com.example.lib.MainActivity",
		"com.example.lib.HelperService",
		"com.example.lib.BootReceiver",
		"com.example.lib.DataProvider",
		"com.example.lib.TestRunner",
	}
	if len(got) != len(want) {
		t.Fatalf("classes = %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i] != w {
			t.Fatalf("classes[%d] = %q, want %q (full: %v)", i, got[i], w, got)
		}
	}
}

func writeTestSrcManifest(t *testing.T, fs *services.FileService, content string) {
	t.Helper()
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "AndroidManifest.xml"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// A missing class the merged manifest declares but no source
// can attribute — the extension's own manifest is silent about
// it and there is no dependency manifest to consult (no lib
// here) — must fail closed, exactly as before the exemption.
func TestValidateManifestClasses_UnattributedMissingClassFailsClosed(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(dir, "AndroidRuntime.jar")
	writeManifestTestJar(t, jar, []string{"com/example/MainActivity.class"})
	writeTestMergedManifest(t, fs, `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example">
    <application>
        <activity android:name=".MainActivity" />
        <service android:name="com.example.GhostService" />
    </application>
</manifest>`)
	writeTestSrcManifest(t, fs, `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example">
    <application>
        <activity android:name=".MainActivity" />
    </application>
</manifest>`)
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":[]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	err = bc.validateManifestClasses(nil, jar)
	if err == nil {
		t.Fatal("an unattributed missing class must fail the check")
	}
	if !strings.Contains(err.Error(), "com.example.GhostService") {
		t.Fatalf("error must name the missing class, got: %s", err)
	}
}

// A typo in the extension's OWN manifest must still fail the
// build — the AAR exemption never covers the author's own
// declarations, even when the class looks like it could come
// from anywhere else.
func TestValidateManifestClasses_OwnManifestTypoStillFails(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(dir, "AndroidRuntime.jar")
	writeManifestTestJar(t, jar, []string{
		"com/example/MainActivity.class",
		"com/example/TypoActivity.class",
	})
	manifest := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example">
    <application>
        <activity android:name=".MainActivity" />
        <activity android:name="com.example.TypoActivty" />
    </application>
</manifest>`
	writeTestMergedManifest(t, fs, manifest)
	writeTestSrcManifest(t, fs, manifest)
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":[]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	err = bc.validateManifestClasses(nil, jar)
	if err == nil {
		t.Fatal("a typo in the extension's own manifest must fail the check")
	}
	msg := err.Error()
	if !strings.Contains(msg, "com.example.TypoActivty") {
		t.Fatalf("error must name the missing class, got: %s", msg)
	}
	if !strings.Contains(msg, "did you mean") || !strings.Contains(msg, "com.example.TypoActivity") {
		t.Fatalf("error must suggest the real class, got: %s", msg)
	}
}
