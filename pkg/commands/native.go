package commands

import (
	"archive/zip"
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/buildstate"
	"aixfy/pkg/config"
	"aixfy/pkg/paths"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Native libraries (NDK) — prebuilt .so packing, phase 1, plus
// NDK discovery shared with phase 2 (compiling C/C++ with CMake
// lives in native_cpp.go — CMake ONLY, never ndk-build: see the
// research note there on what Google recommends).
//
// What MIT does with a native library, verified against
// appinventor-sources (not assumed) — see
// ~/workspace/aixfy-cli-go-analysis/ndk-full-round-research-mit.md:
//
//   - A component declares its libraries with
//     @UsesNativeLibraries (fields libraries(), v7aLibraries(),
//     v8aLibraries(), x86_64Libraries()); MIT's ComponentProcessor
//     turns each entry into a suffixed name in the `"native"` array
//     of component_build_infos.json — the file name plus `-v7a` /
//     `-v8a` / `-x8a` appended after `.so`, unsuffixed for
//     libraries() (= the armeabi/ directory). The `"native"` key is
//     canonical; `"nativeLibs"` never appears as a JSON key in MIT
//     source.
//   - The build server's AttachNativeLibs (APK/AAB only — no
//     Companion/repl path) reads each .so from the .aix at
//     files/<abi>/<lib>.so (ABI dirs armeabi, armeabi-v7a,
//     arm64-v8a, x86_64) and copies it into the APK's lib/<abi>/.
//   - MIT validates nothing: a missing .so fails the whole app
//     build with a generic "unknown error while processing native
//     code", and partial ABI coverage is silently accepted until
//     System.loadLibrary fails on a device. Aixfy validates up
//     front and fails loudly instead.
//
// Size control (aixfy's own — Fast's public topic/wiki document no
// size-control step for NDK at all, and MIT's build server does no
// stripping either, so there is nothing to copy here; the
// mechanisms below are standard NDK practice, verified by research
// before implementation):
//
//   - Every staged .so is stripped (llvm-strip --strip-all) when a
//     strip tool can be found, and the build prints the
//     before/after size of each .so. Unstripped .so files carry
//     debug symbols that inflate them 2–5x. The NDK does NOT strip
//     automatically on Windows, so aixfy strips explicitly on
//     every OS instead of relying on the toolchain to do it.
//   - Only the ABIs in target_abis are shipped (default arm64-v8a
//     + armeabi-v7a — see Config.NativeTargetABIs);
//     one ABI's .so costs the full file size, so dropping an ABI
//     is the biggest single saving.
//   - The finished .aix is checked against the 4 MB Designer limit
//     (observed behaviour — the live Designer enforces it; it is
//     NOT stated in MIT source) for every build, native or not,
//     and an oversize build warns loudly naming the biggest
//     contributors, with the native payload itemised when there is
//     one — but the build still succeeds and the .aix is published.
//
// Cross-platform: everything here goes through filepath and
// os/exec with per-OS executable names and prebuilt-directory
// names isolated in ndkHostPrebuiltDirs/stripExeName. No
// Unix-only paths, no exec-bit checks (Windows reports no exec
// bits), no shelling out to Unix tools. Linux is run-tested in
// this sandbox; Windows/macOS are compile-checked only here, and
// CI is the run-verification route.

// MaxAixSizeBytes is the Designer extension-size limit: 4 MB. An
// .aix bigger than this cannot be imported into the Designer — but
// the build must still succeed and produce it: a developer may
// legitimately use many libraries and end up at 5-6 MB, and
// imposing the limit in the tool is unfair. Oversize is a LOUD
// warning (aixSizeWarning), never a failure; the author then
// decides whether to shrink further (ProGuard/R8).
const MaxAixSizeBytes = 4 * 1024 * 1024

// NativeABIs are the ABI directory names MIT's AttachNativeLibs
// reads from the .aix, in MIT's order. There is no x86 (32-bit)
// entry: @UsesNativeLibraries has no x86 field (x86 .so files only
// arrive via AARs, a separate path).
var NativeABIs = []string{"armeabi", "armeabi-v7a", "arm64-v8a", "x86_64"}

// nativeABISuffix maps an ABI directory to the suffix MIT appends
// to the .so file name in the "native" build-info array.
var nativeABISuffix = map[string]string{
	"armeabi":     "",
	"armeabi-v7a": "-v7a",
	"arm64-v8a":   "-v8a",
	"x86_64":      "-x8a",
}

// nativeSuffixABI is the reverse map, for parsing a "native" entry
// back into (ABI, file name). Suffixes are matched longest-first
// so "-v8a" is never mistaken for a shorter suffix.
var nativeSuffixABI = map[string]string{
	"-v7a": "armeabi-v7a",
	"-v8a": "arm64-v8a",
	"-x8a": "x86_64",
}

func isNativeABI(abi string) bool {
	_, ok := nativeABISuffix[abi]
	return ok
}

// NativeBuildInfoName renders one (ABI, .so file) pair the way MIT's
// ComponentProcessor does: the file name plus the ABI suffix.
func NativeBuildInfoName(abi, name string) string {
	return name + nativeABISuffix[abi]
}

// parseNativeBuildInfoName splits a "native" build-info entry back
// into (ABI, file name). An entry with no recognised suffix is the
// armeabi (libraries()) form. ok is false when the file name does
// not end in .so — a "native" entry that is not a .so file name can
// never resolve to a file MIT can copy.
func parseNativeBuildInfoName(entry string) (abi, name string, ok bool) {
	for _, suffix := range []string{"-v7a", "-v8a", "-x8a"} {
		if strings.HasSuffix(entry, suffix) {
			name = strings.TrimSuffix(entry, suffix)
			if !strings.HasSuffix(name, ".so") {
				return "", "", false
			}
			return nativeSuffixABI[suffix], name, true
		}
	}
	if !strings.HasSuffix(entry, ".so") {
		return "", "", false
	}
	return "armeabi", entry, true
}

// NativeLib is one validated `native.jni_libs` entry: the
// project-relative path as listed, the ABI taken from its parent
// directory, and the sizes before/after stripping (StrippedSize
// equals Size when the file was not stripped).
type NativeLib struct {
	Entry        string
	ABI          string
	Name         string
	AbsPath      string
	Size         int64
	StrippedSize int64
	Stripped     bool
}

// findNativeLibCollision reports the first compiled-vs-prebuilt
// .so pair that would stage to the same files/<abi>/<name>.so.
// The name comparison is case-insensitive (R2-N5): on Windows and
// macOS LibFoo.so and libfoo.so are the same staged file, so a
// case-sensitive check missed the overwrite it exists to prevent
// (ValidateNativeLibs already dedups case-insensitively, B-P2-6).
// A different ABI, or a different name, is no collision.
func findNativeLibCollision(compiled, prebuilt []NativeLib) (NativeLib, NativeLib, bool) {
	for _, cl := range compiled {
		for _, pl := range prebuilt {
			if cl.ABI == pl.ABI && strings.EqualFold(cl.Name, pl.Name) {
				return cl, pl, true
			}
		}
	}
	return NativeLib{}, NativeLib{}, false
}

// ValidateNativeLibs resolves and validates the `native:` entries
// from aixfy.yml. Every failure names the file and the problem — a
// missing file, a directory, a non-.so file, an unknown ABI
// directory, a duplicate (ABI, name), a path escaping the project,
// a .so whose ELF machine does not match its ABI directory, or a
// .so sitting in a staging ABI directory but missing from
// jni_libs fails the build loudly here, never silently skipped. A nil config
// returns (nil, nil) and changes nothing.
//
// The ABI comes from the entry's immediate parent directory
// (e.g. "jni/arm64-v8a/libfoo.so" is arm64-v8a). A bare .so with
// no ABI directory is rejected, not guessed: copying one file
// into every ABI directory would ship a wrong-architecture .so
// that crashes at loadLibrary time on the other ABIs.
func ValidateNativeLibs(projectDir string, cfg *config.NativeConfig) ([]NativeLib, error) {
	if cfg == nil {
		return nil, nil
	}
	// An explicit native.ndk_path is validated here, not only on
	// the compile path: the prebuilt path used to fall through
	// findNDKWithPath to another NDK's llvm-strip (or PATH strip)
	// and silently strip with the wrong tool, while the
	// fingerprint recorded the other NDK's version. Same wording
	// as the compile-path check (compileCppNative), so both paths
	// report a typo'd path identically. A present `native:` key
	// is enough to trigger this — no jni_libs needed.
	if ndkPath := paths.ExpandHome(strings.TrimSpace(cfg.NdkPath)); ndkPath != "" {
		if _, ok := ndkVersion(ndkPath); !ok {
			return nil, fmt.Errorf("native.ndk_path %q is not a valid NDK directory (no source.properties found there) — fix the path or remove the key so aixfy discovers the NDK itself; %s", cfg.NdkPath, ndkInstallInstructions())
		}
	}
	seen := make(map[string]string, len(cfg.JniLibs))
	out := make([]NativeLib, 0, len(cfg.JniLibs))
	for _, entry := range cfg.JniLibs {
		if entry == "" {
			return nil, fmt.Errorf("native: jni_libs entry must not be empty")
		}
		if filepath.IsAbs(entry) || (len(entry) >= 2 && entry[1] == ':') {
			return nil, fmt.Errorf("native library %q must be a path relative to the project directory, not absolute", entry)
		}
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(entry, "\\", "/")))
		if strings.HasPrefix(rel, "/") {
			return nil, fmt.Errorf("native library %q must be a path relative to the project directory, not absolute", entry)
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("native library %q escapes the project directory", entry)
		}
		// A ".." segment is a traversal attempt even when Clean
		// would neutralise it — flag it before relying on Clean.
		for _, seg := range strings.Split(rel, "/") {
			if seg == ".." {
				return nil, fmt.Errorf("native library %q contains a \"..\" segment and escapes the project directory", entry)
			}
		}
		dir, name := filepath.Split(rel)
		dir = strings.TrimSuffix(dir, "/")
		abi := filepath.Base(dir)
		if !isNativeABI(abi) {
			return nil, fmt.Errorf("native library %q is under directory %q, which is not a known ABI (want one of: armeabi, armeabi-v7a, arm64-v8a, x86_64) — put the .so in a directory named for its ABI, e.g. jni/arm64-v8a/%s", entry, abi, name)
		}
		if !strings.HasSuffix(strings.ToLower(name), ".so") {
			return nil, fmt.Errorf("native library %q is not a .so file — only shared libraries (.so) can be packed as native libraries", entry)
		}
		// The duplicate key is lowercased: on a case-insensitive
		// filesystem (Windows, macOS) LibFoo.so and libfoo.so in
		// the same ABI dir are the same staged file, so they must
		// collide here instead of one silently overwriting the
		// other at staging time.
		key := abi + "/" + strings.ToLower(name)
		if prev, ok := seen[key]; ok {
			return nil, fmt.Errorf("native libraries %q and %q would both stage as files/%s — list each .so once per ABI", prev, entry, key)
		}
		seen[key] = entry
		abs := filepath.Join(projectDir, filepath.FromSlash(rel))
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("native library %q does not exist", entry)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("native library %q is a directory, not a .so file", entry)
		}
		// A symlink inside the project could point outside it —
		// Stat follows it silently, so the outside file would
		// ship as files/<abi>/<name>.so. Resolve and verify it
		// stays inside the project (see resolveInsideProject).
		if _, err := resolveInsideProject(projectDir, abs); err != nil {
			if errors.Is(err, errEscapesProject) {
				return nil, fmt.Errorf("native library %q escapes the project directory", entry)
			}
			return nil, fmt.Errorf("native library %q cannot be resolved: %v", entry, err)
		}
		// A text file renamed to .so would pass every check above
		// and fail only at MIT app-build time (or on the device).
		// The ELF header names the machine it was built for, so a
		// .so in the wrong ABI directory fails here, with the
		// mismatch named, instead of crashing at loadLibrary.
		if err := checkELFMatchesABI(abs, abi); err != nil {
			return nil, fmt.Errorf("native library %q: %v", entry, err)
		}
		out = append(out, NativeLib{
			Entry:        rel,
			ABI:          abi,
			Name:         name,
			AbsPath:      abs,
			Size:         info.Size(),
			StrippedSize: info.Size(),
		})
	}
	// A .so file sitting in a staging ABI directory but missing
	// from jni_libs is invisible to every check above: it is
	// never validated, never staged, and never cross-checked
	// against @UsesNativeLibraries, so the build succeeds while
	// silently dropping a library the author meant to ship (or
	// leaving a stale one behind). Scan the staging directories
	// and fail loudly on the first unlisted .so — before
	// anything is packaged.
	if err := checkNoUnlistedStagedLibs(projectDir, cfg, seen); err != nil {
		return nil, err
	}
	return out, nil
}

