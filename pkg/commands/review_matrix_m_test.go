package commands

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// M-1 (matrix cycle 1, §6.1): `deps clean` deleted a jar the build
// still needed. The shared dev box recorded annotations 13.0 at the
// stale old-layout path (lib/dependencies/...), which matches no
// real file, so the real jar looked unreferenced. The keep set now
// keeps each entry three ways — literal path, healed path, and the
// path derived from the coordinate — so no stale-path shape can
// hide a referenced jar.
//
// The fixture pins all three mechanisms independently:
//   - annotations 13.0: stale lib/ prefix, healed onto the real file
//     (and also covered by the coordinate path);
//   - a snapshot artifact: its real file is timestamped, so the
//     coordinate path (literal -SNAPSHOT name) cannot name it —
//     only healing keeps it;
//   - an artifact whose box path lives under a foreign root with no
//     lib/ segment: healing cannot fix it — only the coordinate
//     path keeps it.
func TestMatrixM1_DepsCleanKeepsStalePathJars(t *testing.T) {
	projDir := t.TempDir()
	homeDir := t.TempDir()
	t.Setenv("AIXFY_HOME", homeDir)
	if err := os.WriteFile(filepath.Join(projDir, "aixfy.yml"), []byte("author: 'Test'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, projDir)
	fs, err := services.NewFileService(projDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}

	store := filepath.Join(projDir, "dependencies")
	// The matrix case: annotations 13.0 (pinned, at risk) next to
	// 23.0.0 (newest — kept by the newest-version net either way).
	writeStoreFile(t, filepath.Join(store, "org/jetbrains/annotations/13.0/annotations-13.0.jar"), "annotations-13")
	writeStoreFile(t, filepath.Join(store, "org/jetbrains/annotations/13.0/annotations-13.0-sources.jar"), "annotations-13-src")
	writeStoreFile(t, filepath.Join(store, "org/jetbrains/annotations/13.0/annotations-13.0.pom"), "annotations-13-pom")
	writeStoreFile(t, filepath.Join(store, "org/jetbrains/annotations/23.0.0/annotations-23.0.0.jar"), "annotations-23")
	// Snapshot: real file is timestamped.
	writeStoreFile(t, filepath.Join(store, "com/example/snap/1.0-SNAPSHOT/snap-1.0-20240101.123456-1.jar"), "snap-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/snap/2.0-SNAPSHOT/snap-2.0-20240102.123456-1.jar"), "snap2-jar")
	// Unhealable stale path: newest version 2.0 must not save 1.0.
	writeStoreFile(t, filepath.Join(store, "com/example/unhealable/1.0/unhealable-1.0.jar"), "unhealable-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/unhealable/2.0/unhealable-2.0.jar"), "unhealable2-jar")
	// Genuinely unreferenced old version: must still be removed.
	writeStoreFile(t, filepath.Join(store, "com/example/old/1.0.0/old-1.0.0.jar"), "old-jar")
	writeStoreFile(t, filepath.Join(store, "com/example/old/2.0.0/old-2.0.0.jar"), "old2-jar")

	staleRoot := filepath.Join(projDir, "lib", "dependencies")
	seed := map[string]resolver.Artifact{
		"org.jetbrains:annotations:13.0": {
			Coordinate:   "org.jetbrains:annotations:13.0",
			Scope:        resolver.ScopeCompile,
			ArtifactFile: filepath.Join(staleRoot, "org/jetbrains/annotations/13.0/annotations-13.0.jar"),
			SourcesJar:   filepath.Join(staleRoot, "org/jetbrains/annotations/13.0/annotations-13.0-sources.jar"),
			Packaging:    "jar",
		},
		"com.example:snap:1.0-SNAPSHOT": {
			Coordinate:   "com.example:snap:1.0-SNAPSHOT",
			Scope:        resolver.ScopeCompile,
			ArtifactFile: filepath.Join(staleRoot, "com/example/snap/1.0-SNAPSHOT/snap-1.0-20240101.123456-1.jar"),
			Packaging:    "jar",
		},
		"com.example:unhealable:1.0": {
			Coordinate:   "com.example:unhealable:1.0",
			Scope:        resolver.ScopeCompile,
			ArtifactFile: "/nonexistent-root/dependencies/com/example/unhealable/1.0/unhealable-1.0.jar",
			Packaging:    "jar",
		},
	}
	if err := lib.Ai2ProvidedDepsBox.PutAll(seed); err != nil {
		t.Fatalf("seed provided box: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	keep := dc.depStoreKeepFiles(store)
	for _, want := range []string{
		"org/jetbrains/annotations/13.0/annotations-13.0.jar",
		"org/jetbrains/annotations/13.0/annotations-13.0-sources.jar",
		"com/example/snap/1.0-SNAPSHOT/snap-1.0-20240101.123456-1.jar",
		"com/example/unhealable/1.0/unhealable-1.0.jar",
	} {
		if !keep[filepath.Join(store, want)] {
			t.Fatalf("keep set is missing %s (stale box path must not hide a referenced jar)", want)
		}
	}

	removed, _, kept, err := cleanDepStore(store, keep, false)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d, want 1 (only the unreferenced old 1.0.0 jar)", removed)
	}
	if kept < 6 {
		t.Fatalf("kept = %d, want at least 6", kept)
	}
	for _, stay := range []string{
		"org/jetbrains/annotations/13.0/annotations-13.0.jar",
		"org/jetbrains/annotations/13.0/annotations-13.0-sources.jar",
		"com/example/snap/1.0-SNAPSHOT/snap-1.0-20240101.123456-1.jar",
		"com/example/unhealable/1.0/unhealable-1.0.jar",
	} {
		if _, err := os.Stat(filepath.Join(store, stay)); err != nil {
			t.Fatalf("%s was removed by clean, want it kept: %v", stay, err)
		}
	}
	if _, err := os.Stat(filepath.Join(store, "com/example/old/1.0.0/old-1.0.0.jar")); !os.IsNotExist(err) {
		t.Fatal("unreferenced old 1.0.0 jar survived the clean")
	}
}

// M-1 recovery: a box-referenced jar whose file is missing from the
// store must be re-fetched by sync — even when the install has
// local tools, which used to skip the on-disk verification entirely.
// The fixture serves the jar + POM from a local test server, so no
// network is needed.
func TestMatrixM1_SyncRefetchesMissingBoxJar(t *testing.T) {
	jarBytes := []byte("PK\x03\x04fake-annotations-jar")
	pomBytes := []byte(`<project><modelVersion>4.0.0</modelVersion><groupId>org.jetbrains</groupId><artifactId>annotations</artifactId><version>13.0</version><packaging>jar</packaging></project>`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/jetbrains/annotations/13.0/annotations-13.0.pom":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write(pomBytes)
		case "/org/jetbrains/annotations/13.0/annotations-13.0.jar":
			w.Header().Set("Content-Type", "application/java-archive")
			_, _ = w.Write(jarBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	projDir := t.TempDir()
	homeDir := t.TempDir()
	t.Setenv("AIXFY_HOME", homeDir)
	yml := "author: Test\nversion: '1.0'\nresolver: maven\nrepositories:\n  - '" + srv.URL + "'\n"
	if err := os.WriteFile(filepath.Join(projDir, "aixfy.yml"), []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	lib := realRepoLib(t, projDir)
	// Seed the shared provided box with the artifact, pointing at a
	// file that does not exist — the state `deps clean` used to
	// leave behind (here the path is simply gone, as after a bad
	// clean; the stale-prefix shape is covered by the keep test).
	store := resolver.DefaultLocalRepository().RepositoryPath
	missing := filepath.Join(store, "org/jetbrains/annotations/13.0/annotations-13.0.jar")
	if err := lib.Ai2ProvidedDepsBox.Put("org.jetbrains:annotations:13.0", resolver.Artifact{
		Coordinate:   "org.jetbrains:annotations:13.0",
		Scope:        resolver.ScopeCompile,
		ArtifactFile: missing,
		Packaging:    "jar",
	}); err != nil {
		t.Fatalf("seed provided box: %v", err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("test setup: the jar must start out missing")
	}
	fs, err := services.NewFileService(projDir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	code := 0
	captureStdout(t, func() {
		code = dc.RunSyncWithOptions(false, false, false, false, true, SyncOptions{})
	})
	if code != 0 {
		t.Fatalf("sync --maven = %d, want 0 (the missing box jar must be re-fetched)", code)
	}
	got, err := os.ReadFile(missing)
	if err != nil {
		t.Fatalf("jar was not re-fetched into the store: %v", err)
	}
	if string(got) != string(jarBytes) {
		t.Fatalf("re-fetched jar = %q, want the served bytes", got)
	}
	// The box now records the live path, not the stale one.
	if art, err := lib.Ai2ProvidedDepsBox.Get("org.jetbrains:annotations:13.0"); err != nil || art == nil {
		t.Fatalf("box lost the artifact after re-fetch: %v", err)
	} else if _, err := os.Stat(art.ArtifactFile); err != nil {
		t.Fatalf("box still points at a missing file after re-fetch: %s", art.ArtifactFile)
	}
}

// M-2: `deps tree` must not warn about a stale graph for a project
// whose dependencies genuinely have no transitives — gson depends
// on nothing, so a fresh Maven box legitimately has zero edges.
func TestMatrixM2_TreeNoStaleGraphWarningForLeafDeps(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", t.TempDir())
	yml := "author: 'Test'\nversion: '1.0'\nmin_sdk: 7\n" +
		"dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n"
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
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
	// A fresh Maven sync of gson: the single artifact, no edges —
	// the resolver records no Dependencies because gson has none.
	if err := lib.ExtensionDepsBox.Put("com.google.code.gson:gson:2.10.1", resolver.Artifact{
		Coordinate: "com.google.code.gson:gson:2.10.1", Scope: resolver.ScopeCompile, Packaging: "jar",
	}); err != nil {
		t.Fatalf("seed box: %v", err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	var code int
	out := captureStdout(t, func() { code = dc.RunTree() })
	if code != 0 {
		t.Fatalf("RunTree() = %d, want 0 (output %q)", code, out)
	}
	if strings.Contains(out, "no edges") {
		t.Fatalf("leaf-only project must not print the stale-graph warning:\n%s", out)
	}
	if !strings.Contains(out, "gson:2.10.1") {
		t.Fatalf("tree must still list the gson root:\n%s", out)
	}
}

// M-3: `aixfy check` warns when the .aix is close to the 4 MB
// Designer limit — warning only, never a failure. The matrix case
// is 3.61 MB with ~405 KB headroom.
func TestMatrixM3_CheckWarnsNearSizeLimit(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "near.aix")
	fx := goodCheckFixture()
	// ~3.6 MB of deterministic pseudo-random bytes: zeros would
	// deflate to almost nothing, but the Designer measures the
	// .aix file itself, so the fixture must really be that big.
	padding := make([]byte, 4*1024*1024-400*1024)
	seed := uint32(999)
	for i := range padding {
		seed = seed*1664525 + 1013904223
		padding[i] = byte(seed >> 24)
	}
	fx.raw = map[string][]byte{"files/padding.bin": padding}
	writeCheckFixture(t, aix, fx)
	result := checkAix(aix)
	if len(result.errors) != 0 {
		t.Fatalf("near-limit .aix failed: %v", result.errors)
	}
	if len(result.warnings) == 0 {
		t.Fatalf("near-limit .aix produced no warning (size %d, headroom %d)", result.size, MaxAixSizeBytes-result.size)
	}
	if !strings.Contains(result.warnings[0], "under the 4 MB Designer limit") {
		t.Fatalf("warning = %q, want it to name the headroom to the 4 MB limit", result.warnings[0])
	}
	if got := runCheckCommand([]string{aix}, services.NewDiscardingLogger()); got != 0 {
		t.Fatalf("runCheckCommand(near-limit) = %d, want 0 (warning, not failure)", got)
	}
}

// M-3 control: a .aix with comfortable headroom (600 KB+) warns
// about nothing.
func TestMatrixM3_CheckSilentWithComfortableHeadroom(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "roomy.aix")
	fx := goodCheckFixture()
	padding := make([]byte, 4*1024*1024-600*1024)
	seed := uint32(999)
	for i := range padding {
		seed = seed*1664525 + 1013904223
		padding[i] = byte(seed >> 24)
	}
	fx.raw = map[string][]byte{"files/padding.bin": padding}
	writeCheckFixture(t, aix, fx)
	result := checkAix(aix)
	if len(result.errors) != 0 {
		t.Fatalf("roomy .aix failed: %v", result.errors)
	}
	for _, w := range result.warnings {
		if strings.Contains(w, "4 MB Designer limit") {
			t.Fatalf("roomy .aix (headroom %d) must not warn about the size limit: %q", MaxAixSizeBytes-result.size, w)
		}
	}
}
