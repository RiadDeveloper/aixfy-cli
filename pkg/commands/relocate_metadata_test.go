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

	"aixfy/pkg/jarsecurity"
)

// Regression test for the relocator's Kotlin @Metadata blind spot
// (GrpcClient, 2026-11-22): the relocator rewrote bytecode references
// and dotted/internal string constants, but Kotlin metadata (d2)
// stores type names in *descriptor* form — "Lcom/example/lib/Widget;"
// and generic "Ljava/util/List<Lcom/example/lib/Widget;>;" — and the
// leading 'L' defeated the boundary lookbehind, so those names
// survived relocation. ProGuard reads the metadata and then failed on
// the stale names ("can't find referenced class io.grpc.…").
//
// The test compiles a tiny Kotlin class whose field/getter types
// mention a relocated library type, runs the relocator jar over it,
// and asserts no original name survives anywhere in the class bytes
// — descriptor form, generic form, or dotted form.

// relocateMetadataWidget is the "library" class to relocate.
const relocateMetadataWidget = `package com.example.lib

class Widget(val name: String)
`

// relocateMetadataHolder is the "extension" class that references the
// library type as a field type, a generic element type, and a getter
// return type — all three land in its Kotlin @Metadata.
const relocateMetadataHolder = `package com.example.app

import com.example.lib.Widget

class Holder {
    private var widget: Widget? = null
    private var widgets: List<Widget> = emptyList()
    fun widget(): Widget? = widget
}
`

