package manifest

import (
	"strings"
	"testing"
)

// <uses-library> (a <manifest> child) and <profileable> (an
// <application> child) must survive the merge with their attributes
// intact, and duplicates must be deduped — the same way the other
// merged elements are.
//
// NOTE: the merger already kept <uses-library> from library manifests
// (mergeNamedChild, dedup by android:name) and <profileable> from a
// library's <application> (mergeChildren); what was broken was the
// processor, which never emitted either into component_build_infos.json
// (see MetadataGenerator.applicationElementsByTag). These tests pin
// the merger side so a future change cannot silently drop them here.
func TestMergeKeepsUsesLibraryAndProfileable(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <uses-library android:name="com.example.lib.other" android:required="true" />
    <application>
        <profileable android:shell="true" />
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	for _, want := range []string{
		`<uses-library android:name="org.apache.http.legacy" android:required="false" />`,
		`<uses-library android:name="com.example.lib.other" android:required="true" />`,
		`<profileable android:shell="true" />`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in:\n%s", want, out)
		}
	}
}

// The extension's own <uses-library> / <profileable> (in the main
// manifest) win over a library declaring the same element: merging the
// same library twice, or a library that repeats the main manifest's
// entries, must not duplicate them. The two entries must agree on
// android:required — a library entry that disagrees is a hard error
// (TestMergeUsesLibraryRequiredConflictFails), not a silent pick, so
// this fixture keeps both at required="false".
func TestMergeDedupsUsesLibraryAndProfileable(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <application android:name=".MainApp">
        <activity android:name=".MainActivity" />
        <profileable android:shell="true" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <application>
        <profileable android:shell="true" />
    </application>
</manifest>`
	out := mergeForTest(t, main, lib)
	if n := strings.Count(out, "org.apache.http.legacy"); n != 1 {
		t.Errorf("expected exactly one org.apache.http.legacy uses-library, got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, `<uses-library android:name="org.apache.http.legacy" android:required="false" />`) {
		t.Errorf("main manifest's uses-library (required=false) did not win:\n%s", out)
	}
	if n := strings.Count(out, "<profileable"); n != 1 {
		t.Errorf("expected exactly one <profileable>, got %d in:\n%s", n, out)
	}
	if !strings.Contains(out, `<profileable android:shell="true" />`) {
		t.Errorf("profileable lost its android:shell attribute:\n%s", out)
	}
}

// 5d — decided 2026-11-21: same <uses-library android:name> with
// different android:required values FAILS LOUDLY at merge time
// (Gradle fails on such conflicts; MIT has no uses-library dedup at
// all, so silently picking one value would change whether the app
// installs on devices without the library). Agreeing values dedup
// name-only with main winning, as before — keeping both entries
// (the P2 round's reverted 29410bd) is not done.
func TestMergeUsesLibraryRequiredConflictFails(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-library android:name="org.apache.http.legacy" android:required="false" />
    <application android:name=".MainApp" />
</manifest>`
	// Same name, required="true" vs main's "false": must fail, and
	// the error must name the library.
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-library android:name="org.apache.http.legacy" android:required="true" />
    <application />
</manifest>`
	if _, err := fixF5Merge(t, main, lib); err == nil {
		t.Fatalf("conflicting android:required for the same uses-library must fail loudly")
	} else if !strings.Contains(err.Error(), "org.apache.http.legacy") {
		t.Errorf("conflict error must name the library, got: %v", err)
	}

	// Absent android:required means true, so absent vs "false" also
	// conflicts, while absent vs "true" agrees.
	libAbsent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-library android:name="org.apache.http.legacy" />
    <application />
</manifest>`
	if _, err := fixF5Merge(t, main, libAbsent); err == nil {
		t.Fatalf("absent android:required (= true) vs main's false must fail loudly")
	}

	mainTrue := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-library android:name="org.apache.http.legacy" android:required="true" />
    <application android:name=".MainApp" />
</manifest>`
	out, err := fixF5Merge(t, mainTrue, libAbsent)
	if err != nil {
		t.Fatalf("absent android:required vs main's true must merge, got: %v", err)
	}
	if n := strings.Count(out, "org.apache.http.legacy"); n != 1 {
		t.Errorf("agreeing required values must dedup to one entry, got %d in:\n%s", n, out)
	}
}

// FP2-11: the same loud conflict applies to <uses-native-library>:
// same android:name with different android:required values FAILS
// LOUDLY instead of silently resolving main-wins. Agreeing values
// dedup name-only with main winning, as for <uses-library>.
func TestMergeUsesNativeLibraryRequiredConflictFails(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-native-library android:name="libfoo.so" android:required="false" />
    <application android:name=".MainApp" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-native-library android:name="libfoo.so" android:required="true" />
    <application />
</manifest>`
	if _, err := fixF5Merge(t, main, lib); err == nil {
		t.Fatalf("conflicting android:required for the same uses-native-library must fail loudly")
	} else if !strings.Contains(err.Error(), "libfoo.so") {
		t.Errorf("conflict error must name the library, got: %v", err)
	}

	// Absent android:required means true, so absent vs "false" also
	// conflicts, while absent vs "true" agrees.
	libAbsent := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-native-library android:name="libfoo.so" />
    <application />
</manifest>`
	if _, err := fixF5Merge(t, main, libAbsent); err == nil {
		t.Fatalf("absent android:required (= true) vs main's false must fail loudly")
	}

	mainTrue := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-native-library android:name="libfoo.so" android:required="true" />
    <application android:name=".MainApp" />
</manifest>`
	out, err := fixF5Merge(t, mainTrue, libAbsent)
	if err != nil {
		t.Fatalf("absent android:required vs main's true must merge, got: %v", err)
	}
	if n := strings.Count(out, "libfoo.so"); n != 1 {
		t.Errorf("agreeing required values must dedup to one entry, got %d in:\n%s", n, out)
	}
}

// The same rule applies to a <uses-library> nested under
// <application> (authors sometimes write it there).
func TestMergeUsesLibraryRequiredConflictFailsInApplication(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp">
        <uses-library android:name="com.example.shared" android:required="true" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <uses-library android:name="com.example.shared" android:required="false" />
    </application>
</manifest>`
	if _, err := fixF5Merge(t, main, lib); err == nil {
		t.Fatalf("conflicting android:required under <application> must fail loudly")
	} else if !strings.Contains(err.Error(), "com.example.shared") {
		t.Errorf("conflict error must name the library, got: %v", err)
	}
}
