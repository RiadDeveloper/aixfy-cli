package manifest

import (
	"strings"
	"testing"
)

// R2-M3: the merger never resolved relative manageSpaceActivity /
// appComponentFactory, so a library's ".ManageSpace" stayed literal
// and validateManifestClasses failed against the merged package.
func TestMergeResolvesManageSpaceActivityAndAppComponentFactory(t *testing.T) {
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <application android:manageSpaceActivity=".ManageSpace" android:appComponentFactory=".MyFactory">
        <activity android:name=".LibActivity" />
    </application>
</manifest>`
	out := mergeForTest(t, mergerTestMain, lib)
	for _, want := range []string{
		`android:manageSpaceActivity="com.example.lib.ManageSpace"`,
		`android:appComponentFactory="com.example.lib.MyFactory"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("merged manifest missing %s:\n%s", want, out)
		}
	}
}
