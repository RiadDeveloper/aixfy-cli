package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"aixfy/pkg/services"
)

// trimTestClass builds a minimal .class file: constant pool with a
// Class entry for this/super/each interface/each extra ref, plus the
// given extra Utf8 strings (descriptors, dotted names), then
// access/this/super/interfaces. Enough for parseClassConstantPool,
// classSuperAndInterfaces and classReferencedTypes.
func trimTestClass(this, super string, ifaces, extraRefs, extraUtf8 []string) []byte {
	type entry struct {
		tag  byte
		data []byte
	}
	var entries []entry
	utf8Idx := map[string]int{}
	addUtf8 := func(s string) int {
		if idx, ok := utf8Idx[s]; ok {
			return idx
		}
		var b bytes.Buffer
		b.WriteByte(1)
		_ = binary.Write(&b, binary.BigEndian, uint16(len(s)))
		b.WriteString(s)
		entries = append(entries, entry{1, b.Bytes()})
		utf8Idx[s] = len(entries)
		return len(entries)
	}
	classIdx := map[string]int{}
	addClass := func(name string) int {
		if idx, ok := classIdx[name]; ok {
			return idx
		}
		nameIdx := addUtf8(name)
		var b bytes.Buffer
		b.WriteByte(7)
		_ = binary.Write(&b, binary.BigEndian, uint16(nameIdx))
		entries = append(entries, entry{7, b.Bytes()})
		classIdx[name] = len(entries)
		return len(entries)
	}
	thisIdx := addClass(this)
	superIdx := 0
	if super != "" {
		superIdx = addClass(super)
	}
	var ifaceIdx []int
	for _, iface := range ifaces {
		ifaceIdx = append(ifaceIdx, addClass(iface))
	}
	for _, ref := range extraRefs {
		addClass(ref)
	}
	for _, s := range extraUtf8 {
		addUtf8(s)
	}

	var out bytes.Buffer
	_ = binary.Write(&out, binary.BigEndian, uint32(0xCAFEBABE))
	_ = binary.Write(&out, binary.BigEndian, uint16(0))  // minor
	_ = binary.Write(&out, binary.BigEndian, uint16(52)) // major
	_ = binary.Write(&out, binary.BigEndian, uint16(len(entries)+1))
	for _, e := range entries {
		out.Write(e.data)
	}
	_ = binary.Write(&out, binary.BigEndian, uint16(0x0021)) // access
	_ = binary.Write(&out, binary.BigEndian, uint16(thisIdx))
	_ = binary.Write(&out, binary.BigEndian, uint16(superIdx))
	_ = binary.Write(&out, binary.BigEndian, uint16(len(ifaceIdx)))
	for _, idx := range ifaceIdx {
		_ = binary.Write(&out, binary.BigEndian, uint16(idx))
	}
	_ = binary.Write(&out, binary.BigEndian, uint16(0)) // fields
	_ = binary.Write(&out, binary.BigEndian, uint16(0)) // methods
	_ = binary.Write(&out, binary.BigEndian, uint16(0)) // attributes
	return out.Bytes()
}

