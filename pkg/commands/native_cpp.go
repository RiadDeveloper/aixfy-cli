package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/paths"
	"aixfy/pkg/utils"
)

// Native C/C++ compilation (NDK phase 2) — CMake ONLY.
//
// Research first (2026-11-21, before implementing — see
// ~/workspace/aixfy-cli-go-analysis/ndk-full-round-research-mit.md,
// -fast.md, -toolchain.md, and the plan §3.2/§3.3):
//
//   - Fast v7.4.0 (community topic 129103, post 551) added "Native
//     C/C++ source compilation support. E.g. $PROJECT_DIR/cpp/
//     CMakeLists.txt", prebuilt JNI libs via `jni_libs`, and ABI
//     filtering via `target_abis` (default all four ABIs); v7.6.0
//     (post 553) added C/C++ on Termux and macOS 10+ NDK fixes.
//     Nothing else is public: no compiler, CMake version, NDK
//     version, install step, or toolchain requirement is stated
//     anywhere in the topic or the wiki (install requires only a
//     JDK). In particular Fast's public sources document NO size
//     control for NDK at all — no stripping, no limit handling —
//     so aixfy's size control (strip + -Oz/-flto + target_abis +
//     the 4 MB loud warning, phase 1) is its own, built from
//     standard NDK practice, not a copy of Fast's. There is
//     nothing to copy here; the layout (cpp/CMakeLists.txt) and
//     the key names (jni_libs, target_abis) are the only things
//     taken from Fast's public surface.
//   - Google's own NDK docs ("Get started with the NDK",
//     developer.android.com): "Android Studio's default build
//     tool to compile native libraries is CMake. Android Studio
//     also supports ndk-build due to the large number of existing
//     projects that use the build toolkit. However, if you are
//     creating a new native library, you should use CMake."
//     That is a recommendation for new code, NOT a deprecation:
//     Google has NOT deprecated ndk-build (no NDK release note
//     from r17 through r29 deprecates or removes it), and aixfy
//     must never claim otherwise. What Google did
//     deprecate/remove is other things: ndkCompile, GCC, GNU
//     binutils, GDB, RenderScript, and the armeabi/MIPS ABIs;
//     standalone toolchains are "now unnecessary" since r19.
//     Aixfy uses CMake because Google recommends it for new
//     native libraries, and because the NDK's own toolchain
//     file (android.toolchain.cmake) is the documented
//     cross-compile path — one build per ABI, with a clean
//     place for the 16 KB linker flags. Aixfy never invokes
//     ndk-build, never generates Android.mk/Application.mk, and
//     never falls back to ndk-build when cmake is missing: a
//     missing cmake fails loudly with the exact install command
//     instead. Nothing in this file comes from any other CLI
//     tool's NDK code; it is built fresh from MIT's source (the
//     files/<abi>/ layout and the "native" key) and Google's
//     documented CMake flow.
//   - 16 KB page size (developer.android.com/guide/practices/
//     page-sizes — the real current hard requirement): every
//     PT_LOAD segment of a shipped .so must have p_align >=
//     0x4000, or the library segfaults on 16 KB devices; Play
//     blocks updates targeting API 35+ without it from
//     1 Feb 2027. NDK r28+ aligns by default (the reference NDK
//     is r30, the current LTS), but aixfy verifies every shipped
//     .so explicitly anyway
//     (checkELFMatchesABI) and fails loudly when misaligned.
//     16 KB *zip* alignment is NOT required for MIT apps: the
//     build server extracts the .aix with ZipInputStream, the
//     APK re-packs .so DEFLATED, and MIT never sets
//     extractNativeLibs=false, so the installer extracts the
//     libs at install time and they are never mmap'd from the
//     APK. ELF alignment is what matters, and that is what is
//     checked.
//   - Toolchain versions: the reference NDK is r30
//     (30.0.16248370, the current LTS) with SDK cmake 3.22.1 —
//     the NDK's android.toolchain.cmake needs CMake 3.6+, and
//     3.22.1 bundles ninja. The 2026-11-21 verification ran on
//     the then-current local NDK r28c (28.2.13676358, clang
//     19.0.1); r28 is now on Google's unsupported list, so a
//     fresh install should be r30 — r28c still builds every ABI
//     aixfy ships where it is already installed, so no
//     re-verification download was made. NDK r28 and later also
//     align ELF segments to 16 KB by default (Play's 16 KB
//     page-size requirement, in force for new apps targeting
//     API 35+ since 1 Nov 2025).
//
// How it works: a project with `native:` in aixfy.yml and
// cpp/CMakeLists.txt compiles each add_library(<name> SHARED)
// target for each ABI in target_abis, with -Oz -flto (size!),
// -DANDROID_PLATFORM=android-<platform> (minSdk floor, 21),
// c++_static STL, Release build. The .so files feed the phase-1
// staging path (files/<abi>/<name>.so, llvm-strip --strip-all
// there, size breakdown, 4 MB loud warning) — one code path, not
// two. Whether the .aix entry is STORED or DEFLATED is left to
// the phase-1 staging code and is not claimed as required here:
// MIT's server extracts the .aix with ZipInputStream either way
// and re-packs .so DEFLATED into the APK, so the entry method
// buys nothing either way; the phase-7 re-audit decides it.
//
// Distribution (honest): aixfy does NOT bundle an NDK in the
// tool release — 738 MB–2.2 GB per OS is not shippable in a CLI
// release zip. The user installs the NDK once and aixfy finds it
// (discovery order in findNDKWithPath). The exact install steps
// per OS are in ndkInstallInstructions, the README, and doctor.
//
// Cross-platform: everything here goes through filepath and
// os/exec with per-OS executable names (.exe/.cmd on Windows),
// no Unix-only paths, no shelling out to Unix tools, no exec-bit
// checks. The only OS-specific choices are the cmake/ninja
// executable names and the generator fallback (Ninja when the
// SDK-bundled ninja is found, else "Unix Makefiles" on Unix;
// on Windows without ninja the build fails loudly rather than
// guessing a Visual Studio generator). Linux is run-tested in
// this sandbox; Windows/macOS are compile-checked only here,
// and CI is the run-verification route (pending Dec 1, 2026).

