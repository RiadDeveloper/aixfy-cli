package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The R8 debug-attribute strip must remove exactly the debug
// attributes (SourceFile, SourceDebugExtension, LineNumberTable,
// LocalVariableTable, LocalVariableTypeTable) and nothing else — Signature,
// InnerClasses and RuntimeVisibleAnnotations survive, the class
// still runs identically, and two strips of the same input are
// byte-identical. Real R8 output carries none of
// Signature/InnerClasses/Exceptions (R8 keeps only
// RuntimeVisibleAnnotations), so this proves preservation on
// synthetic input only — the strip removes nothing it should
// keep, not that R8 emits them.

const stripMarkerSource = `import java.lang.annotation.*;
import java.util.List;

@Retention(RetentionPolicy.RUNTIME)
@interface StripMarker {
  String value();
}

public class StripMarkerTest {
  public static class Inner { public int x; }

  @StripMarker("hello")
  public <T extends Number> List<T> genericMethod(List<T> in) throws java.io.IOException {
    int a = 1;
    int b = 2;
    int c = a + b;
    System.out.println(c);
    if (in == null) {
      throw new java.io.IOException("null");
    }
    return in;
  }

  public static void main(String[] args) throws Exception {
    StripMarkerTest t = new StripMarkerTest();
    System.out.println(t.genericMethod(java.util.List.of(1, 2)));
    System.out.println(new Inner());
  }
}
`

func testStripJar(t *testing.T, dir, jarName string, entries map[string][]byte) string {
	t.Helper()
	jarPath := filepath.Join(dir, jarName)
	f, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for _, name := range []string{"StripMarker.class", "StripMarkerTest.class", "StripMarkerTest$Inner.class"} {
		data, ok := entries[name]
		if !ok {
			continue
		}
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetModTime(time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC))
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return jarPath
}

func testJavapAttrs(t *testing.T, java, jarPath, className string) string {
	t.Helper()
	// javap ships next to java in the same JDK bin dir.
	javap := filepath.Join(filepath.Dir(java), "javap")
	cmd := exec.Command(javap, "-v", "-p", "-classpath", jarPath, className)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("javap -v %s: %v\n%s", className, err, out)
	}
	return string(out)
}

func testStripMarker(t *testing.T) string {
	t.Helper()
	java := testJDKTool(t, "java")
	javac := testJDKTool(t, "javac")
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "lib", "tools", "asm-9.11.1.jar")
	if _, err := os.Stat(asmJar); err != nil {
		t.Fatalf("asm-9.11.1.jar is missing from lib/tools: %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "StripMarkerTest.java"), []byte(stripMarkerSource), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(javac, "-g", "StripMarkerTest.java")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac -g: %v\n%s", err, out)
	}
	entries := map[string][]byte{}
	for _, name := range []string{"StripMarker.class", "StripMarkerTest.class", "StripMarkerTest$Inner.class"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		entries[name] = b
	}
	// Sanity: the input really has the debug attributes.
	before := testJavapAttrs(t, java, testStripJar(t, dir, "before.jar", entries), "StripMarkerTest")
	if !strings.Contains(before, "LineNumberTable:") || !strings.Contains(before, "SourceFile:") {
		t.Fatal("test setup: input class has no debug attributes to strip")
	}

	toolPath := filepath.Join(dir, "StripDebug.java")
	if err := os.WriteFile(toolPath, []byte(stripDebugJava), 0644); err != nil {
		t.Fatal(err)
	}
	jarPath := testStripJar(t, dir, "marker.jar", entries)
	cmd = exec.Command(java, "-cp", asmJar, toolPath, jarPath)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strip tool: %v\n%s", err, out)
	}
	stripped, ok := testClassBytesFromJar(t, jarPath, "StripMarkerTest.class")
	if !ok {
		t.Fatal("StripMarkerTest.class is missing from the stripped jar")
	}
	if len(stripped) == 0 {
		t.Fatal("stripped class is empty")
	}
	return jarPath
}

func TestStripDebugAttributes(t *testing.T) {
	java := testJDKTool(t, "java")
	jarPath := testStripMarker(t)

	after := testJavapAttrs(t, java, jarPath, "StripMarkerTest")
	for _, gone := range []string{"LineNumberTable:", "SourceFile:", "LocalVariableTable:", "LocalVariableTypeTable:"} {
		if strings.Contains(after, gone) {
			t.Errorf("stripped class still has %q:\n%s", gone, after)
		}
	}
	// Everything else survives: generics, the inner class and the
	// runtime-visible annotation.
	for _, want := range []string{"Signature:", "InnerClasses:", "RuntimeVisibleAnnotations:"} {
		if !strings.Contains(after, want) {
			t.Errorf("stripped class lost %q:\n%s", want, after)
		}
	}
	// The stripped class still runs and prints the same values.
	cmd := exec.Command(java, "-cp", jarPath, "StripMarkerTest")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the stripped class: %v\n%s", err, out)
	}
	want := "3\n[1, 2]\nStripMarkerTest$Inner@"
	if !strings.HasPrefix(string(out), "3\n[1, 2]\n") || !strings.Contains(string(out), "StripMarkerTest$Inner@") {
		t.Fatalf("stripped class printed %q, want prefix %q", out, want)
	}
}

func TestStripDebugAttributesReproducible(t *testing.T) {
	// Two strips of the same input jar must be byte-identical:
	// entry order and times are preserved, compression is
	// deterministic, and the ASM rewrite depends only on the input.
	java := testJDKTool(t, "java")
	_ = java
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "lib", "tools", "asm-9.11.1.jar")
	javac := testJDKTool(t, "javac")

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "StripMarkerTest.java"), []byte(stripMarkerSource), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(javac, "-g", "StripMarkerTest.java")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac -g: %v\n%s", err, out)
	}
	entries := map[string][]byte{}
	for _, name := range []string{"StripMarker.class", "StripMarkerTest.class", "StripMarkerTest$Inner.class"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		entries[name] = b
	}
	toolPath := filepath.Join(dir, "StripDebug.java")
	if err := os.WriteFile(toolPath, []byte(stripDebugJava), 0644); err != nil {
		t.Fatal(err)
	}
	jarA := testStripJar(t, dir, "a.jar", entries)
	jarB := testStripJar(t, dir, "b.jar", entries)
	for _, jarPath := range []string{jarA, jarB} {
		cmd = exec.Command(java, "-cp", asmJar, toolPath, jarPath)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("strip tool on %s: %v\n%s", jarPath, err, out)
		}
	}
	bytesA, err := os.ReadFile(jarA)
	if err != nil {
		t.Fatal(err)
	}
	bytesB, err := os.ReadFile(jarB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytesA, bytesB) {
		t.Fatalf("two strips of the same input differ: %d bytes vs %d bytes", len(bytesA), len(bytesB))
	}
}
