package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Item 10 (next round): the resolver must know the JDK version the
// CLI already runs with, so guava-parent's <jdk> profiles never
// warn "no JDK version known" — on the phone the env/probe chain
// is empty (digit-less ".../jdk" home, no JAVA_HOME, no `java` on
// PATH). The version comes from the JDK's `release` file first
// (free, no JVM spawn); the `java -version` probe is the fallback.

func TestReadJDKReleaseVersion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "release"),
		[]byte("IMPLEMENTOR=\"Eclipse Adoptium\"\nJAVA_VERSION=\"17.0.21\"\nJAVA_VERSION_DATE=\"2026-10-20\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := readJDKReleaseVersion(dir)
	if err != nil || got != "17.0.21" {
		t.Fatalf("readJDKReleaseVersion = %q, %v, want 17.0.21, nil", got, err)
	}
	// No JAVA_VERSION line: empty, no error.
	dir2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir2, "release"), []byte("OS_ARCH=\"x86_64\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, _ := readJDKReleaseVersion(dir2); got != "" {
		t.Fatalf("readJDKReleaseVersion without JAVA_VERSION = %q, want empty", got)
	}
	// Missing file: empty + error.
	if got, err := readJDKReleaseVersion(filepath.Join(t.TempDir(), "nope")); got != "" || err == nil {
		t.Fatalf("readJDKReleaseVersion missing file = %q, %v, want empty + error", got, err)
	}
}

func TestProbeJavaVersionString(t *testing.T) {
	javaExe := filepath.Join(os.Getenv("HOME"), "workspace", "tools", "jdk-17", "bin", "java")
	if _, err := os.Stat(javaExe); err != nil {
		t.Skip("sandbox jdk-17 not present")
	}
	got, err := probeJavaVersionString(javaExe)
	if err != nil || got == "" {
		t.Fatalf("probeJavaVersionString = %q, %v, want a version", got, err)
	}
	if got[0] < '0' || got[0] > '9' {
		t.Fatalf("probeJavaVersionString = %q, want a version number", got)
	}
}

// fakeJDK builds a minimal JDK dir (bin/java + bin/javac stubs,
// optional release file) that JavaHomeDir accepts, and points
// JAVA_HOME at it.
func fakeJDK(t *testing.T, release string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"java", "javac"} {
		if err := os.WriteFile(filepath.Join(home, "bin", name), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if release != "" {
		if err := os.WriteFile(filepath.Join(home, "release"), []byte(release), 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("JAVA_HOME", home)
	t.Setenv("JAVA_VERSION", "")
	return home
}

func TestPublishKnownJDKVersionFromRelease(t *testing.T) {
	fakeJDK(t, "JAVA_VERSION=\"17.0.21\"\n")
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	resolver.SetKnownJDKVersion("")
	defer resolver.SetKnownJDKVersion("")
	// No probe allowed: the release file alone must answer, so
	// the fingerprint-skip path stays spawn-free.
	publishKnownJDKVersion(fs, services.NewLogger(), false)
	if got := resolver.KnownJDKVersion(); got != "17.0.21" {
		t.Fatalf("KnownJDKVersion after publish = %q, want 17.0.21", got)
	}
}

func TestPublishKnownJDKVersionProbeFallback(t *testing.T) {
	home := fakeJDK(t, "")
	// No release file: the probe runs the fake bin/java — point
	// it at the real JDK so the probe answers.
	realJava := filepath.Join(os.Getenv("HOME"), "workspace", "tools", "jdk-17", "bin", "java")
	if _, err := os.Stat(realJava); err != nil {
		t.Skip("sandbox jdk-17 not present")
	}
	if err := os.Remove(filepath.Join(home, "bin", "java")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realJava, filepath.Join(home, "bin", "java")); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(t.TempDir(), services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	resolver.SetKnownJDKVersion("")
	defer resolver.SetKnownJDKVersion("")
	// Probing off: nothing may be published from a releaseless JDK.
	publishKnownJDKVersion(fs, services.NewLogger(), false)
	if got := resolver.KnownJDKVersion(); got != "" {
		t.Fatalf("KnownJDKVersion with probing off = %q, want empty", got)
	}
	// Probing on: the `java -version` fallback answers.
	publishKnownJDKVersion(fs, services.NewLogger(), true)
	if got := resolver.KnownJDKVersion(); got == "" {
		t.Fatal("KnownJDKVersion after probe fallback is empty — the probe did not answer")
	}
}
