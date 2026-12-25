package commands

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// Cache management seam tests. The fake install is a temp
// AIXFY_HOME (store, cache, temp and both Gradle homes resolve
// under it) plus a temp project; nothing touches the real
// install tree.

func cacheTestSetup(t *testing.T) (home, project string, fs *services.FileService) {
	t.Helper()
	home = t.TempDir()
	project = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AIXFY_HOME", home)
	t.Setenv("AIXFY_SHARED_CACHE", "")
	if err := os.WriteFile(filepath.Join(project, "aixfy.yml"), []byte("name: CacheTest\n"), 0644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(project, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	return home, project, fs
}

func writeCacheTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func seedStoreJar(t *testing.T, home, group, artifact, version, content string) string {
	t.Helper()
	p := filepath.Join(home, "dependencies", filepath.FromSlash(strings.ReplaceAll(group, ".", "/")),
		artifact, version, artifact+"-"+version+".jar")
	writeCacheTestFile(t, p, content)
	return p
}

func seedGradleJar(t *testing.T, home, group, artifact, version, content string) string {
	t.Helper()
	p := filepath.Join(home, ".aixfy-gradle", "caches", "modules-2", "files-2.1",
		group, artifact, version, "0123456789abcdef0123456789abcdef01234567", artifact+"-"+version+".jar")
	writeCacheTestFile(t, p, content)
	return p
}

func TestCacheListCategories(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	seedStoreJar(t, home, "com.example", "lib", "1.0.0", "12345")
	writeCacheTestFile(t, filepath.Join(home, "cache", "compile-cache", "a.zip"), "1234567")
	writeCacheTestFile(t, filepath.Join(home, "cache", "fingerprint-cache.json"), "123")
	writeCacheTestFile(t, filepath.Join(home, "cache", "build-libs.json"), "box-not-index")
	seedGradleJar(t, home, "com.example", "lib", "1.0.0", "1234")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "build", "raw", "x.class"), "12")
	writeCacheTestFile(t, filepath.Join(home, "temp", "kotlin", "scratch.tmp"), "1")

	list := cacheList(fs)
	wantOrder := []string{"dependencies", "build", "index", "gradle", "project", "temp"}
	if len(list.Categories) != len(wantOrder) {
		t.Fatalf("categories = %+v", list.Categories)
	}
	byName := map[string]cacheCategoryJSON{}
	for i, cat := range list.Categories {
		if cat.Name != wantOrder[i] {
			t.Fatalf("category %d = %s, want %s", i, cat.Name, wantOrder[i])
		}
		if cat.Path == "" || cat.Warning == "" || !cat.Clearable {
			t.Fatalf("category %s incomplete: %+v", cat.Name, cat)
		}
		byName[cat.Name] = cat
	}
	if byName["dependencies"].Bytes != 5 || byName["dependencies"].Files != 1 {
		t.Fatalf("dependencies = %+v", byName["dependencies"])
	}
	if byName["build"].Bytes != 7 || byName["index"].Bytes != 3 {
		t.Fatalf("build/index = %+v %+v (box file must not count as index)", byName["build"], byName["index"])
	}
	if byName["gradle"].Bytes != 4 || byName["project"].Bytes != 2 || byName["temp"].Bytes != 1 {
		t.Fatalf("gradle/project/temp = %+v %+v %+v", byName["gradle"], byName["project"], byName["temp"])
	}
	if list.TotalBytes != 22 {
		t.Fatalf("total = %d, want 22", list.TotalBytes)
	}
	data, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"name"`, `"path"`, `"bytes"`, `"files"`, `"clearable"`, `"warning"`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("list JSON missing %s: %s", key, data)
		}
	}
}

func TestCacheDepsListMergesStoreAndGradle(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	seedStoreJar(t, home, "com.example", "lib", "1.0.0", "12345")
	seedGradleJar(t, home, "com.example", "lib", "1.0.0", "1234")
	seedGradleJar(t, home, "org.other", "only-gradle", "2.0", "12")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "deps.json"),
		`{"com.example:lib:1.0.0":{"coordinate":"com.example:lib:1.0.0"}}`)

	list := cacheDepsList(fs)
	if len(list.Dependencies) != 2 {
		t.Fatalf("deps = %+v", list.Dependencies)
	}
	lib := list.Dependencies[0]
	if lib.Group != "com.example" || lib.Bytes != 9 ||
		strings.Join(lib.Locations, ",") != "store,gradle" ||
		len(lib.UsedBy) != 1 || lib.UsedBy[0] != project {
		t.Fatalf("merged dep = %+v", lib)
	}
	other := list.Dependencies[1]
	if strings.Join(other.Locations, ",") != "gradle" || len(other.UsedBy) != 0 {
		t.Fatalf("gradle-only dep = %+v", other)
	}
	data, _ := json.Marshal(list)
	for _, key := range []string{`"group"`, `"artifact"`, `"version"`, `"locations"`, `"usedBy"`} {
		if !strings.Contains(string(data), key) {
			t.Fatalf("deps JSON missing %s: %s", key, data)
		}
	}
}

func TestCacheClearCategoriesKeepProtectedFiles(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	// Protected: project deps/, box record, keystore, dev box,
	// Gradle user config.
	writeCacheTestFile(t, filepath.Join(project, "deps", "mine.jar"), "PKmine")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "deps.json"), "{}")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "apk", "debug.keystore"), "key")
	writeCacheTestFile(t, filepath.Join(home, "cache", "build-libs.json"), "box")
	writeCacheTestFile(t, filepath.Join(home, ".aixfy-gradle", "init.d", "proxy.gradle"), "init")
	writeCacheTestFile(t, filepath.Join(home, ".aixfy-gradle", "gradle.properties"), "props")
	// Clearable content.
	seedStoreJar(t, home, "com.example", "lib", "1.0.0", "12345")
	writeCacheTestFile(t, filepath.Join(home, "cache", "r8-cache", "a.jar"), "123")
	writeCacheTestFile(t, filepath.Join(home, "cache", "jarscan-cache.gob"), "12")
	seedGradleJar(t, home, "com.example", "lib", "1.0.0", "1234")
	writeCacheTestFile(t, filepath.Join(home, ".aixfy-gradle", "gradle-9.9.4", "lib", "gradle.jar"), "dist")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "build", "raw", "x.class"), "x")
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "cache", "compile-cache", "a.zip"), "x")
	writeCacheTestFile(t, filepath.Join(home, "temp", "scratch.tmp"), "x")

	for _, cat := range []string{"build", "index", "gradle", "project", "temp", "dependencies"} {
		res, err := clearCacheCategory(fs, cat)
		if err != nil {
			t.Fatalf("clear %s: %v", cat, err)
		}
		if res.RemovedFiles == 0 || res.FreedBytes == 0 {
			t.Fatalf("clear %s removed nothing: %+v", cat, res)
		}
	}
	gone := []string{
		filepath.Join(home, "cache", "r8-cache"),
		filepath.Join(home, "cache", "jarscan-cache.gob"),
		filepath.Join(home, ".aixfy-gradle", "caches"),
		filepath.Join(home, ".aixfy-gradle", "gradle-9.9.4"),
		filepath.Join(project, ".AIXFY", "build"),
		filepath.Join(project, ".AIXFY", "cache"),
		filepath.Join(home, "temp", "scratch.tmp"),
		filepath.Join(home, "dependencies", "com"),
	}
	for _, p := range gone {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s should be cleared", p)
		}
	}
	kept := []string{
		filepath.Join(project, "deps", "mine.jar"),
		filepath.Join(project, ".AIXFY", "deps.json"),
		filepath.Join(project, ".AIXFY", "apk", "debug.keystore"),
		filepath.Join(home, "cache", "build-libs.json"),
		filepath.Join(home, ".aixfy-gradle", "init.d", "proxy.gradle"),
		filepath.Join(home, ".aixfy-gradle", "gradle.properties"),
		filepath.Join(home, "dependencies"), // the store dir itself stays
		filepath.Join(home, "temp"),
	}
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must be kept: %v", p, err)
		}
	}
	if _, err := clearCacheCategory(fs, "everything"); err == nil {
		t.Fatal("unknown category must refuse")
	}
	// The target validator refuses protected roots outright.
	for _, p := range []string{home, project, filepath.Join(project, "deps"), filepath.Join(home, "platform"), "/"} {
		if err := validateCacheTarget(fs, p); err == nil {
			t.Fatalf("validateCacheTarget(%s) must refuse", p)
		}
	}
}

func TestCacheClearTempRefusesRunningDaemon(t *testing.T) {
	home, _, fs := cacheTestSetup(t)
	state := filepath.Join(home, "temp", "kotlin-daemon", "daemon.json")
	writeCacheTestFile(t, state, `{"version":1,"port":1234,"pid":`+strconv.Itoa(os.Getpid())+`}`)
	if _, err := clearCacheCategory(fs, "temp"); err == nil || !strings.Contains(err.Error(), "daemon") {
		t.Fatalf("clear temp with running daemon err = %v", err)
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatal("daemon state must survive a refused clear")
	}
}

func TestCacheDepsRemoveStoreGradleAndSnapshots(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	seedStoreJar(t, home, "com.example", "lib", "1.0.0", "12345")
	seedGradleJar(t, home, "com.example", "lib", "1.0.0", "1234")
	keep := seedStoreJar(t, home, "com.example", "other", "1.0.0", "keep")
	writeCacheTestFile(t, filepath.Join(home, "dependencies", ".aixfy-resolutions", "abc.json"),
		`{"version":1,"artifacts":{"com.example:lib:1.0.0":{}}}`)
	writeCacheTestFile(t, filepath.Join(project, ".AIXFY", "resolution-snapshot.json"),
		`{"key":{},"snapshot":{"version":1,"artifacts":{"com.example:lib:aar:1.0.0":{}}}}`)

	res, err := removeCacheDependency(fs, "com.example:lib:1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.LocationsRemoved, ",") != "store,gradle" || res.FreedBytes != 9 || res.SnapshotsInvalidated != 2 {
		t.Fatalf("remove = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(home, "dependencies", "com", "example", "lib", "1.0.0")); !os.IsNotExist(err) {
		t.Fatal("store version dir must be gone")
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle", "caches", "modules-2", "files-2.1", "com.example", "lib", "1.0.0")); !os.IsNotExist(err) {
		t.Fatal("gradle version dir must be gone")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("other dependency must stay")
	}
	if _, err := removeCacheDependency(fs, "com.example:lib:1.0.0"); err == nil {
		t.Fatal("removing an absent dependency must error")
	}
	if _, err := removeCacheDependency(fs, "../etc:passwd:1"); err == nil {
		t.Fatal("traversal coordinate must refuse")
	}
	if _, err := removeCacheDependency(fs, "com.example:lib"); err == nil {
		t.Fatal("two-part coordinate must refuse")
	}
}

func TestCacheDepsPruneDryRunAndReal(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	keptJar := seedStoreJar(t, home, "com.example", "kept", "1.0.0", "kept-bytes")
	seedStoreJar(t, home, "com.example", "lib", "1.0.0", "old-jar")
	writeCacheTestFile(t, filepath.Join(home, "dependencies", "com", "example", "lib", "1.0.0", "lib-1.0.0.pom"), "<pom/>")
	seedStoreJar(t, home, "com.example", "lib", "2.0.0", "newest-jar")

	lib, err := services.NewLibService(fs, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	art := resolver.Artifact{Coordinate: "com.example:kept:1.0.0", Scope: resolver.ScopeCompile, ArtifactFile: keptJar, Packaging: "jar"}
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{art.Coordinate: art}); err != nil {
		t.Fatal(err)
	}
	_ = project

	dry, err := pruneCacheDependencies(fs, true)
	if err != nil {
		t.Fatal(err)
	}
	if dry.RemovedFiles != 1 {
		t.Fatalf("dry prune = %+v, want exactly the old unreferenced jar", dry)
	}
	if _, err := os.Stat(filepath.Join(home, "dependencies", "com", "example", "lib", "1.0.0", "lib-1.0.0.jar")); err != nil {
		t.Fatal("dry run must delete nothing")
	}
	real, err := pruneCacheDependencies(fs, false)
	if err != nil {
		t.Fatal(err)
	}
	if real.RemovedFiles != 1 {
		t.Fatalf("prune = %+v", real)
	}
	if _, err := os.Stat(filepath.Join(home, "dependencies", "com", "example", "lib", "1.0.0", "lib-1.0.0.jar")); !os.IsNotExist(err) {
		t.Fatal("old jar must be pruned")
	}
	for _, p := range []string{
		keptJar,
		filepath.Join(home, "dependencies", "com", "example", "lib", "1.0.0", "lib-1.0.0.pom"),
		filepath.Join(home, "dependencies", "com", "example", "lib", "2.0.0", "lib-2.0.0.jar"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s must survive prune: %v", p, err)
		}
	}
}

func TestGradleRepositoriesBlockStoreAfterBundled(t *testing.T) {
	block := gradleRepositoriesBlock(
		[]string{"https://example.com/maven2"},
		[]string{"/opt/aixfy/compilers/kotlin-runtime"},
		"/home/user/.aixfy/dependencies",
	)
	bundled := strings.Index(block, "file:///opt/aixfy/compilers/kotlin-runtime")
	store := strings.Index(block, "file:///home/user/.aixfy/dependencies")
	custom := strings.Index(block, "example.com")
	mirror := strings.Index(block, "storage-download.googleapis.com")
	if bundled < 0 || store < 0 || custom < 0 || mirror < 0 ||
		!(bundled < store && store < custom && custom < mirror) {
		t.Fatalf("want bundled < store < custom < public, got:\n%s", block)
	}
}

func TestMirrorGradleArtifactsIntoStore(t *testing.T) {
	home, _, _ := cacheTestSetup(t)
	jar := seedGradleJar(t, home, "com.example", "lib", "1.0.0", "PKjar-bytes")
	pom := filepath.Join(filepath.Dir(filepath.Dir(jar)), "fedcba9876543210fedcba9876543210fedcba98", "lib-1.0.0.pom")
	writeCacheTestFile(t, pom, "<pom/>")
	store := filepath.Join(home, "dependencies")
	arts := map[string]resolver.Artifact{
		"com.example:lib:1.0.0": {
			Coordinate:   "com.example:lib:1.0.0",
			Scope:        resolver.ScopeCompile,
			ArtifactFile: jar,
			Packaging:    "jar",
		},
	}
	if n := mirrorGradleArtifacts(arts, store); n != 1 {
		t.Fatalf("mirrored = %d, want 1", n)
	}
	dest := filepath.Join(store, "com", "example", "lib", "1.0.0", "lib-1.0.0.jar")
	if data, err := os.ReadFile(dest); err != nil || string(data) != "PKjar-bytes" {
		t.Fatalf("mirrored jar = %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(store, "com", "example", "lib", "1.0.0", "lib-1.0.0.pom")); err != nil {
		t.Fatal("POM must mirror alongside the jar")
	}
	sum, err := os.ReadFile(dest + ".sha1")
	if err != nil || len(strings.TrimSpace(string(sum))) != 40 {
		t.Fatalf("sha1 sidecar = %q, %v", sum, err)
	}
	// The box entry still points at Gradle's file: mirroring
	// never rewrites build inputs.
	if arts["com.example:lib:1.0.0"].ArtifactFile != jar {
		t.Fatal("mirror must not rewrite the artifact path")
	}
	if n := mirrorGradleArtifacts(arts, store); n != 0 {
		t.Fatalf("second mirror = %d, want 0 (already there)", n)
	}
}

func TestHealMissingLocalDepFromStoreBeforeNetwork(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	writeCacheTestFile(t,
		filepath.Join(home, "dependencies", "com", "google", "mlkit", "translate", "17.0.3", "translate-17.0.3.aar"),
		"PKstore-aar")
	// Network bases point at a dead server: only the store can heal.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	oldG, oldS := googleMavenBase, mavenSearchBase
	googleMavenBase, mavenSearchBase = srv.URL, srv.URL
	defer func() { googleMavenBase, mavenSearchBase = oldG, oldS }()

	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{"translate-17.0.3.aar"}
	var warnings []string
	if err := checkLocalDeps(fs, cfg, func(m string) { warnings = append(warnings, m) }); err != nil {
		t.Fatalf("checkLocalDeps: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(project, "deps", "translate-17.0.3.aar"))
	if err != nil || string(data) != "PKstore-aar" {
		t.Fatalf("healed from store = %q, %v", data, err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "com.google.mlkit:translate:17.0.3") {
		t.Fatalf("warnings = %v", warnings)
	}

	// Ambiguous store contents (same filename, different
	// bytes under two groups) must not be guessed.
	writeCacheTestFile(t, filepath.Join(home, "dependencies", "com", "a", "dup", "1.0", "dup-1.0.jar"), "PKaaaa")
	writeCacheTestFile(t, filepath.Join(home, "dependencies", "com", "b", "dup", "1.0", "dup-1.0.jar"), "PKbbbb")
	dest := filepath.Join(project, "deps", "dup-1.0.jar")
	if coord := healFromDependencyStore(filepath.Join(home, "dependencies"), "dup", "1.0", "dup-1.0.jar", dest); coord != "" {
		t.Fatalf("ambiguous store heal = %q, want refusal", coord)
	}
}

func TestSharedSnapshotMissingFileRestoresOnlyMissing(t *testing.T) {
	home, project, fs := cacheTestSetup(t)
	jarA := seedStoreJar(t, home, "com.example", "a", "1.0.0", "PK-a-bytes")
	jarB := seedStoreJar(t, home, "com.example", "b", "1.0.0", "PK-b-bytes!")
	served := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served[r.URL.Path]++
		switch r.URL.Path {
		case "/com/example/b/1.0.0/b-1.0.0.jar":
			_, _ = w.Write([]byte("PK-b-bytes!"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	roots := []string{"com.example:a:1.0.0", "com.example:b:1.0.0"}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "gradle"
	cfg.Repositories = []string{srv.URL}

	lib, err := services.NewLibService(fs, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewDiscardingLogger(), lib)
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		roots[0]: {Coordinate: roots[0], Scope: resolver.ScopeCompile, ArtifactFile: jarA, Packaging: "jar"},
		roots[1]: {Coordinate: roots[1], Scope: resolver.ScopeCompile, ArtifactFile: jarB, Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	dc.recordResolutionSnapshot(cfg, nil, roots, false)
	_ = project

	// One file pruned: the snapshot must restore just that
	// file, not reject the whole resolution.
	if err := os.Remove(jarB); err != nil {
		t.Fatal(err)
	}
	if !dc.applyResolutionSnapshot(cfg, nil, roots, false) {
		t.Fatal("shared snapshot with one missing file must restore it, not miss")
	}
	// Only the missing jar is fetched (plus its checksum
	// probes); the present artifact is never requested.
	if served["/com/example/b/1.0.0/b-1.0.0.jar"] != 1 || served["/com/example/a/1.0.0/a-1.0.0.jar"] != 0 {
		t.Fatalf("served = %v, want only the missing jar once", served)
	}
	if data, err := os.ReadFile(jarA); err != nil || string(data) != "PK-a-bytes" {
		t.Fatalf("present artifact touched: %q, %v", data, err)
	}
	got, err := lib.ExtensionDepsBox.Get(roots[1])
	if err != nil || got == nil {
		t.Fatalf("box after restore: %+v, %v", got, err)
	}
	if data, err := os.ReadFile(got.ArtifactFile); err != nil || string(data) != "PK-b-bytes!" {
		t.Fatalf("restored artifact = %q, %v", data, err)
	}
}

func TestSnapshotRestoreReusesOtherCache(t *testing.T) {
	home, _, fs := cacheTestSetup(t)
	// Recorded path is in Gradle's cache; that file is gone,
	// but the store mirror holds the exact bytes.
	gradleJar := seedGradleJar(t, home, "com.example", "lib", "1.0.0", "PK-mirror")
	storeJar := seedStoreJar(t, home, "com.example", "lib", "1.0.0", "PK-mirror")
	roots := []string{"com.example:lib:1.0.0"}
	cfg := config.NewDefaultConfig()
	cfg.Resolver = "gradle"
	deadProxyEnv(t)

	lib, err := services.NewLibService(fs, services.NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewDiscardingLogger(), lib)
	if err := lib.ExtensionDepsBox.PutAll(map[string]resolver.Artifact{
		roots[0]: {Coordinate: roots[0], Scope: resolver.ScopeCompile, ArtifactFile: gradleJar, Packaging: "jar"},
	}); err != nil {
		t.Fatal(err)
	}
	dc.recordResolutionSnapshot(cfg, nil, roots, false)
	if err := os.Remove(gradleJar); err != nil {
		t.Fatal(err)
	}
	if !dc.applyResolutionSnapshot(cfg, nil, roots, false) {
		t.Fatal("snapshot must reuse the store mirror with no network")
	}
	got, err := lib.ExtensionDepsBox.Get(roots[0])
	if err != nil || got == nil || got.ArtifactFile != storeJar {
		t.Fatalf("box artifact = %+v, %v; want the store mirror %s", got, err, storeJar)
	}
}

func TestCacheCommandTree(t *testing.T) {
	root := newRootCmd()
	for _, path := range [][]string{
		{"cache"}, {"cache", "list"}, {"cache", "clear"},
		{"cache", "deps"}, {"cache", "deps", "remove"}, {"cache", "deps", "prune"},
	} {
		cmd, _, err := root.Find(path)
		if err != nil || cmd == nil || cmd.Name() != path[len(path)-1] {
			t.Fatalf("command %v not found: %v %v", path, cmd, err)
		}
	}
}
