package commands

import (
	"strings"
	"testing"
)

// FP2-12 + FP2-13: a repackaged AAR's <permission-tree> android:name
// and a component's android:permission / readPermission /
// writePermission are package-scoped exactly like the <permission>
// names above, so they must be re-rooted under the repackaged
// package too. Before the fix the tree kept its old name while its
// <permission> entries moved (two extensions shipping the same AAR
// collided at install), and a service guarded by
// android:permission="com.lib.foo.CUSTOM" kept naming a permission
// that no longer existed under that name. Framework permissions
// (android.permission.*) stay unchanged.
func TestRewriteManifestXMLPermissionTreeAndComponentPermission(t *testing.T) {
	manifest := []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.lib.foo">
    <permission-tree android:name="com.lib.foo" />
    <permission android:name="com.lib.foo.CUSTOM" android:protectionLevel="signature" />
    <application>
        <service android:name="com.lib.foo.MyService" android:permission="com.lib.foo.CUSTOM" />
        <provider android:name="com.lib.foo.MyProvider" android:authorities="com.lib.foo.provider" android:readPermission="com.lib.foo.CUSTOM" android:writePermission="com.lib.foo.CUSTOM" />
        <activity android:name="com.lib.foo.Main" android:permission="android.permission.BIND_JOB_SERVICE" />
    </application>
</manifest>`)
	classRename := func(dotted string) (string, bool) {
		if dotted == "com.lib.foo.MyService" || dotted == "com.lib.foo.MyProvider" || dotted == "com.lib.foo.Main" {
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
		// The serializer writes <permission-tree ...></permission-tree>,
		// not a self-closing tag — assert on the re-rooted name.
		`<permission-tree `,
		`android:name="com.example.repacked.com.lib.foo"`,
		`android:permission="com.example.repacked.com.lib.foo.CUSTOM"`,
		`android:readPermission="com.example.repacked.com.lib.foo.CUSTOM"`,
		`android:writePermission="com.example.repacked.com.lib.foo.CUSTOM"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in:\n%s", want, s)
		}
	}
	// The re-rooted tree name must appear exactly once (the
	// permission-tree itself — the <permission> names .CUSTOM,
	// the components name classes).
	if n := strings.Count(s, `android:name="com.example.repacked.com.lib.foo"`); n != 1 {
		t.Errorf("expected exactly one re-rooted permission-tree name, got %d in:\n%s", n, s)
	}
	// A framework permission guarding a component stays unchanged.
	if !strings.Contains(s, `android:permission="android.permission.BIND_JOB_SERVICE"`) {
		t.Errorf("framework permission must stay unchanged:\n%s", s)
	}
}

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
