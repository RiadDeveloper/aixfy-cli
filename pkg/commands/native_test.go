package commands

import (
	"archive/zip"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// writeTestELF writes a minimal ELF shared-object header for the
// given class/machine — just enough for debug/elf to parse the
// header (one PT_LOAD program header, 16 KB-aligned) and no
// sections. Used so the tests exercise the real ELF checks
// without needing an NDK.
func writeTestELF(t *testing.T, path string, is64 bool, machine uint16) {
	t.Helper()
	writeTestELFAlign(t, path, is64, machine, 0x4000)
}

// writeTestELFAlign is writeTestELF with an explicit p_align on
// its single PT_LOAD segment — an align below 0x4000 exercises
// the 16 KB page-size check.
func writeTestELFAlign(t *testing.T, path string, is64 bool, machine uint16, align uint64) {
	t.Helper()
	var ident [16]byte
	ident[0] = 0x7f
	ident[1] = 'E'
	ident[2] = 'L'
	ident[3] = 'F'
	if is64 {
		ident[4] = 2
	} else {
		ident[4] = 1
	}
	ident[5] = 1 // little-endian
	ident[6] = 1 // version
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(ident[:]); err != nil {
		t.Fatal(err)
	}
	w16 := func(v uint16) { _ = binary.Write(f, binary.LittleEndian, v) }
	w32 := func(v uint32) { _ = binary.Write(f, binary.LittleEndian, v) }
	w64 := func(v uint64) { _ = binary.Write(f, binary.LittleEndian, v) }
	w16(3)       // ET_DYN
	w16(machine) // e_machine
	w32(1)       // version
	if is64 {
		w64(0)  // entry
		w64(64) // phoff: right after the 64-byte header
		w64(0)  // shoff
		w32(0)  // flags
		w16(64) // ehsize
		w16(56) // phentsize
		w16(1)  // phnum
		w16(0)  // shentsize
		w16(0)  // shnum
		w16(0)  // shstrndx
		// One PT_LOAD program header.
		w32(1) // PT_LOAD
		w32(5) // R+X
		w64(0) // offset
		w64(0) // vaddr
		w64(0) // paddr
		w64(0) // filesz
		w64(0) // memsz
		w64(align)
	} else {
		w32(0)  // entry
		w32(52) // phoff: right after the 52-byte header
		w32(0)  // shoff
		w32(0)  // flags
		w16(52) // ehsize
		w16(32) // phentsize
		w16(1)  // phnum
		w16(0)  // shentsize
		w16(0)  // shnum
		w16(0)  // shstrndx
		// One PT_LOAD program header.
		w32(1) // PT_LOAD
		w32(0) // offset
		w32(0) // vaddr
		w32(0) // paddr
		w32(0) // filesz
		w32(0) // memsz
		w32(5) // R+X
		w32(uint32(align))
	}
}

func writeNativeFixture(t *testing.T, dir, rel string, is64 bool, machine uint16) string {
	t.Helper()
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		t.Fatal(err)
	}
	writeTestELF(t, abs, is64, machine)
	return abs
}

// TestCopyNativeLibsOutOfTargetWarnsOnce (A8R8-01): an out-of-target
// .so must not be warned about again in copyNativeLibs —
// validateNativeBuildInfos already announced the drop, naming the
// declaring component, and an undeclared staged lib fails that step
// loudly first, so this warning could never be the only one. The
// lib is still dropped from the staged set.
func TestCopyNativeLibsOutOfTargetWarnsOnce(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIXFY_HOME", dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Native: &config.NativeConfig{
		TargetABIs: []string{"arm64-v8a", "armeabi-v7a"},
	}}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), validatedNative: []NativeLib{
		{Entry: "jni/x86_64/libnativetest.so", ABI: "x86_64", Name: "libnativetest.so", AbsPath: filepath.Join(dir, "jni", "x86_64", "libnativetest.so"), Size: 100},
	}}
	out := captureStdout(t, func() {
		if err := bc.copyNativeLibs(cfg); err != nil {
			t.Fatalf("copyNativeLibs: %v", err)
		}
	})
	if strings.Contains(out, "is not staged") {
		t.Fatalf("out-of-target .so warned again in copyNativeLibs; output was:\n%s", out)
	}
	if strings.Contains(out, "not in target_abis") {
		t.Fatalf("out-of-target .so warned again in copyNativeLibs; output was:\n%s", out)
	}
	if len(bc.validatedNative) != 0 {
		t.Fatalf("out-of-target lib must be dropped from validatedNative, got %+v", bc.validatedNative)
	}
}

func TestNativeBuildInfoNameRoundTrip(t *testing.T) {
	cases := map[string]string{
		"armeabi":     "libfoo.so",
		"armeabi-v7a": "libfoo.so-v7a",
		"arm64-v8a":   "libfoo.so-v8a",
		"x86_64":      "libfoo.so-x8a",
	}
	for abi, want := range cases {
		if got := NativeBuildInfoName(abi, "libfoo.so"); got != want {
			t.Errorf("NativeBuildInfoName(%q) = %q, want %q", abi, got, want)
		}
		gotABI, gotName, ok := parseNativeBuildInfoName(want)
		if !ok || gotABI != abi || gotName != "libfoo.so" {
			t.Errorf("parseNativeBuildInfoName(%q) = (%q, %q, %v), want (%q, libfoo.so, true)", want, gotABI, gotName, ok, abi)
		}
	}
	if _, _, ok := parseNativeBuildInfoName("libfoo"); ok {
		t.Error("parseNativeBuildInfoName accepted a non-.so entry")
	}
	if _, _, ok := parseNativeBuildInfoName("libfoo.so-v9a"); ok {
		t.Error("parseNativeBuildInfoName accepted an unknown suffix")
	}
}

func TestValidateNativeLibsValid(t *testing.T) {
	dir := t.TempDir()
	writeNativeFixture(t, dir, "jni/armeabi-v7a/libfoo.so", false, 40) // EM_ARM
	writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)   // EM_AARCH64
	writeNativeFixture(t, dir, "jni/x86_64/libfoo.so", true, 62)       // EM_X86_64
	// Neither a stray non-.so file nor a directory named *.so in a
	// staging ABI dir is a library — neither may trip the
	// unlisted-.so check.
	_ = os.WriteFile(filepath.Join(dir, "jni", "arm64-v8a", "README.txt"), []byte("notes"), 0644)
	if err := os.MkdirAll(filepath.Join(dir, "jni", "arm64-v8a", "libdir.so"), 0755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.NativeConfig{JniLibs: []string{
		"jni/armeabi-v7a/libfoo.so",
		"jni/arm64-v8a/libfoo.so",
		"jni/x86_64/libfoo.so",
	}}
	libs, err := ValidateNativeLibs(dir, cfg)
	if err != nil {
		t.Fatalf("ValidateNativeLibs: %v", err)
	}
	if len(libs) != 3 {
		t.Fatalf("got %d libs, want 3", len(libs))
	}
	if libs[0].ABI != "armeabi-v7a" || libs[0].Name != "libfoo.so" {
		t.Errorf("first lib = %+v, want armeabi-v7a/libfoo.so", libs[0])
	}
	if libs[0].Size == 0 {
		t.Error("lib Size was not recorded")
	}
}

