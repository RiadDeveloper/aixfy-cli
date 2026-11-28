package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// deannotateFixture builds a FileService whose install root is a
// fake new-layout tree with the four precompiled Deannotate class
// files listed in an unsigned manifest with their real hashes —
// the same shape deannotateSources resolves tools/deannotate from.
func deannotateFixture(t *testing.T) (*BuildCommand, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	classDir := filepath.Join(tmpDir, "tools", "deannotate")
	if err := os.MkdirAll(classDir, 0755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, name := range deannotateClassFiles {
		content := []byte("class-bytes-" + name)
		if err := os.WriteFile(filepath.Join(classDir, name), content, 0644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		files["tools/deannotate/"+name] = hex.EncodeToString(sum[:])
	}
	// A platform dir marks the root as a tool tree (a bare tools/
	// dir alone is NOT a marker, and without a root the check is
	// skipped as "no-install-root").
	androidJar := filepath.Join(tmpDir, "platform", "android-36", "android.jar")
	if err := os.MkdirAll(filepath.Dir(androidJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(androidJar, []byte("fake-android-jar"), 0644); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "v1.0.0",
		"files":   files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".aixfy-tools-manifest.json"), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(tmpDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return &BuildCommand{fs: fs, lgr: services.NewLogger()}, classDir
}

// R2-J1: the precompiled Deannotate classes run as JVM code, so a
// tampered class file must be refused loudly before it executes —
// not run unchecked. (On the unfixed code this check did not exist
// at all: deannotateSources never verified the class files.)
func TestVerifyDeannotateClassesTamperedRefuses(t *testing.T) {
	bc, classDir := deannotateFixture(t)
	if err := bc.verifyDeannotateClasses(classDir); err != nil {
		t.Fatalf("verifyDeannotateClasses with good classes failed: %v", err)
	}
	// Tamper the inner class: the main class alone being checked
	// would miss it.
	if err := os.WriteFile(filepath.Join(classDir, "Deannotate$1.class"), []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	err := bc.verifyDeannotateClasses(classDir)
	if err == nil {
		t.Fatal("tampered Deannotate$1.class verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered class error = %q, want it to name the hash check", err.Error())
	}
}
