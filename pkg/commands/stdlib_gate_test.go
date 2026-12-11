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
	if err := checkKotlinStdlibGate(sources, nil, merged, "2.4.21", nil); err != nil {
		t.Fatalf("gate fired with the stdlib merged: %v", err)
	}

	// No stdlib merged, code references kotlin: gate fails loudly.
	if err := checkKotlinStdlibGate(sources, nil, map[string]bool{}, "2.4.21", nil); err == nil {
		t.Fatal("gate passed with kotlin references and no kotlin classes merged")
	} else if !strings.Contains(err.Error(), "NoClassDefFoundError") || !strings.Contains(err.Error(), "dependencies:") || !strings.Contains(err.Error(), "kotlin-stdlib:2.4.21") {
		t.Fatalf("gate error must name the crash, the fix and the stdlib version, got: %v", err)
	}

	// No stdlib merged, code references nothing kotlin: gate passes.
	plainSources := makeSourcesJar(t, map[string][]byte{"com/example/Plain.class": plain})
	if err := checkKotlinStdlibGate(plainSources, nil, map[string]bool{}, "2.4.21", nil); err != nil {
		t.Fatalf("gate fired with no kotlin references: %v", err)
	}

	// FP2-2: a merged *dependency* class referencing kotlin trips
	// the gate too — the Java-project shape (own classes plain, a
	// Kotlin-written lib whose POM scopes the stdlib as provided).
	// The error names the dependency class and its jar.
	kotlinLib := makeSourcesJar(t, map[string][]byte{"com/lib/KtLib.class": real})
	if err := checkKotlinStdlibGate(plainSources, []string{kotlinLib}, map[string]bool{}, "2.4.21", nil); err == nil {
		t.Fatal("gate passed with a dependency class referencing kotlin and no kotlin classes merged")
	} else if !strings.Contains(err.Error(), "com/lib/KtLib.class") || !strings.Contains(err.Error(), "NoClassDefFoundError") {
		t.Fatalf("gate error must name the dependency class and the crash, got: %v", err)
	}
	// Stdlib merged: the same dependency passes.
	if err := checkKotlinStdlibGate(plainSources, []string{kotlinLib}, merged, "2.4.21", nil); err != nil {
		t.Fatalf("gate fired with the stdlib merged and a kotlin-referencing dependency: %v", err)
	}
	// A dependency referencing nothing kotlin passes.
	plainLib := makeSourcesJar(t, map[string][]byte{"com/lib/Plain.class": plain})
	if err := checkKotlinStdlibGate(plainSources, []string{plainLib}, map[string]bool{}, "2.4.21", nil); err != nil {
		t.Fatalf("gate fired with a plain dependency: %v", err)
	}
}

// FP2-2: mergedJarsRefKotlin — the detector behind the gate's
// dependency scan and the stdlib fallback: a jar counts when one of
// its classes symbolically references kotlin/*; a plain jar, an
// empty list, and an unreadable jar do not.
func TestMergedJarsRefKotlin(t *testing.T) {
	real, err := os.ReadFile("testdata/kotlin_refs.class")
	if err != nil {
		t.Fatal(err)
	}
	plain := minimalClass(t, []string{"java/lang/Object"}, []int{1}, 2, 2)
	kotlinLib := makeSourcesJar(t, map[string][]byte{"com/lib/KtLib.class": real})
	plainLib := makeSourcesJar(t, map[string][]byte{"com/lib/Plain.class": plain})
	if cls, jar, found := mergedJarsRefKotlin([]string{kotlinLib}); !found || cls != "com/lib/KtLib.class" || jar != kotlinLib {
		t.Fatalf("kotlin-referencing jar not detected, got (%q, %q, %v)", cls, jar, found)
	}
	if _, _, found := mergedJarsRefKotlin([]string{plainLib}); found {
		t.Fatalf("plain jar detected as referencing kotlin")
	}
	if _, _, found := mergedJarsRefKotlin([]string{plainLib, kotlinLib}); !found {
		t.Fatalf("mixed jar list with one kotlin-referencing jar not detected")
	}
	if _, _, found := mergedJarsRefKotlin(nil); found {
		t.Fatalf("empty jar list detected as referencing kotlin")
	}
	if _, _, found := mergedJarsRefKotlin([]string{filepath.Join(t.TempDir(), "missing.jar")}); found {
		t.Fatalf("missing jar detected as referencing kotlin")
	}
}

