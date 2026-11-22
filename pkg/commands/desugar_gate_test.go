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

// Gate tests for the desugar j$ finding (Batch B2, 2026-11-22):
// D8 with --desugared-lib rewrites java.time/stream references to
// j$.* but bundles NO j$ implementations, and the j$ classes cannot
// be bundled into AndroidRuntime.jar — D8 refuses to merge a dex
// containing j$.* classes with ordinary program classes, and MIT's
// build server dexes the jar with no --desugared-lib and no L8 step
// at all. So the build must NOT rewrite the references: a desugar
// fixture (java.time + streams, desugar_jdk_libs: true, min_sdk 26)
// must come out with real java.time references and zero j$
// references anywhere — in AndroidRuntime.jar or in classes.dex —
// on the D8 path and on the R8 path. Before the fix the D8 path
// rewrote every java.time call to Lj$/time/... in classes.dex
// while bundling no j$ class, so the extension crashed with
// NoClassDefFoundError in the Companion on every device. The
// java/time references are the honest state: they work on API 26+
// (streams from 24+) and fail below, exactly like the server-built
// APK — the analyzer flags them below their level instead.

// dexTypeIDs parses a classes.dex and returns every type descriptor
// (e.g. "Ljava/time/LocalDate;", "Lj$/time/LocalDate;").
func dexTypeIDs(t *testing.T, dex []byte) []string {
	t.Helper()
	if len(dex) < 112 {
		t.Fatalf("dex too short: %d bytes", len(dex))
	}
	u32 := func(off int) int { return int(binary.LittleEndian.Uint32(dex[off:])) }
	stringIDsOff, typeIDsOff := u32(60), u32(68)
	typeIDsSize := u32(64)
	uleb := func(p int) (int, int) {
		r, s := 0, 0
		for {
			b := dex[p]
			p++
			r |= int(b&0x7f) << s
			if b < 0x80 {
				return r, p
			}
			s += 7
		}
	}
	getStr := func(i int) string {
		off := u32(stringIDsOff + i*4)
		_, p := uleb(off)
		end := bytes.IndexByte(dex[p:], 0)
		if end < 0 {
			t.Fatalf("unterminated dex string %d", i)
		}
		return string(dex[p : p+end])
	}
	types := make([]string, typeIDsSize)
	for i := range types {
		types[i] = getStr(u32(typeIDsOff + i*4))
	}
	return types
}

// assertNoDesugarRewrite checks one built .aix: no j$ reference
// anywhere, and the real java.time references the fixture uses
// still present — in the jar and in the dex.
func assertNoDesugarRewrite(t *testing.T, aixPath string) {
	t.Helper()
	info, err := os.Stat(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 4*1024*1024 {
		t.Fatalf(".aix is %d bytes, over the 4 MB limit", info.Size())
	}
	z, err := zip.OpenReader(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var jarName, clsName string
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, "/files/AndroidRuntime.jar") {
			jarName = f.Name
		}
		if strings.HasSuffix(f.Name, "/classes.jar") {
			clsName = f.Name
		}
	}
	if jarName == "" || clsName == "" {
		t.Fatalf(".aix is missing AndroidRuntime.jar (%q) or classes.jar (%q)", jarName, clsName)
	}
	readEntry := func(name string) []byte {
		for _, f := range z.File {
			if f.Name == name {
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				defer rc.Close()
				var buf bytes.Buffer
				if _, err := buf.ReadFrom(rc); err != nil {
					t.Fatal(err)
				}
				return buf.Bytes()
			}
		}
		t.Fatalf("entry %s not found", name)
		return nil
	}
	jarBytes := readEntry(jarName)
	jz, err := zip.NewReader(bytes.NewReader(jarBytes), int64(len(jarBytes)))
	if err != nil {
		t.Fatal(err)
	}
	var sawJavaTime bool
	for _, f := range jz.File {
		if strings.HasPrefix(f.Name, "j$/") {
			t.Fatalf("AndroidRuntime.jar bundles a j$ class (%s) — D8 cannot merge it with program classes", f.Name)
		}
		if !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		if bytes.Contains(buf.Bytes(), []byte("j$/")) {
			t.Fatalf("%s references a j$ class — the D8 --desugared-lib rewrite is back", f.Name)
		}
		if bytes.Contains(buf.Bytes(), []byte("java/time/")) {
			sawJavaTime = true
		}
	}
	if !sawJavaTime {
		t.Fatalf("no java/time reference in AndroidRuntime.jar — the fixture no longer exercises desugar (or the probe was stripped)")
	}
	clsBytes := readEntry(clsName)
	cz, err := zip.NewReader(bytes.NewReader(clsBytes), int64(len(clsBytes)))
	if err != nil {
		t.Fatal(err)
	}
	var dex []byte
	for _, f := range cz.File {
		if f.Name == "classes.dex" {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			rc.Close()
			dex = buf.Bytes()
			break
		}
	}
	if dex == nil {
		t.Fatalf("classes.dex missing from classes.jar in %s", aixPath)
	}
	var sawDexJavaTime bool
	for _, typ := range dexTypeIDs(t, dex) {
		if strings.HasPrefix(typ, "Lj$/") {
			t.Fatalf("classes.dex references %s — the D8 --desugared-lib rewrite is back (and no j$ class is bundled)", typ)
		}
		if typ == "Ljava/time/LocalDate;" {
			sawDexJavaTime = true
		}
	}
	if !sawDexJavaTime {
		t.Fatalf("Ljava/time/LocalDate; missing from classes.dex type IDs — the fixture no longer exercises desugar")
	}
	t.Logf("%s: %d bytes, real java/time refs, zero j$ refs", aixPath, info.Size())
}

// TestDesugarFixtureNoJRefs builds the DesugarTest fixture on the
// D8 path and on the R8 path and asserts neither output contains a
// j$ reference. The fixture sets desugar_jdk_libs: true with
// min_sdk 26 — the old code rewrote the refs to j$ on the D8 path
// even at 26 (its --desugared-lib block had no min-sdk gate).
func TestDesugarFixtureNoJRefs(t *testing.T) {
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "DesugarTest")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("DesugarTest fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "DesugarTest", nil)
	assertNoDesugarRewrite(t, aixPath)
	aixR8 := buildKtDepsCopyFlags(t, bin, fixture, tmp, "DesugarTestR8", nil, "--r8")
	assertNoDesugarRewrite(t, aixR8)
}
