package commands

import (
	"os"
	"path/filepath"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// compileCacheTestTree builds a fake install tree (processor +
// annotations + AixfyC + AixfyXtend jars, all fake bytes — the
// key only hashes them) and a fake project (aixfy.yml, one Java
// source, assets/icon.png, a manifest), returning the
// BuildCommand, the config, the classpath and the sources.
func compileCacheTestTree(t *testing.T) (*BuildCommand, string, *config.Config, []string, compileCacheSources) {
	t.Helper()
	install := t.TempDir()
	project := t.TempDir()
	t.Setenv("AIXFY_HOME", install)
	write := func(base, rel, content string) string {
		p := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}
	write(install, "tools/aixfy-processor.jar", "fake processor")
	write(install, "runtime/annotations.jar", "fake annotations")
	write(install, "compilers/kotlin-compiler/kotlin-compiler-"+services.KotlinEngineVersion+".jar", "fake aixfyc")
	for _, name := range services.KotlinEngineJarNames() {
		write(install, "compilers/kotlin-compiler/engine/"+name, "fake engine "+name)
	}
	write(install, "compilers/xtend-compiler/aixfy-xtend-compiler-"+services.XtendVersion+".jar", "fake aixfyxtend")
	write(install, "compilers/xtend-compiler/"+services.XtendEngineJarName, "fake xtend engine")
	write(project, "aixfy.yml", "version: 1.0\nmin_sdk: 21\n")
	javaSrc := write(project, "src/com/example/Foo.java", "package com.example; class Foo {}")
	write(project, "src/AndroidManifest.xml", "<manifest/>")
	write(project, "assets/icon.png", "fake icon")
	libA := write(install, "libs/a.jar", "fake lib a")
	libB := write(install, "libs/b.jar", "fake lib b")

	fs, err := services.NewFileService(project, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), lib: lib}
	cfg := &config.Config{MinSDK: 21}
	srcs := compileCacheSources{java: []string{javaSrc}}
	return bc, project, cfg, []string{libA, libB}, srcs
}

func compileCacheTestKey(t *testing.T, bc *BuildCommand, cfg *config.Config, cp []string, srcs compileCacheSources) string {
	t.Helper()
	key, err := bc.computeCompileCacheKey(cfg, cp, srcs, bc.keepKotlin)
	if err != nil {
		t.Fatalf("computeCompileCacheKey: %v", err)
	}
	if len(key) != 64 {
		t.Fatalf("key = %q, want 64 hex chars", key)
	}
	return key
}

// TestCompileCacheKeyChangesWithEachInput: every key component
// must move the key — a component that does not is a stale-hit
// hole (the build would restore classes compiled from
// different inputs).
func TestCompileCacheKeyChangesWithEachInput(t *testing.T) {
	bc, project, cfg, cp, srcs := compileCacheTestTree(t)
	base := compileCacheTestKey(t, bc, cfg, cp, srcs)
	if again := compileCacheTestKey(t, bc, cfg, cp, srcs); again != base {
		t.Fatalf("same inputs produced different keys: %s vs %s", base, again)
	}

	rewrite := func(path, content string) {
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", path, err)
		}
	}
	javaSrc := srcs.java[0]
	origSrc, _ := os.ReadFile(javaSrc)

	cases := []struct {
		name   string
		mutate func()
		reset  func()
		key    func() string
	}{
		{"source bytes", func() { rewrite(javaSrc, "package com.example; class Foo { int x; }") },
			func() { rewrite(javaSrc, string(origSrc)) },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"classpath jar bytes", func() { rewrite(cp[1], "fake lib b v2") },
			func() { rewrite(cp[1], "fake lib b") },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"classpath order", func() {}, func() {},
			func() string { return compileCacheTestKey(t, bc, cfg, []string{cp[1], cp[0]}, srcs) }},
		{"debug flag", func() { bc.debugBuild = true },
			func() { bc.debugBuild = false },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"minSdk", func() { cfg.MinSDK = 24 },
			func() { cfg.MinSDK = 21 },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"config file", func() { rewrite(filepath.Join(project, "aixfy.yml"), "version: 2.0\nmin_sdk: 21\n") },
			func() { rewrite(filepath.Join(project, "aixfy.yml"), "version: 1.0\nmin_sdk: 21\n") },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"icon asset", func() { rewrite(filepath.Join(project, "assets", "icon.png"), "fake icon v2") },
			func() { rewrite(filepath.Join(project, "assets", "icon.png"), "fake icon") },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
		{"src manifest", func() {
			rewrite(filepath.Join(project, "src", "AndroidManifest.xml"), "<manifest><uses-permission/></manifest>")
		},
			func() { rewrite(filepath.Join(project, "src", "AndroidManifest.xml"), "<manifest/>") },
			func() string { return compileCacheTestKey(t, bc, cfg, cp, srcs) }},
	}
	for _, tc := range cases {
		tc.mutate()
		if key := tc.key(); key == base {
			t.Fatalf("key did not change with %s", tc.name)
		}
		tc.reset()
		if key := compileCacheTestKey(t, bc, cfg, cp, srcs); key != base {
			t.Fatalf("key did not return to base after resetting %s (edit-revert must hit)", tc.name)
		}
	}
}