// TestValidateNativeLibsAlignZeroOrOne (B-P2-12): a LOAD segment
// with p_align 0 or 1 means "no alignment constraint" in the ELF
// spec — such a .so loads fine on any page size and must validate.
// (The old check rejected every p_align below 0x4000, including
// 0/1; the NativeTest fixture .so files carry p_align 1 on one
// segment and used to fail here.)
func TestValidateNativeLibsAlignZeroOrOne(t *testing.T) {
	for _, align := range []uint64{0, 1} {
		dir := t.TempDir()
		abs := filepath.Join(dir, "jni", "arm64-v8a")
		if err := os.MkdirAll(abs, 0755); err != nil {
			t.Fatal(err)
		}
		writeTestELFAlign(t, filepath.Join(abs, "libfoo.so"), true, 183, align)
		libs, err := ValidateNativeLibs(dir, &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libfoo.so"}})
		if err != nil {
			t.Fatalf("p_align %d: ValidateNativeLibs: %v", align, err)
		}
		if len(libs) != 1 {
			t.Fatalf("p_align %d: got %d libs, want 1", align, len(libs))
		}
	}
}

func TestValidateNativeLibsNil(t *testing.T) {
	libs, err := ValidateNativeLibs(t.TempDir(), nil)
	if err != nil || libs != nil {
		t.Errorf("nil config gave (%v, %v), want (nil, nil)", libs, err)
	}
}

func TestValidateNativeLibsFailures(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(dir string)
		entries []string
		wantSub string
	}{
		{
			"missing file", nil,
			[]string{"jni/arm64-v8a/libfoo.so"}, "does not exist",
		},
		{
			"unknown ABI dir",
			func(dir string) { writeNativeFixture(t, dir, "jni/mips/libfoo.so", true, 183) },
			[]string{"jni/mips/libfoo.so"}, "not a known ABI",
		},
		{
			"bare .so with no ABI dir",
			func(dir string) { writeNativeFixture(t, dir, "jni/libfoo.so", true, 183) },
			[]string{"jni/libfoo.so"}, "not a known ABI",
		},
		{
			"not a .so",
			func(dir string) {
				p := filepath.Join(dir, "jni", "arm64-v8a", "libfoo.txt")
				_ = os.MkdirAll(filepath.Dir(p), 0755)
				_ = os.WriteFile(p, []byte("x"), 0644)
			},
			[]string{"jni/arm64-v8a/libfoo.txt"}, "not a .so file",
		},
		{
			"text file renamed to .so",
			func(dir string) {
				p := filepath.Join(dir, "jni", "arm64-v8a", "libfoo.so")
				_ = os.MkdirAll(filepath.Dir(p), 0755)
				_ = os.WriteFile(p, []byte("this is not an ELF file"), 0644)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "not a valid ELF",
		},
		{
			"wrong machine for the ABI dir",
			func(dir string) { writeNativeFixture(t, dir, "jni/armeabi-v7a/libfoo.so", true, 183) },
			[]string{"jni/armeabi-v7a/libfoo.so"}, "wrong architecture",
		},
		{
			"wrong class for the ABI dir",
			func(dir string) { writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", false, 40) },
			[]string{"jni/arm64-v8a/libfoo.so"}, "64-bit",
		},
		{
			"LOAD segment below 16 KB alignment",
			func(dir string) {
				abs := filepath.Join(dir, "jni", "arm64-v8a")
				if err := os.MkdirAll(abs, 0755); err != nil {
					t.Fatal(err)
				}
				writeTestELFAlign(t, filepath.Join(abs, "libfoo.so"), true, 183, 0x1000)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "16 KB",
		},
		{
			"duplicate ABI and name",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "other/arm64-v8a/libfoo.so", true, 183)
			},
			[]string{"jni/arm64-v8a/libfoo.so", "other/arm64-v8a/libfoo.so"}, "both stage as files/arm64-v8a/libfoo.so",
		},
		{
			"duplicate differing only by case",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "other/arm64-v8a/LibFoo.so", true, 183)
			},
			[]string{"jni/arm64-v8a/libfoo.so", "other/arm64-v8a/LibFoo.so"}, "both stage as files/arm64-v8a/libfoo.so",
		},
		{
			"absolute path",
			nil,
			[]string{"/tmp/libfoo.so"}, "not absolute",
		},
		{
			"escaping path",
			nil,
			[]string{"../libfoo.so"}, "escapes the project directory",
		},
		{
			"directory, not a file",
			func(dir string) { _ = os.MkdirAll(filepath.Join(dir, "jni", "arm64-v8a", "libfoo.so"), 0755) },
			[]string{"jni/arm64-v8a/libfoo.so"}, "is a directory",
		},
		{
			"unlisted .so in the same ABI dir",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "jni/arm64-v8a/libextra.so", true, 183)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "not listed in native.jni_libs",
		},
		{
			"unlisted .so in another ABI dir under the same root",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "jni/armeabi-v7a/libextra.so", false, 40)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "not listed in native.jni_libs",
		},
		{
			"unlisted .so nested under an ABI dir",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "jni/arm64-v8a/sub/libextra.so", true, 183)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "not listed in native.jni_libs",
		},
		{
			"nested .so sharing a listed basename is still unlisted",
			func(dir string) {
				writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
				writeNativeFixture(t, dir, "jni/arm64-v8a/sub/libfoo.so", true, 183)
			},
			[]string{"jni/arm64-v8a/libfoo.so"}, "not listed in native.jni_libs",
		},
		{
			"whole jni tree with no jni_libs entries",
			func(dir string) { writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183) },
			[]string{}, "not listed in native.jni_libs",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup != nil {
				tc.setup(dir)
			}
			_, err := ValidateNativeLibs(dir, &config.NativeConfig{JniLibs: tc.entries})
			if err == nil {
				t.Fatalf("expected an error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestValidateNativeLibsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "libfoo.so")
	writeTestELF(t, outside, true, 183)
	linkDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(linkDir, "libfoo.so")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	_, err := ValidateNativeLibs(dir, &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libfoo.so"}})
	if err == nil || !strings.Contains(err.Error(), "escapes the project directory") {
		t.Errorf("symlink escape gave error %v, want an escape error", err)
	}
}

func TestStageNativeLibsLayout(t *testing.T) {
	dir := t.TempDir()
	writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
	writeNativeFixture(t, dir, "jni/armeabi-v7a/libfoo.so", false, 40)
	libs, err := ValidateNativeLibs(dir, &config.NativeConfig{JniLibs: []string{
		"jni/arm64-v8a/libfoo.so", "jni/armeabi-v7a/libfoo.so",
	}})
	if err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	staged, err := stageNativeLibs(raw, libs, "")
	if err != nil {
		t.Fatalf("stageNativeLibs: %v", err)
	}
	for _, want := range []string{"files/arm64-v8a/libfoo.so", "files/armeabi-v7a/libfoo.so"} {
		if _, err := os.Stat(filepath.Join(raw, filepath.FromSlash(want))); err != nil {
			t.Errorf("staged file %s missing: %v", want, err)
		}
	}
	if len(staged) != 2 || staged[0].Stripped {
		t.Errorf("unstripped staging gave %+v, want 2 entries with Stripped=false", staged)
	}
	// No triple copy, no flat copy: exactly the two staged files.
	var found []string
	_ = filepath.WalkDir(filepath.Join(raw, "files"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(raw, p)
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if len(found) != 2 {
		t.Errorf("staged files = %v, want exactly the two files/<abi>/libfoo.so entries", found)
	}
}

func TestStageNativeLibsStripRealTool(t *testing.T) {
	// Runs the real llvm-strip from the sandbox NDK over a real
	// staged .so (the NativeTest fixture's arm64 build, compiled
	// with -g so there is debug info to strip) and checks the file
	// stays a valid ELF for its ABI and gets smaller. Skipped when
	// no NDK or no fixture .so is present (same convention as the
	// AIDL real-tool test).
	ndk := "/home/hatch/workspace/tools/android-sdk/ndk/28.2.13676358"
	strip := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", "linux-x86_64", "bin", "llvm-strip")
	fixtureSo := "/home/hatch/workspace/aixfy-test-projects/NativeTest/jni/arm64-v8a/libnativetest.so"
	if _, err := os.Stat(strip); err != nil {
		t.Skip("no NDK llvm-strip in the sandbox, skipping real-strip test")
	}
	orig, err := os.ReadFile(fixtureSo)
	if err != nil {
		t.Skip("no NativeTest fixture .so yet, skipping real-strip test")
	}
	dir := t.TempDir()
	dst := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "libnativetest.so"), orig, 0644); err != nil {
		t.Fatal(err)
	}
	libs, err := ValidateNativeLibs(dir, &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/libnativetest.so"}})
	if err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(dir, ".AIXFY", "build", "raw")
	staged, err := stageNativeLibs(raw, libs, strip)
	if err != nil {
		t.Fatalf("stageNativeLibs with strip: %v", err)
	}
	if !staged[0].Stripped {
		t.Error("Stripped was not recorded after a successful strip")
	}
	if staged[0].StrippedSize >= staged[0].Size {
		t.Errorf("stripping did not shrink the .so: %d -> %d", staged[0].Size, staged[0].StrippedSize)
	}
	stagedPath := filepath.Join(raw, "files", "arm64-v8a", "libnativetest.so")
	if err := checkELFMatchesABI(stagedPath, "arm64-v8a"); err != nil {
		t.Errorf("stripped .so no longer matches its ABI: %v", err)
	}
}

func TestValidateNativeBuildInfos(t *testing.T) {
	staged := []NativeLib{
		{Entry: "jni/armeabi-v7a/libfoo.so", ABI: "armeabi-v7a", Name: "libfoo.so"},
		{Entry: "jni/arm64-v8a/libfoo.so", ABI: "arm64-v8a", Name: "libfoo.so"},
	}
	infos := []utils.ComponentBuildInfo{
		{Type: "com.example.Foo", Native: []string{"libfoo.so-v7a", "libfoo.so-v8a"}},
	}
	warns, err := validateNativeBuildInfos(staged, infos, []string{"armeabi-v7a", "arm64-v8a"})
	if err != nil {
		t.Fatalf("matching case failed: %v", err)
	}
	if len(warns) != 0 {
		t.Errorf("matching case warned: %v", warns)
	}

	// Staged but not declared.
	_, err = validateNativeBuildInfos(staged, []utils.ComponentBuildInfo{
		{Type: "com.example.Foo", Native: []string{"libfoo.so-v8a"}},
	}, []string{"armeabi-v7a", "arm64-v8a"})
	if err == nil || !strings.Contains(err.Error(), "no component declares it") {
		t.Errorf("staged-not-declared gave %v, want a 'no component declares it' error", err)
	}

	// Declared but not staged.
	_, err = validateNativeBuildInfos(staged[:1], infos, []string{"armeabi-v7a", "arm64-v8a"})
	if err == nil || !strings.Contains(err.Error(), "no .so is staged for it") {
		t.Errorf("declared-not-staged gave %v, want a 'no .so is staged' error", err)
	}

	// Filename mismatch vs the annotation for that ABI: the staged
	// file is libbar.so but the component declares libfoo.so — the
	// declared lib has no staged file, so that error fires first
	// and names the declared name, the ABI, and the fix.
	_, err = validateNativeBuildInfos(
		[]NativeLib{{Entry: "jni/arm64-v8a/libbar.so", ABI: "arm64-v8a", Name: "libbar.so"}},
		[]utils.ComponentBuildInfo{{Type: "com.example.Foo", Native: []string{"libfoo.so-v8a"}}},
		[]string{"arm64-v8a"},
	)
	if err == nil || !strings.Contains(err.Error(), "no .so is staged for it") || !strings.Contains(err.Error(), "libfoo.so") {
		t.Errorf("name mismatch gave %v, want a 'no .so is staged' error naming libfoo.so", err)
	}

	// arm64-v8a missing while another ABI exists: loud warning.
	warns, err = validateNativeBuildInfos(staged[:1], []utils.ComponentBuildInfo{
		{Type: "com.example.Foo", Native: []string{"libfoo.so-v7a"}},
	}, []string{"armeabi-v7a", "arm64-v8a"})
	if err != nil {
		t.Fatalf("arm64-missing case failed: %v", err)
	}
	found := false
	for _, w := range warns {
		if strings.Contains(w, "arm64-v8a") {
			found = true
		}
	}
	if !found {
		t.Errorf("arm64-missing case warned %v, want an arm64-v8a warning", warns)
	}

	// Declared for an ABI outside target_abis: warning, not error.
	warns, err = validateNativeBuildInfos(staged, infos, []string{"arm64-v8a"})
	if err != nil {
		t.Fatalf("excluded-ABI case failed: %v", err)
	}
	found = false
	for _, w := range warns {
		if strings.Contains(w, "not in target_abis") {
			found = true
		}
	}
	if !found {
		t.Errorf("excluded-ABI case warned %v, want a target_abis warning", warns)
	}

	// arm64 dropped by target_abis while other ABIs ship: the Play
	// warning fires on what actually ships, not on what the
	// annotation declares.
	warns, err = validateNativeBuildInfos(staged, infos, []string{"armeabi-v7a"})
	if err != nil {
		t.Fatalf("arm64-dropped case failed: %v", err)
	}
	found = false
	for _, w := range warns {
		if strings.Contains(w, "no arm64-v8a native library is shipped") {
			found = true
		}
	}
	if !found {
		t.Errorf("arm64-dropped case warned %v, want a shipped-without-arm64 warning", warns)
	}

	// A "native" entry that is not a .so file name fails loudly.
	_, err = validateNativeBuildInfos(staged, []utils.ComponentBuildInfo{
		{Type: "com.example.Foo", Native: []string{"not-a-library"}},
	}, []string{"armeabi-v7a", "arm64-v8a"})
	if err == nil || !strings.Contains(err.Error(), "not a .so file name") {
		t.Errorf("malformed native entry gave %v, want a '.so file name' error", err)
	}

	// Same lib declared by two components: fine, stages once.
	_, err = validateNativeBuildInfos(staged, []utils.ComponentBuildInfo{
		{Type: "com.example.Foo", Native: []string{"libfoo.so-v7a", "libfoo.so-v8a"}},
		{Type: "com.example.Bar", Native: []string{"libfoo.so-v8a"}},
	}, []string{"armeabi-v7a", "arm64-v8a"})
	if err != nil {
		t.Errorf("shared lib across components failed: %v", err)
	}
}

func TestFilterNativeBuildInfos(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "component_build_infos.json")
	orig := `[
  {
    "type": "com.example.Foo",
    "native": [
      "libfoo.so-v7a",
      "libfoo.so-v8a"
    ]
  }
]
`
	if err := os.WriteFile(path, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	changed, err := filterNativeBuildInfos(path, []string{"arm64-v8a"})
	if err != nil || !changed {
		t.Fatalf("filter gave (changed=%v, err=%v), want (true, nil)", changed, err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), "-v7a") {
		t.Errorf("filtered file still contains the v7a entry: %s", data)
	}
	if !strings.Contains(string(data), "libfoo.so-v8a") {
		t.Errorf("filtered file lost the v8a entry: %s", data)
	}
	// Second run: nothing left to drop, file byte-identical.
	before, _ := os.ReadFile(path)
	changed, err = filterNativeBuildInfos(path, []string{"arm64-v8a"})
	if err != nil || changed {
		t.Fatalf("second filter gave (changed=%v, err=%v), want (false, nil)", changed, err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Error("second filter rewrote a file with nothing to drop")
	}
	// Shipping every declared ABI leaves the file untouched.
	if err := os.WriteFile(path, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	changed, err = filterNativeBuildInfos(path, []string{"armeabi-v7a", "arm64-v8a"})
	if err != nil || changed {
		t.Fatalf("no-drop filter gave (changed=%v, err=%v), want (false, nil)", changed, err)
	}
	after, _ = os.ReadFile(path)
	if string(after) != orig {
		t.Error("no-drop filter rewrote the file")
	}
}

func TestAixZipMethod(t *testing.T) {
	if got := aixZipMethod("com.example.foo/files/arm64-v8a/libfoo.so"); got != zip.Store {
		t.Errorf("native .so method = %v, want Store", got)
	}
	for _, p := range []string{
		"com.example.foo/files/AndroidRuntime.jar",
		"com.example.foo/files/x86/libfoo.so",
		"com.example.foo/files/arm64-v8a/readme.txt",
		"com.example.foo/components.json",
	} {
		if got := aixZipMethod(p); got != zip.Deflate {
			t.Errorf("aixZipMethod(%q) = %v, want Deflate", p, got)
		}
	}
}

func TestAixSizeWarning(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.aix")
	if err := os.WriteFile(small, []byte("tiny"), 0644); err != nil {
		t.Fatal(err)
	}
	if w := aixSizeWarning(small, nil, true); w != "" {
		t.Errorf("small .aix warned: %q", w)
	}
	// An oversize .aix: a real zip holding one big STORED entry,
	// so the warning can name the biggest contributor. Oversize
	// is a warning, never a failure — the message must say the
	// .aix cannot be imported, not that the build fails.
	big := filepath.Join(dir, "big.aix")
	raw := filepath.Join(dir, "rawfile.bin")
	blob := make([]byte, MaxAixSizeBytes+1024)
	for i := range blob {
		blob[i] = byte(i)
	}
	if err := os.WriteFile(raw, blob, 0644); err != nil {
		t.Fatal(err)
	}
	out, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	if err := writeStoredZipEntry(zw, "com.example.big/files/AndroidRuntime.jar", raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	native := []NativeLib{{Entry: "jni/arm64-v8a/libbig.so", ABI: "arm64-v8a", Name: "libbig.so", StrippedSize: 3 * 1024 * 1024}}
	w := aixSizeWarning(big, native, true)
	if w == "" {
		t.Fatal("oversize .aix produced no warning")
	}
	for _, want := range []string{"4 MB", "AndroidRuntime.jar", "libbig.so", "arm64-v8a", "native total"} {
		if !strings.Contains(w, want) {
			t.Errorf("oversize warning %q does not name %q", w, want)
		}
	}
	if strings.Contains(w, "fail") {
		t.Errorf("oversize warning must not say the build fails: %q", w)
	}
	// The fingerprint-skip path re-reports an oversize .aix it did
	// not publish: its warning must say nothing was rebuilt and
	// must not claim the file was published in this run.
	skipW := aixSizeWarning(big, native, false)
	if skipW == "" {
		t.Fatal("skip-path oversize .aix produced no warning")
	}
	if strings.Contains(skipW, "was published") {
		t.Errorf("skip-path warning must not say the file was published: %q", skipW)
	}
	if !strings.Contains(skipW, "Nothing was rebuilt") {
		t.Errorf("skip-path warning must say nothing was rebuilt: %q", skipW)
	}
	// A2-L2: the build must warn at build time when the .aix is
	// under the limit but within 500 KB of it (the M-3 headroom
	// warning used to live only in `aixfy check`). A .aix with
	// ~100 KB of headroom warns naming the size and the biggest
	// entry, without claiming it is over the limit; one with
	// ~600 KB of headroom stays silent.
	near := filepath.Join(dir, "near.aix")
	nearRaw := filepath.Join(dir, "nearfile.bin")
	nearBlob := make([]byte, MaxAixSizeBytes-100*1024)
	for i := range nearBlob {
		nearBlob[i] = byte(i)
	}
	if err := os.WriteFile(nearRaw, nearBlob, 0644); err != nil {
		t.Fatal(err)
	}
	nearOut, err := os.Create(near)
	if err != nil {
		t.Fatal(err)
	}
	nearZw := zip.NewWriter(nearOut)
	if err := writeStoredZipEntry(nearZw, "com.example.near/files/AndroidRuntime.jar", nearRaw); err != nil {
		t.Fatal(err)
	}
	if err := nearZw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := nearOut.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(near); err != nil {
		t.Fatal(err)
	} else if headroom := MaxAixSizeBytes - st.Size(); headroom >= aixSizeHeadroomWarnBytes || headroom <= 0 {
		t.Fatalf("near-limit fixture headroom = %d, want between 0 and %d", headroom, aixSizeHeadroomWarnBytes)
	}
	nearW := aixSizeWarning(near, nil, true)
	if nearW == "" {
		t.Fatal("near-limit .aix produced no headroom warning")
	}
	for _, want := range []string{"only", "under the 4 MB", "AndroidRuntime.jar"} {
		if !strings.Contains(nearW, want) {
			t.Errorf("headroom warning %q does not contain %q", nearW, want)
		}
	}
	if strings.Contains(nearW, "OVER") {
		t.Errorf("headroom warning must not claim the .aix is over the limit: %q", nearW)
	}
	roomy := filepath.Join(dir, "roomy.aix")
	roomyRaw := filepath.Join(dir, "roomyfile.bin")
	roomyBlob := make([]byte, MaxAixSizeBytes-600*1024)
	for i := range roomyBlob {
		roomyBlob[i] = byte(i)
	}
	if err := os.WriteFile(roomyRaw, roomyBlob, 0644); err != nil {
		t.Fatal(err)
	}
	roomyOut, err := os.Create(roomy)
	if err != nil {
		t.Fatal(err)
	}
	roomyZw := zip.NewWriter(roomyOut)
	if err := writeStoredZipEntry(roomyZw, "com.example.roomy/files/AndroidRuntime.jar", roomyRaw); err != nil {
		t.Fatal(err)
	}
	if err := roomyZw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := roomyOut.Close(); err != nil {
		t.Fatal(err)
	}
	if w := aixSizeWarning(roomy, nil, true); w != "" {
		t.Errorf(".aix with ~600 KB headroom warned: %q", w)
	}
}

func TestNativeLibsFromAix(t *testing.T) {
	dir := t.TempDir()
	// A big .aix holding one .so per ABI plus decoys: a text file
	// under files/, a .so at the wrong depth, and a non-native ABI
	// dir. Only the three real staged .so entries may come back.
	raw := filepath.Join(dir, "rawfile.bin")
	blob := make([]byte, MaxAixSizeBytes+1024)
	for i := range blob {
		blob[i] = byte(i)
	}
	if err := os.WriteFile(raw, blob, 0644); err != nil {
		t.Fatal(err)
	}
	aixPath := filepath.Join(dir, "big.aix")
	out, err := os.Create(aixPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(out)
	for _, p := range []string{
		"com.example.big/files/arm64-v8a/libbig.so",
		"com.example.big/files/armeabi-v7a/libbig.so",
		"com.example.big/files/x86_64/libbig.so",
		"com.example.big/files/arm64-v8a/readme.txt",
		"com.example.big/files/libtop.so",
		"com.example.big/files/mips/libbig.so",
		"com.example.big/files/AndroidRuntime.jar",
	} {
		if err := writeStoredZipEntry(zw, p, raw); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	libs := nativeLibsFromAix(aixPath)
	if len(libs) != 3 {
		t.Fatalf("nativeLibsFromAix returned %d libs, want 3: %+v", len(libs), libs)
	}
	for _, lib := range libs {
		if lib.Name != "libbig.so" || lib.StrippedSize != int64(len(blob)) {
			t.Errorf("unexpected lib: %+v", lib)
		}
	}
	// End to end for the skip path: the warning built from the
	// re-derived list itemises the natives, like the full build.
	w := aixSizeWarning(aixPath, libs, false)
	for _, want := range []string{"native total", "arm64-v8a", "armeabi-v7a", "x86_64"} {
		if !strings.Contains(w, want) {
			t.Errorf("skip-path warning %q does not name %q", w, want)
		}
	}
	if got := nativeLibsFromAix(filepath.Join(dir, "missing.aix")); got != nil {
		t.Errorf("nativeLibsFromAix(missing file) = %v, want nil", got)
	}
}

func TestFindNDK(t *testing.T) {
	// A fake NDK root with two versions: the higher one wins, and
	// the comparison is numeric ("10" beats "9"), not lexicographic.
	root := filepath.Join(t.TempDir(), "ndk")
	for _, v := range []string{"9.0.0", "10.0.0"} {
		dir := filepath.Join(root, v)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		props := "Pkg.Revision = " + v + ".0\nPkg.ReleaseName = test\n"
		if err := os.WriteFile(filepath.Join(dir, "source.properties"), []byte(props), 0644); err != nil {
			t.Fatal(err)
		}
	}
	dir, ver := newestNDKIn(root)
	if dir == "" || ver != "10.0.0.0" {
		t.Errorf("newestNDKIn = (%q, %q), want the 10.0.0 dir", dir, ver)
	}
	// A directory without source.properties is not an NDK.
	empty := filepath.Join(t.TempDir(), "ndk")
	if err := os.MkdirAll(filepath.Join(empty, "28.2.13676358"), 0755); err != nil {
		t.Fatal(err)
	}
	if dir, _ := newestNDKIn(empty); dir != "" {
		t.Errorf("newestNDKIn accepted a dir without source.properties: %q", dir)
	}
	// ANDROID_NDK_HOME wins over everything else.
	t.Setenv("ANDROID_NDK_HOME", filepath.Join(root, "9.0.0"))
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	dir, ver = findNDK()
	if dir == "" || ver != "9.0.0.0" {
		t.Errorf("findNDK with ANDROID_NDK_HOME = (%q, %q), want the 9.0.0 dir", dir, ver)
	}
}

// TestFindStripToolHonoursNdkPath (B-P2-10): an explicit
// native.ndk_path must pick that NDK's llvm-strip — the old
// findStripTool ignored it and used whatever NDK discovery found
// (or none), so a project pointing at its own NDK stripped with
// a different NDK's tool or not at all.
func TestFindStripToolHonoursNdkPath(t *testing.T) {
	hosts := ndkHostPrebuiltDirs()
	if len(hosts) == 0 {
		t.Skip("no NDK host toolchain can run on this host")
	}
	ndk := filepath.Join(t.TempDir(), "ndk")
	strip := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", hosts[0], "bin", stripExeName())
	if err := os.MkdirAll(filepath.Dir(strip), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(strip, []byte("fake-strip"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Discovery must not see the fake NDK: no env NDK, and the
	// fake lives under a temp dir, not on any discovery path.
	t.Setenv("ANDROID_NDK_HOME", "")
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")

	if got := findStripTool(ndk); got != strip {
		t.Fatalf("findStripTool(explicit NDK) = %q, want %q", got, strip)
	}
	if got := findStripTool(""); got == strip {
		t.Fatalf("findStripTool(\"\") returned the explicit NDK's strip tool without being asked: %q", got)
	}
}

func TestNdkHostPrebuiltDirsFor(t *testing.T) {
	// The NDK ships no host toolchain that runs on Android
	// (Termux) or on arm64 Linux — its only Linux prebuilt dir
	// is linux-x86_64 — so those hosts get no directory and
	// findStripTool falls through to PATH instead of returning
	// an llvm-strip that can never execute (audit 2026-11-22
	// NDK slice, P1-5). Every other host keeps its layout.
	cases := []struct {
		goos, goarch string
		want         []string
	}{
		{"android", "arm64", nil},
		{"android", "amd64", nil},
		{"linux", "arm64", nil},
		{"linux", "amd64", []string{"linux-x86_64"}},
		{"windows", "amd64", []string{"windows-x86_64"}},
		{"darwin", "arm64", []string{"darwin-arm64", "darwin-x86_64"}},
		{"darwin", "amd64", []string{"darwin-x86_64"}},
	}
	for _, tc := range cases {
		got := ndkHostPrebuiltDirsFor(tc.goos, tc.goarch)
		if len(got) != len(tc.want) {
			t.Errorf("ndkHostPrebuiltDirsFor(%s, %s) = %v, want %v", tc.goos, tc.goarch, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("ndkHostPrebuiltDirsFor(%s, %s) = %v, want %v", tc.goos, tc.goarch, got, tc.want)
			}
		}
	}
}

func TestConfigNativeKey(t *testing.T) {
	dir := t.TempDir()
	yml := `author: Test
version: '1.0'
min_sdk: 21
native:
  jni_libs:
    - 'jni/arm64-v8a/libfoo.so'
  target_abis:
    - 'arm64-v8a'
    - 'armeabi-v7a'
`
	path := filepath.Join(dir, "aixfy.yml")
	if err := os.WriteFile(path, []byte(yml), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig with a native: key: %v", err)
	}
	if cfg.Native == nil || len(cfg.Native.JniLibs) != 1 {
		t.Fatalf("parsed native config = %+v, want one jni_lib", cfg.Native)
	}
	if got := cfg.NativeTargetABIs(); len(got) != 2 || got[0] != "arm64-v8a" {
		t.Errorf("NativeTargetABIs = %v, want [arm64-v8a armeabi-v7a]", got)
	}
	if !cfg.NativeStripEnabled() {
		t.Error("strip defaults to enabled, got disabled")
	}

	// No target_abis: the default pair (arm64-v8a + armeabi-v7a,
	// decided 2026-11-27 — was all four). strip: false disables it.
	yml2 := "author: Test\nmin_sdk: 21\nnative:\n  strip: false\n  jni_libs: ['jni/arm64-v8a/libfoo.so']\n"
	path2 := filepath.Join(dir, "aixfy2.yml")
	if err := os.WriteFile(path2, []byte(yml2), 0644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.LoadConfig(path2)
	if err != nil {
		t.Fatalf("LoadConfig with strip: false: %v", err)
	}
	if got := cfg2.NativeTargetABIs(); len(got) != 2 || got[0] != "arm64-v8a" || got[1] != "armeabi-v7a" {
		t.Errorf("default NativeTargetABIs = %v, want [arm64-v8a armeabi-v7a]", got)
	}
	if cfg2.NativeStripEnabled() {
		t.Error("strip: false still reports stripping enabled")
	}

	// No native: key at all: feature off.
	yml3 := "author: Test\nmin_sdk: 21\n"
	path3 := filepath.Join(dir, "aixfy3.yml")
	if err := os.WriteFile(path3, []byte(yml3), 0644); err != nil {
		t.Fatal(err)
	}
	cfg3, err := config.LoadConfig(path3)
	if err != nil {
		t.Fatalf("LoadConfig without native: %v", err)
	}
	if cfg3.Native != nil || cfg3.NativeTargetABIs() != nil || cfg3.NativeStripEnabled() {
		t.Errorf("config without native: gave Native=%+v, want nil/off", cfg3.Native)
	}

	// A duplicate target_abi fails strictly.
	yml4 := "author: Test\nmin_sdk: 21\nnative:\n  target_abis: ['arm64-v8a', 'arm64-v8a']\n"
	path4 := filepath.Join(dir, "aixfy4.yml")
	if err := os.WriteFile(path4, []byte(yml4), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadConfig(path4); err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Errorf("duplicate target_abis gave error %v, want a duplicate error", err)
	}
}

func TestDoctorCheckNDK(t *testing.T) {
	// With a (fake) NDK on ANDROID_NDK_HOME the check is ok and
	// names the version; the fake NDK has no llvm-strip/cmake, so
	// the detail must say so rather than claim the tools exist.
	ndk := filepath.Join(t.TempDir(), "ndk-28")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	props := "Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"
	if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte(props), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_NDK_HOME", ndk)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	// Isolate from ambient tools: /usr/bin/strip is on PATH here
	// and the bundled SDK has cmake, and both now count (R2-N7)
	// — without this the fake NDK would rightly report ok.
	emptyBin := filepath.Join(t.TempDir(), "empty-bin")
	if err := os.MkdirAll(emptyBin, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", emptyBin)
	setTestHome(t, t.TempDir())
	d := testDoctorCommand(t, t.TempDir())
	check := d.checkNDK()
	if check.status != "warn" {
		t.Errorf("fake NDK without tools gave status %q, want warn (missing llvm-strip/cmake)", check.status)
	}
	if !strings.Contains(check.detail, "r28c") {
		t.Errorf("NDK detail %q does not name the release", check.detail)
	}

	// No NDK anywhere: a warning that says not installed.
	// Point HOME at an empty dir so ~/Android/Sdk cannot match.
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_NDK_HOME", "")
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	d2 := testDoctorCommand(t, t.TempDir())
	check2 := d2.checkNDK()
	if check2.status != "warn" || !strings.Contains(check2.detail, "not installed") {
		t.Errorf("no-NDK check = %+v, want a 'not installed' warning", check2)
	}
}

func TestDoctorCheckNDKRealSDK(t *testing.T) {
	// The real sandbox NDK (r28c, with llvm-strip and cmake next
	// door) must report ok. Skipped when the SDK is absent.
	sdk := "/home/hatch/workspace/tools/android-sdk"
	ndk := filepath.Join(sdk, "ndk", "28.2.13676358")
	if _, err := os.Stat(filepath.Join(ndk, "source.properties")); err != nil {
		t.Skip("no NDK in the sandbox, skipping real-NDK doctor test")
	}
	t.Setenv("ANDROID_NDK_HOME", ndk)
	t.Setenv("ANDROID_HOME", sdk)
	t.Setenv("ANDROID_SDK_ROOT", "")
	d := testDoctorCommand(t, t.TempDir())
	check := d.checkNDK()
	if check.status != "ok" {
		t.Errorf("real NDK check = %+v, want ok", check)
	}
	if !strings.Contains(check.detail, "r28c") || !strings.Contains(check.detail, "llvm-strip") {
		t.Errorf("real NDK detail %q does not name r28c and llvm-strip", check.detail)
	}
}

// writeFakeCmake creates an empty cmake binary at
// <sdk>/cmake/<version>/bin/cmake so findSDKCmake can find it
// by stat alone (it never executes it).
func writeFakeCmake(t *testing.T, sdk, version string) string {
	t.Helper()
	path := filepath.Join(sdk, "cmake", version, "bin", exeNameFor("cmake"))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestFindSDKCmakeStandaloneNDK (B-P2-9): a standalone NDK (not
// under any SDK root) used to find no cmake at all, because the
// SDK root was derived as Dir(Dir(ndkDir)). The cmake package in
// a known SDK root must be found instead.
func TestFindSDKCmakeStandaloneNDK(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	sdk := filepath.Join(home, "Android", "Sdk")
	want := writeFakeCmake(t, sdk, "3.22.1")
	// The standalone NDK lives somewhere unrelated, with no
	// cmake anywhere near it.
	ndk := filepath.Join(t.TempDir(), "standalone-ndk")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if got := findSDKCmake(ndk); got != want {
		t.Fatalf("findSDKCmake(standalone NDK) = %q, want %q (cmake in ~/Android/Sdk)", got, want)
	}
}

// TestFindSDKCmakeEnvRoot (B-P2-9): the same fallback through
// ANDROID_HOME when no default SDK root has cmake.
func TestFindSDKCmakeEnvRoot(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_SDK_ROOT", "")
	sdk := filepath.Join(t.TempDir(), "env-sdk")
	want := writeFakeCmake(t, sdk, "3.25.0")
	t.Setenv("ANDROID_HOME", sdk)
	ndk := filepath.Join(t.TempDir(), "standalone-ndk")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if got := findSDKCmake(ndk); got != want {
		t.Fatalf("findSDKCmake(standalone NDK) = %q, want %q (cmake in ANDROID_HOME)", got, want)
	}
}

// TestFindSDKCmakeOwnSDKWins (B-P2-9): an SDK-bundled NDK keeps
// using its own SDK's cmake even when another SDK root has a
// newer cmake package — the NDK's own SDK stays first.
func TestFindSDKCmakeOwnSDKWins(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	ownSDK := filepath.Join(t.TempDir(), "own-sdk")
	want := writeFakeCmake(t, ownSDK, "3.22.1")
	otherSDK := filepath.Join(t.TempDir(), "other-sdk")
	writeFakeCmake(t, otherSDK, "3.25.0")
	t.Setenv("ANDROID_HOME", otherSDK)
	t.Setenv("ANDROID_SDK_ROOT", "")
	ndk := filepath.Join(ownSDK, "ndk", "28.2.13676358")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if got := findSDKCmake(ndk); got != want {
		t.Fatalf("findSDKCmake(SDK-bundled NDK) = %q, want %q (own SDK's cmake, not ANDROID_HOME's)", got, want)
	}
}

// TestFindSDKCmakeNoneAnywhere (B-P2-9): no cmake in the NDK's
// own SDK or any known root still returns "".
func TestFindSDKCmakeNoneAnywhere(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	ndk := filepath.Join(t.TempDir(), "standalone-ndk")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if got := findSDKCmake(ndk); got != "" {
		t.Fatalf("findSDKCmake(standalone NDK, no cmake anywhere) = %q, want \"\"", got)
	}
}

// TestDoctorCheckNDKStandaloneFindsCmake (B-P2-9, doctor level):
// a standalone NDK with llvm-strip, plus a cmake package in the
// default SDK root, must report ok — not "missing: cmake".
func TestDoctorCheckNDKStandaloneFindsCmake(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	// Fake SDK root with cmake only (no NDK under it).
	writeFakeCmake(t, filepath.Join(home, "Android", "Sdk"), "3.22.1")
	// Standalone NDK with llvm-strip but no cmake of its own.
	ndk := filepath.Join(t.TempDir(), "standalone-ndk")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	hosts := ndkHostPrebuiltDirs()
	if len(hosts) == 0 {
		t.Skip("no NDK host prebuilt dir on this platform")
	}
	stripPath := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", hosts[0], "bin", stripExeName())
	if err := os.MkdirAll(filepath.Dir(stripPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stripPath, []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANDROID_NDK_HOME", ndk)
	d := testDoctorCommand(t, t.TempDir())
	check := d.checkNDK()
	if check.status != "ok" {
		t.Errorf("standalone NDK with cmake in ~/Android/Sdk gave %+v, want ok", check)
	}
}

// TestToolVersion (D-P2-3): the --version probe behind the
// fingerprint's toolchain versions — first line only, "" for a
// missing path or an unrunnable tool.
func TestToolVersion(t *testing.T) {
	if got := toolVersion(""); got != "" {
		t.Fatalf("toolVersion(\"\") = %q, want \"\"", got)
	}
	if got := toolVersion(filepath.Join(t.TempDir(), "no-such-tool")); got != "" {
		t.Fatalf("toolVersion(missing) = %q, want \"\"", got)
	}
	tool := writeFakeExe(t, t.TempDir(), "fake-cmake", fakeExeBehavior{Stdout: "cmake version 3.22.1\nsecond line ignored"})
	if got := toolVersion(tool); got != "cmake version 3.22.1" {
		t.Fatalf("toolVersion(fake) = %q, want %q", got, "cmake version 3.22.1")
	}
	// A tool that exits non-zero contributes no version.
	bad := writeFakeExe(t, t.TempDir(), "fake-bad", fakeExeBehavior{ExitCode: 1})
	if got := toolVersion(bad); got != "" {
		t.Fatalf("toolVersion(failing) = %q, want \"\"", got)
	}
}

// FP2-26: checkNDK must honour the project's native.ndk_path —
// it is the first source the build consults, so doctor must
// consult it too instead of reporting the environment NDK (or
// none) while the build uses (or fails on) the configured one.
func TestDoctorCheckNDKHonoursNdkPath(t *testing.T) {
	// Fake SDK layout: <sdk>/ndk/28.2.13676358 with llvm-strip,
	// plus cmake as a sibling package, so a found NDK reports ok.
	makeFakeSDK := func(t *testing.T) string {
		t.Helper()
		sdk := t.TempDir()
		ndk := filepath.Join(sdk, "ndk", "28.2.13676358")
		if err := os.MkdirAll(ndk, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"), 0644); err != nil {
			t.Fatal(err)
		}
		hosts := ndkHostPrebuiltDirs()
		if len(hosts) == 0 {
			t.Skip("no NDK host prebuilt dir on this platform")
		}
		stripPath := filepath.Join(ndk, "toolchains", "llvm", "prebuilt", hosts[0], "bin", stripExeName())
		if err := os.MkdirAll(filepath.Dir(stripPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stripPath, []byte("fake"), 0755); err != nil {
			t.Fatal(err)
		}
		writeFakeCmake(t, sdk, "3.22.1")
		return filepath.Join(sdk, "ndk", "28.2.13676358")
	}
	clearEnv := func(t *testing.T) {
		t.Helper()
		setTestHome(t, t.TempDir())
		t.Setenv("ANDROID_NDK_HOME", "")
		t.Setenv("ANDROID_HOME", "")
		t.Setenv("ANDROID_SDK_ROOT", "")
	}
	projWithNdkPath := func(t *testing.T, ndkPath string) string {
		t.Helper()
		dir := t.TempDir()
		yml := "name: NDKTest\nnative:\n  ndk_path: '" + ndkPath + "'\n"
		if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte(yml), 0644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	// Trigger A: the only NDK on the machine is the one named by
	// native.ndk_path — doctor must report it ok, from ndk_path,
	// not "not installed".
	clearEnv(t)
	ndk := makeFakeSDK(t)
	d := testDoctorCommand(t, projWithNdkPath(t, ndk))
	check := d.checkNDK()
	if check.status != "ok" {
		t.Fatalf("ndk_path-only NDK gave %+v, want ok", check)
	}
	if !strings.Contains(check.detail, "native.ndk_path") || !strings.Contains(check.detail, ndk) {
		t.Fatalf("ndk_path-only NDK detail %q must name native.ndk_path and the directory", check.detail)
	}

	// Trigger B: ndk_path is typo'd/invalid but an environment
	// NDK exists — doctor must fail naming ndk_path, not report
	// the environment NDK as ok (the build fails on the bad path).
	clearEnv(t)
	envNDK := makeFakeSDK(t)
	t.Setenv("ANDROID_NDK_HOME", envNDK)
	junk := filepath.Join(t.TempDir(), "ndk-typo")
	if err := os.MkdirAll(junk, 0755); err != nil {
		t.Fatal(err)
	}
	d = testDoctorCommand(t, projWithNdkPath(t, junk))
	check = d.checkNDK()
	if check.status != "fail" {
		t.Fatalf("invalid ndk_path + env NDK gave %+v, want fail naming ndk_path", check)
	}
	if !strings.Contains(check.detail, "ndk_path") || !strings.Contains(check.detail, junk) {
		t.Fatalf("invalid ndk_path detail %q must name ndk_path and the bad directory", check.detail)
	}

	// No ndk_path: the environment NDK reports ok, from its source.
	clearEnv(t)
	envNDK = makeFakeSDK(t)
	t.Setenv("ANDROID_NDK_HOME", envNDK)
	d = testDoctorCommand(t, t.TempDir())
	check = d.checkNDK()
	if check.status != "ok" {
		t.Fatalf("env NDK gave %+v, want ok", check)
	}
	if !strings.Contains(check.detail, "ANDROID_NDK_HOME") {
		t.Fatalf("env NDK detail %q must name its source ANDROID_NDK_HOME", check.detail)
	}
}

// TestValidateNativeLibsRejectsInvalidNdkPath (FP2-34): an
// explicit native.ndk_path that is not a real NDK must fail
// validation whenever `native:` is present — not only when
// compiling. The prebuilt path used to fall through to another
// NDK's llvm-strip (or PATH strip) and silently strip with the
// wrong tool.
func TestValidateNativeLibsRejectsInvalidNdkPath(t *testing.T) {
	dir := t.TempDir()
	writeNativeFixture(t, dir, "jni/arm64-v8a/libfoo.so", true, 183)
	// Typo'd path + a real prebuilt .so: must fail naming the path.
	cfg := &config.NativeConfig{
		JniLibs: []string{"jni/arm64-v8a/libfoo.so"},
		NdkPath: "/opt/ndk-typo",
	}
	if _, err := ValidateNativeLibs(dir, cfg); err == nil || !strings.Contains(err.Error(), "/opt/ndk-typo") {
		t.Fatalf("invalid ndk_path gave error %v, want one naming /opt/ndk-typo", err)
	}
	// No jni_libs at all: a present `native:` with a bad path
	// still fails — the path is explicit config, not a default.
	if _, err := ValidateNativeLibs(dir, &config.NativeConfig{NdkPath: "/opt/ndk-typo"}); err == nil {
		t.Fatalf("invalid ndk_path with no jni_libs gave no error")
	}
	// A real NDK directory passes.
	ndk := "/home/hatch/workspace/tools/android-sdk/ndk/28.2.13676358"
	if _, err := os.Stat(ndk); err != nil {
		t.Skip("sandbox NDK absent, skipping valid-path case")
	}
	if _, err := ValidateNativeLibs(dir, &config.NativeConfig{
		JniLibs: []string{"jni/arm64-v8a/libfoo.so"},
		NdkPath: ndk,
	}); err != nil {
		t.Fatalf("valid ndk_path gave error %v", err)
	}
}

// FIMP-25: stripNativeLib must time out instead of hanging forever
// on a hung strip tool, and must still pass through a fast tool's
// success and failure.
func TestFIMP25_StripNativeLibTimeout(t *testing.T) {
	dir := t.TempDir()
	hanging := writeFakeExe(t, dir, "hang-strip", fakeExeBehavior{Sleep: 30 * time.Second})
	oldTimeout := stripNativeLibTimeout
	stripNativeLibTimeout = 200 * time.Millisecond
	defer func() { stripNativeLibTimeout = oldTimeout }()
	start := time.Now()
	err := stripNativeLib(hanging, filepath.Join(dir, "libx.so"))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("stripNativeLib with a hanging tool succeeded, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("stripNativeLib error = %q, want it to name the timeout", err.Error())
	}
	if elapsed > 10*time.Second {
		t.Fatalf("stripNativeLib took %s, want it to give up at the timeout", elapsed)
	}
}

func TestFIMP25_StripNativeLibFastTool(t *testing.T) {
	dir := t.TempDir()
	so := filepath.Join(dir, "libx.so")
	if err := os.WriteFile(so, []byte("fake-so"), 0644); err != nil {
		t.Fatal(err)
	}
	okTool := writeFakeExe(t, dir, "ok-strip", fakeExeBehavior{})
	if err := stripNativeLib(okTool, so); err != nil {
		t.Fatalf("stripNativeLib with a succeeding tool failed: %v", err)
	}
	failTool := writeFakeExe(t, dir, "fail-strip", fakeExeBehavior{Stderr: "strip-broke", ExitCode: 1})
	if err := stripNativeLib(failTool, so); err == nil {
		t.Fatal("stripNativeLib with a failing tool succeeded, want an error")
	} else if !strings.Contains(err.Error(), "strip-broke") {
		t.Fatalf("stripNativeLib error = %q, want the tool's output in it", err.Error())
	}
}

// TestCheckNoUnlistedStagedLibsScansBareRootAndOtherRoots
// (E8R4-01): the root set came only from the listed jni_libs
// entries plus the hard-coded "jni" root — a stray .so in a bare
// project-root ABI dir (arm64-v8a/libstray.so, a layout
// ValidateNativeLibs itself accepts) or under another staging
// root such as libs/ was never scanned, so the build succeeded
// while silently dropping a library the author meant to ship.
func TestCheckNoUnlistedStagedLibsScansBareRootAndOtherRoots(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		"jni/arm64-v8a/liba.so",
		"arm64-v8a/libstray.so",
		"libs/arm64-v8a/libstray.so",
	} {
		abs := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("fake-so"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.NativeConfig{JniLibs: []string{"jni/arm64-v8a/liba.so"}}
	listed := map[string]string{"arm64-v8a/liba.so": "jni/arm64-v8a/liba.so"}

	// A stray .so in the bare project-root ABI dir fails loudly.
	if err := checkNoUnlistedStagedLibs(dir, cfg, listed); err == nil {
		t.Fatal("unlisted arm64-v8a/libstray.so at the project root was not reported")
	} else if !strings.Contains(err.Error(), "arm64-v8a/libstray.so") {
		t.Fatalf("error = %q, want it to name arm64-v8a/libstray.so", err.Error())
	}

	// A stray .so under another staging root (libs/) fails too.
	// Remove the root stray so this case names the libs/ one.
	if err := os.Remove(filepath.Join(dir, "arm64-v8a", "libstray.so")); err != nil {
		t.Fatal(err)
	}
	if err := checkNoUnlistedStagedLibs(dir, cfg, listed); err == nil {
		t.Fatal("unlisted libs/arm64-v8a/libstray.so was not reported")
	} else if !strings.Contains(err.Error(), "libs/arm64-v8a/libstray.so") {
		t.Fatalf("error = %q, want it to name libs/arm64-v8a/libstray.so", err.Error())
	}

	// Same gap with zero listed entries: only "jni" was scanned,
	// so a .so at ./arm64-v8a/ with empty jni_libs was missed.
	if err := os.WriteFile(filepath.Join(dir, "arm64-v8a", "libstray.so"), []byte("fake-so"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "libs", "arm64-v8a", "libstray.so")); err != nil {
		t.Fatal(err)
	}
	empty := &config.NativeConfig{JniLibs: nil}
	if err := checkNoUnlistedStagedLibs(dir, empty, map[string]string{}); err == nil {
		t.Fatal("unlisted arm64-v8a/libstray.so was not reported with empty jni_libs")
	}

	// All three .so files listed (one per root) passes cleanly —
	// the wider scan must not false-positive on listed entries.
	// The listed map is keyed abi+"/"+lower(name), so the libs/
	// entry gets its own key via a distinct file name.
	if err := os.WriteFile(filepath.Join(dir, "libs", "arm64-v8a", "libother.so"), []byte("fake-so"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg2 := &config.NativeConfig{JniLibs: []string{
		"jni/arm64-v8a/liba.so",
		"arm64-v8a/libstray.so",
		"libs/arm64-v8a/libother.so",
	}}
	listed2 := map[string]string{
		"arm64-v8a/liba.so":     "jni/arm64-v8a/liba.so",
		"arm64-v8a/libstray.so": "arm64-v8a/libstray.so",
		"arm64-v8a/libother.so": "libs/arm64-v8a/libother.so",
	}
	if err := checkNoUnlistedStagedLibs(dir, cfg2, listed2); err != nil {
		t.Fatalf("all .so files listed, want no error, got %v", err)
	}
}

// conventional jni/ root was only scanned when jni_libs was
// empty — as soon as any entry lived elsewhere (e.g. libs/),
// an unlisted .so sitting in jni/ was never scanned, so a
// library the author meant to ship was silently dropped.
func TestCheckNoUnlistedStagedLibsScansJniRoot(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"libs/arm64-v8a/liba.so", "jni/arm64-v8a/libb.so"} {
		abs := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("fake-so"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.NativeConfig{JniLibs: []string{"libs/arm64-v8a/liba.so"}}
	listed := map[string]string{"arm64-v8a/liba.so": "libs/arm64-v8a/liba.so"}
	err := checkNoUnlistedStagedLibs(dir, cfg, listed)
	if err == nil {
		t.Fatal("unlisted jni/arm64-v8a/libb.so was not reported when a jni_libs entry lives elsewhere")
	}
	if !strings.Contains(err.Error(), "jni/arm64-v8a/libb.so") {
		t.Fatalf("error = %q, want it to name jni/arm64-v8a/libb.so", err.Error())
	}

	// Both .so files listed (one per root) passes cleanly —
	// the always-on jni/ scan must not false-positive on a
	// listed entry.
	cfg2 := &config.NativeConfig{JniLibs: []string{"libs/arm64-v8a/liba.so", "jni/arm64-v8a/libb.so"}}
	listed2 := map[string]string{
		"arm64-v8a/liba.so": "libs/arm64-v8a/liba.so",
		"arm64-v8a/libb.so": "jni/arm64-v8a/libb.so",
	}
	if err := checkNoUnlistedStagedLibs(dir, cfg2, listed2); err != nil {
		t.Fatalf("both .so files listed, want no error, got %v", err)
	}
}

// TestFindNativeLibCollisionCaseInsensitive (R2-N5): the
// compiled-vs-prebuilt .so collision check was case-sensitive,
// so on Windows/macOS (case-insensitive filesystems) libFoo.so
// compiled from cpp/ and libfoo.so listed in jni_libs staged to
// the same file and one silently overwrote the other.
func TestFindNativeLibCollisionCaseInsensitive(t *testing.T) {
	compiled := []NativeLib{{ABI: "arm64-v8a", Name: "libFoo.so"}}
	prebuilt := []NativeLib{{ABI: "arm64-v8a", Name: "libfoo.so", Entry: "jni/arm64-v8a/libfoo.so"}}
	if _, _, ok := findNativeLibCollision(compiled, prebuilt); !ok {
		t.Error("libFoo.so (compiled) vs libfoo.so (prebuilt) in the same ABI: no collision reported, want one")
	}
	// Exact match still collides, and a different ABI or a
	// different name does not.
	if _, _, ok := findNativeLibCollision(
		[]NativeLib{{ABI: "arm64-v8a", Name: "libfoo.so"}},
		[]NativeLib{{ABI: "arm64-v8a", Name: "libfoo.so"}}); !ok {
		t.Error("identical (ABI, name): no collision reported, want one")
	}
	if _, _, ok := findNativeLibCollision(
		[]NativeLib{{ABI: "arm64-v8a", Name: "libfoo.so"}},
		[]NativeLib{{ABI: "armeabi-v7a", Name: "libfoo.so"}}); ok {
		t.Error("same name, different ABI: collision reported, want none")
	}
	if _, _, ok := findNativeLibCollision(
		[]NativeLib{{ABI: "arm64-v8a", Name: "libfoo.so"}},
		[]NativeLib{{ABI: "arm64-v8a", Name: "libbar.so"}}); ok {
		t.Error("same ABI, different name: collision reported, want none")
	}
}

// TestNewestNDKInFollowsSymlinkedVersionDirs (R2-N6): an NDK
// version directory reached through a symlink (e.g. ndk/28 ->
// /opt/ndk-r28c, or a "current" link) was skipped — DirEntry.IsDir
// is false for a symlink-to-dir — so the NDK was never found.
func TestNewestNDKInFollowsSymlinkedVersionDirs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ndk")
	real := filepath.Join(t.TempDir(), "ndk-r28c")
	if err := os.MkdirAll(real, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "28.2.13676358")); err != nil {
		t.Fatal(err)
	}
	dir, version := newestNDKIn(root)
	if dir == "" || version != "28.2.13676358" {
		t.Fatalf("newestNDKIn with a symlinked version dir = (%q, %q), want the symlinked NDK", dir, version)
	}
}

// TestFindSDKCmakeInFollowsSymlinkedVersionDirs (R2-N6): same
// shape on the cmake side — a symlinked cmake/<version> dir was
// skipped, so a usable cmake was reported missing.
func TestFindSDKCmakeInFollowsSymlinkedVersionDirs(t *testing.T) {
	sdk := t.TempDir()
	real := filepath.Join(t.TempDir(), "cmake-3.22.1")
	bin := filepath.Join(real, "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, exeNameFor("cmake")), []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sdk, "cmake"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(sdk, "cmake", "3.22.1")); err != nil {
		t.Fatal(err)
	}
	got := findSDKCmakeIn(sdk)
	if got == "" {
		t.Fatal("findSDKCmakeIn with a symlinked cmake version dir found nothing, want the cmake binary")
	}
	if !strings.HasSuffix(got, filepath.Join("3.22.1", "bin", exeNameFor("cmake"))) {
		t.Fatalf("findSDKCmakeIn = %q, want the cmake binary under the symlinked version dir", got)
	}
}

// TestDoctorCheckNDKAcceptsPathStrip (R2-N7): on Android and
// arm64 Linux the NDK ships no host prebuilt dir at all, so the
// doctor's NDK check could never find llvm-strip in the NDK —
// yet findStripTool falls back to llvm-strip/strip on PATH and
// the build strips fine with it. A working strip on PATH must
// count, instead of reporting llvm-strip missing.
func TestDoctorCheckNDKAcceptsPathStrip(t *testing.T) {
	// A fake NDK with no toolchains dir at all (the Android /
	// arm64-Linux shape: no host prebuilt dir to look in), a
	// fake strip tool alone on PATH (llvm-strip on macOS — plain
	// `strip` there is Apple's Mach-O-only tool and is never a
	// candidate), and a fake cmake next to the NDK — the check
	// must be ok, not warn about llvm-strip.
	base := t.TempDir()
	sdk := filepath.Join(base, "sdk")
	ndk := filepath.Join(sdk, "ndk", "28.2.13676358")
	if err := os.MkdirAll(ndk, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ndk, "source.properties"), []byte("Pkg.Revision = 28.2.13676358\nPkg.ReleaseName = r28c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(base, "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	// A fake strip tool alone on PATH — named the way the code
	// looks it up (strip.exe on Windows), so LookPath finds it
	// there. On macOS the PATH tool is llvm-strip, not plain
	// `strip`: stripPathCandidatesFor deliberately excludes
	// Apple's Mach-O-only strip there (it can never strip an ELF
	// .so), so faking `strip` on darwin would test a tool the
	// doctor never accepts.
	stripName := "strip"
	if runtime.GOOS == "darwin" {
		stripName = "llvm-strip"
	}
	if err := os.WriteFile(filepath.Join(bin, exeNameFor(stripName)), []byte("fake"), 0755); err != nil {
		t.Fatal(err)
	}
	// Fake cmake in <sdk>/cmake, so the cmake half of the
	// check is satisfied without a real SDK.
	writeFakeCmake(t, sdk, "3.22.1")
	t.Setenv("PATH", bin)
	setTestHome(t, t.TempDir())
	t.Setenv("ANDROID_NDK_HOME", ndk)
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	d := testDoctorCommand(t, t.TempDir())
	check := d.checkNDK()
	if check.status != "ok" {
		t.Fatalf("NDK + PATH strip + cmake gave %+v, want ok (a PATH strip tool counts)", check)
	}
	if !strings.Contains(check.detail, "llvm-strip") {
		t.Errorf("NDK detail %q does not name llvm-strip", check.detail)
	}

	// With no strip tool anywhere, llvm-strip is still reported
	// missing — the PATH fallback must not invent a tool.
	t.Setenv("PATH", filepath.Join(base, "empty-bin"))
	if err := os.MkdirAll(filepath.Join(base, "empty-bin"), 0755); err != nil {
		t.Fatal(err)
	}
	check2 := d.checkNDK()
	if check2.status != "warn" || !strings.Contains(check2.detail, "llvm-strip") {
		t.Errorf("NDK with no strip tool anywhere gave %+v, want a warn naming llvm-strip", check2)
	}
}
