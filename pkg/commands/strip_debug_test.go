package commands

import (
	"archive/zip"
	"bytes"
	"io"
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
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
	if _, err := os.Stat(asmJar); err != nil {
		t.Fatalf("asm-9.11.1.jar is missing from tools/: %v", err)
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
	// Java's println uses the platform line separator (\r\n on
	// Windows, \n on Unix), so normalize before comparing.
	printed := strings.ReplaceAll(string(out), "\r\n", "\n")
	if !strings.HasPrefix(printed, "3\n[1, 2]\n") || !strings.Contains(printed, "StripMarkerTest$Inner@") {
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
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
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

// NEW-13 (2026-11-27): A-P2-1 keeps Kotlin metadata (@Metadata +
// .kotlin_module) whenever the merged jars contain Kotlin code, so a
// Java project like OneSignal ships @Metadata on ~1,700 classes.
// Each @Metadata carries its full d1/d2 metadata strings in the
// constant pool — ~700 KB of it in OneSignal's shrunk jar — and
// nothing at runtime reads it: no kotlin-reflect in the closure,
// no @Serializable class survives shrinking, and
// kotlinx-serialization looks its serializers up by name, not by
// metadata. The strip therefore also drops the kotlin.Metadata
// annotation from every class except the ones that can need it at
// runtime (@Serializable classes, whose reflective serializer
// lookup runs against them) — unless kotlin-reflect itself is in
// the jar, in which case nothing is stripped. These tests prove
// that contract on synthetic input: the stubs below carry the real
// binary names (Lkotlin/Metadata;,
// Lkotlinx/serialization/Serializable;), so the ASM pass sees
// exactly what it sees on a real shrunk jar.

const metadataMarkerSource = `import java.lang.annotation.*;

@Retention(RetentionPolicy.RUNTIME)
@interface KeepMe {
  String value();
}
`

const kotlinMetadataStub = `package kotlin;
import java.lang.annotation.*;
@Retention(RetentionPolicy.RUNTIME)
@Target(ElementType.TYPE)
public @interface Metadata {
  int[] mv() default {};
  String[] d1() default {};
  String[] d2() default {};
  String xs() default "";
  String pn() default "";
  int k() default 1;
  int xi() default 0;
}
`

const kotlinxSerializableStub = `package kotlinx.serialization;
import java.lang.annotation.*;
@Retention(RetentionPolicy.RUNTIME)
@Target(ElementType.TYPE)
public @interface Serializable {
}
`

const metaPlainSource = `import java.lang.annotation.*;

@kotlin.Metadata(d1={"com/example/MetaPlain", "Lfoo/Bar;"}, d2={"PAYLOAD"})
@KeepMe("keep-me")
public class MetaPlain {
  public static void main(String[] args) {
    System.out.println("plain");
  }
}
`

const metaSerSource = `import java.lang.annotation.*;

@kotlin.Metadata(d1={"com/example/MetaSer", "Lfoo/Baz;"}, d2={"PAYLOAD"})
@kotlinx.serialization.Serializable
@KeepMe("keep-me")
public class MetaSer {
  public static void main(String[] args) {
    System.out.println("ser");
  }
}
`

// buildMetadataJar compiles the @Metadata fixtures into meta.jar
// (no stripping yet): MetaPlain carries @Metadata with a 2 KB d2
// payload, MetaSer carries @Metadata plus @Serializable, and
// withReflect adds a kotlin-reflect implementation class to the
// jar. testMetadataJar runs the strip tool over the result.
func buildMetadataJar(t *testing.T, withReflect bool) (dir, jarPath, metaPayload string) {
	t.Helper()
	javac := testJDKTool(t, "javac")

	dir = t.TempDir()
	// A 2 KB d2 payload with a marker the test can grep for in the
	// raw class bytes: it must be gone after the strip, and its
	// removal must be what shrinks the class.
	metaPayload = "META-D2-PAYLOAD-" + strings.Repeat("x", 2048)
	write := func(rel, src string) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("KeepMe.java", metadataMarkerSource)
	write("kotlin/Metadata.java", kotlinMetadataStub)
	write("kotlinx/serialization/Serializable.java", kotlinxSerializableStub)
	write("MetaPlain.java", strings.Replace(metaPlainSource, "PAYLOAD", metaPayload, 1))
	write("MetaSer.java", strings.Replace(metaSerSource, "PAYLOAD", metaPayload, 1))
	// -g on purpose: the meta-only tests need real debug
	// attributes in the input to prove the mode leaves them.
	cmd := exec.Command(javac, "-g", "KeepMe.java", "kotlin/Metadata.java",
		"kotlinx/serialization/Serializable.java", "MetaPlain.java", "MetaSer.java")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac metadata fixtures: %v\n%s", err, out)
	}
	entries := map[string][]byte{}
	for _, name := range []string{"kotlin/Metadata.class",
		"kotlinx/serialization/Serializable.class", "KeepMe.class",
		"MetaPlain.class", "MetaSer.class"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		entries[name] = b
	}
	// Sanity: the inputs really carry @Metadata with the payload.
	for _, name := range []string{"MetaPlain.class", "MetaSer.class"} {
		if !bytes.Contains(entries[name], []byte(metaPayload)) {
			t.Fatalf("test setup: %s has no d2 payload", name)
		}
	}

	jarPath = filepath.Join(dir, "meta.jar")
	f, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	writeEntry := func(name string, data []byte) {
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
	for _, name := range []string{"kotlin/Metadata.class",
		"kotlinx/serialization/Serializable.class", "KeepMe.class",
		"MetaPlain.class", "MetaSer.class"} {
		writeEntry(name, entries[name])
	}
	// A non-class entry must pass through untouched.
	writeEntry("META-INF/test.kotlin_module", []byte("kotlin-module-bytes"))
	if withReflect {
		// A kotlin-reflect implementation class in the jar: the
		// strip must then leave every @Metadata alone.
		writeEntry("kotlin/reflect/jvm/internal/ReflectionFactory.class", entries["KeepMe.class"])
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	return dir, jarPath, metaPayload
}

// testMetadataJar builds the fixture jar and runs the strip tool
// over it (mode "" for the full pass, "meta-only" for the
// pre-shrink pass), returning the stripped jar.
func testMetadataJar(t *testing.T, withReflect bool, mode string) (dir, jarPath, metaPayload string) {
	t.Helper()
	java := testJDKTool(t, "java")
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
	if _, err := os.Stat(asmJar); err != nil {
		t.Fatalf("asm-9.11.1.jar is missing from tools/: %v", err)
	}
	dir, jarPath, metaPayload = buildMetadataJar(t, withReflect)
	toolPath := filepath.Join(dir, "StripDebug.java")
	if err := os.WriteFile(toolPath, []byte(stripDebugJava), 0644); err != nil {
		t.Fatal(err)
	}
	toolArgs := []string{"-cp", asmJar, toolPath, jarPath}
	if mode != "" {
		toolArgs = append(toolArgs, mode)
	}
	cmd := exec.Command(java, toolArgs...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strip tool: %v\n%s", err, out)
	}
	return dir, jarPath, metaPayload
}

func TestStripDropsKotlinMetadata(t *testing.T) {
	java := testJDKTool(t, "java")
	_, jarPath, payload := testMetadataJar(t, false, "")

	plainAfter := testJavapAttrs(t, java, jarPath, "MetaPlain")
	if strings.Contains(plainAfter, "kotlin.Metadata") {
		t.Errorf("stripped MetaPlain still carries kotlin.Metadata:\n%s", plainAfter)
	}
	// The other runtime annotation survives, and the d2 payload
	// strings are gone from the class bytes (they lived in the
	// constant pool only because of @Metadata).
	if !strings.Contains(plainAfter, "KeepMe") {
		t.Errorf("stripped MetaPlain lost its other annotation:\n%s", plainAfter)
	}
	plainBytes, ok := testClassBytesFromJar(t, jarPath, "MetaPlain.class")
	if !ok {
		t.Fatal("MetaPlain.class is missing from the stripped jar")
	}
	if bytes.Contains(plainBytes, []byte(payload)) {
		t.Error("stripped MetaPlain still contains the @Metadata d2 payload strings")
	}
	if len(plainBytes) > 1200 {
		t.Errorf("stripped MetaPlain.class is %d bytes, want the ~2 KB d2 payload gone", len(plainBytes))
	}
	// The stripped class still runs.
	cmd := exec.Command(java, "-cp", jarPath, "MetaPlain")
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "plain" {
		t.Fatalf("running the stripped class: %v\n%s", err, out)
	}
	// The .kotlin_module resource passes through untouched.
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	found := false
	for _, f := range zr.File {
		if f.Name == "META-INF/test.kotlin_module" {
			found = true
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			if string(b) != "kotlin-module-bytes" {
				t.Errorf(".kotlin_module entry changed: %q", b)
			}
		}
	}
	if !found {
		t.Error(".kotlin_module entry is missing from the stripped jar")
	}
}

func TestStripKeepsKotlinMetadataOnSerializable(t *testing.T) {
	java := testJDKTool(t, "java")
	_, jarPath, _ := testMetadataJar(t, false, "")

	serAfter := testJavapAttrs(t, java, jarPath, "MetaSer")
	if !strings.Contains(serAfter, "kotlin.Metadata") {
		t.Errorf("stripped MetaSer lost kotlin.Metadata — @Serializable classes must keep it:\n%s", serAfter)
	}
	if !strings.Contains(serAfter, "kotlinx.serialization.Serializable") {
		t.Errorf("stripped MetaSer lost its @Serializable annotation:\n%s", serAfter)
	}
	cmd := exec.Command(java, "-cp", jarPath, "MetaSer")
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "ser" {
		t.Fatalf("running the stripped class: %v\n%s", err, out)
	}
}

func TestStripKeepsKotlinMetadataWithReflect(t *testing.T) {
	java := testJDKTool(t, "java")
	_, jarPath, _ := testMetadataJar(t, true, "")

	plainAfter := testJavapAttrs(t, java, jarPath, "MetaPlain")
	if !strings.Contains(plainAfter, "kotlin.Metadata") {
		t.Errorf("MetaPlain lost kotlin.Metadata even though kotlin-reflect is in the jar:\n%s", plainAfter)
	}
}

// TestStripKeepsKotlinMetadataWithReflectInSeparateJar (A4-L2):
// kotlin-reflect can ship whole — a shared_deps jar or a resource
// AAR shipped as-is — without merging, so the merged jar alone
// carries no reflect classes. The strip tool must still leave
// every @Metadata alone when such a jar is passed to it as an
// extra argument (the pre-shrink meta-only pass and the full
// post-R8 pass alike). Without the extra jar the same input loses
// its @Metadata (TestStripDropsKotlinMetadata).
func TestStripKeepsKotlinMetadataWithReflectInSeparateJar(t *testing.T) {
	for _, mode := range []string{"", "meta-only"} {
		t.Run("mode="+mode, func(t *testing.T) {
			java := testJDKTool(t, "java")
			_, thisFile, _, ok := runtime.Caller(0)
			if !ok {
				t.Fatal("runtime.Caller failed")
			}
			asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
			if _, err := os.Stat(asmJar); err != nil {
				t.Fatalf("asm-9.11.1.jar is missing from tools/: %v", err)
			}
			_, jarPath, _ := buildMetadataJar(t, false)
			// A separate jar carrying only a kotlin-reflect
			// implementation class: the merged jar has none.
			reflectJar := filepath.Join(filepath.Dir(jarPath), "reflect.jar")
			f, err := os.Create(reflectJar)
			if err != nil {
				t.Fatal(err)
			}
			zw := zip.NewWriter(f)
			hdr := &zip.FileHeader{Name: "kotlin/reflect/jvm/internal/ReflectionFactory.class", Method: zip.Deflate}
			hdr.SetModTime(time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC))
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte("fake reflect class")); err != nil {
				t.Fatal(err)
			}
			if err := zw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			toolPath := filepath.Join(filepath.Dir(jarPath), "StripDebug.java")
			if err := os.WriteFile(toolPath, []byte(stripDebugJava), 0644); err != nil {
				t.Fatal(err)
			}
			toolArgs := []string{"-cp", asmJar, toolPath, jarPath}
			if mode != "" {
				toolArgs = append(toolArgs, mode)
			}
			toolArgs = append(toolArgs, reflectJar)
			cmd := exec.Command(java, toolArgs...)
			cmd.Dir = filepath.Dir(jarPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("strip tool: %v\n%s", err, out)
			}
			plainAfter := testJavapAttrs(t, java, jarPath, "MetaPlain")
			if !strings.Contains(plainAfter, "kotlin.Metadata") {
				t.Errorf("MetaPlain lost kotlin.Metadata even though kotlin-reflect is in the separate jar (mode %q):\n%s", mode, plainAfter)
			}
		})
	}
}

func TestStripMetadataReproducible(t *testing.T) {
	java := testJDKTool(t, "java")
	_ = java
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
	_, jarA, _ := testMetadataJar(t, false, "")
	// Strip the already-stripped jar a second time: a no-op on the
	// metadata (already gone) and byte-identical overall.
	toolPath := filepath.Join(filepath.Dir(jarA), "StripDebug.java")
	cmd := exec.Command(java, "-cp", asmJar, toolPath, jarA)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("second strip: %v\n%s", err, out)
	}
	bytesA, err := os.ReadFile(jarA)
	if err != nil {
		t.Fatal(err)
	}
	_, jarB, _ := testMetadataJar(t, false, "")
	bytesB, err := os.ReadFile(jarB)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytesA, bytesB) {
		t.Fatalf("two strips of the same input differ: %d bytes vs %d bytes", len(bytesA), len(bytesB))
	}
}