func trimTestJar(t *testing.T, dir, name string, classes map[string][]byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for class, data := range classes {
		w, err := zw.Create(class + ".class")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

// trimTestTree: program App extends lib/Base (jar A), references
// lib/Helper only through a descriptor Utf8 (jar B) and
// lib/Reflected only through a dotted-name string (jar C).
// lib/Base extends lib/GrandBase (jar D) and implements
// lib/Iface (jar E); lib/GrandBase extends android/Activity
// (android.jar), which extends lib/AndroidBase (jar F) — the
// fixpoint must cross android.jar back into the classpath.
// jar G is referenced by nothing and must be dropped; jar H has no
// classes and must be kept.
func trimTestTree(t *testing.T) (bc *BuildCommand, program, android string, jars []string, want []string) {
	t.Helper()
	dir := t.TempDir()
	cls := func(this, super string, ifaces, refs, utf8 []string) []byte {
		return trimTestClass(this, super, ifaces, refs, utf8)
	}
	program = trimTestJar(t, dir, "program.jar", map[string][]byte{
		"com/example/App": cls("com/example/App", "lib/Base", nil, nil,
			[]string{"(Llib/Helper;)V", "lib.Reflected"}),
	})
	android = trimTestJar(t, dir, "android.jar", map[string][]byte{
		"android/Activity": cls("android/Activity", "lib/AndroidBase", nil, nil, nil),
		"java/lang/Object": cls("java/lang/Object", "", nil, nil, nil),
	})
	jarA := trimTestJar(t, dir, "a.jar", map[string][]byte{
		"lib/Base": cls("lib/Base", "lib/GrandBase", []string{"lib/Iface"}, nil, nil),
	})
	jarB := trimTestJar(t, dir, "b.jar", map[string][]byte{
		"lib/Helper": cls("lib/Helper", "java/lang/Object", nil, nil, nil),
	})
	jarC := trimTestJar(t, dir, "c.jar", map[string][]byte{
		"lib/Reflected": cls("lib/Reflected", "java/lang/Object", nil, nil, nil),
	})
	jarD := trimTestJar(t, dir, "d.jar", map[string][]byte{
		"lib/GrandBase": cls("lib/GrandBase", "android/Activity", nil, nil, nil),
	})
	jarE := trimTestJar(t, dir, "e.jar", map[string][]byte{
		"lib/Iface": cls("lib/Iface", "java/lang/Object", nil, nil, nil),
	})
	jarF := trimTestJar(t, dir, "f.jar", map[string][]byte{
		"lib/AndroidBase": cls("lib/AndroidBase", "java/lang/Object", nil, nil, nil),
	})
	jarG := trimTestJar(t, dir, "g.jar", map[string][]byte{
		"lib/Unused": cls("lib/Unused", "java/lang/Object", nil, nil, nil),
	})
	jarH := trimTestJar(t, dir, "h.jar", map[string][]byte{})
	jars = []string{jarA, jarB, jarC, jarD, jarE, jarF, jarG, jarH}
	want = []string{jarA, jarB, jarC, jarD, jarE, jarF, jarH}
	bc = &BuildCommand{lgr: services.NewLogger()}
	return bc, program, android, jars, want
}

func TestTrimR8ClasspathKeepsReachableJars(t *testing.T) {
	bc, program, android, jars, want := trimTestTree(t)
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("trimmed = %v, want %v", got, want)
	}
}

func TestTrimR8ClasspathRulesSupertypeKeepsJar(t *testing.T) {
	bc, program, android, jars, want := trimTestTree(t)
	// lib/Unused (jar G) is reachable only through the rule's
	// extends clause; -dontwarn naming it must NOT keep it.
	rules := []string{
		"-keep class * extends lib.Unused { *; }",
		"-dontwarn lib.SomethingElse",
	}
	got := bc.trimR8Classpath(program, android, jars, rules)
	wantWithG := append(append([]string{}, want[:len(want)-1]...), jars[6], want[len(want)-1])
	if !reflect.DeepEqual(got, wantWithG) {
		t.Errorf("trimmed = %v, want %v", got, wantWithG)
	}
}

func TestTrimR8ClasspathMissingTypeIsNotAFallback(t *testing.T) {
	// A reference to a type in no jar (LambdaMetafactory-style) is
	// missing from the full classpath too; the trim must still run.
	bc, program, android, jars, want := trimTestTree(t)
	dir := filepath.Dir(program)
	program = trimTestJar(t, dir, "program2.jar", map[string][]byte{
		"com/example/App": trimTestClass("com/example/App", "lib/Base", nil,
			[]string{"java/lang/invoke/LambdaMetafactory"},
			[]string{"(Llib/Helper;)V", "lib.Reflected"}),
	})
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("trimmed = %v, want %v", got, want)
	}
}

func TestTrimR8ClasspathFallsBackOnUnparseableProgram(t *testing.T) {
	bc, _, android, jars, _ := trimTestTree(t)
	dir := t.TempDir()
	program := trimTestJar(t, dir, "program.jar", map[string][]byte{
		"com/example/Broken": []byte("not a class file"),
	})
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, jars) {
		t.Errorf("trimmed = %v, want full classpath %v", got, jars)
	}
}

func TestTrimR8ClasspathFallsBackOnUnparseableLibraryClass(t *testing.T) {
	bc, program, android, jars, _ := trimTestTree(t)
	// Corrupt lib/GrandBase (jar D): reachable through the fixpoint,
	// so its hierarchy is unknown and the whole trim must give up.
	dir := filepath.Dir(program)
	jars[3] = trimTestJar(t, dir, "d-broken.jar", map[string][]byte{
		"lib/GrandBase": []byte("not a class file"),
	})
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, jars) {
		t.Errorf("trimmed = %v, want full classpath %v", got, jars)
	}
}

func TestTrimR8ClasspathFallsBackOnUnlistableJar(t *testing.T) {
	bc, program, android, jars, _ := trimTestTree(t)
	jars = append(jars, filepath.Join(t.TempDir(), "missing.jar"))
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, jars) {
		t.Errorf("trimmed = %v, want full classpath %v", got, jars)
	}
}

func TestTrimR8ClasspathDisabledByEnv(t *testing.T) {
	bc, program, android, jars, _ := trimTestTree(t)
	t.Setenv("AIXFY_R8_CLASSPATH_TRIM", "0")
	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, jars) {
		t.Errorf("trimmed = %v, want full classpath %v", got, jars)
	}
}

