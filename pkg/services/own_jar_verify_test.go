package services

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ownJarFixture builds a LibService whose install root is a fake
// new-layout tree, with an UNSIGNED manifest listing each jar's
// real hash. Unsigned means VerifyJar still hash-checks (a
// mismatch is a hard error) but a match only warns — exactly the
// policy verifyOwnJar applies — so tamper tests need no signing
// key. Each fixture gets a fresh root, so the per-process
// manifest cache never sees another test's manifest. When listed
// is non-empty, only those rel paths go into the manifest (the
// rest are present on disk but unlisted).
func ownJarFixture(t *testing.T, jars map[string][]byte, listed ...string) *LibService {
	t.Helper()
	tmpDir := t.TempDir()
	// Hermetic: NewFileService falls back to ambient AIXFY_HOME,
	// which would resolve the REAL tool tree instead of the
	// fixture.
	t.Setenv("AIXFY_HOME", tmpDir)
	list := map[string]bool{}
	for _, rel := range listed {
		list[rel] = true
	}
	files := map[string]string{}
	for rel, content := range jars {
		p := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, content, 0644); err != nil {
			t.Fatal(err)
		}
		if len(listed) > 0 && !list[rel] {
			continue
		}
		sum := sha256.Sum256(content)
		files[rel] = hex.EncodeToString(sum[:])
	}
	// A platform dir marks the root as a tool tree.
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
	lgr := NewLogger()
	fs, err := NewFileService(tmpDir, lgr)
	if err != nil {
		t.Fatal(err)
	}
	return &LibService{fs: fs, lgr: lgr}
}

// fakeDesugarConfigJar builds a minimal valid jar holding the
// desugar.json DesugarJdkLibsConfig extracts.
func fakeDesugarConfigJar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.Create("META-INF/desugar/d8/desugar.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// tamper appends a byte to the jar at path (changing its hash)
// and asserts the accessor now refuses it with a hash error.
func assertTamperedRefused(t *testing.T, path string, call func() error) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(data, '!'), 0644); err != nil {
		t.Fatal(err)
	}
	if err := call(); err == nil {
		t.Fatalf("tampered %s resolved, want a manifest hash error", path)
	} else if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered %s error = %q, want it to name the hash check", path, err.Error())
	}
}

// D-P2-8: a tampered jetifier.jar must be refused loudly; the
// untampered jar still resolves.
func TestJetifierJarTamperedRefuses(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"tools/jetifier.jar": []byte("jetifier-bytes"),
	})
	path, err := ls.JetifierJar()
	if err != nil {
		t.Fatalf("JetifierJar() with a good jar failed: %v", err)
	}
	if !strings.HasSuffix(path, "jetifier.jar") {
		t.Fatalf("JetifierJar() = %s, want the jetifier.jar path", path)
	}
	assertTamperedRefused(t, path, func() error {
		_, err := ls.JetifierJar()
		return err
	})
}

// NEW-16: a tampered d8.jar must be refused loudly; the
// untampered jar still resolves. (The routing was proven in a
// fixture by worker 7 but reverted before commit because the
// signed manifest still pinned the pre-9.5.33 hash; the
// manifest has now been regenerated + re-signed from the
// current tree, so the routing is live.)
func TestR8JarTamperedRefuses(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"optimizers/r8/d8.jar": []byte("d8-bytes"),
	})
	path, err := ls.R8Jar()
	if err != nil {
		t.Fatalf("R8Jar() with a good jar failed: %v", err)
	}
	if !strings.HasSuffix(path, "d8.jar") {
		t.Fatalf("R8Jar() = %s, want the d8.jar path", path)
	}
	assertTamperedRefused(t, path, func() error {
		_, err := ls.R8Jar()
		return err
	})
}

// D-P2-8: a tampered ProGuard jar must be refused loudly; the
// untampered jars still resolve.
func TestPgJarsTamperedRefuses(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"optimizers/proguard/proguard-7.10.0.jar": []byte("proguard-bytes"),
	})
	jars, err := ls.PgJars()
	if err != nil {
		t.Fatalf("PgJars() with a good jar failed: %v", err)
	}
	if len(jars) != 1 {
		t.Fatalf("PgJars() = %v, want 1 jar", jars)
	}
	assertTamperedRefused(t, jars[0], func() error {
		_, err := ls.PgJars()
		return err
	})
}

// FP2-20: a jar in optimizers/proguard/ that is NOT listed in the
// signed manifest must be refused loudly, not warned-and-resolved:
// the glob used to put every *.jar on ProGuard's classpath, and the
// once-per-process "no-manifest-entry" warning could already have
// been spent by an earlier jar, so a planted jar could run fully
// silent — and first in ReadDir order, ahead of the real ProGuard.
func TestPgJarsUnlistedJarRefused(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"optimizers/proguard/proguard-7.10.0.jar": []byte("proguard-bytes"),
		"optimizers/proguard/aaa-evil.jar":        []byte("evil-bytes"),
	}, "optimizers/proguard/proguard-7.10.0.jar")
	if _, err := ls.PgJars(); err == nil {
		t.Fatalf("PgJars() with a planted unlisted jar resolved, want a loud refusal")
	} else if !strings.Contains(err.Error(), "aaa-evil.jar") {
		t.Fatalf("PgJars() error = %q, want it to name the unlisted jar", err.Error())
	}
	// The listed jar alone still resolves.
	ls = ownJarFixture(t, map[string][]byte{
		"optimizers/proguard/proguard-7.10.0.jar": []byte("proguard-bytes"),
	}, "optimizers/proguard/proguard-7.10.0.jar")
	jars, err := ls.PgJars()
	if err != nil {
		t.Fatalf("PgJars() with only the listed jar failed: %v", err)
	}
	if len(jars) != 1 {
		t.Fatalf("PgJars() = %v, want 1 jar", jars)
	}
}

// D-P2-8: a tampered desugar_jdk_libs jar must be refused loudly;
// the untampered jar still resolves.
func TestDesugarJdkLibsJarTamperedRefuses(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"tools/desugar_jdk_libs-2.1.5.jar": []byte("desugar-jdk-libs-bytes"),
	})
	path, err := ls.DesugarJdkLibsJar()
	if err != nil {
		t.Fatalf("DesugarJdkLibsJar() with a good jar failed: %v", err)
	}
	assertTamperedRefused(t, path, func() error {
		_, err := ls.DesugarJdkLibsJar()
		return err
	})
}

// D-P2-8: a tampered desugar_jdk_libs_configuration jar must be
// refused loudly before its JSON is read; the untampered jar
// still extracts the config.
func TestDesugarJdkLibsConfigTamperedRefuses(t *testing.T) {
	ls := ownJarFixture(t, map[string][]byte{
		"tools/desugar_jdk_libs_configuration-2.1.5.jar": fakeDesugarConfigJar(t),
	})
	cfgPath, err := ls.DesugarJdkLibsConfig()
	if err != nil {
		t.Fatalf("DesugarJdkLibsConfig() with a good jar failed: %v", err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"version"`) {
		t.Fatalf("extracted config = %q, want the desugar.json content", data)
	}
	// Tamper the jar itself (not the extracted copy).
	jarPath, err := ls.fs.ResolveFilePath("tools", "desugar_jdk_libs_configuration-2.1.5.jar")
	if err != nil {
		t.Fatal(err)
	}
	assertTamperedRefused(t, jarPath, func() error {
		_, err := ls.DesugarJdkLibsConfig()
		return err
	})
}
