package commands

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
// R-20: sameDirPath / isWithinDir must fold case on a
// case-insensitive filesystem — a spelling that differs only by
// case is the same dir (doctor otherwise mislabels the NDK's
// source as generic "environment"). The fold is decided by GOOS
// in the helpers, so the Fold variants are tested directly with
// fold=true here (on Linux the helpers stay case-sensitive, as
// the filesystem is).
func TestSameDirPathAndIsWithinDirFoldCase(t *testing.T) {
	// Same path, different case only: equal when folding.
	if !sameDirPathFold(`C:\Users\Riad\AppData\Local\Android\Sdk\ndk\28.2.13676358`, `c:\users\riad\appdata\local\android\sdk\ndk\28.2.13676358`, true) {
		t.Errorf("sameDirPathFold with fold=true must match case-differing spellings of the same dir")
	}
	if sameDirPathFold(`C:\Users\Riad\AppData\Local\Android\Sdk\ndk\28.2.13676358`, `c:\users\riad\appdata\local\android\sdk\ndk\28.2.13676358`, false) {
		t.Errorf("sameDirPathFold with fold=false must not match case-differing spellings")
	}
	// Different dirs stay different, even folded.
	if sameDirPathFold(`/sdk/ndk/28.2`, `/sdk/ndk/29.0`, true) {
		t.Errorf("sameDirPathFold must not match different dirs")
	}
	// Within: case-differing child of the parent, folded.
	if !isWithinDirFold(`/Sdk/Ndk/28.2.13676358`, `/sdk/ndk`, true) {
		t.Errorf("isWithinDirFold with fold=true must match a case-differing child")
	}
	if isWithinDirFold(`/Sdk/Ndk/28.2.13676358`, `/sdk/ndk`, false) {
		t.Errorf("isWithinDirFold with fold=false must not match a case-differing child")
	}
	// The separator rule survives the fold: /sdk/ndk2 is not a
	// child of /sdk/ndk.
	if isWithinDirFold(`/SDK/NDK2`, `/sdk/ndk`, true) {
		t.Errorf("isWithinDirFold must not mistake /sdk/ndk2 for a child of /sdk/ndk")
	}
	// The parent itself counts as within.
	if !isWithinDirFold(`/sdk/ndk`, `/SDK/NDK`, true) {
		t.Errorf("isWithinDirFold must count the parent itself as within, folded")
	}
}

func TestCheckJavaProbesJavaVersion(t *testing.T) {
	writeFakeJDK := func(dir, javacVersion, javaVersion string, javaFails bool) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac " + javacVersion})
		javaBehavior := fakeExeBehavior{Stderr: `openjdk version "` + javaVersion + `"`}
		if javaFails {
			javaBehavior = fakeExeBehavior{Stderr: "cannot run", ExitCode: 1}
		}
		writeFakeExe(t, binDir, "java", javaBehavior)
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

// TestMissingIdeaLibsDecodesFileURLs (B-P2-23): IntelliJ writes
// file:// and jar:// roots URL-escaped, so a library under a
// directory with a space appears as My%20Libs — stat'ing that
// spelling reported every such library missing.
func TestMissingIdeaLibsDecodesFileURLs(t *testing.T) {
	dir := t.TempDir()
	d := testDoctorCommand(t, dir)
	libDir := filepath.Join(dir, "My Libs")
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "foo.jar"), []byte("jar"), 0o644); err != nil {
		t.Fatal(err)
	}
	xmlPath := filepath.Join(dir, "test.xml")
	xmlData := `<component name="libraryTable"><library name="test"><CLASSES>` +
		`<root url="file://$PROJECT_DIR$/My%20Libs" />` +
		`<root url="jar://$PROJECT_DIR$/My%20Libs/foo.jar!/" />` +
		`<root url="file://$PROJECT_DIR$/No%20Such%20Dir" />` +
		`<root url="jar://$PROJECT_DIR$/No%20Such.jar!/" />` +
		`</CLASSES></library></component>`
	if err := os.WriteFile(xmlPath, []byte(xmlData), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := d.missingIdeaLibs(xmlPath)
	if len(missing) != 2 {
		t.Fatalf("missingIdeaLibs = %v, want exactly the two genuinely missing entries", missing)
	}
	for _, m := range missing {
		if strings.Contains(m, "%20") {
			t.Fatalf("missing entry %q still URL-escaped", m)
		}
		if !strings.Contains(m, "No Such") {
			t.Fatalf("missing entry %q is not one of the genuinely missing paths", m)
		}
	}
}

