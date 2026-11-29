package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"sort"
	"strings"
	"testing"
)

// DEX parser tests: a minimal dex is built by hand here (header +
// string/type/class-def tables + string data), so the parser is
// verified against the real format, not against itself.

// buildTestDex builds a minimal valid dex defining each class in
// defined (as "Lcom/example/Foo;") and referencing each type in
// referenced without defining it — the parser must list only the
// defined ones.
func buildTestDex(t *testing.T, defined, referenced []string) []byte {
	t.Helper()
	descs := make([]string, 0, len(defined)+len(referenced))
	for _, c := range defined {
		descs = append(descs, "L"+c+";")
	}
	for _, c := range referenced {
		descs = append(descs, "L"+c+";")
	}
	// Dotted names in, slash descriptors out.
	for i, d := range descs {
		out := []byte(d)
		for j, b := range out {
			if b == '.' {
				out[j] = '/'
			}
		}
		descs[i] = string(out)
	}
	nStr := len(descs)
	stringIDsOff := uint32(0x70)
	typeIDsOff := stringIDsOff + uint32(nStr)*4
	classDefsOff := typeIDsOff + uint32(nStr)*4
	dataOff := classDefsOff + uint32(len(defined))*32

	var buf bytes.Buffer
	// String data first (offsets computed up front).
	strOff := make([]uint32, nStr)
	var data bytes.Buffer
	for i, s := range descs {
		strOff[i] = dataOff + uint32(data.Len())
		// uleb128 length is the UTF-16 code-unit count, not the
		// byte length (MUTF-8 encodes each unit in 1-3 bytes).
		// All test names are short: one byte.
		utf16Len := 0
		for _, r := range s {
			if r > 0xFFFF {
				utf16Len += 2
			} else {
				utf16Len++
			}
		}
		data.WriteByte(byte(utf16Len))
		data.WriteString(s)
		data.WriteByte(0)
	}
	fileSize := dataOff + uint32(data.Len())

	header := make([]byte, 0x70)
	copy(header[0:], []byte("dex\n035\x00"))
	binary.LittleEndian.PutUint32(header[8:], 0) // checksum (unchecked here)
	binary.LittleEndian.PutUint32(header[0x20:], fileSize)
	binary.LittleEndian.PutUint32(header[0x24:], 0x70)
	binary.LittleEndian.PutUint32(header[0x28:], 0x12345678)
	binary.LittleEndian.PutUint32(header[0x38:], uint32(nStr))
	binary.LittleEndian.PutUint32(header[0x3C:], stringIDsOff)
	binary.LittleEndian.PutUint32(header[0x40:], uint32(nStr))
	binary.LittleEndian.PutUint32(header[0x44:], typeIDsOff)
	binary.LittleEndian.PutUint32(header[0x60:], uint32(len(defined)))
	binary.LittleEndian.PutUint32(header[0x64:], classDefsOff)
	binary.LittleEndian.PutUint32(header[0x68:], uint32(data.Len()))
	binary.LittleEndian.PutUint32(header[0x6C:], dataOff)
	buf.Write(header)
	for _, off := range strOff {
		var w [4]byte
		binary.LittleEndian.PutUint32(w[:], off)
		buf.Write(w[:])
	}
	for i := range descs {
		var w [4]byte
		binary.LittleEndian.PutUint32(w[:], uint32(i))
		buf.Write(w[:])
	}
	for i := range defined {
		def := make([]byte, 32)
		binary.LittleEndian.PutUint32(def[0:], uint32(i))
		buf.Write(def)
	}
	buf.Write(data.Bytes())
	if uint32(buf.Len()) != fileSize {
		t.Fatalf("built dex is %d bytes, header says %d", buf.Len(), fileSize)
	}
	return buf.Bytes()
}

func TestDexClassNames_ListsDefinedClassesOnly(t *testing.T) {
	dex := buildTestDex(t,
		[]string{"com.example.check.CheckTest", "com.example.check.Helper"},
		[]string{"com.example.check.ReferencedOnly", "java.lang.Object"},
	)
	got, err := dexClassNames(dex)
	if err != nil {
		t.Fatalf("dexClassNames: %v", err)
	}
	if len(got) != 2 || !got["com.example.check.CheckTest"] || !got["com.example.check.Helper"] {
		t.Fatalf("classes = %v, want only the two defined classes", got)
	}
	if got["com.example.check.ReferencedOnly"] || got["java.lang.Object"] {
		t.Fatalf("classes = %v, must not include merely referenced types", got)
	}
}

