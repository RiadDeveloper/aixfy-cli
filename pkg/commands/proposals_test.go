package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProposalsFmtDocsCompatLint(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".AIXFY/build/raw"), 0755)
	os.MkdirAll(filepath.Join(dir, "src"), 0755)
	os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("author: Test  \n"), 0644)
	os.WriteFile(filepath.Join(dir, ".AIXFY/build/raw/components.json"),
		[]byte(`[{"name":"Foo","type":"com.example.Foo","helpString":"<p>Foo.</p>","iconName":"aiwebres/icon.png","nonVisible":"false","androidMinSdk":"21","events":[],"methods":[{"name":"Bar","description":"does bar"}],"blockProperties":[]}]`), 0644)
	if err := runFmt(dir, false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "aixfy.yml"))
	if string(data) != "author: Test\n" {
		t.Fatalf("fmt = %q", data)
	}
	if err := runDocsHTML(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "docs.html")); err != nil {
		t.Fatal(err)
	}
	if err := runCompat(dir); err != nil {
		t.Fatal(err)
	}
	if err := runLint(dir); err != nil {
		t.Fatal(err)
	}
	if err := runExample(dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.Base(dir)+"Example.aia")); err != nil {
		t.Fatal(err)
	}
	if err := runTemplate(dir, "MyView"); err != nil {
		t.Fatal(err)
	}
	found := false
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if strings.HasSuffix(p, "MyView.java") {
			found = true
		}
		return nil
	})
	if !found {
		t.Fatal("template not written")
	}
}
