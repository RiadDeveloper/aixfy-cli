package services

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
)

// override: — the replacement wins on both the compile classpath and
// the shipped runtime-jar merge, keeping the replaced artifact's
// scope; anything that does not match the override is untouched.

func TestSubstituteOverridesCoordWinsOnBothPaths(t *testing.T) {
	arts := []resolver.Artifact{
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "com.squareup.okhttp3:okhttp:4.10.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/okhttp-4.10.0.jar", Packaging: "jar"},
	}
	coord, _ := resolver.ParseArtifactCoordinate("com.google.code.gson:gson:2.11.0")
	pairs := []overridePair{{
		entry: "com.google.code.gson:gson:2.11.0",
		coord: coord,
		replacement: resolver.Artifact{
			Coordinate: "com.google.code.gson:gson:2.11.0", Scope: resolver.ScopeProvided,
			ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar",
		},
	}}

	got := substituteOverrides(arts, pairs)
	if len(got) != 3 {
		t.Fatalf("want 3 artifacts, got %d", len(got))
	}
	// The compile entry is merged at the override version, keeping
	// its compile scope; the provided entry keeps provided scope.
	if got[0].Coordinate != "com.google.code.gson:gson:2.11.0" || got[0].ArtifactFile != "/cache/gson-2.11.0.jar" || got[0].Scope != resolver.ScopeCompile {
		t.Errorf("compile entry = %+v, want gson 2.11.0 with compile scope", got[0])
	}
	if got[1].Coordinate != "com.google.code.gson:gson:2.11.0" || got[1].Scope != resolver.ScopeProvided {
		t.Errorf("provided entry = %+v, want gson 2.11.0 with provided scope", got[1])
	}
	// An unrelated library is untouched.
	if got[2].Coordinate != "com.squareup.okhttp3:okhttp:4.10.0" {
		t.Errorf("unrelated entry changed: %+v", got[2])
	}
}

func TestSubstituteOverridesFileMatchesBasename(t *testing.T) {
	arts := []resolver.Artifact{
		{Coordinate: "gson-2.10.1.jar", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "other.jar", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/other.jar", Packaging: "jar"},
	}
	pairs := []overridePair{{
		entry:    "gson-2.10.1.jar",
		isFile:   true,
		basename: "gson-2.10.1.jar",
		replacement: resolver.Artifact{
			Coordinate: "gson-2.10.1.jar", Scope: resolver.ScopeProvided,
			ArtifactFile: "/proj/deps/gson-2.10.1.jar", Packaging: "jar",
		},
	}}

	got := substituteOverrides(arts, pairs)
	if got[0].ArtifactFile != "/proj/deps/gson-2.10.1.jar" {
		t.Errorf("file override did not replace by basename: %+v", got[0])
	}
	if got[1].ArtifactFile != "/cache/other.jar" {
		t.Errorf("unrelated file entry changed: %+v", got[1])
	}
}

func TestSubstituteOverridesNoMatchLeavesListUnchanged(t *testing.T) {
	arts := []resolver.Artifact{
		{Coordinate: "com.squareup.okhttp3:okhttp:4.10.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/okhttp-4.10.0.jar", Packaging: "jar"},
	}
	coord, _ := resolver.ParseArtifactCoordinate("com.google.code.gson:gson:2.11.0")
	pairs := []overridePair{{
		entry: "com.google.code.gson:gson:2.11.0",
		coord: coord,
		replacement: resolver.Artifact{
			Coordinate: "com.google.code.gson:gson:2.11.0", ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar",
		},
	}}
	got := substituteOverrides(arts, pairs)
	if got[0].Coordinate != "com.squareup.okhttp3:okhttp:4.10.0" {
		t.Errorf("no-match entry changed: %+v", got[0])
	}
	// No pairs at all returns the list untouched.
	if got := substituteOverrides(arts, nil); got[0].Coordinate != "com.squareup.okhttp3:okhttp:4.10.0" {
		t.Errorf("empty pairs changed the list: %+v", got[0])
	}
}

func TestOverridePairMatchesIgnoresUnparseableCoords(t *testing.T) {
	coord, _ := resolver.ParseArtifactCoordinate("com.google.code.gson:gson:2.11.0")
	p := overridePair{entry: "com.google.code.gson:gson:2.11.0", coord: coord}
	// A bundled jar's coordinate is just a file name — it must never
	// match a Maven-coordinate override.
	if p.matches(resolver.Artifact{Coordinate: "AndroidRuntime.jar"}) {
		t.Error("coord override matched a bare file-name coordinate")
	}
}

// testOverrideLib builds a LibService over a temp project dir with a
// bundled runtime jar, a deps/ file and an extension box
// holding the given artifacts.
func testOverrideLib(t *testing.T, boxArts map[string]resolver.Artifact) *LibService {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lib", "appinventor", "annotations.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deps", "annotations.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(t.TempDir(), "ext")
	if err != nil {
		t.Fatal(err)
	}
	if len(boxArts) > 0 {
		if err := box.PutAll(boxArts); err != nil {
			t.Fatal(err)
		}
	}
	return &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}
}

