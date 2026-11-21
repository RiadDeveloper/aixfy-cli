package commands

import (
	"strings"
	"testing"
)

// P2 T4 4a (repro, must FAIL before the fix): a bare class name in a
// repackaged AAR's manifest — android:name="MyReceiver" with no dot —
// is relative to the manifest's package by Android's own rule, so it
// must expand to com.lib.foo.MyReceiver and then be renamed to the
// relocated name, exactly like ".MyReceiver" already is. Before the
// fix the bare name is passed to classRename as-is, matches nothing,
// and ships unchanged while the class itself is relocated — the
// runtime binding silently breaks.
func TestRewriteManifestXMLBareClassName(t *testing.T) {
	manifest := []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.lib.foo">
    <application>
        <receiver android:name="MyReceiver" />
        <activity android:name="Main" />
        <service android:name="MyService" />
        <activity android:name="Other" />
    </application>
</manifest>`)
	classRename := func(dotted string) (string, bool) {
		switch dotted {
		case "com.lib.foo.MyReceiver", "com.lib.foo.Main", "com.lib.foo.MyService":
			return "com.example.repacked." + dotted, true
		}
		return "", false
	}
	out, err := rewriteManifestXML(manifest, "com.lib.foo", "com.example.repacked.com.lib.foo", nil, classRename)
	if err != nil {
		t.Fatalf("rewriteManifestXML: %v", err)
	}
	s := string(out)
	for _, want := range []string{
		`android:name="com.example.repacked.com.lib.foo.MyReceiver"`,
		`android:name="com.example.repacked.com.lib.foo.Main"`,
		`android:name="com.example.repacked.com.lib.foo.MyService"`,
		// "Other" names no relocated class, but a bare name is still
		// relative to the manifest package, so it must expand.
		`android:name="com.lib.foo.Other"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in:\n%s", want, s)
		}
	}
	if strings.Contains(s, `android:name="MyReceiver"`) || strings.Contains(s, `android:name="Main"`) || strings.Contains(s, `android:name="MyService"`) {
		t.Errorf("bare class name survived unrewritten:\n%s", s)
	}
}