// TestStripWindowsDriveSlash: file:///C:/... maps to C:/...; anything
// else is left alone.
func TestStripWindowsDriveSlash(t *testing.T) {
	if got := stripWindowsDriveSlash("/C:/Users/x/lib.jar"); got != "C:/Users/x/lib.jar" {
		t.Fatalf("stripWindowsDriveSlash(/C:/...) = %q, want C:/...", got)
	}
	if got := stripWindowsDriveSlash("/c:/x"); got != "c:/x" {
		t.Fatalf("stripWindowsDriveSlash(/c:/...) = %q, want c:/...", got)
	}
	if got := stripWindowsDriveSlash("/home/x/lib.jar"); got != "/home/x/lib.jar" {
		t.Fatalf("stripWindowsDriveSlash(/home/...) = %q, want it unchanged", got)
	}
	if got := stripWindowsDriveSlash("C:/x"); got != "C:/x" {
		t.Fatalf("stripWindowsDriveSlash(C:/...) = %q, want it unchanged", got)
	}
}

// FP2-24: checkJava must compare java_version against the detected
// JDK — a JDK 17 + java_version: 21 project used to pass doctor
// ("ok, javac 17") and then fail the build at `javac --release 21`.
func TestCheckJavaFailsWhenReleaseExceedsJDK(t *testing.T) {
	writeFakeJDK := func(dir, javacVersion, javaVersion string) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			t.Fatal(err)
		}
		writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac " + javacVersion})
		writeFakeExe(t, binDir, "java", fakeExeBehavior{Stderr: `openjdk version "` + javaVersion + `"`})
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("JAVA_HOME", "")
	}
	writeYML := func(dir string, javaVersion int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DocTest\njava_version: "+strconv.Itoa(javaVersion)+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	base := t.TempDir()
	// javac 17 + java_version 21: fail, naming the release.
	writeFakeJDK(base, "17.0.9", "17.0.9")
	dir := filepath.Join(base, "proj21")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	writeYML(dir, 21)
	check := testDoctorCommand(t, dir).checkJava()
	if check.status != "fail" {
		t.Fatalf("javac 17 + java_version 21: status = %q, want fail: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "21") {
		t.Fatalf("javac 17 + java_version 21: detail %q must name the required release", check.detail)
	}
	// javac 17 + java_version 17: ok.
	writeYML(dir, 17)
	if check := testDoctorCommand(t, dir).checkJava(); check.status != "ok" {
		t.Fatalf("javac 17 + java_version 17: status = %q, want ok: %+v", check.status, check)
	}
	// javac 11 + java_version 17: fail (not the Java-only warning).
	writeFakeJDK(base, "11.0.21", "11.0.21")
	dir11 := filepath.Join(base, "proj17")
	if err := os.MkdirAll(dir11, 0755); err != nil {
		t.Fatal(err)
	}
	writeYML(dir11, 17)
	check = testDoctorCommand(t, dir11).checkJava()
	if check.status != "fail" {
		t.Fatalf("javac 11 + java_version 17: status = %q, want fail: %+v", check.status, check)
	}
	// javac 21 + java_version 21: ok.
	writeFakeJDK(base, "21.0.1", "21.0.1")
	if check := testDoctorCommand(t, dir).checkJava(); check.status != "ok" {
		t.Fatalf("javac 21 + java_version 21: status = %q, want ok: %+v", check.status, check)
	}
}

// FP2-25: doctor's version probes must time out. A hung javac
// used to hang `aixfy doctor` forever (checkJava/checkTermux ran
// exec.Command with no context) and a hung `java` stalled it up
// to the 30-minute ProcessRunner default (checkR8Version). The
// probes now share the 10 s javaVersionProbeTimeout, shortened
// here so the test runs in milliseconds. Each probe runs in a
// goroutine with a test-side deadline so the test FAILS instead
// of hanging on unfixed code.
func TestDoctorProbesTimeOut(t *testing.T) {
	oldTimeout := javaVersionProbeTimeout
	javaVersionProbeTimeout = 200 * time.Millisecond
	defer func() { javaVersionProbeTimeout = oldTimeout }()

	// A hanging tool is a fake executable that sleeps far past
	// the probe timeout: the probe's deadline kills it (the
	// runner uses CommandContext), so no process is left holding
	// its .exe file at cleanup. A shell script cannot be executed
	// on Windows, so the old `exec sleep 3600` fake never ran
	// there at all — the probe fell through to the real JDK on
	// PATH and reported ok instead of timing out.
	runWithDeadline := func(t *testing.T, name string, fn func() doctorCheck) doctorCheck {
		t.Helper()
		done := make(chan doctorCheck, 1)
		go func() { done <- fn() }()
		select {
		case c := <-done:
			return c
		case <-time.After(15 * time.Second):
			t.Fatalf("%s did not return within 15s (probe has no timeout)", name)
			return doctorCheck{}
		}
	}
	runR8WithDeadline := func(t *testing.T, fn func() *doctorCheck) *doctorCheck {
		t.Helper()
		done := make(chan *doctorCheck, 1)
		go func() { done <- fn() }()
		select {
		case c := <-done:
			return c
		case <-time.After(15 * time.Second):
			t.Fatalf("checkR8Version did not return within 15s (probe has no timeout)")
			return nil
		}
	}

	// checkJava: hanging javac on PATH.
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	writeFakeExe(t, binDir, "javac", fakeExeBehavior{Sleep: 60 * time.Second})
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("JAVA_HOME", "")
	proj := filepath.Join(base, "proj")
	if err := os.MkdirAll(proj, 0755); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	check := runWithDeadline(t, "checkJava", func() doctorCheck {
		return testDoctorCommand(t, proj).checkJava()
	})
	if time.Since(start) > 10*time.Second {
		t.Fatalf("checkJava with a hanging javac took %v, want the ~200ms probe timeout", time.Since(start))
	}
	if check.status != "fail" {
		t.Fatalf("hanging javac: status = %q, want fail: %+v", check.status, check)
	}

	// checkTermux: same hanging javac.
	start = time.Now()
	check = runWithDeadline(t, "checkTermux", func() doctorCheck {
		return testDoctorCommand(t, proj).checkTermux()
	})
	if time.Since(start) > 10*time.Second {
		t.Fatalf("checkTermux with a hanging javac took %v, want the ~200ms probe timeout", time.Since(start))
	}
	if check.status != "fail" {
		t.Fatalf("hanging javac (termux): status = %q, want fail: %+v", check.status, check)
	}

	// checkR8Version: fake d8.jar in a fake tool tree + hanging java.
	tree := t.TempDir()
	for _, p := range []string{"platform/android-36/android.jar", "optimizers/r8/d8.jar"} {
		full := filepath.Join(tree, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	fakeJDK := filepath.Join(tree, "jdk")
	if err := os.MkdirAll(filepath.Join(fakeJDK, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	writeFakeExe(t, filepath.Join(fakeJDK, "bin"), "java", fakeExeBehavior{Sleep: 60 * time.Second})
	t.Setenv("AIXFY_HOME", tree)
	t.Setenv("JAVA_HOME", fakeJDK)
	lgr := services.NewLogger()
	fs, err := services.NewFileService(tree, lgr)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, lgr)
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	doc := NewDoctorCommand(fs, lgr, lib)
	start = time.Now()
	r8check := runR8WithDeadline(t, func() *doctorCheck { return doc.checkR8Version() })
	if time.Since(start) > 10*time.Second {
		t.Fatalf("checkR8Version with a hanging java took %v, want the ~200ms probe timeout", time.Since(start))
	}
	if r8check == nil || r8check.status != "warn" {
		t.Fatalf("hanging java (R8): check = %+v, want a warn", r8check)
	}
}

// FIMP-28: checkTermux must apply the same JDK floor as checkJava
// (< 11 fails, < 17 warns). On Termux-on-Android checkJava never
// runs, so checkTermux is the only javac check — JDK 8 used to
// pass doctor and fail only at build time.
func TestFIMP28_CheckTermuxJDKFloor(t *testing.T) {
	base := t.TempDir()
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("JAVA_HOME", "")
	proj := filepath.Join(base, "proj")
	if err := os.MkdirAll(proj, 0755); err != nil {
		t.Fatal(err)
	}
	writeJavac := func(version string) {
		t.Helper()
		writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac " + version})
	}

	// JDK 8 (legacy "1.8.0" form): fail, naming the floor.
	writeJavac("1.8.0_392")
	check := testDoctorCommand(t, proj).checkTermux()
	if check.status != "fail" {
		t.Fatalf("javac 8: status = %q, want fail: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "need JDK 11 or newer") {
		t.Fatalf("javac 8: detail %q must name the JDK 11 floor", check.detail)
	}
	if !strings.Contains(check.fix, "pkg install openjdk-17") {
		t.Fatalf("javac 8: fix %q must give the Termux install command", check.fix)
	}

	// JDK 11: warn, not ok.
	writeJavac("11.0.21")
	check = testDoctorCommand(t, proj).checkTermux()
	if check.status != "warn" {
		t.Fatalf("javac 11: status = %q, want warn: %+v", check.status, check)
	}
	if !strings.Contains(check.detail, "17+ recommended") {
		t.Fatalf("javac 11: detail %q must recommend 17+", check.detail)
	}

	// JDK 17: ok.
	writeJavac("17.0.9")
	check = testDoctorCommand(t, proj).checkTermux()
	if check.status != "ok" {
		t.Fatalf("javac 17: status = %q, want ok: %+v", check.status, check)
	}
}

// Item 3 audit: inside the app (AIXFY_TERMUX_ENV=1) the Termux JDK
// check must not run at all — the app never has a PATH JDK by
// design, so it false-failed every doctor run with `pkg install
// openjdk-17` advice the phone must never follow. Plain Termux
// (marker absent) keeps the check.
func TestRunTermuxJDKCheckSkipsInApp(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "0.118.0")
	t.Setenv("PREFIX", "")
	t.Setenv("AIXFY_TERMUX_ENV", "1")
	if runTermuxJDKCheck() {
		t.Fatal("runTermuxJDKCheck with AIXFY_TERMUX_ENV=1: true, want false (app)")
	}
	if !isAppTermuxEnv() {
		t.Fatal("isAppTermuxEnv with AIXFY_TERMUX_ENV=1: false, want true")
	}

	t.Setenv("AIXFY_TERMUX_ENV", "")
	if !runTermuxJDKCheck() {
		t.Fatal("runTermuxJDKCheck in plain Termux (no marker): false, want true")
	}

	t.Setenv("TERMUX_VERSION", "")
	if runTermuxJDKCheck() {
		t.Fatal("runTermuxJDKCheck with no Termux signal: true, want false")
	}
}

// Item 3 audit, updated 2026-12-17: the no-NDK warn on Android
// must never carry the desktop sdkmanager advice. C/C++ compiles
// on-device with the app's bundled clang/lld toolchain, so this
// warn only fires when that bundle was not found either; the fix
// must say to reinstall/update the app and never to install an
// NDK on the phone, while prebuilt .so files still pack.
func TestNDKNotInstalledCheckAndroid(t *testing.T) {
	check := ndkNotInstalledCheck("android")
	if check.status != "warn" {
		t.Fatalf("android: status = %q, want warn: %+v", check.status, check)
	}
	if strings.Contains(check.fix, "sdkmanager") || strings.Contains(check.detail, "sdkmanager") {
		t.Fatalf("android: text must not mention sdkmanager: %+v", check)
	}
	if !strings.Contains(check.detail, "bundled on-device clang/lld toolchain was not found") {
		t.Fatalf("android: detail %q must say the bundled on-device toolchain was not found", check.detail)
	}
	if !strings.Contains(check.fix, "do not install an NDK on the phone") {
		t.Fatalf("android: fix %q must say not to install an NDK on the phone", check.fix)
	}
	if !strings.Contains(check.detail, "prebuilt .so files still pack") {
		t.Fatalf("android: detail %q must say prebuilt .so files still pack", check.detail)
	}

	desktop := ndkNotInstalledCheck("linux")
	if !strings.Contains(desktop.fix, "sdkmanager") {
		t.Fatalf("linux: fix %q must keep the sdkmanager advice", desktop.fix)
	}
}

// Item 3 audit: the missing-aapt2 warn on Android reuses the
// phone-honest find error instead of desktop sdkmanager advice.
func TestBuildToolsMissingCheckAndroid(t *testing.T) {
	findErr := errors.New("`aapt2` was not found on this phone (checked AIXFY_AAPT2, the app's bundled build-tools, and PATH)")
	check := buildToolsMissingCheck("android", findErr)
	if check.status != "warn" {
		t.Fatalf("android: status = %q, want warn: %+v", check.status, check)
	}
	if check.detail != findErr.Error() {
		t.Fatalf("android: detail = %q, want the find error verbatim", check.detail)
	}
	if strings.Contains(check.fix, "sdkmanager") {
		t.Fatalf("android: fix %q must not mention sdkmanager", check.fix)
	}
	if !strings.Contains(check.fix, "Reinstall the app") {
		t.Fatalf("android: fix %q must point at reinstalling the app (aapt2 ships inside the APK now)", check.fix)
	}

	desktop := buildToolsMissingCheck("linux", findErr)
	if !strings.Contains(desktop.fix, "sdkmanager") {
		t.Fatalf("linux: fix %q must keep the sdkmanager advice", desktop.fix)
	}
}

// TestParseR8VersionOutputPickedUpLine (R2-N10): the JVM may
// print a `Picked up ...` line before the `R8 ...` line
// (JAVA_TOOL_OPTIONS) — the old prefix check on the whole output
// rejected that as unexpected output.
func TestParseR8VersionOutputPickedUpLine(t *testing.T) {
	version, major, err := parseR8VersionOutput("Picked up JAVA_TOOL_OPTIONS: -Dfoo=bar\nR8 9.5.33 (build 06d10cab from go/r8bot)\n")
	if err != nil {
		t.Fatalf("parseR8VersionOutput(Picked-up + R8 9.5.33) errored: %v", err)
	}
	if version != "9.5.33" || major != 9 {
		t.Errorf("parseR8VersionOutput = (%q, %d), want (\"9.5.33\", 9)", version, major)
	}
	version, major, err = parseR8VersionOutput("R8 9.5.33\n")
	if err != nil || version != "9.5.33" || major != 9 {
		t.Errorf("parseR8VersionOutput(plain) = (%q, %d, %v), want (\"9.5.33\", 9, nil)", version, major, err)
	}
	if _, _, err := parseR8VersionOutput("something else entirely\n"); err == nil {
		t.Error("parseR8VersionOutput(garbage) succeeded, want an error")
	}
	if _, _, err := parseR8VersionOutput("R8 \n"); err == nil {
		t.Error("parseR8VersionOutput(bare 'R8 ') succeeded, want an error")
	}
}

// TestCheckEditorFilesAcceptsJsoncSettings (R2-N11): VS Code
// settings.json is JSONC — comments and trailing commas are
// accepted there — but doctor flagged such a file as "not valid
// JSON". A commented settings file must pass, while a file that
// is not even valid JSONC must still fail.
func TestCheckEditorFilesAcceptsJsoncSettings(t *testing.T) {
	dir := t.TempDir()
	vscodeDir := filepath.Join(dir, ".vscode")
	if err := os.MkdirAll(vscodeDir, 0755); err != nil {
		t.Fatal(err)
	}
	settings := `{
  // VS Code allows comments in settings.json (JSONC)
  "some.url": "https://example.com/path",
  "java.project.referencedLibraries": {
    "include": [],
    "sources": {}
  }, /* trailing comma after the last member */
}
`
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte(settings), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "aixfy.code-snippets"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vscodeDir, "extensions.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workspace.json"), []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}

	d := testDoctorCommand(t, dir)
	check := d.checkEditorFiles()
	if check.status != "ok" {
		t.Fatalf("JSONC settings.json gave %+v, want ok (comments and trailing commas are valid in settings.json)", check)
	}

	// A file that is not even valid JSONC must still fail.
	if err := os.WriteFile(filepath.Join(vscodeDir, "settings.json"), []byte("{ // a comment\n this is not json"), 0644); err != nil {
		t.Fatal(err)
	}
	check2 := d.checkEditorFiles()
	if check2.status == "ok" {
		t.Fatalf("unparseable settings.json passed cleanly: %+v", check2)
	}
}

// TestCheckToolsManifestNilLib: the manifest check needs the lib
// service to resolve the processor jar; a DoctorCommand built
// without one (like this package's test helper) must not panic.
func TestCheckToolsManifestNilLib(t *testing.T) {
	d := testDoctorCommand(t, t.TempDir())
	if got := d.checkToolsManifest(); got != nil {
		t.Fatalf("checkToolsManifest() with no lib = %+v, want nil", got)
	}
}

// M-4 (review 2026-12-02 late): knownSDKRoots must include the
// macOS default SDK root ~/Library/Android/sdk on darwin — and
// only on darwin.
func TestKnownSDKRootsDarwin(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	home := t.TempDir()
	setTestHome(t, home)
	want := filepath.Join(home, "Library", "Android", "sdk")
	found := false
	for _, r := range knownSDKRoots("darwin") {
		if r == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("knownSDKRoots(darwin) = %v, want it to contain %q", knownSDKRoots("darwin"), want)
	}
	for _, goos := range []string{"linux", "windows"} {
		for _, r := range knownSDKRoots(goos) {
			if r == want {
				t.Fatalf("knownSDKRoots(%s) contains the macOS default SDK root %q, want it darwin-only", goos, want)
			}
		}
	}
}

// M-4: the NDK source label must name the macOS default SDK for
// an NDK discovered under it.
func TestNDKDiscoverySourceDarwin(t *testing.T) {
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	t.Setenv("ANDROID_NDK_HOME", "")
	home := t.TempDir()
	setTestHome(t, home)
	ndkDir := filepath.Join(home, "Library", "Android", "sdk", "ndk", "28.2.13676358")
	if got := ndkDiscoverySourceForGOOS(ndkDir, "darwin"); got != "~/Library/Android/sdk ndk/" {
		t.Fatalf("ndkDiscoverySourceForGOOS(darwin) = %q, want %q", got, "~/Library/Android/sdk ndk/")
	}
	if got := ndkDiscoverySourceForGOOS(ndkDir, "linux"); got != "environment" {
		t.Fatalf("ndkDiscoverySourceForGOOS(linux) = %q, want %q", got, "environment")
	}
}

// writeUnsignedToolsManifest writes an unsigned tools manifest
// (no .sig) listing files with their expected SHA-256 hex
// digests. Unsigned on purpose: the hash check still runs
// (VerifyJar checks the hash before the signature), so a listed
// jar with a wrong hash fails verification while an unlisted jar
// yields ErrNoManifestEntry — both without needing the real
// signing key.
func writeUnsignedToolsManifest(t *testing.T, root string, files map[string]string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"version": "fixture", "files": files})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aixfy-tools-manifest.json"), append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
}