// J16 (2026-11-22): a local-file override replaces a
// coordinate-provided library when the jar declares that library's
// Maven identity in its pom.properties — a gson-2.15.0.jar replaces
// the provided com.google.code.gson:gson, whatever version was
// declared. Before this, a file could only replace a provided file
// with the identical basename, so the plan's J16 fixture (override
// a coordinate gson 2.10.1 with a local 2.15.0 jar) failed
// validation loudly.
func TestValidateOverridesFileWithPomIDMatchesCoordTarget(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestJar(t, filepath.Join(dir, "deps", "gson-2.15.0.jar"),
		"META-INF/maven/com.google.code.gson/gson/pom.properties",
		"groupId=com.google.code.gson\nartifactId=gson\nversion=2.15.0\n")
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(t.TempDir(), "ext")
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"gson-2.15.0.jar"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("file override with pom.properties failed validation: %v", err)
	}
}

func TestSubstituteOverridesFileMatchesPomID(t *testing.T) {
	arts := []resolver.Artifact{
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
		{Coordinate: "com.squareup.okhttp3:okhttp:4.10.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/okhttp-4.10.0.jar", Packaging: "jar"},
	}
	pairs := []overridePair{{
		entry:    "gson-2.15.0.jar",
		isFile:   true,
		basename: "gson-2.15.0.jar",
		pomIDs:   []mavenID{{group: "com.google.code.gson", artifact: "gson", version: "2.15.0"}},
		replacement: resolver.Artifact{
			Coordinate: "com.google.code.gson:gson:2.15.0", Scope: resolver.ScopeProvided,
			ArtifactFile: "/proj/deps/gson-2.15.0.jar", Packaging: "jar",
		},
	}}

	got := substituteOverrides(arts, pairs)
	if len(got) != 3 {
		t.Fatalf("want 3 artifacts, got %d", len(got))
	}
	// The compile entry is merged at the override version, keeping
	// its compile scope; the provided entry keeps provided scope.
	if got[0].Coordinate != "com.google.code.gson:gson:2.15.0" || got[0].ArtifactFile != "/proj/deps/gson-2.15.0.jar" || got[0].Scope != resolver.ScopeCompile {
		t.Errorf("compile entry = %+v, want gson 2.15.0 with compile scope", got[0])
	}
	if got[1].Coordinate != "com.google.code.gson:gson:2.15.0" || got[1].Scope != resolver.ScopeProvided {
		t.Errorf("provided entry = %+v, want gson 2.15.0 with provided scope", got[1])
	}
	if got[2].Coordinate != "com.squareup.okhttp3:okhttp:4.10.0" {
		t.Errorf("unrelated entry changed: %+v", got[2])
	}
}

func TestJarMavenIDs(t *testing.T) {
	dir := t.TempDir()
	withPom := filepath.Join(dir, "with-pom.jar")
	writeTestJar(t, withPom,
		"META-INF/maven/com.google.code.gson/gson/pom.properties",
		"groupId=com.google.code.gson\nartifactId=gson\nversion=2.15.0\n")
	ids := jarMavenIDs(withPom)
	if len(ids) != 1 || ids[0].group != "com.google.code.gson" || ids[0].artifact != "gson" || ids[0].version != "2.15.0" {
		t.Errorf("jarMavenIDs(with pom) = %+v, want one gson 2.15.0 id", ids)
	}

	withoutPom := filepath.Join(dir, "without-pom.jar")
	writeTestJar(t, withoutPom, "com/example/Foo.class", "fake-class-bytes")
	if ids := jarMavenIDs(withoutPom); len(ids) != 0 {
		t.Errorf("jarMavenIDs(without pom) = %+v, want none", ids)
	}

	notAJar := filepath.Join(dir, "not-a-jar.jar")
	if err := os.WriteFile(notAJar, []byte("not a zip"), 0644); err != nil {
		t.Fatal(err)
	}
	if ids := jarMavenIDs(notAJar); len(ids) != 0 {
		t.Errorf("jarMavenIDs(not a zip) = %+v, want none", ids)
	}
}

