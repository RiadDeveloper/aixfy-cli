package services

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Split layout (2026-12-16): the AixfyC driver jar is small and
// signed; the JetBrains engine jars beside it are unsigned and
// hash-verified by AixfycClasspath. A missing engine jar must be
// a loud error that is NOT ErrAixfycAbsent (callers fall back to
// stock kotlinc only when no driver exists at all), and the
// classpath order is driver first, then the engine jars in
// KotlinEngineJarNames order.
func TestAixfycClasspathSplitLayout(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	write := func(rel string) {
		p := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Tool-tree markers so the tmp dir resolves as the install root.
	write("platform/android-36/android.jar")
	write("tools/aixfy-processor.jar")

	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}

	// No driver at all: the fallback sentinel.
	if _, err := lib.AixfycClasspath(); !errors.Is(err, ErrAixfycAbsent) {
		t.Fatalf("no driver: err = %v, want ErrAixfycAbsent", err)
	}

	// Driver present, engine jars missing: loud, not the sentinel.
	write("compilers/kotlin-compiler/kotlin-compiler-" + KotlinEngineVersion + ".jar")
	if _, err := lib.AixfycClasspath(); err == nil || errors.Is(err, ErrAixfycAbsent) {
		t.Fatalf("driver without engine: err = %v, want a loud missing-engine error", err)
	} else if !strings.Contains(err.Error(), "engine jar") {
		t.Fatalf("driver without engine: err = %v, want it to name the engine jar", err)
	}
	if _, err := lib.AixfycJar(); err == nil {
		t.Fatal("AixfycJar succeeded with engine jars missing, want error")
	}
	if lib.HasLocalKotlin(KotlinEngineVersion) {
		t.Fatal("HasLocalKotlin true with engine jars missing, want false (sync self-heal)")
	}

	// Full split layout: driver + engines, in order.
	for _, name := range KotlinEngineJarNames() {
		write("compilers/kotlin-compiler/engine/" + name)
	}
	cp, err := lib.AixfycClasspath()
	if err != nil {
		t.Fatalf("full layout: %v", err)
	}
	if len(cp) != 1+len(KotlinEngineJarNames()) {
		t.Fatalf("classpath has %d entries, want %d", len(cp), 1+len(KotlinEngineJarNames()))
	}
	if filepath.Base(cp[0]) != "kotlin-compiler-"+KotlinEngineVersion+".jar" {
		t.Errorf("classpath[0] = %s, want the driver jar", cp[0])
	}
	for i, name := range KotlinEngineJarNames() {
		if filepath.Base(cp[i+1]) != name {
			t.Errorf("classpath[%d] = %s, want %s", i+1, cp[i+1], name)
		}
	}
	if jar, err := lib.AixfycJar(); err != nil || jar != cp[0] {
		t.Errorf("AixfycJar = %q, %v, want %q", jar, err, cp[0])
	}
}

// Same split contract for Xtend: driver present + engine jar
// missing is a loud error (not the absent sentinel, so no
// sync-box fallback); absent driver is the sentinel; the full
// layout returns [driver, engine].
func TestAixfyXtendClasspathSplitLayout(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	write := func(rel string) {
		p := filepath.Join(tmpDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("platform/android-36/android.jar")
	write("tools/aixfy-processor.jar")
	fs, err := NewFileService(tmpDir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := NewLibService(fs, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AixfyXtendClasspath(); !errors.Is(err, ErrAixfyXtendAbsent) {
		t.Fatalf("no driver: err = %v, want ErrAixfyXtendAbsent", err)
	}
	write("compilers/xtend-compiler/aixfy-xtend-compiler-" + XtendVersion + ".jar")
	if _, err := lib.AixfyXtendClasspath(); err == nil || errors.Is(err, ErrAixfyXtendAbsent) {
		t.Fatalf("driver without engine: err = %v, want a loud missing-engine error", err)
	} else if !strings.Contains(err.Error(), XtendEngineJarName) {
		t.Fatalf("driver without engine: err = %v, want it to name %s", err, XtendEngineJarName)
	}
	write("compilers/xtend-compiler/" + XtendEngineJarName)
	cp, err := lib.AixfyXtendClasspath()
	if err != nil {
		t.Fatalf("full layout: %v", err)
	}
	if len(cp) != 2 || filepath.Base(cp[0]) != "aixfy-xtend-compiler-"+XtendVersion+".jar" || filepath.Base(cp[1]) != XtendEngineJarName {
		t.Fatalf("classpath = %v, want [driver engine]", cp)
	}
}
