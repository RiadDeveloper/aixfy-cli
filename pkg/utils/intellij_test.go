package utils

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDetectedJDKMajor (A-IMP-4): the JDK major comes from the
// JAVA_HOME `release` file, with the 1.8.x form mapping to 8.
func TestDetectedJDKMajor(t *testing.T) {
	for _, tc := range []struct {
		release string
		want    int
	}{
		{"JAVA_VERSION=\"17.0.21\"\n", 17},
		{"JAVA_VERSION=\"1.8.0_392\"\n", 8},
		{"JAVA_VERSION=\"21.0.5\"\n", 21},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "release"), []byte(tc.release), 0644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("JAVA_HOME", dir)
		if got := DetectedJDKMajor(); got != tc.want {
			t.Errorf("release %q: got %d, want %d", tc.release, got, tc.want)
		}
	}

	// No JAVA_VERSION anywhere and no java on PATH -> 0.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("IMPLEMENTOR=\"Eclipse Adoptium\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JAVA_HOME", dir)
	t.Setenv("PATH", t.TempDir())
	if got := DetectedJDKMajor(); got != 0 {
		t.Errorf("no version anywhere: got %d, want 0", got)
	}
}

// TestIntelliJLevelStrings pins the two mappings: 8 keeps the old
// values, newer majors use the plain form.
func TestIntelliJLevelStrings(t *testing.T) {
	if got := IntelliJLanguageLevel(8); got != "JDK_8" {
		t.Errorf("languageLevel(8) = %q, want JDK_8", got)
	}
	if got := IntelliJLanguageLevel(17); got != "JDK_17" {
		t.Errorf("languageLevel(17) = %q, want JDK_17", got)
	}
	if got := IntelliJJvmPlatform(8); got != "JVM 1.8" {
		t.Errorf("jvmPlatform(8) = %q, want JVM 1.8", got)
	}
	if got := IntelliJJvmPlatform(21); got != "JVM 21" {
		t.Errorf("jvmPlatform(21) = %q, want JVM 21", got)
	}
}
