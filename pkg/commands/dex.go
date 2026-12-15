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

// dexFieldRef is one entry of the dex field_ids table: the
// class that owns the field and the field's name.
type dexFieldRef struct {
	classDesc string
	name      string
}

// dexTables is the parsed header tables of a dex file: the
// string table, the type descriptors, the class-def class
// indices and class_data offsets, and the field references.
// Only the tables needed to name the defined and the
// referenced classes and fields are read, and every offset
// and size is bounds-checked against the file, so a corrupt
// dex is an error, never a panic.
type dexTables struct {
	strings      []string
	types        []string
	classIdx     []uint32
	classDataOff []uint32
	fieldIDs     []dexFieldRef
}

// dexReadTables parses a dex file's header tables.
func dexReadTables(data []byte) (*dexTables, error) {
	if len(data) < 0x70 {
		return nil, fmt.Errorf("dex file is only %d bytes, shorter than the 112-byte header", len(data))
	}
	if !bytes.HasPrefix(data, []byte("dex\n")) {
		return nil, fmt.Errorf("not a dex file (bad magic %q)", string(data[:8]))
	}
	if binary.LittleEndian.Uint32(data[0x28:]) != 0x12345678 {
		return nil, fmt.Errorf("dex file has an unexpected endian tag \u2014 not a little-endian dex")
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
	fieldIDsSize, err := u32(0x50)
	if err != nil {
		return nil, err
	}
	fieldIDsOff, err := u32(0x54)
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
	if uint64(fieldIDsOff)+uint64(fieldIDsSize)*8 > uint64(len(data)) {
		return nil, fmt.Errorf("dex field_ids table (offset %d, %d entries) runs past the end of the %d-byte file", fieldIDsOff, fieldIDsSize, len(data))
	}

	// string_ids[i] is the file offset of string i's MUTF-8 bytes
	// (uleb128 length, then the bytes, then a NUL). The uleb128
	// counts UTF-16 code units, NOT bytes — MUTF-8 encodes each
	// unit in 1–3 bytes — so the byte length is only known from
	// the NUL terminator (MUTF-8 never holds a raw 0x00 byte:
	// U+0000 is stored as 0xC0 0x80). Slicing by the uleb128
	// value would cut a non-ASCII string mid-character.
	strings := make([]string, stringIDsSize)
	for i := uint32(0); i < stringIDsSize; i++ {
		off := binary.LittleEndian.Uint32(data[stringIDsOff+i*4:])
		if uint64(off) >= uint64(len(data)) {
			return nil, fmt.Errorf("dex string %d starts at offset %d, past the end of the %d-byte file", i, off, len(data))
		}
		_, size := binary.Uvarint(data[off:])
		if size <= 0 {
			return nil, fmt.Errorf("dex string %d has an unreadable length", i)
		}
		start := off + uint32(size)
		if uint64(start) >= uint64(len(data)) {
			return nil, fmt.Errorf("dex string %d starts at offset %d, past the end of the %d-byte file", i, start, len(data))
		}
		end := bytes.IndexByte(data[start:], 0)
		if end < 0 {
			return nil, fmt.Errorf("dex string %d has no NUL terminator", i)
		}
		s, err := decodeMUTF8(data[start : start+uint32(end)])
		if err != nil {
			return nil, fmt.Errorf("dex string %d: %v", i, err)
		}
		strings[i] = s
	}
	// type_ids[i] is the string index of type i's descriptor
	// ("Lcom/example/Foo;").
	types := make([]string, typeIDsSize)
	for i := uint32(0); i < typeIDsSize; i++ {
		strIdx := binary.LittleEndian.Uint32(data[typeIDsOff+i*4:])
		if strIdx >= stringIDsSize {
			return nil, fmt.Errorf("dex type %d names string %d, out of range (%d strings)", i, strIdx, stringIDsSize)
		}
		types[i] = strings[strIdx]
	}
	classIdx := make([]uint32, classDefsSize)
	classDataOff := make([]uint32, classDefsSize)
	for i := uint32(0); i < classDefsSize; i++ {
		// class_def_item is 32 bytes; class_idx is its first word,
		// class_data_off is the word at offset 24.
		idx, err := u32(classDefsOff + i*32)
		if err != nil {
			return nil, err
		}
		if idx >= typeIDsSize {
			return nil, fmt.Errorf("dex class def %d names type %d, out of range (%d types)", i, idx, typeIDsSize)
		}
		classIdx[i] = idx
		off, err := u32(classDefsOff + i*32 + 24)
		if err != nil {
			return nil, err
		}
		classDataOff[i] = off
	}
	// field_ids[i] is 8 bytes: class_idx and type_idx (u16
	// each) and name_idx (u32). The table lists every field
	// the code references, by class and name.
	fieldIDs := make([]dexFieldRef, fieldIDsSize)
	for i := uint32(0); i < fieldIDsSize; i++ {
		base := fieldIDsOff + i*8
		classIdx := uint32(binary.LittleEndian.Uint16(data[base:]))
		if classIdx >= typeIDsSize {
			return nil, fmt.Errorf("dex field %d names type %d, out of range (%d types)", i, classIdx, typeIDsSize)
		}
		nameIdx := binary.LittleEndian.Uint32(data[base+4:])
		if nameIdx >= stringIDsSize {
			return nil, fmt.Errorf("dex field %d names string %d, out of range (%d strings)", i, nameIdx, stringIDsSize)
		}
		fieldIDs[i] = dexFieldRef{classDesc: types[classIdx], name: strings[nameIdx]}
	}
	return &dexTables{strings: strings, types: types, classIdx: classIdx, classDataOff: classDataOff, fieldIDs: fieldIDs}, nil
}

// dexClassNames lists the classes a .dex file defines, as
// fully-qualified names (com.example.Foo).
func dexClassNames(data []byte) (map[string]bool, error) {
	t, err := dexReadTables(data)
	if err != nil {
		return nil, err
	}
	classes := make(map[string]bool)
	for _, idx := range t.classIdx {
		if name, ok := dexDescriptorToClass(t.types[idx]); ok {
			classes[name] = true
		}
	}
	return classes, nil
}

// dexReferencedTypes lists every class type a .dex file's code
// references, as fully-qualified names \u2014 defined classes
// plus types only named by the code (a field, method or
// superclass reference to a class the dex does not define). A
// referenced R class (com.example.R$drawable) that no dex
// defines is a broken APK: the code reads resources through it
// and the app dies with NoClassDefFoundError on the first read,
// before any activity draws. Arrays and primitives are not
// classes and are skipped, like dexClassNames skips them.
func dexReferencedTypes(data []byte) (map[string]bool, error) {
	t, err := dexReadTables(data)
	if err != nil {
		return nil, err
	}
	types := make(map[string]bool)
	for _, desc := range t.types {
		if name, ok := dexDescriptorToClass(desc); ok {
			types[name] = true
		}
	}
	return types, nil
}

// dexReadUleb reads one uleb128 at pos, bounds-checked.
func dexReadUleb(data []byte, pos uint32) (uint64, uint32, error) {
	var result uint64
	var shift uint
	p := pos
	for {
		if uint64(p) >= uint64(len(data)) {
			return 0, 0, fmt.Errorf("dex uleb128 at offset %d runs past the end of the %d-byte file", pos, len(data))
		}
		b := data[p]
		p++
		result |= uint64(b&0x7F) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
		if shift >= 64 {
			return 0, 0, fmt.Errorf("dex uleb128 at offset %d is too long", pos)
		}
	}
	return result, p, nil
}

// dexReferencedFields lists every field the dex code
// references, as class -> field names, from the field_ids
// table (which holds exactly the fields the code names, by
// class and name). An R field read by the code but defined
// by no dex class is a broken APK: the read throws
// NoSuchFieldError at runtime, the same crash class as a
// missing R class, one step later.
func dexReferencedFields(data []byte) (map[string]map[string]bool, error) {
	t, err := dexReadTables(data)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]map[string]bool)
	for _, f := range t.fieldIDs {
		name, ok := dexDescriptorToClass(f.classDesc)
		if !ok {
			continue
		}
		if fields[name] == nil {
			fields[name] = make(map[string]bool)
		}
		fields[name][f.name] = true
	}
	return fields, nil
}