// doctorWithFixtureLib builds a DoctorCommand whose lib service
// resolves its tool tree from root (root must hold tool dirs, so
// it counts as an install root).
func doctorWithFixtureLib(t *testing.T, root string) *DoctorCommand {
	t.Helper()
	t.Setenv("AIXFY_HOME", root)
	fs, err := services.NewFileService(root, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	return NewDoctorCommand(fs, services.NewLogger(), lib)
}

// D-06 (review 2026-12-02 late): a ProGuard jar that is present
// but refused by the signed-manifest check must not report "none
// found" — the jars exist, verification refused them.
func TestDoctorProGuardJarsRefusedNotNoneFound(t *testing.T) {
	root := t.TempDir()
	// Unsigned manifest listing an unrelated jar: the manifest
	// exists, so the planted ProGuard jar is unlisted and the
	// strict check refuses it (verifyOwnJarStrict hard-fails on
	// ErrNoManifestEntry).
	writeUnsignedToolsManifest(t, root, map[string]string{"tools/other.jar": sha256Hex([]byte("other"))})
	makeTestJar(t, filepath.Join(root, "optimizers", "proguard", "proguard-7.10.0.jar"), "proguard/ProGuard.class")
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "ProGuard jars")
	if got.status != "fail" {
		t.Fatalf("ProGuard jars with a refused jar: status = %q, want fail: %+v", got.status, got)
	}
	if strings.Contains(got.detail, "none found") {
		t.Fatalf("refused ProGuard jars still report none found: %+v", got)
	}
	if !strings.Contains(got.detail, "failed verification") {
		t.Fatalf("refused ProGuard jars do not say failed verification: %+v", got)
	}
}

