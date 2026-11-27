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

// verifyOwnJarFixture builds a FileService whose install root is
// a fake new-layout tree, with an UNSIGNED manifest listing the
// asm jar's real hash — the same shape the deannotate / strip /
// obfuscate sites resolve tools/asm-9.11.1.jar from.
func verifyOwnJarFixture(t *testing.T) (*services.FileService, *services.Logger, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	asmPath := filepath.Join(tmpDir, "tools", "asm-9.11.1.jar")
	if err := os.MkdirAll(filepath.Dir(asmPath), 0755); err != nil {
		t.Fatal(err)
	}
	content := []byte("asm-bytes")
	if err := os.WriteFile(asmPath, content, 0644); err != nil {
		t.Fatal(err)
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
	sum := sha256.Sum256(content)
	manifest, err := json.Marshal(map[string]any{
		"version": "v1.0.0",
		"files": map[string]string{
			"tools/asm-9.11.1.jar": hex.EncodeToString(sum[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".aixfy-tools-manifest.json"), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	lgr := services.NewLogger()
	fs, err := services.NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	return fs, lgr, asmPath
}

// D-P2-8: the commands-side verifyOwnJarFile (used by the
// deannotate, strip-debug and obfuscate-strings sites for
// tools/asm-9.11.1.jar) refuses a tampered jar loudly and lets
// the untampered jar through.
func TestVerifyOwnJarFileTamperedRefuses(t *testing.T) {
	fs, lgr, asmPath := verifyOwnJarFixture(t)
	if err := verifyOwnJarFile(fs, lgr, asmPath); err != nil {
		t.Fatalf("verifyOwnJarFile with a good jar failed: %v", err)
	}
	if err := os.WriteFile(asmPath, []byte("asm-bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	err := verifyOwnJarFile(fs, lgr, asmPath)
	if err == nil {
		t.Fatal("tampered asm-9.11.1.jar verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered jar error = %q, want it to name the hash check", err.Error())
	}
}