func TestClassReferencedTypes(t *testing.T) {
	data := trimTestClass("com/example/App", "lib/Base",
		[]string{"lib/Iface"},
		[]string{"[Llib/ArrayElem;", "lib/Direct"},
		[]string{
			"Ljava/util/List<Lcom/example/Generic;>;",
			"lib/InternalName",
			"com.example.Dotted",
			"just some prose with spaces",
			"1.2.3",
		})
	refs := make(map[string]bool)
	if !classReferencedTypes(data, refs) {
		t.Fatal("classReferencedTypes not ok")
	}
	for _, want := range []string{
		"com/example/App", "lib/Base", "lib/Iface", "lib/ArrayElem",
		"lib/Direct", "java/util/List", "com/example/Generic",
		"lib/InternalName", "com/example/Dotted",
	} {
		if !refs[want] {
			t.Errorf("refs missing %s (got %v)", want, refs)
		}
	}
	if classReferencedTypes([]byte("nope"), refs) {
		t.Error("malformed class reported ok")
	}
}

func TestRulesSupertypeNames(t *testing.T) {
	rules := []string{
		"-keep class * extends com.google.appinventor.components.runtime.AndroidNonvisibleComponent {",
		"-keep class * implements com.google.appinventor.components.common.OptionList {",
		"-keep class com.google.android.ump.** { *; }",
		"-dontwarn kotlin.**",
		"-keep class * extends com.example.** { *; }",
	}
	got := rulesSupertypeNames(rules)
	want := []string{
		"com/google/appinventor/components/runtime/AndroidNonvisibleComponent",
		"com/google/appinventor/components/common/OptionList",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rulesSupertypeNames = %v, want %v", got, want)
	}
}

// TestTrimCacheRoundTripAndKeySensitivity (T7): the trim scan
// result is cached across builds keyed by every scan input. A
// second trim with identical inputs serves the stored list (proved
// by hand-editing the entry to a different valid subset — the
// scan itself would never produce it); changing the rules, the
// jar order, or the merged jar changes the key; a corrupt or
// non-subset entry is a miss, never a wrong list.
func TestTrimCacheRoundTripAndKeySensitivity(t *testing.T) {
	bc, program, android, jars, want := trimTestTree(t)
	home := t.TempDir()
	t.Setenv("AIXFY_HOME", home)
	fs, err := services.NewFileService(home, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	bc.fs = fs

	got := bc.trimR8Classpath(program, android, jars, nil)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("first trim = %v, want %v", got, want)
	}
	key, err := bc.computeTrimCacheKey(program, android, jars, nil)
	if err != nil {
		t.Fatal(err)
	}
	entryPath := filepath.Join(trimCacheDir(fs), key+".json")
	if _, err := os.Stat(entryPath); err != nil {
		t.Fatalf("trim cache entry not stored: %v", err)
	}
	// Hand-edit the entry to a different in-order subset: only a
	// cache hit can return it.
	subset := []string{jars[0], jars[7]}
	storeTrimCacheEntry(fs, key, subset, 3)
	if got := bc.trimR8Classpath(program, android, jars, nil); !reflect.DeepEqual(got, subset) {
		t.Fatalf("second trim = %v, want cached subset %v", got, subset)
	}
	// A stored list that is not an in-order subset is a miss:
	// the rescan returns the real trim.
	storeTrimCacheEntry(fs, key, []string{jars[7], jars[0]}, 3)
	if got := bc.trimR8Classpath(program, android, jars, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("non-subset entry: trim = %v, want rescan %v", got, want)
	}
	storeTrimCacheEntry(fs, key, []string{filepath.Join(home, "not-a-library.jar")}, 3)
	if got := bc.trimR8Classpath(program, android, jars, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("foreign-path entry: trim = %v, want rescan %v", got, want)
	}
	// Corrupt entry: miss + rescan.
	if err := os.WriteFile(entryPath, []byte("{not json"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := bc.trimR8Classpath(program, android, jars, nil); !reflect.DeepEqual(got, want) {
		t.Fatalf("corrupt entry: trim = %v, want rescan %v", got, want)
	}
	// Key sensitivity: rules, jar order, merged bytes.
	if k2, err := bc.computeTrimCacheKey(program, android, jars, []string{"-keep class * extends lib.Unused { *; }"}); err != nil || k2 == key {
		t.Fatalf("rules change must change the key (k2=%q err=%v)", k2, err)
	}
	reordered := append(append([]string{}, jars[1:]...), jars[0])
	if k2, err := bc.computeTrimCacheKey(program, android, reordered, nil); err != nil || k2 == key {
		t.Fatalf("jar order change must change the key (k2=%q err=%v)", k2, err)
	}
	other := trimTestJar(t, t.TempDir(), "other.jar", map[string][]byte{
		"com/example/Other": trimTestClass("com/example/Other", "java/lang/Object", nil, nil, nil),
	})
	if k2, err := bc.computeTrimCacheKey(other, android, jars, nil); err != nil || k2 == key {
		t.Fatalf("merged jar change must change the key (k2=%q err=%v)", k2, err)
	}
	// The merged hash is stashed for the R8 output cache key.
	if bc.mergedJarSHAPath != other || bc.mergedJarSHA == "" {
		t.Fatalf("merged SHA stash = %q for %q", bc.mergedJarSHA, bc.mergedJarSHAPath)
	}
}
