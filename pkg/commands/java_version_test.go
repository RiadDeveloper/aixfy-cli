package commands

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"aixfy/pkg/config"
)

// java_version wires javac --release + Kotlin --jvm-target; the 1.8
// default keeps the historical -source/-target pair byte-identical.
func TestJavaLangArgs(t *testing.T) {
	bc := newTestBuildCommand()
	def := config.NewDefaultConfig()
	if got := bc.javaLangArgs(def); !reflect.DeepEqual(got, []string{"-source", "1.8", "-target", "1.8"}) {
		t.Errorf("default javaLangArgs = %v, want [-source 1.8 -target 1.8]", got)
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
