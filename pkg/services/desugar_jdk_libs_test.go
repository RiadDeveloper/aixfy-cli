package services

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The bundled desugar_jdk_libs jars (tools/) are the source of
// truth for the D8 step: the implementations jar and the
// configuration jar whose desugar.json D8 needs. The extraction must
// pull the real config out of the real jar, not a hand-written copy.
func TestDesugarJdkLibsConfigExtractsRealConfig(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	toolsDir := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools")
	for _, name := range []string{"desugar_jdk_libs-2.1.5.jar", "desugar_jdk_libs_configuration-2.1.5.jar"} {
		if _, err := os.Stat(filepath.Join(toolsDir, name)); err != nil {
			t.Fatalf("bundled %s is missing from tools/: %v", name, err)
		}
	}

	// A LibService rooted at a temp dir whose lib/tools is a symlink
	// to the real tools/, so ResolveFilePath finds the bundled jars
	// through the old-layout fallback.
	root := t.TempDir()
	libDir := filepath.Join(root, "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(toolsDir, filepath.Join(libDir, "tools")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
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
	// The 2.1.5 config schema (format version 200) differs from 1.1.5's
	// (format version 3): it identifies itself with a single
	// "identifier" field instead of group_id/artifact_id/version,
	// and the synthesized prefix is "j$/" in slash notation
	// (1.1.5 wrote "j$." in dot notation) — the DEX shows it as
	// j$/time/... either way. R8/D8 9.5.33 parses format 200 fine
	// (Batch B item 3: live D8 + R8 builds of a desugar project);
	// the old bundled R8 3.3.75 could not parse it, which is why
	// 1.1.5 was the pin until then.
	if cfg["configuration_format_version"] != float64(200) {
		t.Errorf("config format version = %v, want 200 (the 2.1.5 config format)", cfg["configuration_format_version"])
	}
	if cfg["identifier"] != "com.tools.android:desugar_jdk_libs_configuration:2.1.5" {
		t.Errorf("config identity = %v, want com.tools.android:desugar_jdk_libs_configuration:2.1.5", cfg["identifier"])
	}
	if cfg["synthesized_library_classes_package_prefix"] != "j$/" {
		t.Errorf("config prefix = %v, want j$/", cfg["synthesized_library_classes_package_prefix"])
	}
}
