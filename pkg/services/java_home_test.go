package services

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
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

// normalizeTestPath folds a path the way production resolves it:
// jdkHomeFromPATH runs filepath.EvalSymlinks, which expands 8.3
// short names on Windows — so a TempDir path spelled RUNNER~1
// never equals the long form production returns unless both sides
// are canonicalized first. (CI run 47005857142: the fallback
// returned C:\Users\runneradmin\... while the test expected
// C:\Users\RUNNER~1\... — same directory, different spelling.
// Production is correct; the test must fold.) On non-Windows
// EvalSymlinks is still the right fold: it resolves the /tmp
// symlink macOS puts under TempDir paths the same way.
func normalizeTestPath(t *testing.T, p string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}
	return strings.ToLower(filepath.Clean(p))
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

// JavaHomeDirWithPATHFallback (scripted-pty create warning,
// 2026-12-03): a JAVA_HOME that points at a JRE (bin/java but no
// bin/javac), a stale path, or a typo falls back to the JDK on
// PATH — the same JDK the JAVA_HOME-unset case resolves to —
// instead of erroring before any PATH lookup. The strict
// JavaHomeDir keeps erroring: build/doctor rely on it, so only
// the fallback path forgives a bad JAVA_HOME. When no JDK exists
// anywhere the error must name both causes.
func TestJavaHomeDirWithPATHFallback(t *testing.T) {
	dir := t.TempDir()
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	pathJDK := makeFakeJDK(t, dir, "path-jdk", "java", "javac")
	jre := makeFakeJDK(t, dir, "jre", "java")
	emptyBin := filepath.Join(dir, "empty-bin")
	if err := os.MkdirAll(emptyBin, 0755); err != nil {
		t.Fatal(err)
	}

	t.Run("JRE JAVA_HOME falls back to PATH JDK", func(t *testing.T) {
		t.Setenv("JAVA_HOME", jre)
		t.Setenv("PATH", filepath.Join(pathJDK, "bin"))
		if _, err := fs.JavaHomeDir(); err == nil {
			t.Fatal("JavaHomeDir must still fail on a JRE JAVA_HOME")
		}
		home, err := fs.JavaHomeDirWithPATHFallback()
		if err != nil {
			t.Fatalf("fallback must resolve the PATH JDK, got: %v", err)
		}
		// Fold both sides: production returns the EvalSymlinks
		// (long) form, the test's path is the TempDir (short)
		// form — same directory, different spelling.
		if normalizeTestPath(t, home) != normalizeTestPath(t, pathJDK) {
			t.Errorf("fallback = %q, want %q", home, pathJDK)
		}
	})

	t.Run("stale JAVA_HOME falls back to PATH JDK", func(t *testing.T) {
		t.Setenv("JAVA_HOME", filepath.Join(dir, "no-such-jdk"))
		t.Setenv("PATH", filepath.Join(pathJDK, "bin"))
		home, err := fs.JavaHomeDirWithPATHFallback()
		if err != nil {
			t.Fatalf("fallback must resolve the PATH JDK, got: %v", err)
		}
		if normalizeTestPath(t, home) != normalizeTestPath(t, pathJDK) {
			t.Errorf("fallback = %q, want %q", home, pathJDK)
		}
	})

	t.Run("valid JAVA_HOME unchanged", func(t *testing.T) {
		t.Setenv("JAVA_HOME", pathJDK)
		t.Setenv("PATH", emptyBin)
		home, err := fs.JavaHomeDirWithPATHFallback()
		if err != nil {
			t.Fatalf("valid JAVA_HOME must resolve, got: %v", err)
		}
		if home != pathJDK {
			t.Errorf("fallback = %q, want %q", home, pathJDK)
		}
	})

	t.Run("no JDK anywhere names both causes", func(t *testing.T) {
		t.Setenv("JAVA_HOME", jre)
		t.Setenv("PATH", emptyBin)
		_, err := fs.JavaHomeDirWithPATHFallback()
		if err == nil {
			t.Fatal("no JDK anywhere must fail")
		}
		// The error formats JAVA_HOME with %q, so the path appears
		// with doubled backslashes — match its quoted form, not
		// the raw path. (CI run 47005857142: the raw jre string
		// never matches the %q-escaped error text.)
		if !strings.Contains(err.Error(), strconv.Quote(jre)) || !strings.Contains(err.Error(), "javac") {
			t.Errorf("error %q must name the JRE JAVA_HOME and the missing javac", err.Error())
		}
		if !strings.Contains(err.Error(), "no JDK on PATH") {
			t.Errorf("error %q must name the failed PATH lookup", err.Error())
		}
	})

	t.Run("JAVA_HOME unset and no JDK on PATH keeps the plain PATH error", func(t *testing.T) {
		t.Setenv("JAVA_HOME", "")
		t.Setenv("PATH", emptyBin)
		_, err := fs.JavaHomeDirWithPATHFallback()
		if err == nil {
			t.Fatal("no JDK anywhere must fail")
		}
		if !strings.Contains(err.Error(), "not found in PATH") {
			t.Errorf("error %q must be the plain PATH error", err.Error())
		}
		if strings.Contains(err.Error(), "either") {
			t.Errorf("error %q must not claim a JAVA_HOME fallback was tried", err.Error())
		}
	})

	t.Run("bad java_home pin never falls back", func(t *testing.T) {
		t.Setenv("JAVA_HOME", "")
		t.Setenv("PATH", filepath.Join(pathJDK, "bin"))
		fs.SetJavaHome(jre)
		defer fs.SetJavaHome("")
		if _, err := fs.JavaHomeDirWithPATHFallback(); err == nil {
			t.Fatal("a bad java_home pin must fail, never resolve to the PATH JDK")
		} else if !strings.Contains(err.Error(), "java_home") {
			t.Errorf("error %q must blame the java_home pin", err.Error())
		}
	})
}
