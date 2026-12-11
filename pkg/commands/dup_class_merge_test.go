package commands

import (
	"archive/zip"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// C-1 (review 2026-12-02-late): two dependency jars shipping the same
// class with different bytes used to merge first-wins with no warning
// — the build exited 0 and shipped one implementation while silently
// discarding the other, so a reordered dependency list or a version
// bump could swap which implementation ships. mergeJarEntries now
// warns loudly naming the class and both jars. Identical bytes stay
// silent (the shipped class is byte-identical either way), and a
// dependency copy of the extension's own class stays silent too: the
// author's code wins, and that is not a two-dependency collision.

func writeDupTestJar(t *testing.T, path string, entries map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func mergeDupTestJar(t *testing.T, bc *BuildCommand, zw *zip.Writer, jarPath string, addedPaths map[string]bool, origins map[string]mergedClassOrigin, cfg *config.Config) {
	t.Helper()
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatalf("open %s: %v", jarPath, err)
	}
	defer zr.Close()
	if err := bc.mergeJarEntries(zw, zr, jarPath, addedPaths, origins, cfg, nil, zip.Deflate, false); err != nil {
		t.Fatalf("mergeJarEntries(%s): %v", jarPath, err)
	}
}

func readDupTestJar(t *testing.T, path string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open merged jar: %v", err)
	}
	defer zr.Close()
	out := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		out[f.Name] = data
	}
	return out
}

func TestMergeJarEntriesWarnsOnDuplicateClassDifferentContent(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "dup-a.jar")
	jarB := filepath.Join(dir, "dup-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"com/example/dup/Dup.class":   []byte("class A body"),
		"com/example/dup/OnlyA.class": []byte("only A"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"com/example/dup/Dup.class":   []byte("class B body"),
		"com/example/dup/OnlyB.class": []byte("only B"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeDupTestJar(t, bc, zw, jarA, addedPaths, origins, cfg)
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"com/example/dup/Dup.class", "dup-a.jar", "dup-b.jar"} {
		if !strings.Contains(out, want) {
			t.Fatalf("duplicate-class warning must name the class and both jars; got:\n%s", out)
		}
	}
	merged := readDupTestJar(t, mergedPath)
	if got := string(merged["com/example/dup/Dup.class"]); got != "class A body" {
		t.Fatalf("merged Dup.class = %q, want the first jar's copy %q", got, "class A body")
	}
	for _, want := range []string{"com/example/dup/OnlyA.class", "com/example/dup/OnlyB.class"} {
		if _, ok := merged[want]; !ok {
			t.Fatalf("merged jar is missing unique class %s", want)
		}
	}
}

func TestMergeJarEntriesSilentOnDuplicateClassIdenticalContent(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "dup-a.jar")
	jarB := filepath.Join(dir, "dup-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"com/example/dup/Dup.class": []byte("same body"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"com/example/dup/Dup.class": []byte("same body"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeDupTestJar(t, bc, zw, jarA, addedPaths, origins, cfg)
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Duplicate class") {
		t.Fatalf("identical duplicate bytes must stay silent; got:\n%s", out)
	}
	merged := readDupTestJar(t, mergedPath)
	if got := string(merged["com/example/dup/Dup.class"]); got != "same body" {
		t.Fatalf("merged Dup.class = %q, want %q", got, "same body")
	}
}