// testFindJar locates a jar by exact file name under the local Maven
// cache and the Gradle module cache, mirroring
// scripts/rebuild-relocator-jar.sh's find_jar. It returns "" when the
// jar is not present.
func testFindJar(t *testing.T, name string) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{
		filepath.Join(home, "workspace", "maven-cache", "maven2"),
		filepath.Join(home, ".gradle", "caches", "modules-2"),
	}
	for _, root := range roots {
		var found string
		_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil || found != "" {
				return nil
			}
			if !info.IsDir() && info.Name() == name {
				found = path
				return filepath.SkipAll
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

// testKotlincClasspath assembles the compiler classpath for running
// org.jetbrains.kotlin.cli.jvm.K2JVMCompiler in-process (the same set
// scripts/rebuild-relocator-jar.sh uses). It skips the test when any
// jar is missing.
func testKotlincClasspath(t *testing.T) (compilerCp, stdlib string) {
	t.Helper()
	compilerJars := []string{
		"kotlin-compiler-embeddable-2.4.21.jar",
		"kotlin-stdlib-2.4.21.jar",
		"kotlin-stdlib-jdk7-2.4.21.jar",
		"kotlin-stdlib-jdk8-2.4.21.jar",
		"annotations-13.0.jar",
		"trove4j-1.0.20200330.jar",
		"kotlin-script-runtime-2.4.21.jar",
		"kotlin-daemon-embeddable-2.4.21.jar",
		"kotlinx-coroutines-core-jvm-1.8.0.jar",
	}
	var parts []string
	for _, name := range compilerJars {
		p := testFindJar(t, name)
		if p == "" {
			t.Skipf("kotlin compiler jar %s not found in the local caches; cannot compile the fixture", name)
		}
		parts = append(parts, p)
	}
	stdlib = testFindJar(t, "kotlin-stdlib-2.4.21.jar")
	if stdlib == "" {
		t.Skip("kotlin-stdlib-2.4.21.jar not found in the local caches; cannot compile the fixture")
	}
	return strings.Join(parts, string(os.PathListSeparator)), stdlib
}

func TestRelocateRewritesKotlinMetadataDescriptors(t *testing.T) {
	java := testJDKTool(t, "java")
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	relocatorJar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "aixfy-relocator.jar")
	if _, err := os.Stat(relocatorJar); err != nil {
		t.Fatalf("aixfy-relocator.jar is missing from tools/: %v", err)
	}
	compilerCp, stdlib := testKotlincClasspath(t)

	dir := t.TempDir()
	srcDir := filepath.Join(dir, "src")
	if err := os.Mkdir(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Widget.kt"), []byte(relocateMetadataWidget), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Holder.kt"), []byte(relocateMetadataHolder), 0644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "classes")
	cmd := exec.Command(java, "-cp", compilerCp, "org.jetbrains.kotlin.cli.jvm.K2JVMCompiler",
		"-cp", stdlib, "-d", outDir,
		filepath.Join(srcDir, "Widget.kt"), filepath.Join(srcDir, "Holder.kt"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("kotlinc failed: %v\n%s", err, out)
	}
	holderBytes, err := os.ReadFile(filepath.Join(outDir, "com", "example", "app", "Holder.class"))
	if err != nil {
		t.Fatal(err)
	}
	// Sanity: the compiled fixture really does carry the descriptor
	// form in its @Metadata — without this the test would pass
	// vacuously on a compiler that emitted no metadata at all.
	if !bytes.Contains(holderBytes, []byte("Lcom/example/lib/Widget;")) {
		t.Fatal("test setup: Holder.class has no Lcom/example/lib/Widget; descriptor in its metadata")
	}
	if !bytes.Contains(holderBytes, []byte("Ljava/util/List<Lcom/example/lib/Widget;>;")) {
		t.Fatal("test setup: Holder.class has no generic List<Widget> descriptor in its metadata")
	}

	// Jar the two classes and relocate Widget under the app prefix.
	widgetBytes, err := os.ReadFile(filepath.Join(outDir, "com", "example", "lib", "Widget.class"))
	if err != nil {
		t.Fatal(err)
	}
	inJar := filepath.Join(dir, "in.jar")
	jf, err := os.Create(inJar)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(jf)
	for _, e := range []struct {
		name string
		data []byte
	}{
		{"com/example/lib/Widget.class", widgetBytes},
		{"com/example/app/Holder.class", holderBytes},
	} {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		hdr.SetModTime(fixedTestTime)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := jf.Close(); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(dir, "spec.txt")
	if err := os.WriteFile(specPath, []byte("prefix com/example/app/repacked/\nclass com/example/lib/Widget\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outJar := filepath.Join(dir, "out.jar")
	// The relocator jar only runs under the aixfy CLI
	// (docs/jar-security.md): mint a one-time token for this spawn,
	// exactly as the production relocator call does — FD 3 on Linux,
	// env fallback elsewhere.
	token, err := jarsecurity.MintToken("relocator")
	if err != nil {
		t.Fatal(err)
	}
	tokenFiles, tokenEnv, tokenCleanup, err := jarsecurity.TokenChildSetup(token)
	if err != nil {
		t.Fatal(err)
	}
	defer tokenCleanup()
	cmd = exec.Command(java, "-jar", relocatorJar, inJar, outJar, specPath)
	cmd.Env = append(os.Environ(), tokenEnv...)
	cmd.ExtraFiles = tokenFiles
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("relocator failed: %v\n%s", err, out)
	}

	outHolder, ok := testClassBytesFromJar(t, outJar, "com/example/app/Holder.class")
	if !ok {
		t.Fatal("relocated jar has no com/example/app/Holder.class")
	}
	if _, ok := testClassBytesFromJar(t, outJar, "com/example/app/repacked/com/example/lib/Widget.class"); !ok {
		t.Fatal("relocated jar has no com/example/app/repacked/com/example/lib/Widget.class")
	}
	// The descriptor form must be rewritten, plain and generic.
	if !bytes.Contains(outHolder, []byte("Lcom/example/app/repacked/com/example/lib/Widget;")) {
		t.Error("Holder.class metadata still lacks the relocated descriptor Lcom/example/app/repacked/com/example/lib/Widget;")
	}
	if !bytes.Contains(outHolder, []byte("Ljava/util/List<Lcom/example/app/repacked/com/example/lib/Widget;>;")) {
		t.Error("Holder.class metadata still lacks the relocated generic descriptor Ljava/util/List<Lcom/example/app/repacked/com/example/lib/Widget;>;")
	}
	// And no original name may survive anywhere: strip the repacked
	// forms first (they contain the original name as a suffix), then
	// the original must be gone in every spelling.
	scrubbed := bytes.ReplaceAll(outHolder, []byte("com/example/app/repacked/com/example/lib/Widget"), []byte{})
	scrubbed = bytes.ReplaceAll(scrubbed, []byte("com.example.app.repacked.com.example.lib.Widget"), []byte{})
	if idx := bytes.Index(scrubbed, []byte("com/example/lib/Widget")); idx >= 0 {
		lo := max(0, idx-40)
		hi := min(len(scrubbed), idx+60)
		t.Errorf("Holder.class still contains the original internal name com/example/lib/Widget after relocation (near offset %d): %q", idx, scrubbed[lo:hi])
	}
	if bytes.Contains(scrubbed, []byte("com.example.lib.Widget")) {
		t.Error("Holder.class still contains the original dotted name com.example.lib.Widget after relocation")
	}
}
