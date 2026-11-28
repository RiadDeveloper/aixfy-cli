package commands

import (
	"strings"
	"testing"
)

// R2-M5: renameAndroidNames renamed a nested <meta-data
// android:name> inside a component string, contradicting the
// meta-data rule (resrename.go S-3: a meta-data name is an opaque
// key, never renamed). The component's own android:name must be
// renamed; the nested meta-data key must be left untouched —
// even when it happens to equal a relocated class.
func TestRenameAndroidNamesSkipsNestedMetaData(t *testing.T) {
	classMap := map[string]string{
		"com.lib.Foo": "com.lib.repacked.Foo",
		"com.lib.Bar": "com.lib.repacked.Bar",
	}
	origPkgs := []string{"com.lib"}
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "self-closing nested meta-data",
			in:   `<activity android:name=".Foo"><meta-data android:name="com.lib.Bar" android:value="x" /></activity>`,
			want: `<activity android:name="com.lib.repacked.Foo"><meta-data android:name="com.lib.Bar" android:value="x" /></activity>`,
		},
		{
			name: "non-self-closing nested meta-data",
			in:   `<service android:name="com.lib.Foo"><meta-data android:name="com.lib.Bar" android:value="x"></meta-data></service>`,
			want: `<service android:name="com.lib.repacked.Foo"><meta-data android:name="com.lib.Bar" android:value="x"></meta-data></service>`,
		},
		{
			name: "meta-data after the component closes is untouched too",
			in:   `<activity android:name=".Foo" /><meta-data android:name="com.lib.Bar" android:value="x" />`,
			want: `<activity android:name="com.lib.repacked.Foo" /><meta-data android:name="com.lib.Bar" android:value="x" />`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renameAndroidNames(tc.in, classMap, origPkgs); got != tc.want {
				t.Fatalf("renameAndroidNames(%q) =\n%q\nwant\n%q", tc.in, got, tc.want)
			}
		})
	}
	// A string that is itself a <meta-data> element (top-level
	// meta-data strings are protected the same way) is untouched.
	if got := renameAndroidNames(`<meta-data android:name="com.lib.Bar" android:value="x" />`, classMap, origPkgs); strings.Contains(got, "repacked") {
		t.Fatalf("top-level meta-data string was renamed: %q", got)
	}
}
