package services

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The bundled desugar_jdk_libs jars (lib/tools/) are the source of
// truth for the D8 step: the implementations jar and the
// configuration jar whose desugar.json D8 needs. The extraction must
// pull the real config out of the real jar, not a hand-written copy.
func TestDesugarJdkLibsConfigExtractsRealConfig(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	toolsDir := filepath.Join(filepath.Dir(thisFile), "..", "..", "lib", "tools")
	for _, name := range []string{"desugar_jdk_libs-1.1.5.jar", "desugar_jdk_libs_configuration-1.1.5.jar"} {
		if _, err := os.Stat(filepath.Join(toolsDir, name)); err != nil {
			t.Fatalf("bundled %s is missing from lib/tools: %v", name, err)
		}
	}

	// A LibService rooted at a temp dir whose lib/ is a symlink to
	// the real lib/tools, so ResolveFilePath finds the bundled jars.
	root := t.TempDir()
	libDir := filepath.Join(root, "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(toolsDir, filepath.Join(libDir, "tools")); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(root, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ls.DesugarJdkLibsJar(); err != nil {
		t.Fatalf("DesugarJdkLibsJar: %v", err)
	}
	cfgPath, err := ls.DesugarJdkLibsConfig()
	if err != nil {
		t.Fatalf("DesugarJdkLibsConfig: %v", err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("extracted config is not JSON: %v", err)
	}
	// The 1.1.5 config schema (format version 3) differs from 2.0.1's:
	// group_id/artifact_id/version fields, and the synthesized
	// prefix is "j$." in dot (package) notation — the DEX still
	// shows it as j$/time/... with slashes.
	if cfg["configuration_format_version"] != float64(3) {
		t.Errorf("config format version = %v, want 3 (the format R8 3.3.75 parses)", cfg["configuration_format_version"])
	}
	if cfg["group_id"] != "com.tools.android" || cfg["artifact_id"] != "desugar_jdk_libs" || cfg["version"] != "1.1.5" {
		t.Errorf("config identity = %v/%v/%v, want com.tools.android/desugar_jdk_libs/1.1.5", cfg["group_id"], cfg["artifact_id"], cfg["version"])
	}
	if cfg["synthesized_library_classes_package_prefix"] != "j$." {
		t.Errorf("config prefix = %v, want j$.", cfg["synthesized_library_classes_package_prefix"])
	}
}
