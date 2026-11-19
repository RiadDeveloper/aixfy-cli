package commands

import (
	"os"
	"strings"
	"testing"
)

// TestRewriteXMLMalformedReturnsError: a decoder error must fail the
// rewrite, not return the partial output as success.
func TestRewriteXMLMalformedReturnsError(t *testing.T) {
	// Well-formed start, then a broken tag: the decoder errors
	// partway through, after some tokens were already emitted.
	bad := []byte(`<resources><string name="a">hello</string><string name="b">oops</resources>`)
	out, err := rewriteXML(bad, nil)
	if err == nil {
		t.Fatalf("expected rewriteXML to fail on malformed XML, got output %q", out)
	}
	// And a well-formed document still round-trips.
	good := []byte(`<resources><string name="a">hello</string></resources>`)
	out, err = rewriteXML(good, nil)
	if err != nil {
		t.Fatalf("rewriteXML on well-formed XML: %v", err)
	}
	if !strings.Contains(string(out), "hello") {
		t.Fatalf("well-formed rewrite lost content: %q", out)
	}
}

// TestRewriteManifestXMLProviderAndPermission: provider authorities
// and custom permission names are re-rooted under the repackaged
// package, so two extensions shipping the same AAR cannot collide at
// install time.
func TestRewriteManifestXMLProviderAndPermission(t *testing.T) {
	manifest := []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.lib.foo">
    <permission android:name="com.lib.foo.CUSTOM" android:protectionLevel="signature" />
    <permission-group android:name="com.lib.foo.GROUP" />
    <uses-permission android:name="com.lib.foo.CUSTOM" />
    <application>
        <provider android:name="com.lib.foo.MyProvider" android:authorities="com.lib.foo.provider;com.lib.foo.other" />
        <activity android:name="com.lib.foo.Main" />
    </application>
</manifest>`)
	classRename := func(dotted string) (string, bool) {
		if dotted == "com.lib.foo.MyProvider" || dotted == "com.lib.foo.Main" {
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
		`package="com.example.repacked.com.lib.foo"`,
		`android:name="com.example.repacked.com.lib.foo.CUSTOM"`,
		`android:name="com.example.repacked.com.lib.foo.GROUP"`,
		`android:authorities="com.example.repacked.com.lib.foo.provider;com.example.repacked.com.lib.foo.other"`,
		`android:name="com.example.repacked.com.lib.foo.MyProvider"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in:\n%s", want, s)
		}
	}
	if strings.Contains(s, `com.lib.foo.provider`) && !strings.Contains(s, `com.example.repacked.com.lib.foo.provider`) {
		t.Errorf("authorities were not re-rooted:\n%s", s)
	}
}

