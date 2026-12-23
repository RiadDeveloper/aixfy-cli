package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Cycle-8 round-6 batch B: B8R6-01, B8R6-02.

// B8R6-01: the B8R5-02 fix decided iconName from an up-front stat
// of AIXFY_HOME/icon.png, not from whether the copy landed — a
// directory at the icon path left hasIcon true, the scaffold kept
// iconName, assets/ stayed empty, and the fresh project's first
// build failed. The copy outcome now decides: when the copy fails,
// iconName is re-stripped from the written source (all three
// languages, mirroring the B5 missing-icon pin).
func TestCycle8R6B_CreateStripsIconNameWhenIconCopyFails(t *testing.T) {
	for _, lang := range []string{"java", "kotlin", "xtend"} {
		t.Run(lang, func(t *testing.T) {
			home := t.TempDir()
			// A directory, not a file, at the home icon path:
			// os.Stat succeeds, the copy fails.
			if err := os.MkdirAll(filepath.Join(home, "icon.png"), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AIXFY_HOME", home)
			dir := t.TempDir()
			fs, err := services.NewFileService(dir, services.NewLogger())
			if err != nil {
				t.Fatalf("NewFileService: %v", err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatalf("NewLibService: %v", err)
			}
			cc := NewCreateCommand(fs, services.NewLogger(), lib)
			var code int
			out := captureStdout(t, func() { code = cc.Run("DirIcon", "com.example", "Tester", lang, 4, false, false) })
			if code != 0 {
				t.Fatalf("create returned %d, want 0: %q", code, out)
			}
			// The embedded default icon covers a failed home-icon
			// copy too (2026-12-21): no warning, icon present.
			if strings.Contains(out, "Could not copy default icon.png") {
				t.Errorf("unexpected icon-copy warning with the embedded fallback: %q", out)
			}
			proj := filepath.Join(dir, "DirIcon")
			ext := map[string]string{"java": "java", "kotlin": "kt", "xtend": "xtend"}[lang]
			srcPath := filepath.Join(proj, "src", "com", "example", "diricon", "DirIcon."+ext)
			src, err := os.ReadFile(srcPath)
			if err != nil {
				t.Fatalf("read %s: %v", srcPath, err)
			}
			if !strings.Contains(string(src), `iconName = "icon.png"`) {
				t.Errorf("scaffolded source lost iconName although the embedded icon ships:\n%s", src)
			}
			if _, err := os.Stat(filepath.Join(proj, "assets", "icon.png")); err != nil {
				t.Errorf("embedded assets/icon.png was not written: %v", err)
			}
		})
	}
}

// B8R6-02: Xtend methods are `def` declarations — the Java method
// scanner finds zero of them, so even a discovered Xtend component
// would scaffold only the builds() fallback. The Xtend-aware scan
// finds the method and its Java-shaped parameters.
func TestCycle8R6B_ScanXtendMethods(t *testing.T) {
	src := `class XtExt extends AndroidNonvisibleComponent {
    @SimpleFunction(description = "Returns the sum.")
    def int SumAll(YailList listOfInts) {
        return 0
    }

    @SimpleFunction(description = "Greets.")
    def String Greet(String name) {
        return name
    }

    @SimpleFunction(description = "No return type.")
    def Ping() {
    }

    // @SimpleFunction public void Fake() — in a comment, not a method.
    def int NotAnnotated(int x) {
        return x
    }
}
`
	methods := scanXtendMethods(src)
	if len(methods) != 3 {
		t.Fatalf("scanXtendMethods found %d methods, want 3 (SumAll, Greet, Ping): %+v", len(methods), methods)
	}
	if methods[0].name != "SumAll" || len(methods[0].params) != 1 || methods[0].params[0].typeName != "YailList" {
		t.Errorf("SumAll scanned wrong: %+v", methods[0])
	}
	if methods[1].name != "Greet" || len(methods[1].params) != 1 || methods[1].params[0].typeName != "String" {
		t.Errorf("Greet scanned wrong: %+v", methods[1])
	}
	if methods[2].name != "Ping" || len(methods[2].params) != 0 {
		t.Errorf("Ping scanned wrong: %+v", methods[2])
	}
}

const cycle8R6BXtendComponent = `package com.example.xt

import com.google.appinventor.components.annotations.DesignerComponent
import com.google.appinventor.components.annotations.SimpleFunction
import com.google.appinventor.components.runtime.AndroidNonvisibleComponent
import com.google.appinventor.components.runtime.ComponentContainer
import com.google.appinventor.components.runtime.util.YailList

@DesignerComponent(
        version = 1,
        description = "Xtend test component.",
        iconName = "icon.png"
)
class XtExt extends AndroidNonvisibleComponent {

    new(ComponentContainer container) {
        super(container.$form())
    }

    @SimpleFunction(description = "Returns the sum of the given list of integers.")
    def int SumAll(YailList listOfInts) {
        return 0
    }
}
`

func cycle8R6BWriteXtendComponent(t *testing.T, dir string) {
	t.Helper()
	srcDir := filepath.Join(dir, "src", "com", "example", "xt")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "XtExt.xtend"), []byte(cycle8R6BXtendComponent), 0644); err != nil {
		t.Fatal(err)
	}
}

// B8R6-02: `test --init` on an Xtend project failed with "no
// component found under src/" although the project carries a valid
// @DesignerComponent. --init now discovers the Xtend component and
// scaffolds a Java test that covers its @SimpleFunction methods.
func TestCycle8R6B_TestInitFindsXtendComponent(t *testing.T) {
	dir := t.TempDir()
	cycle8R6BWriteXtendComponent(t, dir)
	tc := reviewCTestCommand(t, dir)
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit on an Xtend project: exit code %d, want 0", code)
	}
	created := filepath.Join(dir, "test", "com", "example", "xt", "XtExtTest.java")
	data, err := os.ReadFile(created)
	if err != nil {
		t.Fatalf("runInit created no test at %s: %v", created, err)
	}
	got := string(data)
	if !strings.Contains(got, "sumAllRuns") || !strings.Contains(got, "ext.SumAll(YailList.makeList(new Object[]{1, 2, 3}))") {
		t.Errorf("scaffolded test does not cover the Xtend SumAll method:\n%s", got)
	}
	if strings.Contains(got, "public void builds()") {
		t.Errorf("scaffolded test fell back to builds() although SumAll was found:\n%s", got)
	}
}

// B8R6-02, end to end through `create -l xtend`: the scaffolded
// Xtend project gets a test from --init.
func TestCycle8R6B_TestInitOnCreatedXtendProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	cc := NewCreateCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() { code = cc.Run("NoIconX", "com.example", "Tester", "xtend", 4, false, false) })
	if code != 0 {
		t.Fatalf("create -l xtend returned %d, want 0: %q", code, out)
	}
	proj := filepath.Join(dir, "NoIconX")
	tc := reviewCTestCommand(t, proj)
	if code := tc.runInit(&config.Config{}, ""); code != 0 {
		t.Fatalf("runInit on the created Xtend project: exit code %d, want 0", code)
	}
	created := filepath.Join(proj, "test", "com", "example", "noiconx", "NoIconXTest.java")
	data, err := os.ReadFile(created)
	if err != nil {
		t.Fatalf("runInit created no test at %s: %v", created, err)
	}
	if !strings.Contains(string(data), "sumAllRuns") {
		t.Errorf("scaffolded test does not cover the created project's SumAll method:\n%s", data)
	}
}
