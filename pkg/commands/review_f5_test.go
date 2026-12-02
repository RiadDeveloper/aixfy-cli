package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Batch F5 (review round 2026-11-30): A-R3 (DesignerComponent
// defaults match MIT), A-R4 (stripClassesFromJar preserves zip
// entry metadata + fsync).

// repoRootF5 returns the aixfy-cli-go checkout root (the test
// file lives in pkg/commands, two levels below it).
func repoRootF5(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// --- A-R4: stripClassesFromJar zip round-trip ---

// writeStripMetadataJar writes a jar whose surviving entries
// carry the metadata a plain merge-written jar does not: a
// custom zip Extra block, a Comment, the non-UTF8 flag and a
// fixed timestamp — one DEFLATE entry, one STORED entry — plus
// the entry to be stripped.
func writeStripMetadataJar(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	stamp := time.Date(2021, 5, 4, 3, 2, 0, 0, time.UTC) // even second: zip time has 2 s granularity
	extra := []byte{0x99, 0x99, 0x04, 0x00, 't', 'e', 's', 't'}
	for _, e := range []struct {
		name    string
		method  uint16
		comment string
		hex     string
	}{
		{"test/Keep.class", zip.Deflate, "keep me", splitOther},
		// The Stored entry's name carries a non-UTF-8 byte on
		// purpose: Go's zip writer forces the UTF-8 flag on for
		// valid-UTF-8 names, so only a non-UTF-8 name can prove
		// the NonUTF8 flag survives the strip.
		{"test/Stored\xff.class", zip.Store, "stored too", splitIface},
	} {
		hdr := &zip.FileHeader{
			Name:     e.name,
			Method:   e.method,
			Modified: stamp,
			Extra:    extra,
			Comment:  e.comment,
			NonUTF8:  true,
		}
		hdr.SetMode(0644)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(mustHex(t, e.hex)); err != nil {
			t.Fatal(err)
		}
	}
	// The entry to strip: plain, no metadata.
	w, err := zw.Create("test/Gone.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(mustHex(t, splitGone)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// A-R4: stripping one class must keep every survivor's zip
// metadata — Extra block, Comment, non-UTF8 flag, timestamp,
// compression method — in order.
func TestStripClassesFromJarPreservesZipMetadata(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "prog.jar")
	writeStripMetadataJar(t, jar)
	if err := stripClassesFromJar(jar, map[string]bool{"test/Gone.class": true}); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(jar)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if len(r.File) != 2 {
		t.Fatalf("entries after strip = %d, want 2", len(r.File))
	}
	wantStamp := time.Date(2021, 5, 4, 3, 2, 0, 0, time.UTC)
	want := []struct {
		name    string
		method  uint16
		comment string
		nonUTF8 bool // only observable on the non-UTF-8 name (see above)
	}{
		{"test/Keep.class", zip.Deflate, "keep me", false},
		{"test/Stored\xff.class", zip.Store, "stored too", true},
	}
	for i, w := range want {
		f := r.File[i]
		if f.Name != w.name {
			t.Errorf("entry %d name = %q, want %q", i, f.Name, w.name)
		}
		if f.Method != w.method {
			t.Errorf("%s method = %v, want %v", w.name, f.Method, w.method)
		}
		if f.Comment != w.comment {
			t.Errorf("%s Comment = %q, want %q", w.name, f.Comment, w.comment)
		}
		if w.nonUTF8 && !f.NonUTF8 {
			t.Errorf("%s NonUTF8 = false, want true (flag dropped)", w.name)
		}
		if !f.Modified.Equal(wantStamp) {
			t.Errorf("%s Modified = %v, want %v", w.name, f.Modified, wantStamp)
		}
		// The custom Extra block must survive (Go's writer may
		// add its own fields, so check containment, not exact
		// equality — the block itself must not be dropped).
		if !bytes.Contains(f.Extra, []byte{0x99, 0x99, 0x04, 0x00, 't', 'e', 's', 't'}) {
			t.Errorf("%s Extra = %x, want it to contain the custom block 9999/test", w.name, f.Extra)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(rc); err != nil {
			t.Errorf("%s unreadable after strip: %v", w.name, err)
		}
		rc.Close()
	}
}

// --- R-08: restoreKotlinModuleEntries fsyncs like its sibling ---

// R-08: restoring the snapshotted .kotlin_module entries must
// rewrite the jar (existing entries kept verbatim, modules
// appended, a module an entry already holds never duplicated)
// through the same fsynced temp-file + rename install as
// stripClassesFromJar — the flush itself is not observable from
// the test, so the round-trip through the new code path is the
// proof it runs, same pattern as the A-R4 test above.
func TestRestoreKotlinModuleEntriesRestoresModules(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "art.jar")
	writeTestZip(t, jar, map[string]string{
		"com/example/Keep.class":          "keep",
		"META-INF/existing.kotlin_module": "old",
	})
	modules := map[string][]byte{
		// Already an entry: skipped on copy, appended once
		// from the snapshot — never duplicated.
		"META-INF/existing.kotlin_module": []byte("new"),
		"META-INF/added.kotlin_module":    []byte("added"),
		"com/example/Foo.kotlin_module":   []byte("foo"),
	}
	if err := restoreKotlinModuleEntries(jar, modules); err != nil {
		t.Fatal(err)
	}
	r, err := zip.OpenReader(jar)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make(map[string]string)
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := got[f.Name]; dup {
			t.Fatalf("entry %q appears twice after the restore", f.Name)
		}
		got[f.Name] = string(data)
	}
	want := map[string]string{
		"com/example/Keep.class":          "keep",
		"META-INF/existing.kotlin_module": "new",
		"META-INF/added.kotlin_module":    "added",
		"com/example/Foo.kotlin_module":   "foo",
	}
	if len(got) != len(want) {
		t.Fatalf("entries after restore = %v, want %v", got, want)
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("entry %q = %q, want %q", name, got[name], content)
		}
	}
}

// --- A-R3: DesignerComponent defaults match MIT ---

// annotationDefaults parses the AnnotationDefault attributes of
// an annotation class file: member name -> default value. A
// boolean default comes back as "true"/"false"; an enum default
// as "<type>.<CONST>", e.g.
// "com/google/appinventor/components/common/ComponentCategory.UNINITIALIZED".
// ok=false when the bytes do not parse.
func annotationDefaults(data []byte) (map[string]string, bool) {
	if len(data) < 10 || binary.BigEndian.Uint32(data[0:4]) != 0xCAFEBABE {
		return nil, false
	}
	cpCount := int(binary.BigEndian.Uint16(data[8:10]))
	off := 10
	utf8 := make(map[int]string, cpCount)
	ints := make(map[int]int32, cpCount)
	u16 := func() (int, bool) {
		if off+2 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint16(data[off : off+2]))
		off += 2
		return v, true
	}
	u32 := func() (int, bool) {
		if off+4 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint32(data[off : off+4]))
		off += 4
		return v, true
	}
	for i := 1; i < cpCount; i++ {
		if off >= len(data) {
			return nil, false
		}
		switch tag := data[off]; tag {
		case 1: // Utf8
			off++
			n, ok := u16()
			if !ok || off+n > len(data) {
				return nil, false
			}
			utf8[i] = string(data[off : off+n])
			off += n
		case 3: // Integer
			off++
			if off+4 > len(data) {
				return nil, false
			}
			ints[i] = int32(binary.BigEndian.Uint32(data[off : off+4]))
			off += 4
		case 4: // Float
			off += 5
		case 5, 6: // Long, Double: two slots
			off += 9
			i++
		case 7, 8, 16, 19, 20: // Class, String, MethodType, Module, Package
			off += 3
		case 9, 10, 11, 12, 17, 18: // refs, NameAndType, Dynamic/InvokeDynamic
			off += 5
		case 15: // MethodHandle
			off += 4
		default:
			return nil, false
		}
	}
	// skipAttributes skips one attribute table (count + entries).
	skipAttributes := func() bool {
		n, ok := u16()
		if !ok {
			return false
		}
		for a := 0; a < n; a++ {
			if _, ok := u16(); !ok { // attribute_name_index
				return false
			}
			ln, ok := u32()
			if !ok || off+ln > len(data) {
				return false
			}
			off += ln
		}
		return true
	}
	// access_flags, this_class, super_class
	for k := 0; k < 3; k++ {
		if _, ok := u16(); !ok {
			return nil, false
		}
	}
	n, ok := u16() // interfaces_count
	if !ok || off+2*n > len(data) {
		return nil, false
	}
	off += 2 * n
	n, ok = u16() // fields_count
	if !ok {
		return nil, false
	}
	for i := 0; i < n; i++ {
		if off+6 > len(data) {
			return nil, false
		}
		off += 6 // access_flags, name_index, descriptor_index
		if !skipAttributes() {
			return nil, false
		}
	}
	n, ok = u16() // methods_count
	if !ok {
		return nil, false
	}
	out := make(map[string]string)
	for i := 0; i < n; i++ {
		if off+6 > len(data) {
			return nil, false
		}
		off += 2 // access_flags
		nameIdx, ok := u16()
		if !ok {
			return nil, false
		}
		if _, ok := u16(); !ok { // descriptor_index
			return nil, false
		}
		mName := utf8[nameIdx]
		attrCount, ok := u16()
		if !ok {
			return nil, false
		}
		for a := 0; a < attrCount; a++ {
			attrNameIdx, ok := u16()
			if !ok {
				return nil, false
			}
			attrLen, ok := u32()
			if !ok || off+attrLen > len(data) {
				return nil, false
			}
			attrEnd := off + attrLen
			if utf8[attrNameIdx] == "AnnotationDefault" {
				val, _, ok := parseElementValue(data, &off, utf8, ints)
				if !ok {
					return nil, false
				}
				out[mName] = val
			}
			off = attrEnd
		}
	}
	return out, true
}

