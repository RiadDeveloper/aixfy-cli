package commands

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

// A-M1: StripDebug and ObfuscateStrings run as precompiled classes
// (tools/strip-debug/, tools/obfuscate-strings/) instead of the
// `java Foo.java` single-file launch, which does not exist under
// the Android JVM bridge. These tests pin the three legs of that
// migration: the standalone .java sources stay identical to the
// embedded Go consts (the desktop fallback), every class file is
// hash-checked before it runs, and the precompiled class produces
// byte-identical output to the source launch.

// The standalone sources are the source of truth for the
// precompiled classes; the embedded consts are the desktop
// fallback. If one changes without the other, the class and the
// fallback silently diverge — and the class would no longer be
// what the fallback's tests prove. Line endings are normalized
// before comparing: a CRLF checkout (Windows
// core.autocrlf=true) converts the .java file but the Go const
// is compiled from the .go file as checked out, so a byte-exact
// comparison fails on Windows for a difference that is not a
// real drift. (.gitattributes also forces LF for these files;
// the normalization keeps the test green even on a checkout
// that ignored it.)
func TestPrecompiledToolSourcesMatchEmbedded(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Join(filepath.Dir(thisFile), "..", "..")
	for _, tc := range []struct {
		javaFile string
		embedded string
	}{
		{"aixfy-strip-debug/StripDebug.java", stripDebugJava},
		{"aixfy-obfuscate-strings/ObfuscateStrings.java", obfuscateStringsJava},
	} {
		got, err := os.ReadFile(filepath.Join(root, tc.javaFile))
		if err != nil {
			t.Fatalf("read %s: %v", tc.javaFile, err)
		}
		want := strings.ReplaceAll(tc.embedded, "\r\n", "\n")
		have := strings.ReplaceAll(string(got), "\r\n", "\n")
		if have != want {
			at := 0
			for at < len(have) && at < len(want) && have[at] == want[at] {
				at++
			}
			t.Fatalf("%s differs from the embedded Go const at byte %d (file %d bytes, const %d bytes) — change one, change the other, and rebuild the class; file context %q, const context %q",
				tc.javaFile, at, len(have), len(want),
				contextAround(have, at), contextAround(want, at))
		}
	}
}

// contextAround returns up to 80 bytes around offset at for a
// mismatch message — enough to see what actually differs.
func contextAround(s string, at int) string {
	lo := at - 40
	if lo < 0 {
		lo = 0
	}
	hi := at + 40
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}