// checkNoUnlistedStagedLibs scans the ABI directories under
// each staging root for .so files that no jni_libs entry lists.
// A staging root is the parent of an ABI directory — "jni" for
// "jni/arm64-v8a/libfoo.so", "." for a bare
// "arm64-v8a/libfoo.so". Every known ABI directory under each
// root is scanned, not just the ones with listed entries: a
// stray .so in another ABI's directory is the same mistake.
// With no listed entries at all, the conventional "jni" root is
// scanned when it exists, so a whole staging tree forgotten
// from jni_libs fails loudly too instead of building an
// extension with no native libraries.
//
// Only .so files count — a file anywhere else is not in a
// staging location. Non-.so files are ignored (a README next to
// the .so files is not a library), and a directory named *.so is
// not a file. The scan is recursive: a .so nested under an ABI
// directory (jni/arm64-v8a/sub/libfoo.so) can never be a listed
// entry — listing requires the .so's parent dir to be the ABI
// dir — so it fails the same way a direct child does. The scan
// fails on the first unlisted .so, naming its project-relative
// path and ABI.
func checkNoUnlistedStagedLibs(projectDir string, cfg *config.NativeConfig, listed map[string]string) error {
	roots := make(map[string]bool, len(cfg.JniLibs)+1)
	for _, entry := range cfg.JniLibs {
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(entry, "\\", "/")))
		roots[filepath.Dir(filepath.Dir(rel))] = true
	}
	// R2-N4: the conventional "jni" root is always scanned, not
	// only when jni_libs is empty — as soon as any entry lived
	// elsewhere (e.g. libs/), an unlisted .so sitting in jni/
	// was never scanned, so a library the author meant to ship
	// was silently dropped.
	roots["jni"] = true
	// E8R4-01: the root set must come from the filesystem, not
	// just from the listed entries. A bare project-root ABI dir
	// (arm64-v8a/libfoo.so — a layout ValidateNativeLibs itself
	// accepts, since the ABI is the entry's parent dir) has no
	// listed entry under it by definition when it is the stray,
	// and neither does any other staging root (libs/, vendor/,
	// ...) a listed entry never uses — so both were silently
	// missed. Always scan the "." root, and every top-level
	// directory that holds a known ABI directory. Only the top
	// level is probed: build outputs live deeper
	// (.AIXFY/build/native/<abi>/ holds the compiled .so files,
	// which are intermediates, not staging), and a deeper walk
	// would false-positive on them. Dot-dirs are skipped
	// (.AIXFY, .git) for the same reason.
	roots["."] = true
	if entries, err := os.ReadDir(projectDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			child := filepath.Join(projectDir, e.Name())
			fi, err := os.Stat(child)
			if err != nil || !fi.IsDir() {
				continue
			}
			for _, abi := range NativeABIs {
				if st, err := os.Stat(filepath.Join(child, abi)); err == nil && st.IsDir() {
					roots[e.Name()] = true
					break
				}
			}
		}
	}
	sortedRoots := make([]string, 0, len(roots))
	for root := range roots {
		sortedRoots = append(sortedRoots, root)
	}
	sort.Strings(sortedRoots)
	for _, root := range sortedRoots {
		for _, abi := range NativeABIs {
			dir := filepath.Join(projectDir, filepath.FromSlash(root), abi)
			if _, err := os.Stat(dir); err != nil {
				continue // No such ABI directory — nothing staged for it.
			}
			// B3-L10: follow symlinked directories, the same
			// shape as walkCppDir (native_cpp.go):
			// filepath.WalkDir never descends into one, so a .so
			// reachable only through a symlinked dir inside
			// the ABI dir was silently dropped from the build
			// — exactly what this scan exists to prevent.
			// ancestors holds the real paths on the current
			// descent chain, so a symlink loop fails loudly
			// instead of recursing forever; sibling symlinks
			// to one directory are walked under each spelling.
			var walkStaged func(base, dir string, ancestors map[string]bool) error
			walkStaged = func(base, dir string, ancestors map[string]bool) error {
				real, err := filepath.EvalSymlinks(dir)
				if err != nil {
					return err
				}
				real = filepath.Clean(real)
				if ancestors[real] {
					return fmt.Errorf("native library staging directory %q is part of a symlink loop — a symlinked directory points back at one of its own ancestors", dir)
				}
				ancestors[real] = true
				defer delete(ancestors, real)
				entries, err := os.ReadDir(dir)
				if err != nil {
					return err
				}
				for _, e := range entries {
					path := filepath.Join(dir, e.Name())
					if e.IsDir() {
						if err := walkStaged(base, path, ancestors); err != nil {
							return err
						}
						continue
					}
					if e.Type()&os.ModeSymlink != 0 {
						if fi, err := os.Stat(path); err == nil && fi.IsDir() {
							if err := walkStaged(base, path, ancestors); err != nil {
								return err
							}
							continue
						}
						// A symlink to a file (or a dangling
						// one) falls through to the .so check
						// below, exactly as WalkDir treated it.
					}
					if !strings.HasSuffix(strings.ToLower(e.Name()), ".so") {
						continue
					}
					// rel is against the ABI dir, not the
					// directory the file was found in: a .so
					// under a symlinked subdir is listed (if
					// at all) by its ABI-relative path.
					rel, err := filepath.Rel(base, path)
					if err != nil {
						return err
					}
					// The listed keys are lowercased (see
					// ValidateNativeLibs: case-insensitive
					// filesystems), so the lookup lowercases too.
					if _, ok := listed[abi+"/"+strings.ToLower(filepath.ToSlash(rel))]; ok {
						continue
					}
					relProj := filepath.ToSlash(filepath.Join(root, abi, rel))
					return fmt.Errorf("native library %q (%s) is in the staging directory but is not listed in native.jni_libs — it is never staged into the .aix: add %q to jni_libs in aixfy.yml (and declare it with @UsesNativeLibraries), or remove the file", relProj, abi, relProj)
				}
				return nil
			}
			if err := walkStaged(dir, dir, make(map[string]bool)); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkELFMatchesABI verifies that the file at path is a real ELF
// shared object built for the given ABI: ELF magic, the right
// class (32-bit for the ARM ABIs, 64-bit for arm64-v8a/x86_64),
// the right machine (EM_ARM for armeabi/armeabi-v7a,
// EM_AARCH64 for arm64-v8a, EM_X86_64 for x86_64), ET_DYN type,
// and 16 KB page-size alignment — every PT_LOAD segment must
// have p_align >= 0x4000, except 0/1 which the ELF spec defines
// as "no alignment constraint". The alignment rule is Google's
// current hard requirement (developer.android.com/guide/practices/
// page-sizes): a .so whose LOAD segments are only 4 KB-aligned
// segfaults on 16 KB devices, and Play blocks updates targeting
// API 35+ without it from 1 Feb 2027. NDK r28+ aligns by
// default, but the check runs explicitly anyway — a prebuilt .so
// from an older NDK, or a toolchain that silently produced 4 KB
// alignment, must fail here loudly (rebuild with a current NDK —
// r30 LTS or newer; r28 is on Google's unsupported list)
// rather than crash on a device. This mirrors `llvm-readelf -lW`
// (all LOAD p_align values >= 0x4000). 16 KB *zip* alignment is
// deliberately NOT checked: MIT's server extracts the .aix with
// ZipInputStream and re-packs .so DEFLATED into the APK, and MIT
// never sets extractNativeLibs=false, so the installer extracts
// the libs at install time and they are never mmap'd from the
// APK — only the ELF alignment matters for MIT apps. armeabi and
// armeabi-v7a share EM_ARM — the ELF header cannot tell them
// apart, so that pair is checked on machine only.
// errELFAlignment marks the 16 KB alignment failure so callers
// can tell it from a wrong-architecture .so: the extension's own
// native libs fail hard, but a third-party dependency AAR's .so
// (e.g. ML Kit translate 17.0.3) cannot be rebuilt by the author,
// so there it is a loud warning and the build continues — the
// library still loads on ordinary 4 KB page devices.
var errELFAlignment = errors.New("16 KB alignment")

func checkELFMatchesABI(path, abi string) error {
	f, err := elf.Open(path)
	if err != nil {
		return fmt.Errorf("is not a valid ELF shared library (%v) — a text file renamed to .so will not load on a device", err)
	}
	defer f.Close()
	wantClass := elf.ELFCLASS32
	wantMachine := elf.EM_ARM
	switch abi {
	case "armeabi", "armeabi-v7a":
		// 32-bit ARM, as above.
	case "arm64-v8a":
		wantClass = elf.ELFCLASS64
		wantMachine = elf.EM_AARCH64
	case "x86":
		// 32-bit Intel. The build's own native ABIs never
		// include x86 (NativeABIs has no x86 entry), but the
		// test APK's known-ABI set does (apkKnownABIs), so an
		// AAR's jni/x86/*.so reaches this check — and without
		// this case it was misjudged as an ARM .so (the default
		// above) and rejected even when correctly built (D-R1).
		wantMachine = elf.EM_386
	case "x86_64":
		wantClass = elf.ELFCLASS64
		wantMachine = elf.EM_X86_64
	}
	if f.Class != wantClass {
		return fmt.Errorf("is a %d-bit ELF file, but ABI %s needs %d-bit — the .so was built for the wrong architecture", classBits(f.Class), abi, classBits(wantClass))
	}
	if f.Machine != wantMachine {
		return fmt.Errorf("is built for machine %s, but ABI %s needs %s — the .so is in the wrong ABI directory", f.Machine, abi, wantMachine)
	}
	if f.Type != elf.ET_DYN {
		return fmt.Errorf("is not a shared library (ELF type %s, want ET_DYN) — only shared objects (.so) can be packed as native libraries", f.Type)
	}
	// 16 KB ELF alignment: every PT_LOAD segment's p_align must
	// be at least 0x4000 — except 0 and 1, which the ELF spec
	// defines as "no alignment constraint" (p_vaddr and p_offset
	// need not be congruent at all), so such a segment loads
	// fine on any page size and must not be rejected. A file
	// with no LOAD segments is not a usable shared library at all.
	foundLoad := false
	for _, prog := range f.Progs {
		if prog.Type != elf.PT_LOAD {
			continue
		}
		foundLoad = true
		if prog.Align > 1 && prog.Align < 0x4000 {
			return fmt.Errorf("%w: has a LOAD segment with alignment 0x%x, below the 0x4000 (16 KB) minimum — the .so will crash on 16 KB page-size devices and Play blocks updates targeting API 35+ without 16 KB support from 1 Feb 2027; rebuild it with a current NDK (r30 LTS or newer — r28+ aligns by default, but r28 is on Google's unsupported list)", errELFAlignment, prog.Align)
		}
	}
	if !foundLoad {
		return fmt.Errorf("has no LOAD segments — not a usable shared library")
	}
	return nil
}

func classBits(c elf.Class) int {
	if c == elf.ELFCLASS64 {
		return 64
	}
	return 32
}

// stageNativeLibs copies validated `native.jni_libs` files into the
// raw build directory at files/<abi>/<name>.so — exactly the layout
// MIT's AttachNativeLibs reads — each file exactly once per ABI.
// When stripTool is non-empty, each staged copy (never the
// project's own file) is run through `llvm-strip --strip-all`
// first, and the before/after sizes are recorded on the returned
// entries for the size breakdown. A strip failure fails the build
// loudly: a half-stripped .so must never ship as success. An empty
// list stages nothing.
func stageNativeLibs(rawDir string, libs []NativeLib, stripTool string) ([]NativeLib, error) {
	out := make([]NativeLib, 0, len(libs))
	for _, lib := range libs {
		dest := filepath.Join(rawDir, "files", lib.ABI, lib.Name)
		if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
			return nil, err
		}
		if err := copyFile(lib.AbsPath, dest); err != nil {
			return nil, err
		}
		staged := lib
		if stripTool != "" {
			if err := stripNativeLib(stripTool, dest); err != nil {
				return nil, fmt.Errorf("stripping native library %s (%s) failed: %v — fix the strip tool or set `strip: false` under `native:` to ship the .so unstripped", lib.Entry, lib.ABI, err)
			}
			staged.Stripped = true
			if info, err := os.Stat(dest); err == nil {
				staged.StrippedSize = info.Size()
			}
		}
		out = append(out, staged)
	}
	return out, nil
}

// stripNativeLibTimeout bounds one llvm-strip spawn (FIMP-25).
// Package var (same shape as javaVersionProbeTimeout) so tests can
// shorten it.
var stripNativeLibTimeout = 5 * time.Minute

// stripNativeLib runs llvm-strip --strip-all over one staged .so.
// --strip-all removes the symbol table and debug info; the dynamic
// symbols JNI needs (the Java_<Class>_<method> exports) live in
// .dynsym, which --strip-all keeps. The command is run with no
// shell, so no quoting or separator rules differ between OSes.
func stripNativeLib(stripTool, path string) error {
	// Bounded at 5 minutes (generous: stripping one .so takes well
	// under a second) through ProcessRunner — NOT a bare
	// exec.CommandContext(...).CombinedOutput(): a grandchild
	// holding the pipe open blocks CombinedOutput past the deadline
	// (the deadline kills the child, but nobody reaps the drain —
	// D-P2-5 / NEW-17). ProcessRunner's runCombined bounds the
	// drain by the same budget and closes the pipe on expiry.
	pr := &utils.ProcessRunner{Timeout: stripNativeLibTimeout}
	var env []string
	if stripTool == strings.TrimSpace(os.Getenv("AIXFY_LLVM_STRIP")) && stripTool != "" {
		// The bundled strip ships renamed (libaixfy_llvm_strip.so,
		// really llvm-objcopy): argv[0] must say llvm-strip, and
		// its libLLVM closure loads from the toolchain tree.
		pr.Argv0 = "llvm-strip"
		if tc, present, err := appNativeToolchain(); err == nil && present {
			env = tc.env()
		}
	}
	out, err := pr.RunOutput(stripTool, []string{"--strip-all", path}, env)
	if err != nil {
		msg := strings.TrimSpace(out)
		if msg != "" {
			return fmt.Errorf("%v: %s", err, msg)
		}
		return err
	}
	return nil
}

// validateNativeBuildInfos cross-checks the staged .so files
// against what the annotation processor emitted into
// component_build_infos.json, and fails loudly on any mismatch —
// before the build proceeds to packaging:
//
//   - a staged .so that no component declares for its ABI
//     (MIT would never copy it into the APK, so shipping it only
//     burns .aix size);
//   - a declared (ABI, .so) in a shipped ABI with no staged file
//     (MIT's build server would fail the whole app build with a
//     generic error, naming neither the file nor the ABI).
//
// It also warns loudly (not an error — MIT accepts partial
// coverage, and a project may legitimately target one ABI) when a
// component declares a library for an ABI outside target_abis
// (that entry is dropped from "native" by filterNativeBuildInfos)
// and when arm64-v8a is missing while other ABIs exist (Google
// Play requires 64-bit support, so an app built from this
// extension is rejected by Play without it).
func validateNativeBuildInfos(libs []NativeLib, buildInfos []utils.ComponentBuildInfo, targetABIs []string) ([]string, error) {
	target := make(map[string]bool, len(targetABIs))
	for _, abi := range targetABIs {
		target[abi] = true
	}
	staged := make(map[string]bool, len(libs))
	for _, lib := range libs {
		staged[lib.ABI+"/"+lib.Name] = true
	}
	var warnings []string
	declared := make(map[string]string, 0) // "abi/name" -> component type
	anyDeclared := false
	shippedABIs := make(map[string]bool)
	for _, lib := range libs {
		if target[lib.ABI] {
			shippedABIs[lib.ABI] = true
		}
	}
	for _, info := range buildInfos {
		for _, entry := range info.Native {
			abi, name, ok := parseNativeBuildInfoName(entry)
			if !ok {
				return nil, fmt.Errorf("component %s declares native library %q, which is not a .so file name — @UsesNativeLibraries entries must be .so file names like \"libfoo.so\"", info.Type, entry)
			}
			anyDeclared = true
			key := abi + "/" + name
			// Same (ABI, .so) declared by two components is fine
			// — the file stages once and both components list it
			// — so only the first declarer is kept, for the
			// messages below.
			if _, dup := declared[key]; !dup {
				declared[key] = info.Type
			}
			if !target[abi] {
				warnings = append(warnings, fmt.Sprintf("component %s declares native library %s for ABI %s, which is not in target_abis (%s) — the entry is dropped from the build and no .so is staged for it", info.Type, name, abi, strings.Join(targetABIs, ", ")))
				continue
			}
			if !staged[key] {
				return nil, fmt.Errorf("component %s declares native library %s for ABI %s in @UsesNativeLibraries, but no .so is staged for it — add it to native.jni_libs in aixfy.yml (e.g. \"jni/%s/%s\"), or remove the declaration", info.Type, name, abi, abi, name)
			}
		}
	}
	for _, lib := range libs {
		key := lib.ABI + "/" + lib.Name
		if _, ok := declared[key]; !ok {
			return nil, fmt.Errorf("native library %s (%s) is staged but no component declares it — add @UsesNativeLibraries(%s = %q) to the component, or remove the file from native.jni_libs", lib.Entry, lib.ABI, abiFieldName(lib.ABI), lib.Name)
		}
	}
	if anyDeclared && len(shippedABIs) > 0 && !shippedABIs["arm64-v8a"] {
		warnings = append(warnings, "no arm64-v8a native library is shipped while other ABIs are — Google Play requires 64-bit (arm64-v8a) support, so an app built with this extension will be rejected by Play; ship an arm64-v8a .so unless the extension is never distributed through Play")
	}
	return warnings, nil
}

// abiFieldName maps an ABI directory to the @UsesNativeLibraries
// field that declares it, for error messages.
func abiFieldName(abi string) string {
	switch abi {
	case "armeabi":
		return "libraries"
	case "armeabi-v7a":
		return "v7aLibraries"
	case "arm64-v8a":
		return "v8aLibraries"
	case "x86_64":
		return "x86_64Libraries"
	}
	return ""
}

// filterNativeBuildInfos drops "native" entries for ABIs outside
// target_abis from component_build_infos.json (the processor emits
// every declared ABI; the config decides which ship). The file is
// left byte-identical when nothing is dropped, so a project that
// ships every declared ABI builds byte-identically to before.
// It returns whether the file was rewritten.
func filterNativeBuildInfos(path string, targetABIs []string) (bool, error) {
	target := make(map[string]bool, len(targetABIs))
	for _, abi := range targetABIs {
		target[abi] = true
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("unable to read %s: %v", path, err)
	}
	var arr []map[string]interface{}
	if err := json.Unmarshal(data, &arr); err != nil {
		return false, fmt.Errorf("unable to parse %s: %v", path, err)
	}
	changed := false
	for _, obj := range arr {
		raw, ok := obj["native"]
		if !ok {
			continue
		}
		entries, ok := raw.([]interface{})
		if !ok {
			continue
		}
		kept := entries[:0]
		for _, e := range entries {
			s, ok := e.(string)
			if !ok {
				kept = append(kept, e)
				continue
			}
			abi, _, ok := parseNativeBuildInfoName(s)
			if !ok || target[abi] {
				kept = append(kept, e)
			} else {
				changed = true
			}
		}
		if changed {
			obj["native"] = kept
		}
	}
	if !changed {
		return false, nil
	}
	out, err := marshalMetadataJSON(arr)
	if err != nil {
		return false, fmt.Errorf("unable to write %s: %v", path, err)
	}
	return true, os.WriteFile(path, out, 0644)
}

// aixSizeWarning reports an oversize finished .aix — for every
// build, native or not. It returns "" when the .aix fits the 4 MB
// Designer limit with room to spare (or cannot be statted), and
// otherwise a loud warning naming the limit, the actual size, and
// the biggest contributors (largest zip entries by uncompressed
// size), with the native payload itemised when the build staged
// any .so files, so the author can see what to shrink. It also
// warns when the .aix is under the limit but within
// aixSizeHeadroomWarnBytes of it — the same headroom warning
// `aixfy check` gives (M-3), so the author hears about it at
// build time, the moment they are watching, instead of only when
// they separately run check. Oversize and headroom are WARNINGS,
// never failures: the build succeeds and the .aix is published —
// the Designer refuses extensions over 4 MB, so the author must
// shrink it (strip the .so files, ship fewer ABIs, shrink the
// Java side with R8) before it can be imported.
// published says whether this run published the file (a full
// build) or is re-reporting the .aix a previous build published
// (the fingerprint-skip path, which publishes nothing) — the
// wording must not claim a skipped run published anything.
func aixSizeWarning(aixPath string, nativeLibs []NativeLib, published bool) string {
	fi, err := os.Stat(aixPath)
	if err != nil {
		return ""
	}
	if fi.Size() <= MaxAixSizeBytes {
		// Under the limit but within headroom of it: warn, so
		// the next dependency does not tip the build over with
		// no earlier warning (A2-L2 — the M-3 headroom warning
		// used to live only in `aixfy check`). Same threshold
		// and wording as checkAixSize; at exactly the threshold
		// the headroom is still a full 500 KB, so no warning.
		if headroom := MaxAixSizeBytes - fi.Size(); headroom < aixSizeHeadroomWarnBytes {
			var b strings.Builder
			fmt.Fprintf(&b, ".aix is %s, only %s under the 4 MB Designer limit — the next dependency you add may push it over, and the Designer refuses extensions over 4 MB", formatBytes(fi.Size()), formatBytes(headroom))
			if top, err := largestZipEntries(aixPath, 5); err == nil && len(top) > 0 {
				fmt.Fprintf(&b, "; biggest entries in the .aix:")
				for _, e := range top {
					fmt.Fprintf(&b, " %s %s", e.name, formatBytes(e.size))
				}
			}
			fmt.Fprintf(&b, ". Shrink the extension: ship fewer ABIs with native.target_abis (arm64-v8a alone is usually enough), or shrink the Java side with R8 (R8: true).")
			return b.String()
		}
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, ".aix is %s, OVER the 4 MB Designer limit (%d bytes) — the Designer refuses extensions over 4 MB, so this .aix cannot be imported until you shrink it. ", formatBytes(fi.Size()), MaxAixSizeBytes)
	if published {
		fmt.Fprintf(&b, "The build succeeded and the file was published")
	} else {
		fmt.Fprintf(&b, "Nothing was rebuilt in this run — this is the .aix the last build published")
	}
	if len(nativeLibs) > 0 {
		var nativeTotal int64
		fmt.Fprintf(&b, "; native libraries:")
		for _, lib := range nativeLibs {
			nativeTotal += lib.StrippedSize
			fmt.Fprintf(&b, " %s (%s) %s", lib.Name, lib.ABI, formatBytes(lib.StrippedSize))
		}
		fmt.Fprintf(&b, " — native total %s", formatBytes(nativeTotal))
	}
	if top, err := largestZipEntries(aixPath, 5); err == nil && len(top) > 0 {
		fmt.Fprintf(&b, "; biggest entries in the .aix:")
		for _, e := range top {
			fmt.Fprintf(&b, " %s %s", e.name, formatBytes(e.size))
		}
	}
	fmt.Fprintf(&b, ". Shrink the extension: strip the .so files (on by default), ship fewer ABIs with native.target_abis (arm64-v8a alone is usually enough), or shrink the Java side with R8 (R8: true).")
	return b.String()
}

// nativeLibsFromAix re-derives the staged native libraries from
// a finished .aix: entries at <package>/files/<abi>/<name>.so
// (the phase-1 staging layout, see aixZipMethod). The
// fingerprint-skip path has no validated native list — the build
// that staged them is long gone — so the oversize warning
// re-reads them from the file it is warning about instead of
// passing nil. Sizes are the uncompressed entry sizes, i.e. the
// stripped sizes as shipped. A non-zip or .so-less file yields
// nil, and the warning simply omits the itemisation.
func nativeLibsFromAix(aixPath string) []NativeLib {
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return nil
	}
	defer r.Close()
	var libs []NativeLib
	for _, f := range r.File {
		parts := strings.Split(f.Name, "/")
		if len(parts) != 4 || parts[1] != "files" || !isNativeABI(parts[2]) ||
			!strings.HasSuffix(strings.ToLower(parts[3]), ".so") {
			continue
		}
		libs = append(libs, NativeLib{ABI: parts[2], Name: parts[3], StrippedSize: int64(f.UncompressedSize64)})
	}
	sort.Slice(libs, func(i, j int) bool {
		if libs[i].ABI != libs[j].ABI {
			return libs[i].ABI < libs[j].ABI
		}
		return libs[i].Name < libs[j].Name
	})
	return libs
}

