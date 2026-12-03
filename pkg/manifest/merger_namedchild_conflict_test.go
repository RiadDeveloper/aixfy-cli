package manifest

import (
	"io/ioutil"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A2-L4: manifest-level named children with the same android:name
// but different attributes used to merge first-in-dependency-order
// wins, silently — two AARs declaring the same custom <permission>
// with different android:protectionLevel changed who could hold
// the permission from a green build. Library-vs-library conflicts
// now fail loudly naming the element and both values (like the
// <uses-library> android:required rule); the main manifest's own
// entry still wins by policy, and a duplicate with no conflicting
// attribute merges in the attributes the existing entry lacks.

func mergeManyForTest(t *testing.T, main string, libs ...string) (string, error) {
	t.Helper()
	dir, err := ioutil.TempDir("", "manifest-conflict-test")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	mainPath := filepath.Join(dir, "main.xml")
	outPath := filepath.Join(dir, "out.xml")
	if err := ioutil.WriteFile(mainPath, []byte(main), 0644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	var libPaths []string
	for i, lib := range libs {
		libPath := filepath.Join(dir, "lib"+string(rune('0'+i))+".xml")
		if err := ioutil.WriteFile(libPath, []byte(lib), 0644); err != nil {
			t.Fatalf("write lib %d: %v", i, err)
		}
		libPaths = append(libPaths, libPath)
	}
	if err := Merge(mainPath, libPaths, outPath); err != nil {
		return "", err
	}
	out, err := ioutil.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	return string(out), nil
}

func libWithPermission(protectionLevel string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <permission android:name="com.example.lib.CUSTOM" android:protectionLevel="` + protectionLevel + `" />
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
}

func TestMergeNamedChildPermissionProtectionLevelConflictFails(t *testing.T) {
	_, err := mergeManyForTest(t, mergerTestMain, libWithPermission("signature"), libWithPermission("normal"))
	if err == nil {
		t.Fatal("two libraries declaring the same permission with different protectionLevel merged without error")
	}
	for _, want := range []string{"permission", "com.example.lib.CUSTOM", "protectionLevel", "signature", "normal"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("conflict error %q does not name %q", err.Error(), want)
		}
	}
}

func TestMergeNamedChildMetaDataValueConflictFails(t *testing.T) {
	lib1 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib1">
    <meta-data android:name="com.example.lib.key" android:value="one" />
    <application><activity android:name=".LibActivity" /></application>
</manifest>`
	lib2 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib2">
    <meta-data android:name="com.example.lib.key" android:value="two" />
    <application><activity android:name=".LibActivity" /></application>
</manifest>`
	_, err := mergeManyForTest(t, mergerTestMain, lib1, lib2)
	if err == nil {
		t.Fatal("two libraries declaring the same manifest-level meta-data with different values merged without error")
	}
	for _, want := range []string{"meta-data", "com.example.lib.key", "value", `"one"`, `"two"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("conflict error %q does not name %q", err.Error(), want)
		}
	}
}

func TestMergeNamedChildDuplicateMergesMissingAttrs(t *testing.T) {
	lib1 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib1">
    <permission android:name="com.example.lib.CUSTOM" android:protectionLevel="signature" />
    <application><activity android:name=".LibActivity" /></application>
</manifest>`
	// Same permission, same protectionLevel, plus a label the
	// first library did not declare: the merge must keep one
	// entry carrying both attributes, not drop the label with
	// the duplicate element.
	lib2 := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib2">
    <permission android:name="com.example.lib.CUSTOM" android:protectionLevel="signature" android:label="Custom permission" />
    <application><activity android:name=".LibActivity" /></application>
</manifest>`
	out, err := mergeManyForTest(t, mergerTestMain, lib1, lib2)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if n := strings.Count(out, `android:name="com.example.lib.CUSTOM"`); n != 1 {
		t.Errorf("permission appears %d times, want 1 in:\n%s", n, out)
	}
	for _, want := range []string{`android:protectionLevel="signature"`, `android:label="Custom permission"`} {
		if !strings.Contains(out, want) {
			t.Errorf("merged permission is missing %s in:\n%s", want, out)
		}
	}
}

func TestMergeNamedChildMainWinsOnConflict(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <permission android:name="com.example.lib.CUSTOM" android:protectionLevel="signature" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`
	out, err := mergeManyForTest(t, main, libWithPermission("normal"))
	if err != nil {
		t.Fatalf("a library disagreeing with the main manifest's own permission must not fail the merge: %v", err)
	}
	if n := strings.Count(out, `android:name="com.example.lib.CUSTOM"`); n != 1 {
		t.Errorf("permission appears %d times, want 1 in:\n%s", n, out)
	}
	if !strings.Contains(out, `android:protectionLevel="signature"`) {
		t.Errorf("main manifest's protectionLevel did not win in:\n%s", out)
	}
	if strings.Contains(out, `android:protectionLevel="normal"`) {
		t.Errorf("library protectionLevel overwrote the main manifest's in:\n%s", out)
	}
}
