package manifest

// Review loop 2026-12-04, cycle 7, area A — targeted test for
// A7-L3. FAILS on the unfixed code (the lib-vs-lib activity merge
// succeeds silently) and PASSES after the fix (verified with the
// patch round-trip).

import (
	"strings"
	"testing"
)

// A7-L3: two libraries declaring the same activity with different
// android:exported values must fail loudly, like the
// manifest-level named-child conflicts (A2-L4) — not merge
// silently first-wins. The main manifest's own entry still wins
// by policy, and a duplicate with no conflicting attribute still
// merges in the attributes the existing entry lacks.
func TestMergeChildrenLibActivityAttrConflictFails(t *testing.T) {
	lib := func(exported string) string {
		return `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name="com.example.shared.SharedActivity" android:exported="` + exported + `" />
    </application>
</manifest>`
	}
	_, err := mergeManyForTest(t, mergerTestMain, lib("false"), lib("true"))
	if err == nil {
		t.Fatal("two libraries declaring the same activity with different android:exported merged without error")
	}
	for _, want := range []string{"activity", "com.example.shared.SharedActivity", "exported", "false", "true"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("conflict error %q does not name %q", err.Error(), want)
		}
	}
}

func TestMergeChildrenLibActivitySameAttrsMerge(t *testing.T) {
	lib := func(extra string) string {
		return `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name="com.example.shared.SharedActivity" android:exported="true" ` + extra + ` />
    </application>
</manifest>`
	}
	out, err := mergeManyForTest(t, mergerTestMain, lib(""), lib(`android:theme="@android:style/Theme.Translucent.NoTitleBar"`))
	if err != nil {
		t.Fatalf("same activity with no conflicting attribute must merge: %v", err)
	}
	if n := strings.Count(out, `android:name="com.example.shared.SharedActivity"`); n != 1 {
		t.Errorf("activity appears %d times, want 1 in:\n%s", n, out)
	}
	if !strings.Contains(out, `android:exported="true"`) {
		t.Errorf("merged activity lost exported=true in:\n%s", out)
	}
}

func TestMergeChildrenMainActivityWinsOnConflict(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <application android:name=".MainApp">
        <activity android:name="com.example.shared.SharedActivity" android:exported="false" />
    </application>
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application>
        <activity android:name="com.example.shared.SharedActivity" android:exported="true" />
    </application>
</manifest>`
	out, err := mergeManyForTest(t, main, lib)
	if err != nil {
		t.Fatalf("a library disagreeing with the main manifest's own activity must not fail the merge: %v", err)
	}
	if !strings.Contains(out, `android:exported="false"`) {
		t.Errorf("main manifest's exported=false did not win in:\n%s", out)
	}
}
