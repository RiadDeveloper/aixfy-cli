package commands

import "encoding/binary"

// classUsesMethodHandleInvoke reports whether a .class file's constant
// pool contains a Methodref to java/lang/invoke/MethodHandle.invoke
// or .invokeExact — the two polymorphic-signature methods D8 refuses
// to dex below Android O (API 26): "MethodHandle.invoke and
// MethodHandle.invokeExact are only supported starting with Android O
// (--min-api 26)".
//
// The real case is Guava: two classes in the whole guava-jre tree
// (Hashing$Crc32cMethodHandles, ChecksumHashFunction$
// ChecksumMethodHandles) call invokeExact, and Xtend's runtime libs
// pull Guava in — so every Xtend project on a low minSdk trips D8
// even though nothing ever calls those hashing classes. Malformed
// input returns false (keep the class; D8 will then report it
// loudly, as today), so a parse failure can never silently drop a
// class the build needs.
func classUsesMethodHandleInvoke(data []byte) bool {
	if len(data) < 10 || binary.BigEndian.Uint32(data[0:4]) != 0xCAFEBABE {
		return false
	}
	cpCount := int(binary.BigEndian.Uint16(data[8:10]))
	off := 10
	utf8 := make(map[int]string, cpCount)
	classes := make(map[int]int, cpCount)
	nameAndTypes := make(map[int]int, cpCount)
	type methodref struct{ classIdx, ntIdx int }
	var methodrefs []methodref

	u16 := func() (int, bool) {
		if off+2 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint16(data[off : off+2]))
		off += 2
		return v, true
	}

	for i := 1; i < cpCount; i++ {
		if off >= len(data) {
			return false
		}
		switch tag := data[off]; tag {
		case 1: // Utf8
			off++
			n, ok := u16()
			if !ok || off+n > len(data) {
				return false
			}
			utf8[i] = string(data[off : off+n])
			off += n
		case 7: // Class
			off++
			nameIdx, ok := u16()
			if !ok {
				return false
			}
			classes[i] = nameIdx
		case 12: // NameAndType
			off++
			nameIdx, ok := u16()
			if !ok {
				return false
			}
			if _, ok := u16(); !ok { // descriptor index, not needed
				return false
			}
			nameAndTypes[i] = nameIdx
		case 10: // Methodref
			off++
			classIdx, ok := u16()
			if !ok {
				return false
			}
			ntIdx, ok := u16()
			if !ok {
				return false
			}
			methodrefs = append(methodrefs, methodref{classIdx, ntIdx})
		case 9, 11: // Fieldref, InterfaceMethodref
			off += 5
		case 3, 4: // Integer, Float
			off += 5
		case 5, 6: // Long, Double: occupy two slots
			off += 9
			i++
		case 8: // String
			off += 3
		case 15: // MethodHandle
			off += 4
		case 16: // MethodType
			off += 3
		case 17, 18: // Dynamic, InvokeDynamic
			off += 5
		case 19, 20: // Module, Package
			off += 3
		default:
			return false
		}
	}

	for _, mr := range methodrefs {
		if utf8[classes[mr.classIdx]] != "java/lang/invoke/MethodHandle" {
			continue
		}
		if name := utf8[nameAndTypes[mr.ntIdx]]; name == "invoke" || name == "invokeExact" {
			return true
		}
	}
	return false
}
