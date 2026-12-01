package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
)

func writeCppFile(t *testing.T, dir, rel, content string) string {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return abs
}

func boolPtr(b bool) *bool { return &b }

func TestParseCMakeTargets(t *testing.T) {
	dir := t.TempDir()
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
# add_library(ghost SHARED ghost.cpp) — commented out, must not count
add_library(native-lib SHARED native-lib.cpp)
add_library(helper STATIC helper.cpp)
add_library(second MODULE second.cpp)
add_library(native-lib SHARED native-lib.cpp)
add_library("quoted-lib" SHARED quoted.cpp)
`)
	targets, err := parseCMakeTargets(path)
	if err != nil {
		t.Fatalf("parseCMakeTargets: %v", err)
	}
	if len(targets) != 3 || targets[0] != "native-lib" || targets[1] != "second" || targets[2] != "quoted-lib" {
		t.Errorf("targets = %v, want [native-lib second quoted-lib]", targets)
	}

	// No shared-library target: loud failure, never a silent success.
	empty := writeCppFile(t, dir, "cpp2/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
add_library(only-static STATIC only.cpp)
`)
	if _, err := parseCMakeTargets(empty); err == nil || !strings.Contains(err.Error(), "no add_library") {
		t.Errorf("static-only CMakeLists gave error %v, want a 'no add_library' error", err)
	}
}

func TestFindCppSources(t *testing.T) {
	dir := t.TempDir()
	writeCppFile(t, dir, "cpp/native.cpp", "int f();")
	writeCppFile(t, dir, "cpp/sub/deep.c", "int g();")
	writeCppFile(t, dir, "cpp/upper.CPP", "int h();")
	writeCppFile(t, dir, "cpp/mixed.Cxx", "int i();")
	// FP2-28: assembly sources count — .S (preprocessed) and .s.
	writeCppFile(t, dir, "cpp/asm.S", "# asm")
	writeCppFile(t, dir, "cpp/lower.s", "# asm")
	writeCppFile(t, dir, "cpp/header.h", "// header, not a source")
	writeCppFile(t, dir, "cpp/notes.txt", "not code")
	writeCppFile(t, dir, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)")
	sources, err := findCppSources(dir)
	if err != nil {
		t.Fatalf("findCppSources: %v", err)
	}
	if len(sources) != 6 || sources[0] != "cpp/asm.S" || sources[1] != "cpp/lower.s" || sources[2] != "cpp/mixed.Cxx" || sources[3] != "cpp/native.cpp" || sources[4] != "cpp/sub/deep.c" || sources[5] != "cpp/upper.CPP" {
		t.Errorf("sources = %v, want [cpp/asm.S cpp/lower.s cpp/mixed.Cxx cpp/native.cpp cpp/sub/deep.c cpp/upper.CPP]", sources)
	}

	// No cpp/ dir at all: zero sources, no error (the caller
	// decides whether that is a loud failure).
	empty, err := findCppSources(t.TempDir())
	if err != nil || len(empty) != 0 {
		t.Errorf("missing cpp/ gave (%v, %v), want (nil, [])", empty, err)
	}
}

