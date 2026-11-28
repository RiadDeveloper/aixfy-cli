package manifest

import (
	"encoding/xml"
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R2-M2: the same xmlns prefix bound to two different URIs must not
// produce a merged manifest with duplicate xmlns:foo attributes on
// one element (malformed XML — aapt rejects it). The library side
// must be rebound to a fresh prefix.
func TestMergeSamePrefixDifferentURIsRebinds(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:foo="urn:a" package="com.example.app">
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:foo="urn:b" package="com.example.lib">
    <application>
        <activity android:name=".LibActivity" foo:custom="1" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	// One xmlns:foo declaration only — the library's must have been
	// rebound, not duplicated onto the merged root.
	if n := strings.Count(out, `xmlns:foo=`); n != 1 {
		t.Fatalf("merged manifest has %d xmlns:foo= declarations, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, `xmlns:foo2="urn:b"`) && !strings.Contains(out, `xmlns:foo1="urn:b"`) {
		t.Fatalf("merged manifest does not rebind urn:b to a fresh prefix:\n%s", out)
	}
	// The merged document must parse as strict XML, and the lib
	// activity's foo:custom attribute must resolve to urn:b (not
	// silently to urn:a through the main prefix).
	dec := xml.NewDecoder(strings.NewReader(out))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "activity" {
			for _, a := range se.Attr {
				if a.Name.Local == "custom" {
					if a.Name.Space != "urn:b" {
						t.Fatalf("foo:custom resolved to namespace %q, want urn:b", a.Name.Space)
					}
				}
			}
		}
	}
}

// mergeForTestMulti is mergeForTest with several library manifests.
func mergeForTestMulti(t *testing.T, main string, libs []string) (string, error) {
	t.Helper()
	dir, err := ioutil.TempDir("", "manifest-r2-test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	mainPath := filepath.Join(dir, "main.xml")
	if err := ioutil.WriteFile(mainPath, []byte(main), 0644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	var libPaths []string
	for i, lib := range libs {
		p := filepath.Join(dir, "lib"+string(rune('0'+i))+".xml")
		if err := ioutil.WriteFile(p, []byte(lib), 0644); err != nil {
			t.Fatalf("write lib: %v", err)
		}
		libPaths = append(libPaths, p)
	}
	outPath := filepath.Join(dir, "out.xml")
	if err := Merge(mainPath, libPaths, outPath); err != nil {
		return "", err
	}
	out, err := ioutil.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	return string(out), nil
}