// parseElementValue reads one annotation element_value at *off
// (JVM spec §4.7.16.1): tag byte + payload. It returns the
// value as a string — booleans as "true"/"false", enum
// constants as "<type>.<CONST>", strings as the string itself,
// other primitives as their decimal — and ok=false when the
// bytes do not parse. Nested annotations ('@') and arrays ('[')
// are skipped structurally (DesignerComponent has none, but a
// future member must not break the parse).
func parseElementValue(data []byte, off *int, utf8 map[int]string, ints map[int]int32) (string, bool, bool) {
	if *off >= len(data) {
		return "", false, false
	}
	tag := data[*off]
	*off++
	u16 := func() (int, bool) {
		if *off+2 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint16(data[*off : *off+2]))
		*off += 2
		return v, true
	}
	switch tag {
	case 'B', 'C', 'I', 'J', 'S', 'Z': // primitive const: const_value_index
		idx, ok := u16()
		if !ok {
			return "", false, false
		}
		v, ok := ints[idx]
		if !ok {
			return "", false, false
		}
		if tag == 'Z' {
			if v == 0 {
				return "false", true, true
			}
			return "true", true, true
		}
		return strconv.FormatInt(int64(v), 10), true, true
	case 'D', 'F': // float/double const: const_value_index (value unused here)
		if _, ok := u16(); !ok {
			return "", false, false
		}
		return "", false, true
	case 's': // String const
		idx, ok := u16()
		if !ok {
			return "", false, false
		}
		return utf8[idx], true, true
	case 'e': // enum: type_name_index, const_name_index
		typeIdx, ok := u16()
		if !ok {
			return "", false, false
		}
		constIdx, ok := u16()
		if !ok {
			return "", false, false
		}
		typ := strings.TrimSuffix(strings.TrimPrefix(utf8[typeIdx], "L"), ";")
		return typ + "." + utf8[constIdx], true, true
	case 'c': // class: class_info_index
		idx, ok := u16()
		if !ok {
			return "", false, false
		}
		return utf8[idx], true, true
	case '@': // nested annotation: type_index + pairs
		if _, ok := u16(); !ok {
			return "", false, false
		}
		n, ok := u16()
		if !ok {
			return "", false, false
		}
		for i := 0; i < n; i++ {
			if _, ok := u16(); !ok { // element_name_index
				return "", false, false
			}
			if _, _, ok := parseElementValue(data, off, utf8, ints); !ok {
				return "", false, false
			}
		}
		return "", false, true
	case '[': // array: num_values + elements
		n, ok := u16()
		if !ok {
			return "", false, false
		}
		for i := 0; i < n; i++ {
			if _, _, ok := parseElementValue(data, off, utf8, ints); !ok {
				return "", false, false
			}
		}
		return "", false, true
	default:
		return "", false, false
	}
}

