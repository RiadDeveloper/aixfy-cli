package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestKtSourcesWithoutKotlinKeyKeepModule (R2-B4): a project with
// .kt sources and the Kotlin stdlib under dependencies: — but no
// `kotlin:` key in aixfy.yml — must still ship its own
// .kotlin_module. keepKotlin used to be derived from the config
// only (--kt / cfg.Kotlin.Enabled), while compile() compiles .kt
// files whenever they exist; the extension's own
// META-INF/main.kotlin_module was dropped from sources.jar and the
// merge, and only the stdlib's modules survived (via the A-P2-1
// dependency-jars flip, which never sees the project's own
// sources).
func TestKtSourcesWithoutKotlinKeyKeepModule(t *testing.T) {
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtBasic")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtBasic fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	// Strip the kotlin_version: line — the only thing that
	// auto-enables Kotlin in the config. The stdlib stays under
	// dependencies:, and the .kt source stays in src/.
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtBasicNoKey", func(yml string) string {
		var kept []string
		for _, line := range strings.Split(yml, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "kotlin_version:") {
				continue
			}
			kept = append(kept, line)
		}
		return strings.Join(kept, "\n")
	})
	z, err := zip.OpenReader(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var jarName string
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, "/files/AndroidRuntime.jar") {
			jarName = f.Name
		}
	}
	if jarName == "" {
		t.Fatalf("AndroidRuntime.jar missing from %s", aixPath)
	}
	var jarBytes []byte
	for _, f := range z.File {
		if f.Name == jarName {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			rc.Close()
			jarBytes = buf.Bytes()
		}
	}
	jz, err := zip.NewReader(bytes.NewReader(jarBytes), int64(len(jarBytes)))
	if err != nil {
		t.Fatal(err)
	}
	var hasOwnModule, hasComponent bool
	for _, f := range jz.File {
		if f.Name == "META-INF/main.kotlin_module" {
			hasOwnModule = true
		}
		if f.Name == "com/riaddeveloper/ktbasic/KtBasic.class" {
			hasComponent = true
		}
	}
	if !hasComponent {
		t.Fatalf("KtBasic.class missing from AndroidRuntime.jar in %s", aixPath)
	}
	if !hasOwnModule {
		t.Fatalf("META-INF/main.kotlin_module missing from AndroidRuntime.jar in %s — the extension's own Kotlin module was dropped although .kt sources were compiled", aixPath)
	}
}