// cppSourceExts are the C/C++ source extensions recognised under
// cpp/. Headers (.h/.hpp) are not listed — CMakeLists.txt names
// them, and a header-only change still rebuilds because the
// fingerprint hashes the whole cpp/ tree. Assembly (.s/.S) counts
// too: hand-written asm (NEON, etc.) is a real CMake source, and
// a project whose only source is a .S file used to fail the
// zero-sources check. The lookup lowercases the extension first:
// .CPP/.Cxx/.CC are valid C++ sources too, and a file with an
// uppercase extension was silently skipped from the build —
// that lowercasing is also what makes ".S" match ".s" here.
var cppSourceExts = map[string]bool{
	".c": true, ".cpp": true, ".cc": true, ".cxx": true, ".C": true,
	".s": true,
}

// nativeCppEnabled reports whether C/C++ compilation runs for
// this project: `native.compile` true forces it on, false forces
// it off, and an absent key means "on exactly when
// cpp/CMakeLists.txt exists" (the Fast layout: writing the
// CMakeLists is the intent to compile). With no `native:` key at
// all, compilation is off — there would be no target_abis and no
// annotation cross-check for the built .so files.
func nativeCppEnabled(projectDir string, cfg *config.Config) bool {
	if cfg == nil || cfg.Native == nil {
		return false
	}
	if cfg.Native.Compile != nil {
		return *cfg.Native.Compile
	}
	_, err := os.Stat(filepath.Join(projectDir, "cpp", "CMakeLists.txt"))
	return err == nil
}

// findCppSources lists the C/C++ sources under a project's cpp/
// dir, project-relative ("cpp/...") and sorted. A symlink inside
// cpp/ that points outside the project is rejected — the build
// must not compile (and ship) code from outside the project
// tree. A symlinked directory that stays inside the project IS
// followed (R2-N3): filepath.WalkDir never descends into one, so
// sources reachable only through a symlink used to be silently
// dropped. An absent cpp/ dir is not an error here (zero
// sources); the caller decides whether that is a loud failure.
func findCppSources(projectDir string) ([]string, error) {
	cppDir := filepath.Join(projectDir, "cpp")
	var out []string
	if err := walkCppDir(projectDir, cppDir, make(map[string]bool), &out); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

// walkCppDir is the recursive core of findCppSources: it follows
// symlinked directories (WalkDir does not), rejects any source
// that resolves outside the project, and fails loudly on a
// symlink loop instead of recursing forever. ancestors holds the
// real paths of the directories on the current descent chain —
// a symlinked dir whose real path is already an ancestor points
// back at itself. Sibling symlinks to the same directory are
// walked under each spelling (both paths name real sources);
// only a loop on one chain is an error.
func walkCppDir(projectDir, dir string, ancestors map[string]bool, out *[]string) error {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	real = filepath.Clean(real)
	if ancestors[real] {
		return fmt.Errorf("C/C++ source directory %q is part of a symlink loop — a symlinked directory points back at one of its own ancestors", dir)
	}
	ancestors[real] = true
	defer delete(ancestors, real)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if err := walkCppDir(projectDir, path, ancestors, out); err != nil {
				return err
			}
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(path); err == nil && fi.IsDir() {
				if err := walkCppDir(projectDir, path, ancestors, out); err != nil {
					return err
				}
				continue
			}
			// A symlink to a file (or a dangling one) falls
			// through to the file handling below: a source
			// symlink escaping the project is rejected there,
			// exactly as WalkDir used to reject it.
		}
		if !cppSourceExts[strings.ToLower(filepath.Ext(e.Name()))] {
			continue
		}
		if _, err := resolveInsideProject(projectDir, path); err != nil {
			return fmt.Errorf("C/C++ source %q escapes the project directory", path)
		}
		rel, err := filepath.Rel(projectDir, path)
		if err != nil {
			return err
		}
		*out = append(*out, filepath.ToSlash(rel))
	}
	return nil
}

// cmakeAddLibrary matches an add_library(<name> <kind> ...)
// call in a CMakeLists.txt. Only SHARED and MODULE produce a
// .so; STATIC/OBJECT/INTERFACE/ALIAS targets are skipped by the
// caller (they never produce a file the .aix can ship). The name
// may be quoted ("my-lib") — CMake allows that, so the quotes
// are matched and dropped, not treated as part of the name. It
// may also be a ${VAR} reference (FP2-27: ${PROJECT_NAME} is
// idiomatic CMake) or mix literals with one — parseCMakeTargets
// resolves those through project()/set() below, since the name
// is used literally as lib<name>.so. The third group captures
// the token after the kind, and only when it is a whole word
// (followed by whitespace, ")" or end of line): a source file
// literally named imported.cpp must not count — the [A-Za-z]+
// alone would match its "imported" prefix.
var cmakeAddLibrary = regexp.MustCompile(`(?im)add_library\s*\(\s*"?((?:[A-Za-z0-9_.\-]+|\$\{[A-Za-z0-9_]+\})+)"?\s+([A-Za-z]+)(?:\s+([A-Za-z]+)(?:\s|\)|$))?`)

