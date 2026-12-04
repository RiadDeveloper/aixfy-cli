package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `aixfy size` tests: the breakdown of a fixture .aix built here
// in the test — groups sum to the uncompressed total, the file
// size matches the file on disk, top classes rank by real size,
// and a missing or corrupt .aix fails loudly.

// writeSizeFixture writes a minimal .aix: the two code jars plus
// any extra entries (path -> content, under the package dir).
func writeSizeFixture(t *testing.T, path string, classesJar, androidRuntime []byte, extra map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	add := func(name string, content []byte) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	add(checkFixturePkg+"/components.json", []byte(`[{"name":"SizeTest","type":"com.example.check.SizeTest","version":"1"}]`))
	if classesJar != nil {
		add(checkFixturePkg+"/classes.jar", classesJar)
	}
	if androidRuntime != nil {
		add(checkFixturePkg+"/files/AndroidRuntime.jar", androidRuntime)
	}
	for name, content := range extra {
		add(checkFixturePkg+"/"+name, content)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func sizeGroupByName(t *testing.T, r *sizeResult, name string) sizeGroup {
	t.Helper()
	for _, g := range r.groups {
		if g.name == name {
			return g
		}
	}
	t.Fatalf("no group %q in %+v", name, r.groups)
	return sizeGroup{}
}

func TestSize_GroupsSumToTotal(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	rt := buildJarBytes(t, map[string][]byte{
		"com/example/check/SizeTest.class": bytes.Repeat([]byte{0xCA}, 100),
		"com/example/check/Helper.class":   bytes.Repeat([]byte{0xCA}, 50),
	})
	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.check.SizeTest"}, nil),
	})
	writeSizeFixture(t, aix, dexJar, rt, map[string][]byte{
		"aars/some-1.0.aar":                bytes.Repeat([]byte{0x61}, 1000),
		"assets/icon.png":                  bytes.Repeat([]byte{0x62}, 200),
		"files/component_build_infos.json": []byte(`[]`),
		"res/values/strings.xml":           []byte(`<resources/>`),
	})
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	fi, err := os.Stat(aix)
	if err != nil {
		t.Fatal(err)
	}
	if result.fileSize != fi.Size() {
		t.Fatalf("fileSize = %d, want the file on disk %d", result.fileSize, fi.Size())
	}
	var sum int64
	for _, g := range result.groups {
		sum += g.size
	}
	if sum != result.uncompressedTotal {
		t.Fatalf("groups sum to %d, want the uncompressed total %d", sum, result.uncompressedTotal)
	}
	// The groups must be sorted largest first.
	for i := 1; i < len(result.groups); i++ {
		if result.groups[i].size > result.groups[i-1].size {
			t.Fatalf("groups not sorted largest-first: %+v", result.groups)
		}
	}
	if g := sizeGroupByName(t, result, "aars/"); g.size != 1000 || g.entries != 1 {
		t.Fatalf("aars/ group = %+v, want 1000 B in 1 entry", g)
	}
	if g := sizeGroupByName(t, result, "assets/"); g.size != 200 {
		t.Fatalf("assets/ group = %+v, want 200 B", g)
	}
	if g := sizeGroupByName(t, result, "components.json"); g.entries != 1 {
		t.Fatalf("components.json group = %+v, want 1 entry", g)
	}
	if g := sizeGroupByName(t, result, "files/AndroidRuntime.jar"); g.size == 0 {
		t.Fatalf("files/AndroidRuntime.jar group = %+v, want the runtime jar's size", g)
	}
	if g := sizeGroupByName(t, result, "files/"); g.entries != 1 {
		t.Fatalf("files/ group = %+v, want the one extra file under files/", g)
	}
	if g := sizeGroupByName(t, result, "res/"); g.entries != 1 {
		t.Fatalf("res/ group = %+v, want the one res file", g)
	}
	// Every entry is listed, largest first, for --verbose.
	if len(result.entries) == 0 {
		t.Fatal("no entries listed")
	}
	for i := 1; i < len(result.entries); i++ {
		if result.entries[i].size > result.entries[i-1].size {
			t.Fatalf("entries not sorted largest-first: %+v", result.entries)
		}
	}
}

