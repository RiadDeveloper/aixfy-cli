package commands

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fakeStripRunner is a deterministic stand-in for the ASM
// strip tool: every .class entry gets "-stripped" appended,
// other entries pass through, and the tool's meta-only log
// line is emitted. It records the entry names of every subset
// jar it was asked to strip.
type fakeStripRunner struct {
	calls [][]string
	// descriptor is set when a subset jar's first entry
	// carries a data descriptor (local header flag bit 3),
	// which the real tool's ZipInputStream rejects on STORED
	// entries.
	descriptor bool
}

func (f *fakeStripRunner) run(jarPath string, logFn func(string), extraArgs ...string) error {
	if raw, err := os.ReadFile(jarPath); err == nil && len(raw) >= 8 && raw[6]&0x08 != 0 {
		f.descriptor = true
	}
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return err
	}
	var names []string
	contents := map[string][]byte{}
	for _, file := range zr.File {
		names = append(names, file.Name)
		rc, err := file.Open()
		if err != nil {
			zr.Close()
			return err
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			rc.Close()
			zr.Close()
			return err
		}
		rc.Close()
		data := buf.Bytes()
		if strings.HasSuffix(file.Name, ".class") {
			data = append(append([]byte(nil), data...), []byte("-stripped")...)
		}
		contents[file.Name] = data
	}
	zr.Close()
	sort.Strings(names)
	f.calls = append(f.calls, names)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write(contents[name]); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := os.WriteFile(jarPath, buf.Bytes(), 0644); err != nil {
		return err
	}
	logFn("Dropped kotlin.Metadata from 0 classes: 1 -> 1 bytes")
	return nil
}

func writeStripEntryTestJar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(entries[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func readStripEntryTestJar(t *testing.T, path string) map[string]string {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		out[f.Name] = buf.String()
	}
	return out
}

// TestStripEntryCacheReusesUnchangedClasses: the first strip
// runs the tool over every class; an edit to one class then
// re-strips only that class, reusing the rest from the cache,
// and the assembled jar carries every stripped entry.
func TestStripEntryCacheReusesUnchangedClasses(t *testing.T) {
	bc, dir, _, _, _, _ := r8CacheTestTree(t)
	fake := &fakeStripRunner{}
	bc.stripToolRunner = fake.run
	jar := filepath.Join(dir, "merged.jar")

	writeStripEntryTestJar(t, jar, map[string]string{
		"com/example/A.class":  "class-a",
		"com/example/B.class":  "class-b",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\n",
	})
	lines, ok := bc.tryStripEntryCache(jar)
	if !ok {
		t.Fatal("first per-entry strip failed")
	}
	if len(fake.calls) != 1 || len(fake.calls[0]) != 2 {
		t.Fatalf("first strip subset = %v, want both classes", fake.calls)
	}
	if fake.descriptor {
		t.Fatal("subset jar carries a data descriptor on a STORED entry")
	}
	got := readStripEntryTestJar(t, jar)
	if got["com/example/A.class"] != "class-a-stripped" || got["com/example/B.class"] != "class-b-stripped" {
		t.Fatalf("assembled jar = %v", got)
	}
	// Stored entries must not carry a data descriptor (local
	// header flag bit 3): Java's ZipInputStream rejects those
	// for STORED entries, and R8 reads this jar.
	raw, err := os.ReadFile(jar)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 8 || raw[6]&0x08 != 0 {
		t.Fatal("assembled jar's first entry carries a data descriptor")
	}
	if got["META-INF/MANIFEST.MF"] != "Manifest-Version: 1.0\n" {
		t.Fatalf("non-class entry changed: %q", got["META-INF/MANIFEST.MF"])
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "Dropped kotlin.Metadata from 0 classes:") {
		t.Fatalf("log lines = %v", lines)
	}

	// Edit one class: only it is re-stripped.
	writeStripEntryTestJar(t, jar, map[string]string{
		"com/example/A.class":  "class-a-v2",
		"com/example/B.class":  "class-b",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\n",
	})
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("second per-entry strip failed")
	}
	if len(fake.calls) != 2 || len(fake.calls[1]) != 1 || fake.calls[1][0] != "com/example/A.class" {
		t.Fatalf("edit strip subset = %v, want only the changed class", fake.calls)
	}
	got = readStripEntryTestJar(t, jar)
	if got["com/example/A.class"] != "class-a-v2-stripped" || got["com/example/B.class"] != "class-b-stripped" {
		t.Fatalf("assembled jar after edit = %v", got)
	}

	// No change at all: no tool run.
	writeStripEntryTestJar(t, jar, map[string]string{
		"com/example/A.class":  "class-a-v2",
		"com/example/B.class":  "class-b",
		"META-INF/MANIFEST.MF": "Manifest-Version: 1.0\n",
	})
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("third per-entry strip failed")
	}
	if len(fake.calls) != 2 {
		t.Fatalf("unchanged strip ran the tool again: %v", fake.calls)
	}
}