func TestStripMetadataOnlyKeepsDebugAttributes(t *testing.T) {
	java := testJDKTool(t, "java")
	_, jarPath, payload := testMetadataJar(t, false, "meta-only")

	plainAfter := testJavapAttrs(t, java, jarPath, "MetaPlain")
	if strings.Contains(plainAfter, "kotlin.Metadata") {
		t.Errorf("meta-only strip left kotlin.Metadata on MetaPlain:\n%s", plainAfter)
	}
	// The pre-shrink pass must touch nothing else: the debug
	// attributes stay (the shrinkers strip them themselves),
	// the other annotation stays, and the class still runs.
	for _, want := range []string{"LineNumberTable:", "SourceFile:", "KeepMe"} {
		if !strings.Contains(plainAfter, want) {
			t.Errorf("meta-only strip removed %q, it must only drop kotlin.Metadata:\n%s", want, plainAfter)
		}
	}
	plainBytes, ok := testClassBytesFromJar(t, jarPath, "MetaPlain.class")
	if !ok {
		t.Fatal("MetaPlain.class is missing from the stripped jar")
	}
	if bytes.Contains(plainBytes, []byte(payload)) {
		t.Error("meta-only stripped MetaPlain still contains the @Metadata d2 payload strings")
	}
	cmd := exec.Command(java, "-cp", jarPath, "MetaPlain")
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "plain" {
		t.Fatalf("running the stripped class: %v\n%s", err, out)
	}
}

func TestStripMetadataOnlyKeepsSerializable(t *testing.T) {
	java := testJDKTool(t, "java")
	_, jarPath, _ := testMetadataJar(t, false, "meta-only")

	serAfter := testJavapAttrs(t, java, jarPath, "MetaSer")
	if !strings.Contains(serAfter, "kotlin.Metadata") {
		t.Errorf("meta-only strip dropped kotlin.Metadata from @Serializable MetaSer:\n%s", serAfter)
	}
}
