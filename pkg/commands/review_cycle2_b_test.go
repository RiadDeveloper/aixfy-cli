package commands

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Review loop 2026-12-03, cycle 2, area B (B2-M1, B2-L1..L11).

// B2-M1: on macOS the plain-`strip` PATH fallback must not be
// offered — Apple's strip is Mach-O-only and fails on an ELF .so,
// so a prebuilt-native build with no NDK fails loudly instead of
// warning and shipping unstripped. The selection logic is pinned
// here per OS; a live macOS run (prebuilt .so project, no NDK) is
// still needed to confirm the end-to-end behaviour, and is pending
// CI — there is no macOS in this sandbox.
func TestCycle2B_StripPathCandidatesFor(t *testing.T) {
	cases := []struct {
		goos string
		want []string
	}{
		{"darwin", []string{"llvm-strip"}},
		{"linux", []string{"llvm-strip", "strip"}},
		{"windows", []string{"llvm-strip.exe", "strip.exe"}},
		{"android", []string{"llvm-strip", "strip"}},
	}
	for _, tc := range cases {
		got := stripPathCandidatesFor(tc.goos)
		if len(got) != len(tc.want) {
			t.Errorf("stripPathCandidatesFor(%s) = %v, want %v", tc.goos, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("stripPathCandidatesFor(%s) = %v, want %v", tc.goos, got, tc.want)
			}
		}
	}
}

// B2-L11: a just-created (not yet written) lock file must not be
// treated as stale — two near-simultaneous builds could otherwise
// both acquire the lock. Only the EMPTY shape gets the grace: the
// create and the write are separate steps, so an empty file may
// belong to a live owner. A non-empty file with no timestamp is a
// partial write (the owner writes in one WriteString), so it stays
// immediately stale.
func TestCycle2B_FreshEmptyLockIsHeld(t *testing.T) {
	fs := lockTestFS(t)
	dir := fs.DotAIXFYDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	lockPath := filepath.Join(dir, buildLockFileName)
	if err := os.WriteFile(lockPath, []byte{}, 0644); err != nil {
		t.Fatalf("write empty lock: %v", err)
	}
	// Fresh empty file: held, not stale.
	if stale, _, _ := lockIsStale(lockPath); stale {
		t.Fatal("fresh empty lock treated as stale: a second process would remove it and both would hold the lock")
	}
	if _, err := acquireBuildLock(fs); err == nil {
		t.Fatal("acquired over a fresh empty lock")
	}
	// The same file, aged past the grace: a torn write now, and the
	// next build recovers instead of blocking forever.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if stale, _, _ := lockIsStale(lockPath); !stale {
		t.Fatal("aged empty lock still treated as held: a torn write would block every later build")
	}
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire over an aged empty lock must recover, got: %v", err)
	}
	unlock()
	// A fresh NON-empty file with no timestamp is still a partial
	// write, so it stays immediately stale.
	if err := os.WriteFile(lockPath, []byte("99"), 0644); err != nil {
		t.Fatalf("write partial lock: %v", err)
	}
	if stale, _, _ := lockIsStale(lockPath); !stale {
		t.Fatal("fresh partial lock treated as held: only the empty shape gets the grace")
	}
}