// The genuinely-empty case keeps "none found": no ProGuard jars
// on disk at all, so PgJars fails in the cache fallback instead
// of in verification.
func TestDoctorProGuardJarsNoneFoundWhenAbsent(t *testing.T) {
	root := t.TempDir()
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkToolJars(), "ProGuard jars")
	if got.status != "fail" {
		t.Fatalf("absent ProGuard jars: status = %q, want fail: %+v", got.status, got)
	}
	if got.detail != "none found" {
		t.Fatalf("absent ProGuard jars detail = %q, want %q", got.detail, "none found")
	}
}

// D-07 (review 2026-12-02 late): a tampered desugar config jar
// must fail doctor — before this fix doctor only checked it as a
// valid zip, so tampering passed doctor and was refused only at
// build time.
func TestDoctorDesugarConfigJarTamperedFails(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "desugar_jdk_libs-2.1.5.jar"), "j$/util/Desugar.class")
	configPath := filepath.Join(root, "tools", "desugar_jdk_libs_configuration-2.1.5.jar")
	makeTestJar(t, configPath, "META-INF/desugar/d8/desugar.json")
	// An optimizers/ dir marks root as a tool tree (a bare
	// tools/ dir alone does not — see paths.IsToolTreeDir), so
	// the bundled jars resolve from here.
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	// The manifest wants a hash the config jar does not have.
	writeUnsignedToolsManifest(t, root, map[string]string{
		"tools/desugar_jdk_libs_configuration-2.1.5.jar": sha256Hex([]byte("not the config jar")),
	})
	d := doctorWithFixtureLib(t, root)
	got := findDoctorCheck(t, d.checkDesugarLibs(), "Desugar JDK-libs config")
	if got.status != "fail" {
		t.Fatalf("tampered config jar: status = %q, want fail: %+v", got.status, got)
	}
	if strings.Contains(got.detail, "missing") {
		t.Fatalf("tampered config jar is labelled missing: %+v", got)
	}
	if !strings.Contains(got.detail, "failed verification") {
		t.Fatalf("tampered config jar does not say failed verification: %+v", got)
	}
}