func TestSize_TopClassesRuntimeJar(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "rt.aix")
	rt := buildJarBytes(t, map[string][]byte{
		"com/example/Big.class":   bytes.Repeat([]byte{0xCA}, 500),
		"com/example/Mid.class":   bytes.Repeat([]byte{0xCA}, 100),
		"com/example/Small.class": bytes.Repeat([]byte{0xCA}, 50),
		"META-INF/MANIFEST.MF":    []byte("Manifest-Version: 1.0\n"),
	})
	writeSizeFixture(t, aix, nil, rt, nil)
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	if len(result.runtimeClasses) != 3 {
		t.Fatalf("runtimeClasses = %+v, want the 3 .class entries (not the manifest)", result.runtimeClasses)
	}
	if result.runtimeClasses[0].name != "com.example.Big" || result.runtimeClasses[0].size != 500 {
		t.Fatalf("top runtime class = %+v, want com.example.Big at 500 B", result.runtimeClasses[0])
	}
	if result.runtimeClasses[1].name != "com.example.Mid" || result.runtimeClasses[1].size != 100 {
		t.Fatalf("second runtime class = %+v, want com.example.Mid at 100 B", result.runtimeClasses[1])
	}
	if len(result.dexClasses) != 0 {
		t.Fatalf("dexClasses = %+v, want none without a classes.jar", result.dexClasses)
	}
}