// TestCompileCacheRoundTrip: store a bundle, wipe the outputs,
// and a hit restores them byte-for-byte.
func TestCompileCacheRoundTrip(t *testing.T) {
	bc, _, cfg, cp, srcs := compileCacheTestTree(t)
	key := compileCacheTestKey(t, bc, cfg, cp, srcs)

	if bc.tryCompileCacheHit(key) {
		t.Fatal("hit before store")
	}

	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	classFile := filepath.Join(bc.fs.BuildClassesDir(), "com", "example", "Foo.class")
	stubFile := filepath.Join(bc.fs.BuildKaptDir(), "stubs", "com", "example", "Foo.java")
	genFile := filepath.Join(bc.fs.BuildGenXtendDir(), "com", "example", "Bar.java")
	iconFile := filepath.Join(bc.fs.BuildRawDir(), "aiwebres", "icon.png")
	write(classFile, "fake class bytes")
	write(stubFile, "fake stub")
	write(genFile, "fake generated")
	write(iconFile, "fake icon")
	write(filepath.Join(bc.fs.BuildRawDir(), "components.json"), `[{"type":"com.example.Foo"}]`)
	write(filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json"), `[{"type":"com.example.Foo"}]`)

	bc.storeCompileCacheResult(key, []string{"warning: something"})

	// Wipe every output the way compile() does, then hit.
	for _, dir := range []string{bc.fs.BuildClassesDir(), bc.fs.BuildKaptDir(), bc.fs.BuildGenAidlDir(), bc.fs.BuildGenXtendDir(), filepath.Join(bc.fs.BuildRawDir(), "aiwebres")} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	os.Remove(filepath.Join(bc.fs.BuildRawDir(), "components.json"))
	os.Remove(filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json"))

	if !bc.tryCompileCacheHit(key) {
		t.Fatal("miss after store")
	}
	for path, want := range map[string]string{
		classFile: "fake class bytes",
		stubFile:  "fake stub",
		genFile:   "fake generated",
		iconFile:  "fake icon",
		filepath.Join(bc.fs.BuildRawDir(), "components.json"):                     `[{"type":"com.example.Foo"}]`,
		filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json"): `[{"type":"com.example.Foo"}]`,
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("restored %s: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("restored %s = %q, want %q", path, got, want)
		}
	}
}

// TestCompileCacheCorruptEntryIsMiss: a tampered zip or
// metadata is a miss, never a hit and never an error.
func TestCompileCacheCorruptEntryIsMiss(t *testing.T) {
	bc, _, cfg, cp, srcs := compileCacheTestTree(t)
	key := compileCacheTestKey(t, bc, cfg, cp, srcs)

	write := func(path, content string) {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(bc.fs.BuildClassesDir(), "Foo.class"), "fake class")
	write(filepath.Join(bc.fs.BuildRawDir(), "components.json"), "[]")
	write(filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json"), "[]")
	bc.storeCompileCacheResult(key, nil)

	// Entries live in the shared cache AND the project mirror
	// (phaseCacheDirs): tamper every copy.
	for _, d := range phaseCacheDirs(bc.fs, compileCacheDir(bc.fs)) {
		zipPath, _ := compileCacheFilePaths(d, key)
		if err := os.WriteFile(zipPath, []byte("tampered"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if bc.tryCompileCacheHit(key) {
		t.Fatal("tampered zip reported as hit")
	}
	// Restore the zip, corrupt the metadata instead.
	bc.storeCompileCacheResult(key, nil)
	for _, d := range phaseCacheDirs(bc.fs, compileCacheDir(bc.fs)) {
		_, metaPath := compileCacheFilePaths(d, key)
		if err := os.WriteFile(metaPath, []byte("{not json"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if bc.tryCompileCacheHit(key) {
		t.Fatal("corrupt metadata reported as hit")
	}
}

// TestCompileCachePruneLRU: pruning keeps the cap and drops
// the least-recently-accessed entries, never the kept key.
func TestCompileCachePruneLRU(t *testing.T) {
	dir := t.TempDir()
	keys := make([]string, 0, maxCompileCacheEntries+5)
	for i := 0; i < maxCompileCacheEntries+5; i++ {
		k := string(rune('a'+i%26)) + string(rune('0'+i/26)) + "-entry"
		keys = append(keys, k)
		meta := &compileCacheEntry{CreatedUnix: int64(1000 + i), AccessedUnix: int64(1000 + i)}
		if err := storeCompileCacheEntry(dir, k, []byte("zip-"+k), meta); err != nil {
			t.Fatal(err)
		}
	}
	metas, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(metas) > maxCompileCacheEntries {
		t.Fatalf("prune left %d entries, cap is %d", len(metas), maxCompileCacheEntries)
	}
	// The oldest entries are gone; the newest survive.
	if _, err := os.Stat(filepath.Join(dir, keys[0]+".json")); !os.IsNotExist(err) {
		t.Fatal("oldest entry was not pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, keys[len(keys)-1]+".json")); err != nil {
		t.Fatal("newest entry was pruned")
	}
}
