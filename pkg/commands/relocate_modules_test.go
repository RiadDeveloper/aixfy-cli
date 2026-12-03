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

// A4-L4: the relocator copies .kotlin_module files verbatim, so a
// relocated Kotlin library ships a module file naming classes that
// no longer exist. dropStaleKotlinModules drops those entries with
// a loud warning instead of shipping them stale. The module format
// stores each package as one dotted string with the file-facade
// simple names separately, so the check is per package: a module
// is stale when its bytes contain the dotted name of any relocated
// class's package.

func TestDropStaleKotlinModulesDropsStaleKeepsOthers(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module":   []byte("\x00\x00header com.example.lib tail"),
		"META-INF/other.kotlin_module": []byte("\x00\x00header com.example.other tail"),
		"com/example/lib/Foo.class":    []byte("foo"),
		"com/example/other/Bar.class":  []byte("bar"),
	})
	var warnings []string
	dropped, err := dropStaleKotlinModules(jarPath, map[string]bool{"com/example/lib/Foo": true}, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(dropped) != 1 || dropped[0] != "META-INF/lib.kotlin_module" {
		t.Fatalf("dropped = %v, want [META-INF/lib.kotlin_module]", dropped)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "META-INF/lib.kotlin_module") || !strings.Contains(warnings[0], "com.example.lib") {
		t.Fatalf("warning must name the module and the package; got %v", warnings)
	}
	kept := readDupTestJar(t, jarPath)
	if _, ok := kept["META-INF/lib.kotlin_module"]; ok {
		t.Fatal("stale module is still in the jar")
	}
	for _, want := range []string{"META-INF/other.kotlin_module", "com/example/lib/Foo.class", "com/example/other/Bar.class"} {
		if _, ok := kept[want]; !ok {
			t.Fatalf("kept entry %s is missing from the jar", want)
		}
	}
	if got := string(kept["META-INF/other.kotlin_module"]); got != "\x00\x00header com.example.other tail" {
		t.Fatalf("kept module bytes changed: %q", got)
	}
}

func TestDropStaleKotlinModulesNoOpLeavesFileUntouched(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("\x00\x00header com.example.other tail"),
		"com/example/lib/Foo.class":   []byte("foo"),
	})
	before, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	var warnings []string
	dropped, err := dropStaleKotlinModules(jarPath, map[string]bool{"com/example/lib/Foo": true}, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(dropped) != 0 || len(warnings) != 0 {
		t.Fatalf("no stale module, but dropped = %v, warnings = %v", dropped, warnings)
	}
	after, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("jar bytes changed even though nothing was dropped")
	}
	// No relocated classes at all: same no-op.
	dropped, err = dropStaleKotlinModules(jarPath, nil, func(msg string) { warnings = append(warnings, msg) })
	if err != nil || len(dropped) != 0 {
		t.Fatalf("empty relocation set: dropped = %v, err = %v", dropped, err)
	}
}

func TestDropStaleKotlinModulesSubpackageCounts(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	// The module names a subpackage of the relocated package:
	// its classes moved too (the relocate prefix covers them).
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module": []byte("pkg com.example.lib.sub end"),
	})
	dropped, err := dropStaleKotlinModules(jarPath, map[string]bool{"com/example/lib/Foo": true}, func(string) {})
	if err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(dropped) != 1 || dropped[0] != "META-INF/lib.kotlin_module" {
		t.Fatalf("subpackage module must be dropped, got %v", dropped)
	}
}

func TestDropStaleKotlinModulesNoFalsePositiveOnPrefix(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "in.jar")
	// com.example.libfoo merely starts with the relocated
	// package's name — a different package, untouched.
	writeDupTestJar(t, jarPath, map[string][]byte{
		"META-INF/lib.kotlin_module": []byte("pkg com.example.libfoo end"),
	})
	dropped, err := dropStaleKotlinModules(jarPath, map[string]bool{"com/example/lib/Foo": true}, func(string) {})
	if err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(dropped) != 0 {
		t.Fatalf("libfoo module must be kept, got dropped %v", dropped)
	}
}

// TestDropStaleKotlinModulesRealModule is the live counterpart of
// the synthetic tests above: a real kotlinc-built library with a
// top-level function (so it carries a real .kotlin_module),
// relocated with the real relocator jar, then dropped. The module
// must go; the relocated class must survive under its new name.
func TestDropStaleKotlinModulesRealModule(t *testing.T) {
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
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "Lib.kt"), []byte("package com.example.lib\n\nfun greet(name: String): String = \"hello \" + name\n\nclass Widget(val name: String)\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "classes")
	cmd := exec.Command(java, "-cp", compilerCp, "org.jetbrains.kotlin.cli.jvm.K2JVMCompiler",
		"-cp", stdlib, "-d", outDir, filepath.Join(srcDir, "Lib.kt"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("kotlinc failed: %v\n%s", err, out)
	}
	// Sanity: the compiled library really carries a .kotlin_module
	// naming the lib package — without it the test would pass
	// vacuously.
	var moduleName string
	_ = filepath.Walk(outDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(path, ".kotlin_module") {
			rel, _ := filepath.Rel(outDir, path)
			moduleName = filepath.ToSlash(rel)
		}
		return nil
	})
	if moduleName == "" {
		t.Fatal("test setup: kotlinc wrote no .kotlin_module")
	}
	moduleBytes, err := os.ReadFile(filepath.Join(outDir, moduleName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(moduleBytes, []byte("com.example.lib")) {
		t.Fatalf("test setup: %s does not name com.example.lib", moduleName)
	}
	inJar := filepath.Join(dir, "in.jar")
	jf, err := os.Create(inJar)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(jf)
	_ = filepath.Walk(outDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(outDir, path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		hdr := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate}
		hdr.SetModTime(fixedTestTime)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := jf.Close(); err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(dir, "spec.txt")
	if err := os.WriteFile(specPath, []byte("prefix com/example/app/repacked/\nclass com/example/lib/Widget\nclass com/example/lib/LibKt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outJar := filepath.Join(dir, "out.jar")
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
	// The relocator alone leaves the stale module in place (that
	// is the finding); the drop must remove it.
	if _, ok := testClassBytesFromJar(t, outJar, moduleName); !ok {
		t.Fatalf("relocator output has no %s — the test setup changed, the drop has nothing to prove", moduleName)
	}
	var warnings []string
	dropped, err := dropStaleKotlinModules(outJar, map[string]bool{"com/example/lib/Widget": true, "com/example/lib/LibKt": true}, func(msg string) { warnings = append(warnings, msg) })
	if err != nil {
		t.Fatalf("dropStaleKotlinModules: %v", err)
	}
	if len(dropped) != 1 || dropped[0] != moduleName {
		t.Fatalf("dropped = %v, want [%s]", dropped, moduleName)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], moduleName) {
		t.Fatalf("warning must name the dropped module; got %v", warnings)
	}
	if _, ok := testClassBytesFromJar(t, outJar, moduleName); ok {
		t.Fatalf("stale %s is still in the relocated jar", moduleName)
	}
	if _, ok := testClassBytesFromJar(t, outJar, "com/example/app/repacked/com/example/lib/Widget.class"); !ok {
		t.Fatal("relocated jar has no com/example/app/repacked/com/example/lib/Widget.class")
	}
}