// largestZipEntries lists the biggest entries of a zip file by
// uncompressed size, most first.
type zipEntrySize struct {
	name string
	size int64
}

func largestZipEntries(path string, n int) ([]zipEntrySize, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := make([]zipEntrySize, 0, len(r.File))
	for _, f := range r.File {
		out = append(out, zipEntrySize{name: f.Name, size: int64(f.UncompressedSize64)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].size > out[j].size })
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// formatBytes renders a byte count the way the size breakdown does
// (B, KB, MB with two decimals).
func formatBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/1024.0/1024.0)
	case n >= 1024:
		return fmt.Sprintf("%.2f KB", float64(n)/1024.0)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// aixZipMethod picks the zip compression method for one entry of
// the .aix, by its path inside the zip: native libraries
// (<package>/files/<abi>/<lib>.so) are STORED, never DEFLATED.
// Everything else is DEFLATED as before.
//
// STORED is the prescribed .aix layout for native libraries
// (phase 1 decision) and stays: the size question belongs to the
// phase-7 re-audit, not to a silent switch here. But be honest
// about what it costs — the old comment claimed "DEFLATE buys
// almost nothing on ELF binaries", which the project's own
// fixtures contradict (measured 2026-11-22, NativeTest/jni):
// STORED costs 65,432 B where DEFLATE costs 25,262 B, a 40,170 B
// (61%) saving — STORED is ~2.6x the DEFLATE size, and the whole
// payload counts against the 4 MB Designer limit. So a large
// native library can trip the oversize warning here that would
// have fit DEFLATED; ship fewer ABIs (native.target_abis) when
// that bites.
func aixZipMethod(zipPath string) uint16 {
	parts := strings.Split(zipPath, "/")
	// <package>/files/<abi>/<lib>.so — the package is the first
	// segment, so the .so sits at index 3.
	if len(parts) == 4 && parts[1] == "files" && isNativeABI(parts[2]) &&
		strings.HasSuffix(strings.ToLower(parts[3]), ".so") {
		return zip.Store
	}
	return zip.Deflate
}