// B2-L2: `deps clean` must keep the .sha512 checksum sidecars of
// kept files (and of kept POMs) — the resolver writes and verifies
// .sha512, and the clean only knew .sha1/.md5/.sha256.
func TestCycle2B_CleanDepStoreKeepsSha512Sidecars(t *testing.T) {
	store := t.TempDir()
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.jar"), "old-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom"), "old-pom")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/1.0.0/lib-1.0.0.pom.sha512"), "old-pom-sha512")
	writeStoreFile(t, filepath.Join(store, "com/example/lib/2.0.0/lib-2.0.0.jar"), "new-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"), "kept-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar.sha512"), "kept-jar-sha512")
	writeStoreFile(t, filepath.Join(store, "com/example/other/0.9.0/other-0.9.0.jar"), "stale-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/other/0.9.0/other-0.9.0.jar.sha512"), "stale-jar-sha512")

	keep := map[string]bool{
		filepath.Join(store, "com/example/other/1.0.0/other-1.0.0.jar"): true,
	}
	removed, _, kept, err := cleanDepStore(store, keep, false)
	if err != nil {
		t.Fatal(err)
	}
	// Removed: the stale lib jar, the stale other jar and its
	// .sha512 sidecar (a sidecar of an UNkept file goes with it).
	if removed != 3 {
		t.Fatalf("removed = %d, want 3 (lib 1.0.0 jar, other 0.9.0 jar + its .sha512)", removed)
	}
	if kept != 5 {
		t.Fatalf("kept = %d, want 5 (lib 1.0.0 pom + pom.sha512, lib 2.0.0 jar, other 1.0.0 jar + jar.sha512)", kept)
	}
	for _, gone := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.jar",
		"com/example/other/0.9.0/other-0.9.0.jar",
		"com/example/other/0.9.0/other-0.9.0.jar.sha512",
	} {
		if _, err := os.Stat(filepath.Join(store, gone)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clean", gone)
		}
	}
	for _, stay := range []string{
		"com/example/lib/1.0.0/lib-1.0.0.pom",
		"com/example/lib/1.0.0/lib-1.0.0.pom.sha512",
		"com/example/lib/2.0.0/lib-2.0.0.jar",
		"com/example/other/1.0.0/other-1.0.0.jar",
		"com/example/other/1.0.0/other-1.0.0.jar.sha512",
	} {
		if _, err := os.Stat(filepath.Join(store, stay)); err != nil {
			t.Fatalf("%s was removed, want it kept: %v", stay, err)
		}
	}
}

// B2-L3: the Gradle deps block must escape "$" the way
// groovyDoubleQuoted does — Go %q does not, and Groovy would
// interpolate it as a GString expression (the B-L6 class, which
// fixed the repos block and the exclude rules but missed this one).
func TestCycle2B_GradleDependenciesBlockDollarEscaped(t *testing.T) {
	block, err := gradleDependenciesBlock(
		[]string{"com.exa$mple:foo:1.0"},
		[]string{"com.other:prov$ided:2.0"},
	)
	if err != nil {
		t.Fatalf("gradleDependenciesBlock returned error: %v", err)
	}
	// Every "$" must be escaped: the escaped form `\$` still
	// contains "$" as a substring, so check the char before each
	// "$" instead of the bare substring (same check as the B-L6
	// test for the exclude rules).
	for i := 0; i < len(block); i++ {
		if block[i] == '$' && (i == 0 || block[i-1] != '\\') {
			t.Fatalf("unescaped $ at offset %d in dependencies block:\n%s", i, block)
		}
	}
	if !strings.Contains(block, `downloadDependencies "com.exa\$mple:foo:1.0"`) {
		t.Fatalf("compile coordinate with $ must render escaped, got:\n%s", block)
	}
	if !strings.Contains(block, `downloadProvided "com.other:prov\$ided:2.0"`) {
		t.Fatalf("provided coordinate with $ must render escaped, got:\n%s", block)
	}
}

