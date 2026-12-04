package commands

// @Uses* Go-side tests (2026-11-21): the annotation processor
// does the reading (UsesAnnotations.kt / MetadataGenerator.kt);
// these tests cover the Go steps that consume its output —
// preserving @UsesLibraries names when the shipped AAR/jar names
// are merged in, staging @UsesAssets files, failing loudly when
// a "libraries" entry has no staged file behind it, and keeping
// annotation-declared manifest classes through the shrinker.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

func writeUsesTestBuildInfos(t *testing.T, fs *services.FileService, content string) {
	t.Helper()
	filesDir := filepath.Join(fs.BuildRawDir(), "files")
	if err := os.MkdirAll(filesDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filesDir, "component_build_infos.json"), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func readUsesTestBuildInfos(t *testing.T, fs *services.FileService) []map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "files", "component_build_infos.json"))
	if err != nil {
		t.Fatal(err)
	}
	var infos []map[string]interface{}
	if err := json.Unmarshal(data, &infos); err != nil {
		t.Fatal(err)
	}
	return infos
}

func TestUsesLibraries_PreservedByUpdateBuildInfosLibraries(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// The processor wrote the @UsesLibraries name; the build ships
	// one AAR and one shared jar as well.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["annot-lib.jar"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAars: []string{"/x/shipped.aar"}, sharedJarNames: []string{"shared.jar"}}
	if err := bc.updateBuildInfosLibraries(); err != nil {
		t.Fatalf("updateBuildInfosLibraries: %v", err)
	}
	infos := readUsesTestBuildInfos(t, fs)
	libs, ok := infos[0]["libraries"].([]interface{})
	if !ok {
		t.Fatalf("libraries is not an array: %#v", infos[0]["libraries"])
	}
	got := make([]string, 0, len(libs))
	for _, l := range libs {
		got = append(got, l.(string))
	}
	// Annotation names first, in their order, then the shipped
	// names sorted — never a wholesale replace.
	want := []string{"annot-lib.jar", "shared.jar", "shipped.aar"}
	if len(got) != len(want) {
		t.Fatalf("libraries = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("libraries = %v, want %v", got, want)
		}
	}
}

func TestUsesLibraries_ShippedDuplicateNotDoubled(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// The same jar named by @UsesLibraries and shipped whole via
	// shared_deps: must appear once.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["uses-test-lib.jar"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), sharedJarNames: []string{"uses-test-lib.jar"}}
	if err := bc.updateBuildInfosLibraries(); err != nil {
		t.Fatalf("updateBuildInfosLibraries: %v", err)
	}
	infos := readUsesTestBuildInfos(t, fs)
	libs := infos[0]["libraries"].([]interface{})
	if len(libs) != 1 || libs[0].(string) != "uses-test-lib.jar" {
		t.Fatalf("libraries = %v, want [uses-test-lib.jar]", libs)
	}
}

func TestCopyAnnotationAssets_StagesAnnotationOnlyFiles(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// assets/ holds both files; only one is in `assets:` config.
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "yaml.txt"), []byte("yaml"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "annot.txt"), []byte("annot"), 0644); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["yaml.txt","annot.txt"]}]`)
	cfg := &config.Config{Assets: []string{"yaml.txt"}}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(cfg); err != nil {
		t.Fatalf("copyAnnotationAssets: %v", err)
	}
	// The config asset is copyAssets' job (not staged here); the
	// annotation-only one must be staged.
	if _, err := os.Stat(filepath.Join(fs.BuildRawDir(), "assets", "annot.txt")); err != nil {
		t.Fatalf("annotation asset was not staged: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.BuildRawDir(), "assets", "yaml.txt")); !os.IsNotExist(err) {
		t.Fatalf("config asset must be left to copyAssets, not staged here")
	}
}

// E-L2 (review 2026-12-02-late): @UsesAssets names are deduped
// case-folded — two names differing only by case stage to the same
// destination on Windows/macOS, so the second copy silently
// overwrites the first while the metadata lists both and MIT's Linux
// build server then fails the app build for the missing spelling.
// The same applies when an annotation name differs only by case from
// a name already staged by `assets:`/`app_assets:`.
func TestCopyAnnotationAssets_CaseDifferingNamesFailLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "Logo.png"), []byte("upper"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.png"), []byte("lower"), 0644); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["Logo.png","logo.png"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{}); err == nil {
		t.Fatalf("copyAnnotationAssets must fail on annotation names differing only by case")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the names differ only by case: %v", err)
	}
	// The same name twice (exact repeat) still stages once.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["Logo.png","Logo.png"]}]`)
	if err := bc.copyAnnotationAssets(&config.Config{}); err != nil {
		t.Fatalf("exact-repeat annotation names must still stage once: %v", err)
	}
}

