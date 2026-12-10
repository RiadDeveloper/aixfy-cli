package commands

import (
	"encoding/binary"
	"strings"
)

// Constant-pool parsing for .class files, shared by the
// MethodHandle-invoke check below and the Kotlin-reference gate
// (classRefsKotlin). Malformed input returns ok=false: the callers
// treat that as "no match" and let the downstream tool (D8, or the
// gate's fail-loud error) report the real problem, so a parse
// failure can never silently drop a class the build needs — or
// silently pass a broken one.
type classConstantPool struct {
	utf8         map[int]string
	classes      map[int]int // CONSTANT_Class index -> name index
	nameAndTypes map[int]int // CONSTANT_NameAndType index -> name index
	methodrefs   []classMethodref
	// hasInvokeDynamic is set when the pool holds a
	// CONSTANT_InvokeDynamic entry (tag 18): an invokedynamic
	// instruction always references one, so no tag-18 entry
	// means no invokedynamic instruction in the class.
	hasInvokeDynamic bool
	poolEnd          int // byte offset just past the constant pool
}

type classMethodref struct{ classIdx, ntIdx int }

// parseClassConstantPool walks the constant pool of a .class file and
// returns its Utf8 strings, Class entries, NameAndType entries and
// Methodref entries. Only the entry kinds the callers need are
// recorded; every other kind is skipped by length (Long/Double
// occupy two slots, like the JVM spec says).
func parseClassConstantPool(data []byte) (*classConstantPool, bool) {
	if len(data) < 10 || binary.BigEndian.Uint32(data[0:4]) != 0xCAFEBABE {
		return nil, false
	}
	cpCount := int(binary.BigEndian.Uint16(data[8:10]))
	off := 10
	cp := &classConstantPool{
		utf8:         make(map[int]string, cpCount),
		classes:      make(map[int]int, cpCount),
		nameAndTypes: make(map[int]int, cpCount),
	}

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
			return nil, false
		}
		switch tag := data[off]; tag {
		case 1: // Utf8
			off++
			n, ok := u16()
			if !ok || off+n > len(data) {
				return nil, false
			}
			cp.utf8[i] = string(data[off : off+n])
			off += n
		case 7: // Class
			off++
			nameIdx, ok := u16()
			if !ok {
				return nil, false
			}
			cp.classes[i] = nameIdx
		case 12: // NameAndType
			off++
			nameIdx, ok := u16()
			if !ok {
				return nil, false
			}
			if _, ok := u16(); !ok { // descriptor index, not needed
				return nil, false
			}
			cp.nameAndTypes[i] = nameIdx
		case 10: // Methodref
			off++
			classIdx, ok := u16()
			if !ok {
				return nil, false
			}
			ntIdx, ok := u16()
			if !ok {
				return nil, false
			}
			cp.methodrefs = append(cp.methodrefs, classMethodref{classIdx, ntIdx})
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
			if tag == 18 {
				cp.hasInvokeDynamic = true
			}
			off += 5
		case 19, 20: // Module, Package
			off += 3
		default:
			return nil, false
		}
	}
	cp.poolEnd = off
	return cp, true
}

// className returns the internal name (e.g. "java/lang/String") of a
// CONSTANT_Class pool entry, or "" when the entry does not resolve.
func (cp *classConstantPool) className(classIdx int) string {
	nameIdx, ok := cp.classes[classIdx]
	if !ok {
		return ""
	}
	return cp.utf8[nameIdx]
}

// classSuperAndInterfaces returns the internal names (e.g.
// "java/lang/Object") of a .class file's superclass and interfaces,
// or ok=false when the bytes do not parse. A class with no
// superclass (java/lang/Object itself) reports super "".
//
// The parse shares parseClassConstantPool's walk; like the other
// helpers here, malformed input returns false so the caller treats
// it as "no match" — the downstream tool (here ProGuard itself)
// reports the real problem, so a parse failure can never silently
// drop a class the build needs.
func classSuperAndInterfaces(data []byte) (super string, ifaces []string, ok bool) {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return "", nil, false
	}
	off := cp.poolEnd
	u16 := func() (int, bool) {
		if off+2 > len(data) {
			return 0, false
		}
		v := int(binary.BigEndian.Uint16(data[off : off+2]))
		off += 2
		return v, true
	}
	if _, ok := u16(); !ok { // access_flags
		return "", nil, false
	}
	if _, ok := u16(); !ok { // this_class
		return "", nil, false
	}
	superIdx, ok := u16() // super_class (0 = none)
	if !ok {
		return "", nil, false
	}
	super = cp.className(superIdx)
	n, ok := u16() // interfaces_count
	if !ok {
		return "", nil, false
	}
	for i := 0; i < n; i++ {
		idx, ok := u16()
		if !ok {
			return "", nil, false
		}
		ifaces = append(ifaces, cp.className(idx))
	}
	return super, ifaces, true
}

