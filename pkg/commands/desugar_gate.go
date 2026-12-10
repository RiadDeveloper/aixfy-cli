package commands

import (
	"archive/zip"
	"encoding/binary"
	"io"
	"strings"
)

// Desugar gate (next round, item 2): the bundled desugarer only
// rewrites three things — lambdas (invokedynamic), interface
// default methods and interface static methods — yet it runs a
// whole JVM over every sources jar whenever `desugar:` is on and
// min_sdk < 24, even when the jar holds none of them (KtBasic and
// AdMob: zero invokedynamic in their classes). This scan proves
// in-process, from the class bytes, that a jar needs no rewriting,
// so the build can skip the JVM spawn entirely.
//
// The gate is deliberately conservative: anything it cannot prove
// plain means "run the desugarer, as today". A class needs
// desugaring when ANY of these hold:
//
//   - its constant pool holds a CONSTANT_InvokeDynamic entry: an
//     invokedynamic instruction always references one, so no
//     tag-18 entry means no invokedynamic instruction — airtight
//     in both directions, with no bytecode walk needed;
//   - it is an interface with a non-abstract method (a default, a
//     static, or a private interface method — all move to a $-CC
//     companion);
//   - it carries a class attribute the desugarer itself rewrites
//     or refuses: Record / PermittedSubclasses (the desugarer
//     fails loudly on records and sealed classes instead of
//     silently dropping them — the gate must not turn that
//     failure into a silent pass), NestHost / NestMembers (the
//     desugarer drops them when unneeded), or Module;
//   - its bytes do not parse (a malformed class must reach the
//     desugarer, which fails loudly, instead of being skipped
//     past it).
//
// Multi-release variants (META-INF/versions/) are copied through
// untouched by the desugarer, so the scan ignores them too. A jar
// that cannot be read at all needs desugaring as well — the
// desugarer then fails loudly with the real error, exactly as
// it would without the gate.

const (
	accInterfaceDesugar = 0x0200
	accAbstractDesugar  = 0x0400
)

// classNeedsDesugar reports whether one .class file's bytes hold
// anything the bundled desugarer rewrites. Unparseable input
// returns true: the desugarer must see it and fail loudly.
func classNeedsDesugar(data []byte) bool {
	cp, ok := parseClassConstantPool(data)
	if !ok {
		return true
	}
	if cp.hasInvokeDynamic {
		return true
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
	skipAttrs := func() bool {
		n, ok := u16()
		if !ok {
			return false
		}
		for i := 0; i < n; i++ {
			if _, ok := u16(); !ok { // attribute_name_index
				return false
			}
			if off+4 > len(data) {
				return false
			}
			l := int(binary.BigEndian.Uint32(data[off : off+4]))
			off += 4
			if off+l > len(data) {
				return false
			}
			off += l
		}
		return true
	}
	access, ok := u16()
	if !ok {
		return true
	}
	if _, ok := u16(); !ok { // this_class
		return true
	}
	if _, ok := u16(); !ok { // super_class
		return true
	}
	if n, ok := u16(); ok { // interfaces
		for i := 0; i < n; i++ {
			if _, ok := u16(); !ok {
				return true
			}
		}
	} else {
		return true
	}
	if n, ok := u16(); ok { // fields: skip whole
		for i := 0; i < n; i++ {
			if _, ok := u16(); !ok { // access_flags
				return true
			}
			if _, ok := u16(); !ok { // name_index
				return true
			}
			if _, ok := u16(); !ok { // descriptor_index
				return true
			}
			if !skipAttrs() {
				return true
			}
		}
	} else {
		return true
	}
	isInterface := access&accInterfaceDesugar != 0
	methodCount, ok := u16()
	if !ok {
		return true
	}
	for i := 0; i < methodCount; i++ {
		mAccess, ok := u16()
		if !ok {
			return true
		}
		if _, ok := u16(); !ok { // name_index
			return true
		}
		if _, ok := u16(); !ok { // descriptor_index
			return true
		}
		// A concrete method in an interface is a default, a
		// static or a private interface method — all move to
		// the $-CC companion, so the class needs desugaring.
		if isInterface && mAccess&accAbstractDesugar == 0 {
			return true
		}
		if !skipAttrs() {
			return true
		}
	}
	// Class attributes: Record / PermittedSubclasses (refused
	// loudly by the desugarer), NestHost / NestMembers (dropped
	// when unneeded) and Module must all reach the desugarer.
	n, ok := u16()
	if !ok {
		return true
	}
	for i := 0; i < n; i++ {
		nameIdx, ok := u16()
		if !ok {
			return true
		}
		if off+4 > len(data) {
			return true
		}
		l := int(binary.BigEndian.Uint32(data[off : off+4]))
		off += 4
		if off+l > len(data) {
			return true
		}
		switch cp.utf8[nameIdx] {
		case "Record", "PermittedSubclasses", "NestHost", "NestMembers", "Module":
			return true
		}
		off += l
	}
	return false
}

// jarNeedsDesugar reports whether any class in a jar needs the
// bundled desugarer. Multi-release variants and non-class entries
// never need it. Any read or parse problem returns true: the
// desugarer runs, as today, and fails loudly with the real error
// when the jar is genuinely broken.
func jarNeedsDesugar(jarPath string) bool {
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		return true
	}
	defer r.Close()
	for _, f := range r.File {
		if !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		// Multi-release variants are copied through untouched.
		if strings.HasPrefix(f.Name, "META-INF/versions/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return true
		}
		// Bounded read: a hostile jar entry must not expand
		// without limit. Over the cap counts as unreadable.
		data, err := io.ReadAll(io.LimitReader(rc, (64<<20)+1))
		rc.Close()
		if err != nil || len(data) > 64<<20 {
			return true
		}
		if classNeedsDesugar(data) {
			return true
		}
	}
	return false
}