// dexDefinedFields lists every field each dex class defines,
// as class -> field names, from the class_data items (static
// fields then instance fields; the field_idx_diff values
// accumulate within each section, starting at 0).
func dexDefinedFields(data []byte) (map[string]map[string]bool, error) {
	t, err := dexReadTables(data)
	if err != nil {
		return nil, err
	}
	fields := make(map[string]map[string]bool)
	for i, idx := range t.classIdx {
		name, ok := dexDescriptorToClass(t.types[idx])
		if !ok {
			continue
		}
		defined := make(map[string]bool)
		fields[name] = defined
		off := t.classDataOff[i]
		if off == 0 {
			continue
		}
		if uint64(off) >= uint64(len(data)) {
			return nil, fmt.Errorf("dex class %s has class_data at offset %d, past the end of the %d-byte file", name, off, len(data))
		}
		pos := off
		var counts [4]uint64
		for c := range counts {
			v, next, err := dexReadUleb(data, pos)
			if err != nil {
				return nil, fmt.Errorf("dex class %s: %v", name, err)
			}
			counts[c] = v
			pos = next
		}
		// Encoded fields: field_idx_diff + access_flags each.
		// The diffs accumulate per section (static, then
		// instance), each starting at 0.
		for _, count := range []uint64{counts[0], counts[1]} {
			var fieldIdx uint64
			for f := uint64(0); f < count; f++ {
				diff, next, err := dexReadUleb(data, pos)
				if err != nil {
					return nil, fmt.Errorf("dex class %s: %v", name, err)
				}
				pos = next
				fieldIdx += diff
				// access_flags, not needed here.
				if _, next, err := dexReadUleb(data, pos); err != nil {
					return nil, fmt.Errorf("dex class %s: %v", name, err)
				} else {
					pos = next
				}
				if fieldIdx >= uint64(len(t.fieldIDs)) {
					return nil, fmt.Errorf("dex class %s defines field %d, out of range (%d fields)", name, fieldIdx, len(t.fieldIDs))
				}
				defined[t.fieldIDs[fieldIdx].name] = true
			}
		}
	}
	return fields, nil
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
	return dexJarClassNamesFromReader(z)
}

// dexJarClassNamesFromReader is dexJarClassNames over an opened
// zip: a jar on disk lists through its central directory alone
// (zip.OpenReader) instead of being read whole into memory
// first — the merged jar is megabytes, and only a .dex entry
// ever needs its bytes decompressed.
func dexJarClassNamesFromReader(z *zip.Reader) (map[string]bool, error) {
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
