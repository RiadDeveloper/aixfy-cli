package services

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// jvmRunnerFixture builds a FileService whose install root is a
// fake new-layout tree with tools/aixfy-jvm-runner listed in an
// unsigned manifest with its real hash.
func jvmRunnerFixture(t *testing.T, runnerContent []byte) (*FileService, string) {
	t.Helper()
	t.Setenv("AIXFY_JVM_RUNNER", "")
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	runnerPath := filepath.Join(tmpDir, "tools", "aixfy-jvm-runner")
	if err := os.MkdirAll(filepath.Dir(runnerPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runnerPath, runnerContent, 0755); err != nil {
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
	sum := sha256.Sum256(runnerContent)
	manifest, err := json.Marshal(map[string]any{
		"version": "v1.0.0",
		"files": map[string]string{
			"tools/aixfy-jvm-runner": hex.EncodeToString(sum[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".aixfy-tools-manifest.json"), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return fs, runnerPath
}

// R2-J2: tools/aixfy-jvm-runner is manifest-listed but was never
// hash-verified before execution — on Android every JVM spawn goes
// through it. A tampered runner must now be refused loudly.
// (On the unfixed code no verification call existed at all: zero
// VerifyJar references to the runner, and JavaExe returned it
// unchecked. The runner only executes on Android, so this is a
// unit test driving the verification call plus the JavaExe wiring
// above — not an on-device run.)
func TestVerifyJvmRunnerTamperedRefuses(t *testing.T) {
	fs, runnerPath := jvmRunnerFixture(t, []byte("runner-bytes"))
	if err := fs.VerifyJvmRunner(); err != nil {
		t.Fatalf("VerifyJvmRunner with a good runner failed: %v", err)
	}
	if err := os.WriteFile(runnerPath, []byte("runner-bytes!"), 0755); err != nil {
		t.Fatal(err)
	}
	err := fs.VerifyJvmRunner()
	if err == nil {
		t.Fatal("tampered aixfy-jvm-runner verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered runner error = %q, want it to name the hash check", err.Error())
	}
}

// No bundled runner (bare name on PATH) has nothing to verify.
func TestVerifyJvmRunnerNoBundledRunnerOK(t *testing.T) {
	t.Setenv("AIXFY_JVM_RUNNER", "")
	tmpDir := t.TempDir()
	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.VerifyJvmRunner(); err != nil {
		t.Fatalf("VerifyJvmRunner with no bundled runner failed: %v", err)
	}
}

// An explicit AIXFY_JVM_RUNNER override is outside the tool tree
// and not manifest-covered by design.
func TestVerifyJvmRunnerEnvOverrideSkips(t *testing.T) {
	fs, runnerPath := jvmRunnerFixture(t, []byte("runner-bytes"))
	if err := os.WriteFile(runnerPath, []byte("tampered"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIXFY_JVM_RUNNER", "/nonexistent/runner")
	if err := fs.VerifyJvmRunner(); err != nil {
		t.Fatalf("VerifyJvmRunner with an env override failed: %v", err)
	}
}

// AIXFY_JVM_RUNNER points the CLI at the runner in
// nativeLibraryDir (the app sets it — Android 10+ only lets an
// app exec from there); unset, the files-dir runner is the
// fallback (Termux-style installs, where exec from the home dir
// works, depend on it).
func TestJvmRunnerExeEnvOverride(t *testing.T) {
	fs, runnerPath := jvmRunnerFixture(t, []byte("runner-bytes"))
	t.Setenv("AIXFY_JVM_RUNNER", "/data/app/lib/arm64/libaixfy_jvm_runner.so")
	if got := fs.jvmRunnerExe(); got != "/data/app/lib/arm64/libaixfy_jvm_runner.so" {
		t.Fatalf("jvmRunnerExe with AIXFY_JVM_RUNNER set = %q, want the override path", got)
	}
	t.Setenv("AIXFY_JVM_RUNNER", "")
	if got := fs.jvmRunnerExe(); got != runnerPath {
		t.Fatalf("jvmRunnerExe with AIXFY_JVM_RUNNER unset = %q, want the bundled runner %q", got, runnerPath)
	}
}