// TestStripEntryCacheReflectMarker: when the full jar carries
// kotlin-reflect, the subset jar carries the marker entry so
// the tool keeps metadata, and the log line says so.
func TestStripEntryCacheReflectMarker(t *testing.T) {
	bc, dir, _, _, _, _ := r8CacheTestTree(t)
	fake := &fakeStripRunner{}
	bc.stripToolRunner = fake.run
	jar := filepath.Join(dir, "merged.jar")

	writeStripEntryTestJar(t, jar, map[string]string{
		"com/example/A.class":                       "class-a",
		"kotlin/reflect/jvm/internal/Reflect.class": "reflect",
	})
	lines, ok := bc.tryStripEntryCache(jar)
	if !ok {
		t.Fatal("per-entry strip failed")
	}
	foundMarker := false
	for _, name := range fake.calls[0] {
		if name == stripReflectMarker {
			foundMarker = true
		}
	}
	if !foundMarker {
		t.Fatalf("subset jar %v has no reflect marker", fake.calls[0])
	}
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "kotlin.Metadata kept (kotlin-reflect present):") {
		t.Fatalf("log lines = %v", lines)
	}
	got := readStripEntryTestJar(t, jar)
	if _, leaked := got[stripReflectMarker]; leaked {
		t.Fatal("reflect marker leaked into the assembled jar")
	}
}

// TestStripEntryCacheCorruptSegmentRegenerates: a tampered
// segment turns its entries back into misses; the strip
// still succeeds and produces the right bytes.
func TestStripEntryCacheCorruptSegmentRegenerates(t *testing.T) {
	bc, dir, _, _, _, _ := r8CacheTestTree(t)
	fake := &fakeStripRunner{}
	bc.stripToolRunner = fake.run
	jar := filepath.Join(dir, "merged.jar")
	entries := map[string]string{"com/example/A.class": "class-a"}

	writeStripEntryTestJar(t, jar, entries)
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("first strip failed")
	}
	bc.flushStripStores() // the store is deferred; land it before tampering
	segs, err := filepath.Glob(filepath.Join(stripEntryCacheDir(bc.fs), "seg-*.bin"))
	if err != nil || len(segs) != 1 {
		t.Fatalf("segments = %v, err = %v", segs, err)
	}
	if err := os.WriteFile(segs[0], []byte("tampered segment bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	writeStripEntryTestJar(t, jar, entries)
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("strip after segment tamper failed")
	}
	if len(fake.calls) != 2 {
		t.Fatalf("tampered entry was not regenerated: calls = %v", fake.calls)
	}
	if got := readStripEntryTestJar(t, jar); got["com/example/A.class"] != "class-a-stripped" {
		t.Fatalf("assembled jar = %v", got)
	}
}

// TestStripEntryCacheMostlyMissPopulatesFromWholeJar: with
// more than half the classes missing, the tool runs on the
// whole jar once and populates the cache; the next edit then
// strips only its changed class.
func TestStripEntryCacheMostlyMissPopulatesFromWholeJar(t *testing.T) {
	bc, dir, _, _, _, _ := r8CacheTestTree(t)
	fake := &fakeStripRunner{}
	bc.stripToolRunner = fake.run
	jar := filepath.Join(dir, "merged.jar")

	entries := map[string]string{}
	for i := 0; i < 150; i++ {
		entries[filepath.ToSlash(filepath.Join("com/example", string(rune('A'+i%26))+string(rune('0'+i/26))+".class"))] = "class-" + string(rune('A'+i%26)) + string(rune('0'+i/26))
	}
	writeStripEntryTestJar(t, jar, entries)
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("mostly-miss strip failed")
	}
	if len(fake.calls) != 1 || len(fake.calls[0]) != 150 {
		t.Fatalf("mostly-miss tool call = %d entries, want the whole jar (150)", len(fake.calls[0]))
	}
	// One class changes: subset of one.
	for name := range entries {
		entries[name] = "class-v2"
		break
	}
	writeStripEntryTestJar(t, jar, entries)
	if _, ok := bc.tryStripEntryCache(jar); !ok {
		t.Fatal("edit strip after populate failed")
	}
	if len(fake.calls) != 2 || len(fake.calls[1]) != 1 {
		t.Fatalf("edit subset = %v, want one class", fake.calls)
	}
}
