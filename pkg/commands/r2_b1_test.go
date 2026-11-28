package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/services"
)

// R2-B1: packageSourcesJar drops ALL extension classes when any
// ancestor directory of the project contains "META-INF": the
// exclusion checked strings.Contains on the ABSOLUTE path instead
// of the jar-relative rel.
func TestR2B1_PackageSourcesJarUnderMetaInfAncestor(t *testing.T) {
	// Project dir whose absolute path contains "META-INF".
	root := filepath.Join(t.TempDir(), "META-INF-tests", "MyExt")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(root, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	classesDir := fs.BuildClassesDir()
	classPath := filepath.Join(classesDir, "com", "example", "Foo.class")
	if err := os.MkdirAll(filepath.Dir(classPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(classPath, []byte("fake-class-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	jarPath, err := bc.packageSourcesJar()
	if err != nil {
		t.Fatalf("packageSourcesJar: %v", err)
	}
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == "com/example/Foo.class" {
			return
		}
	}
	t.Fatalf("sources.jar must contain com/example/Foo.class even when the project path contains META-INF, got entries: %v", jarEntries(zr))
}

func jarEntries(zr *zip.ReadCloser) []string {
	var out []string
	for _, f := range zr.File {
		out = append(out, f.Name)
	}
	return out
}