// cmakeProjectRe matches project(<name> ...) — the first token
// is the project name, which CMake also exposes as PROJECT_NAME.
var cmakeProjectRe = regexp.MustCompile(`(?im)project\s*\(\s*([A-Za-z0-9_.\-]+)`)

// cmakeSetRe matches a simple set(<VAR> <value>) — one literal
// value, quoted or bare. Multi-value sets, CACHE/FORCE forms and
// values built from other variables are not resolved: the first
// literal token is what a library name can be.
var cmakeSetRe = regexp.MustCompile(`(?im)set\s*\(\s*([A-Za-z0-9_]+)\s+(?:"([^"]*)"|([A-Za-z0-9_.\-/]+))`)

// cmakeVarRe matches one ${VAR} reference inside a target name.
// Hyphens are legal in CMake variable names — find_library's
// idiomatic ${log-lib} needs them.
var cmakeVarRe = regexp.MustCompile(`\$\{([A-Za-z0-9_-]+)\}`)

// collectCMakeVars reads the simple variable bindings a
// CMakeLists.txt defines: project(<name>) sets PROJECT_NAME, and
// set(<VAR> <value>) sets VAR. Later definitions win, as in
// CMake. Only literal values are collected — a value that is
// itself a reference is left out, so it fails loudly at use
// instead of resolving to a half-substituted name.
func collectCMakeVars(stripped string) map[string]string {
	vars := make(map[string]string)
	for _, m := range cmakeProjectRe.FindAllStringSubmatch(stripped, -1) {
		vars["PROJECT_NAME"] = m[1]
	}
	for _, m := range cmakeSetRe.FindAllStringSubmatch(stripped, -1) {
		value := m[2]
		if value == "" {
			value = m[3]
		}
		if !strings.Contains(value, "${") {
			vars[m[1]] = value
		}
	}
	return vars
}

// readStrippedCMakeLists reads a CMakeLists.txt with its comments
// (# to end of line) removed, so a commented-out command never
// invents a target or a property.
func readStrippedCMakeLists(cmakeListsPath string) (string, error) {
	data, err := os.ReadFile(cmakeListsPath)
	if err != nil {
		return "", fmt.Errorf("unable to read %s: %v", cmakeListsPath, err)
	}
	var stripped strings.Builder
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		stripped.WriteString(line)
		stripped.WriteString("\n")
	}
	return stripped.String(), nil
}

// cmakeSetTargetPropertiesRe matches a
// set_target_properties(<target> PROPERTIES <name> <value> ...)
// call — the per-target output properties that move the built .so
// away from the build-dir root (B2-L5). The properties body is
// captured up to the first ")": a value containing ")" is not
// supported (no real OUTPUT_NAME or output directory contains one).
var cmakeSetTargetPropertiesRe = regexp.MustCompile(`(?im)set_target_properties\s*\(\s*([A-Za-z0-9_.\-]+|\$\{[A-Za-z0-9_]+\})\s+PROPERTIES\s+([^)]*)\)`)

// cmakeTargetProps are the per-target output properties that decide
// the built .so's file name and directory: OUTPUT_NAME renames it,
// PREFIX replaces the "lib" prefix ("" removes it), and
// LIBRARY_OUTPUT_DIRECTORY moves it. An unset property keeps
// cmake's default (prefix nil = "lib", outputName "" = the target
// name, libOutDir "" = the build dir).
type cmakeTargetProps struct {
	outputName string
	prefix     *string
	libOutDir  string
}

// cmakePropString reads one "<name> <value>" property out of a
// set_target_properties body: the value may be quoted or bare, and
// a quoted "" is a real empty value (PREFIX ""), not an absent
// property. A value built from a variable (${...}) or a generator
// expression (<...>) is unresolvable here and counts as absent —
// the build-dir scan in findBuiltNativeLib still finds the file.
// ok is false when the property is not present at all.
func cmakePropString(body, name string) (value string, ok bool) {
	re := regexp.MustCompile(`(?i)\b` + name + `\s+(?:"([^"]*)"|([^\s)]+))`)
	m := re.FindStringSubmatch(body)
	if m == nil {
		return "", false
	}
	if m[2] != "" {
		value = m[2]
	} else {
		value = m[1]
	}
	if strings.Contains(value, "$") || strings.Contains(value, "<") || strings.Contains(value, ">") {
		return "", false
	}
	return value, true
}

// parseCMakeTargetProps reads the per-target output properties a
// CMakeLists.txt sets (OUTPUT_NAME, PREFIX,
// LIBRARY_OUTPUT_DIRECTORY), keyed by target name. A property
// block naming a ${VAR} target resolves it through the file's own
// set()/project() bindings, like parseCMakeTargets does for
// add_library names; an unresolvable name is skipped (the
// default-name scan still runs for that target).
func parseCMakeTargetProps(cmakeListsPath string) (map[string]cmakeTargetProps, error) {
	stripped, err := readStrippedCMakeLists(cmakeListsPath)
	if err != nil {
		return nil, err
	}
	vars := collectCMakeVars(stripped)
	props := make(map[string]cmakeTargetProps)
	for _, m := range cmakeSetTargetPropertiesRe.FindAllStringSubmatch(stripped, -1) {
		target := m[1]
		if strings.Contains(target, "${") {
			v := cmakeVarRe.FindStringSubmatch(target)[1]
			val, ok := vars[v]
			if !ok || val == "" {
				continue
			}
			target = val
		}
		p := props[target]
		if v, ok := cmakePropString(m[2], "OUTPUT_NAME"); ok {
			p.outputName = v
		}
		if v, ok := cmakePropString(m[2], "PREFIX"); ok {
			vv := v
			p.prefix = &vv
		}
		if v, ok := cmakePropString(m[2], "LIBRARY_OUTPUT_DIRECTORY"); ok {
			p.libOutDir = v
		}
		props[target] = p
	}
	return props, nil
}

