package commands

import (
	"archive/zip"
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
	if err := bc.validateManifestClasses(jar); err != nil {
		t.Fatalf("valid declarations must pass, got: %v", err)
	}

	// A one-letter typo in an @UsesActivities declaration fails
	// loudly, naming the class and suggesting the real one.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":["<activity android:name=\"com.example.TypoActivty\" />"]}]`)
	err = bc.validateManifestClasses(jar)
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
	err = bc.validateManifestClasses(jar)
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
