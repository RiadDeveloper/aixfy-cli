package services

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHealCrossRootNewLayout(t *testing.T) {
	root := t.TempDir()
	jar := filepath.Join(root, "compilers", "kotlin-runtime", "org", "jetbrains", "annotations", "13.0", "annotations-13.0.jar")
	if err := os.MkdirAll(filepath.Dir(jar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jar, []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	stale := "/tmp/other-install/compilers/kotlin-runtime/org/jetbrains/annotations/13.0/annotations-13.0.jar"
	if got := healCrossRootPath(root, stale); got != jar {
		t.Fatalf("healCrossRootPath = %q, want %q", got, jar)
	}
	// A shallow folder that only shares a tool-dir name stays put.
	if got := healCrossRootPath(root, "/home/user/runtime/foo.jar"); got != "" {
		t.Fatalf("shallow path healed to %q, want no healing", got)
	}
	// A Maven path never heals into the tool tree.
	maven := "/home/user/.m2/com/google/android/material/material/1.9.0/material-1.9.0.aar"
	if got := healCrossRootPath(root, maven); got != "" {
		t.Fatalf("maven path healed to %q, want no healing", got)
	}
}