// writeStoredZipEntry writes one STORED (uncompressed) entry: the
// zip writer needs the CRC-32 and both sizes up front, so the file
// is hashed and copied into a temp file beside it in a single pass,
// and the entry is then written from that temp file. The file is
// read exactly once: the old code opened it twice (hash, then
// copy), so a file that changed between the two passes produced an
// entry whose CRC did not match its bytes. Used only for native .so
// entries (see aixZipMethod).
func writeStoredZipEntry(zw *zip.Writer, zipPath, srcPath string) error {
	f, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := os.CreateTemp(filepath.Dir(srcPath), ".aixfy-stored-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := crc32.NewIEEE()
	size, err := io.Copy(io.MultiWriter(tmp, h), f)
	if err != nil {
		tmp.Close()
		return fmt.Errorf("failed to read %s for the .aix: %w", srcPath, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	hdr := &zip.FileHeader{
		Name:               zipPath,
		Method:             zip.Store,
		CRC32:              h.Sum32(),
		CompressedSize64:   uint64(size),
		UncompressedSize64: uint64(size),
	}
	hdr.SetModTime(utils.ReproducibleTime())
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return err
	}
	tf, err := os.Open(tmpName)
	if err != nil {
		return err
	}
	defer tf.Close()
	if _, err := io.Copy(w, tf); err != nil {
		return fmt.Errorf("failed to write %s into the .aix: %w", zipPath, err)
	}
	return nil
}

// ─── NDK discovery (detection only — never installs anything) ───
//
// Discovery order (phase 2 — see native_cpp.go for the full list
// with install instructions): an explicit `ndk_path:` in
// aixfy.yml, then ANDROID_NDK_HOME, then ANDROID_HOME/
// ANDROID_SDK_ROOT + ndk/<highest version>, then aixfy's
// bundled-SDK location (~/workspace/tools/android-sdk/ndk/*),
// then a user-managed ~/.aixfy/ndk, then the standard
// ~/Android/Sdk/ndk/<highest version>, then — on Windows only —
// the Android Studio default SDK root
// %LOCALAPPDATA%\Android\Sdk\ndk\<highest version>. That last
// step matters: a stock Android Studio install on Windows puts
// the SDK there and sets no ANDROID_HOME, so without it a Windows
// user with a complete SDK still got "no Android NDK found". The
// highest version wins by numeric comparison (compareBuildTools Version, shared with
// the AIDL tool lookup), never lexicographic — "9.x" must not
// beat "10.x". A directory only counts when it holds
// source.properties (a real NDK install), so a stray directory
// never reports as an NDK. An explicit `ndk_path:` that is not a
// real NDK is NOT silently skipped: findNDKWithPath falls through
// (callers that need a hard answer check it themselves — see
// compileCppNative), so a typo'd explicit path fails loudly at
// build time instead of quietly building with another NDK.

// findNDK returns the NDK directory and its version
// (Pkg.Revision from source.properties, e.g. "28.2.13676358"),
// or "" when no NDK is found in any of the checked places.
func findNDK() (path, version string) {
	return findNDKWithPath("")
}

// findNDKWithPath is findNDK with an explicit project-level NDK
// path tried first. The explicit path only counts when it is a
// real NDK directory; otherwise discovery continues with the
// environment (an explicit path that names nothing usable is
// reported by the caller, not hidden here).
func findNDKWithPath(explicit string) (path, version string) {
	return findNDKWithPathForGOOS(explicit, runtime.GOOS)
}

// defaultWindowsSDKRoot is the Android Studio default SDK root
// on Windows, %LOCALAPPDATA%\Android\Sdk — read from the
// environment, never a hardcoded C:\Users\... prefix, so it
// follows the user no matter where their profile lives. "" when
// LOCALAPPDATA is unset.
func defaultWindowsSDKRoot() string {
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		return filepath.Join(local, "Android", "Sdk")
	}
	return ""
}

// defaultDarwinSDKRoot is the Android Studio default SDK root on
// macOS, ~/Library/Android/sdk — read from the user home, never
// a hardcoded /Users/... prefix, so it follows the user no
// matter where their profile lives. "" when the home directory
// cannot be resolved. A stock Studio install sets no
// ANDROID_HOME, so without this probe a default install is
// invisible to NDK/aidl/build-tools discovery — the exact gap
// the Windows probe above was added to fix.
func defaultDarwinSDKRoot() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Library", "Android", "sdk")
	}
	return ""
}