// readJarClass reads one .class entry out of a jar file.
func readJarClass(t *testing.T, jarPath, entry string) []byte {
	t.Helper()
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name != entry {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	t.Fatalf("%s: no entry %s", jarPath, entry)
	return nil
}

// A-R3: the processor jar's copy of DesignerComponent (and of
// its short alias Component) must carry MIT's defaults —
// nonVisible false, category UNINITIALIZED — exactly like MIT's
// own copy in runtime/AndroidRuntime.jar. Before this fix the
// copy said nonVisible true / category EXTENSION, so whichever
// copy won a classpath would silently flip every default
// component's nonVisible/category.
func TestDesignerComponentDefaultsMatchMIT(t *testing.T) {
	root := repoRootF5(t)
	entry := "com/google/appinventor/components/annotations/DesignerComponent.class"
	mit, ok := annotationDefaults(readJarClass(t, filepath.Join(root, "runtime", "AndroidRuntime.jar"), entry))
	if !ok {
		t.Fatal("MIT AndroidRuntime.jar DesignerComponent.class did not parse")
	}
	if mit["nonVisible"] != "false" {
		t.Errorf("MIT nonVisible default = %q, want false (fixture sanity: MIT changed?)", mit["nonVisible"])
	}
	if mit["category"] != "com/google/appinventor/components/common/ComponentCategory.UNINITIALIZED" {
		t.Errorf("MIT category default = %q, want ...ComponentCategory.UNINITIALIZED", mit["category"])
	}
	for _, classEntry := range []string{
		entry,
		"com/google/appinventor/components/annotations/Component.class",
	} {
		ours, ok := annotationDefaults(readJarClass(t, filepath.Join(root, "tools", "aixfy-processor.jar"), classEntry))
		if !ok {
			t.Fatalf("aixfy-processor.jar %s did not parse", classEntry)
		}
		if ours["nonVisible"] != mit["nonVisible"] {
			t.Errorf("processor jar %s nonVisible default = %q, want MIT's %q", classEntry, ours["nonVisible"], mit["nonVisible"])
		}
		if ours["category"] != mit["category"] {
			t.Errorf("processor jar %s category default = %q, want MIT's %q", classEntry, ours["category"], mit["category"])
		}
	}
}
