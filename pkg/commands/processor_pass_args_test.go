package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// TestProcessorPassNamesProcessorExplicitly pins the -processor
// argument on the processor pass: without it javac discovers
// processors by ServiceLoader-scanning every jar on the compile
// classpath (opening and SHA-verifying signed jars), which JFR
// showed as the biggest single cost inside the pass — and any
// dependency jar's Processor service would run there too.
func TestProcessorPassNamesProcessorExplicitly(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tools", "aixfy-processor.jar"), []byte("dummy"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	src := filepath.Join(dir, "Main.java")
	if err := os.WriteFile(src, []byte("class Main {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	argsFile, _, err := bc.prepareProcessorPass(&config.Config{}, nil, []string{src})
	if err != nil {
		t.Fatalf("prepareProcessorPass: %v", err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := string(raw)
	if !strings.Contains(args, "-processor\n") &&
		!strings.Contains(args, `"-processor"`) {
		t.Fatalf("processor args do not name -processor explicitly:\n%s", args)
	}
	if !strings.Contains(args, "com.riaddeveloper.aixfy.annotationprocessor.AixfyProcessor") {
		t.Fatalf("processor args do not name AixfyProcessor:\n%s", args)
	}
}