// findNDKWithPathForGOOS is findNDKWithPath parameterised by
// GOOS (same pattern as ndkHostPrebuiltDirsFor): the Windows and
// macOS default-SDK probes only run when goos is "windows" /
// "darwin", and tests can exercise them on Linux by passing the
// GOOS explicitly.
func findNDKWithPathForGOOS(explicit, goos string) (path, version string) {
	if dir := strings.TrimSpace(explicit); dir != "" {
		if v, ok := ndkVersion(dir); ok {
			return dir, v
		}
	}
	if dir := strings.TrimSpace(os.Getenv("ANDROID_NDK_HOME")); dir != "" {
		if v, ok := ndkVersion(dir); ok {
			return dir, v
		}
	}
	for _, envName := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if sdkRoot := strings.TrimSpace(os.Getenv(envName)); sdkRoot != "" {
			if dir, v := newestNDKIn(filepath.Join(sdkRoot, "ndk")); dir != "" {
				return dir, v
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if dir, v := newestNDKIn(filepath.Join(home, "workspace", "tools", "android-sdk", "ndk")); dir != "" {
			return dir, v
		}
		if v, ok := ndkVersion(filepath.Join(home, ".aixfy", "ndk")); ok {
			return filepath.Join(home, ".aixfy", "ndk"), v
		}
		if dir, v := newestNDKIn(filepath.Join(home, "Android", "Sdk", "ndk")); dir != "" {
			return dir, v
		}
	}
	if goos == "windows" {
		if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" {
			if dir, v := newestNDKIn(filepath.Join(sdkRoot, "ndk")); dir != "" {
				return dir, v
			}
		}
	}
	if goos == "darwin" {
		if sdkRoot := defaultDarwinSDKRoot(); sdkRoot != "" {
			if dir, v := newestNDKIn(filepath.Join(sdkRoot, "ndk")); dir != "" {
				return dir, v
			}
		}
	}
	return "", ""
}