// The matching-hash control: an untampered config jar listed in
// the manifest still passes doctor (the unsigned manifest only
// warns elsewhere — the hash itself matches, so verification
// succeeds as far as this check goes).
func TestDoctorDesugarConfigJarVerifiedOk(t *testing.T) {
	root := t.TempDir()
	makeTestJar(t, filepath.Join(root, "tools", "desugar_jdk_libs-2.1.5.jar"), "j$/util/Desugar.class")
	configPath := filepath.Join(root, "tools", "desugar_jdk_libs_configuration-2.1.5.jar")
	makeTestJar(t, configPath, "META-INF/desugar/d8/desugar.json")
	// An optimizers/ dir marks root as a tool tree (a bare
	// tools/ dir alone does not — see paths.IsToolTreeDir), so
	// the bundled jars resolve from here.
	if err := os.MkdirAll(filepath.Join(root, "optimizers"), 0755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	writeUnsignedToolsManifest(t, root, map[string]string{
		"tools/desugar_jdk_libs_configuration-2.1.5.jar": sha256Hex(data),
	})
	d := doctorWithFixtureLib(t, root)
	checks := d.checkDesugarLibs()
	if len(checks) != 2 {
		t.Fatalf("checkDesugarLibs returned %d checks, want 2 (jar + config)", len(checks))
	}
	for _, c := range checks {
		if c.status != "ok" {
			t.Fatalf("checkDesugarLibs %q = %q (%s), want ok", c.name, c.status, c.detail)
		}
	}
}

// The Android bundle deliberately omits the desugar JDK-libs jars
// (bundle prune, 2026-12-07): nothing on the phone reads them, so
// doctor must not fail for their absence there. Every other
// install ships them, so the check still applies.
func TestDesugarLibsRequiredForGOOS(t *testing.T) {
	if desugarLibsRequiredForGOOS("android") {
		t.Fatal("desugar libs must not be required on android (the Android bundle omits them)")
	}
	for _, goos := range []string{"linux", "windows", "darwin"} {
		if !desugarLibsRequiredForGOOS(goos) {
			t.Fatalf("desugar libs must be required on %s", goos)
		}
	}
}

// TestDeepValidJarFilesParallel: doctor deep-validates ~100 jars;
// the parallel validator must agree with the sequential check on
// every file and keep input order — a corrupt jar in the middle
// must not be masked, skipped, or reported at another position.
func TestDeepValidJarFilesParallel(t *testing.T) {
	dir := t.TempDir()
	good1 := filepath.Join(dir, "good1.jar")
	good2 := filepath.Join(dir, "good2.jar")
	big := make([]byte, 4096)
	for i := range big {
		big[i] = byte('A' + i%26)
	}
	writeZipWithEntry(t, good1, "a/A.class", big)
	writeZipWithEntry(t, good2, "b/B.class", []byte{0xCA, 0xFE, 0xBA, 0xBE, 4, 5, 6})
	// Corrupt the body of a copy: same size, headers and central
	// directory intact, one compressed byte flipped — the shallow
	// check passes it, the deep check must fail it. The data
	// starts after the 30-byte local header plus the name and
	// extra fields (lengths at offsets 26 and 28).
	raw, err := os.ReadFile(good1)
	if err != nil {
		t.Fatal(err)
	}
	corrupt := filepath.Join(dir, "corrupt.jar")
	nameLen := int(raw[26]) | int(raw[27])<<8
	extraLen := int(raw[28]) | int(raw[29])<<8
	raw[30+nameLen+extraLen+5] ^= 0xFF
	if err := os.WriteFile(corrupt, raw, 0644); err != nil {
		t.Fatal(err)
	}
	notZip := filepath.Join(dir, "notajar.jar")
	if err := os.WriteFile(notZip, []byte("this is not a jar"), 0644); err != nil {
		t.Fatal(err)
	}
	paths := []string{good1, corrupt, good2, notZip, filepath.Join(dir, "missing.jar")}
	got := deepValidJarFiles(paths)
	want := []bool{true, false, true, false, false}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("deepValidJarFiles(%s)[%d] = %v, want %v (full: %v)", filepath.Base(paths[i]), i, got[i], want[i], got)
		}
		if got[i] != isDeepValidJarFile(paths[i]) {
			t.Fatalf("parallel result for %s disagrees with the sequential check", paths[i])
		}
	}
	if got := deepValidJarFiles(nil); len(got) != 0 {
		t.Fatalf("deepValidJarFiles(nil) = %v, want empty", got)
	}
}