// buildTestDexWithCode builds a minimal dex whose classes each
// have one method with the given number of instructions, so the
// per-class code size is checkable: class_data bytes + a code
// item of 16 + 2*insns bytes.
func buildTestDexWithCode(t *testing.T, insns map[string]uint32) []byte {
	t.Helper()
	classes := make([]string, 0, len(insns))
	for c := range insns {
		classes = append(classes, c)
	}
	// Sort for a deterministic layout.
	for i := 0; i < len(classes); i++ {
		for j := i + 1; j < len(classes); j++ {
			if classes[j] < classes[i] {
				classes[i], classes[j] = classes[j], classes[i]
			}
		}
	}
	descs := make([]string, len(classes))
	for i, c := range classes {
		descs[i] = "L" + strings.ReplaceAll(c, ".", "/") + ";"
	}
	nStr := len(descs)
	stringIDsOff := uint32(0x70)
	typeIDsOff := stringIDsOff + uint32(nStr)*4
	classDefsOff := typeIDsOff + uint32(nStr)*4
	dataOff := classDefsOff + uint32(len(classes))*32

	writeUleb := func(buf *bytes.Buffer, v uint32) {
		for {
			b := byte(v & 0x7F)
			v >>= 7
			if v == 0 {
				buf.WriteByte(b)
				return
			}
			buf.WriteByte(b | 0x80)
		}
	}
	var data bytes.Buffer
	strOff := make([]uint32, nStr)
	for i, s := range descs {
		strOff[i] = dataOff + uint32(data.Len())
		writeUleb(&data, uint32(len(s)))
		data.WriteString(s)
		data.WriteByte(0)
	}
	// Lay out all class_data items first (each 8 bytes: four
	// count ulebs, method_idx_diff + access_flags ulebs, and a
	// 2-byte uleb for code_off, patched once the code section
	// offset is known), then the code items, in class order.
	classDataOff := make([]uint32, len(classes))
	for i := range classes {
		classDataOff[i] = dataOff + uint32(data.Len())
		var cd bytes.Buffer
		writeUleb(&cd, 0) // static_fields
		writeUleb(&cd, 0) // instance_fields
		writeUleb(&cd, 1) // direct_methods
		writeUleb(&cd, 0) // virtual_methods
		writeUleb(&cd, 0) // method_idx_diff
		writeUleb(&cd, 0) // access_flags
		// code_off placeholder: 2 bytes, patched below.
		cd.Write([]byte{0, 0})
		data.Write(cd.Bytes())
	}
	codeSectionOff := dataOff + uint32(data.Len())
	for i := range classes {
		codeOff := codeSectionOff
		// Patch this class's code_off (the last 2 bytes of its
		// class_data item): a 2-byte uleb, little-endian 7-bit
		// groups.
		rel := classDataOff[i] - dataOff
		// class_data is 4 count bytes + 2 method bytes + 2
		// code_off bytes = 8 bytes.
		patchAt := int(rel) + 6
		raw := data.Bytes()
		raw[patchAt] = byte(codeOff&0x7F) | 0x80
		raw[patchAt+1] = byte(codeOff >> 7)
		var code bytes.Buffer
		var h [16]byte
		binary.LittleEndian.PutUint32(h[12:], insns[classes[i]])
		code.Write(h[:])
		for k := uint32(0); k < insns[classes[i]]; k++ {
			code.Write([]byte{0, 0})
		}
		data.Write(code.Bytes())
		codeSectionOff += uint32(code.Len())
	}
	fileSize := dataOff + uint32(data.Len())

	header := make([]byte, 0x70)
	copy(header[0:], []byte("dex\n035\x00"))
	binary.LittleEndian.PutUint32(header[0x20:], fileSize)
	binary.LittleEndian.PutUint32(header[0x24:], 0x70)
	binary.LittleEndian.PutUint32(header[0x28:], 0x12345678)
	binary.LittleEndian.PutUint32(header[0x38:], uint32(nStr))
	binary.LittleEndian.PutUint32(header[0x3C:], stringIDsOff)
	binary.LittleEndian.PutUint32(header[0x40:], uint32(nStr))
	binary.LittleEndian.PutUint32(header[0x44:], typeIDsOff)
	binary.LittleEndian.PutUint32(header[0x60:], uint32(len(classes)))
	binary.LittleEndian.PutUint32(header[0x64:], classDefsOff)
	binary.LittleEndian.PutUint32(header[0x68:], uint32(data.Len()))
	binary.LittleEndian.PutUint32(header[0x6C:], dataOff)
	var buf bytes.Buffer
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
	for i := range classes {
		def := make([]byte, 32)
		binary.LittleEndian.PutUint32(def[0:], uint32(i))
		binary.LittleEndian.PutUint32(def[24:], classDataOff[i])
		buf.Write(def)
	}
	buf.Write(data.Bytes())
	if uint32(buf.Len()) != fileSize {
		t.Fatalf("built dex is %d bytes, header says %d", buf.Len(), fileSize)
	}
	return buf.Bytes()
}

func TestDexClassCodeSizes_NonASCIIClassName(t *testing.T) {
	// R-26: a non-ASCII class name's MUTF-8 byte length exceeds
	// its uleb128 (UTF-16 unit) length — slicing by the uleb128
	// cuts it mid-character and the whole section is dropped.
	// The parser must scan to the NUL terminator, like dex.go.
	dex := buildTestDex(t, []string{"com.example.Café"}, nil)
	sizes, err := dexClassCodeSizes(dex)
	if err != nil {
		t.Fatalf("dexClassCodeSizes: %v", err)
	}
	if _, ok := sizes["com.example.Café"]; !ok {
		t.Fatalf("sizes = %v, want the non-ASCII class listed", sizes)
	}
}

func TestSize_DexTopClassesNonASCII(t *testing.T) {
	// R-26 at the `aixfy size` level: a classes.jar whose dex
	// defines a non-ASCII class must still yield its top-classes
	// section instead of warning and dropping it.
	dir := t.TempDir()
	aix := filepath.Join(dir, "cafe.aix")
	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDex(t, []string{"com.example.Café"}, nil),
	})
	writeSizeFixture(t, aix, dexJar, nil, nil)
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	// The dex must parse: no warning may blame classes.jar.
	// (A warning about the missing runtime jar is expected
	// here — the fixture ships no AndroidRuntime.jar, D7-L5 —
	// and must not fail this test, whose subject is the dex.)
	for _, w := range result.warnings {
		if strings.Contains(w, "classes.jar") {
			t.Fatalf("warnings = %v, want none about classes.jar — the non-ASCII dex must parse", result.warnings)
		}
	}
	if len(result.dexClasses) != 1 || result.dexClasses[0].name != "com.example.Café" {
		t.Fatalf("dexClasses = %+v, want the one non-ASCII class", result.dexClasses)
	}
}