// B2-L4: CMake commands are case-insensitive, so uppercase
// ADD_LIBRARY / PROJECT / SET must find targets exactly like the
// lowercase forms do.
func TestCycle2B_ParseCMakeTargetsUppercase(t *testing.T) {
	dir := t.TempDir()
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
PROJECT(MyProj)
SET(MYLIB upper-lib)
ADD_LIBRARY(${MYLIB} SHARED upper.cpp)
ADD_LIBRARY(second SHARED second.cpp)
`)
	targets, err := parseCMakeTargets(path)
	if err != nil {
		t.Fatalf("parseCMakeTargets (uppercase commands): %v", err)
	}
	if len(targets) != 2 || targets[0] != "upper-lib" || targets[1] != "second" {
		t.Errorf("targets = %v, want [upper-lib second]", targets)
	}
}

// B2-L5: set_target_properties OUTPUT_NAME / PREFIX /
// LIBRARY_OUTPUT_DIRECTORY decide where the built .so lands.
func TestCycle2B_ParseCMakeTargetProps(t *testing.T) {
	dir := t.TempDir()
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(myproj)
add_library(native-lib SHARED native-lib.cpp)
set_target_properties(native-lib PROPERTIES OUTPUT_NAME "renamed" PREFIX "" LIBRARY_OUTPUT_DIRECTORY "out/lib")
add_library(other SHARED other.cpp)
set_target_properties(other PROPERTIES LIBRARY_OUTPUT_DIRECTORY "${CMAKE_BINARY_DIR}/gen")
set_target_properties(${PROJECT_NAME} PROPERTIES OUTPUT_NAME "projlib")
`)
	props, err := parseCMakeTargetProps(path)
	if err != nil {
		t.Fatalf("parseCMakeTargetProps: %v", err)
	}
	p, ok := props["native-lib"]
	if !ok {
		t.Fatalf("no props for native-lib, got %v", props)
	}
	if p.outputName != "renamed" || p.prefix == nil || *p.prefix != "" || p.libOutDir != "out/lib" {
		t.Errorf("native-lib props = %+v (prefix %v), want OUTPUT_NAME renamed, PREFIX empty, LIBRARY_OUTPUT_DIRECTORY out/lib", p, p.prefix)
	}
	// A LIBRARY_OUTPUT_DIRECTORY built from a variable is
	// unresolvable here and counts as absent — the build-dir scan
	// still finds the file.
	if q, ok := props["other"]; !ok || q.libOutDir != "" {
		t.Errorf("other props = %+v, want LIBRARY_OUTPUT_DIRECTORY absent (variable value)", q)
	}
	if r, ok := props["myproj"]; !ok || r.outputName != "projlib" {
		t.Errorf("myproj props = %+v, want OUTPUT_NAME projlib via ${PROJECT_NAME}", r)
	}
}

