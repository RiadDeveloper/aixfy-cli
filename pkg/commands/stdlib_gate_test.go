package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
)

// Tests for the Kotlin stdlib bundling fix (F1/F5/F6): the
// constant-pool reference check, the stdlib version collapse, the
// merge gate, and — when the fixtures and toolchain are present —
// a real D8 build of KtDeps asserting Intrinsics lands in both
// AndroidRuntime.jar and classes.dex.

// minimalClass builds a minimal valid class file whose constant pool
// holds exactly the given Utf8 strings (indexes 1..n) followed by
// one CONSTANT_Class entry per name index in classNameIdx. thisClass
// and superClass are pool indexes of Class entries.
func minimalClass(t *testing.T, utf8s []string, classNameIdx []int, thisClass, superClass int) []byte {
	t.Helper()
	var buf bytes.Buffer
	put16 := func(v int) {
		var b [2]byte
		binary.BigEndian.PutUint16(b[:], uint16(v))
		buf.Write(b[:])
	}
	buf.Write([]byte{0xCA, 0xFE, 0xBA, 0xBE})
	put16(0)  // minor version
	put16(52) // major version (Java 8)
	put16(1 + len(utf8s) + len(classNameIdx))
	for _, s := range utf8s {
		buf.WriteByte(1)
		put16(len(s))
		buf.WriteString(s)
	}
	for _, nameIdx := range classNameIdx {
		buf.WriteByte(7)
		put16(nameIdx)
	}
	put16(0x0021) // access flags (public, super)
	put16(thisClass)
	put16(superClass)
	put16(0) // interfaces
	put16(0) // fields
	put16(0) // methods
	put16(0) // attributes
	return buf.Bytes()
}

// TestClassRefsKotlin: only a symbolic (CONSTANT_Class) reference to
// kotlin/* counts — a kotlin name that appears merely as a Utf8
// string (suspend-lambda debug signature, string literal) must not
// trip the merge gate.
func TestClassRefsKotlin(t *testing.T) {
	// Real kotlinc output: KtDeps calls Intrinsics.checkNotNullParameter.
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	if !classRefsKotlin(real) {
		t.Error("kotlin_refs.class (real kotlinc output, calls Intrinsics.checkNotNullParameter) not detected")
	}

	// Crafted: the kotlin name exists only as a Utf8 string; the only
	// Class entry is java/lang/Object.
	utf8Only := minimalClass(t,
		[]string{"kotlin/jvm/internal/Intrinsics", "java/lang/Object", "Test"},
		[]int{2}, 4, 4)
	if classRefsKotlin(utf8Only) {
		t.Error("class mentioning kotlin only as a Utf8 string falsely flagged")
	}

	// Crafted: a Class entry names a kotlin class.
	kotlinClass := minimalClass(t,
		[]string{"kotlin/jvm/internal/Intrinsics", "java/lang/Object"},
		[]int{1, 2}, 3, 4)
	if !classRefsKotlin(kotlinClass) {
		t.Error("class with a CONSTANT_Class entry for kotlin/jvm/internal/Intrinsics not detected")
	}

	// Crafted: no kotlin anywhere.
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)
	if classRefsKotlin(plain) {
		t.Error("plain class falsely flagged")
	}

	// Malformed input must never fail a build: the gate treats it as
	// "no reference" and the downstream tool reports it loudly.
	for _, bad := range [][]byte{
		nil,
		{},
		{0xCA, 0xFE, 0xBA, 0xBE},
		[]byte("not a class file at all, just text"),
	} {
		if classRefsKotlin(bad) {
			t.Errorf("malformed input falsely flagged")
		}
	}
}

func stdlibArt(coord, scope string) resolver.Artifact {
	return resolver.Artifact{Coordinate: coord, Scope: resolver.Scope(scope)}
}

