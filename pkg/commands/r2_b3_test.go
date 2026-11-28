package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// TestCompileXtendFilesSymlinkedSrcSubdir (R2-B3): a .xtend file under
// a symlinked src/ subdir must compile like any other .xtend file.
// listSourceFiles follows the symlink (A-P2-7) so the file is found,
// but compileXtendFiles used to compute the expected Java output
// with filepath.Rel(SrcDir, f) — for a target-based path that
// escapes src/ (../...) so the expected path never exists and the
// build failed with "Xtend compiler produced no Java" even though
// the Java was generated.
func TestCompileXtendFilesSymlinkedSrcSubdir(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	t.Setenv("AIXFY_HOME", repoRoot)
	javaExe := "/home/hatch/workspace/tools/jdk-17/bin/java"
	if _, err := os.Stat(javaExe); err != nil {
		t.Skip("no JDK 17 in the sandbox, skipping real-compiler test")
	}
	xbase := filepath.Join(repoRoot, "dependencies/org/eclipse/xtext/org.eclipse.xtext.xbase.lib/2.38.0/org.eclipse.xtext.xbase.lib-2.38.0.jar")
	xlib := filepath.Join(repoRoot, "dependencies/org/eclipse/xtend/org.eclipse.xtend.lib/2.38.0/org.eclipse.xtend.lib-2.38.0.jar")
	for _, j := range []string{xbase, xlib} {
		if _, err := os.Stat(j); err != nil {
			t.Skip("Xtend runtime lib missing from dependencies/, skipping real-compiler test")
		}
	}
	driverJar := filepath.Join(repoRoot, "compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar")
	if _, err := os.Stat(driverJar); err != nil {
		t.Skip("no bundled AixfyXtend jar in the repo, skipping driver test")
	}

	dir := t.TempDir()
	// The real sources live outside the project tree; src/ only
	// holds a symlink to them.
	realPkg := filepath.Join(dir, "real", "com", "example", "xtendtest")
	if err := os.MkdirAll(realPkg, 0755); err != nil {
		t.Fatalf("mkdir real pkg: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realPkg, "Greeter.xtend"), []byte("package com.example.xtendtest\n\nclass Greeter {\n  def String greet(String name) {\n    return \"Hello, \" + name\n  }\n}\n"), 0644); err != nil {
		t.Fatalf("write .xtend: %v", err)
	}
	projDir := filepath.Join(dir, "proj")
	linkParent := filepath.Join(projDir, "src", "com", "example")
	if err := os.MkdirAll(linkParent, 0755); err != nil {
		t.Fatalf("mkdir link parent: %v", err)
	}
	if err := os.Symlink(realPkg, filepath.Join(linkParent, "xtendtest")); err != nil {
		t.Fatalf("symlink src subdir: %v", err)
	}

	fs, err := services.NewFileService(projDir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	_, _, _, xtendFiles, err := listSourceFiles(fs.SrcDir())
	if err != nil {
		t.Fatalf("listSourceFiles: %v", err)
	}
	if len(xtendFiles) != 1 {
		t.Fatalf("expected 1 .xtend file under the symlinked subdir, got %v", xtendFiles)
	}

	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), lib: lib}
	cfg := &config.Config{MinSDK: 7, Xtend: true}
	generated, err := bc.compileXtendFiles(cfg, xtendFiles, []string{xbase, xlib})
	if err != nil {
		t.Fatalf("compileXtendFiles with symlinked src subdir: %v", err)
	}
	if len(generated) != 1 {
		t.Fatalf("expected 1 generated Java file, got %v", generated)
	}
	if !strings.HasSuffix(filepath.ToSlash(generated[0]), "com/example/xtendtest/Greeter.java") {
		t.Fatalf("generated Java is at the wrong place: %v", generated)
	}
	data, err := os.ReadFile(generated[0])
	if err != nil {
		t.Fatalf("read generated Java: %v", err)
	}
	if !strings.Contains(string(data), "public String greet(final String name)") {
		t.Fatalf("generated Java is missing the greet method:\n%s", string(data))
	}
}
