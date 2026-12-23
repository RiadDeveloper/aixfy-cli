package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
)

func writeDirectFixture(t *testing.T, cmakeLists string, sources ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "cpp"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cpp", "CMakeLists.txt"), []byte(cmakeLists), 0644); err != nil {
		t.Fatal(err)
	}
	for _, s := range sources {
		p := filepath.Join(dir, "cpp", s)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("// fixture\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestParseCMakeSubsetFixtureShape(t *testing.T) {
	dir := writeDirectFixture(t, `
cmake_minimum_required(VERSION 3.10)
project(nativecpp)
add_library(nativecpp SHARED nativecpp.cpp)
find_library(log-lib log)
target_link_libraries(nativecpp ${log-lib})
target_compile_options(nativecpp PRIVATE -g)
`, "nativecpp.cpp")
	proj, err := parseCMakeSubset(dir, filepath.Join(dir, "cpp", "CMakeLists.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.targets) != 1 || proj.targets[0].name != "nativecpp" {
		t.Fatalf("targets = %+v", proj.targets)
	}
	tgt := proj.targets[0]
	if len(tgt.sources) != 1 || tgt.sources[0] != "nativecpp.cpp" {
		t.Errorf("sources = %v", tgt.sources)
	}
	if len(tgt.linkLibs) != 1 || tgt.linkLibs[0] != "log" {
		t.Errorf("linkLibs = %v, want [log] via find_library", tgt.linkLibs)
	}
	if len(tgt.options) != 1 || tgt.options[0] != "-g" {
		t.Errorf("options = %v", tgt.options)
	}
}

func TestParseCMakeSubsetIfAndroidAndStaticMerge(t *testing.T) {
	dir := writeDirectFixture(t, `
project(x)
set(SOURCES main.cpp util.cpp)
add_library(helper STATIC helper.cpp)
target_include_directories(helper PUBLIC include)
if(ANDROID)
  add_library(x SHARED ${SOURCES})
  target_link_libraries(x helper log)
else()
  add_library(x SHARED desktop.cpp)
endif()
`, "main.cpp", "util.cpp", "helper.cpp", "desktop.cpp")
	proj, err := parseCMakeSubset(dir, filepath.Join(dir, "cpp", "CMakeLists.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.targets) != 2 {
		t.Fatalf("targets = %d, want helper + x (else branch skipped)", len(proj.targets))
	}
	x := proj.byName["x"]
	if len(x.sources) != 2 {
		t.Errorf("x sources = %v, want the set() list", x.sources)
	}
	libs, merged, err := resolveDirectLinkLibs(dir, proj, x, "arm64-v8a",
		map[string][]string{"helper": {"helper.o"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(merged) != 1 || merged[0] != "helper.o" {
		t.Errorf("merged = %v, want helper objects", merged)
	}
	if len(libs) != 1 || libs[0] != "-llog" {
		t.Errorf("libs = %v, want [-llog]", libs)
	}
}

// SoundTouch shape (phone report 2026-12-23): headers live in
// cpp/soundtouch/include, sources in cpp/soundtouch/source, and
// the CMakeLists declares both as relative include dirs. The
// parser stored them raw, so clang resolved -Isoundtouch/include
// against the project root and STTypes.h was "not found".
// Relative include/link dirs must resolve against cpp/, like
// CMake and like source paths already did.
func TestParseCMakeSubsetRelativeIncludeDirs(t *testing.T) {
	dir := writeDirectFixture(t, `
cmake_minimum_required(VERSION 3.10)
project(soundtouch)
include_directories(global/inc)
add_library(soundtouch SHARED
  soundtouch/source/SoundTouch/AAFilter.cpp
  jni_soundtouch.cpp)
target_include_directories(soundtouch PRIVATE
  soundtouch/include
  soundtouch/source/SoundTouch)
target_compile_options(soundtouch PRIVATE -Iextra/inc)
link_directories(prebuilt)
find_library(log-lib log)
target_link_libraries(soundtouch ${log-lib})
`, "soundtouch/source/SoundTouch/AAFilter.cpp", "jni_soundtouch.cpp")
	proj, err := parseCMakeSubset(dir, filepath.Join(dir, "cpp", "CMakeLists.txt"))
	if err != nil {
		t.Fatal(err)
	}
	tgt := proj.byName["soundtouch"]
	want := []string{
		filepath.Join(dir, "cpp", "global", "inc"),
		filepath.Join(dir, "cpp", "soundtouch", "include"),
		filepath.Join(dir, "cpp", "soundtouch", "source", "SoundTouch"),
	}
	if len(tgt.includes) != len(want) {
		t.Fatalf("includes = %v, want %v", tgt.includes, want)
	}
	for i, w := range want {
		if tgt.includes[i] != w {
			t.Errorf("includes[%d] = %q, want %q", i, tgt.includes[i], w)
		}
	}
	if len(tgt.options) != 1 || tgt.options[0] != "-I"+filepath.Join(dir, "cpp", "extra", "inc") {
		t.Errorf("options = %v, want -I resolved against cpp/", tgt.options)
	}
	if len(tgt.linkOptions) != 1 || tgt.linkOptions[0] != "-L"+filepath.Join(dir, "cpp", "prebuilt") {
		t.Errorf("linkOptions = %v, want -L resolved against cpp/", tgt.linkOptions)
	}
}

func TestParseCMakeSubsetUnsupportedLoud(t *testing.T) {
	for _, tc := range []struct{ name, cmake, want string }{
		{"subdir", "project(x)\nadd_subdirectory(sub)\nadd_library(x SHARED x.cpp)\n", "add_subdirectory"},
		{"find_package", "project(x)\nfind_package(Foo)\nadd_library(x SHARED x.cpp)\n", "find_package"},
		{"genex", "project(x)\nadd_library(x SHARED x.cpp)\ntarget_compile_definitions(x PRIVATE V=$<CONFIG>)\n", "generator expressions"},
		{"unknown var", "project(x)\nadd_library(x SHARED ${NOPE}.cpp)\n", "unknown CMake variable"},
		{"no shared", "project(x)\nadd_library(x STATIC x.cpp)\n", "no add_library"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeDirectFixture(t, tc.cmake, "x.cpp")
			_, err := parseCMakeSubset(dir, filepath.Join(dir, "cpp", "CMakeLists.txt"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestDirectFlagsAndLinkArgs(t *testing.T) {
	tc := nativeToolchain{clang: "/native/libaixfy_clang.so", lld: "/native/libaixfy_lld.so", root: "/tc"}
	proj := &cmakeProject{vars: map[string]string{}}
	tgt := &cmakeTarget{name: "x", kind: "SHARED", defines: []string{"FOO=1"}, includes: []string{"inc"}}
	for abi, wantTriple := range map[string]string{
		"arm64-v8a":   "aarch64-linux-android21",
		"armeabi-v7a": "armv7a-linux-androideabi21",
		"x86_64":      "x86_64-linux-android21",
	} {
		target, ok := directTargetForABI(abi)
		if !ok {
			t.Fatalf("no target for %s", abi)
		}
		args := directCompileFlags(tc, target, 21, tgt, proj, "x.cpp", "x.o", "x.o.d")
		joined := strings.Join(args, " ")
		for _, want := range []string{"-target " + wantTriple, "--sysroot=/tc/sysroot",
			"-resource-dir=/tc/resource", "-Oz", "-flto", "-fvisibility=hidden",
			"-nostdlib++", "c++/v1", "-DFOO=1", "-Iinc"} {
			if !strings.Contains(joined, want) {
				t.Errorf("%s compile args missing %q: %s", abi, want, joined)
			}
		}
		link := directLinkArgs(tc, target, abi, 21, tgt, proj,
			[]string{"x.o"}, "libx.so", "libx.so", []string{"-llog"})
		ljoined := strings.Join(link, " ")
		for _, want := range []string{"-flavor gnu", "max-page-size=16384",
			"common-page-size=16384", "--gc-sections", "-soname libx.so",
			"crtbegin_so.o", "crtend_so.o", "libc++_static.a", "libc++abi.a",
			"libclang_rt.builtins-", "-llog", "-lc"} {
			if !strings.Contains(ljoined, want) {
				t.Errorf("%s link args missing %q: %s", abi, want, ljoined)
			}
		}
		if strings.Contains(ljoined, "c++_shared") {
			t.Errorf("%s link args must not link libc++_shared: %s", abi, ljoined)
		}
	}
}

func TestAppNativeToolchainRouting(t *testing.T) {
	// Neither variable: desktop path, not present.
	t.Setenv("AIXFY_CLANG", "")
	t.Setenv("AIXFY_NATIVE_TOOLCHAIN", "")
	if _, present, err := appNativeToolchain(); present || err != nil {
		t.Errorf("unset pair: present=%v err=%v", present, err)
	}
	// Half-set: loud.
	t.Setenv("AIXFY_CLANG", "/x/libaixfy_clang.so")
	if _, _, err := appNativeToolchain(); err == nil {
		t.Error("half-set pair must fail loudly")
	}
	// Complete fixture tree: present.
	root := t.TempDir()
	for _, rel := range []string{"lib", "resource/include", "sysroot/usr/include"} {
		if err := os.MkdirAll(filepath.Join(root, rel), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "sysroot/usr/include/jni.h"), []byte(""), 0644); err != nil {
		t.Fatal(err)
	}
	clang := filepath.Join(root, "libaixfy_clang.so")
	lld := filepath.Join(root, "libaixfy_lld.so")
	for _, p := range []string{clang, lld} {
		if err := os.WriteFile(p, []byte("elf"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AIXFY_CLANG", clang)
	t.Setenv("AIXFY_LLD", lld)
	t.Setenv("AIXFY_NATIVE_TOOLCHAIN", root)
	tc, present, err := appNativeToolchain()
	if err != nil || !present {
		t.Fatalf("complete pair: present=%v err=%v", present, err)
	}
	if env := tc.env(); len(env) != 1 || !strings.HasPrefix(env[0], "LD_LIBRARY_PATH="+filepath.Join(root, "lib")) {
		t.Errorf("env = %v", env)
	}
}

func TestDirectPlatformTooNewLoud(t *testing.T) {
	dir := writeDirectFixture(t, "project(x)\nadd_library(x SHARED x.cpp)\n", "x.cpp")
	compile := true
	cfg := &config.Config{Native: &config.NativeConfig{Compile: &compile, Platform: 36}}
	tc := nativeToolchain{clang: "/nope", lld: "/nope", root: "/nope"}
	_, err := compileCppNativeDirect(dir, cfg, tc)
	if err == nil || !strings.Contains(err.Error(), "API 35") {
		t.Errorf("err = %v, want platform-too-new naming API 35", err)
	}
}