// findBuiltNativeLib locates the .so cmake built for target under
// buildDir (B2-L5). The old code looked only at
// <buildDir>/lib<target>.so, so OUTPUT_NAME, PREFIX,
// LIBRARY_OUTPUT_DIRECTORY and add_subdirectory() builds failed
// loudly for a .so that cmake had built fine. The search, in
// order: the build-dir root (the common case, and the only place
// the old code looked), LIBRARY_OUTPUT_DIRECTORY when it names a
// plain directory, then a walk of the whole build tree for the
// expected name — which is where an add_subdirectory() target and
// an unparsed output directory land. The default lib<target>.so
// name is tried as well, in case OUTPUT_NAME came from a variable
// this parser could not resolve. Several same-name files is a loud
// error naming them (a stale same-name .so from an earlier build
// is the only false hit, and the ELF check after this still
// rejects a wrong-ABI file); no file at all names the build dir
// that was searched, so the user can see the .so landed next door.
func findBuiltNativeLib(buildDir, target string, props cmakeTargetProps) (name, soPath string, err error) {
	prefix := "lib"
	if props.prefix != nil {
		prefix = *props.prefix
	}
	outName := target
	if props.outputName != "" {
		outName = props.outputName
	}
	expected := prefix + outName + ".so"
	if p := filepath.Join(buildDir, expected); nativeLibFileExists(p) {
		return expected, p, nil
	}
	if props.libOutDir != "" {
		dir := props.libOutDir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(buildDir, dir)
		}
		if p := filepath.Join(dir, expected); nativeLibFileExists(p) {
			return expected, p, nil
		}
	}
	candidates := []string{expected}
	if def := "lib" + target + ".so"; def != expected {
		candidates = append(candidates, def)
	}
	for _, cand := range candidates {
		var found []string
		_ = filepath.WalkDir(buildDir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != cand {
				return nil
			}
			found = append(found, path)
			return nil
		})
		switch len(found) {
		case 0:
		case 1:
			return cand, found[0], nil
		default:
			if props.libOutDir != "" {
				dir := props.libOutDir
				if !filepath.IsAbs(dir) {
					dir = filepath.Join(buildDir, dir)
				}
				for _, p := range found {
					if p == filepath.Join(dir, cand) {
						return cand, p, nil
					}
				}
			}
			return "", "", fmt.Errorf("produced %d files named %s for target %q under %s (%s) — set LIBRARY_OUTPUT_DIRECTORY on the target (or give it a distinct OUTPUT_NAME) so the built .so is unambiguous", len(found), cand, target, buildDir, strings.Join(found, ", "))
		}
	}
	return "", "", fmt.Errorf("produced no %s for target %q — searched the whole build directory %s (build-dir root, LIBRARY_OUTPUT_DIRECTORY, and subdirectories) and found no file of that name; check that cpp/CMakeLists.txt really builds a SHARED library named %q", expected, target, buildDir, target)
}

func nativeLibFileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// parseCMakeTargets reads the SHARED/MODULE library targets from
// a CMakeLists.txt — each becomes one lib<name>.so per ABI.
// CMake comments (# to end of line) are stripped first so a
// commented-out add_library does not invent a target. It fails
// loudly when no shared-library target exists: a CMakeLists.txt
// that builds nothing shippable must not silently succeed.
func parseCMakeTargets(cmakeListsPath string) ([]string, error) {
	stripped, err := readStrippedCMakeLists(cmakeListsPath)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var targets []string
	vars := collectCMakeVars(stripped)
	for _, m := range cmakeAddLibrary.FindAllStringSubmatch(stripped, -1) {
		kind := strings.ToUpper(m[2])
		if kind != "SHARED" && kind != "MODULE" {
			continue
		}
		// R2-N2: an IMPORTED target is a prebuilt library CMake
		// never builds — no .so is produced for it — so it is
		// not a build target. Without this the build failed
		// later for the missing .so, naming the target as if
		// CMake had failed to build it.
		if len(m) > 3 && strings.EqualFold(m[3], "IMPORTED") {
			continue
		}
		name := m[1]
		// Resolve ${VAR} references in the target name: the
		// name is used literally as lib<name>.so, so an
		// unresolved reference could never match the file
		// CMake builds. An unknown variable fails loudly
		// naming it instead of silently producing that
		// impossible name.
		if strings.Contains(name, "${") {
			unknown := ""
			name = cmakeVarRe.ReplaceAllStringFunc(name, func(ref string) string {
				v := cmakeVarRe.FindStringSubmatch(ref)[1]
				if val, ok := vars[v]; ok {
					return val
				}
				unknown = v
				return ref
			})
			if unknown != "" {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: add_library target %q names unknown CMake variable %q — set it with set(%s ...) or project(...) first, or use a literal library name", m[1], unknown, unknown)
			}
			if name == "" {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: add_library target %q resolved to an empty library name — check the set()/project() value behind it", m[1])
			}
		}
		// R2-N5: the dedup key is lowercased — on a
		// case-insensitive filesystem (Windows, macOS) libFoo.so
		// and libfoo.so are the same staged file, so targets
		// differing only by case must collapse to one (the first
		// spelling wins) instead of both being built with one
		// overwriting the other.
		if !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			targets = append(targets, name)
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("cpp/CMakeLists.txt has no add_library(<name> SHARED ...) target — a CMakeLists.txt that builds no shared library cannot produce a .so to ship; add one, e.g. add_library(native-lib SHARED native-lib.cpp)")
	}
	return targets, nil
}

