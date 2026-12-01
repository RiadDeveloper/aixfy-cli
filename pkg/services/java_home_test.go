package services

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/config"
)

// java_home (decision round 2026-11-21, §9g): a project pins its JDK
// in aixfy.yml. The value must exist, must be a directory, and must
// contain bin/java AND bin/javac — a JRE (java without javac) is not
// a JDK and fails loudly at load time instead of failing late as a
// bare exec error. An empty value means JAVA_HOME or the JDK on PATH.

// fakeExeName is the executable name the code looks for on this
// OS: java.exe on Windows, java elsewhere. The fake JDK must carry
// the name the validation actually stats.
func fakeExeName(base string) string {
	if runtime.GOOS == "windows" {
		return base + ".exe"
	}
	return base
}

func makeFakeJDK(t *testing.T, dir, name string, exes ...string) string {
	t.Helper()
	jdk := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Join(jdk, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, exe := range exes {
		if err := os.WriteFile(filepath.Join(jdk, "bin", fakeExeName(exe)), []byte(""), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return jdk
}

func TestJavaHomeValidJDK(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	jdk := makeFakeJDK(t, dir, "jdk", "java", "javac")
	fs.SetJavaHome(jdk)

	home, err := fs.JavaHomeDir()
	if err != nil {
		t.Fatalf("valid java_home must resolve, got: %v", err)
	}
	if home != jdk {
		t.Errorf("JavaHomeDir = %q, want %q", home, jdk)
	}
	if got := fs.JavaExe(); got != filepath.Join(jdk, "bin", fakeExeName("java")) {
		t.Errorf("JavaExe = %q, want the pinned JDK's java", got)
	}
	if got := fs.JavacExe(); got != filepath.Join(jdk, "bin", fakeExeName("javac")) {
		t.Errorf("JavacExe = %q, want the pinned JDK's javac", got)
	}
}

func TestJavaHomeInvalidFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		setup   func() string
		wantSub string
	}{
		{
			name:    "missing directory",
			setup:   func() string { return filepath.Join(dir, "no-such-jdk") },
			wantSub: "not a directory",
		},
		{
			name: "file not directory",
			setup: func() string {
				p := filepath.Join(dir, "a-file")
				if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
					t.Fatal(err)
				}
				return p
			},
			wantSub: "not a directory",
		},
		{
			name:    "no bin/java",
			setup:   func() string { return makeFakeJDK(t, dir, "jdk-no-java", "javac") },
			wantSub: "bin/java",
		},
		{
			name:    "JRE without javac",
			setup:   func() string { return makeFakeJDK(t, dir, "jdk-jre", "java") },
			wantSub: "javac",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs.SetJavaHome(tc.setup())
			if _, err := fs.JavaHomeDir(); err == nil {
				t.Fatalf("invalid java_home must fail loudly")
			} else if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q must mention %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestJavaHomeRelativePath(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	jdk := makeFakeJDK(t, dir, "jdk", "java", "javac")
	rel, err := filepath.Rel(dir, jdk)
	if err != nil {
		t.Fatal(err)
	}
	fs.SetJavaHome(rel)
	home, err := fs.JavaHomeDir()
	if err != nil {
		t.Fatalf("relative java_home must resolve, got: %v", err)
	}
	if home != jdk {
		t.Errorf("JavaHomeDir = %q, want %q", home, jdk)
	}
}

func TestJavaHomeConfigKey(t *testing.T) {
	dir := t.TempDir()
	jdk := makeFakeJDK(t, dir, "jdk", "java", "javac")
	yml := "java_home: '" + filepath.ToSlash(jdk) + "'\n"
	p := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(p, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(p)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.JavaHome != jdk {
		t.Errorf("JavaHome = %q, want %q", cfg.JavaHome, jdk)
	}
}