func TestCopyAnnotationAssets_CaseDifferingStagedNameFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "Logo.png"), []byte("upper"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.png"), []byte("lower"), 0644); err != nil {
		t.Fatal(err)
	}
	// `assets:` stages Logo.png; the annotation names logo.png.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["logo.png"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{Assets: []string{"Logo.png"}}); err == nil {
		t.Fatalf("copyAnnotationAssets must fail when an annotation name differs only by case from an assets: entry")
	} else if !strings.Contains(err.Error(), "differ only by case") {
		t.Fatalf("error must say the names differ only by case: %v", err)
	}
}

func TestCopyAnnotationAssets_MissingFileFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["ghost.txt"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{}); err == nil {
		t.Fatal("missing @UsesAssets file must fail the build, not silently ship a broken assets entry")
	} else if !strings.Contains(err.Error(), "ghost.txt") {
		t.Fatalf("error must name the missing asset, got: %v", err)
	}
}

func TestCopyAnnotationAssets_NestedPathFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["data/nested.txt"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{}); err == nil {
		t.Fatal("nested @UsesAssets path must fail the build — MIT copies extension assets flat")
	}
}

func TestCopyAnnotationAssets_SymlinkEscapeFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	// An outside file the symlink points at.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "assets", "x.png")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["x.png"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{}); err == nil {
		t.Fatal("a @UsesAssets symlink escaping the project must fail the build, not embed the outside file in the .aix")
	} else if !strings.Contains(err.Error(), "x.png") {
		t.Fatalf("error must name the asset, got: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fs.BuildRawDir(), "assets", "x.png")); !os.IsNotExist(err) {
		t.Fatalf("escaping symlink must not be staged")
	}
}

// FP2-15 (companion): a symlink pointing at a file that stays
// inside the project is fine and stages normally.
func TestCopyAnnotationAssets_SymlinkInsideProjectStages(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "real.txt"), []byte("real"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "assets", "real.txt"), filepath.Join(dir, "assets", "link.txt")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","assets":["link.txt"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.copyAnnotationAssets(&config.Config{}); err != nil {
		t.Fatalf("an in-project symlink must stage, got: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(fs.BuildRawDir(), "assets", "link.txt")); err != nil || string(data) != "real" {
		t.Fatalf("staged link content = %q (err %v), want %q", string(data), err, "real")
	}
}

// FP2-17: a "libraries" value that exists but is not an array
// used to be silently dropped — only the shipped names were written
// and the annotation-declared libraries vanished without a word.
func TestUpdateBuildInfosLibraries_NonArrayLibrariesFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":"annot-lib.jar"}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAars: []string{"/x/shipped.aar"}, sharedJarNames: []string{"shared.jar"}}
	if err := bc.updateBuildInfosLibraries(); err == nil {
		t.Fatal("a non-array \"libraries\" value must fail the build, not silently discard the annotation-declared libraries")
	} else if !strings.Contains(err.Error(), "libraries") {
		t.Fatalf("error must name the field, got: %v", err)
	} else if !strings.Contains(err.Error(), "com.example.Foo") {
		t.Fatalf("error must name the component, got: %v", err)
	}
	// The file must be left untouched on failure.
	infos := readUsesTestBuildInfos(t, fs)
	if infos[0]["libraries"] != "annot-lib.jar" {
		t.Fatalf("failed merge must not rewrite the file: libraries = %#v", infos[0]["libraries"])
	}
}

func TestValidateBuildInfoLibraries_MissingJarFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["ghost.jar"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.validateBuildInfoLibraries(); err == nil {
		t.Fatal("a libraries entry with no staged file must fail the build, not fail later at app-build time")
	} else if !strings.Contains(err.Error(), "ghost.jar") {
		t.Fatalf("error must name the library, got: %v", err)
	}
}

func TestValidateBuildInfoLibraries_TraversalNameFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// The traversal target exists OUTSIDE aars//files/: pre-fix,
	// filepath.Join(filesDir, "../x.jar") statted it and the entry
	// passed the gate while the .aix shipped no such library.
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "x.jar"), []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["../x.jar"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.validateBuildInfoLibraries(); err == nil {
		t.Fatal("a libraries entry with a path separator must fail the build — it can stat a file outside aars//files/")
	} else if !strings.Contains(err.Error(), "../x.jar") {
		t.Fatalf("error must name the library, got: %v", err)
	}
	// A nested name is the same hole in the other direction.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["sub/x.jar"]}]`)
	if err := bc.validateBuildInfoLibraries(); err == nil {
		t.Fatal("a nested libraries entry must fail the build")
	}
}

