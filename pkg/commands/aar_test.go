package commands

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aixfy/pkg/utils"
)

// makeTestAar writes a minimal AAR zip with the entries a real AAR
// carries, and returns its path.
func makeTestAar(t *testing.T, entries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "test.aar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test AAR: %v", err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test AAR: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test AAR file: %v", err)
	}
	return path
}

func TestStripAarDropsClassesAndBuildFiles(t *testing.T) {
	src := makeTestAar(t, map[string]string{
		"classes.jar":               "fake-classes",
		"inspector.jar":             "fake-inspector",
		"lint.jar":                  "fake-lint",
		"third_party_licenses.txt":  "fake-licenses",
		"third_party_licenses.json": "{}",
		"AndroidManifest.xml":       "<manifest/>",
		"R.txt":                     "int id foo 0x7f010000",
		"public.txt":                "",
		"proguard.txt":              "-keep class Foo { *; }",
		"res/values/strings.xml":    "<resources/>",
		"META-INF/com/android/build/gradle/aar-metadata.properties": "aarFormatVersion=1.0",
	})
	dest := filepath.Join(t.TempDir(), "out.aar")
	if err := stripAar(src, dest); err != nil {
		t.Fatalf("stripAar: %v", err)
	}
	r, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open stripped AAR: %v", err)
	}
	defer r.Close()
	kept := map[string]bool{}
	for _, f := range r.File {
		kept[f.Name] = true
	}
	for _, dropped := range []string{"classes.jar", "inspector.jar", "lint.jar",
		"third_party_licenses.txt", "third_party_licenses.json"} {
		if kept[dropped] {
			t.Errorf("stripped AAR still contains %s", dropped)
		}
	}
	for _, want := range []string{"AndroidManifest.xml", "R.txt", "public.txt",
		"proguard.txt", "res/values/strings.xml",
		"META-INF/com/android/build/gradle/aar-metadata.properties"} {
		if !kept[want] {
			t.Errorf("stripped AAR lost %s", want)
		}
	}
}

// TestStripAarPreservesModes: entry Unix modes survive stripping
// (executable stays executable), but setuid/setgid/sticky bits do not.
func TestStripAarPreservesModes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.aar")
	f, err := os.Create(src)
	if err != nil {
		t.Fatalf("create AAR: %v", err)
	}
	zw := zip.NewWriter(f)
	hdr := &zip.FileHeader{Name: "res/raw/run.sh", Method: zip.Store}
	hdr.SetMode(os.ModeSetuid | 0o755) // setuid + rwxr-xr-x
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatalf("create entry: %v", err)
	}
	if _, err := w.Write([]byte("#!/bin/sh\n")); err != nil {
		t.Fatalf("write entry: %v", err)
	}
	hdr2 := &zip.FileHeader{Name: "AndroidManifest.xml", Method: zip.Store}
	hdr2.SetMode(0o644)
	w, err = zw.CreateHeader(hdr2)
	if err != nil {
		t.Fatalf("create manifest entry: %v", err)
	}
	if _, err := w.Write([]byte("<manifest/>")); err != nil {
		t.Fatalf("write manifest entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close AAR: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close AAR file: %v", err)
	}

	dest := filepath.Join(dir, "out.aar")
	if err := stripAar(src, dest); err != nil {
		t.Fatalf("stripAar: %v", err)
	}
	r, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open stripped AAR: %v", err)
	}
	defer r.Close()
	for _, entry := range r.File {
		if entry.Name == "res/raw/run.sh" {
			if entry.Mode()&os.ModeSetuid != 0 {
				t.Fatalf("setuid bit survived stripAar: %v", entry.Mode())
			}
			if entry.Mode().Perm() != 0o755 {
				t.Fatalf("expected mode 0755, got %v", entry.Mode().Perm())
			}
		}
	}
}

// TestNormalizeJarPreservesCompression: normalizeJar must copy each
// entry's compressed stream verbatim (CreateRaw) instead of
// recompressing it — the upstream Java tools compress with zlib,
// which beats Go's flate by ~1% on class files (recompressing a
// relocated AdMob jar cost 16 KB). The input jar here is built with
// a level-9 deflate stream, which Go's default level-6 recompression
// would change; the output must keep the level-9 bytes exactly,
// with entries sorted and timestamps pinned to ReproducibleTime.
func TestNormalizeJarPreservesCompression(t *testing.T) {
	dir := t.TempDir()
	inPath := filepath.Join(dir, "in.jar")

	// Class-like data where flate level 9 and level 6 differ.
	data := make([]byte, 0, 60000)
	for i := 0; i < 6000; i++ {
		data = append(data, []byte("com/example/Foo;()VLjava/lang/String;")...)
		data = append(data, byte(i%251))
	}
	deflateAt := func(level int) []byte {
		var buf bytes.Buffer
		w, err := flate.NewWriter(&buf, level)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	best := deflateAt(flate.BestCompression)
	def := deflateAt(flate.DefaultCompression)
	if len(best) == len(def) {
		t.Fatal("test data does not distinguish flate levels; pick other data")
	}

	writeJar := func(path string, names []string) {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, name := range names {
			hdr := &zip.FileHeader{
				Name:               name,
				Method:             zip.Deflate,
				CRC32:              crc32.ChecksumIEEE(data),
				CompressedSize64:   uint64(len(best)),
				UncompressedSize64: uint64(len(data)),
			}
			hdr.SetModTime(time.Now())
			w, err := zw.CreateRaw(hdr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write(best); err != nil {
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
	// Deliberately unsorted: b before a.
	writeJar(inPath, []string{"com/example/B.class", "com/example/A.class"})

	out1 := filepath.Join(dir, "out1.jar")
	out2 := filepath.Join(dir, "out2.jar")
	if err := normalizeJar(inPath, out1); err != nil {
		t.Fatalf("normalizeJar: %v", err)
	}
	if err := normalizeJar(inPath, out2); err != nil {
		t.Fatalf("normalizeJar (2nd run): %v", err)
	}
	b1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("normalizeJar is not reproducible across runs")
	}

	zr, err := zip.OpenReader(out1)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(zr.File))
	}
	if zr.File[0].Name != "com/example/A.class" || zr.File[1].Name != "com/example/B.class" {
		t.Fatalf("entries not sorted: %q, %q", zr.File[0].Name, zr.File[1].Name)
	}
	for _, f := range zr.File {
		if !f.Modified.Equal(utils.ReproducibleTime()) {
			t.Fatalf("%s: timestamp not pinned: %v", f.Name, f.Modified)
		}
		if f.CompressedSize64 != uint64(len(best)) {
			t.Fatalf("%s: compressed size %d, want %d (level-9 stream preserved, not recompressed at Go default)", f.Name, f.CompressedSize64, len(best))
		}
		rc, err := f.OpenRaw()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(raw, best) {
			t.Fatalf("%s: raw compressed bytes changed by normalizeJar", f.Name)
		}
	}
}