// newestNDKIn returns the highest-versioned NDK directory under an
// ndk/ root, or "" when none of the directories is a real NDK.
func newestNDKIn(ndkRoot string) (string, string) {
	entries, err := os.ReadDir(ndkRoot)
	if err != nil {
		return "", ""
	}
	var versions []string
	for _, e := range entries {
		// R2-N6: a symlinked version directory counts too —
		// e.IsDir() is false for a symlink-to-dir, so a
		// symlinked NDK (e.g. ndk/28 -> /opt/ndk-r28c) was
		// skipped and the NDK never found.
		if isDirOrSymlinkToDir(filepath.Join(ndkRoot, e.Name()), e) {
			versions = append(versions, e.Name())
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareBuildToolsVersion(versions[i], versions[j]) > 0
	})
	for _, v := range versions {
		dir := filepath.Join(ndkRoot, v)
		if ver, ok := ndkVersion(dir); ok {
			return dir, ver
		}
	}
	return "", ""
}

// isDirOrSymlinkToDir reports whether a directory entry names a
// directory — directly, or through a symlink (R2-N6: e.IsDir() is
// false for a symlink-to-dir, so symlinked version directories
// were skipped by newestNDKIn and findSDKCmakeIn). A dangling
// symlink stats as nothing and is not a directory.
func isDirOrSymlinkToDir(path string, e os.DirEntry) bool {
	if e.IsDir() {
		return true
	}
	if fi, err := os.Stat(path); err == nil && fi.IsDir() {
		return true
	}
	return false
}