// TestRewriteManifestXMLMetaDataNameNotRenamed (S-3): a <meta-data>
// android:name that happens to equal a relocated class is a key
// string, not a class, and must NOT be renamed.
func TestRewriteManifestXMLMetaDataNameNotRenamed(t *testing.T) {
	manifest := []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.lib.foo">
    <application>
        <meta-data android:name="com.lib.foo.Config" android:value="com.lib.foo.Config" />
        <activity android:name="com.lib.foo.Config" />
    </application>
</manifest>`)
	classRename := func(dotted string) (string, bool) {
		if dotted == "com.lib.foo.Config" {
			return "com.example.repacked.com.lib.foo.Config", true
		}
		return "", false
	}
	out, err := rewriteManifestXML(manifest, "com.lib.foo", "com.example.repacked.com.lib.foo", nil, classRename)
	if err != nil {
		t.Fatalf("rewriteManifestXML: %v", err)
	}
	s := string(out)
	// The activity (a real class reference) IS renamed...
	if !strings.Contains(s, `android:name="com.example.repacked.com.lib.foo.Config"`) {
		t.Errorf("activity class was not renamed:\n%s", s)
	}
	// ...but the meta-data key is left byte-identical.
	if !strings.Contains(s, `android:name="com.lib.foo.Config" android:value="com.lib.foo.Config"`) {
		t.Errorf("meta-data name/value were renamed (they are key strings, not classes):\n%s", s)
	}
}

// TestCollectValuesXMLMalformedReturnsError: a malformed values file
// must fail loudly, not silently leave the rename table incomplete.
func TestCollectValuesXMLMalformedReturnsError(t *testing.T) {
	dir := t.TempDir()
	badPath := dir + "/bad.xml"
	bad := `<resources><string name="a">hello</string><string name="b">oops</resources>`
	if err := os.WriteFile(badPath, []byte(bad), 0644); err != nil {
		t.Fatalf("write bad values xml: %v", err)
	}
	defs := &resourceDefs{defined: make(map[resDef]bool), styleables: make(map[string][]string)}
	if err := defs.collectValuesXML(badPath); err == nil {
		t.Fatalf("expected collectValuesXML to fail on malformed XML")
	}
	goodPath := dir + "/good.xml"
	if err := os.WriteFile(goodPath, []byte(`<resources><string name="a">hello</string></resources>`), 0644); err != nil {
		t.Fatalf("write good values xml: %v", err)
	}
	if err := defs.collectValuesXML(goodPath); err != nil {
		t.Fatalf("collectValuesXML on well-formed XML: %v", err)
	}
	if !defs.defined[resDef{typ: "string", name: "a"}] {
		t.Fatalf("well-formed values file did not record its definition")
	}
}

// TestFixShortIds: bare <id> elements become <item type="id">, the
// long form App Inventor's aapt accepts; an already-long <item> and
// every other element pass through unchanged.
func TestFixShortIds(t *testing.T) {
	// The real lifecycle-runtime-2.3.1 values file, verbatim.
	life := []byte(`<?xml version="1.0" encoding="utf-8"?><resources><id name="view_tree_lifecycle_owner"/></resources>`)
	out, err := fixShortIds(life)
	if err != nil {
		t.Fatalf("fixShortIds: %v", err)
	}
	s := string(out)
	if strings.Contains(s, "<id ") || strings.Contains(s, "<id/>") || strings.Contains(s, "<id>") {
		t.Fatalf("bare <id> survived the fix: %q", s)
	}
	if !strings.Contains(s, `type="id"`) || !strings.Contains(s, `name="view_tree_lifecycle_owner"`) {
		t.Fatalf("fix lost the id or its name: %q", s)
	}
	if !strings.Contains(s, "<item") {
		t.Fatalf("expected an <item> element after the fix: %q", s)
	}

	// A paired <id>...</id> is rewritten on both ends.
	paired := []byte(`<resources><id name="x"></id></resources>`)
	out, err = fixShortIds(paired)
	if err != nil {
		t.Fatalf("fixShortIds paired: %v", err)
	}
	if strings.Contains(string(out), "<id") {
		t.Fatalf("paired <id> survived: %q", out)
	}
	if !strings.Contains(string(out), "<item") || !strings.Contains(string(out), "</item>") {
		t.Fatalf("paired <id> not rewritten both ends: %q", out)
	}

	// An <id> that already carries a type keeps it (no duplicate).
	typed := []byte(`<resources><id type="id" name="y"/></resources>`)
	out, err = fixShortIds(typed)
	if err != nil {
		t.Fatalf("fixShortIds typed: %v", err)
	}
	if strings.Count(string(out), `type="id"`) != 1 {
		t.Fatalf("typed <id> gained or lost a type attribute: %q", out)
	}

	// Everything else in the file is untouched.
	other := []byte(`<resources><string name="a">hello</string><bool name="b">true</bool></resources>`)
	out, err = fixShortIds(other)
	if err != nil {
		t.Fatalf("fixShortIds other: %v", err)
	}
	if !strings.Contains(string(out), "hello") || !strings.Contains(string(out), "true") {
		t.Fatalf("fix changed unrelated elements: %q", out)
	}
}