func TestNativeCppEnabled(t *testing.T) {
	// compile: true forces on even with no CMakeLists.txt.
	dir := t.TempDir()
	cfg := &config.Config{Native: &config.NativeConfig{Compile: boolPtr(true)}}
	if !nativeCppEnabled(dir, cfg) {
		t.Error("compile: true did not enable compilation")
	}
	// compile: false forces off even with a CMakeLists.txt.
	writeCppFile(t, dir, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\n")
	cfg.Native.Compile = boolPtr(false)
	if nativeCppEnabled(dir, cfg) {
		t.Error("compile: false still enabled compilation with a CMakeLists.txt present")
	}
	// Absent key: on exactly when cpp/CMakeLists.txt exists.
	cfg.Native.Compile = nil
	if !nativeCppEnabled(dir, cfg) {
		t.Error("absent compile key with a CMakeLists.txt did not enable compilation")
	}
	bare := t.TempDir()
	if nativeCppEnabled(bare, cfg) {
		t.Error("absent compile key with no CMakeLists.txt enabled compilation")
	}
	// No native: key at all: off, even with a CMakeLists.txt.
	if nativeCppEnabled(dir, &config.Config{}) {
		t.Error("no native: key enabled compilation")
	}
}

func TestFindNDKWithPath(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_NDK_HOME", "")
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")

	// No NDK anywhere under the temp HOME: nothing found.
	if dir, _ := findNDKWithPath(""); dir != "" {
		t.Errorf("findNDKWithPath with no NDK found %q", dir)
	}

	// ~/.aixfy/ndk (user-managed) is found.
	managed := filepath.Join(home, ".aixfy", "ndk")
	if err := os.MkdirAll(managed, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managed, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dir, ver := findNDKWithPath("")
	if dir != managed || ver != "28.2.13676358" {
		t.Errorf("findNDKWithPath = (%q, %q), want (%q, 28.2.13676358)", dir, ver, managed)
	}

	// An explicit ndk_path wins over the managed one; an
	// explicit path that is not a real NDK falls through.
	explicit := filepath.Join(home, "my-ndk")
	if err := os.MkdirAll(explicit, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(explicit, "source.properties"), []byte("Pkg.Revision = 27.0.0\nPkg.ReleaseName = r27\n"), 0644); err != nil {
		t.Fatal(err)
	}
	dir, ver = findNDKWithPath(explicit)
	if dir != explicit || ver != "27.0.0" {
		t.Errorf("explicit ndk_path gave (%q, %q), want the explicit dir", dir, ver)
	}
	junk := filepath.Join(home, "junk-ndk")
	if err := os.MkdirAll(junk, 0755); err != nil {
		t.Fatal(err)
	}
	dir, _ = findNDKWithPath(junk)
	if dir != managed {
		t.Errorf("invalid explicit ndk_path gave %q, want the fall-through to %q", dir, managed)
	}
}

func TestFindCMakeRealSDK(t *testing.T) {
	// The real sandbox SDK ships cmake 3.22.1 next to the NDK —
	// the discovery path the build actually uses. Skipped when
	// the SDK is absent.
	ndk := "/home/hatch/workspace/tools/android-sdk/ndk/28.2.13676358"
	if _, err := os.Stat(filepath.Join(ndk, "source.properties")); err != nil {
		t.Skip("no NDK in the sandbox, skipping real-cmake test")
	}
	cmake := findCMake(ndk)
	if cmake == "" {
		t.Fatal("findCMake found no cmake next to the real NDK")
	}
	if _, err := os.Stat(cmake); err != nil {
		t.Fatalf("findCMake returned a missing path: %s", cmake)
	}
	if ninja := findNinja(cmake); ninja == "" {
		t.Error("findNinja found no ninja next to the SDK cmake (it bundles one)")
	}
}

func TestCompileCppNativeFailures(t *testing.T) {
	// compile: true with no CMakeLists.txt: loud failure naming it.
	dir := t.TempDir()
	cfg := &config.Config{Native: &config.NativeConfig{Compile: boolPtr(true)}}
	if _, err := compileCppNative(dir, cfg); err == nil || !strings.Contains(err.Error(), "cpp/CMakeLists.txt") {
		t.Errorf("compile:true with no CMakeLists gave %v, want a CMakeLists error", err)
	}

	// CMakeLists present but zero C/C++ sources: loud failure,
	// never a silent success with no native code.
	writeCppFile(t, dir, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\nproject(x)\nadd_library(x SHARED x.cpp)\n")
	if _, err := compileCppNative(dir, cfg); err == nil || !strings.Contains(err.Error(), "no C/C++ source files") {
		t.Errorf("zero sources gave %v, want a 'no C/C++ source files' error", err)
	}

	// Sources present but no SHARED target: loud failure.
	writeCppFile(t, dir, "cpp/x.cpp", "int x();\n")
	writeCppFile(t, dir, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\nproject(x)\nadd_library(x STATIC x.cpp)\n")
	if _, err := compileCppNative(dir, cfg); err == nil || !strings.Contains(err.Error(), "no add_library") {
		t.Errorf("no SHARED target gave %v, want a 'no add_library' error", err)
	}

	// An explicit ndk_path that is not a real NDK: loud failure
	// naming the path (not a silent fall-through to another NDK).
	writeCppFile(t, dir, "cpp/CMakeLists.txt", "cmake_minimum_required(VERSION 3.10)\nproject(x)\nadd_library(x SHARED x.cpp)\n")
	cfg.Native.NdkPath = filepath.Join(dir, "not-an-ndk")
	if _, err := compileCppNative(dir, cfg); err == nil || !strings.Contains(err.Error(), "not a valid NDK directory") {
		t.Errorf("invalid ndk_path gave %v, want a 'not a valid NDK directory' error", err)
	}

	// A leading "~" in ndk_path expands to the home dir: a fake
	// NDK under ~/.aixfy/ndk must pass the validity check (and
	// fail later, at the missing toolchain file — not at "not a
	// valid NDK directory", which is what an unexpanded "~"
	// produced before the fix).
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	fakeNDK := filepath.Join(home, ".aixfy", "ndk")
	if err := os.MkdirAll(fakeNDK, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeNDK, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg.Native.NdkPath = "~/.aixfy/ndk"
	if _, err := compileCppNative(dir, cfg); err == nil || !strings.Contains(err.Error(), "android.toolchain.cmake") {
		t.Errorf("tilde ndk_path gave %v, want a toolchain error (proving ~ expanded to the fake NDK)", err)
	}

	// An armeabi-only target_abis with compile: true: loud
	// failure naming armeabi — never a silent success with no
	// native code (audit 2026-11-22 NDK slice, P1-4). The check
	// runs before NDK discovery, so this needs no NDK present.
	cfgArmeabi := &config.Config{Native: &config.NativeConfig{Compile: boolPtr(true), TargetABIs: []string{"armeabi"}}}
	if _, err := compileCppNative(dir, cfgArmeabi); err == nil || !strings.Contains(err.Error(), "armeabi") {
		t.Errorf("armeabi-only compile gave %v, want an error naming armeabi", err)
	}

	// Compilation disabled: (nil, nil), nothing compiled.
	cfg2 := &config.Config{Native: &config.NativeConfig{Compile: boolPtr(false)}}
	libs, err := compileCppNative(dir, cfg2)
	if err != nil || libs != nil {
		t.Errorf("compile:false gave (%v, %v), want (nil, nil)", libs, err)
	}
}

func TestCompileCppNativeReal(t *testing.T) {
	// A real CMake + NDK r28c compile for arm64-v8a AND
	// armeabi-v7a: each .so must exist, be a real ELF for its
	// ABI, be 16 KB-aligned, and be named after the
	// add_library target. The 32-bit build matters: NDK r28c
	// aligns 64-bit by default but 32-bit only to 4 KB unless
	// the max-page-size linker flags are passed (verified live
	// 2026-11-21 — an armeabi-v7a build without them came out
	// 0x1000 and the check rightly rejected it). Skipped when
	// the sandbox has no NDK or cmake. A second compile
	// exercises the incremental path (same outputs, no
	// reconfigure error).
	ndk := "/home/hatch/workspace/tools/android-sdk/ndk/28.2.13676358"
	if _, err := os.Stat(filepath.Join(ndk, "source.properties")); err != nil {
		t.Skip("no NDK in the sandbox, skipping real-compile test")
	}
	if findCMake(ndk) == "" {
		t.Skip("no cmake in the sandbox, skipping real-compile test")
	}
	dir := t.TempDir()
	writeCppFile(t, dir, "cpp/CMakeLists.txt", `cmake_minimum_required(VERSION 3.10)
project(cpptest)
add_library(cpptest SHARED cpptest.cpp)
`)
	writeCppFile(t, dir, "cpp/cpptest.cpp", `#include <jni.h>
JNIEXPORT jint JNICALL
Java_com_example_Test_compute(JNIEnv *env, jobject thiz, jint a, jint b) {
    (void) env; (void) thiz;
    return a * 1000 + b;
}
`)
	cfg := &config.Config{
		MinSDK: 21,
		Native: &config.NativeConfig{
			Compile:    boolPtr(true),
			TargetABIs: []string{"arm64-v8a", "armeabi-v7a"},
		},
	}
	libs, err := compileCppNative(dir, cfg)
	if err != nil {
		t.Fatalf("compileCppNative: %v", err)
	}
	if len(libs) != 2 {
		t.Fatalf("got %d libs, want 2", len(libs))
	}
	for _, lib := range libs {
		if lib.Name != "libcpptest.so" {
			t.Errorf("lib = %+v, want libcpptest.so", lib)
		}
		if lib.Size == 0 {
			t.Errorf("compiled .so for %s has zero size recorded", lib.ABI)
		}
		// checkELFMatchesABI covers machine + class + ET_DYN +
		// the 16 KB LOAD alignment — the whole point of this
		// test for the 32-bit ABI.
		if err := checkELFMatchesABI(lib.AbsPath, lib.ABI); err != nil {
			t.Errorf("compiled .so for %s failed the ELF check: %v", lib.ABI, err)
		}
	}
	// Second compile: incremental, same outputs, no error.
	libs2, err := compileCppNative(dir, cfg)
	if err != nil {
		t.Fatalf("second compileCppNative: %v", err)
	}
	if len(libs2) != 2 || libs2[0].Size != libs[0].Size || libs2[1].Size != libs[1].Size {
		t.Errorf("second compile gave %+v, want the same two libs", libs2)
	}
}

func TestNativeCompileABIs(t *testing.T) {
	// Default (no target_abis): the default pair (arm64-v8a +
	// armeabi-v7a, decided 2026-11-27 — was the three ABIs the NDK
	// can build). armeabi is excluded, the NDK cannot build it.
	cfg := &config.Config{Native: &config.NativeConfig{}}
	got := cfg.NativeCompileABIs()
	if len(got) != 2 || got[0] != "arm64-v8a" || got[1] != "armeabi-v7a" {
		t.Errorf("default NativeCompileABIs = %v, want [arm64-v8a armeabi-v7a]", got)
	}
	// Explicit list: armeabi is dropped (prebuilt only), the
	// rest pass through in order.
	cfg.Native.TargetABIs = []string{"armeabi", "arm64-v8a"}
	got = cfg.NativeCompileABIs()
	if len(got) != 1 || got[0] != "arm64-v8a" {
		t.Errorf("explicit NativeCompileABIs = %v, want [arm64-v8a]", got)
	}
	if got := (&config.Config{}).NativeCompileABIs(); got != nil {
		t.Errorf("no native: key NativeCompileABIs = %v, want nil", got)
	}
}

func TestNativePlatform(t *testing.T) {
	cfg := &config.Config{MinSDK: 21, Native: &config.NativeConfig{}}
	if got := cfg.NativePlatform(); got != 21 {
		t.Errorf("default NativePlatform = %d, want 21", got)
	}
	cfg.MinSDK = 24
	if got := cfg.NativePlatform(); got != 24 {
		t.Errorf("minSdk 24 NativePlatform = %d, want 24", got)
	}
	cfg.Native.Platform = 26
	if got := cfg.NativePlatform(); got != 26 {
		t.Errorf("explicit platform NativePlatform = %d, want 26", got)
	}
	if got := (&config.Config{}).NativePlatform(); got != 0 {
		t.Errorf("no native: key NativePlatform = %d, want 0", got)
	}
}

func TestConfigNativeCompileKeys(t *testing.T) {
	dir := t.TempDir()
	yml := `author: Test
version: '1.0'
min_sdk: 21
native:
  compile: true
  ndk_path: '/opt/android-ndk'
  platform: 24
  target_abis: ['arm64-v8a']
`
	path := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(path, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig with compile/ndk_path/platform: %v", err)
	}
	if cfg.Native == nil || cfg.Native.Compile == nil || !*cfg.Native.Compile {
		t.Fatalf("parsed native config = %+v, want compile: true", cfg.Native)
	}
	if cfg.Native.NdkPath != "/opt/android-ndk" {
		t.Errorf("ndk_path = %q, want /opt/android-ndk", cfg.Native.NdkPath)
	}
	if cfg.NativePlatform() != 24 {
		t.Errorf("NativePlatform = %d, want 24", cfg.NativePlatform())
	}

	// A platform below 21 fails strictly.
	yml2 := "author: Test\nmin_sdk: 21\nnative:\n  platform: 19\n"
	path2 := filepath.Join(dir, "aixfy2.yml")
	if err := os.WriteFile(path2, []byte(yml2), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(path2); err == nil || !strings.Contains(err.Error(), "platform 19") {
		t.Errorf("platform 19 gave error %v, want a platform-range error", err)
	}
}

// FP2-27: a variable-named target — the idiomatic
// `add_library(${PROJECT_NAME} SHARED ...)` — must resolve through
// project()/set(), not fail with "has no add_library target".
func TestParseCMakeTargetsVariableName(t *testing.T) {
	dir := t.TempDir()
	// ${PROJECT_NAME} from project().
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(nativecpp)
add_library(${PROJECT_NAME} SHARED main.cpp)
`)
	targets, err := parseCMakeTargets(path)
	if err != nil {
		t.Fatalf("variable target from project(): %v", err)
	}
	if len(targets) != 1 || targets[0] != "nativecpp" {
		t.Fatalf("targets = %v, want [nativecpp]", targets)
	}
	// ${VAR} from a simple set(), quoted and mixed with a literal.
	path2 := writeCppFile(t, dir, "cpp2/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
set(MYLIB mylib)
add_library("${MYLIB}" SHARED a.cpp)
add_library(prefix-${MYLIB} SHARED b.cpp)
`)
	targets, err = parseCMakeTargets(path2)
	if err != nil {
		t.Fatalf("variable target from set(): %v", err)
	}
	if len(targets) != 2 || targets[0] != "mylib" || targets[1] != "prefix-mylib" {
		t.Fatalf("targets = %v, want [mylib prefix-mylib]", targets)
	}
	// An unknown variable fails loudly naming it — a literal
	// "${UNKNOWN}" could never match the built lib${...}.so.
	path3 := writeCppFile(t, dir, "cpp3/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
add_library(${UNKNOWN} SHARED main.cpp)
`)
	if _, err := parseCMakeTargets(path3); err == nil || !strings.Contains(err.Error(), "UNKNOWN") {
		t.Fatalf("unknown-variable target gave error %v, want one naming UNKNOWN", err)
	}
}

// TestRunCMakeGrandchildHoldingPipeTimesOut (R2-N1): runCMake's
// 30-minute cap was not honored — a background grandchild holding
// stdout open kept CombinedOutput blocked past the deadline (the
// deadline killed the child, but nobody reaped the drain). The
// fake cmake below exits at once while its grandchild holds the
// pipe open; runCMake must give up at its timeout, not wait for
// the grandchild. The hold is 1 s: long past the 200 ms timeout,
// but over before the test returns — a grandchild still running
// at cleanup holds the .exe file, and on Windows a running
// executable cannot be deleted, so a longer hold fails the test
// on its TempDir cleanup.
func TestRunCMakeGrandchildHoldingPipeTimesOut(t *testing.T) {
	dir := t.TempDir()
	fake := writeFakeExe(t, dir, "fake-cmake", fakeExeBehavior{GrandchildHold: 1 * time.Second})
	oldTimeout := runCMakeTimeout
	runCMakeTimeout = 200 * time.Millisecond
	defer func() { runCMakeTimeout = oldTimeout }()
	start := time.Now()
	_, err := runCMake(fake, nil, dir)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("runCMake with a grandchild holding stdout open succeeded, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("runCMake error = %q, want it to name the timeout", err.Error())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("runCMake took %s, want it to give up at the timeout instead of waiting for the grandchild", elapsed)
	}
	// The grandchild still holds the fake's .exe file until its
	// hold expires; on Windows a running executable cannot be
	// deleted, so wait it out (with margin) before the TempDir
	// cleanup runs — otherwise the cleanup fails with "Access
	// is denied" and fails the test after it passed.
	time.Sleep(time.Until(start.Add(1500 * time.Millisecond)))
}

// TestParseCMakeTargetsSkipsImported (R2-N2): an IMPORTED SHARED
// target is not built by CMake — no .so is ever produced for it —
// so treating it as a build target fails the build later for the
// missing .so. Only real (non-imported) targets count.
func TestParseCMakeTargetsSkipsImported(t *testing.T) {
	dir := t.TempDir()
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
add_library(prebuilt SHARED IMPORTED)
set_target_properties(prebuilt PROPERTIES IMPORTED_LOCATION ${CMAKE_SOURCE_DIR}/libprebuilt.so)
add_library(native-lib SHARED native-lib.cpp)
add_library(other SHARED IMPORTED GLOBAL)
`)
	targets, err := parseCMakeTargets(path)
	if err != nil {
		t.Fatalf("parseCMakeTargets: %v", err)
	}
	if len(targets) != 1 || targets[0] != "native-lib" {
		t.Errorf("targets = %v, want [native-lib] (IMPORTED targets must be skipped)", targets)
	}

	// A source file literally named imported.cpp is NOT an
	// IMPORTED target — the word-boundary check must not eat it.
	named := writeCppFile(t, dir, "cpp3/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
add_library(real SHARED imported.cpp)
`)
	namedTargets, err := parseCMakeTargets(named)
	if err != nil {
		t.Fatalf("parseCMakeTargets (imported.cpp source): %v", err)
	}
	if len(namedTargets) != 1 || namedTargets[0] != "real" {
		t.Errorf("targets = %v, want [real] (a source named imported.cpp is not IMPORTED)", namedTargets)
	}

	// A CMakeLists with ONLY imported targets builds nothing
	// shippable: loud failure, never a phantom target.
	onlyImported := writeCppFile(t, dir, "cpp2/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
add_library(prebuilt SHARED IMPORTED)
`)
	if _, err := parseCMakeTargets(onlyImported); err == nil || !strings.Contains(err.Error(), "no add_library") {
		t.Errorf("imported-only CMakeLists gave error %v, want a 'no add_library' error", err)
	}
}

// TestFindCppSourcesFollowsSymlinkedDirs (R2-N3): findCppSources
// silently dropped symlinked source directories — WalkDir never
// descends into them — so sources reachable only through a symlink
// were never compiled, contradicting the function's own comment
// (which only rejects symlinks escaping the project).
func TestFindCppSourcesFollowsSymlinkedDirs(t *testing.T) {
	dir := t.TempDir()
	writeCppFile(t, dir, "cpp/real/real.cpp", "int real();")
	writeCppFile(t, dir, "cpp/top.cpp", "int top();")
	if err := os.Symlink(filepath.Join(dir, "cpp", "real"), filepath.Join(dir, "cpp", "link")); err != nil {
		t.Fatal(err)
	}
	sources, err := findCppSources(dir)
	if err != nil {
		t.Fatalf("findCppSources: %v", err)
	}
	want := []string{"cpp/link/real.cpp", "cpp/real/real.cpp", "cpp/top.cpp"}
	if len(sources) != len(want) {
		t.Fatalf("sources = %v, want %v", sources, want)
	}
	for i, w := range want {
		if sources[i] != w {
			t.Errorf("sources[%d] = %q, want %q (full list %v)", i, sources[i], w, sources)
		}
	}

	// A symlinked dir escaping the project is still rejected
	// loudly, never silently compiled (or silently dropped).
	outside := t.TempDir()
	writeCppFile(t, outside, "evil.cpp", "int evil();")
	dir2 := t.TempDir()
	writeCppFile(t, dir2, "cpp/ok.cpp", "int ok();")
	if err := os.Symlink(outside, filepath.Join(dir2, "cpp", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := findCppSources(dir2); err == nil || !strings.Contains(err.Error(), "escapes the project") {
		t.Errorf("escaping symlinked dir gave error %v, want an 'escapes the project' error", err)
	}

	// A symlink loop must fail loudly, never recurse forever.
	dir3 := t.TempDir()
	writeCppFile(t, dir3, "cpp/a/loop.cpp", "int loop();")
	if err := os.Symlink(filepath.Join(dir3, "cpp"), filepath.Join(dir3, "cpp", "a", "back")); err != nil {
		t.Fatal(err)
	}
	if _, err := findCppSources(dir3); err == nil || !strings.Contains(err.Error(), "symlink loop") {
		t.Errorf("symlink loop gave error %v, want a 'symlink loop' error", err)
	}
}

// TestParseCMakeTargetsDedupCaseInsensitive (R2-N5): on a
// case-insensitive filesystem (Windows, macOS) libFoo.so and
// libfoo.so are the same staged file, so two targets differing
// only by case must collapse to one — the first spelling wins —
// instead of both being built and one overwriting the other.
func TestParseCMakeTargetsDedupCaseInsensitive(t *testing.T) {
	dir := t.TempDir()
	path := writeCppFile(t, dir, "cpp/CMakeLists.txt", `
cmake_minimum_required(VERSION 3.10)
project(test)
add_library(Foo SHARED foo.cpp)
add_library(foo SHARED foo.cpp)
add_library(BAR SHARED bar.cpp)
`)
	targets, err := parseCMakeTargets(path)
	if err != nil {
		t.Fatalf("parseCMakeTargets: %v", err)
	}
	if len(targets) != 2 || targets[0] != "Foo" || targets[1] != "BAR" {
		t.Errorf("targets = %v, want [Foo BAR] (case-insensitive dedup, first spelling wins)", targets)
	}
}