// toolClassesFixture builds a FileService whose install root is a
// fake new-layout tree with the given precompiled class files
// listed in an unsigned manifest with their real hashes — the
// same shape runStripTool / obfuscateStrings resolve them from.
// (Same shape as deannotateFixture in r2_j1_test.go.)
func toolClassesFixture(t *testing.T, subdir string, files []string) (*BuildCommand, string) {
	t.Helper()
	tmpDir := t.TempDir()
	t.Setenv("AIXFY_HOME", tmpDir)
	classDir := filepath.Join(tmpDir, "tools", subdir)
	if err := os.MkdirAll(classDir, 0755); err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for _, name := range files {
		content := []byte("class-bytes-" + name)
		if err := os.WriteFile(filepath.Join(classDir, name), content, 0644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		listed["tools/"+subdir+"/"+name] = hex.EncodeToString(sum[:])
	}
	// A platform dir marks the root as a tool tree (a bare tools/
	// dir alone is NOT a marker, and without a root the check is
	// skipped as "no-install-root").
	androidJar := filepath.Join(tmpDir, "platform", "android-36", "android.jar")
	if err := os.MkdirAll(filepath.Dir(androidJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(androidJar, []byte("fake-android-jar"), 0644); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "v1.0.0",
		"files":   listed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".aixfy-tools-manifest.json"), manifest, 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(tmpDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	return &BuildCommand{fs: fs, lgr: services.NewLogger()}, classDir
}

// The precompiled classes run as JVM code, so a tampered class
// file must be refused loudly before it executes — not run
// unchecked. Tampering the inner class must trip it too: checking
// only the main class would miss it.
func TestVerifyStripDebugClassesTamperedRefuses(t *testing.T) {
	bc, classDir := toolClassesFixture(t, "strip-debug", stripDebugClassFiles)
	if err := bc.verifyStripDebugClasses(classDir); err != nil {
		t.Fatalf("verifyStripDebugClasses with good classes failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(classDir, "StripDebug$1.class"), []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	err := bc.verifyStripDebugClasses(classDir)
	if err == nil {
		t.Fatal("tampered StripDebug$1.class verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered class error = %q, want it to name the hash check", err.Error())
	}
}

func TestVerifyObfuscateStringsClassesTamperedRefuses(t *testing.T) {
	bc, classDir := toolClassesFixture(t, "obfuscate-strings", obfuscateStringsClassFiles)
	if err := bc.verifyObfuscateStringsClasses(classDir); err != nil {
		t.Fatalf("verifyObfuscateStringsClasses with good classes failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(classDir, "ObfuscateStrings$ObfuscatingVisitor.class"), []byte("tampered"), 0644); err != nil {
		t.Fatal(err)
	}
	err := bc.verifyObfuscateStringsClasses(classDir)
	if err == nil {
		t.Fatal("tampered ObfuscateStrings$ObfuscatingVisitor.class verified, want a manifest hash error")
	}
	if !strings.Contains(err.Error(), "hash") {
		t.Fatalf("tampered class error = %q, want it to name the hash check", err.Error())
	}
}

// testCommittedToolDir resolves a committed precompiled-class dir
// under tools/ (the one the build ships), failing loudly when it
// is missing instead of silently testing nothing.
func testCommittedToolDir(t *testing.T, subdir, mainClass string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", subdir)
	if _, err := os.Stat(filepath.Join(dir, mainClass)); err != nil {
		t.Fatalf("tools/%s/%s is missing — run scripts/build-%s-class.sh", subdir, mainClass, subdir)
	}
	return dir
}

// testStripMarkerEntries compiles the strip marker class with -g
// and returns its class bytes, packed the way testStripJar does.
func testStripMarkerEntries(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	javac := testJDKTool(t, "javac")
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
	return entries
}

// The precompiled StripDebug class must strip exactly what the
// source launch strips: same input, byte-identical jar out —
// otherwise the desktop pins prove nothing about the class that
// actually runs on-device.
func TestStripDebugPrecompiledClassMatchesSourceLaunch(t *testing.T) {
	java := testJDKTool(t, "java")
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	asmJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "asm-9.11.1.jar")
	if _, err := os.Stat(asmJar); err != nil {
		t.Fatalf("asm-9.11.1.jar is missing from tools/: %v", err)
	}
	classDir := testCommittedToolDir(t, "strip-debug", "StripDebug.class")

	dir := t.TempDir()
	entries := testStripMarkerEntries(t, dir)
	toolPath := filepath.Join(dir, "StripDebug.java")
	if err := os.WriteFile(toolPath, []byte(stripDebugJava), 0644); err != nil {
		t.Fatal(err)
	}
	jarA := testStripJar(t, dir, "a.jar", entries)
	jarB := testStripJar(t, dir, "b.jar", entries)
	// Source launch (the old path) on A, precompiled class on B.
	cmd := exec.Command(java, "-cp", asmJar, toolPath, jarA)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strip source launch: %v\n%s", err, out)
	}
	cp := asmJar + string(os.PathListSeparator) + classDir
	cmd = exec.Command(java, "-cp", cp, "StripDebug", jarB)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strip precompiled class: %v\n%s", err, out)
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
		t.Fatalf("precompiled StripDebug output differs from the source launch: %d bytes vs %d bytes", len(bytesB), len(bytesA))
	}
	// And the class-run jar really is stripped (not just equal
	// because both runs no-opped).
	after := testJavapAttrs(t, java, jarB, "StripMarkerTest")
	for _, gone := range []string{"LineNumberTable:", "SourceFile:"} {
		if strings.Contains(after, gone) {
			t.Errorf("precompiled-class strip left %q in the class:\n%s", gone, after)
		}
	}
	// The meta-only mode takes the same class path.
	jarC := testStripJar(t, dir, "c.jar", entries)
	cmd = exec.Command(java, "-cp", cp, "StripDebug", jarC, "meta-only")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("strip precompiled class (meta-only): %v\n%s", err, out)
	}
	metaAfter := testJavapAttrs(t, java, jarC, "StripMarkerTest")
	if !strings.Contains(metaAfter, "LineNumberTable:") {
		t.Errorf("meta-only run through the precompiled class stripped the debug attributes it must keep:\n%s", metaAfter)
	}
}

// Same equivalence proof for ObfuscateStrings: the precompiled
// class must obfuscate to byte-identical jar bytes, inject the
// decryptor, and leave a class that still runs.
func TestObfuscateStringsPrecompiledClassMatchesSourceLaunch(t *testing.T) {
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
	classDir := testCommittedToolDir(t, "obfuscate-strings", "ObfuscateStrings.class")

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Marker.java"), []byte(markerSource), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(javac, "--release", "8", "Marker.java")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("javac: %v\n%s", err, out)
	}
	classBytes, err := os.ReadFile(filepath.Join(dir, "Marker.class"))
	if err != nil {
		t.Fatal(err)
	}
	toolPath := filepath.Join(dir, "ObfuscateStrings.java")
	if err := os.WriteFile(toolPath, []byte(obfuscateStringsJava), 0644); err != nil {
		t.Fatal(err)
	}
	jarA := testJarWithClass(t, dir, "a.jar", "Marker", classBytes)
	jarB := testJarWithClass(t, dir, "b.jar", "Marker", classBytes)
	cmd = exec.Command(java, "-cp", asmJar, toolPath, jarA)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("obfuscator source launch: %v\n%s", err, out)
	}
	cp := asmJar + string(os.PathListSeparator) + classDir
	cmd = exec.Command(java, "-cp", cp, "ObfuscateStrings", jarB)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("obfuscator precompiled class: %v\n%s", err, out)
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
		t.Fatalf("precompiled ObfuscateStrings output differs from the source launch: %d bytes vs %d bytes", len(bytesB), len(bytesA))
	}
	obfBytes, ok := testClassBytesFromJar(t, jarB, "Marker.class")
	if !ok {
		t.Fatal("Marker.class is missing from the obfuscated jar")
	}
	if bytes.Contains(obfBytes, []byte("OBFUSCATE-MARKER-7f3a9-secret")) {
		t.Fatal("the marker string is still visible in the class obfuscated by the precompiled class")
	}
	// The class-run jar still runs and prints the same values.
	cmd = exec.Command(java, "-cp", jarB, "Marker")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("running the class obfuscated by the precompiled class: %v\n%s", err, out)
	}
	want := "OBFUSCATE-MARKER-7f3a9-secret\nHello, World!\nempty=[]\n"
	if got := strings.ReplaceAll(string(out), "\r\n", "\n"); got != want {
		t.Fatalf("precompiled-class obfuscation printed %q, want %q", out, want)
	}
}