func TestDexJarClassSizes_ClassAndDexTakeMax(t *testing.T) {
	// R-28: a class present as both a .class entry and dex in
	// classes.jar is one class, not two — the size is the max
	// of the two, not their sum.
	jar := buildJarBytes(t, map[string][]byte{
		"com/example/Foo.class": bytes.Repeat([]byte{0xCA}, 100),
		"classes.dex": buildTestDexWithCode(t, map[string]uint32{
			"com.example.Foo": 100, // dex code size 8 + 16 + 2*100 = 224
			"com.example.Bar": 10,  // dex-only: 8 + 16 + 2*10 = 44
		}),
		"com/example/Baz.class": bytes.Repeat([]byte{0xCA}, 50), // .class-only
	})
	sizes, _, err := dexJarClassSizes(jar)
	if err != nil {
		t.Fatalf("dexJarClassSizes: %v", err)
	}
	if sizes["com.example.Foo"] != 224 {
		t.Fatalf("Foo size = %d, want 224 (max of 100 .class / 224 dex, not the 324 sum)", sizes["com.example.Foo"])
	}
	if sizes["com.example.Bar"] != 44 {
		t.Fatalf("Bar size = %d, want 44 (dex-only)", sizes["com.example.Bar"])
	}
	if sizes["com.example.Baz"] != 50 {
		t.Fatalf("Baz size = %d, want 50 (.class-only)", sizes["com.example.Baz"])
	}
}

func TestDexClassCodeSizes_RanksByCode(t *testing.T) {
	dex := buildTestDexWithCode(t, map[string]uint32{
		"com.example.Big":   100,
		"com.example.Small": 10,
	})
	sizes, err := dexClassCodeSizes(dex)
	if err != nil {
		t.Fatalf("dexClassCodeSizes: %v", err)
	}
	big, okBig := sizes["com.example.Big"]
	small, okSmall := sizes["com.example.Small"]
	if !okBig || !okSmall {
		t.Fatalf("sizes = %v, want both classes", sizes)
	}
	// Each class: 8 bytes of class_data + 16 + 2*insns of code.
	if big != 8+16+2*100 {
		t.Fatalf("Big size = %d, want %d", big, 8+16+2*100)
	}
	if small != 8+16+2*10 {
		t.Fatalf("Small size = %d, want %d", small, 8+16+2*10)
	}
	if big <= small {
		t.Fatalf("Big (%d) must size larger than Small (%d)", big, small)
	}
}

func TestDexClassCodeSizes_NoCodeSizesZero(t *testing.T) {
	// buildTestDex writes class_data_off 0: a class with no
	// code sizes 0 instead of erroring.
	dex := buildTestDex(t, []string{"com.example.Foo"}, nil)
	sizes, err := dexClassCodeSizes(dex)
	if err != nil {
		t.Fatalf("dexClassCodeSizes: %v", err)
	}
	if sizes["com.example.Foo"] != 0 {
		t.Fatalf("sizes = %v, want Foo at 0 (no class_data)", sizes)
	}
}

func TestDexClassCodeSizes_BadDexFails(t *testing.T) {
	if _, err := dexClassCodeSizes([]byte("dex\n035\x00garbage")); err == nil {
		t.Fatal("dexClassCodeSizes accepted a corrupt dex")
	}
}

