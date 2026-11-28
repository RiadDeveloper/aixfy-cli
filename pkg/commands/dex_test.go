package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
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
		// uleb128 length (all test names are short: one byte).
		data.WriteByte(byte(len(s)))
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
