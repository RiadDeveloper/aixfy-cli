package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/services"
)

func testDoctorCommand(t *testing.T, dir string) *DoctorCommand {
	t.Helper()
	lgr := services.NewLogger()
	fs, err := services.NewFileService(dir, lgr)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	return &DoctorCommand{fs: fs, lgr: lgr}
}

// TestCheckJavaProbesJavaVersion (B-P2-2): checkJava used to only
// stat that a `java` exists next to javac, so a JDK whose `java`
// was broken or a different major than javac passed doctor and
// then failed the build. Now `java -version` is probed too:
// a mismatched major warns, a `java` that cannot run warns, and
// a `java` below 11 fails.
func TestCheckJavaProbesJavaVersion(t *testing.T) {
	writeFakeJDK := func(dir, javacVersion, javaVersion string, javaFails bool) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		javacScript := "#!/bin/sh\necho 'javac " + javacVersion + "' >&2\n"
		if err := os.WriteFile(filepath.Join(binDir, "javac"), []byte(javacScript), 0755); err != nil {
			t.Fatal(err)
		}
		javaScript := "#!/bin/sh\necho 'openjdk version \"" + javaVersion + "\"' >&2\n"
		if javaFails {
			javaScript = "#!/bin/sh\necho 'cannot run' >&2\nexit 1\n"
		}
		if err := os.WriteFile(filepath.Join(binDir, "java"), []byte(javaScript), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("JAVA_HOME", "")
	}

	base := t.TempDir()
	dir := filepath.Join(base, "proj")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}

	// javac 17 but java 11: warn, naming the mismatch.
	writeFakeJDK(base, "17.0.9", "11.0.2", false)
	check := testDoctorCommand(t, dir).checkJava()
	if check.status != "warn" {
		t.Fatalf("javac 17 + java 11: status = %q, want warn: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "different JDKs") {
		t.Fatalf("javac 17 + java 11: detail %q does not name the mismatch", check.detail)
	}

	// javac 17 but java cannot run: warn, naming java -version.
	writeFakeJDK(base, "17.0.9", "17.0.9", true)
	check = testDoctorCommand(t, dir).checkJava()
	if check.status != "warn" {
		t.Fatalf("javac 17 + broken java: status = %q, want warn: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "java -version") {
		t.Fatalf("javac 17 + broken java: detail %q does not name java -version", check.detail)
	}

	// javac 17 but java 8: fail — java is below the floor too.
	writeFakeJDK(base, "17.0.9", "1.8.0_391", false)
	check = testDoctorCommand(t, dir).checkJava()
	if check.status != "fail" {
		t.Fatalf("javac 17 + java 8: status = %q, want fail: %+v", check.status, check)
	}

	// Matching 17/17: ok.
	writeFakeJDK(base, "17.0.9", "17.0.9", false)
	check = testDoctorCommand(t, dir).checkJava()
	if check.status != "ok" {
		t.Fatalf("javac 17 + java 17: status = %q, want ok: %+v", check.status, check)
	}
}

func TestCheckEditorFilesBogusWorkspace(t *testing.T) {
	// A workspace.json whose library roots and SDK home point at
	// jars/dirs that do not exist must NOT pass cleanly.
	dir := t.TempDir()
	vscodeDir := filepath.Join(dir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte("{\"java.project.referencedLibraries\": {\"include\": [], \"exclude\": [], \"sources\": {}}}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "extensions.json"), []byte("{\"recommendations\": []}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "aixfy.code-snippets"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ws := `{
  "modules": [{"name": "x", "type": "JAVA_MODULE", "dependencies": [], "contentRoots": [{"path": "src", "sourceRoots": [{"path": "src", "type": "java-source"}]}]}],
  "libraries": [{"name": "gone", "type": null, "roots": [{"path": "/nonexistent/gone-1.0.jar", "type": "CLASSES"}]}],
  "sdks": [{"name": "JavaSE-17", "type": "JDK", "homePath": "/nonexistent/jdk-17", "roots": [], "version": null, "additionalData": ""}],
  "kotlinSettings": []
}
`
	if err := os.WriteFile(filepath.Join(dir, "workspace.json"), []byte(ws), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status == "ok" {
		t.Fatalf("bogus workspace.json passed cleanly: %+v", check)
	}
	if check.detail == "" {
		t.Fatalf("bogus workspace.json reported no detail: %+v", check)
	}
}

func TestCheckEditorFilesMalformedSettings(t *testing.T) {
	// Unparseable settings.json must NOT pass cleanly (it used to be
	// silently skipped).
	dir := t.TempDir()
	vscodeDir := filepath.Join(dir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte("{ this is not json"), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status == "ok" {
		t.Fatalf("malformed settings.json passed cleanly: %+v", check)
	}
}

func TestCheckEditorFilesMalformedWorkspace(t *testing.T) {
	dir := t.TempDir()
	vscodeDir := filepath.Join(dir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte("{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workspace.json"), []byte("{ nope"), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status == "ok" {
		t.Fatalf("malformed workspace.json passed cleanly: %+v", check)
	}
}

func TestCheckEditorFilesPartialIdea(t *testing.T) {
	// .idea with only a libraries folder (no misc.xml, modules.xml,
	// local-deps.xml or .iml) is partial and must warn.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea", "libraries"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".idea", "libraries", "provided-deps.xml"), []byte("<component name=\"libraryTable\"/>\n"), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status == "ok" {
		t.Fatalf("partial .idea passed cleanly: %+v", check)
	}
}

func TestCheckEditorFilesStaleSourcesAndRuntimes(t *testing.T) {
	// Stale sources-map values and a stale runtimes path in
	// settings.json must be flagged, not just stale include entries.
	dir := t.TempDir()
	vscodeDir := filepath.Join(dir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	settings := `{
  "java.project.referencedLibraries": {
    "include": [],
    "exclude": [],
    "sources": {"/libs/real-1.0.jar": "/nonexistent/real-1.0-sources.jar"}
  },
  "java.configuration.runtimes": [{"name": "JavaSE-17", "path": "/nonexistent/jdk-17", "default": true}]
}
`
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte(settings), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status == "ok" {
		t.Fatalf("stale sources/runtimes passed cleanly: %+v", check)
	}
}

func TestCheckEditorFilesNoEditorFiles(t *testing.T) {
	// No editor files at all stays quiet (ok).
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status != "ok" {
		t.Fatalf("no editor files: status = %q, want ok: %+v", check.status, check)
	}
}