// --- Live gate test: build KtDeps and assert Intrinsics is in the
// shipped jar and dex. ---
//
// The build needs the full toolchain (JDK, kotlinc, tool tree) and the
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
	// The binary resolves the tool tree next to itself — plus the
	// dependency store and the cache boxes, which the build reads
	// from the install root just like the tool jars.
	for _, d := range []string{"platform", "runtime", "compilers", "optimizers", "tools", "dependencies", "cache"} {
		// cache/ and dependencies/ are gitignored user-data dirs:
		// a fresh worktree has neither, and a symlink to a missing
		// target dangles — the built binary's MkdirAll on it then
		// fails with "mkdir .../bin/cache: file exists". Create
		// them so the link always points at a real dir (running
		// aixfy from this root would create them anyway).
		if d == "cache" || d == "dependencies" {
			if err := os.MkdirAll(filepath.Join(root, d), 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(binDir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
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
		// Never copy the build lock: it names a live process (PID
		// + timestamp) that owns the SOURCE project, not the copy.
		// A copied lock makes the copy's build refuse with
		// "another aixfy build is already running" whenever the
		// source is being built concurrently — e.g. by another
		// worker sharing the fixture — even though nothing is
		// building the copy at all.
		if rel == filepath.Join(".AIXFY", "build.lock") {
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
	return buildKtDepsCopyFlags(t, bin, fixture, tmp, name, rewriteYml)
}

// buildKtDepsCopyFlags is buildKtDepsCopy with extra build flags
// (e.g. "--r8").
func buildKtDepsCopyFlags(t *testing.T, bin, fixture, tmp, name string, rewriteYml func(yml string) string, flags ...string) string {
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
	args := append([]string{"build", "--force", "--maven"}, flags...)
	cmd := exec.Command(bin, args...)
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

// assertStdlibBundled checks the Kotlin stdlib shipped in the built
// .aix, and that the .aix is under 4 MB. Two shapes: an unshrunk
// build carries kotlin/jvm/internal/Intrinsics.class in
// AndroidRuntime.jar and Lkotlin/jvm/internal/Intrinsics; in
// classes.dex; a shrunk build (plain Kotlin builds shrink with R8
// by default, like Xtend) inlines Intrinsics away and repacks the
// rest, so the literal names are gone — then the mapping file next
// to the .aix must show Kotlin stdlib code shipped (a kept kotlin
// class or a stdlib method inlined into the extension's methods).
// Either shape proves the stdlib reached the .aix; neither the jar
// nor the mapping showing any kotlin code means it did not.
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
	if found {
		// Unshrunk shape: Intrinsics must be in the dex too.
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
		return
	}
	// Shrunk shape: the mapping file next to the .aix must show
	// Kotlin stdlib code shipped — a kept kotlin class or a stdlib
	// method inlined into the extension's methods. A mapping with
	// no kotlin reference at all means the stdlib never reached
	// the build.
	mappingPath := strings.TrimSuffix(aixPath, ".aix") + ".mapping.txt"
	mapping, err := os.ReadFile(mappingPath)
	if err != nil {
		t.Fatalf("kotlin/jvm/internal/Intrinsics.class missing from AndroidRuntime.jar in %s and no mapping file at %s to show a shrunk stdlib: %v", aixPath, mappingPath, err)
	}
	for _, line := range strings.Split(string(mapping), "\n") {
		if strings.Contains(line, "kotlin.") {
			t.Logf("%s: %d bytes, stdlib shipped shrunk (mapping shows %q)", aixPath, info.Size(), strings.TrimSpace(line))
			return
		}
	}
	t.Fatalf("kotlin/jvm/internal/Intrinsics.class missing from AndroidRuntime.jar in %s and the mapping file at %s shows no Kotlin stdlib code shipped", aixPath, mappingPath)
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

// classHasRuntimeAnnotation reports whether the class file's
// class-level RuntimeVisibleAnnotations attribute holds an
// annotation of the given descriptor (e.g. "Lkotlin/Metadata;").
// It parses the constant pool and the class attributes, skipping
// fields and methods. Malformed input fails the test: a gate test
// must fail loudly, never guess.
func classHasRuntimeAnnotation(t *testing.T, classBytes []byte, want string) bool {
	t.Helper()
	if len(classBytes) < 10 || classBytes[0] != 0xCA || classBytes[1] != 0xFE || classBytes[2] != 0xBA || classBytes[3] != 0xBE {
		t.Fatalf("not a class file (%d bytes)", len(classBytes))
	}
	p := 8 // after magic + minor + major
	u16 := func() int {
		if p+2 > len(classBytes) {
			t.Fatalf("class file truncated at offset %d", p)
		}
		v := int(classBytes[p])<<8 | int(classBytes[p+1])
		p += 2
		return v
	}
	u32 := func() int {
		if p+4 > len(classBytes) {
			t.Fatalf("class file truncated at offset %d", p)
		}
		v := int(classBytes[p])<<24 | int(classBytes[p+1])<<16 | int(classBytes[p+2])<<8 | int(classBytes[p+3])
		p += 4
		return v
	}
	cpCount := u16()
	utf8s := make([]string, cpCount)
	for i := 1; i < cpCount; i++ {
		if p >= len(classBytes) {
			t.Fatalf("class file truncated in constant pool")
		}
		tag := classBytes[p]
		p++
		switch tag {
		case 1: // Utf8
			n := u16()
			if p+n > len(classBytes) {
				t.Fatalf("class file truncated in Utf8 entry")
			}
			utf8s[i] = string(classBytes[p : p+n])
			p += n
		case 7, 8, 16, 19, 20: // Class, String, MethodType, Module, Package
			u16()
		case 3, 4: // Integer, Float
			u32()
		case 5, 6: // Long, Double: two slots
			u32()
			u32()
			i++
		case 9, 10, 11, 12, 17, 18: // refs, NameAndType, Dynamic, InvokeDynamic
			u16()
			u16()
		case 15: // MethodHandle
			p++
			u16()
		default:
			t.Fatalf("unknown constant pool tag %d at index %d", tag, i)
		}
	}
	skipAttrs := func() {
		for n := u16(); n > 0; n-- {
			u16() // name index
			ln := u32()
			if p+ln > len(classBytes) {
				t.Fatalf("class file truncated in attributes")
			}
			p += ln
		}
	}
	u16() // access flags
	u16() // this class
	u16() // superclass
	for n := u16(); n > 0; n-- {
		u16() // interface
	}
	for n := u16(); n > 0; n-- { // fields
		u16()
		u16()
		u16()
		skipAttrs()
	}
	for n := u16(); n > 0; n-- { // methods
		u16()
		u16()
		u16()
		skipAttrs()
	}
	// Class attributes: find RuntimeVisibleAnnotations and parse
	// its annotation set (type index first, then element values,
	// which are skipped — only the type matters here).
	var skipValue func(body []byte, q *int) bool
	skipValue = func(body []byte, q *int) bool {
		if *q >= len(body) {
			return false
		}
		tag := body[*q]
		*q++
		switch tag {
		case 'B', 'C', 'D', 'F', 'I', 'J', 'S', 'Z', 's':
			if *q+2 > len(body) {
				return false
			}
			*q += 2
		case 'e':
			if *q+4 > len(body) {
				return false
			}
			*q += 4
		case 'c':
			if *q+2 > len(body) {
				return false
			}
			*q += 2
		case '@':
			if *q+4 > len(body) {
				return false
			}
			*q += 2 // type index
			pairs := int(body[*q])<<8 | int(body[*q+1])
			*q += 2
			for i := 0; i < pairs; i++ {
				if *q+2 > len(body) {
					return false
				}
				*q += 2 // element name index
				if !skipValue(body, q) {
					return false
				}
			}
		case '[':
			if *q+2 > len(body) {
				return false
			}
			n := int(body[*q])<<8 | int(body[*q+1])
			*q += 2
			for i := 0; i < n; i++ {
				if !skipValue(body, q) {
					return false
				}
			}
		default:
			return false
		}
		return true
	}
	for n := u16(); n > 0; n-- {
		nameIdx := u16()
		ln := u32()
		if p+ln > len(classBytes) {
			t.Fatalf("class file truncated in class attributes")
		}
		if utf8s[nameIdx] == "RuntimeVisibleAnnotations" {
			body := classBytes[p : p+ln]
			if len(body) < 2 {
				return false
			}
			count := int(body[0])<<8 | int(body[1])
			q := 2
			for a := 0; a < count; a++ {
				if q+4 > len(body) {
					return false
				}
				typeIdx := int(body[q])<<8 | int(body[q+1])
				q += 2
				if typeIdx < len(utf8s) && utf8s[typeIdx] == want {
					return true
				}
				pairs := int(body[q])<<8 | int(body[q+1])
				q += 2
				for i := 0; i < pairs; i++ {
					if q+2 > len(body) {
						return false
					}
					q += 2 // element name index
					if !skipValue(body, &q) {
						return false
					}
				}
			}
		}
		p += ln
	}
	return false
}

// dexClassHasAnnotation reports whether the dex class def for
// classDesc carries a class annotation of annotationDesc. It
// parses the dex header, type ids, class defs (8 x uint32 each,
// annotations_off at +20) and the annotations directory — the
// same layout dexdump reads. A missing annotations directory is
// a plain false, never an error: the caller decides the verdict.
func dexClassHasAnnotation(t *testing.T, dex []byte, classDesc, annotationDesc string) bool {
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
			if p >= len(dex) {
				t.Fatalf("dex truncated in uleb128 at %d", p)
			}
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
	for i := 0; i < classDefsSize; i++ {
		def := classDefsOff + i*32
		if def+32 > len(dex) {
			t.Fatalf("dex truncated in class defs")
		}
		if types[u32(def)] != classDesc {
			continue
		}
		annotationsOff := u32(def + 20)
		if annotationsOff == 0 || annotationsOff+4 > len(dex) {
			return false
		}
		classAnnotationsOff := u32(annotationsOff)
		if classAnnotationsOff == 0 || classAnnotationsOff+4 > len(dex) {
			return false
		}
		size := u32(classAnnotationsOff)
		for k := 0; k < size; k++ {
			annotationOff := u32(classAnnotationsOff + 4 + k*4)
			if annotationOff+1 >= len(dex) {
				return false
			}
			typeIdx, _ := uleb(annotationOff + 1) // visibility byte first
			if typeIdx < len(types) && types[typeIdx] == annotationDesc {
				return true
			}
		}
		return false
	}
	t.Fatalf("class %s not defined in dex", classDesc)
	return false
}

// assertKotlinMetadata checks the Kotlin metadata gate (NDK audit
// P1-1): @Metadata survives on the component class in the shipped
// AndroidRuntime.jar and in classes.dex, the kotlin.Metadata
// annotation type itself is kept (not renamed away), and the
// .kotlin_module resources ship in the jar.
func assertKotlinMetadata(t *testing.T, aixPath string) {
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
	var ktDepsClass []byte
	var hasModule, hasMetadataClass bool
	for _, f := range jz.File {
		switch f.Name {
		case "META-INF/main.kotlin_module":
			hasModule = true
		case "kotlin/Metadata.class":
			hasMetadataClass = true
		case "com/example/ktdeps/KtDeps.class":
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			rc.Close()
			ktDepsClass = buf.Bytes()
		}
	}
	if !hasModule {
		t.Fatalf("META-INF/main.kotlin_module missing from AndroidRuntime.jar in %s (R8 strips it silently)", aixPath)
	}
	if !hasMetadataClass {
		t.Fatalf("kotlin/Metadata.class missing from AndroidRuntime.jar in %s (the annotation type was renamed away)", aixPath)
	}
	if ktDepsClass == nil {
		t.Fatalf("com/example/ktdeps/KtDeps.class missing from AndroidRuntime.jar in %s", aixPath)
	}
	if !classHasRuntimeAnnotation(t, ktDepsClass, "Lkotlin/Metadata;") {
		t.Fatalf("@Metadata missing from KtDeps.class in AndroidRuntime.jar in %s (R8 strips RuntimeVisibleAnnotations silently)", aixPath)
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
	if !dexClassHasAnnotation(t, dex, "Lcom/example/ktdeps/KtDeps;", "Lkotlin/Metadata;") {
		t.Fatalf("@Metadata missing from KtDeps in classes.dex of %s", aixPath)
	}
	t.Logf("%s: @Metadata in jar + dex, .kotlin_module in jar", aixPath)
}

func TestKtDepsBundlesStdlib(t *testing.T) {
	// A plain build: Kotlin projects shrink with R8 by default, so
	// assertStdlibBundled accepts the shrunk shape (mapping-file
	// evidence) as well as the literal Intrinsics shape.
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtDeps")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtDeps fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtDeps", nil)
	assertStdlibBundled(t, aixPath)
	// The plain build shrinks (Kotlin forces R8), so the metadata
	// shape is the stripped one: the pre-shrink strip drops
	// @Metadata from the plain component class, while the module
	// and the Metadata type still ship. An unshrunk build would
	// keep the annotation (assertKotlinMetadata); pick by whether
	// the build wrote a mapping file.
	if _, err := os.Stat(strings.TrimSuffix(aixPath, ".aix") + ".mapping.txt"); err == nil {
		assertKotlinMetadataStripped(t, aixPath)
	} else {
		assertKotlinMetadata(t, aixPath)
	}
}

// assertKotlinMetadataStripped is the NEW-13 counterpart of
// assertKotlinMetadata for shrunk builds: the pre-shrink strip
// drops @Metadata from the plain component class (it needs no
// metadata at runtime — no reflection, no ::class, no
// serialization), so the annotation must be ABSENT from
// KtDeps.class in the jar and in classes.dex, while the
// .kotlin_module resources and the kotlin.Metadata annotation
// type itself still ship (the strip touches neither, and
// @Serializable classes keep theirs — unit-tested in
// strip_debug_test.go).
func assertKotlinMetadataStripped(t *testing.T, aixPath string) {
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
	var ktDepsClass []byte
	var hasModule, hasMetadataClass bool
	for _, f := range jz.File {
		switch f.Name {
		case "META-INF/main.kotlin_module":
			hasModule = true
		case "kotlin/Metadata.class":
			hasMetadataClass = true
		case "com/example/ktdeps/KtDeps.class":
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(rc); err != nil {
				t.Fatal(err)
			}
			rc.Close()
			ktDepsClass = buf.Bytes()
		}
	}
	if !hasModule {
		t.Fatalf("META-INF/main.kotlin_module missing from AndroidRuntime.jar in %s (R8 strips it silently)", aixPath)
	}
	if !hasMetadataClass {
		t.Fatalf("kotlin/Metadata.class missing from AndroidRuntime.jar in %s (the annotation type was renamed away)", aixPath)
	}
	if ktDepsClass == nil {
		t.Fatalf("com/example/ktdeps/KtDeps.class missing from AndroidRuntime.jar in %s", aixPath)
	}
	if classHasRuntimeAnnotation(t, ktDepsClass, "Lkotlin/Metadata;") {
		t.Fatalf("@Metadata still on KtDeps.class in AndroidRuntime.jar in %s (NEW-13 strip did not run)", aixPath)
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
	if dexClassHasAnnotation(t, dex, "Lcom/example/ktdeps/KtDeps;", "Lkotlin/Metadata;") {
		t.Fatalf("@Metadata still on KtDeps in classes.dex of %s (NEW-13 strip did not run)", aixPath)
	}
	t.Logf("%s: @Metadata stripped from component, .kotlin_module in jar", aixPath)
}

// TestKtDepsR8StripsUnneededKotlinMetadata is the NEW-13 update of
// the old TestKtDepsR8KeepsKotlinMetadata gate (NDK audit P1-1):
// an R8 build of KtDeps must still ship the .kotlin_module
// resources and the kotlin.Metadata annotation type, but the
// @Metadata annotation itself is now dropped from the plain
// component class before shrinking — keeping it on every Kotlin
// class cost OneSignal ~700 KB of constant-pool strings plus the
// runtime classes the shrinkers kept alive through it, pushing
// the .aix over the 4 MB Designer limit. The component needs no
// metadata at runtime (no reflection, no ::class, no
// serialization); @Serializable classes keep theirs and
// kotlin-reflect builds skip the strip entirely (both covered by
// strip_debug_test.go unit tests).
func TestKtDepsR8StripsUnneededKotlinMetadata(t *testing.T) {
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtDeps")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtDeps fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	aixPath := buildKtDepsCopyFlags(t, bin, fixture, tmp, "KtDepsR8", nil, "--r8")
	// No assertStdlibBundled here: R8 repacks the stdlib classes
	// (kotlin/jvm/internal/Intrinsics.class becomes a repacked
	// name), so the jar-path/dex-path Intrinsics checks do not
	// apply to a shrunk build. Size + metadata are the R8 gate.
	assertKotlinMetadataStripped(t, aixPath)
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

// TestKtBasicNoKotlinKeyOldShapeBundlesStdlib (A8R4-01) proves the
// merge fallback is keyed on the compiled sources, not the config
// flag: a Kotlin project with NO `kotlin:` key and NO
// `kotlin_version:` pin, whose stdlib sits under `compile_time:`
// (the old-template shape), must bundle the stdlib — compile()
// already compiles its .kt files (R2-B4), so the fallback must
// cover it exactly like the keyed shape. Before the fix the build
// failed at the stdlib gate; the identical project with
// `kotlin: enabled: true` built fine. Gated on AIXFY_TEST_FULL=1
// like the old-shape test above: a full build is minutes.
func TestKtBasicNoKotlinKeyOldShapeBundlesStdlib(t *testing.T) {
	if os.Getenv("AIXFY_TEST_FULL") == "" {
		t.Skip("set AIXFY_TEST_FULL=1 to run the no-key old-shape build (a ~3 minute build)")
	}
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtBasic")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtBasic fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	rewrite := func(yml string) string {
		// Drop the version pin: neither it nor a `kotlin:` key
		// may imply Kotlin-on for this shape.
		yml = strings.Replace(yml, "kotlin_version: '2.4.21'\n", "", 1)
		// Move the stdlib from dependencies: to compile_time:.
		yml = strings.Replace(yml, "dependencies:\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'\n", "dependencies: []\n", 1)
		yml = strings.Replace(yml, "# compile_time:\n#   - 'com.example:foo-bar:1.2.3'",
			"compile_time:\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'", 1)
		return yml
	}
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtBasicNoKey", rewrite)
	if data, err := os.ReadFile(filepath.Join(tmp, "KtBasicNoKey", "aixfy.yml")); err != nil ||
		!strings.Contains(string(data), "compile_time:\n  - 'org.jetbrains.kotlin:kotlin-stdlib:2.4.21'") ||
		strings.Contains(string(data), "kotlin_version:") {
		t.Fatalf("no-key old-shape rewrite did not apply (err %v)", err)
	}
	assertStdlibBundled(t, aixPath)
}

// TestJavaProjectWithKotlinRefDepBundlesStdlib (A4-L1) proves the
// stdlib fallback can actually resolve: a Java project whose only
// Kotlin contact is a local dependency jar referencing kotlin/*
// (no stdlib in any box on a cold install) must bundle the stdlib
// instead of failing at the gate. Before the fix the fallback
// warned "Could not resolve the Kotlin runtime libraries" and the
// gate failed the build; the fix fetches the stdlib on demand
// into the build-libs box. The build shrinks (Kotlin in the
// merged dependencies forces R8, like a Kotlin project), so
// Intrinsics may be inlined away — assertStdlibBundled accepts
// the mapping-file evidence for a shrunk build. Gated on
// AIXFY_TEST_FULL=1 like the old-shape test above: a full build
// is minutes, and the default suite covers the fallback through
// the unit tests.
func TestJavaProjectWithKotlinRefDepBundlesStdlib(t *testing.T) {
	if os.Getenv("AIXFY_TEST_FULL") == "" {
		t.Skip("set AIXFY_TEST_FULL=1 to run the Kotlin-ref build (a ~2 minute build)")
	}
	root := repoRoot(t)
	fixture := filepath.Join(testProjectsDir(t), "KtMetaTest")
	if _, err := os.Stat(filepath.Join(fixture, "aixfy.yml")); err != nil {
		t.Skipf("KtMetaTest fixture not found at %s", fixture)
	}
	tmp := t.TempDir()
	bin := buildAixfyBinary(t, root, tmp)
	aixPath := buildKtDepsCopy(t, bin, fixture, tmp, "KtMetaTest", nil)
	assertStdlibBundled(t, aixPath)
}

// TestMergedJarsContainKotlin (A-P2-1): the Kotlin detector behind
// the keepKotlin flip — a jar counts as Kotlin when it carries a
// .kotlin_module entry or the kotlin.Metadata class itself; a plain
// Java jar, an empty list, and an unreadable jar do not.
func TestMergedJarsContainKotlin(t *testing.T) {
	dir := t.TempDir()
	modJar := filepath.Join(dir, "mod.jar")
	writeTestAar(t, modJar, map[string]string{
		"META-INF/foo.kotlin_module": "module",
		"com/example/Foo.class":      "fake-class",
	})
	metaJar := filepath.Join(dir, "meta.jar")
	writeTestAar(t, metaJar, map[string]string{
		"kotlin/Metadata.class": "fake-class",
		"com/example/Bar.class": "fake-class",
	})
	plainJar := filepath.Join(dir, "plain.jar")
	writeTestAar(t, plainJar, map[string]string{
		"com/example/Baz.class": "fake-class",
	})
	if !mergedJarsContainKotlin([]string{modJar}) {
		t.Fatalf("jar with .kotlin_module not detected as Kotlin")
	}
	if !mergedJarsContainKotlin([]string{metaJar}) {
		t.Fatalf("jar with kotlin/Metadata.class not detected as Kotlin")
	}
	if mergedJarsContainKotlin([]string{plainJar}) {
		t.Fatalf("plain Java jar detected as Kotlin")
	}
	if !mergedJarsContainKotlin([]string{plainJar, modJar}) {
		t.Fatalf("mixed jar list with one Kotlin jar not detected as Kotlin")
	}
	if mergedJarsContainKotlin(nil) || mergedJarsContainKotlin([]string{filepath.Join(dir, "missing.jar")}) {
		t.Fatalf("empty/missing jar list detected as Kotlin")
	}
}

// S14: the Kotlin-reference scan is memoized per build — the same
// jar list scanned twice must hit the memo (one entry), and a
// different list gets its own entry. The scan itself is exercised
// by the stdlib-gate tests above; this test pins the memo shape.
func TestKotlinRefScanMemoizedPerBuild(t *testing.T) {
	bc := &BuildCommand{}
	jars := []string{filepath.Join(t.TempDir(), "missing.jar")}
	_, _, found1 := bc.kotlinRefScan(jars)
	_, _, found2 := bc.kotlinRefScan(jars)
	if found1 != found2 {
		t.Fatalf("memoized scan returned different answers for the same list: %v vs %v", found1, found2)
	}
	if len(bc.kotlinRefMemo) != 1 {
		t.Fatalf("same list scanned twice must leave one memo entry, got %d", len(bc.kotlinRefMemo))
	}
	bc.kotlinRefScan([]string{filepath.Join(t.TempDir(), "other.jar")})
	if len(bc.kotlinRefMemo) != 2 {
		t.Fatalf("a different list must get its own memo entry, got %d entries", len(bc.kotlinRefMemo))
	}
}