// ndkVersion reads Pkg.Revision from an NDK's source.properties.
// ok is false when the file is missing or has no revision — the
// directory is not treated as an NDK.
func ndkVersion(dir string) (string, bool) {
	data, err := os.ReadFile(filepath.Join(dir, "source.properties"))
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Pkg.Revision") {
			if _, v, ok := strings.Cut(line, "="); ok {
				v = strings.TrimSpace(v)
				if v != "" {
					return v, true
				}
			}
		}
	}
	return "", false
}

// stripExeName is the llvm-strip file name on this OS.
func stripExeName() string {
	if runtime.GOOS == "windows" {
		return "llvm-strip.exe"
	}
	return "llvm-strip"
}

// ndkHostPrebuiltDirs lists the NDK toolchain prebuilt directory
// names for this OS/arch, best first. macOS tries the Apple Silicon
// layout first, then the Intel one (older NDKs ship only the Intel
// layout); Windows uses the windows-x86_64 layout. The NDK never
// shipped an ARM Linux host layout, so Linux is one entry — and
// no entry at all on arm64 Linux or Android (see
// ndkHostPrebuiltDirsFor).
func ndkHostPrebuiltDirs() []string {
	return ndkHostPrebuiltDirsFor(runtime.GOOS, runtime.GOARCH)
}