func TestDexReferencedTypes_ListsDefinedAndReferenced(t *testing.T) {
	dex := buildTestDex(t,
		[]string{"com.example.check.CheckTest"},
		[]string{"com.example.check.ReferencedOnly", "androidx.startup.R$string", "java.lang.Object"},
	)
	got, err := dexReferencedTypes(dex)
	if err != nil {
		t.Fatalf("dexReferencedTypes: %v", err)
	}
	want := []string{"com.example.check.CheckTest", "com.example.check.ReferencedOnly", "androidx.startup.R$string", "java.lang.Object"}
	if len(got) != len(want) {
		t.Fatalf("referenced = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Fatalf("referenced = %v, want %v", got, want)
		}
	}
}

func TestDexReferencedTypes_NonASCIIString(t *testing.T) {
	// A non-ASCII string's MUTF-8 byte length exceeds its
	// uleb128 (UTF-16 unit) length: slicing by the uleb128
	// cuts it mid-character. The parser must scan to the NUL
	// terminator instead.
	dex := buildTestDex(t,
		[]string{"com.example.check.CheckTest"},
		[]string{"com.example.Café", "androidx.startup.R$string"},
	)
	got, err := dexReferencedTypes(dex)
	if err != nil {
		t.Fatalf("dexReferencedTypes: %v", err)
	}
	if !got["com.example.Café"] || !got["androidx.startup.R$string"] {
		t.Fatalf("referenced = %v, want the non-ASCII type and the R type", got)
	}
}

func TestDexReferencedTypes_BadMagicFails(t *testing.T) {
	dex := buildTestDex(t, []string{"com.example.Foo"}, nil)
	dex[0] = 'x'
	if _, err := dexReferencedTypes(dex); err == nil {
		t.Fatal("dexReferencedTypes accepted a bad magic")
	}
}

func TestDexClassNames_BadMagicFails(t *testing.T) {
	dex := buildTestDex(t, []string{"com.example.Foo"}, nil)
	dex[0] = 'x'
	if _, err := dexClassNames(dex); err == nil {
		t.Fatal("dexClassNames accepted a bad magic")
	}
}

func TestDexClassNames_TruncatedFails(t *testing.T) {
	dex := buildTestDex(t, []string{"com.example.Foo"}, nil)
	if _, err := dexClassNames(dex[:len(dex)/2]); err == nil {
		t.Fatal("dexClassNames accepted a truncated dex")
	}
}

func TestDexClassNames_EmptyFails(t *testing.T) {
	if _, err := dexClassNames([]byte{}); err == nil {
		t.Fatal("dexClassNames accepted an empty file")
	}
}

func TestDexJarClassNames_DexAndClassEntries(t *testing.T) {
	dex := buildTestDex(t, []string{"com.example.DexClass"}, nil)
	jar := buildJarBytes(t, map[string][]byte{
		"classes.dex":             dex,
		"com/example/Plain.class": {0xCA, 0xFE, 0xBA, 0xBE},
		"META-INF/MANIFEST.MF":    []byte("Manifest-Version: 1.0\n"),
		"com/example/readme.txt":  []byte("not a class"),
		"classes2.dex":            buildTestDex(t, []string{"com.example.SecondDex"}, nil),
	})
	got, err := dexJarClassNames(jar)
	if err != nil {
		t.Fatalf("dexJarClassNames: %v", err)
	}
	want := []string{"com.example.DexClass", "com.example.Plain", "com.example.SecondDex"}
	if len(got) != len(want) {
		t.Fatalf("classes = %v, want %v", got, want)
	}
	for _, w := range want {
		if !got[w] {
			t.Fatalf("classes = %v, want %v", got, want)
		}
	}
}

func TestDexJarClassNames_CorruptDexFails(t *testing.T) {
	jar := buildJarBytes(t, map[string][]byte{
		"classes.dex": []byte("dex\n035\x00garbage"),
	})
	if _, err := dexJarClassNames(jar); err == nil {
		t.Fatal("dexJarClassNames accepted a corrupt classes.dex")
	}
}