// writeTestJar writes a minimal zip file with one entry.
func writeTestJar(t *testing.T, path, name, content string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateOverridesCoordOK(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.11.0": {Coordinate: "com.google.code.gson:gson:2.11.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.11.0"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("valid coord override failed validation: %v", err)
	}
}

// (b, 2026-11-23): an override may replace a library declared only
// under dependencies: — the substitution machinery already handled
// compile-scope artifacts; only the validation gate excluded them.
func TestValidateOverridesCoordTargetOnlyUnderDependencies(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.15.0": {Coordinate: "com.google.code.gson:gson:2.15.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.15.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		Dependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:     []string{"com.google.code.gson:gson:2.15.0"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("coord override of a dependencies:-only library failed validation: %v", err)
	}
}

func TestValidateOverridesCoordTargetOnlyUnderSharedDeps(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.15.0": {Coordinate: "com.google.code.gson:gson:2.15.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.15.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		SharedDeps: []string{"com.google.code.gson:gson:2.10.1"},
		Override:   []string{"com.google.code.gson:gson:2.15.0"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("coord override of a shared_deps:-only library failed validation: %v", err)
	}
}

// A library that only arrives transitively is still not a target:
// the target set is built from directly declared lists only.
func TestValidateOverridesTransitiveOnlyTargetStillFails(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.11.0": {Coordinate: "com.google.code.gson:gson:2.11.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		Dependencies: []string{"com.squareup.okhttp3:okhttp:4.10.0"},
		Override:     []string{"com.google.code.gson:gson:2.11.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override of a library that is only a transitive dep passed validation")
	}
	if !strings.Contains(err.Error(), "no provided library") {
		t.Errorf("error %q does not say the declared library is missing", err.Error())
	}
	if !strings.Contains(err.Error(), "dependencies: or provided_dependencies:") {
		t.Errorf("error %q does not name the lists to declare the library under", err.Error())
	}
}

// File override whose target is a local file listed only under
// dependencies: (no pom.properties — basename match).
func TestValidateOverridesFileTargetOnlyUnderDependencies(t *testing.T) {
	ls := testOverrideLib(t, nil)
	cfg := &config.Config{
		Dependencies: []string{"annotations.jar"},
		Override:     []string{"annotations.jar"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("file override of a dependencies:-only file failed validation: %v", err)
	}
}

// File override with a pom.properties identity whose target is a
// coordinate listed only under dependencies:.
func TestValidateOverridesFileWithPomIDTargetOnlyUnderDependencies(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib", "appinventor"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "deps"), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestJar(t, filepath.Join(dir, "deps", "gson-2.15.0.jar"),
		"META-INF/maven/com.google.code.gson/gson/pom.properties",
		"groupId=com.google.code.gson\nartifactId=gson\nversion=2.15.0\n")
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	box, err := resolver.OpenCacheBox(t.TempDir(), "ext")
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: NewLogger(), ExtensionDepsBox: box}
	cfg := &config.Config{
		Dependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:     []string{"gson-2.15.0.jar"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("file override with pom.properties of a dependencies:-only library failed validation: %v", err)
	}
}

func TestValidateOverridesFileOK(t *testing.T) {
	ls := testOverrideLib(t, nil)
	cfg := &config.Config{Override: []string{"annotations.jar"}}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("valid file override of a bundled jar failed validation: %v", err)
	}
}

func TestValidateOverridesUnknownTargetFailsLoudly(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:nope:1.0.0": {Coordinate: "com.example:nope:1.0.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/nope-1.0.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.example:nope:1.0.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override of a library that is not provided passed validation")
	}
	if !strings.Contains(err.Error(), "no provided library") {
		t.Errorf("error %q does not say the provided library is missing", err.Error())
	}
}

func TestValidateOverridesUnresolvedReplacementFailsLoudly(t *testing.T) {
	ls := testOverrideLib(t, nil)
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.12.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override whose replacement was never downloaded passed validation")
	}
	if !strings.Contains(err.Error(), "not been downloaded") {
		t.Errorf("error %q does not say to run aixfy sync", err.Error())
	}
}