func TestMergeJarEntriesSilentWhenDependencyDuplicatesOwnClass(t *testing.T) {
	dir := t.TempDir()
	jarB := filepath.Join(dir, "dup-b.jar")
	writeDupTestJar(t, jarB, map[string][]byte{
		"com/example/dup/Dup.class": []byte("dependency copy"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	// Step 1 already merged the author's own copy of the class, so
	// addedPaths holds it — but no origin is recorded for own
	// classes, so the dependency copy must stay silent.
	addedPaths := map[string]bool{"com/example/dup/Dup.class": true}
	origins := make(map[string]mergedClassOrigin)
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Duplicate class") {
		t.Fatalf("a dependency copy of the author's own class must stay silent; got:\n%s", out)
	}
}

// A4-L3 (review 2026-12-03): the C-1 byte-compare warning covered
// .class only, so a duplicate .kotlin_module with different bytes
// was silently first-wins. Every tool-built Kotlin module is named
// "main", so any Kotlin dep built with the same default ships the
// same META-INF/main.kotlin_module with different content — and
// the dropped module's top-level declarations vanish from
// kotlin-reflect. The merge now warns naming the module and both
// jars, like a duplicate class. First-wins stays (two module
// files cannot be merged); identical bytes stay silent.

func TestMergeJarEntriesWarnsOnDuplicateKotlinModuleDifferentContent(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "mod-a.jar")
	jarB := filepath.Join(dir, "mod-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("module A bytes"),
		"com/example/a/A.class":       []byte("only A"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("module B bytes"),
		"com/example/b/B.class":       []byte("only B"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	bc.keepKotlin = true
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeDupTestJar(t, bc, zw, jarA, addedPaths, origins, cfg)
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"META-INF/main.kotlin_module", "mod-a.jar", "mod-b.jar"} {
		if !strings.Contains(out, want) {
			t.Fatalf("duplicate-module warning must name the module and both jars; got:\n%s", out)
		}
	}
	merged := readDupTestJar(t, mergedPath)
	if got := string(merged["META-INF/main.kotlin_module"]); got != "module A bytes" {
		t.Fatalf("merged main.kotlin_module = %q, want the first jar's copy %q", got, "module A bytes")
	}
}

func TestMergeJarEntriesSilentOnDuplicateKotlinModuleIdenticalContent(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "mod-a.jar")
	jarB := filepath.Join(dir, "mod-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("same module bytes"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("same module bytes"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	bc.keepKotlin = true
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeDupTestJar(t, bc, zw, jarA, addedPaths, origins, cfg)
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Duplicate Kotlin module") {
		t.Fatalf("identical duplicate module bytes must stay silent; got:\n%s", out)
	}
}

// The extension's own module is the first-wins origin (step 1
// records it), so a dependency shipping a same-named module with
// different bytes warns — unlike a dependency copy of the author's
// own class, which stays silent: the dependency's module is a
// different module sharing the default name "main", not a copy of
// the author's code.
func TestMergeJarEntriesWarnsWhenDependencyDuplicatesOwnKotlinModule(t *testing.T) {
	dir := t.TempDir()
	jarB := filepath.Join(dir, "mod-b.jar")
	writeDupTestJar(t, jarB, map[string][]byte{
		"META-INF/main.kotlin_module": []byte("dependency module bytes"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	bc.keepKotlin = true
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	// Step 1 already merged the author's own module, and recorded
	// it as the origin.
	ownJar := filepath.Join(dir, "sources.jar")
	addedPaths := map[string]bool{"META-INF/main.kotlin_module": true}
	origins := map[string]mergedClassOrigin{
		"META-INF/main.kotlin_module": {jar: ownJar, crc: crc32.ChecksumIEEE([]byte("own module bytes")), size: uint64(len("own module bytes"))},
	}
	out := captureStdout(t, func() {
		mergeDupTestJar(t, bc, zw, jarB, addedPaths, origins, cfg)
	})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"META-INF/main.kotlin_module", "sources.jar", "mod-b.jar"} {
		if !strings.Contains(out, want) {
			t.Fatalf("duplicate-module warning must name the module and both jars; got:\n%s", out)
		}
	}
}

// S13: the Store (willShrink) path raw-copies entries instead of
// inflating them. The duplicate warning must still fire on
// different bytes — compared from the central directory, with no
// decompression — and the merged jar must read back byte-identical
// content. The source entries here are Deflate (as real dependency
// jars are), so the raw copy also proves a deflated copy round-trips
// through CreateRaw.
func TestMergeJarEntriesStorePathRawCopiesAndStillWarnsOnDuplicate(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "dup-a.jar")
	jarB := filepath.Join(dir, "dup-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"com/example/dup/Dup.class":   []byte("class A body"),
		"com/example/dup/OnlyA.class": []byte("only A"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"com/example/dup/Dup.class":   []byte("class B body"),
		"com/example/dup/OnlyB.class": []byte("only B"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeStore := func(jarPath string) {
		t.Helper()
		zr, err := zip.OpenReader(jarPath)
		if err != nil {
			t.Fatalf("open %s: %v", jarPath, err)
		}
		defer zr.Close()
		if err := bc.mergeJarEntries(zw, zr, jarPath, addedPaths, origins, cfg, nil, zip.Store, true); err != nil {
			t.Fatalf("mergeJarEntries(%s): %v", jarPath, err)
		}
	}
	mergeStore(jarA)
	out := captureStdout(t, func() { mergeStore(jarB) })
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"com/example/dup/Dup.class", "dup-a.jar", "dup-b.jar"} {
		if !strings.Contains(out, want) {
			t.Fatalf("duplicate-class warning must name the class and both jars on the Store path; got:\n%s", out)
		}
	}
	merged := readDupTestJar(t, mergedPath)
	if got := string(merged["com/example/dup/Dup.class"]); got != "class A body" {
		t.Fatalf("merged Dup.class = %q, want the first jar's copy %q", got, "class A body")
	}
	for _, want := range []string{"com/example/dup/OnlyA.class", "com/example/dup/OnlyB.class"} {
		if _, ok := merged[want]; !ok {
			t.Fatalf("merged jar is missing unique class %s", want)
		}
	}
}

// S13: identical bytes stay silent on the Store path too — the
// (CRC32, size) signature matches, so no warning fires.
func TestMergeJarEntriesStorePathSilentOnDuplicateClassIdenticalContent(t *testing.T) {
	dir := t.TempDir()
	jarA := filepath.Join(dir, "dup-a.jar")
	jarB := filepath.Join(dir, "dup-b.jar")
	writeDupTestJar(t, jarA, map[string][]byte{
		"com/example/dup/Dup.class": []byte("same body"),
	})
	writeDupTestJar(t, jarB, map[string][]byte{
		"com/example/dup/Dup.class": []byte("same body"),
	})
	cfg := config.NewDefaultConfig()
	cfg.MinSDK = 26
	bc := &BuildCommand{lgr: services.NewLogger()}
	mergedPath := filepath.Join(dir, "merged.jar")
	mf, err := os.Create(mergedPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(mf)
	addedPaths := make(map[string]bool)
	origins := make(map[string]mergedClassOrigin)
	mergeStore := func(jarPath string) {
		t.Helper()
		zr, err := zip.OpenReader(jarPath)
		if err != nil {
			t.Fatalf("open %s: %v", jarPath, err)
		}
		defer zr.Close()
		if err := bc.mergeJarEntries(zw, zr, jarPath, addedPaths, origins, cfg, nil, zip.Store, true); err != nil {
			t.Fatalf("mergeJarEntries(%s): %v", jarPath, err)
		}
	}
	mergeStore(jarA)
	out := captureStdout(t, func() { mergeStore(jarB) })
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := mf.Close(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Duplicate class") {
		t.Fatalf("identical duplicate bytes must stay silent on the Store path; got:\n%s", out)
	}
	merged := readDupTestJar(t, mergedPath)
	if got := string(merged["com/example/dup/Dup.class"]); got != "same body" {
		t.Fatalf("merged Dup.class = %q, want %q", got, "same body")
	}
}
