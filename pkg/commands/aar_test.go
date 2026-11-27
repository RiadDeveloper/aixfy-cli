package commands

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// readAarEntry returns the raw bytes of one entry in an AAR zip.
func readAarEntry(t *testing.T, path, name string) []byte {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open AAR %s: %v", path, err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open entry %s: %v", name, err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				t.Fatalf("read entry %s: %v", name, err)
			}
			return data
		}
	}
	t.Fatalf("entry %s not found in %s", name, path)
	return nil
}

const lifeValuesXML = `<?xml version="1.0" encoding="utf-8"?><resources><id name="view_tree_lifecycle_owner"/></resources>`

// TestStripAarFixesShortIds: the optimize path drops classes.jar AND
// converts a bare <id> in values XML to <item type="id">, so the
// shipped AAR cannot break App Inventor's aapt. Values files without
// a bare <id> keep their exact bytes.
func TestStripAarFixesShortIds(t *testing.T) {
	src := makeTestAar(t, map[string]string{
		"classes.jar":            "fake-classes",
		"AndroidManifest.xml":    "<manifest/>",
		"res/values/values.xml":  lifeValuesXML,
		"res/values/strings.xml": `<resources><string name="a">hello</string></resources>`,
	})
	dest := filepath.Join(t.TempDir(), "out.aar")
	if err := stripAar(src, dest); err != nil {
		t.Fatalf("stripAar: %v", err)
	}
	values := string(readAarEntry(t, dest, "res/values/values.xml"))
	if strings.Contains(values, "<id ") || strings.Contains(values, "<id/>") {
		t.Fatalf("bare <id> survived stripAar: %q", values)
	}
	if !strings.Contains(values, `type="id"`) || !strings.Contains(values, `name="view_tree_lifecycle_owner"`) {
		t.Fatalf("short id not converted: %q", values)
	}
	if got := string(readAarEntry(t, dest, "res/values/strings.xml")); got != `<resources><string name="a">hello</string></resources>` {
		t.Fatalf("values file without <id> changed: %q", got)
	}
	r, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatalf("open stripped AAR: %v", err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == "classes.jar" {
			t.Fatalf("classes.jar survived stripAar")
		}
	}
}

// TestFixAarIdsKeepsEveryEntry: the plain-copy path keeps classes.jar
// and every other entry, fixing only the bare <id>.
func TestFixAarIdsKeepsEveryEntry(t *testing.T) {
	src := makeTestAar(t, map[string]string{
		"classes.jar":           "fake-classes",
		"AndroidManifest.xml":   "<manifest/>",
		"res/values/values.xml": lifeValuesXML,
	})
	dest := filepath.Join(t.TempDir(), "out.aar")
	if err := fixAarIds(src, dest); err != nil {
		t.Fatalf("fixAarIds: %v", err)
	}
	if got := readAarEntry(t, dest, "classes.jar"); string(got) != "fake-classes" {
		t.Fatalf("fixAarIds dropped or changed classes.jar: %q", got)
	}
	values := string(readAarEntry(t, dest, "res/values/values.xml"))
	if strings.Contains(values, "<id ") || strings.Contains(values, "<id/>") {
		t.Fatalf("bare <id> survived fixAarIds: %q", values)
	}
	if !strings.Contains(values, `type="id"`) {
		t.Fatalf("short id not converted: %q", values)
	}
}