func TestValidateOverridesMissingFileFailsLoudly(t *testing.T) {
	ls := testOverrideLib(t, nil)
	cfg := &config.Config{Override: []string{"missing-lib.jar"}}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override naming a file that is not in deps/ passed validation")
	}
	if !strings.Contains(err.Error(), "not found in deps/") {
		t.Errorf("error %q does not name deps/", err.Error())
	}
}

func TestValidateOverridesOlderVersionNamesTheWinner(t *testing.T) {
	// The box holds the newer version only (the resolver collapsed
	// to it): the override to the older version must fail with the
	// winner named, not a bare "not found".
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.10.1": {Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.9.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override to an older version passed validation")
	}
	if !strings.Contains(err.Error(), "kept com.google.code.gson:gson:2.10.1 instead") {
		t.Errorf("error %q does not name the version the resolver kept", err.Error())
	}
}

// D-P2-11 backstop: the box holds BOTH the declared newer version
// and the older replacement (a stale pre-fix box, a resolver
// switch, or the Gradle two-configuration path) — substituting
// the replacement into the newer version's closure would ship the
// wrong transitive deps silently, so validation must fail loudly
// naming the newer version and pointing at a re-sync.
func TestValidateOverridesOlderVersionWithNewerInBoxFailsLoudly(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:lib:2.0": {Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-2.0.jar", Packaging: "jar"},
		"com.example:lib:1.0": {Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-1.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.example:lib:2.0"},
		Override:             []string{"com.example:lib:1.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override to an older version passed validation with a newer version also in the box (silent wrong-closure substitution)")
	}
	if !strings.Contains(err.Error(), "also holds com.example:lib:2.0") {
		t.Errorf("error %q does not name the newer version in the box", err.Error())
	}
	if !strings.Contains(err.Error(), "aixfy sync") {
		t.Errorf("error %q does not point at a re-sync", err.Error())
	}
}

// D-P2-11: the state a fixed sync produces — the box holds ONLY
// the replacement version (the sync resolved its own closure) —
// must pass: the substitution is then into the replacement's own
// closure, which is correct.
func TestValidateOverridesOlderVersionAloneInBoxPasses(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:lib:1.0": {Coordinate: "com.example:lib:1.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-1.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.example:lib:2.0"},
		Override:             []string{"com.example:lib:1.0"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("override whose replacement is the only version in the box failed validation: %v", err)
	}
}

// D-P2-11: only a STRICTLY newer version alongside the replacement
// trips the backstop — an older loser next to a newer replacement
// is harmless (the flat list is the replacement's closure anyway).
func TestValidateOverridesNewerVersionWithOlderLoserInBoxPasses(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.example:lib:2.10.1": {Coordinate: "com.example:lib:2.10.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-2.10.1.jar", Packaging: "jar"},
		"com.example:lib:2.11.0": {Coordinate: "com.example:lib:2.11.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/lib-2.11.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.example:lib:2.10.1"},
		Override:             []string{"com.example:lib:2.11.0"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("override to a newer version with an older loser in the box failed validation: %v", err)
	}
}

// D-P2-11 (mechanism, unchanged by the fix — pin it so the reason
// for the gate stays visible): substituteOverrides swaps the
// artifact and nothing else. Given the DECLARED version's closure
// [lib:2.0, trans:2.0, only2:1.0], substituting the older lib:1.0
// leaves trans:2.0 and only2:1.0 in place and never adds lib:1.0's
// own transitives (trans:1.0, only1:1.0) — the build that used to
// ship from this state compiled lib 1.0 against lib 2.0's
// dependencies. The fix is the gate above plus the sync root
// rewrite, which keep this state from ever reaching a build — not
// this function.
func TestSubstituteOverridesOlderVersionKeepsDeclaredClosure(t *testing.T) {
	coord, err := resolver.ParseArtifactCoordinate("com.example:lib:1.0")
	if err != nil {
		t.Fatal(err)
	}
	pairs := []overridePair{{
		entry: "com.example:lib:1.0",
		coord: coord,
		replacement: resolver.Artifact{
			Coordinate: "com.example:lib:1.0",
			Scope:      resolver.ScopeProvided,
			Packaging:  "jar",
		},
	}}
	declaredClosure := []resolver.Artifact{
		{Coordinate: "com.example:lib:2.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		{Coordinate: "com.example:trans:2.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
		{Coordinate: "com.example:only2:1.0", Scope: resolver.ScopeProvided, Packaging: "jar"},
	}
	got := substituteOverrides(declaredClosure, pairs)
	var coords []string
	for _, a := range got {
		coords = append(coords, a.Coordinate)
	}
	want := []string{"com.example:lib:1.0", "com.example:trans:2.0", "com.example:only2:1.0"}
	if strings.Join(coords, ",") != strings.Join(want, ",") {
		t.Fatalf("substituteOverrides = %v, want %v (declared closure under the replacement)", coords, want)
	}
}

func TestValidateOverridesDuplicateTargetFails(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.11.0": {Coordinate: "com.google.code.gson:gson:2.11.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar"},
		"com.google.code.gson:gson:2.12.0": {Coordinate: "com.google.code.gson:gson:2.12.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.12.0.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.11.0", "com.google.code.gson:gson:2.12.0"},
	}
	if err := ls.ValidateOverrides(cfg); err == nil {
		t.Error("two overrides for the same library passed validation")
	}
}