func TestValidateBuildInfoLibraries_BareNameFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["not-a-file"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.validateBuildInfoLibraries(); err == nil {
		t.Fatal("a libraries entry that is not a .aar/.jar file name must fail the build")
	}
}

func TestValidateBuildInfoLibraries_StagedFilesPass(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"aars", "files"} {
		if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "aars", "shipped.aar"), []byte("aar"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "shared.jar"), []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["shipped.aar","shared.jar"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.validateBuildInfoLibraries(); err != nil {
		t.Fatalf("staged libraries must pass: %v", err)
	}
}

// TestValidateBuildInfoLibraries_UppercaseSuffixesPass
// (E8R4-02b): the suffix check was case-sensitive, so a staged
// Foo.AAR failed the build with "it is not a .aar or .jar file
// name" — the wrong reason: HasExtFold accepts Foo.AAR as an AAR
// at listing, sync and merge time, and local deps get their
// Packaging lowercased, so the file reaches the .aix with its
// original case preserved.
func TestValidateBuildInfoLibraries_UppercaseSuffixesPass(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"aars", "files"} {
		if err := os.MkdirAll(filepath.Join(fs.BuildRawDir(), d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "aars", "Foo.AAR"), []byte("aar"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fs.BuildRawDir(), "files", "Bar.JAR"), []byte("jar"), 0644); err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["Foo.AAR","Bar.JAR"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	if err := bc.validateBuildInfoLibraries(); err != nil {
		t.Fatalf("staged uppercase libraries must pass: %v", err)
	}
}

// TestValidateBuildInfoLibraries_UppercaseMissingAarNamesRealProblem
// (E8R4-02b): a missing staged Foo.AAR must fail naming the real
// problem (no such file is staged), not the case of the suffix.
func TestValidateBuildInfoLibraries_UppercaseMissingAarNamesRealProblem(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","libraries":["Foo.AAR"]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	err = bc.validateBuildInfoLibraries()
	if err == nil {
		t.Fatal("a libraries entry with no staged file must fail the build")
	}
	if strings.Contains(err.Error(), "not a .aar or .jar file name") {
		t.Fatalf("error blames the file name instead of the missing staged file: %v", err)
	}
	if !strings.Contains(err.Error(), "no such file is staged") {
		t.Fatalf("error must name the real problem (no staged file), got: %v", err)
	}
}

func TestGetBuildInfoClasses_ResolvesRelativeNames(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":["<activity android:name=\".Bar\" />","<activity android:name=\"com.example.Baz\" />","<uses-library android:name=\"org.apache.http.legacy\" />"],"services":["<service android:name=\"Svc\" />"],"broadcastReceivers":[],"contentProviders":[]}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	classes := bc.getBuildInfoClasses()
	want := []string{"com.example.Bar", "com.example.Baz", "com.example.Svc"}
	if len(classes) != len(want) {
		t.Fatalf("classes = %v, want %v", classes, want)
	}
	for i := range want {
		if classes[i] != want[i] {
			t.Fatalf("classes = %v, want %v", classes, want)
		}
	}
}

func TestGetBuildInfoClasses_ConditionalsAndLegacyReceiver(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	// A service and a receiver named only by a conditional entry
	// and by the legacy singular broadcastReceiver string must
	// still be kept: the app manifest will name them when the
	// block is used, and the class has to exist then.
	writeUsesTestBuildInfos(t, fs, `[{"type":"com.example.Foo","activities":[],"services":[],"broadcastReceivers":[],"contentProviders":[],"broadcastReceiver":["com.example.Legacy,android.intent.action.BOOT_COMPLETED"],"conditionals":{"services":{"DoThing":["<service android:name=\"com.example.CondSvc\" android:exported=\"false\">\n    </service>"]},"permissions":{"DoThing":["android.permission.CAMERA"]},"queries":{"DoThing":["<package android:name=\"com.example.other\" />"]}}}]`)
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger()}
	classes := bc.getBuildInfoClasses()
	want := []string{"com.example.Legacy", "com.example.CondSvc"}
	if len(classes) != len(want) {
		t.Fatalf("classes = %v, want %v", classes, want)
	}
	for i := range want {
		if classes[i] != want[i] {
			t.Fatalf("classes = %v, want %v", classes, want)
		}
	}
}
