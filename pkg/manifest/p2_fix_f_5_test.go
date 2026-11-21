package manifest

// P2 fix-F repro tests (2026-11-21, T5 5a-5f, manifest merger):
// 5a — ParseXML silently dropped a second root element.
// 5b — Merge silently skipped a library manifest whose root was not
//      <manifest>.
// 5c — <permission-tree> (and <protected-broadcast>) from a library
//      manifest were dropped (default case: warn only).
// 5d — <uses-library> dedup ignored android:required, so a
//      required="false" entry vanished when the main manifest had
//      the same library as required.
// 5e — tools:node="remove" was not honoured: the element stayed.
// 5f — resolveRelativeClassNames never resolved parentActivityName.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixF5Merge(t *testing.T, main, lib string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "main.xml")
	libPath := filepath.Join(dir, "lib.xml")
	outPath := filepath.Join(dir, "out.xml")
	if err := os.WriteFile(mainPath, []byte(main), 0644); err != nil {
		t.Fatalf("write main: %v", err)
	}
	if err := os.WriteFile(libPath, []byte(lib), 0644); err != nil {
		t.Fatalf("write lib: %v", err)
	}
	if err := Merge(mainPath, []string{libPath}, outPath); err != nil {
		return "", err
	}
	out, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	return string(out), nil
}

func TestFixF_ParseXMLSecondRootErrors(t *testing.T) {
	if _, err := ParseXML([]byte(`<manifest package="com.example.a"></manifest><other/>`)); err == nil {
		t.Fatalf("a second root element must be an error, not silently dropped")
	}
	if _, err := ParseXML([]byte(`<manifest package="com.example.a"><application/></manifest><manifest package="com.example.b"></manifest>`)); err == nil {
		t.Fatalf("a second <manifest> root must be an error, not silently dropped")
	}
}

func TestFixF_LibManifestNonManifestRootFails(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<foo><bar/></foo>`
	if _, err := fixF5Merge(t, main, lib); err == nil {
		t.Fatalf("a library manifest whose root is not <manifest> must fail loudly, not be silently skipped")
	}
}

func TestFixF_PermissionTreeAndProtectedBroadcastKept(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <permission-tree android:name="com.example.lib" />
    <protected-broadcast android:name="com.example.lib.BROADCAST" />
</manifest>`
	out, err := fixF5Merge(t, main, lib)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !strings.Contains(out, "permission-tree") || !strings.Contains(out, "com.example.lib\"") {
		t.Fatalf("<permission-tree> from the library must reach the merged manifest, got:\n%s", out)
	}
	if !strings.Contains(out, "protected-broadcast") || !strings.Contains(out, "com.example.lib.BROADCAST") {
		t.Fatalf("<protected-broadcast> from the library must reach the merged manifest, got:\n%s", out)
	}
}

func TestFixF_UsesLibraryRequiredNotDedupedAway(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-library android:name="org.apache.http.legacy" android:required="true" />
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
</manifest>`
	out, err := fixF5Merge(t, main, lib)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if strings.Count(out, "org.apache.http.legacy") != 2 {
		t.Fatalf("both uses-library entries (required=true and required=false) must survive, got:\n%s", out)
	}
	if !strings.Contains(out, `android:required="false"`) {
		t.Fatalf("the library's required=\"false\" entry must survive, got:\n%s", out)
	}
}

func TestFixF_ToolsNodeRemoveHonoured(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:tools="http://schemas.android.com/tools" package="com.example.app">
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:tools="http://schemas.android.com/tools" package="com.example.lib">
    <application>
        <activity android:name=".LibActivity" tools:node="remove" />
        <activity android:name=".KeepActivity" />
    </application>
</manifest>`
	out, err := fixF5Merge(t, main, lib)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if strings.Contains(out, "LibActivity") {
		t.Fatalf("an element with tools:node=\"remove\" must not reach the merged manifest, got:\n%s", out)
	}
	if !strings.Contains(out, "KeepActivity") {
		t.Fatalf("a sibling without tools:node=\"remove\" must survive, got:\n%s", out)
	}
}

func TestFixF_ParentActivityNameResolved(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name=".Child" android:parentActivityName=".Parent" />
    </application>
</manifest>`
	out, err := fixF5Merge(t, main, lib)
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !strings.Contains(out, `android:parentActivityName="com.example.lib.Parent"`) {
		t.Fatalf("parentActivityName must resolve against the library package, got:\n%s", out)
	}
	if !strings.Contains(out, `android:name="com.example.lib.Child"`) {
		t.Fatalf("the activity name itself must resolve, got:\n%s", out)
	}
}