// classMemberNames returns the names of a .class file's fields
// and methods (constructors included, as "<init>"), or ok=false
// when the bytes do not parse. Used by the A6-M2 backstop: a
// member the shrinker removed from a class whose @Metadata still
// names it is a ghost the backstop warns about by name.
func classMemberNames(data []byte) ([]string, bool) {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return nil, false
	}
	off := cp.poolEnd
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
	if _, ok := u16(); !ok { // access_flags
		return nil, false
	}
	if _, ok := u16(); !ok { // this_class
		return nil, false
	}
	if _, ok := u16(); !ok { // super_class
		return nil, false
	}
	n, ok := u16() // interfaces_count
	if !ok {
		return nil, false
	}
	for i := 0; i < n; i++ {
		if _, ok := u16(); !ok {
			return nil, false
		}
	}
	var members []string
	collectMembers := func() bool {
		count, ok := u16()
		if !ok {
			return false
		}
		for i := 0; i < count; i++ {
			if _, ok := u16(); !ok { // access_flags
				return false
			}
			nameIdx, ok := u16()
			if !ok {
				return false
			}
			if _, ok := u16(); !ok { // descriptor_index
				return false
			}
			members = append(members, cp.utf8[nameIdx])
			attrs, ok := u16()
			if !ok {
				return false
			}
			for a := 0; a < attrs; a++ {
				if _, ok := u16(); !ok {
					return false
				}
				length, ok := u32()
				if !ok || off+length > len(data) {
					return false
				}
				off += length
			}
		}
		return true
	}
	if !collectMembers() || !collectMembers() {
		return nil, false
	}
	return members, true
}

// classHasAnnotationDefault reports whether a .class file carries
// at least one AnnotationDefault attribute — i.e. whether its
// constant pool names the attribute at all. A6-M2 backstop:
// ProGuard strips AnnotationDefault from kotlin/Metadata unless
// the rules keep it, and a @Metadata instance omitting an element
// then throws IncompleteAnnotationException when read through
// the annotation proxy. Malformed input returns false.
func classHasAnnotationDefault(data []byte) bool {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return false
	}
	for _, s := range cp.utf8 {
		if s == "AnnotationDefault" {
			return true
		}
	}
	return false
}

func classHasKotlinMetadata(data []byte) bool {
	return classHasAnnotation(data, "Lkotlin/Metadata;")
}

// classHasSerializable reports whether a .class file carries the
// class-level kotlinx.serialization @Serializable annotation
// (A6-L1: the strip exempts exactly these classes from the
// @Metadata drop, so the shrinker rules must protect them too).
func classHasSerializable(data []byte) bool {
	return classHasAnnotation(data, "Lkotlinx/serialization/Serializable;")
}