// findCMake locates a cmake binary for driving the NDK build:
// first the SDK's own cmake package next to the NDK (see
// findSDKCmake — the SDK ships cmake 3.22.1 with ninja in the
// same bin/ dir), then cmake on PATH. "" means none found
// anywhere — the caller fails loudly with the install command.
func findCMake(ndkDir string) string {
	if cmake := findSDKCmake(ndkDir); cmake != "" {
		return cmake
	}
	if tool, err := exec.LookPath(exeNameFor("cmake")); err == nil {
		return tool
	}
	return ""
}

// findNinja locates a ninja binary to drive the cmake build:
// first next to the cmake binary itself (the SDK's cmake package
// bundles ninja in the same bin/ dir), then ninja on PATH. ""
// means none found — the caller falls back to "Unix Makefiles"
// on Unix, or fails loudly on Windows.
func findNinja(cmakePath string) string {
	if cmakePath != "" {
		candidate := filepath.Join(filepath.Dir(cmakePath), exeNameFor("ninja"))
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	if tool, err := exec.LookPath(exeNameFor("ninja")); err == nil {
		return tool
	}
	return ""
}

// ndkInstallInstructions is the exact per-OS install for an NDK
// + CMake, printed when compilation needs a toolchain that is
// not on the machine. sdkmanager is the primary route (it is
// what Android Studio runs underneath); the direct-download
// zips are the fallback when sdkmanager cannot fetch (the known
// sandbox proxy quirk: Java cannot use the localhost HTTP
// proxy, so sdkmanager --list fails there — curl + unzip works).
func ndkInstallInstructions() string {
	return "install the Android NDK and CMake, then re-run the build:\n" +
		"  Linux/macOS: sdkmanager \"ndk;30.0.16248370\" \"cmake;3.22.1\"\n" +
		"    (or Android Studio: SDK Manager > SDK Tools > NDK (Side by side) + CMake)\n" +
		"    then set ANDROID_NDK_HOME to the NDK directory, e.g. $ANDROID_HOME/ndk/30.0.16248370\n" +
		"  Windows: sdkmanager \"ndk;30.0.16248370\" \"cmake;3.22.1\"\n" +
		"    (or Android Studio's SDK Manager, same checkboxes as above)\n" +
		"    then set ANDROID_NDK_HOME to e.g. %LOCALAPPDATA%\\Android\\Sdk\\ndk\\30.0.16248370\n" +
		"  Direct download (any OS, no sdkmanager needed):\n" +
		"    https://dl.google.com/android/repository/android-ndk-r30-linux.zip\n" +
		"    (windows: android-ndk-r30-windows.zip, macOS: android-ndk-r30-darwin.zip)\n" +
		"    unzip it and set ANDROID_NDK_HOME to the extracted directory, or pass\n" +
		"    ndk_path: <that directory> under `native:` in aixfy.yml.\n" +
		"  Or set ndk_path: in aixfy.yml to an NDK you already have installed."
}

// termuxToolchainFileName is the CMake toolchain file for
// Termux-clang native builds. The search walks the apk/ trees
// for this file name instead of hardcoding its directory: the
// file name alone identifies it, and the directory is the app's
// layout, not the CLI's.
const termuxToolchainFileName = "aarch64-termux.cmake"

// findTermuxToolchainFile locates the Termux toolchain file
// under an apk/ tree at the install root: next to the running
// binary, the working directory, or $AIXFY_HOME. "" when no
// apk/ tree holds it.
func findTermuxToolchainFile() string {
	roots := []string{}
	if exe, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Dir(exe))
	}
	if cwd, err := os.Getwd(); err == nil {
		roots = append(roots, cwd)
	}
	if home := strings.TrimSpace(os.Getenv("AIXFY_HOME")); home != "" {
		roots = append(roots, home)
	}
	for _, root := range roots {
		found := ""
		_ = filepath.WalkDir(filepath.Join(root, "apk"), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if found == "" && !d.IsDir() && d.Name() == termuxToolchainFileName {
				found = path
			}
			return nil
		})
		if found != "" {
			return found
		}
	}
	return ""
}

// termuxPrefix returns the Termux prefix directory from the
// environment ($TERMUX_PREFIX, else $PREFIX) — the directory
// the Termux toolchain file needs. "" when neither is set.
func termuxPrefix() string {
	if p := strings.TrimSpace(os.Getenv("TERMUX_PREFIX")); p != "" {
		return p
	}
	return strings.TrimSpace(os.Getenv("PREFIX"))
}

