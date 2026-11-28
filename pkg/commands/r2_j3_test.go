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

// desugarBootclasspathFixture builds a FileService whose install
// root is a fake new-layout tree with tools/rt.jar listed in an
// unsigned manifest with its real hash, and points JAVA_HOME at a
// fake JDK that carries no jmods and no rt.jar — so the bundled
// tools/rt.jar is the branch desugarBootclasspath takes.
func desugarBootclasspathFixture(t *testing.T) (*BuildCommand, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	rtPath := filepath.Join(tmpDir, "tools", "rt.jar")
	if err := os.MkdirAll(filepath.Dir(rtPath), 0755); err != nil {
		t.Fatal(err)
	}
	content := []byte("rt-bytes")
	if err := os.WriteFile(rtPath, content, 0644); err != nil {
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
			"tools/rt.jar": hex.EncodeToString(sum[:]),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".aixfy-tools-manifest.json"), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	// Fake JDK: bin/java + bin/javac exist (all JavaHomeDir
	// checks), but no jmods/ and no lib/rt.jar, so the bundled
	// tools/rt.jar is what desugarBootclasspath resolves to.
	fakeJDK := filepath.Join(tmpDir, "fake-jdk")
	for _, name := range []string{"java", "javac"} {
		p := filepath.Join(fakeJDK, "bin", name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte{}, 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", fakeJDK)
	fs, err := services.NewFileService(tmpDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return &BuildCommand{fs: fs, lgr: services.NewLogger()}, rtPath
}

// R2-J3: the bundled tools/rt.jar reaches the desugarer JVM's
// bootclasspath, so a tampered rt.jar must be refused before the
// JVM starts — it used to be resolved with a bare ResolveFilePath
// and never verified, unlike the neighbouring ASM jar.
// (The desugarer only takes the bundled branch when the JDK has no
// jmods/rt.jar of its own, so the fixture fakes such a JDK.)
func TestDesugarBootclasspathTamperedRtJarRefuses(t *testing.T) {
	bc, rtPath := desugarBootclasspathFixture(t)
	got, err := bc.desugarBootclasspath()
	if err != nil {
		t.Fatalf("desugarBootclasspath with a good rt.jar failed: %v", err)
	}
	if got != rtPath {
		t.Fatalf("desugarBootclasspath = %q, want the bundled %q", got, rtPath)
	}
	if err := os.WriteFile(rtPath, []byte("rt-bytes!"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err = bc.desugarBootclasspath()
	if err == nil {
		t.Fatal("tampered tools/rt.jar verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered rt.jar error = %q, want it to name the hash check", err.Error())
	}
}