func TestValidateOverridesEmptyIsNoop(t *testing.T) {
	ls := testOverrideLib(t, nil)
	if err := ls.ValidateOverrides(&config.Config{}); err != nil {
		t.Errorf("empty override list failed validation: %v", err)
	}
	if err := ls.ValidateOverrides(nil); err != nil {
		t.Errorf("nil config failed validation: %v", err)
	}
}

// A direct compile root keeps compile scope even when the box's
// winning version was stored as provided (an `override:` to a newer
// version resolves as provided) — otherwise the merge loop, which
// only merges compile/runtime scope, would silently skip a library
// the author asked to ship.
func TestExtensionDependenciesCompileRootForcesCompileScope(t *testing.T) {
	for _, resolverName := range []string{"gradle", "maven"} {
		ls := testOverrideLib(t, map[string]resolver.Artifact{
			"com.google.code.gson:gson:2.10.1": {Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
			"com.google.code.gson:gson:2.11.0": {Coordinate: "com.google.code.gson:gson:2.11.0", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.11.0.jar", Packaging: "jar"},
		})
		cfg := &config.Config{
			Resolver:             resolverName,
			Dependencies:         []string{"com.google.code.gson:gson:2.10.1"},
			ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		}
		deps, err := ls.ExtensionDependencies(cfg, false, false, true)
		if err != nil {
			t.Fatalf("%s: ExtensionDependencies: %v", resolverName, err)
		}
		var gson *resolver.Artifact
		for i := range deps {
			if deps[i].GroupId() == "com.google.code.gson" {
				gson = &deps[i]
			}
		}
		if gson == nil {
			t.Fatalf("%s: gson missing from merge list", resolverName)
		}
		if gson.Coordinate != "com.google.code.gson:gson:2.11.0" {
			t.Errorf("%s: gson = %q, want 2.11.0 (highest version wins)", resolverName, gson.Coordinate)
		}
		if gson.Scope != resolver.ScopeCompile {
			t.Errorf("%s: gson scope = %q, want compile (direct compile root)", resolverName, gson.Scope)
		}
	}
}

// J12 AarRes (Phase 4): a Maven build whose box was written without
// dependency edges (Gradle-shaped box: Dependencies is empty on every
// entry) must still return the whole box, not just the direct roots.
// The Maven branch's edge closure cannot recover transitives from an
// edgeless box, so it falls back to the full-box collection —
// otherwise the build merged only the two roots and shipped an .aix
// with an empty "libraries" list and exit 0.
func TestExtensionDependenciesMavenBranchEdgelessBox(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:aar:1.6.1":           {Coordinate: "androidx.appcompat:appcompat:aar:1.6.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/appcompat-1.6.1.aar", Packaging: "aar"},
		"androidx.appcompat:appcompat-resources:aar:1.6.1": {Coordinate: "androidx.appcompat:appcompat-resources:aar:1.6.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/appcompat-resources-1.6.1.aar", Packaging: "aar"},
		"androidx.core:core:aar:1.9.0":                     {Coordinate: "androidx.core:core:aar:1.9.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/core-1.9.0.aar", Packaging: "aar"},
		"com.google.android.material:material:aar:1.9.0":   {Coordinate: "com.google.android.material:material:aar:1.9.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/material-1.9.0.aar", Packaging: "aar"},
	})
	cfg := &config.Config{
		Resolver:     "maven",
		Dependencies: []string{"androidx.appcompat:appcompat:1.6.1", "com.google.android.material:material:1.9.0"},
	}
	deps, err := ls.ExtensionDependencies(cfg, false, false, true)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	got := make(map[string]bool)
	for _, art := range deps {
		got[art.Coordinate] = true
	}
	for _, want := range []string{
		"androidx.appcompat:appcompat:aar:1.6.1",
		"androidx.appcompat:appcompat-resources:aar:1.6.1",
		"androidx.core:core:aar:1.9.0",
		"com.google.android.material:material:aar:1.9.0",
	} {
		if !got[want] {
			t.Errorf("expected %s in the resolved list, got %v", want, got)
		}
	}
}