// compileCppNative compiles a project's C/C++ sources with CMake
// and returns the built .so files as NativeLib entries, ready to
// feed the phase-1 staging path (stageNativeLibs). It returns
// (nil, nil) when compilation is not enabled for the project.
// Every failure is loud and names the cause: an explicit
// compile: true with no CMakeLists.txt, zero C/C++ sources, no
// shared-library target, no usable NDK, no cmake, a failed
// configure/build step (with the tool's output tail), a missing
// .so for a target/ABI, or a .so built for the wrong ABI. A
// failed native compile fails the whole build — it never
// reports success with stale or missing .so files.
//
// Build outputs live under .AIXFY/build/native/<abi>/ (build
// intermediates, reconfigured only when the configure inputs
// change — a .aixfy-configure-args stamp records them — and
// otherwise rebuilt incrementally by ninja/make). The project's
// own cpp/ tree is never written to: build outputs stay out of
// the source tree, so a stale compiled .so can never be packaged
// by accident.
func compileCppNative(projectDir string, cfg *config.Config) ([]NativeLib, error) {
	if !nativeCppEnabled(projectDir, cfg) {
		return nil, nil
	}
	// On-device: the app bundles clang/lld as native libraries
	// plus a trimmed sysroot (native_direct.go) — when the
	// shell's AIXFY_CLANG/AIXFY_NATIVE_TOOLCHAIN pair is set,
	// compilation drives clang directly, no CMake/Ninja/NDK.
	// Setting the pair on desktop selects the same path (the
	// sandbox verification route). Without it, Android keeps
	// the Termux-cmake exception below and otherwise fails
	// loudly; desktop is the CMake/NDK path, unchanged.
	if tc, present, err := appNativeToolchain(); err != nil {
		return nil, err
	} else if present {
		return compileCppNativeDirect(projectDir, cfg, tc)
	}
	// Exception: a Termux-like environment (termuxLikeEnv)
	// compiles with Termux clang instead — no NDK, no
	// android.toolchain.cmake, just the Termux toolchain file
	// shipped under apk/ (see findTermuxToolchainFile). The
	// 16 KB ELF alignment check still applies to everything it
	// builds, and desktop behavior is unchanged.
	termuxMode := runtime.GOOS == "android" && termuxLikeEnv()
	if runtime.GOOS == "android" && !termuxMode {
		return nil, fmt.Errorf("native C/C++ compilation is not available here: the bundled on-device compiler is missing (AIXFY_CLANG/AIXFY_NATIVE_TOOLCHAIN unset) — reinstall the app, ship prebuilt .so files via `native.jni_libs` in aixfy.yml, or build this project on desktop")
	}
	cppDir := filepath.Join(projectDir, "cpp")
	cmakeLists := filepath.Join(cppDir, "CMakeLists.txt")
	if _, err := os.Stat(cmakeLists); err != nil {
		if cfg.Native.Compile != nil && *cfg.Native.Compile {
			return nil, fmt.Errorf("native.compile is true but cpp/CMakeLists.txt does not exist — write one (see the NativeCppTest fixture: cmake_minimum_required(VERSION 3.10) + add_library(<name> SHARED <sources...>)), or set native.compile: false")
		}
		// Auto-enabled only when the CMakeLists exists, so this
		// is unreachable in practice; fail loudly anyway rather
		// than silently building nothing.
		return nil, fmt.Errorf("cpp/CMakeLists.txt does not exist — C/C++ compilation is enabled but there is no CMake build script")
	}
	sources, err := findCppSources(projectDir)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("native C/C++ compilation is enabled but cpp/ contains no C/C++ source files (.c/.cpp/.cc/.cxx/.s/.S) — add a source file, or set native.compile: false to build without native code (never a silent success with no native code)")
	}
	targets, err := parseCMakeTargets(cmakeLists)
	if err != nil {
		return nil, err
	}
	// Per-target output properties (OUTPUT_NAME/PREFIX/
	// LIBRARY_OUTPUT_DIRECTORY) decide where the built .so lands;
	// findBuiltNativeLib reads them when locating each target's
	// file below (B2-L5).
	targetProps, err := parseCMakeTargetProps(cmakeLists)
	if err != nil {
		return nil, err
	}
	// An armeabi-only target_abis leaves nothing the NDK can
	// build: NativeCompileABIs filters armeabi out (the NDK
	// removed it in r17), so without this check the loop below
	// runs zero times and the build "succeeds" with no native
	// code at all. Fail here, before any NDK/cmake discovery,
	// naming the cause and the two ways out.
	if len(cfg.NativeCompileABIs()) == 0 {
		return nil, fmt.Errorf("native.target_abis lists only armeabi, which the NDK cannot compile (support was removed in NDK r17) — ship it prebuilt via native.jni_libs, or add a buildable ABI (armeabi-v7a, arm64-v8a, x86_64)")
	}
	// An explicit ndk_path that names no real NDK is a mistake,
	// not a preference: fail naming it, instead of silently
	// building with a different NDK found elsewhere. A leading
	// "~" expands to the user's home directory (like AIXFY_HOME
	// and JAVA_HOME), so `ndk_path: ~/.aixfy/ndk` works.
	ndkPath := paths.ExpandHome(strings.TrimSpace(cfg.Native.NdkPath))
	if ndkPath != "" {
		if _, ok := ndkVersion(ndkPath); !ok {
			return nil, fmt.Errorf("native.ndk_path %q is not a valid NDK directory (no source.properties found there) — fix the path or remove the key so aixfy discovers the NDK itself; %s", cfg.Native.NdkPath, ndkInstallInstructions())
		}
	}
	var ndkDir, version, toolchain string
	if termuxMode {
		// No NDK in Termux mode: the toolchain file IS the
		// toolchain (Termux clang, aarch64). findCMake("") below
		// falls through to cmake on PATH, where Termux installs
		// it. An explicit ndk_path is ignored here — there is
		// no NDK to point at — but the validation above still
		// fails a bogus one loudly, like everywhere else.
		toolchain = findTermuxToolchainFile()
		if toolchain == "" {
			return nil, fmt.Errorf("Termux C/C++ mode needs the Termux toolchain file (%s, shipped under apk/ in the install tree) — reinstall the app or restore apk/ from git; without it there is no compiler to drive", termuxToolchainFileName)
		}
		version = "termux-clang"
	} else {
		ndkDir, version = findNDKWithPath(ndkPath)
		if ndkDir == "" {
			return nil, fmt.Errorf("no Android NDK found — C/C++ compilation needs one, and aixfy does not bundle an NDK; %s", ndkInstallInstructions())
		}
		toolchain = filepath.Join(ndkDir, "build", "cmake", "android.toolchain.cmake")
		if _, err := os.Stat(toolchain); err != nil {
			return nil, fmt.Errorf("NDK at %s has no build/cmake/android.toolchain.cmake — it looks like a pruned copy, not a full NDK; reinstall it; %s", ndkDir, ndkInstallInstructions())
		}
	}
	cmakePath := findCMake(ndkDir)
	if cmakePath == "" {
		return nil, fmt.Errorf("cmake not found (checked the SDK's cmake package next to the NDK and cmake on PATH) — C/C++ compilation needs CMake 3.6 or newer; install it with `sdkmanager \"cmake;3.22.1\"` (or Android Studio's SDK Manager, CMake checkbox), or put a cmake binary on PATH")
	}
	// Generator: Ninja when its binary is found (the SDK's cmake
	// package bundles it), else "Unix Makefiles" on Unix. On
	// Windows without ninja there is no safe default — a Visual
	// Studio generator would try to build Android code with MSVC
	// — so fail loudly instead of guessing. When ninja is found,
	// its path is passed as CMAKE_MAKE_PROGRAM: cmake does not
	// look next to its own binary for ninja, so a ninja that is
	// only there (not on PATH) would otherwise fail configure
	// with "CMAKE_MAKE_PROGRAM is not set".
	ninjaPath := findNinja(cmakePath)
	generator := ""
	if ninjaPath != "" {
		generator = "Ninja"
	} else if runtime.GOOS != "windows" {
		generator = "Unix Makefiles"
	} else {
		return nil, fmt.Errorf("ninja not found (checked next to cmake and on PATH) — the CMake build needs the Ninja generator on Windows; install the SDK's cmake package (`sdkmanager \"cmake;3.22.1\"`, which bundles ninja) or put ninja on PATH")
	}
	platform := cfg.NativePlatform()
	// Compile for the ABIs the NDK can build (see
	// NativeCompileABIs): armeabi is excluded — the NDK cannot
	// build it — and an armeabi .so can only arrive prebuilt via
	// jni_libs (the build warns about that in build.go).
	// Termux mode builds arm64-v8a only: the Termux toolchain
	// file is aarch64, and the phone it runs on is arm64.
	targetABIs := cfg.NativeCompileABIs()
	if termuxMode {
		arm64 := false
		for _, abi := range targetABIs {
			if abi == "arm64-v8a" {
				arm64 = true
			}
		}
		if !arm64 {
			return nil, fmt.Errorf("native.target_abis excludes arm64-v8a, but Termux C/C++ mode builds arm64-v8a only (the Termux toolchain is aarch64) — add arm64-v8a to target_abis, or ship the other ABIs prebuilt via native.jni_libs")
		}
		targetABIs = []string{"arm64-v8a"}
	}
	var out []NativeLib
	for _, abi := range targetABIs {
		buildDir := filepath.Join(projectDir, ".AIXFY", "build", "native", abi)
		if err := os.MkdirAll(buildDir, 0755); err != nil {
			return nil, fmt.Errorf("cannot create the native build directory %s: %v", buildDir, err)
		}
		// -Oz (optimise for size) + -flto (link-time
		// optimisation) on both compile and link steps;
		// -ffunction-sections/-fdata-sections + --gc-sections
		// drop unused functions and data (the biggest size win
		// after -Oz); -fvisibility=hidden keeps non-JNI symbols
		// out of the dynamic symbol table (JNIEXPORT marks the
		// JNI entry points default-visible, so they still
		// export). The 16 KB page-size linker flags are passed
		// explicitly for EVERY ABI, not just old NDKs: NDK r28+
		// aligns 64-bit ABIs by default, but 32-bit ABIs still
		// default to 4 KB — verified live 2026-11-21, an
		// armeabi-v7a .so built with r28c and no flags came out
		// with LOAD p_align 0x1000, which the 16 KB check
		// (checkELFMatchesABI) rightly rejects. The toolchain
		// file supplies the clang cross-compiler, sysroot and
		// JNI headers from the NDK itself. Stripping is NOT done
		// here (no -s / CMAKE_STRIP): the phase-1 staging step
		// runs llvm-strip --strip-all once and records the
		// before/after sizes per .so — a link-time strip would
		// hide those numbers and ship identical bytes.
		configureArgs := []string{
			"-S", cppDir,
			"-B", buildDir,
			"-G", generator,
			"-DCMAKE_TOOLCHAIN_FILE=" + toolchain,
			"-DCMAKE_BUILD_TYPE=Release",
			"-DCMAKE_C_FLAGS_RELEASE=-Oz -flto -ffunction-sections -fdata-sections -fvisibility=hidden -DNDEBUG",
			"-DCMAKE_CXX_FLAGS_RELEASE=-Oz -flto -ffunction-sections -fdata-sections -fvisibility=hidden -DNDEBUG",
			"-DCMAKE_SHARED_LINKER_FLAGS=-flto -Wl,--gc-sections -Wl,-z,max-page-size=16384 -Wl,-z,common-page-size=16384",
		}
		if termuxMode {
			// ANDROID_ABI / ANDROID_PLATFORM / ANDROID_STL are
			// NDK-toolchain variables — the Termux toolchain
			// file does not read them. It needs the prefix
			// instead (from $PREFIX in Termux, or
			// $TERMUX_PREFIX): pass it when known, else the
			// toolchain file fails loudly naming it.
			if prefix := termuxPrefix(); prefix != "" {
				configureArgs = append(configureArgs, "-DTERMUX_PREFIX="+prefix)
			}
		} else {
			configureArgs = append(configureArgs,
				"-DANDROID_ABI="+abi,
				fmt.Sprintf("-DANDROID_PLATFORM=android-%d", platform),
				"-DANDROID_STL=c++_static",
			)
		}
		if ninjaPath != "" {
			configureArgs = append(configureArgs, "-DCMAKE_MAKE_PROGRAM="+ninjaPath)
		}
		// Reconfigure only when the configure inputs changed:
		// cmake does NOT re-run when -D arguments change, so a
		// stale cache would silently keep the old ABI/platform/
		// flags. A stamp file records the exact configure
		// command; a mismatch wipes the build dir and
		// reconfigures. Otherwise cmake/ninja rebuild
		// incrementally (a no-change build is a ~0.3s no-op per
		// ABI, and only changed sources recompile).
		stamp := filepath.Join(buildDir, ".aixfy-configure-args")
		// The stamp records the NDK version as well as its path:
		// an NDK replaced in place (unzipped over the old one, or
		// behind a symlinked dir) keeps the same path, so a
		// path-only stamp matched and ninja shipped .so files
		// built with the old NDK — the build fingerprint does
		// record the version, but a fingerprint-mismatched rebuild
		// only cleans the staging dir, never this build dir.
		stampContent := strings.Join(configureArgs, "\n") + "\ncmake=" + cmakePath + "\nndk=" + ndkDir + "\nndkVersion=" + version + "\n"
		needConfigure := true
		if old, err := os.ReadFile(stamp); err == nil && string(old) == stampContent {
			needConfigure = false
		}
		if needConfigure {
			if err := os.RemoveAll(buildDir); err != nil {
				return nil, fmt.Errorf("cannot clear the native build directory %s: %v", buildDir, err)
			}
			if err := os.MkdirAll(buildDir, 0755); err != nil {
				return nil, fmt.Errorf("cannot create the native build directory %s: %v", buildDir, err)
			}
			if out, err := runCMake(cmakePath, configureArgs, projectDir); err != nil {
				return nil, fmt.Errorf("CMake configure failed for ABI %s (NDK %s, cmake %s): %v\n%s", abi, version, cmakePath, err, cmakeOutputTail(out))
			}
			if err := os.WriteFile(stamp, []byte(stampContent), 0644); err != nil {
				return nil, fmt.Errorf("cannot write the native build stamp %s: %v", stamp, err)
			}
		}
		buildArgs := []string{"--build", buildDir, "--parallel"}
		if out, err := runCMake(cmakePath, buildArgs, projectDir); err != nil {
			return nil, fmt.Errorf("C/C++ build failed for ABI %s (NDK %s, cmake %s): %v\n%s", abi, version, cmakePath, err, cmakeOutputTail(out))
		}
		for _, target := range targets {
			// The .so is located, not assumed at the build-dir
			// root (B2-L5): OUTPUT_NAME/PREFIX rename it,
			// LIBRARY_OUTPUT_DIRECTORY moves it, and
			// add_subdirectory() builds put it in a subdir.
			name, soPath, err := findBuiltNativeLib(buildDir, target, targetProps[target])
			if err != nil {
				return nil, fmt.Errorf("CMake built ABI %s but %v; a failed native compile fails the whole build, never a silent success", abi, err)
			}
			info, err := os.Stat(soPath)
			if err != nil {
				return nil, fmt.Errorf("CMake built ABI %s but the located library %s (target %q) vanished: %v", abi, name, target, err)
			}
			if err := checkELFMatchesABI(soPath, abi); err != nil {
				return nil, fmt.Errorf("compiled native library %s (%s): %v", name, abi, err)
			}
			out = append(out, NativeLib{
				Entry:        "cpp/" + abi + "/" + name,
				ABI:          abi,
				Name:         name,
				AbsPath:      soPath,
				Size:         info.Size(),
				StrippedSize: info.Size(),
			})
		}
	}
	return out, nil
}

