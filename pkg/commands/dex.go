package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
)

// DEX parsing — listing the classes a .dex file defines.
//
// Both aixfy and MIT ship the extension's code in classes.jar as a
// DEX file, not as .class files: MIT's own build dexes the
// extension with dx/d8 (`dexExtension` / `d8Extension` in
// components/build.xml, `--output .../classes.jar`), aixfy does the
// same with D8, and the Companion loads that jar as a dex
// (ReplForm.loadComponents, DexClassLoader). So `aixfy check`
// cannot list classes.jar's classes from .class entries — there
// are none — it has to read the classes out of classes.dex.
//
// The format parsed here is the stable DEX layout (header 0x70
// bytes, then string_ids, type_ids and class_defs tables, all
// little-endian): only the tables needed to name the defined
// classes are read, and every offset and size is bounds-checked
// against the file, so a corrupt dex is an error, never a panic.
// Only class_defs are listed — a type merely referenced by the
// code but defined elsewhere is not loadable from this dex.

// dexClassNames lists the classes a .dex file defines, as
// fully-qualified names (com.example.Foo).
func dexClassNames(data []byte) (map[string]bool, error) {
	if len(data) < 0x70 {
		return nil, fmt.Errorf("dex file is only %d bytes, shorter than the 112-byte header", len(data))
	}
	if !bytes.HasPrefix(data, []byte("dex\n")) {
		return nil, fmt.Errorf("not a dex file (bad magic %q)", string(data[:8]))
	}
	if binary.LittleEndian.Uint32(data[0x28:]) != 0x12345678 {
		return nil, fmt.Errorf("dex file has an unexpected endian tag — not a little-endian dex")
	}
	u32 := func(off uint32) (uint32, error) {
		if uint64(off)+4 > uint64(len(data)) {
			return 0, fmt.Errorf("dex table offset %d is past the end of the %d-byte file", off, len(data))
		}
		return binary.LittleEndian.Uint32(data[off:]), nil
	}
	stringIDsSize, err := u32(0x38)
	if err != nil {
		return nil, err
	}
	stringIDsOff, err := u32(0x3C)
	if err != nil {
		return nil, err
	}
	typeIDsSize, err := u32(0x40)
	if err != nil {
		return nil, err
	}
	typeIDsOff, err := u32(0x44)
	if err != nil {
		return nil, err
	}
	classDefsSize, err := u32(0x60)
	if err != nil {
		return nil, err
	}
	classDefsOff, err := u32(0x64)
	if err != nil {
		return nil, err
	}
	if uint64(stringIDsOff)+uint64(stringIDsSize)*4 > uint64(len(data)) {
		return nil, fmt.Errorf("dex string_ids table (offset %d, %d entries) runs past the end of the %d-byte file", stringIDsOff, stringIDsSize, len(data))
	}
	if uint64(typeIDsOff)+uint64(typeIDsSize)*4 > uint64(len(data)) {
		return nil, fmt.Errorf("dex type_ids table (offset %d, %d entries) runs past the end of the %d-byte file", typeIDsOff, typeIDsSize, len(data))
	}
	if uint64(classDefsOff)+uint64(classDefsSize)*32 > uint64(len(data)) {
		return nil, fmt.Errorf("dex class_defs table (offset %d, %d entries) runs past the end of the %d-byte file", classDefsOff, classDefsSize, len(data))
	}

	// string_ids[i] is the file offset of string i's MUTF-8 bytes
	// (uleb128 length, then the bytes, then a NUL).
	readString := func(idx uint32) (string, error) {
		if idx >= stringIDsSize {
			return "", fmt.Errorf("dex string index %d is out of range (%d strings)", idx, stringIDsSize)
		}
		off := binary.LittleEndian.Uint32(data[stringIDsOff+idx*4:])
		if uint64(off) >= uint64(len(data)) {
			return "", fmt.Errorf("dex string %d starts at offset %d, past the end of the %d-byte file", idx, off, len(data))
		}
		n, size := binary.Uvarint(data[off:])
		if size <= 0 {
			return "", fmt.Errorf("dex string %d has an unreadable length", idx)
		}
		start := off + uint32(size)
		if uint64(start)+n > uint64(len(data)) {
			return "", fmt.Errorf("dex string %d (%d bytes at offset %d) runs past the end of the %d-byte file", idx, n, start, len(data))
		}
		return decodeMUTF8(data[start : start+uint32(n)])
	}
	// type_ids[i] is the string index of type i's descriptor
	// ("Lcom/example/Foo;").
	typeDescriptor := func(idx uint32) (string, error) {
		if idx >= typeIDsSize {
			return "", fmt.Errorf("dex type index %d is out of range (%d types)", idx, typeIDsSize)
		}
		strIdx := binary.LittleEndian.Uint32(data[typeIDsOff+idx*4:])
		return readString(strIdx)
	}

	classes := make(map[string]bool)
	for i := uint32(0); i < classDefsSize; i++ {
		// class_def_item is 32 bytes; class_idx is its first word.
		classIdx, err := u32(classDefsOff + i*32)
		if err != nil {
			return nil, err
		}
		desc, err := typeDescriptor(classIdx)
		if err != nil {
			return nil, err
		}
		if name, ok := dexDescriptorToClass(desc); ok {
			classes[name] = true
		}
	}
	return classes, nil
}

