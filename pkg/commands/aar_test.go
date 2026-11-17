package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// makeTestAar writes a minimal AAR zip with the entries a real AAR
// carries, and returns its path.
func makeTestAar(t *testing.T, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.aar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test AAR: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test AAR: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test AAR file: %v", err)
	}
	return path
}

func TestStripAarDropsClassesAndBuildFiles(t *testing.T) {
	src := makeTestAar(t, map[string]string{
		"classes.jar":               "fake-classes",
		"inspector.jar":             "fake-inspector",
		"lint.jar":                  "fake-lint",
		"third_party_licenses.txt":  "fake-licenses",
		"third_party_licenses.json": "{}",
		"AndroidManifest.xml":       "<manifest/>",
		"R.txt":                     "int id foo 0x7f010000",
		"public.txt":                "",
		"proguard.txt":              "-keep class Foo { *; }",
		"res/values/strings.xml":    "<resources/>",
		"META-INF/com/android/build/gradle/aar-metadata.properties": "aarFormatVersion=1.0",
	})
	dest := filepath.Join(t.TempDir(), "out.aar")
	if err := stripAar(src, dest); err != nil {
		t.Fatalf("stripAar: %v", err)
	}
	r, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open stripped AAR: %v", err)
	}
	defer r.Close()
	kept := map[string]bool{}
	for _, f := range r.File {
		kept[f.Name] = true
	}
	for _, dropped := range []string{"classes.jar", "inspector.jar", "lint.jar",
		"third_party_licenses.txt", "third_party_licenses.json"} {
		if kept[dropped] {
			t.Errorf("stripped AAR still contains %s", dropped)
		}
	}
	for _, want := range []string{"AndroidManifest.xml", "R.txt", "public.txt",
		"proguard.txt", "res/values/strings.xml",
		"META-INF/com/android/build/gradle/aar-metadata.properties"} {
		if !kept[want] {
			t.Errorf("stripped AAR lost %s", want)
		}
	}
}