// ndkHostPrebuiltDirsFor is ndkHostPrebuiltDirs parameterised by
// OS/arch so the host-dependent branches are unit-testable (the
// real function reads runtime.GOOS/GOARCH). It returns no directory
// when no NDK host toolchain can run on the host: on Android
// (Termux) the NDK ships no host toolchain at all — its only Linux
// prebuilt dir is linux-x86_64, glibc-linked, and there is no
// linux-aarch64 layout — so the candidate llvm-strip could never
// execute, and returning it would make findStripTool stop there
// and never reach the working `strip` on PATH. Same for arm64
// Linux, which has no linux-aarch64 host layout either. Callers
// (findStripTool, doctor's NDK check) fall through to PATH, or
// report llvm-strip missing, instead of using a binary that can
// never run.
func ndkHostPrebuiltDirsFor(goos, goarch string) []string {
	if goos == "android" {
		return nil
	}
	switch goos {
	case "windows":
		return []string{"windows-x86_64"}
	case "darwin":
		if goarch == "arm64" {
			return []string{"darwin-arm64", "darwin-x86_64"}
		}
		return []string{"darwin-x86_64"}
	default:
		if goarch == "arm64" {
			return nil
		}
		return []string{"linux-x86_64"}
	}
}

// stripPathCandidatesFor lists the strip tool names looked up on
// PATH, for the given OS. The plain `strip` fallback is Linux and
// Windows only (B2-M1): on macOS the `strip` on PATH is Apple's
// Mach-O-only tool (/usr/bin/strip, Xcode CLT), which fails on an
// ELF .so — so falling back to it hands the build a tool that can
// never strip the staged libraries, and the build fails loudly
// instead of warning and shipping unstripped like it does when no
// strip tool is found at all. A macOS machine with no NDK and no
// llvm-strip therefore gets "" (warn-and-ship-unstripped), the
// same as a Linux machine with no binutils. GNU strip on macOS
// installs as `gstrip`, never as `strip`, so nothing ELF-capable
// is skipped by this gate.
func stripPathCandidatesFor(goos string) []string {
	llvmStrip, strip := "llvm-strip", "strip"
	if goos == "windows" {
		llvmStrip, strip = "llvm-strip.exe", "strip.exe"
	}
	names := []string{llvmStrip}
	if goos != "darwin" {
		names = append(names, strip)
	}
	return names
}

// findStripTool locates an llvm-strip binary for stripping staged
// .so files: first the NDK's own llvm-strip (via findNDKWithPath,
// so an explicit `native.ndk_path` wins exactly like it does for
// compilation — a project that points at its own NDK must not get
// a different NDK's strip tool, or no tool at all when the
// configured NDK is the only one), then llvm-strip on PATH, then
// plain `strip` on PATH (GNU strip understands ELF too — except on
// macOS, where plain `strip` is Apple's Mach-O-only tool and is
// never a fallback; see stripPathCandidatesFor). It
// returns "" when no strip tool is found anywhere — stripping is
// then skipped with a loud warning, not a failure: phase 1 packs
// prebuilt .so files and must work on a machine with no NDK
// installed. Existence is checked, never the exec bit (Windows
// files report no exec bits).
func findStripTool(ndkPath string) string {
	// The bundled on-device llvm-strip (a native library in the
	// app, AIXFY_LLVM_STRIP set by the shell) wins: on the phone
	// there is no NDK and no PATH strip, and the staged .so must
	// strip exactly like desktop.
	if strip := strings.TrimSpace(os.Getenv("AIXFY_LLVM_STRIP")); strip != "" {
		if fi, err := os.Stat(strip); err == nil && !fi.IsDir() {
			return strip
		}
	}
	dir, _ := findNDKWithPath(ndkPath)
	return findStripToolInNDK(dir)
}

// findStripToolInNDK is findStripTool with the NDK directory
// already discovered: the fingerprint path discovers the NDK
// once for its version and passes the directory here instead of
// re-running the whole discovery (env probes, SDK directory
// listings) a second time for the strip tool. An empty dir
// falls through to the PATH candidates, exactly as a failed
// discovery did.
func findStripToolInNDK(dir string) string {
	if dir != "" {
		for _, host := range ndkHostPrebuiltDirs() {
			candidate := filepath.Join(dir, "toolchains", "llvm", "prebuilt", host, "bin", stripExeName())
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				return candidate
			}
		}
	}
	for _, name := range stripPathCandidatesFor(runtime.GOOS) {
		if tool, err := exec.LookPath(name); err == nil {
			return tool
		}
	}
	return ""
}

// exeNameFor appends .exe on Windows, for tools looked up by name.
func exeNameFor(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// cachedToolVersion is toolVersion through the shared probe
// cache (T6): the fingerprint asks for the CMake and strip
// versions on every build, including non-native projects and
// fingerprint-skip builds, and each ask spawned the tool. The
// cached value is the exact first line the probe printed,
// validated by the tool's size+mtime, so the fingerprint bytes
// do not change — only the spawns go away. A failed probe is
// never cached (toolVersion's ""), matching the uncached path.
func cachedToolVersion(fs *services.FileService, path string) string {
	if path == "" {
		return ""
	}
	v, _ := buildstate.CachedProbe(fs, "tool-version:"+path, path, func() (string, bool) {
		out := toolVersion(path)
		return out, out != ""
	})
	return v
}

// toolVersion runs <path> --version and returns its first output
// line (cmake prints "cmake version 3.22.1", llvm-strip "LLVM
// version 19.0.1", GNU strip "GNU strip ... 2.42") — the version
// identity the build fingerprint records (D-P2-3). "" when the tool
// cannot run, prints nothing, or does not answer within 10s: a
// missing/unrunnable tool contributes no version, like a missing
// tool jar contributes no hash.
func toolVersion(path string) string {
	if path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n")
	return strings.TrimSpace(first)
}
