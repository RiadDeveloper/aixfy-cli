package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Xtend + ProGuard: the precompiled Xtend runtime libraries (xbase lib,
// xtend lib, Guava via xtext) reference JDK/Android-absent classes and
// members no extension ever executes. Without these -dontwarn rules
// `build -r` fails every Xtend project with "Please correct the above
// warnings first" (50 unresolved class references +
// 6 unresolved library members), while R8 tolerates them.
// Regression test for the YamlTools showcase (S11) gate failure.
func TestGatherProguardRulesXtend(t *testing.T) {
	want := []string{
		"-dontwarn java.lang.invoke.StringConcatFactory",
		"-dontwarn java.lang.reflect.AnnotatedType",
		"-dontwarn com.google.common.reflect.**",
		"-dontwarn com.google.common.hash.**",
		"-dontwarn org.eclipse.xtext.xbase.lib.util.ReflectExtensions",
	}
	for _, tc := range []struct {
		yml  string
		want bool
	}{
		{"min_sdk: 7\n", false},
		{"xtend: true\n", true},
		{"xtend: true\njava_version: 11\n", true},
	} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		if err := os.WriteFile(p, []byte(tc.yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfig(p)
		if err != nil {
			t.Fatalf("LoadConfig(%q): %v", tc.yml, err)
		}
		fs, err := services.NewFileService(dir, services.NewLogger())
		if err != nil {
			t.Fatal(err)
		}
		bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
		rules, err := bc.gatherProguardRules(cfg, "", nil)
		if err != nil {
			t.Fatalf("gatherProguardRules(%q): %v", tc.yml, err)
		}
		have := map[string]bool{}
		for _, r := range rules {
			have[r] = true
		}
		for _, w := range want {
			if have[w] != tc.want {
				t.Errorf("LoadConfig(%q): rule %q present = %v, want %v", tc.yml, w, have[w], tc.want)
			}
		}
	}
}