// runCMakeTimeout caps a single cmake invocation (30 minutes, the
// same cap every ProcessRunner spawn gets). A variable, not a
// constant, so tests can shorten it.
var runCMakeTimeout = 30 * time.Minute

// runCMake runs cmake with the given arguments (no shell, so no
// quoting or separator rules differ between OSes) and returns the
// combined output. The working directory is the project dir so
// relative paths in the output read sensibly.
//
// R2-N1: this used to be one call to cmd.CombinedOutput() under a
// context deadline — the same unbounded-drain shape D-P2-5/NEW-17
// fixed in ProcessRunner: CombinedOutput drains the pipes in
// goroutines and Wait does not return until that drain finishes,
// so a grandchild holding a pipe open kept the call blocked past
// the 30-minute cap (the deadline killed cmake, but nobody reaped
// the drain). It goes through ProcessRunner's capture form now,
// whose drain is bounded by the same budget and which closes the
// pipe on expiry. The JVM-only argv/env tweaks in ProcessRunner
// are no-ops for cmake (non-JVM exe), and on Android this path
// runs only in Termux mode (compileCppNative rejects every other
// Android build first).
func runCMake(cmakePath string, args []string, projectDir string) (string, error) {
	pr := &utils.ProcessRunner{Timeout: runCMakeTimeout, Dir: projectDir}
	return pr.RunOutput(cmakePath, args, nil)
}

// cmakeOutputTail keeps the last 40 lines of a cmake run's
// output for the error message — the whole log can be thousands
// of lines, but the error is at the end. The full log is not
// saved anywhere: cmake's own build dir keeps CMakeOutput.log /
// CMakeError.log for a deeper look.
func cmakeOutputTail(out string) string {
	// Same rule as failureTail: no stack-trace frames in the
	// error outside -v/--verbose (clang/lld print none, but a
	// JVM helper in the chain can).
	if !verboseFlag {
		out, _ = utils.StripStackTraceLines(out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return strings.Join(lines, "\n")
}
