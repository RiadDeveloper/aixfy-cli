package manifest

import (
	"strings"
	"testing"
)

// B14: nodesEqual is order-insensitive, and mixed content survives
// serialization.
func TestP2B14_NodesEqualOrderInsensitiveAndMixedContent(t *testing.T) {
	a, err := ParseXML([]byte(`<root><a x="1"/><b y="2"/></root>`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseXML([]byte(`<root><b y="2"/><a x="1"/></root>`))
	if err != nil {
		t.Fatal(err)
	}
	if !nodesEqual(a, b) {
		t.Fatalf("children in different order must compare equal")
	}
	mixed, err := ParseXML([]byte(`<root>hello<child/>world</root>`))
	if err != nil {
		t.Fatal(err)
	}
	out := Serialize(mixed, 2)
	if !strings.Contains(out, "hello") || !strings.Contains(out, "world") {
		t.Fatalf("mixed content must survive serialization, got %q", out)
	}
}

// B15: a library <uses-feature android:required="false"> is kept when
// the main manifest declares the same feature as required.
func TestP2B15_UsesFeatureRequiredKept(t *testing.T) {
	main := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.app">
    <uses-feature android:name="android.hardware.camera" android:required="true" />
    <application android:name=".App" />
</manifest>`
	lib := `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.lib">
    <uses-feature android:name="android.hardware.camera" android:required="false" />
    <application />
</manifest>`
	out := mergeForTest(t, main, lib)
	if strings.Count(out, "android.hardware.camera") != 2 {
		t.Fatalf("both required=true and required=false uses-feature entries must survive, got:\n%s", out)
	}
	if !strings.Contains(out, `android:required="false"`) {
		t.Fatalf("required=false entry missing in:\n%s", out)
	}
}