// TestAarNeedsIdFix: only an AAR with a bare <id> in a values file
// needs the rewrite.
func TestAarNeedsIdFix(t *testing.T) {
	withId := makeTestAar(t, map[string]string{
		"res/values/values.xml": lifeValuesXML,
	})
	need, err := aarNeedsIdFix(withId)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if !need {
		t.Fatalf("AAR with a bare <id> reported as not needing the fix")
	}
	withoutId := makeTestAar(t, map[string]string{
		"res/values/strings.xml": `<resources><string name="a">hello</string></resources>`,
	})
	need, err = aarNeedsIdFix(withoutId)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if need {
		t.Fatalf("AAR without a bare <id> reported as needing the fix")
	}
	alreadyLong := makeTestAar(t, map[string]string{
		"res/values/values.xml": `<resources><item type="id" name="x"/></resources>`,
	})
	need, err = aarNeedsIdFix(alreadyLong)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if need {
		t.Fatalf("AAR with an already-long <item type=\"id\"> reported as needing the fix")
	}

	// <identifier> is not a bare <id> — it must not trigger the
	// rewrite (the old "<id" substring matched it).
	identifier := makeTestAar(t, map[string]string{
		"res/values/values.xml": `<resources><identifier name="x"/></resources>`,
	})
	need, err = aarNeedsIdFix(identifier)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if need {
		t.Fatalf("AAR with only <identifier> reported as needing the fix")
	}

	// A bare <id> inside an XML comment is not an element — it
	// must not trigger the rewrite either.
	commented := makeTestAar(t, map[string]string{
		"res/values/values.xml": "<resources><!-- <id name=\"x\"/> --><string name=\"a\">hi</string></resources>",
	})
	need, err = aarNeedsIdFix(commented)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if need {
		t.Fatalf("AAR with a commented-out <id> reported as needing the fix")
	}

	// A self-closing bare <id/> still needs the fix.
	selfClosing := makeTestAar(t, map[string]string{
		"res/values/values.xml": `<resources><id name="x"/></resources>`,
	})
	need, err = aarNeedsIdFix(selfClosing)
	if err != nil {
		t.Fatalf("aarNeedsIdFix: %v", err)
	}
	if !need {
		t.Fatalf("AAR with a self-closing bare <id/> reported as not needing the fix")
	}
}

// 7th/B-IMP (a): the plain-copy staging path used to read every
// values XML twice — once in aarNeedsIdFix, once in fixAarIds.
// scanAarValues reads them once and hands the bytes to
// fixAarIdsWithValues; the single-pass output must be
// byte-identical to the old two-pass one.
func TestFixAarIdsWithScannedValuesMatchesFixAarIds(t *testing.T) {
	src := makeTestAar(t, map[string]string{
		"classes.jar":            "fake-classes",
		"AndroidManifest.xml":    "<manifest/>",
		"res/values/values.xml":  lifeValuesXML,
		"res/values/strings.xml": `<resources><string name="a">hello</string></resources>`,
	})
	values, need, err := scanAarValues(src)
	if err != nil {
		t.Fatalf("scanAarValues: %v", err)
	}
	if !need {
		t.Fatal("scanAarValues missed the bare <id>")
	}
	if got := string(values["res/values/values.xml"]); got != lifeValuesXML {
		t.Fatalf("scanAarValues returned %q for values.xml, want the file bytes", got)
	}
	if _, ok := values["res/values/strings.xml"]; !ok {
		t.Fatal("scanAarValues did not return every values file")
	}
	twoPass := filepath.Join(t.TempDir(), "twopass.aar")
	if err := fixAarIds(src, twoPass); err != nil {
		t.Fatalf("fixAarIds: %v", err)
	}
	onePass := filepath.Join(t.TempDir(), "onepass.aar")
	if err := fixAarIdsWithValues(src, onePass, values); err != nil {
		t.Fatalf("fixAarIdsWithValues: %v", err)
	}
	a, err := os.ReadFile(twoPass)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(onePass)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("single-pass rewrite differs from two-pass rewrite (%d vs %d bytes)", len(a), len(b))
	}
}

// TestIsValuesXML: only res/values*/**.xml counts.
func TestIsValuesXML(t *testing.T) {
	yes := []string{
		"res/values/values.xml",
		"res/values-v21/values.xml",
		"res/values-night/themes.xml",
		"res/values-en/strings.xml",
	}
	for _, p := range yes {
		if !isValuesXML(p) {
			t.Errorf("isValuesXML(%q) = false, want true", p)
		}
	}
	no := []string{
		"res/layout/main.xml",
		"res/values/strings.txt",
		"res/drawable/icon.xml",
		"AndroidManifest.xml",
		"res/valuesv21/values.xml",
	}
	for _, p := range no {
		if isValuesXML(p) {
			t.Errorf("isValuesXML(%q) = true, want false", p)
		}
	}
}