// The same bare-AAR-root shape, but with an edged (Maven-written)
// box: the edge closure must keep the roots and their transitives.
func TestExtensionDependenciesMavenBranchBareAarRoots(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:aar:1.6.1": {Coordinate: "androidx.appcompat:appcompat:aar:1.6.1", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/appcompat-1.6.1.aar", Packaging: "aar", Dependencies: []string{"androidx.core:core:aar:1.9.0"}},
		"androidx.core:core:aar:1.9.0":           {Coordinate: "androidx.core:core:aar:1.9.0", Scope: resolver.ScopeCompile, ArtifactFile: "/cache/core-1.9.0.aar", Packaging: "aar"},
	})
	cfg := &config.Config{
		Resolver:     "maven",
		Dependencies: []string{"androidx.appcompat:appcompat:1.6.1"},
	}
	deps, err := ls.ExtensionDependencies(cfg, false, false, true)
	if err != nil {
		t.Fatalf("ExtensionDependencies: %v", err)
	}
	got := make(map[string]bool)
	for _, art := range deps {
		got[art.Coordinate] = true
	}
	for _, want := range []string{
		"androidx.appcompat:appcompat:aar:1.6.1",
		"androidx.core:core:aar:1.9.0",
	} {
		if !got[want] {
			t.Errorf("expected %s in the resolved list, got %v", want, got)
		}
	}
}

// Final round (2026-11-23): a bare `override:` coordinate for an
// AAR-packaged library ("androidx.appcompat:appcompat:1.6.1") must
// resolve — the box stores it under its real packaging
// ("...:aar:1.6.1"), and the old exact-key lookup missed it and
// blamed the version ("the resolver kept ...:aar:1.6.1 instead")
// when the resolver had kept exactly the version asked for. Same
// bare-coordinate seed-miss shape as J12.
func TestValidateOverridesBareCoordMatchesAarBoxKey(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"androidx.appcompat:appcompat:aar:1.6.1": {Coordinate: "androidx.appcompat:appcompat:aar:1.6.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/appcompat-1.6.1.aar", Packaging: "aar"},
	})
	cfg := &config.Config{
		Dependencies: []string{"androidx.appcompat:appcompat:1.6.1"},
		Override:     []string{"androidx.appcompat:appcompat:1.6.1"},
	}
	if err := ls.ValidateOverrides(cfg); err != nil {
		t.Errorf("bare override coordinate for an AAR failed validation: %v", err)
	}
}

// The triple fallback must not rescue a genuinely older version:
// the box holds 2.10.1, the override asks 2.9.0 — still the
// winner-naming error, not a silent match.
func TestValidateOverridesBareCoordOlderVersionStillNamesWinner(t *testing.T) {
	ls := testOverrideLib(t, map[string]resolver.Artifact{
		"com.google.code.gson:gson:2.10.1": {Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeProvided, ArtifactFile: "/cache/gson-2.10.1.jar", Packaging: "jar"},
	})
	cfg := &config.Config{
		ProvidedDependencies: []string{"com.google.code.gson:gson:2.10.1"},
		Override:             []string{"com.google.code.gson:gson:2.9.0"},
	}
	err := ls.ValidateOverrides(cfg)
	if err == nil {
		t.Fatal("override to an older version passed validation")
	}
	if !strings.Contains(err.Error(), "kept com.google.code.gson:gson:2.10.1 instead") {
		t.Errorf("error %q does not name the version the resolver kept", err.Error())
	}
}

// New-layout install: the bundled runtime jars live at runtime/, not
// lib/appinventor/. overrideTargetKeys must list a runtime jar's
// basename as an override target there — the old code resolved only
// "appinventor", which is nothing on a new-layout install, so an
// override: naming a bundled runtime jar failed validation there.
func TestOverrideTargetKeysNewLayoutRuntime(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "runtime"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runtime", "annotations.jar"), []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := NewFileService(dir, NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	ls := &LibService{fs: fs, lgr: NewLogger()}
	_, basenames := ls.overrideTargetKeys(&config.Config{})
	if !basenames["annotations.jar"] {
		t.Errorf("runtime/annotations.jar not listed as an override target on a new-layout install")
	}
}
