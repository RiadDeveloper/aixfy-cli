package commands

import (
	"strings"
	"testing"
)

func TestValidateProguardRulesValid(t *testing.T) {
	valid := []string{
		"",
		"# only a comment\n",
		"-keep class com.example.Foo { *; }\n",
		"-keep class * extends com.google.appinventor.components.runtime.AndroidNonvisibleComponent {\n    public protected *;\n}\n",
		"-keepclassmembers,allowshrinking class * { public static **[] values(); }\n",
		"-dontwarn com.example.**\n",
		"-keepattributes *Annotation*,Signature\n",
		"-keepnames class * implements com.google.appinventor.components.common.OptionList {\n    enum *;\n}\n",
		// -if condition spanning lines, guarded rule after it.
		"-if class com.example.Used\n-keep class com.example.Used { *; }\n",
		// -assumenosideeffects with a member block.
		"-assumenosideeffects class android.util.Log {\n    public static *** d(...);\n}\n",
		"-keep class com.example.Foo # trailing comment\n",
	}
	for i, content := range valid {
		if err := validateProguardRules(content, "src/proguard-rules.pro"); err != nil {
			t.Errorf("case %d: valid rules rejected: %v\n%s", i, err, content)
		}
	}
}

func TestValidateProguardRulesBad(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "typo'd directive",
			content: "-keeep class com.example.Foo { *; }\n",
			want:    "did you mean \"-keep\"",
		},
		{
			name:    "unknown directive",
			content: "-frobnicate com.example.Foo\n",
			want:    "unknown ProGuard option \"-frobnicate\"",
		},
		{
			name:    "bare class line",
			content: "com.example.Foo { *; }\n",
			want:    "must start with an option",
		},
		{
			name:    "unclosed brace",
			content: "-keep class com.example.Foo {\n    public *;\n",
			want:    "unclosed \"{\"",
		},
		{
			name:    "unmatched close brace",
			content: "-keep class com.example.Foo { *; }\n}\n",
			want:    "unmatched \"}\"",
		},
		{
			name:    "bad modifier",
			content: "-keep,allowmagic class com.example.Foo { *; }\n",
			want:    "unknown modifier \",allowmagic\"",
		},
	}
	for _, tc := range cases {
		err := validateProguardRules(tc.content, "src/proguard-rules.pro")
		if err == nil {
			t.Errorf("%s: expected an error, got nil", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q does not contain %q", tc.name, err.Error(), tc.want)
		}
		if !strings.Contains(err.Error(), "src/proguard-rules.pro:") {
			t.Errorf("%s: error %q does not name the file:line", tc.name, err.Error())
		}
	}
}

func TestCountShrinkerRules(t *testing.T) {
	rules := []string{
		"# Default rules provided by AIXFY",
		"-keep class com.example.Foo { *; }",
		"",
		"# a section header",
		"-dontwarn com.example.**",
	}
	if got := countShrinkerRules(rules); got != 2 {
		t.Errorf("countShrinkerRules = %d, want 2", got)
	}
}