// classHasAnnotation reports whether a .class file carries a
// class-level RuntimeVisibleAnnotations entry of the given
// descriptor. Only the class-level attribute counts: a class that
// merely references the annotation type in code, or carries it on
// a member, does not count. Malformed input returns false, like
// the other helpers in this file.
func classHasAnnotation(data []byte, descriptor string) bool {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return false
	}
	off := cp.poolEnd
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
	// Access flags, this_class, super_class, interfaces.
	if _, ok := u16(); !ok {
		return false
	}
	if _, ok := u16(); !ok {
		return false
	}
	if _, ok := u16(); !ok {
		return false
	}
	n, ok := u16()
	if !ok {
		return false
	}
	for i := 0; i < n; i++ {
		if _, ok := u16(); !ok {
			return false
		}
	}
	// Skip one member list (fields, then methods): each member is
	// access_flags + name_index + descriptor_index + attributes,
	// each attribute name_index + length + bytes.
	skipMembers := func() bool {
		count, ok := u16()
		if !ok {
			return false
		}
		for i := 0; i < count; i++ {
			for j := 0; j < 3; j++ {
				if _, ok := u16(); !ok {
					return false
				}
			}
			attrs, ok := u16()
			if !ok {
				return false
			}
			for a := 0; a < attrs; a++ {
				if _, ok := u16(); !ok {
					return false
				}
				length, ok := u32()
				if !ok || off+length > len(data) {
					return false
				}
				off += length
			}
		}
		return true
	}
	if !skipMembers() || !skipMembers() {
		return false
	}
	// Class attributes: find RuntimeVisibleAnnotations and check
	// its annotation entries' type indexes.
	attrs, ok := u16()
	if !ok {
		return false
	}
	for a := 0; a < attrs; a++ {
		nameIdx, ok := u16()
		if !ok {
			return false
		}
		length, ok := u32()
		if !ok || off+length > len(data) {
			return false
		}
		body := data[off : off+length]
		off += length
		if cp.utf8[nameIdx] != "RuntimeVisibleAnnotations" {
			continue
		}
		if len(body) < 2 {
			return false
		}
		num := int(binary.BigEndian.Uint16(body[0:2]))
		p := 2
		for i := 0; i < num; i++ {
			if p+2 > len(body) {
				return false
			}
			typeIdx := int(binary.BigEndian.Uint16(body[p : p+2]))
			p += 2
			if cp.utf8[typeIdx] == descriptor {
				return true
			}
			var ok bool
			p, ok = skipAnnotationPairs(body, p)
			if !ok {
				return false
			}
		}
	}
	return false
}

// skipAnnotationPairs skips one annotation's element_value_pairs
// (u2 count, then per pair a u2 name index and one element_value)
// and returns the offset just past them. An element_value starts
// with a tag byte: primitive/String constants and class info take
// one u2, enum constants two, a nested annotation recurses, and an
// array takes a u2 count plus one element_value per element.
func skipAnnotationPairs(body []byte, p int) (int, bool) {
	if p+2 > len(body) {
		return 0, false
	}
	num := int(binary.BigEndian.Uint16(body[p : p+2]))
	p += 2
	for i := 0; i < num; i++ {
		if p+2 > len(body) {
			return 0, false
		}
		p += 2 // element_name_index
		var ok bool
		p, ok = skipElementValue(body, p)
		if !ok {
			return 0, false
		}
	}
	return p, true
}

func skipElementValue(body []byte, p int) (int, bool) {
	if p >= len(body) {
		return 0, false
	}
	switch tag := body[p]; tag {
	case 'B', 'C', 'D', 'F', 'I', 'J', 'S', 'Z', 's', 'c':
		p++
		if p+2 > len(body) {
			return 0, false
		}
		return p + 2, true
	case 'e':
		p++
		if p+4 > len(body) {
			return 0, false
		}
		return p + 4, true
	case '@':
		p++
		if p+2 > len(body) {
			return 0, false
		}
		p += 2 // nested annotation's type index
		return skipAnnotationPairs(body, p)
	case '[':
		p++
		if p+2 > len(body) {
			return 0, false
		}
		num := int(binary.BigEndian.Uint16(body[p : p+2]))
		p += 2
		for i := 0; i < num; i++ {
			var ok bool
			p, ok = skipElementValue(body, p)
			if !ok {
				return 0, false
			}
		}
		return p, true
	default:
		return 0, false
	}
}

// classRefsKotlin reports whether a .class file has a symbolic
// (constant-pool CONSTANT_Class) reference to any kotlin/* class —
// a real type the code loads, calls, or extends. A kotlin name that
// appears only as a Utf8 string (a Kotlin suspend-lambda debug
// signature, a string literal) is NOT a reference: the class runs
// fine without the stdlib, and the merge gate must not fail on it.
// Malformed input returns false, like the MethodHandle check below.
func classRefsKotlin(data []byte) bool {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return false
	}
	for classIdx := range cp.classes {
		if strings.HasPrefix(cp.className(classIdx), "kotlin/") {
			return true
		}
	}
	return false
}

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
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return false
	}
	for _, mr := range cp.methodrefs {
		if cp.className(mr.classIdx) != "java/lang/invoke/MethodHandle" {
			continue
		}
		if name := cp.utf8[cp.nameAndTypes[mr.ntIdx]]; name == "invoke" || name == "invokeExact" {
			return true
		}
	}
	return false
}