// reportCheck prints each check's result as it completes, with its
// fix line when there is one, and counts warns/fails for the
// summary — the per-check line doctor narrates with while it works.
func TestDoctorReportCheck(t *testing.T) {
	d := &DoctorCommand{lgr: services.NewLogger()}
	fails, warns := 0, 0
	out := captureBuildStdout(t, func() {
		d.reportCheck(doctorCheck{name: "Java", status: "ok", detail: "17.0.21"}, &fails, &warns)
		d.reportCheck(doctorCheck{name: "NDK", status: "warn", detail: "not found", fix: "Install the NDK"}, &fails, &warns)
		d.reportCheck(doctorCheck{name: "Gradle", status: "fail", detail: "missing", fix: "Reinstall it"}, &fails, &warns)
	})
	if fails != 1 || warns != 1 {
		t.Fatalf("fails=%d warns=%d, want 1 and 1", fails, warns)
	}
	for _, want := range []string{"Java", "NDK", "Gradle", "Install the NDK", "Reinstall it"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	// Results print in check order, not collected for the end.
	if !(strings.Index(out, "Java") < strings.Index(out, "NDK") && strings.Index(out, "NDK") < strings.Index(out, "Gradle")) {
		t.Fatalf("checks printed out of order:\n%s", out)
	}
}
