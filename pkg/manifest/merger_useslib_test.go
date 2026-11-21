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
// entries, must not duplicate them.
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
    <uses-library android:name="org.apache.http.legacy" android:required="true" />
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
