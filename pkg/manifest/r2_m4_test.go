package manifest

import (
	"strings"
	"testing"
)

const r2M4MainNoAppName = `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:theme="@style/Theme.Main">
        <activity android:name=".MainActivity" />
    </application>
</manifest>`

func r2M4Lib(pkg, appName string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="` + pkg + `">
    <application android:name="` + appName + `">
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
}

// R2-M4: two libraries with different android:name Application
// subclasses used to merge silently, first one wins, and the
// second library's Application onCreate never ran. Fail loudly,
// like Gradle does.
func TestMergeConflictingLibraryApplicationNamesFails(t *testing.T) {
	_, err := mergeForTestMulti(t, r2M4MainNoAppName, []string{
		r2M4Lib("com.example.lib1", "com.example.lib1.App1"),
		r2M4Lib("com.example.lib2", "com.example.lib2.App2"),
	})
	if err == nil {
		t.Fatal("Merge with two conflicting library Application subclasses succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "App1") || !strings.Contains(err.Error(), "App2") {
		t.Fatalf("Merge error = %q, want it to name both conflicting Application subclasses", err.Error())
	}
}

// Same Application subclass in both libraries is no conflict.
func TestMergeSameLibraryApplicationNameOK(t *testing.T) {
	out, err := mergeForTestMulti(t, r2M4MainNoAppName, []string{
		r2M4Lib("com.example.lib1", "com.example.shared.App"),
		r2M4Lib("com.example.lib2", "com.example.shared.App"),
	})
	if err != nil {
		t.Fatalf("Merge with the same Application subclass in both libraries failed: %v", err)
	}
	if !strings.Contains(out, `android:name="com.example.shared.App"`) {
		t.Fatalf("merged manifest lost the shared Application subclass:\n%s", out)
	}
}

// The main manifest's own Application subclass still wins over any
// library's, with no error.
func TestMergeMainApplicationNameWinsOverLibraries(t *testing.T) {
	_, err := mergeForTestMulti(t, mergerTestMain, []string{
		r2M4Lib("com.example.lib1", "com.example.lib1.App1"),
		r2M4Lib("com.example.lib2", "com.example.lib2.App2"),
	})
	if err != nil {
		t.Fatalf("Merge with a main Application subclass failed: %v", err)
	}
}
