package commands

import (
	"strings"
	"testing"
)

// P2 T4 4b (repro, must FAIL before the fix): <uses-permission-sdk-23>
// and <uses-permission-sdk-m> name custom permissions exactly like
// <uses-permission> does, so a permission scoped to the AAR's package
// must be re-rooted under the repackaged package. Before the fix only
// <uses-permission> is processed and the sdk-23/sdk-m names ship
// unchanged, so the permission is requested under the wrong name.
func TestRewriteManifestXMLSdkPermission(t *testing.T) {
	manifest := []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.lib.foo">
    <permission android:name="com.lib.foo.CUSTOM" android:protectionLevel="signature" />
    <uses-permission-sdk-23 android:name="com.lib.foo.CUSTOM" />
    <uses-permission-sdk-m android:name="com.lib.foo.CUSTOM" />
    <uses-permission-sdk-23 android:name="android.permission.CAMERA" />
</manifest>`)
	out, err := rewriteManifestXML(manifest, "com.lib.foo", "com.example.repacked.com.lib.foo", nil, nil)
	if err != nil {
		t.Fatalf("rewriteManifestXML: %v", err)
	}
	s := string(out)
	for _, want := range []string{
		`android:name="com.example.repacked.com.lib.foo.CUSTOM"`,
	} {
		// The custom permission must be re-rooted everywhere it is
		// named: <permission>, sdk-23 and sdk-m — three occurrences.
		if strings.Count(s, want) != 3 {
			t.Errorf("expected 3 occurrences of %s, got %d in:\n%s", want, strings.Count(s, want), s)
		}
	}
	if !strings.Contains(s, `android:name="android.permission.CAMERA"`) {
		t.Errorf("framework permission must stay unchanged:\n%s", s)
	}
}