// buildTestDexWithFields builds a minimal dex defining each class
// in defined (with the listed fields, via class_data) and
// referencing each (class, field) pair in referenced (via
// field_ids) — the field parser must list the defined fields
// per class and the referenced fields per class.
func buildTestDexWithFields(t *testing.T, defined map[string][]string, referenced [][2]string) []byte {
	t.Helper()
	// Unique strings: class descriptors, field names, "I".
	strIdx := make(map[string]int)
	var strs []string
	addStr := func(s string) int {
		if i, ok := strIdx[s]; ok {
			return i
		}
		strIdx[s] = len(strs)
		strs = append(strs, s)
		return len(strs) - 1
	}
	slash := func(dotted string) string {
		return "L" + strings.ReplaceAll(dotted, ".", "/") + ";"
	}
	// Field (class, name) pairs: defined fields plus referenced
	// ones, sorted so each class's indices ascend (class_data
	// diffs must increase).
	type fieldPair struct{ class, name string }
	pairSet := make(map[fieldPair]bool)
	var pairs []fieldPair
	addPair := func(class, name string) {
		p := fieldPair{class, name}
		if !pairSet[p] {
			pairSet[p] = true
			pairs = append(pairs, p)
		}
	}
	for class, fields := range defined {
		for _, f := range fields {
			addPair(class, f)
		}
	}
	for _, r := range referenced {
		addPair(r[0], r[1])
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].class != pairs[j].class {
			return pairs[i].class < pairs[j].class
		}
		return pairs[i].name < pairs[j].name
	})
	// Types: defined class descriptors, "I", referenced class
	// descriptors.
	typeIdx := make(map[string]int)
	var types []string
	addType := func(desc string) int {
		if i, ok := typeIdx[desc]; ok {
			return i
		}
		typeIdx[desc] = len(types)
		types = append(types, desc)
		addStr(desc)
		return len(types) - 1
	}
	classes := make([]string, 0, len(defined))
	for class := range defined {
		classes = append(classes, class)
	}
	sort.Strings(classes)
	for _, class := range classes {
		addType(slash(class))
	}
	addType("I")
	for _, r := range referenced {
		addType(slash(r[0]))
	}
	for _, p := range pairs {
		addStr(p.name)
	}
	nStr := len(strs)
	stringIDsOff := uint32(0x70)
	typeIDsOff := stringIDsOff + uint32(nStr)*4
	fieldIDsOff := typeIDsOff + uint32(len(types))*4
	classDefsOff := fieldIDsOff + uint32(len(pairs))*8
	dataOff := classDefsOff + uint32(len(classes))*32

	var buf bytes.Buffer
	strOff := make([]uint32, nStr)
	var data bytes.Buffer
	for i, s := range strs {
		strOff[i] = dataOff + uint32(data.Len())
		utf16Len := 0
		for _, r := range s {
			if r > 0xFFFF {
				utf16Len += 2
			} else {
				utf16Len++
			}
		}
		data.WriteByte(byte(utf16Len))
		data.WriteString(s)
		data.WriteByte(0)
	}
	// class_data blobs, after the string data.
	classDataOff := make([]uint32, len(classes))
	for ci, class := range classes {
		classDataOff[ci] = dataOff + uint32(data.Len())
		fields := append([]string(nil), defined[class]...)
		sort.Strings(fields)
		// static_fields_size, instance, direct, virtual.
		data.WriteByte(byte(len(fields)))
		data.WriteByte(0)
		data.WriteByte(0)
		data.WriteByte(0)
		// Field indices for this class, ascending.
		var idxs []int
		for _, f := range fields {
			for pi, p := range pairs {
				if p.class == class && p.name == f {
					idxs = append(idxs, pi)
					break
				}
			}
		}
		prev := 0
		for ii, idx := range idxs {
			diff := idx
			if ii > 0 {
				diff = idx - prev
			}
			data.WriteByte(byte(diff))
			data.WriteByte(0x19) // public static final
			prev = idx
		}
	}
	fileSize := dataOff + uint32(data.Len())

	header := make([]byte, 0x70)
	copy(header[0:], []byte("dex\n035\x00"))
	binary.LittleEndian.PutUint32(header[8:], 0)
	binary.LittleEndian.PutUint32(header[0x20:], fileSize)
	binary.LittleEndian.PutUint32(header[0x24:], 0x70)
	binary.LittleEndian.PutUint32(header[0x28:], 0x12345678)
	binary.LittleEndian.PutUint32(header[0x38:], uint32(nStr))
	binary.LittleEndian.PutUint32(header[0x3C:], stringIDsOff)
	binary.LittleEndian.PutUint32(header[0x40:], uint32(len(types)))
	binary.LittleEndian.PutUint32(header[0x44:], typeIDsOff)
	binary.LittleEndian.PutUint32(header[0x50:], uint32(len(pairs)))
	binary.LittleEndian.PutUint32(header[0x54:], fieldIDsOff)
	binary.LittleEndian.PutUint32(header[0x60:], uint32(len(classes)))
	binary.LittleEndian.PutUint32(header[0x64:], classDefsOff)
	binary.LittleEndian.PutUint32(header[0x68:], uint32(data.Len()))
	binary.LittleEndian.PutUint32(header[0x6C:], dataOff)
	buf.Write(header)
	for _, off := range strOff {
		var w [4]byte
		binary.LittleEndian.PutUint32(w[:], off)
		buf.Write(w[:])
	}
	for _, desc := range types {
		var w [4]byte
		binary.LittleEndian.PutUint32(w[:], uint32(strIdx[desc]))
		buf.Write(w[:])
	}
	for _, p := range pairs {
		var w [8]byte
		binary.LittleEndian.PutUint16(w[0:], uint16(typeIdx[slash(p.class)]))
		binary.LittleEndian.PutUint16(w[2:], uint16(typeIdx["I"]))
		binary.LittleEndian.PutUint32(w[4:], uint32(strIdx[p.name]))
		buf.Write(w[:])
	}
	for ci, class := range classes {
		def := make([]byte, 32)
		binary.LittleEndian.PutUint32(def[0:], uint32(typeIdx[slash(class)]))
		binary.LittleEndian.PutUint32(def[8:], 0xFFFFFFFF)  // no superclass
		binary.LittleEndian.PutUint32(def[16:], 0xFFFFFFFF) // no source file
		binary.LittleEndian.PutUint32(def[24:], classDataOff[ci])
		buf.Write(def)
	}
	buf.Write(data.Bytes())
	if uint32(buf.Len()) != fileSize {
		t.Fatalf("built dex is %d bytes, header says %d", buf.Len(), fileSize)
	}
	return buf.Bytes()
}

