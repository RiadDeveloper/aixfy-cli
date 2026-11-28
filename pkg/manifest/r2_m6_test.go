package manifest

import (
	"strings"
	"testing"
)

// R2-M6: a <queries><package> without android:name was silently
// dropped, unlike the sibling <queries><provider> branch which
// fails loudly. Fail loudly here too — the query entry cannot be
// deduped or honoured without a name, and silence loses it.
func TestMergeQueriesPackageWithoutNameFails(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <queries>
        <package />
    </queries>
    <application>
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	_, err := mergeForTestMulti(t, mergerTestMain, []string{lib})
	if err == nil {
		t.Fatal("Merge with a nameless <queries><package> succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "package") {
		t.Fatalf("Merge error = %q, want it to name the <queries><package>", err.Error())
	}
}