func TestCollapseStdlibVersions(t *testing.T) {
	var warned []string
	warn := func(msg string) { warned = append(warned, msg) }

	// The OneSignal shape: closure ships 1.9.25, provided box has
	// 2.4.21 — the provided copy is dropped, with a warning naming
	// both versions. The provided artifact is stored with scope
	// "compile" by the dev sync, and that must NOT save it:
	// provenance (which list it came from) decides, never the
	// stored scope.
	closure := []resolver.Artifact{stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:1.9.25", "compile")}
	provided := []resolver.Artifact{
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "compile"),
		stdlibArt("org.jetbrains:annotations:13.0", "provided"),
	}
	kept := dropSupersededProvidedStdlib(closure, provided, warn)
	if len(kept) != 1 || kept[0].Coordinate != "org.jetbrains:annotations:13.0" {
		t.Fatalf("want only the annotations artifact kept, got %v", kept)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "1.9.25") || !strings.Contains(warned[0], "2.4.21") {
		t.Fatalf("want one warning naming both versions, got %v", warned)
	}

	// Versions agree: nothing dropped, no warning.
	warned = nil
	provided = []resolver.Artifact{stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "provided")}
	closure = []resolver.Artifact{stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "compile")}
	kept = dropSupersededProvidedStdlib(closure, provided, warn)
	if len(kept) != 1 || len(warned) != 0 {
		t.Fatalf("matching versions must be untouched, kept=%v warned=%v", kept, warned)
	}

	// No stdlib in the closure: the provided copy stays (a Kotlin
	// project with no Kotlin-written compile dependency).
	warned = nil
	kept = dropSupersededProvidedStdlib(nil, provided, warn)
	if len(kept) != 1 || len(warned) != 0 {
		t.Fatalf("no closure stdlib must keep the provided copy, kept=%v warned=%v", kept, warned)
	}

	// Per artifact: -jdk8 is compared against the closure's -jdk8,
	// not against the plain stdlib's version. The closure ships
	// stdlib 1.9.21 but jdk8 1.9.25; a provided stdlib 2.4.21 is
	// dropped while a provided jdk8 1.9.25 is kept.
	warned = nil
	closure = []resolver.Artifact{
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:1.9.21", "runtime"),
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib-jdk8:1.9.25", "compile"),
	}
	provided = []resolver.Artifact{
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib:2.4.21", "compile"),
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib-jdk8:1.9.25", "compile"),
	}
	kept = dropSupersededProvidedStdlib(closure, provided, warn)
	if len(kept) != 1 || kept[0].Coordinate != "org.jetbrains.kotlin:kotlin-stdlib-jdk8:1.9.25" {
		t.Fatalf("want only the matching jdk8 kept, got %v", kept)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "2.4.21") {
		t.Fatalf("want one warning naming 2.4.21, got %v", warned)
	}

	// closureStdlibVersion names the exact kotlin-stdlib version,
	// never a -jdk7/-jdk8/-common variant's.
	if v := closureStdlibVersion(closure); v != "1.9.21" {
		t.Fatalf("want exact closure stdlib 1.9.21, got %q", v)
	}
	if v := closureStdlibVersion([]resolver.Artifact{
		stdlibArt("org.jetbrains.kotlin:kotlin-stdlib-jdk8:1.9.25", "compile"),
	}); v != "" {
		t.Fatalf("want empty when the closure has no plain stdlib, got %q", v)
	}
}

// makeSourcesJar writes a jar with the given class entries and
// returns its path.
func makeSourcesJar(t *testing.T, classes map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sources.jar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range classes {
		w, err := zw.Create(name)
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
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckKotlinStdlibGate(t *testing.T) {
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)

	// Stdlib merged: gate passes whatever the code references.
	merged := map[string]bool{"kotlin/jvm/internal/Intrinsics.class": true}
	sources := makeSourcesJar(t, map[string][]byte{"com/example/Kt.class": real})
	if err := checkKotlinStdlibGate(sources, merged); err != nil {
		t.Fatalf("gate fired with the stdlib merged: %v", err)
	}

	// No stdlib merged, code references kotlin: gate fails loudly.
	if err := checkKotlinStdlibGate(sources, map[string]bool{}); err == nil {
		t.Fatal("gate passed with kotlin references and no kotlin classes merged")
	} else if !strings.Contains(err.Error(), "NoClassDefFoundError") || !strings.Contains(err.Error(), "dependencies:") {
		t.Fatalf("gate error must name the crash and the fix, got: %v", err)
	}

	// No stdlib merged, code references nothing kotlin: gate passes.
	plainSources := makeSourcesJar(t, map[string][]byte{"com/example/Plain.class": plain})
	if err := checkKotlinStdlibGate(plainSources, map[string]bool{}); err != nil {
		t.Fatalf("gate fired with no kotlin references: %v", err)
	}
}

// --- Live gate test: build KtDeps and assert Intrinsics is in the
// shipped jar and dex. ---
//
// The build needs the full toolchain (JDK, kotlinc, lib/) and the
// test-project fixtures, so the test skips when either is absent.
// It builds the aixfy binary from this repo into a temp dir, copies
// the KtDeps fixture there, and runs a D8 build with the Maven
// resolver (Gradle cannot run in this sandbox: its daemon handshake
// needs localhost TCP, which the runtime blocks).

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
}

