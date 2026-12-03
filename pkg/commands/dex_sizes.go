package commands

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// DEX per-class code sizes — how much of a dex file each defined
// class accounts for.
//
// A dex file stores no per-class byte size the way a jar stores a
// per-entry size: the classes share one string pool, one type
// table and one code pool. What CAN be attributed to one class is
// its own code: the class_data_item (its fields and methods,
// uleb128-encoded) plus every code_item its methods point at
// (16-byte header + 2 bytes per instruction + 8 bytes per try
// entry). Try-handler lists and debug info are shared/pointed-to
// data and are not counted, so the number is an estimate — a lower
// bound on the class's true footprint, and exact enough to rank
// classes: the class with the most code really is the biggest.
// The shared pools (strings, types, annotations) are not
// attributed to any class; the sum of the per-class sizes is
// therefore smaller than the dex file itself, and that gap is the
// shared data. A class with no class_data (an interface with no
// methods, or a class whose data was stripped) sizes 0.
//
// Only the tables needed to walk class_defs are read, and every
// offset is bounds-checked like dexClassNames does, so a corrupt
// dex is an error, never a panic.

// dexClassCodeSizes returns, for each class a dex file defines,
// an estimate of its code size in bytes (class_data + method
// code items), keyed by fully-qualified class name.
func dexClassCodeSizes(data []byte) (map[string]int64, error) {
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
	readString := func(idx uint32) (string, error) {
		if idx >= stringIDsSize {
			return "", fmt.Errorf("dex string index %d is out of range (%d strings)", idx, stringIDsSize)
		}
		off := binary.LittleEndian.Uint32(data[stringIDsOff+idx*4:])
		if uint64(off) >= uint64(len(data)) {
			return "", fmt.Errorf("dex string %d starts at offset %d, past the end of the %d-byte file", idx, off, len(data))
		}
		// The uleb128 counts UTF-16 code units, NOT bytes —
		// MUTF-8 encodes each unit in 1–3 bytes — so the byte
		// length is only known from the NUL terminator (MUTF-8
		// never holds a raw 0x00 byte: U+0000 is stored as
		// 0xC0 0x80). Slicing by the uleb128 value would cut a
		// non-ASCII string mid-character — the same rule dex.go
		// already follows for its own string table.
		_, size := binary.Uvarint(data[off:])
		if size <= 0 {
			return "", fmt.Errorf("dex string %d has an unreadable length", idx)
		}
		start := off + uint32(size)
		if uint64(start) >= uint64(len(data)) {
			return "", fmt.Errorf("dex string %d starts at offset %d, past the end of the %d-byte file", idx, start, len(data))
		}
		end := bytes.IndexByte(data[start:], 0)
		if end < 0 {
			return "", fmt.Errorf("dex string %d has no NUL terminator", idx)
		}
		return decodeMUTF8(data[start : start+uint32(end)])
	}
	typeDescriptor := func(idx uint32) (string, error) {
		if idx >= typeIDsSize {
			return "", fmt.Errorf("dex type index %d is out of range (%d types)", idx, typeIDsSize)
		}
		strIdx := binary.LittleEndian.Uint32(data[typeIDsOff+idx*4:])
		return readString(strIdx)
	}

	// uleb128 reader over the dex bytes, bounds-checked.
	readUleb := func(pos uint32) (uint64, uint32, error) {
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
	// codeItemSize is the size of the code_item at off: its
	// 16-byte header, its instructions (2 bytes each) and its try
	// entries (8 bytes each). off stays 64-bit until the bounds
	// check: truncating a corrupt code_off to 32 bits first would
	// wrap it to a wrong-but-in-bounds value and report a wrong
	// size instead of an error.
	codeItemSize := func(off uint64) (int64, error) {
		if uint64(off)+16 > uint64(len(data)) {
			return 0, fmt.Errorf("dex code item at offset %d runs past the end of the %d-byte file", off, len(data))
		}
		tries := binary.LittleEndian.Uint16(data[off+6:])
		insns := binary.LittleEndian.Uint32(data[off+12:])
		size := int64(16) + int64(insns)*2 + int64(tries)*8
		if uint64(off)+uint64(size) > uint64(len(data)) {
			return 0, fmt.Errorf("dex code item at offset %d (%d bytes) runs past the end of the %d-byte file", off, size, len(data))
		}
		return size, nil
	}

	sizes := make(map[string]int64)
	for i := uint32(0); i < classDefsSize; i++ {
		defOff := classDefsOff + i*32
		classIdx, err := u32(defOff)
		if err != nil {
			return nil, err
		}
		desc, err := typeDescriptor(classIdx)
		if err != nil {
			return nil, err
		}
		name, ok := dexDescriptorToClass(desc)
		if !ok {
			continue
		}
		classDataOff, err := u32(defOff + 24)
		if err != nil {
			return nil, err
		}
		if classDataOff == 0 {
			sizes[name] = 0
			continue
		}
		if uint64(classDataOff) >= uint64(len(data)) {
			return nil, fmt.Errorf("dex class %s has class_data at offset %d, past the end of the %d-byte file", name, classDataOff, len(data))
		}
		pos := classDataOff
		var counts [4]uint64
		for c := range counts {
			v, next, err := readUleb(pos)
			if err != nil {
				return nil, fmt.Errorf("dex class %s: %v", name, err)
			}
			counts[c] = v
			pos = next
		}
		// Encoded fields: field_idx_diff + access_flags each.
		for f := uint64(0); f < counts[0]+counts[1]; f++ {
			for k := 0; k < 2; k++ {
				_, next, err := readUleb(pos)
				if err != nil {
					return nil, fmt.Errorf("dex class %s: %v", name, err)
				}
				pos = next
			}
		}
		// Encoded methods: method_idx_diff + access_flags +
		// code_off each; a non-zero code_off names a code_item.
		var total int64
		for m := uint64(0); m < counts[2]+counts[3]; m++ {
			for k := 0; k < 2; k++ {
				_, next, err := readUleb(pos)
				if err != nil {
					return nil, fmt.Errorf("dex class %s: %v", name, err)
				}
				pos = next
			}
			codeOff, next, err := readUleb(pos)
			if err != nil {
				return nil, fmt.Errorf("dex class %s: %v", name, err)
			}
			pos = next
			if codeOff == 0 {
				continue
			}
			sz, err := codeItemSize(codeOff)
			if err != nil {
				return nil, fmt.Errorf("dex class %s: %v", name, err)
			}
			total += sz
		}
		// The class_data_item itself: everything read above.
		total += int64(pos - classDataOff)
		sizes[name] = total
	}
	return sizes, nil
}
