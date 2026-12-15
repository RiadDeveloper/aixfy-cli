package commands

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// java_version wires javac --release + Kotlin --jvm-target; the 1.8
// default is -source/-target 1.8 with -Xlint:-options (silences the
// obsolete-options warnings). --release 8 is NOT used: it hides the
// Java 9+ APIs (List.of, java.time) that extensions use and D8/R8
// desugar — see TestDesugarFixtureNoJRefs.
func TestJavaLangArgs(t *testing.T) {
	bc := newTestBuildCommand()
	def := config.NewDefaultConfig()
	if got := bc.javaLangArgs(def); !reflect.DeepEqual(got, []string{"-source", "1.8", "-target", "1.8", "-Xlint:-options"}) {
		t.Errorf("default javaLangArgs = %v, want [-source 1.8 -target 1.8 -Xlint:-options]", got)
	}
	for _, v := range []int{11, 17, 21} {
		dir := t.TempDir()
		p := filepath.Join(dir, "aixfy.yml")
		yml := "java_version: " + strconv.Itoa(v) + "\n"
		if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.LoadConfig(p)
		if err != nil {
			t.Fatalf("LoadConfig(%q): %v", yml, err)
		}
		want := []string{"--release", strconv.Itoa(v)}
		if got := bc.javaLangArgs(cfg); !reflect.DeepEqual(got, want) {
			t.Errorf("java_version %d: javaLangArgs = %v, want %v", v, got, want)
		}
		if cfg.JvmTarget() != strconv.Itoa(v) {
			t.Errorf("java_version %d: JvmTarget() = %q, want %q", v, cfg.JvmTarget(), strconv.Itoa(v))
		}
	}
}

// javac --release 11+ emits invokedynamic StringConcatFactory for
// string concatenation, which the compile android.jar does not
// carry — ProGuard must not fail on it. The 1.8 default emits
// StringBuilder code, so the rule appears only with a java_version.
func TestGatherProguardRulesStringConcatFactory(t *testing.T) {
	for _, tc := range []struct {
		yml  string
		want bool
	}{
		{"min_sdk: 7\n", false},
		{"java_version: 11\n", true},
		{"java_version: 17\n", true},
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
		found := false
		for _, r := range rules {
			if r == "-dontwarn java.lang.invoke.StringConcatFactory" {
				found = true
			}
		}
		if found != tc.want {
			t.Errorf("LoadConfig(%q): StringConcatFactory dontwarn present = %v, want %v", tc.yml, found, tc.want)
		}
	}
}