func TestSize_DexTopClasses(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "dex.aix")
	dexJar := buildJarBytes(t, map[string][]byte{
		"classes.dex": buildTestDexWithCode(t, map[string]uint32{
			"com.example.Big":   100,
			"com.example.Small": 10,
		}),
	})
	writeSizeFixture(t, aix, dexJar, nil, nil)
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	if len(result.dexClasses) != 2 {
		t.Fatalf("dexClasses = %+v, want the 2 dex classes", result.dexClasses)
	}
	if result.dexClasses[0].name != "com.example.Big" {
		t.Fatalf("top dex class = %+v, want com.example.Big", result.dexClasses[0])
	}
	if result.dexSize == 0 {
		t.Fatal("dexSize is 0, want the classes.dex size")
	}
}

func TestSize_MissingFileFailsLoudly(t *testing.T) {
	if _, err := sizeAix(filepath.Join(t.TempDir(), "gone.aix")); err == nil {
		t.Fatal("sizeAix accepted a missing .aix")
	}
	if got := runSizeCommand([]string{filepath.Join(t.TempDir(), "gone.aix")}); got != 1 {
		t.Fatalf("runSizeCommand(missing) = %d, want 1", got)
	}
}

func TestSize_NotAZipFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "notzip.aix")
	if err := os.WriteFile(aix, []byte("this is not a zip file at all"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := sizeAix(aix); err == nil {
		t.Fatal("sizeAix accepted a non-zip .aix")
	}
	if got := runSizeCommand([]string{aix}); got != 1 {
		t.Fatalf("runSizeCommand(not-a-zip) = %d, want 1", got)
	}
}

func TestSize_OversizeStillPrints(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "big.aix")
	fx := goodCheckFixture()
	padding := make([]byte, 4*1024*1024+512*1024)
	seed := uint32(12345)
	for i := range padding {
		seed = seed*1664525 + 1013904223
		padding[i] = byte(seed >> 24)
	}
	fx.raw = map[string][]byte{"files/padding.bin": padding}
	writeCheckFixture(t, aix, fx)
	result, err := sizeAix(aix)
	if err != nil {
		t.Fatalf("sizeAix: %v", err)
	}
	if result.fileSize <= MaxAixSizeBytes {
		t.Fatalf("fileSize = %d, want it over the 4 MB limit", result.fileSize)
	}
	if got := runSizeCommand([]string{aix}); got != 0 {
		t.Fatalf("runSizeCommand(oversize) = %d, want 0 (oversize is shown, not a failure)", got)
	}
}

func TestResolveAixTarget_SizeNamesSize(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if _, err := resolveAixTarget(nil, "size"); err == nil || !strings.Contains(err.Error(), "aixfy size") {
		t.Fatalf("resolveAixTarget with no out/ .aix = %v, want the error to name `aixfy size`", err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	aix := filepath.Join(outDir, "com.example.check.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	got, err := resolveAixTarget(nil, "size")
	if err != nil {
		t.Fatalf("resolveAixTarget: %v", err)
	}
	if got != aix {
		t.Fatalf("resolveAixTarget = %q, want %q", got, aix)
	}
	// With two .aix files in out/, both commands must force an
	// explicit path — and name themselves in the error.
	second := filepath.Join(outDir, "com.example.other.aix")
	writeCheckFixture(t, second, goodCheckFixture())
	if _, err := resolveCheckTarget(nil); err == nil || !strings.Contains(err.Error(), "aixfy check") {
		t.Fatalf("resolveCheckTarget with two .aix files = %v, want the error to name `aixfy check`", err)
	}
	if _, err := resolveAixTarget(nil, "size"); err == nil || !strings.Contains(err.Error(), "aixfy size") {
		t.Fatalf("resolveAixTarget with two .aix files = %v, want the error to name `aixfy size`", err)
	}
}

func TestSize_RunPrintsBreakdown(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "good.aix")
	writeCheckFixture(t, aix, goodCheckFixture())
	if got := runSizeCommand([]string{aix}); got != 0 {
		t.Fatalf("runSizeCommand(valid) = %d, want 0", got)
	}
	oldVerbose := verboseFlag
	verboseFlag = true
	defer func() { verboseFlag = oldVerbose }()
	if got := runSizeCommand([]string{aix}); got != 0 {
		t.Fatalf("runSizeCommand(valid, verbose) = %d, want 0", got)
	}
}
