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

// testJDKTool finds a JDK tool (java/javac): JAVA_HOME/bin first,
// then the PATH. The test skips when there is no JDK, following the
// ide_test precedent — the obfuscator itself needs a JDK at build
// time anyway (it launches the embedded Java tool).
func testJDKTool(t *testing.T, name string) string {
	t.Helper()
	if jdk := os.Getenv("JAVA_HOME"); jdk != "" {
		p := filepath.Join(jdk, "bin", name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	t.Skipf("no JDK available (%s not found via JAVA_HOME or PATH); cannot run the obfuscator round-trip", name)
	return ""
}

// fixedTestTime is the zip epoch, so a jar built twice from the same
// bytes is byte-identical.
var fixedTestTime = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)

func testJarWithClass(t *testing.T, dir, jarName, className string, classBytes []byte) string {
	t.Helper()
	jarPath := filepath.Join(dir, jarName)
	f, err := os.Create(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	hdr := &zip.FileHeader{Name: className + ".class", Method: zip.Deflate}
	hdr.SetModTime(fixedTestTime)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(classBytes); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return jarPath
}

func testClassBytesFromJar(t *testing.T, jarPath, entryName string) ([]byte, bool) {
	t.Helper()
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name == entryName {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer rc.Close()
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			return buf.Bytes(), true
		}
	}
	return nil, false
}

const markerSource = `public class Marker {
  public static String secret() { return "OBFUSCATE-MARKER-7f3a9-secret"; }
  public static String empty() { return ""; }
  public static String greet(String name) { return "Hello, " + name + "!"; }
  public static void main(String[] args) {
    System.out.println(secret());
    System.out.println(greet("World"));
    System.out.println("empty=[" + empty() + "]");
  }
}
`

// testObfuscateMarker compiles the marker class with the given javac
// args, obfuscates the jar with the embedded tool, and returns the
// obfuscated class bytes and the whole obfuscated jar bytes.
func testObfuscateMarker(t *testing.T, javacArgs ...string) ([]byte, []byte) {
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
	if err := os.WriteFile(filepath.Join(dir, "Marker.java"), []byte(markerSource), 0644); err != nil {
		t.Fatal(err)
	}
	args := append(append([]string{}, javacArgs...), "Marker.java")
	cmd := exec.Command(javac, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac %v: %v\n%s", args, err, out)
	}
	classBytes, err := os.ReadFile(filepath.Join(dir, "Marker.class"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(classBytes, []byte("OBFUSCATE-MARKER-7f3a9-secret")) {
		t.Fatal("test setup: the marker string is not in the compiled class")
	}

	toolPath := filepath.Join(dir, "ObfuscateStrings.java")
	if err := os.WriteFile(toolPath, []byte(obfuscateStringsJava), 0644); err != nil {
		t.Fatal(err)
	}
	jarPath := testJarWithClass(t, dir, "marker.jar", "Marker", classBytes)
	cmd = exec.Command(java, "-cp", asmJar, toolPath, jarPath)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("obfuscator: %v\n%s", err, out)
	}
	obfBytes, ok := testClassBytesFromJar(t, jarPath, "Marker.class")
	if !ok {
		t.Fatal("Marker.class is missing from the obfuscated jar")
	}
	if _, ok := testClassBytesFromJar(t, jarPath, "aixfy/internal/StringDecryptor.class"); !ok {
		t.Fatal("the decryptor helper class was not injected into the jar")
	}
	if !bytes.Contains(obfBytes, []byte("aixfy/internal/StringDecryptor")) {
		t.Fatal("the obfuscated class does not reference the decryptor")
	}
	// The obfuscated class must still run and print the same values.
	cmd = exec.Command(java, "-cp", jarPath, "Marker")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the obfuscated class: %v\n%s", err, out)
	}
	want := "OBFUSCATE-MARKER-7f3a9-secret\nHello, World!\nempty=[]\n"
	// Java's println uses the platform line separator (\r\n on
	// Windows, \n on Unix), so normalize before comparing.
	got := strings.ReplaceAll(string(out), "\r\n", "\n")
	if got != want {
		t.Fatalf("obfuscated class printed %q, want %q", out, want)
	}
	jarBytes, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	return obfBytes, jarBytes
}

// The obfuscator must hide every LDC string from the class file
// while the class still decrypts to the same values at runtime —
// and two runs over the same input must be byte-identical (the key
// comes from the class name, the decryptor is generated, the
// timestamps are fixed). Compiled with --release 8, the way the
// default 1.8 build compiles: string concatenation is StringBuilder
// code with plain LDCs, so everything hides.
func TestObfuscateStringsRoundTrip(t *testing.T) {
	obfBytes, firstJar := testObfuscateMarker(t, "--release", "8")
	if bytes.Contains(obfBytes, []byte("OBFUSCATE-MARKER-7f3a9-secret")) {
		t.Fatal("the marker string is still visible in the obfuscated class")
	}
	if bytes.Contains(obfBytes, []byte("Hello, ")) {
		t.Fatal("the 'Hello, ' literal is still visible in the obfuscated class")
	}

	// Determinism: a second run over the same sources obfuscates to
	// the exact same jar bytes.
	_, secondJar := testObfuscateMarker(t, "--release", "8")
	if !bytes.Equal(firstJar, secondJar) {
		t.Fatal("two obfuscations of the same jar are not byte-identical")
	}
}

// KNOWN LIMIT, pinned: with javac 11+ (java_version 11/17/21),
// string concatenation compiles to invokedynamic
// StringConcatFactory.makeConcatWithConstants, and the literal parts
// live in the BootstrapMethods recipe string — not in an LDC — so
// this pass cannot hide them. The plain LDC marker still hides and
// the class still runs correctly; only the concatenated literals
// stay visible. Fixing it means rewriting the invokedynamic into
// StringBuilder code, which needs a local-variable allocator
// (asm-commons, not bundled) — and a delegating bootstrap is not
// an option, because StringConcatFactory does not exist on Android.
// See the README section for the full note.
func TestObfuscateStringsIndyConcatLimit(t *testing.T) {
	obfBytes, _ := testObfuscateMarker(t)
	if bytes.Contains(obfBytes, []byte("OBFUSCATE-MARKER-7f3a9-secret")) {
		t.Fatal("the marker string is still visible in the obfuscated class")
	}
	if !bytes.Contains(obfBytes, []byte("Hello, ")) {
		t.Fatal("expected the indy recipe literal 'Hello, ' to still be visible (known limit) — if it is hidden, the limit is fixed and this test must be updated")
	}
}