func TestDexFields_ReferencedAndDefined(t *testing.T) {
	dex := buildTestDexWithFields(t,
		map[string][]string{
			"com.example.R$drawable": {"abc_foo", "abc_bar"},
			"com.example.Foo":        {"count"},
		},
		[][2]string{
			{"com.example.R$drawable", "abc_foo"},     // defined + referenced
			{"com.example.R$drawable", "abc_missing"}, // referenced only
			{"com.example.Other", "some_field"},       // referenced, class not defined
		},
	)
	ref, err := dexReferencedFields(dex)
	if err != nil {
		t.Fatalf("dexReferencedFields: %v", err)
	}
	if len(ref["com.example.R$drawable"]) != 3 || !ref["com.example.R$drawable"]["abc_foo"] || !ref["com.example.R$drawable"]["abc_missing"] || !ref["com.example.R$drawable"]["abc_bar"] {
		t.Fatalf("referenced R$drawable = %v, want abc_foo + abc_missing + abc_bar (field_ids holds defined fields too — class_data names them by index)", ref["com.example.R$drawable"])
	}
	if len(ref["com.example.Other"]) != 1 || !ref["com.example.Other"]["some_field"] {
		t.Fatalf("referenced Other = %v, want some_field", ref["com.example.Other"])
	}
	def, err := dexDefinedFields(dex)
	if err != nil {
		t.Fatalf("dexDefinedFields: %v", err)
	}
	if len(def["com.example.R$drawable"]) != 2 || !def["com.example.R$drawable"]["abc_foo"] || !def["com.example.R$drawable"]["abc_bar"] {
		t.Fatalf("defined R$drawable = %v, want abc_foo + abc_bar", def["com.example.R$drawable"])
	}
	if len(def["com.example.Foo"]) != 1 || !def["com.example.Foo"]["count"] {
		t.Fatalf("defined Foo = %v, want count", def["com.example.Foo"])
	}
	// Only the R field read but not defined is missing; the
	// non-R class's field is not an R field.
	missing := missingRFields(def, ref)
	if len(missing) != 1 || missing[0] != "com.example.R$drawable.abc_missing" {
		t.Fatalf("missingRFields = %v, want [com.example.R$drawable.abc_missing]", missing)
	}
}

func TestDexFields_NoFields(t *testing.T) {
	dex := buildTestDex(t, []string{"com.example.Foo"}, nil)
	ref, err := dexReferencedFields(dex)
	if err != nil {
		t.Fatalf("dexReferencedFields: %v", err)
	}
	if len(ref) != 0 {
		t.Fatalf("referenced = %v, want none", ref)
	}
	def, err := dexDefinedFields(dex)
	if err != nil {
		t.Fatalf("dexDefinedFields: %v", err)
	}
	if len(def["com.example.Foo"]) != 0 {
		t.Fatalf("defined Foo = %v, want none", def["com.example.Foo"])
	}
}

// buildJarBytes builds an in-memory jar from path -> content.
func buildJarBytes(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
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
	return buf.Bytes()
}
