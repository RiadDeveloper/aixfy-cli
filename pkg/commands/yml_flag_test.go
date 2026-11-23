package commands

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// --yml (build / sync / sync build): an alternate config file instead
// of the default aixfy.yml search. The flag must exist on all three
// commands, a missing file must fail loudly naming the path, and an
// alternate file must load (strictly decoded, same as the default).

func TestYmlFlagExistsOnBuildSyncAndSyncBuild(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")
	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	for _, path := range [][]string{{"build"}, {"sync"}, {"sync", "build"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		f := cmd.Flags().Lookup("yml")
		if f == nil {
			t.Fatalf("aixfy %v has no --yml flag", path)
		}
		if f.Shorthand != "" {
			t.Fatalf("aixfy %v --yml has shorthand %q, want none", path, f.Shorthand)
		}
		if f.Value.Type() != "string" {
			t.Fatalf("aixfy %v --yml is %q, want a string flag", path, f.Value.Type())
		}
		// --help must still work for each command (flag merge).
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("aixfy %v --help: %v", path, err)
		}
	}
}

// --yml (deps tree / test / ide / doctor / jetify): the same
// alternate-config flag build / sync / sync build already had
// (P2-12). An alt-config project could build with --yml alt.yml
// but not be inspected with the same file, so these commands
// read a different config (or failed with "aixfy.yml is missing").
func TestYmlFlagExistsOnTreeTestIdeDoctorJetify(t *testing.T) {
	root := &cobra.Command{Use: "aixfy"}
	root.PersistentFlags().StringVar(&dirFlag, "dir", "", "Pass to manually specify project directory.")
	root.PersistentFlags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	root.PersistentFlags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not (false forces plain output).")
	registerSubcommands(root)
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	root.SilenceErrors = true
	root.SilenceUsage = true

	for _, path := range [][]string{{"deps", "tree"}, {"test"}, {"ide"}, {"doctor"}, {"jetify"}} {
		cmd, _, err := root.Find(path)
		if err != nil {
			t.Fatalf("Find(%v): %v", path, err)
		}
		f := cmd.Flags().Lookup("yml")
		if f == nil {
			t.Fatalf("aixfy %v has no --yml flag", path)
		}
		if f.Shorthand != "" {
			t.Fatalf("aixfy %v --yml has shorthand %q, want none", path, f.Shorthand)
		}
		if f.Value.Type() != "string" {
			t.Fatalf("aixfy %v --yml is %q, want a string flag", path, f.Value.Type())
		}
		// --help must still work for each command (flag merge).
		root.SetArgs(append(append([]string{}, path...), "--help"))
		if err := root.Execute(); err != nil {
			t.Fatalf("aixfy %v --help: %v", path, err)
		}
	}
}

func TestApplyYmlFlag(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: 1.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	alt := filepath.Join(dir, "alt.yml")
	if err := os.WriteFile(alt, []byte("version: 2.0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Empty flag: no override, default search untouched.
	if err := applyYmlFlag(fs, ""); err != nil {
		t.Fatalf("applyYmlFlag(\"\") = %v, want nil", err)
	}
	if got := fs.ConfigFile(); got != filepath.Join(dir, "aixfy.yml") {
		t.Errorf("ConfigFile() after empty --yml = %q, want the default aixfy.yml", got)
	}

	// Existing alternate file: the override points at it.
	if err := applyYmlFlag(fs, "alt.yml"); err != nil {
		t.Fatalf("applyYmlFlag(\"alt.yml\") = %v, want nil", err)
	}
	if got := fs.ConfigFile(); got != alt {
		t.Errorf("ConfigFile() after --yml alt.yml = %q, want %q", got, alt)
	}

	// Missing file: a loud error naming the path as given — not a
	// silent fall back to aixfy.yml (sync would otherwise carry on
	// syncing dev-deps only and say nothing about the missing file).
	err = applyYmlFlag(fs, "nope.yml")
	if err == nil {
		t.Fatal("applyYmlFlag(\"nope.yml\") = nil, want an error naming the file")
	}
	if !strings.Contains(err.Error(), "nope.yml") {
		t.Errorf("applyYmlFlag(\"nope.yml\") error %q does not name the file", err)
	}
}

func TestLoadConfigThroughYmlOverride(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// Default config says 1.0, the alternate says 2.0 with a
	// different min_sdk: loading through the override must return
	// the alternate's values, strictly decoded like the default.
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("version: '1.0'\nmin_sdk: 21\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "alt.yml"), []byte("version: '2.0'\nmin_sdk: 24\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatalf("LoadConfig(default): %v", err)
	}
	if cfg.Version != "1.0" || cfg.MinSDK != 21 {
		t.Fatalf("LoadConfig(default) = version %q min_sdk %d, want 1.0 / 21", cfg.Version, cfg.MinSDK)
	}

	if err := applyYmlFlag(fs, "alt.yml"); err != nil {
		t.Fatalf("applyYmlFlag: %v", err)
	}
	cfg, err = config.LoadConfig(fs.ConfigFile())
	if err != nil {
		t.Fatalf("LoadConfig(--yml alt.yml): %v", err)
	}
	if cfg.Version != "2.0" || cfg.MinSDK != 24 {
		t.Fatalf("LoadConfig(--yml alt.yml) = version %q min_sdk %d, want 2.0 / 24", cfg.Version, cfg.MinSDK)
	}

	// Strict decoding still applies to the alternate file: an
	// unknown key must fail, not be swallowed.
	if err := os.WriteFile(filepath.Join(dir, "bad.yml"), []byte("version: '3.0'\nmin_skd: 99\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := applyYmlFlag(fs, "bad.yml"); err != nil {
		t.Fatalf("applyYmlFlag(bad.yml): %v", err)
	}
	if _, err := config.LoadConfig(fs.ConfigFile()); err == nil {
		t.Fatal("LoadConfig(--yml bad.yml) = nil, want a strict-decoding error for the unknown key")
	}

	// Backstop for direct callers that skip applyYmlFlag: a missing
	// override file still errors from LoadConfig, naming the path.
	fs.SetConfigFile("gone.yml")
	if _, err := config.LoadConfig(fs.ConfigFile()); err == nil {
		t.Fatal("LoadConfig(missing override) = nil, want an error")
	} else if !strings.Contains(err.Error(), "gone.yml") {
		t.Errorf("LoadConfig(missing override) error %q does not name the file", err)
	}
}

func TestNormalizeArgsYml(t *testing.T) {
	got := normalizeArgs([]string{"aixfy", "build", "-yml", "alt.yml"})
	want := []string{"aixfy", "build", "--yml", "alt.yml"}
	if len(got) != len(want) {
		t.Fatalf("normalizeArgs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("normalizeArgs = %v, want %v", got, want)
		}
	}
}