// dexDescriptorToClass turns a dex type descriptor
// ("Lcom/example/Foo;") into a fully-qualified class name
// ("com.example.Foo"). Anything that is not a class descriptor
// (arrays, primitives) is not a class.
func dexDescriptorToClass(desc string) (string, bool) {
	if len(desc) < 3 || desc[0] != 'L' || desc[len(desc)-1] != ';' {
		return "", false
	}
	name := desc[1 : len(desc)-1]
	for i := 0; i < len(name); i++ {
		if name[i] == '/' {
			name = name[:i] + "." + name[i+1:]
		}
	}
	return name, true
}

// decodeMUTF8 decodes Modified UTF-8 as the dex format stores it:
// plain ASCII as-is, U+0000 as the two bytes 0xC0 0x80 (a plain
// NUL byte never appears), and the usual two- and three-byte
// sequences. Surrogate pairs (six bytes for one rune above the
// BMP) decode to the rune; anything malformed is an error.
func decodeMUTF8(b []byte) (string, error) {
	var out []rune
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0:
			return "", fmt.Errorf("dex string holds a raw NUL byte, which MUTF-8 never stores")
		case c < 0x80:
			out = append(out, rune(c))
			i++
		case c == 0xC0 && i+1 < len(b) && b[i+1] == 0x80:
			out = append(out, 0)
			i += 2
		case c >= 0xC0 && c < 0xE0:
			if i+1 >= len(b) {
				return "", fmt.Errorf("dex string ends mid-character")
			}
			out = append(out, rune(c&0x1F)<<6|rune(b[i+1]&0x3F))
			i += 2
		case c >= 0xE0 && c < 0xF0:
			if i+2 >= len(b) {
				return "", fmt.Errorf("dex string ends mid-character")
			}
			out = append(out, rune(c&0x0F)<<12|rune(b[i+1]&0x3F)<<6|rune(b[i+2]&0x3F))
			i += 3
		default:
			return "", fmt.Errorf("dex string holds byte 0x%02x, which MUTF-8 never stores", c)
		}
	}
	return string(out), nil
}

// dexJarClassNames lists every class a jar file's bytes hold: the
// .class entries, plus the classes defined in every .dex entry
// (classes.dex, classes2.dex, ...). A dex jar (what aixfy and MIT
// both ship as classes.jar) lists through its dex files; a plain
// jar lists through its .class files; a jar holding both lists
// both. A corrupt dex entry is an error — silently skipping it
// would let a missing class pass.
func dexJarClassNames(data []byte) (map[string]bool, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	classes := make(map[string]bool)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if name, ok := classNameFromZipEntry(f.Name); ok {
			classes[name] = true
			continue
		}
		if !isDexEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		dex, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		names, err := dexClassNames(dex)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the jar: %v", f.Name, err)
		}
		for name := range names {
			classes[name] = true
		}
	}
	return classes, nil
}

// isDexEntry reports whether a zip entry name is a dex file:
// classes.dex, classes2.dex, ... at any path.
func isDexEntry(name string) bool {
	base := name
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		base = name[i+1:]
	}
	if base == "classes.dex" {
		return true
	}
	if !strings.HasPrefix(base, "classes") || !strings.HasSuffix(base, ".dex") {
		return false
	}
	middle := base[len("classes") : len(base)-len(".dex")]
	if middle == "" {
		return false
	}
	for i := 0; i < len(middle); i++ {
		if middle[i] < '0' || middle[i] > '9' {
			return false
		}
	}
	return true
}
