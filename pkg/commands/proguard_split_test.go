package commands

import (
	"archive/zip"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// Minimal hand-built .class files (verified with javap): a public
// interface test.Iface, test.Impl and test.Proxy implementing it,
// test.Other, test.Sub extending test.Gone, and test.Gone. No
// methods or fields — just enough constant pool for the superclass
// / interface parse.
func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("bad fixture hex: %v", err)
	}
	return b
}

var (
	splitIface = "cafebabe00000034000501000a746573742f49666163650700010100106a6176612f6c616e672f4f626a65637407000306010002000400000000000000000000"
	splitImpl  = "cafebabe000000340007010009746573742f496d706c0700010100106a6176612f6c616e672f4f626a65637407000301000a746573742f4966616365070005002100020004000100060000000000000000"
	splitProxy = "cafebabe00000034000701000a746573742f50726f78790700010100106a6176612f6c616e672f4f626a65637407000301000a746573742f4966616365070005002100020004000100060000000000000000"
	splitOther = "cafebabe00000034000501000a746573742f4f746865720700010100106a6176612f6c616e672f4f626a65637407000300210002000400000000000000000000"
	splitSub   = "cafebabe000000340005010008746573742f537562070001010009746573742f476f6e6507000300210002000400000000000000000000"
	splitGone  = "cafebabe000000340005010009746573742f476f6e650700010100106a6176612f6c616e672f4f626a65637407000300210002000400000000000000000000"
)

func TestClassSuperAndInterfaces(t *testing.T) {
	sup, ifaces, ok := classSuperAndInterfaces(mustHex(t, splitImpl))
	if !ok {
		t.Fatal("Impl did not parse")
	}
	if sup != "java/lang/Object" {
		t.Errorf("Impl super = %q, want java/lang/Object", sup)
	}
	if len(ifaces) != 1 || ifaces[0] != "test/Iface" {
		t.Errorf("Impl interfaces = %v, want [test/Iface]", ifaces)
	}
	sup, ifaces, ok = classSuperAndInterfaces(mustHex(t, splitIface))
	if !ok {
		t.Fatal("Iface did not parse")
	}
	if sup != "java/lang/Object" || len(ifaces) != 0 {
		t.Errorf("Iface super=%q ifaces=%v, want java/lang/Object and none", sup, ifaces)
	}
	sup, ifaces, ok = classSuperAndInterfaces(mustHex(t, splitSub))
	if !ok {
		t.Fatal("Sub did not parse")
	}
	if sup != "test/Gone" {
		t.Errorf("Sub super = %q, want test/Gone", sup)
	}
	if _, _, ok := classSuperAndInterfaces([]byte("not a class")); ok {
		t.Error("garbage bytes parsed as a class")
	}
}

func writeSplitTestJar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, hexBytes := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(mustHex(t, hexBytes)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func splitJarEntries(t *testing.T, path string) []string {
	t.Helper()
	r, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var names []string
	for _, f := range r.File {
		names = append(names, f.Name)
	}
	return names
}

// The NearbyShare shape: the library jar carries the interface and
// a $Default-style implementor with no program copy, the program
// jar carries the interface. Only the interface is stripped.
func TestProguardSplitClasses(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/Iface.class": splitIface,
		"test/Impl.class":  splitImpl,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Iface.class": splitIface,
		"test/Other.class": splitOther,
	})
	strip, err := proguardSplitClasses([]string{lib}, []string{lib}, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 1 || strip["test/Iface.class"] == "" {
		t.Errorf("strip = %v, want only test/Iface.class", strip)
	}
}

// A library class that ALSO has a program copy is deduped by
// ProGuard (the program copy wins), so its supertypes never count:
// the interface survives when only the deduped Proxy implements
// it in the library.
func TestProguardSplitClassesDedupedLibraryClass(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/Iface.class": splitIface,
		"test/Proxy.class": splitProxy,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Iface.class": splitIface,
		"test/Proxy.class": splitProxy,
		"test/Other.class": splitOther,
	})
	strip, err := proguardSplitClasses([]string{lib}, []string{lib}, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 0 {
		t.Errorf("strip = %v, want empty (Proxy is deduped, its supertype does not count)", strip)
	}
}

// No library copy of the supertype, no strip: dropping the class
// would delete it from the build entirely instead of leaving the
// library copy to serve.
func TestProguardSplitClassesNoLibraryCopy(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/Sub.class": splitSub,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Gone.class":  splitGone,
		"test/Other.class": splitOther,
	})
	strip, err := proguardSplitClasses([]string{lib}, []string{lib}, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 0 {
		t.Errorf("strip = %v, want empty (Gone has no library copy)", strip)
	}
}