// B2-L5: the built .so is located, not assumed at the build-dir
// root — OUTPUT_NAME / PREFIX / LIBRARY_OUTPUT_DIRECTORY /
// add_subdirectory() builds all move it.
func TestCycle2B_FindBuiltNativeLib(t *testing.T) {
	buildDir := t.TempDir()
	mkSo := func(rel string) {
		t.Helper()
		p := filepath.Join(buildDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake .so"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// Plain target at the build-dir root (the old code's only case).
	mkSo("libfoo.so")
	if name, p, err := findBuiltNativeLib(buildDir, "foo", cmakeTargetProps{}); err != nil || name != "libfoo.so" || p != filepath.Join(buildDir, "libfoo.so") {
		t.Errorf("root .so: (%q, %q, %v), want (libfoo.so, <buildDir>/libfoo.so, nil)", name, p, err)
	}
	// add_subdirectory() build: the .so lives in a subdir.
	mkSo("src/libbar.so")
	if name, p, err := findBuiltNativeLib(buildDir, "bar", cmakeTargetProps{}); err != nil || name != "libbar.so" || p != filepath.Join(buildDir, "src", "libbar.so") {
		t.Errorf("subdir .so: (%q, %q, %v), want (libbar.so, <buildDir>/src/libbar.so, nil)", name, p, err)
	}
	// OUTPUT_NAME renames the file.
	mkSo("librenamed.so")
	if name, _, err := findBuiltNativeLib(buildDir, "baz", cmakeTargetProps{outputName: "renamed"}); err != nil || name != "librenamed.so" {
		t.Errorf("OUTPUT_NAME .so: (%q, %v), want (librenamed.so, nil)", name, err)
	}
	// PREFIX "" removes the lib prefix.
	mkSo("bare.so")
	emptyPrefix := ""
	if name, _, err := findBuiltNativeLib(buildDir, "bare", cmakeTargetProps{prefix: &emptyPrefix}); err != nil || name != "bare.so" {
		t.Errorf("PREFIX empty .so: (%q, %v), want (bare.so, nil)", name, err)
	}
	// LIBRARY_OUTPUT_DIRECTORY moves it.
	mkSo("out/libqux.so")
	if name, p, err := findBuiltNativeLib(buildDir, "qux", cmakeTargetProps{libOutDir: "out"}); err != nil || name != "libqux.so" || p != filepath.Join(buildDir, "out", "libqux.so") {
		t.Errorf("LIBRARY_OUTPUT_DIRECTORY .so: (%q, %q, %v), want (libqux.so, <buildDir>/out/libqux.so, nil)", name, p, err)
	}
	// Missing entirely: loud, naming the build dir that was
	// searched so the user can see the .so landed next door.
	if _, _, err := findBuiltNativeLib(buildDir, "ghost", cmakeTargetProps{}); err == nil || !strings.Contains(err.Error(), buildDir) {
		t.Errorf("missing .so gave error %v, want one naming the searched build dir %s", err, buildDir)
	}
	// Two same-name files in different subdirs: ambiguous, loud.
	mkSo("a/libdup.so")
	mkSo("b/libdup.so")
	if _, _, err := findBuiltNativeLib(buildDir, "dup", cmakeTargetProps{}); err == nil || !strings.Contains(err.Error(), "2 files") {
		t.Errorf("ambiguous .so gave error %v, want one reporting the 2 same-name files", err)
	}
}

// B2-L6: two distinct coordinates folding to the same IntelliJ
// library XML filename must get two files, not one overwriting the
// other — while the .iml still lists both.
func TestCycle2B_IntellijLibFileNameCollision(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".idea"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".idea", "test.iml"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	// The writer skips jars that do not exist on disk (B8R3-01), so
	// the fixture jars must be real files — the collision under test
	// is the folded filename, not the jar paths.
	fixtureLibs := filepath.Join(dir, "libs")
	if err := os.MkdirAll(fixtureLibs, 0755); err != nil {
		t.Fatal(err)
	}
	fooJar := filepath.Join(fixtureLibs, "foo-1.0.jar")
	foo2Jar := filepath.Join(fixtureLibs, "foo2-1.0.jar")
	for _, p := range []string{fooJar, foo2Jar} {
		if err := os.WriteFile(p, []byte("fake jar"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ext := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0", ArtifactFile: fooJar, Packaging: "jar"},
		{Coordinate: "com:example.foo:1.0", ArtifactFile: foo2Jar, Packaging: "jar"},
	}
	if err := dc.updateIntellijLibIndex(nil, ext); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	libsDir := filepath.Join(dir, ".idea", "libraries")
	// Both coordinates fold to com_example_foo_1_0 — the second
	// must be disambiguated with a hash, never overwrite the first.
	first := filepath.Join(libsDir, "com_example_foo_1_0.xml")
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatalf("first library file missing: %v", err)
	}
	if !strings.Contains(string(data), `<library name="com.example:foo:1.0">`) {
		t.Errorf("first library file defines the wrong library:\n%s", data)
	}
	matches, err := filepath.Glob(filepath.Join(libsDir, "com_example_foo_1_0-*.xml"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("disambiguated second library file = %v, err %v, want exactly one com_example_foo_1_0-<hash>.xml", matches, err)
	}
	data, err = os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `<library name="com:example.foo:1.0">`) {
		t.Errorf("second library file defines the wrong library:\n%s", data)
	}
	iml, err := os.ReadFile(filepath.Join(dir, ".idea", "test.iml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, coord := range []string{"com.example:foo:1.0", "com:example.foo:1.0"} {
		if !strings.Contains(string(iml), `<orderEntry type="library" name="`+coord+`" level="project" />`) {
			t.Errorf(".iml has no order entry for %s:\n%s", coord, iml)
		}
	}
}

// B2-L7: the prune must delete only files aixfy itself generated
// (marker comment), never a hand-added / IntelliJ-UI-added library
// file whose name merely matches the generated pattern.
func TestCycle2B_IntellijPruneKeepsHandAddedLib(t *testing.T) {
	dir := t.TempDir()
	libsDir := filepath.Join(dir, ".idea", "libraries")
	if err := os.MkdirAll(libsDir, 0755); err != nil {
		t.Fatal(err)
	}
	handAdded := filepath.Join(libsDir, "com_example_hand_1_0.xml")
	handContent := `<component name="libraryTable">
  <library name="com.example:hand:1.0">
    <CLASSES>
      <root url="jar:///hand/hand-1.0.jar!/" />
    </CLASSES>
    <SOURCES />
    <JAVADOC />
  </library>
</component>
`
	if err := os.WriteFile(handAdded, []byte(handContent), 0644); err != nil {
		t.Fatal(err)
	}
	// A stale file aixfy generated (marker present) for a removed
	// dep: this one must go.
	stale := filepath.Join(libsDir, "com_example_old_9_9.xml")
	staleContent := intellijLibXMLMarker + `<component name="libraryTable">
  <library name="com.example:old:9.9">
    <CLASSES>
      <root url="jar:///old/old-9.9.jar!/" />
    </CLASSES>
    <SOURCES />
    <JAVADOC />
  </library>
</component>
`
	if err := os.WriteFile(stale, []byte(staleContent), 0644); err != nil {
		t.Fatal(err)
	}
	dc := testDepsCommand(t, dir)
	if err := dc.updateIntellijLibIndex(nil, nil); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	if _, err := os.Stat(handAdded); err != nil {
		t.Fatalf("hand-added library file was deleted by the sync: %v", err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale aixfy-generated library file survived the sync")
	}
	// And a file the tool generates now carries the marker, so a
	// later sync can tell it apart from a hand-added one. The
	// writer skips jars that do not exist on disk (B8R3-01), so
	// the fixture jar must be a real file.
	fooJar := filepath.Join(dir, "libs", "foo-1.0.jar")
	if err := os.MkdirAll(filepath.Dir(fooJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fooJar, []byte("fake jar"), 0644); err != nil {
		t.Fatal(err)
	}
	ext := []resolver.Artifact{
		{Coordinate: "com.example:foo:1.0", ArtifactFile: fooJar, Packaging: "jar"},
	}
	if err := dc.updateIntellijLibIndex(nil, ext); err != nil {
		t.Fatalf("updateIntellijLibIndex: %v", err)
	}
	generated, err := os.ReadFile(filepath.Join(libsDir, "com_example_foo_1_0.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(generated), intellijLibXMLMarker) {
		t.Errorf("generated library file carries no marker:\n%s", generated)
	}
}

// B2-L8: ideSyncDrift must cover the remaining SyncMetadata fields
// — excludes:/repositories: edits, Kotlin/Xtend flips and resolver
// changes — not just the five dependency lists.
func TestCycle2B_IdeSyncDriftExtraFields(t *testing.T) {
	projectDir := t.TempDir()
	yml := "resolver: gradle\ndependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n"
	if err := os.WriteFile(filepath.Join(projectDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(projectDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(projectDir, "aixfy.yml"))
	if err != nil {
		t.Fatal(err)
	}
	writeMeta := func(t *testing.T, meta SyncMetadata) {
		t.Helper()
		b, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json"), b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	metaFor := func(c *config.Config) SyncMetadata {
		return SyncMetadata{
			Dependencies: c.Dependencies, SharedDeps: c.SharedDeps,
			ProvidedDependencies: c.ProvidedDependencies, CompileTime: c.CompileTime,
			Overrides: c.Override, Excludes: c.Excludes,
			KotlinEnabled: c.Kotlin.Enabled, KotlinVersion: c.Kotlin.CompilerVersion,
			XtendEnabled: c.Xtend, Resolver: c.Resolver, Repositories: c.Repositories,
		}
	}
	// In sync on every field: no drift.
	writeMeta(t, metaFor(cfg))
	if got := ideSyncDrift(fs, cfg); got != "" {
		t.Errorf("ideSyncDrift in sync = %q, want empty", got)
	}
	// An excludes: entry added since the last sync.
	cfg.Excludes = []string{"com.example:lib"}
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "excludes added") || !strings.Contains(got, "com.example:lib") {
		t.Errorf("ideSyncDrift after excludes edit = %q, want it to name the added exclusion", got)
	}
	cfg.Excludes = nil
	// A repository removed since the last sync.
	cfg.Repositories = []string{"https://repo.maven.apache.org/maven2"}
	writeMeta(t, metaFor(cfg))
	cfg.Repositories = nil
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "repositories removed") {
		t.Errorf("ideSyncDrift after repositories edit = %q, want it to name the removed repository", got)
	}
	cfg.Repositories = []string{"https://repo.maven.apache.org/maven2"}
	// Kotlin enabled since the last sync.
	writeMeta(t, metaFor(cfg))
	cfg.Kotlin.Enabled = true
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "kotlin enabled changed") {
		t.Errorf("ideSyncDrift after Kotlin flip = %q, want 'kotlin enabled changed'", got)
	}
	// Kotlin version pinned since the last sync. (The loaded config
	// already carries the default pin, so pin a different version
	// — re-pinning the default would change nothing.)
	writeMeta(t, metaFor(cfg))
	cfg.Kotlin.CompilerVersion = "2.4.20"
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "kotlin version changed") {
		t.Errorf("ideSyncDrift after Kotlin version pin = %q, want 'kotlin version changed'", got)
	}
	// Xtend enabled since the last sync.
	writeMeta(t, metaFor(cfg))
	cfg.Xtend = true
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "xtend enabled changed") {
		t.Errorf("ideSyncDrift after Xtend flip = %q, want 'xtend enabled changed'", got)
	}
	// Resolver changed since the last sync (the loaded default is
	// gradle on desktop, so flipping to maven is a real change).
	// The yml must declare `resolver:` explicitly here (M-1):
	// with the key unset, a recorded --maven sync is not a yml
	// change and must not warn.
	writeMeta(t, metaFor(cfg))
	cfg.Resolver = "maven"
	if got := ideSyncDrift(fs, cfg); !strings.Contains(got, "resolver changed") {
		t.Errorf("ideSyncDrift after resolver change = %q, want 'resolver changed'", got)
	}
}

// B2-L9: the menu summary's Language row must name Kotlin when it
// is enabled, version pin or not — a project with
// `kotlin: {enabled: true}` and no version is valid (the build
// compiles it with the default version), but it used to read "Java".
func TestCycle2B_MenuLanguageLabelNoVersion(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{"kotlin enabled, no version", &config.Config{Kotlin: config.KotlinConfig{Enabled: true}}, "Kotlin"},
		{"kotlin+xtend, no version", &config.Config{Kotlin: config.KotlinConfig{Enabled: true}, Xtend: true}, "Kotlin + Xtend"},
		{"kotlin pinned", &config.Config{Kotlin: config.KotlinConfig{Enabled: true, CompilerVersion: "2.4.21"}}, "Kotlin (2.4.21)"},
	}
	for _, tc := range cases {
		if got := menuLanguageLabel(tc.cfg); got != tc.want {
			t.Errorf("%s: menuLanguageLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// B2-L10: the menu summary's Libraries row must count `override:`
// replacements and the injected Xtend runtime libs.
func TestCycle2B_MenuLibraryCount(t *testing.T) {
	cfg := &config.Config{
		Dependencies: []string{"a:1", "b:1", "c:1"},
		Override:     []string{"d:2"},
		Xtend:        true,
	}
	// 3 dependencies + 1 override + 2 Xtend runtime libs.
	if got := menuLibraryCount(cfg); got != 6 {
		t.Fatalf("menuLibraryCount = %d, want 6 (3 deps + 1 override + 2 Xtend runtime libs)", got)
	}
	cfg = &config.Config{
		Dependencies: []string{"a:1"},
		Override:     []string{"b:2", "c:2"},
	}
	if got := menuLibraryCount(cfg); got != 3 {
		t.Fatalf("menuLibraryCount = %d, want 3 (1 dep + 2 overrides)", got)
	}
}

// B2-L1: sync, deps clean, deps outdated and ide take the build
// lock, so they fail loudly instead of racing a running build at
// the file level — and never remove the live holder's lock.

func cycle2BLockTestProject(t *testing.T) (string, *services.FileService, *services.LibService) {
	t.Helper()
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: LockTest\n"), 0644); err != nil {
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
	return dir, fs, lib
}

func cycle2BHoldLock(t *testing.T, fs *services.FileService) (func(), []byte) {
	t.Helper()
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire build lock: %v", err)
	}
	before, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), buildLockFileName))
	if err != nil {
		t.Fatalf("read lock file: %v", err)
	}
	return unlock, before
}

func cycle2BAssertLockIntact(t *testing.T, fs *services.FileService, before []byte) {
	t.Helper()
	after, err := os.ReadFile(filepath.Join(fs.DotAIXFYDir(), buildLockFileName))
	if err != nil {
		t.Fatalf("lock file vanished while a holder owned it: %v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("lock file changed while a holder owned it: was %q, now %q", before, after)
	}
}

func TestCycle2B_SyncRefusesWhenBuildLockHeld(t *testing.T) {
	_, fs, lib := cycle2BLockTestProject(t)
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{}); code == 0 {
		t.Fatal("sync succeeded while a build held the lock, want a loud refusal")
	}
	cycle2BAssertLockIntact(t, fs, before)
}

func TestCycle2B_IdeRefusesWhenBuildLockHeld(t *testing.T) {
	_, fs, lib := cycle2BLockTestProject(t)
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	ide := NewIdeCommand(fs, services.NewLogger(), lib)
	if code := ide.Run(); code == 0 {
		t.Fatal("ide succeeded while a build held the lock, want a loud refusal")
	}
	cycle2BAssertLockIntact(t, fs, before)
}

// B3-L2 changed this: a read-only `deps outdated` takes no lock
// at all (the listing phase writes nothing), so it must NOT refuse
// while a build holds the lock — only `deps outdated --update`
// refuses, at the rewrite (see TestCycle3B_OutdatedUpdateRefuses-
// WhenBuildLockHeld). The lock file must still be untouched.
func TestCycle2B_OutdatedRefusesWhenBuildLockHeld(t *testing.T) {
	_, fs, lib := cycle2BLockTestProject(t)
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunOutdated(false); code != 0 {
		t.Fatalf("read-only deps outdated failed with %d while a build held the lock, want 0 (B3-L2: it takes no lock)", code)
	}
	cycle2BAssertLockIntact(t, fs, before)
}

// B5-L3 / matrix M-1 changed the dry-run half of this: a dry-run
// clean deletes nothing, so it takes no lock at all and must
// SUCCEED while a build holds the lock. Only the REAL clean
// refuses under the lock — that half is unchanged.
func TestCycle2B_DepsCleanRefusesWhenBuildLockHeld(t *testing.T) {
	_, fs, lib := cycle2BLockTestProject(t)
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunDepsClean(true); code != 0 {
		t.Fatalf("dry-run deps clean failed with %d while a build held the lock, want 0 (B5-L3: a dry run deletes nothing and takes no lock)", code)
	}
	// The real clean refuses under the lock — but only once it
	// gets past the empty-store early return, which takes no lock
	// either (B5-L3): with no store on disk there is nothing to
	// delete, so make the store exist first. B6-L2 extends that
	// to an existing-but-empty store, so the store must also hold
	// a file here — the planted jar is the newest version of its
	// artifact, so the clean keeps it and removes nothing.
	store := resolver.DefaultLocalRepository().RepositoryPath
	if store == "" {
		t.Fatal("test setup: no dependency store path")
	}
	if err := os.MkdirAll(store, 0755); err != nil {
		t.Fatalf("mkdir store: %v", err)
	}
	writeStoreFile(t, filepath.Join(store, "com/example/foo/1.0/foo-1.0.jar"), "fake")
	if code := dc.RunDepsClean(false); code == 0 {
		t.Fatal("real deps clean succeeded while a build held the lock, want a loud refusal")
	}
	cycle2BAssertLockIntact(t, fs, before)
}

// The other side of B2-L1: a sync that already runs under the lock
// (the build's and test's internal sync, opts.LockHeld) must not
// take it again — the lock is not re-entrant, so a second acquire
// would fail as if another build were running. A zero-dependency
// project syncs fully offline (no resolver runs, no network), so
// this runs the whole sync under the test-held lock and expects
// success, with the holder's lock file untouched at the end.
func TestCycle2B_SyncWithLockHeldDoesNotRetakeLock(t *testing.T) {
	jdk17 := os.Getenv("HOME") + "/workspace/tools/jdk-17"
	if _, err := os.Stat(jdk17); err != nil {
		t.Skip("no JDK 17 at ~/workspace/tools/jdk-17")
	}
	t.Setenv("JAVA_HOME", jdk17)
	t.Setenv("AIXFY_HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: LockHeldTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	unlock, before := cycle2BHoldLock(t, fs)
	defer unlock()
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	if code := dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{LockHeld: true}); code != 0 {
		t.Fatalf("sync with LockHeld under a held lock failed with %d, want 0 (it must not re-take the lock)", code)
	}
	cycle2BAssertLockIntact(t, fs, before)
	if _, err := os.Stat(filepath.Join(fs.DotAIXFYDir(), "last_sync.json")); err != nil {
		t.Fatalf("sync with LockHeld wrote no last_sync.json: %v", err)
	}
}