func testProjectsDir(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("AIXFY_TEST_PROJECTS"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	return filepath.Join(home, "workspace", "aixfy-test-projects")
}

func buildAixfyBinary(t *testing.T, root, tmp string) string {
	t.Helper()
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not on PATH")
	}
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "aixfy")
	cmd := exec.Command(goExe, "build", "-trimpath", "-o", bin, ".")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building aixfy binary: %v\n%s", err, out)
	}
	// The binary resolves lib/ next to itself.
	if err := os.Symlink(filepath.Join(root, "lib"), filepath.Join(binDir, "lib")); err != nil {
		t.Fatal(err)
	}
	return bin
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "out" {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func javaEnv(t *testing.T) []string {
	t.Helper()
	env := os.Environ()
	home, _ := os.UserHomeDir()
	setDefault := func(key, def string) {
		for _, e := range env {
			if strings.HasPrefix(e, key+"=") {
				return
			}
		}
		if _, err := os.Stat(def); err == nil {
			env = append(env, key+"="+def)
		}
	}
	setDefault("JAVA_HOME", filepath.Join(home, "workspace", "tools", "jdk-17"))
	setDefault("ANDROID_HOME", filepath.Join(home, "workspace", "tools", "android-sdk"))
	setDefault("ANDROID_SDK_ROOT", filepath.Join(home, "workspace", "tools", "android-sdk"))
	return env
}

// dexClassDefs parses a classes.dex and returns the set of defined
// class descriptors (e.g. "Lkotlin/jvm/internal/Intrinsics;").
func dexClassDefs(t *testing.T, dex []byte) map[string]bool {
	t.Helper()
	if len(dex) < 112 {
		t.Fatalf("dex too short: %d bytes", len(dex))
	}
	u32 := func(off int) int { return int(binary.LittleEndian.Uint32(dex[off:])) }
	stringIDsOff, typeIDsOff, classDefsOff := u32(60), u32(68), u32(100)
	typeIDsSize, classDefsSize := u32(64), u32(96)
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
	defs := make(map[string]bool)
	for i := 0; i < classDefsSize; i++ {
		ci := u32(classDefsOff + i*32)
		defs[types[ci]] = true
	}
	return defs
}

// buildKtDepsCopy builds a copy of the KtDeps fixture with the given
// binary and returns the built .aix path.
func buildKtDepsCopy(t *testing.T, bin, fixture, tmp, name string, rewriteYml func(yml string) string) string {
	t.Helper()
	proj := filepath.Join(tmp, name)
	copyDir(t, fixture, proj)
	if rewriteYml != nil {
		ymlPath := filepath.Join(proj, "aixfy.yml")
		data, err := os.ReadFile(ymlPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ymlPath, []byte(rewriteYml(string(data))), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(bin, "build", "--force", "--maven")
	cmd.Dir = proj
	cmd.Env = javaEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("KtDeps build failed: %v\n%s", err, out)
	}
	matches, err := filepath.Glob(filepath.Join(proj, "out", "*.aix"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no .aix produced (glob err %v)", err)
	}
	return matches[0]
}

// assertStdlibBundled checks Intrinsics is in AndroidRuntime.jar and
// in classes.dex of the built .aix, and that the .aix is under 4 MB.
func assertStdlibBundled(t *testing.T, aixPath string) {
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
	found := false
	for _, f := range jz.File {
		if f.Name == "kotlin/jvm/internal/Intrinsics.class" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("kotlin/jvm/internal/Intrinsics.class missing from AndroidRuntime.jar in %s", aixPath)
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
	defs := dexClassDefs(t, dex)
	if !defs["Lkotlin/jvm/internal/Intrinsics;"] {
		t.Fatalf("Lkotlin/jvm/internal/Intrinsics; not defined in classes.dex of %s (kotlin defs: %d)", aixPath, countKotlinDefs(defs))
	}
	t.Logf("%s: %d bytes, Intrinsics in jar + dex", aixPath, info.Size())
}

func countKotlinDefs(defs map[string]bool) int {
	n := 0
	for d := range defs {
		if strings.HasPrefix(d, "Lkotlin/") {
			n++
		}
	}
	return n
}

func TestKtDepsBundlesStdlib(t *testing.T) {
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtDeps")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtDeps fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtDeps", nil)
	assertStdlibBundled(t, aixPath)
}

// TestKtDepsOldShapeBundlesStdlib proves the merge fallback: a
// project whose aixfy.yml still declares the stdlib under
// compile_time: (the pre-fix template shape) must bundle it too.
// Two full builds is ~8 minutes, so this runs only with
// AIXFY_TEST_FULL=1; the default suite covers the fixed shape.
func TestKtDepsOldShapeBundlesStdlib(t *testing.T) {
	if os.Getenv("AIXFY_TEST_FULL") == "" {
		t.Skip("set AIXFY_TEST_FULL=1 to run the old-shape build (a second ~4 minute build)")
	}
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtDeps")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtDeps fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	rewrite := func(yml string) string {
		yml = strings.Replace(yml, "dependencies:\n  - 'com.google.code.gson:gson:2.10.1'\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'",
			"dependencies:\n  - 'com.google.code.gson:gson:2.10.1'", 1)
		yml = strings.Replace(yml, "# Compile-time dependencies [Remote and Local]. Available at build time,",
			"compile_time:\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'\n\n# Compile-time dependencies [Remote and Local]. Available at build time,", 1)
		return yml
	}
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtDepsOld", rewrite)
	if data, err := os.ReadFile(filepath.Join(tmp, "KtDepsOld", "aixfy.yml")); err != nil || !strings.Contains(string(data), "compile_time:\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'") {
		t.Fatalf("old-shape rewrite did not apply (err %v)", err)
	}
	assertStdlibBundled(t, aixPath)
}