// A-R2: the library copy lives only in an untrusted -libraryjar
// (a user provided_dependencies / compile_time jar that never
// ships), so the class is NOT stripped even though a library
// class extends it — stripping it would delete it from the shipped
// .aix while extension code still calls it. ProGuard itself stays
// the backstop and fails loudly instead.
func TestProguardSplitClassesUntrustedLibraryCopy(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/Iface.class": splitIface,
		"test/Impl.class":  splitImpl,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Iface.class": splitIface,
		"test/Other.class": splitOther,
	})
	strip, err := proguardSplitClasses([]string{lib}, nil, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 0 {
		t.Errorf("strip = %v, want empty (Iface's only library copy is in an untrusted jar)", strip)
	}
}

// A-R1 chain fixtures (javac-compiled, verified with javap):
// test.L extends test.A, test.A extends test.B, test.B extends
// java/lang/Object.
var (
	splitChainL = "cafebabe0000003d000d0a000200030700040c00050006010006746573742f410100063c696e69743e010003282956070008010006746573742f4c010004436f646501000f4c696e654e756d6265725461626c6501000a536f7572636546696c650100064c2e6a617661002100070002000000000001000100050006000100090000001d00010001000000052ab70001b100000001000a000000060001000000020001000b00000002000c"
	splitChainA = "cafebabe0000003d000d0a000200030700040c00050006010006746573742f420100063c696e69743e010003282956070008010006746573742f41010004436f646501000f4c696e654e756d6265725461626c6501000a536f7572636546696c65010006412e6a617661002100070002000000000001000100050006000100090000001d00010001000000052ab70001b100000001000a000000060001000000020001000b00000002000c"
	splitChainB = "cafebabe0000003d000d0a000200030700040c000500060100106a6176612f6c616e672f4f626a6563740100063c696e69743e010003282956070008010006746573742f42010004436f646501000f4c696e654e756d6265725461626c6501000a536f7572636546696c65010006422e6a617661002100070002000000000001000100050006000100090000001d00010001000000052ab70001b100000001000a000000060001000000020001000b00000002000c"
)

// A-R1: a depth-2 chain strips BOTH links. Library L extends A
// (no program copy), so A is stripped; A then resolves from its
// library copy, which extends program B — so B must be stripped
// too, or ProGuard still refuses ("library class test.A extends
// program class test.B").
func TestProguardSplitClassesChain(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/L.class": splitChainL,
		"test/A.class": splitChainA,
		"test/B.class": splitChainB,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/A.class": splitChainA,
		"test/B.class": splitChainB,
	})
	strip, err := proguardSplitClasses([]string{lib}, []string{lib}, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 2 || strip["test/A.class"] == "" || strip["test/B.class"] == "" {
		t.Errorf("strip = %v, want test/A.class and test/B.class", strip)
	}
}

// A-R2: the strip result names the trusted jar holding the library
// copy, so the warning can say where the class actually comes from.
func TestProguardSplitClassesNamesSourceJar(t *testing.T) {
	dir := t.TempDir()
	lib := filepath.Join(dir, "lib.jar")
	writeSplitTestJar(t, lib, map[string]string{
		"test/Iface.class": splitIface,
		"test/Impl.class":  splitImpl,
	})
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Iface.class": splitIface,
		"test/Other.class": splitOther,
	})
	strip, err := proguardSplitClasses([]string{lib}, []string{lib}, prog)
	if err != nil {
		t.Fatal(err)
	}
	if len(strip) != 1 || strip["test/Iface.class"] != lib {
		t.Errorf("strip = %v, want {test/Iface.class: %s}", strip, lib)
	}
}

func TestStripClassesFromJar(t *testing.T) {
	dir := t.TempDir()
	prog := filepath.Join(dir, "prog.jar")
	writeSplitTestJar(t, prog, map[string]string{
		"test/Iface.class": splitIface,
		"test/Other.class": splitOther,
	})
	if err := stripClassesFromJar(prog, map[string]bool{"test/Iface.class": true}); err != nil {
		t.Fatal(err)
	}
	got := splitJarEntries(t, prog)
	if len(got) != 1 || got[0] != "test/Other.class" {
		t.Errorf("entries after strip = %v, want [test/Other.class]", got)
	}
	if err := stripClassesFromJar(prog, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
}
