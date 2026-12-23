package commands

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"aixfy/pkg/config"
	"aixfy/pkg/utils"
)

// On-device C/C++ compilation: direct clang, no CMake.
//
// Desktop drives CMake + the NDK toolchain file
// (compileCppNative). On the phone there is no NDK, no CMake
// and no Ninja, and Android 10+ refuses to exec anything from
// the app's files dir — so the app bundles an arm64 clang/lld/
// llvm-strip as APK native libraries (exec'd from
// nativeLibraryDir, the aapt2 seam) plus a trimmed NDK sysroot
// and the compiler's shared-library closure in toolchain.zip
// (see the native-toolchain README under apk/ and
// scripts/fetch-native-toolchain.sh). TermuxSetup.env() points
// AIXFY_CLANG / AIXFY_LLD / AIXFY_LLVM_STRIP at the native
// libraries and AIXFY_NATIVE_TOOLCHAIN at the extracted tree.
//
// This file is the compile path that uses them: it parses the
// documented CMakeLists subset below, compiles each source
// with clang directly, and links with ld.lld itself. Driving
// lld directly (instead of letting clang spawn it) is load-
// bearing: the linker ships renamed (libaixfy_lld.so) and a
// renamed lld refuses to guess its flavor from argv[0], so Go
// sets argv[0]="ld.lld" and passes -flavor gnu — clang's own
// spawn could do neither. The same argv[0] trick gives clang
// its clang/clang++ driver modes and llvm-strip its name.
//
// Flags match the desktop CMake path exactly: -Oz -flto,
// -ffunction-sections/-fdata-sections + --gc-sections,
// -fvisibility=hidden, -DNDEBUG, c++_static, and the 16 KB
// page-size linker flags for every ABI. The built .so feeds
// the same phase-1 staging path (strip, size breakdown, ELF
// check) — one code path after compilation, not two.
//
// The supported CMakeLists subset (anything else fails loudly
// naming the construct, never a silent mis-build):
//   cmake_minimum_required, project, set/unset, option,
//   message, if/elseif/else/endif over ANDROID, NOT, DEFINED,
//   STREQUAL, EQUAL and plain variable truthiness,
//   add_library(SHARED|MODULE|STATIC|OBJECT), target_sources,
//   target_include_directories, target_compile_definitions,
//   target_compile_options, target_link_libraries,
//   target_link_options, include_directories, add_definitions,
//   add_compile_options, link_directories, find_library,
//   file(GLOB/GLOB_RECURSE), set_target_properties
//   (OUTPUT_NAME/PREFIX), CMAKE_CXX_STANDARD / CMAKE_C_STANDARD,
//   CMAKE_C_FLAGS / CMAKE_CXX_FLAGS / CMAKE_SHARED_LINKER_FLAGS.
// A STATIC/OBJECT target linked into a SHARED target compiles
// its sources into that library. Generator expressions,
// add_subdirectory, find_package, FetchContent, custom
// commands and functions/macros are rejected loudly: build
// such a project on desktop, where full CMake runs.
//
// Setting AIXFY_CLANG + AIXFY_NATIVE_TOOLCHAIN on desktop also
// selects this path — that is how the sandbox verifies it with
// a host clang against the packaged sysroot. Desktop without
// those variables is byte-for-byte the CMake path as before.

// nativeToolchain is the bundled on-device compiler set.
type nativeToolchain struct {
	clang string // AIXFY_CLANG (nativeLibraryDir/libaixfy_clang.so)
	lld   string // AIXFY_LLD
	strip string // AIXFY_LLVM_STRIP (may be "")
	root  string // AIXFY_NATIVE_TOOLCHAIN (extracted toolchain.zip)
}

// appNativeToolchain resolves the bundled toolchain from the
// environment the app shell sets. present is false when neither
// variable is set (desktop, plain Termux). A half-set pair is
// an error, never a silent fall-through to a path that cannot
// work on the phone.
func appNativeToolchain() (tc nativeToolchain, present bool, err error) {
	tc.clang = strings.TrimSpace(os.Getenv("AIXFY_CLANG"))
	tc.lld = strings.TrimSpace(os.Getenv("AIXFY_LLD"))
	tc.strip = strings.TrimSpace(os.Getenv("AIXFY_LLVM_STRIP"))
	tc.root = strings.TrimSpace(os.Getenv("AIXFY_NATIVE_TOOLCHAIN"))
	if tc.clang == "" && tc.root == "" {
		return tc, false, nil
	}
	if tc.clang == "" || tc.root == "" {
		return tc, false, fmt.Errorf("the bundled native toolchain is half-configured (AIXFY_CLANG=%q, AIXFY_NATIVE_TOOLCHAIN=%q) — both must be set, as the app shell sets them; reinstall the app or unset both", tc.clang, tc.root)
	}
	if tc.lld == "" {
		return tc, false, fmt.Errorf("the bundled native toolchain has no linker (AIXFY_LLD is unset) — reinstall the app")
	}
	for _, p := range []string{tc.clang, tc.lld} {
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			return tc, false, fmt.Errorf("the bundled native compiler %s is missing — reinstall the app", p)
		}
	}
	for _, rel := range []string{"lib", "resource/include", "sysroot/usr/include/jni.h"} {
		if _, err := os.Stat(filepath.Join(tc.root, filepath.FromSlash(rel))); err != nil {
			return tc, false, fmt.Errorf("the bundled native toolchain at %s is incomplete (no %s) — reinstall the app so setup re-extracts it", tc.root, rel)
		}
	}
	return tc, true, nil
}

// env is the extra environment for compiler children: the
// closure dir first on LD_LIBRARY_PATH so the native-library
// clang/lld/strip load libLLVM/libclang-cpp from the extracted
// tree (the aapt2-libs pattern), keeping whatever the app set.
func (tc nativeToolchain) env() []string {
	lib := filepath.Join(tc.root, "lib")
	if old := os.Getenv("LD_LIBRARY_PATH"); old != "" {
		return []string{"LD_LIBRARY_PATH=" + lib + string(os.PathListSeparator) + old}
	}
	return []string{"LD_LIBRARY_PATH=" + lib}
}

// fingerprintID identifies the bundled toolchain for the build
// fingerprint: the setup marker when the app extracted the
// tree (it holds the toolchain.zip content identity), else the
// clang binary's size+mtime (desktop simulation). A toolchain
// update must rebuild native code exactly like an NDK update.
func (tc nativeToolchain) fingerprintID() string {
	if data, err := os.ReadFile(filepath.Join(tc.root, ".native-toolchain-version")); err == nil {
		if s := strings.TrimSpace(string(data)); s != "" {
			return "bundled-native-toolchain:" + s
		}
	}
	if fi, err := os.Stat(tc.clang); err == nil {
		return fmt.Sprintf("bundled-native-toolchain:clang-%d-%d", fi.Size(), fi.ModTime().Unix())
	}
	return "bundled-native-toolchain"
}

// directABITarget maps an ABI to its clang target triple, the
// sysroot library directory, the compiler-rt builtins archive
// name, the lld emulation, and extra per-ABI compile flags
// (the NDK toolchain file's defaults).
type directABITarget struct {
	triple     string // without the API level suffix
	sysrootLib string
	builtins   string
	emulation  string
	extra      []string
}

func directTargetForABI(abi string) (directABITarget, bool) {
	switch abi {
	case "arm64-v8a":
		return directABITarget{
			triple: "aarch64-linux-android", sysrootLib: "aarch64-linux-android",
			builtins: "libclang_rt.builtins-aarch64-android.a", emulation: "aarch64linux",
		}, true
	case "armeabi-v7a":
		return directABITarget{
			triple: "armv7a-linux-androideabi", sysrootLib: "arm-linux-androideabi",
			builtins: "libclang_rt.builtins-arm-android.a", emulation: "armelf_linux_eabi",
			extra: []string{"-march=armv7-a", "-mthumb", "-mfpu=vfpv3-d16", "-mfloat-abi=softfp"},
		}, true
	case "x86_64":
		return directABITarget{
			triple: "x86_64-linux-android", sysrootLib: "x86_64-linux-android",
			builtins: "libclang_rt.builtins-x86_64-android.a", emulation: "elf_x86_64",
		}, true
	}
	return directABITarget{}, false
}

// --- CMakeLists subset parser ---

type cmakeTarget struct {
	name        string
	kind        string // SHARED, MODULE, STATIC, OBJECT
	sources     []string
	includes    []string
	defines     []string
	options     []string
	linkLibs    []string
	linkOptions []string
}

type cmakeProject struct {
	targets []*cmakeTarget // in declaration order
	byName  map[string]*cmakeTarget
	vars    map[string]string
}

var cmakeCommandRe = regexp.MustCompile(`(?s)([A-Za-z_][A-Za-z0-9_]*)\s*\(`)

// splitCMakeCommands tokenises a comment-stripped CMakeLists
// into (name, rawArgs) pairs, balancing parentheses and
// honouring double quotes. Text between commands must be
// whitespace only — anything else is a parse error, loudly.
func splitCMakeCommands(text string) ([][2]string, error) {
	var out [][2]string
	rest := text
	for {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return out, nil
		}
		loc := cmakeCommandRe.FindStringSubmatchIndex(rest)
		if loc == nil || loc[0] != 0 {
			line := rest
			if i := strings.IndexByte(line, '\n'); i >= 0 {
				line = line[:i]
			}
			return nil, fmt.Errorf("cpp/CMakeLists.txt: cannot parse %q — the on-device compiler supports a documented CMake subset; build this project on desktop for full CMake", strings.TrimSpace(line))
		}
		name := rest[loc[2]:loc[3]]
		i := loc[1] // just past '('
		depth := 1
		inQuote := false
		start := i
		for i < len(rest) && depth > 0 {
			switch rest[i] {
			case '"':
				inQuote = !inQuote
			case '(':
				if !inQuote {
					depth++
				}
			case ')':
				if !inQuote {
					depth--
				}
			}
			i++
		}
		if depth != 0 {
			return nil, fmt.Errorf("cpp/CMakeLists.txt: unbalanced parentheses in %s(...) — fix the CMakeLists.txt", name)
		}
		out = append(out, [2]string{strings.ToLower(name), rest[start : i-1]})
		rest = rest[i:]
	}
}

// splitCMakeArgs splits a command's raw argument text into
// tokens: whitespace-separated, double-quoted strings kept
// whole (quotes dropped), ; lists split like CMake does.
func splitCMakeArgs(raw string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c == '"':
			inQuote = !inQuote
		case !inQuote && (c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == ';'):
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// expandCMakeVars expands ${VAR} references. The directory
// variables name the project's cpp/ dir (the CMake source dir
// aixfy drives); ANDROID_ABI is per-ABI and expanded later, so
// it survives as a placeholder the caller substitutes. An
// unknown variable fails loudly instead of expanding to "" the
// way CMake would — a silent empty path mis-builds.
func (p *cmakeProject) expandCMakeVars(s, cppDir string) (string, error) {
	var unknown string
	out := cmakeVarRe.ReplaceAllStringFunc(s, func(ref string) string {
		v := cmakeVarRe.FindStringSubmatch(ref)[1]
		switch v {
		case "CMAKE_CURRENT_SOURCE_DIR", "CMAKE_SOURCE_DIR",
			"PROJECT_SOURCE_DIR", "CMAKE_CURRENT_LIST_DIR":
			return cppDir
		case "ANDROID_ABI", "CMAKE_ANDROID_ARCH_ABI":
			return "\x00ABI\x00"
		}
		if val, ok := p.vars[v]; ok {
			return val
		}
		unknown = v
		return ref
	})
	if unknown != "" {
		return "", fmt.Errorf("cpp/CMakeLists.txt: unknown CMake variable ${%s} — the on-device compiler only knows variables set with set()/project()/find_library() in this file; build on desktop for full CMake", unknown)
	}
	if strings.Contains(out, "$<") {
		return "", fmt.Errorf("cpp/CMakeLists.txt: generator expressions ($<...>) are not supported by the on-device compiler — build this project on desktop for full CMake")
	}
	return out, nil
}

// resolveCMakeDir makes a CMake path absolute the way CMake
// does: relative paths are relative to the CMakeLists.txt
// directory (the project's cpp/), never to the process cwd.
// Sources were always resolved this way; include and link
// directories were stored raw, so a project declaring
// target_include_directories(x PRIVATE soundtouch/include)
// compiled on desktop but failed on-device with the header
// "not found" (the -I path resolved against the project root).
func resolveCMakeDir(cppDir, v string) string {
	if v == "" || filepath.IsAbs(v) {
		return v
	}
	return filepath.Join(cppDir, v)
}

// resolveCMakeOptions rewrites relative -I<dir> compile
// options against cpp/, same rule as resolveCMakeDir.
func resolveCMakeOptions(cppDir string, opts []string) []string {
	out := make([]string, len(opts))
	for i, o := range opts {
		if strings.HasPrefix(o, "-I") && len(o) > 2 {
			o = "-I" + resolveCMakeDir(cppDir, o[2:])
		}
		out[i] = o
	}
	return out
}

func (p *cmakeProject) expandAll(args []string, cppDir string) ([]string, error) {
	out := make([]string, 0, len(args))
	for _, a := range args {
		e, err := p.expandCMakeVars(a, cppDir)
		if err != nil {
			return nil, err
		}
		// A variable holding a ;-list expands to several args.
		out = append(out, strings.Split(e, ";")...)
	}
	return out, nil
}

// cmakeCondition evaluates the supported if() conditions
// against the on-device reality: ANDROID is true, the build
// type is Release, the STL is c++_static. Anything it cannot
// decide is a loud error, never a guess.
func (p *cmakeProject) cmakeCondition(args []string) (bool, error) {
	if len(args) == 0 {
		return false, fmt.Errorf("cpp/CMakeLists.txt: if() with no condition")
	}
	if strings.EqualFold(args[0], "NOT") {
		v, err := p.cmakeCondition(args[1:])
		return !v, err
	}
	if strings.EqualFold(args[0], "DEFINED") && len(args) == 2 {
		_, ok := p.vars[args[1]]
		return ok || args[1] == "ANDROID", nil
	}
	if len(args) == 3 && (strings.EqualFold(args[1], "STREQUAL") || args[1] == "EQUAL") {
		left := args[0]
		if v, ok := p.vars[left]; ok {
			left = v
		}
		return left == args[2], nil
	}
	if len(args) == 1 {
		switch strings.ToUpper(args[0]) {
		case "ANDROID", "TRUE", "ON", "YES", "1":
			return true, nil
		case "FALSE", "OFF", "NO", "0", "NOTFOUND":
			return false, nil
		}
		if v, ok := p.vars[args[0]]; ok {
			switch strings.ToUpper(v) {
			case "", "FALSE", "OFF", "NO", "0", "NOTFOUND":
				return false, nil
			}
			return true, nil
		}
		return false, fmt.Errorf("cpp/CMakeLists.txt: if(%s) cannot be decided by the on-device compiler — build this project on desktop for full CMake", args[0])
	}
	return false, fmt.Errorf("cpp/CMakeLists.txt: if(%s) is outside the on-device compiler's CMake subset — build this project on desktop for full CMake", strings.Join(args, " "))
}

// parseCMakeSubset parses cpp/CMakeLists.txt into targets for
// the direct compile path. See the file header for the subset.
func parseCMakeSubset(projectDir, cmakeListsPath string) (*cmakeProject, error) {
	stripped, err := readStrippedCMakeLists(cmakeListsPath)
	if err != nil {
		return nil, err
	}
	commands, err := splitCMakeCommands(stripped)
	if err != nil {
		return nil, err
	}
	cppDir := filepath.Join(projectDir, "cpp")
	p := &cmakeProject{byName: map[string]*cmakeTarget{}, vars: map[string]string{
		"CMAKE_BUILD_TYPE": "Release",
		"ANDROID_STL":      "c++_static",
		"ANDROID":          "TRUE",
	}}
	var globalIncludes, globalDefines, globalOptions []string
	// if() stack: each frame says whether the current branch
	// runs and whether any branch already ran (for elseif/else).
	type ifFrame struct{ active, taken bool }
	var stack []ifFrame
	active := func() bool {
		for _, f := range stack {
			if !f.active {
				return false
			}
		}
		return true
	}
	target := func(name string) (*cmakeTarget, error) {
		t, ok := p.byName[name]
		if !ok {
			return nil, fmt.Errorf("cpp/CMakeLists.txt: target %q is not defined by add_library in this file — the on-device compiler supports one CMakeLists.txt; build on desktop for full CMake", name)
		}
		return t, nil
	}
	for _, cmd := range commands {
		name, raw := cmd[0], cmd[1]
		args := splitCMakeArgs(raw)
		switch name {
		case "if":
			v := false
			if active() {
				var err error
				if v, err = p.cmakeCondition(args); err != nil {
					return nil, err
				}
			}
			stack = append(stack, ifFrame{active: v, taken: v})
			continue
		case "elseif":
			if len(stack) == 0 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: elseif() without if()")
			}
			f := &stack[len(stack)-1]
			if f.taken {
				f.active = false
			} else {
				v, err := p.cmakeCondition(args)
				if err != nil {
					return nil, err
				}
				f.active, f.taken = v, v
			}
			continue
		case "else":
			if len(stack) == 0 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: else() without if()")
			}
			f := &stack[len(stack)-1]
			f.active = !f.taken
			f.taken = true
			continue
		case "endif":
			if len(stack) == 0 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: endif() without if()")
			}
			stack = stack[:len(stack)-1]
			continue
		}
		if !active() {
			continue
		}
		switch name {
		case "cmake_minimum_required", "message", "option":
			// No build effect on-device.
		case "project":
			if len(args) > 0 {
				p.vars["PROJECT_NAME"] = args[0]
			}
		case "set":
			if len(args) < 1 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: set() with no variable")
			}
			vals, err := p.expandAll(args[1:], cppDir)
			if err != nil {
				return nil, err
			}
			// Drop CACHE/FORCE tails: set(VAR value CACHE STRING "...").
			for i, v := range vals {
				if v == "CACHE" || v == "PARENT_SCOPE" {
					vals = vals[:i]
					break
				}
			}
			p.vars[args[0]] = strings.Join(vals, ";")
		case "unset":
			if len(args) > 0 {
				delete(p.vars, args[0])
			}
		case "find_library":
			// find_library(VAR name [paths...]): a system library
			// by name; the sysroot stub resolves it at link time.
			if len(args) < 2 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: find_library() needs a variable and a library name")
			}
			p.vars[args[0]] = args[1]
		case "file":
			if len(args) < 3 || !(strings.EqualFold(args[0], "GLOB") || strings.EqualFold(args[0], "GLOB_RECURSE")) {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: file(%s ...) is outside the on-device compiler's CMake subset (only GLOB/GLOB_RECURSE) — build on desktop for full CMake", strings.Join(args, " "))
			}
			patterns, err := p.expandAll(args[2:], cppDir)
			if err != nil {
				return nil, err
			}
			var matched []string
			for _, pat := range patterns {
				if !filepath.IsAbs(pat) {
					pat = filepath.Join(cppDir, pat)
				}
				if strings.EqualFold(args[0], "GLOB_RECURSE") {
					dir := pat
					for strings.ContainsAny(dir, "*?[") {
						dir = filepath.Dir(dir)
					}
					base := filepath.Base(pat)
					_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
						if err == nil && !d.IsDir() {
							if ok, _ := filepath.Match(base, d.Name()); ok {
								matched = append(matched, path)
							}
						}
						return nil
					})
				} else {
					m, _ := filepath.Glob(pat)
					matched = append(matched, m...)
				}
			}
			sort.Strings(matched)
			p.vars[args[1]] = strings.Join(matched, ";")
		case "add_library":
			if len(args) < 2 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: add_library() needs a name and a kind")
			}
			expanded, err := p.expandAll(args, cppDir)
			if err != nil {
				return nil, err
			}
			tname, kind := expanded[0], strings.ToUpper(expanded[1])
			if kind == "IMPORTED" || (len(expanded) > 2 && strings.EqualFold(expanded[2], "IMPORTED")) {
				// A prebuilt import: link it by its IMPORTED_LOCATION
				// if set later; record as a link-only target.
				t := &cmakeTarget{name: tname, kind: "IMPORTED"}
				p.targets = append(p.targets, t)
				p.byName[tname] = t
				continue
			}
			if kind != "SHARED" && kind != "MODULE" && kind != "STATIC" && kind != "OBJECT" {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: add_library(%s %s ...) — the on-device compiler builds SHARED/MODULE/STATIC/OBJECT libraries; build on desktop for full CMake", tname, expanded[1])
			}
			t := &cmakeTarget{name: tname, kind: kind}
			for _, s := range expanded[2:] {
				if s == "EXCLUDE_FROM_ALL" {
					continue
				}
				t.sources = append(t.sources, s)
			}
			t.includes = append(t.includes, globalIncludes...)
			t.defines = append(t.defines, globalDefines...)
			t.options = append(t.options, globalOptions...)
			p.targets = append(p.targets, t)
			p.byName[tname] = t
		case "target_sources", "target_include_directories",
			"target_compile_definitions", "target_compile_options",
			"target_link_libraries", "target_link_options":
			if len(args) < 1 {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: %s() with no target", name)
			}
			expanded, err := p.expandAll(args, cppDir)
			if err != nil {
				return nil, err
			}
			t, err := target(expanded[0])
			if err != nil {
				return nil, err
			}
			rest := expanded[1:]
			// Drop visibility keywords (and LINK_PUBLIC etc.).
			var vals []string
			for _, v := range rest {
				switch strings.ToUpper(v) {
				case "PRIVATE", "PUBLIC", "INTERFACE", "LINK_PRIVATE", "LINK_PUBLIC":
					continue
				}
				vals = append(vals, v)
			}
			switch name {
			case "target_sources":
				t.sources = append(t.sources, vals...)
			case "target_include_directories":
				for _, v := range vals {
					if strings.EqualFold(v, "SYSTEM") {
						continue
					}
					t.includes = append(t.includes, resolveCMakeDir(cppDir, v))
				}
			case "target_compile_definitions":
				t.defines = append(t.defines, vals...)
			case "target_compile_options":
				t.options = append(t.options, resolveCMakeOptions(cppDir, vals)...)
			case "target_link_libraries":
				t.linkLibs = append(t.linkLibs, vals...)
			case "target_link_options":
				t.linkOptions = append(t.linkOptions, vals...)
			}
		case "include_directories", "add_definitions", "add_compile_options", "link_directories":
			expanded, err := p.expandAll(args, cppDir)
			if err != nil {
				return nil, err
			}
			switch name {
			case "include_directories":
				var dirs []string
				for _, v := range expanded {
					switch strings.ToUpper(v) {
					case "SYSTEM", "BEFORE", "AFTER":
						continue
					}
					dirs = append(dirs, resolveCMakeDir(cppDir, v))
				}
				globalIncludes = append(globalIncludes, dirs...)
				for _, t := range p.targets {
					t.includes = append(t.includes, dirs...)
				}
			case "add_definitions":
				globalDefines = append(globalDefines, expanded...)
				for _, t := range p.targets {
					t.defines = append(t.defines, expanded...)
				}
			case "add_compile_options":
				opts := resolveCMakeOptions(cppDir, expanded)
				globalOptions = append(globalOptions, opts...)
				for _, t := range p.targets {
					t.options = append(t.options, opts...)
				}
			case "link_directories":
				for _, t := range p.targets {
					for _, d := range expanded {
						t.linkOptions = append(t.linkOptions, "-L"+resolveCMakeDir(cppDir, d))
					}
				}
			}
		case "set_target_properties":
			// OUTPUT_NAME/PREFIX are read by parseCMakeTargetProps;
			// IMPORTED_LOCATION names a prebuilt file to link.
			expanded, err := p.expandAll(args, cppDir)
			if err != nil {
				return nil, err
			}
			if len(expanded) >= 4 {
				if t, ok := p.byName[expanded[0]]; ok && t.kind == "IMPORTED" {
					for i := 2; i+1 < len(expanded); i += 2 {
						if strings.EqualFold(expanded[i], "IMPORTED_LOCATION") {
							t.linkLibs = append(t.linkLibs, expanded[i+1])
						}
					}
				}
			}
		default:
			return nil, fmt.Errorf("cpp/CMakeLists.txt: %s() is outside the on-device compiler's CMake subset — build this project on desktop for full CMake (supported: add_library, target_* , set, find_library, file(GLOB), if(ANDROID) and friends; see the native-toolchain README)", name)
		}
	}
	if len(stack) != 0 {
		return nil, fmt.Errorf("cpp/CMakeLists.txt: if() without endif()")
	}
	shared := 0
	for _, t := range p.targets {
		if t.kind == "SHARED" || t.kind == "MODULE" {
			shared++
		}
	}
	if shared == 0 {
		return nil, fmt.Errorf("cpp/CMakeLists.txt has no add_library(<name> SHARED ...) target — a CMakeLists.txt that builds no shared library cannot produce a .so to ship; add one, e.g. add_library(native-lib SHARED native-lib.cpp)")
	}
	return p, nil
}

// --- direct compile ---

type directCompileJob struct {
	abi      string
	target   *cmakeTarget
	source   string // absolute
	object   string
	args     []string
	argv0    string
	needsRun bool
	stamp    string
}

// directCompileFlags builds the clang compile line for one
// source, matching the desktop CMake flags.
func directCompileFlags(tc nativeToolchain, tgt directABITarget, platform int, t *cmakeTarget, proj *cmakeProject, source, object, depfile string) []string {
	sysroot := filepath.Join(tc.root, "sysroot")
	args := []string{
		"-target", fmt.Sprintf("%s%d", tgt.triple, platform),
		"--sysroot=" + sysroot,
		"-resource-dir=" + filepath.Join(tc.root, "resource"),
		"-Oz", "-flto", "-ffunction-sections", "-fdata-sections",
		"-fvisibility=hidden", "-DNDEBUG", "-fPIC",
	}
	args = append(args, tgt.extra...)
	if isCppSource(source) {
		args = append(args, "-nostdlib++",
			"-I"+filepath.Join(sysroot, "usr", "include", "c++", "v1"),
			"-I"+filepath.Join(sysroot, "usr", "include", tgt.sysrootLib))
		if std := proj.vars["CMAKE_CXX_STANDARD"]; std != "" {
			args = append(args, "-std=gnu++"+std)
		}
	} else if std := proj.vars["CMAKE_C_STANDARD"]; std != "" {
		args = append(args, "-std=gnu"+std)
	}
	if flags := proj.vars["CMAKE_C_FLAGS"]; flags != "" && !isCppSource(source) {
		args = append(args, strings.Fields(flags)...)
	}
	if flags := proj.vars["CMAKE_CXX_FLAGS"]; flags != "" && isCppSource(source) {
		args = append(args, strings.Fields(flags)...)
	}
	for _, inc := range t.includes {
		args = append(args, "-I"+strings.ReplaceAll(inc, "\x00ABI\x00", ""))
	}
	for _, def := range t.defines {
		if strings.HasPrefix(def, "-D") {
			args = append(args, def)
		} else {
			args = append(args, "-D"+def)
		}
	}
	args = append(args, t.options...)
	args = append(args, "-MMD", "-MF", depfile, "-c", source, "-o", object)
	return args
}

func isCppSource(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cpp", ".cc", ".cxx", ".c++", ".cp":
		return true
	}
	return false
}

// directLinkArgs builds the ld.lld line for one shared target,
// mirroring what the NDK clang driver passes lld on desktop
// (crtbegin/crtend, builtins twice around -lc, hash style,
// build-id), plus the size flags and c++_static.
func directLinkArgs(tc nativeToolchain, tgt directABITarget, abi string, platform int, t *cmakeTarget, proj *cmakeProject, objects []string, outPath, soname string, extraLibs []string) []string {
	sysroot := filepath.Join(tc.root, "sysroot")
	libDir := filepath.Join(sysroot, "usr", "lib", tgt.sysrootLib)
	apiDir := filepath.Join(libDir, strconv.Itoa(platform))
	args := []string{
		"-flavor", "gnu",
		"--sysroot=" + sysroot,
		"-z", "now", "-z", "relro",
		"-z", "max-page-size=16384", "-z", "common-page-size=16384",
		"--no-rosegment", "--hash-style=both", "--build-id",
		"--eh-frame-hdr", "--gc-sections",
		"-m", tgt.emulation,
		"-shared", "-soname", soname,
		"-o", outPath,
		filepath.Join(apiDir, "crtbegin_so.o"),
		"-L" + apiDir, "-L" + libDir,
	}
	if abi == "arm64-v8a" {
		args = append(args, "--fix-cortex-a53-843419")
	}
	if abi == "armeabi-v7a" {
		args = append(args, "-X") // --discard-locals, as the driver passes
	}
	args = append(args, objects...)
	for _, opt := range t.linkOptions {
		args = append(args, strings.ReplaceAll(opt, "\x00ABI\x00", abi))
	}
	if flags := proj.vars["CMAKE_SHARED_LINKER_FLAGS"]; flags != "" {
		args = append(args, strings.Fields(flags)...)
	}
	args = append(args, extraLibs...)
	builtins := filepath.Join(tc.root, "resource", "lib", "linux", tgt.builtins)
	args = append(args,
		filepath.Join(libDir, "libc++_static.a"),
		filepath.Join(libDir, "libc++abi.a"),
		"-lm", builtins, "-ldl", "-lc", builtins, "-ldl",
		filepath.Join(apiDir, "crtend_so.o"),
	)
	return args
}

// resolveDirectLinkLibs turns target_link_libraries entries
// into lld arguments, merging STATIC/OBJECT targets' objects
// (returned separately) and rejecting what cannot link
// on-device, loudly.
func resolveDirectLinkLibs(projectDir string, proj *cmakeProject, t *cmakeTarget, abi string, objectsByTarget map[string][]string) (libs []string, mergedObjects []string, err error) {
	for _, lib := range t.linkLibs {
		lib = strings.ReplaceAll(lib, "\x00ABI\x00", abi)
		if dep, ok := proj.byName[lib]; ok {
			switch dep.kind {
			case "STATIC", "OBJECT":
				mergedObjects = append(mergedObjects, objectsByTarget[dep.name]...)
				// The dependency's own link libs come along.
				sub, subMerged, err := resolveDirectLinkLibs(projectDir, proj, dep, abi, objectsByTarget)
				if err != nil {
					return nil, nil, err
				}
				libs = append(libs, sub...)
				mergedObjects = append(mergedObjects, subMerged...)
				continue
			case "IMPORTED":
				if len(dep.linkLibs) == 0 {
					return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: imported target %q has no IMPORTED_LOCATION — the on-device compiler cannot link it; build on desktop for full CMake", lib)
				}
				for _, loc := range dep.linkLibs {
					loc = strings.ReplaceAll(loc, "\x00ABI\x00", abi)
					if !filepath.IsAbs(loc) {
						loc = filepath.Join(projectDir, "cpp", loc)
					}
					if _, err := os.Stat(loc); err != nil {
						return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: imported library %s does not exist for ABI %s", loc, abi)
					}
					libs = append(libs, loc)
				}
				continue
			default:
				return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: target %q links the shared target %q — the on-device compiler cannot ship a second .so dependency; build on desktop for full CMake", t.name, lib)
			}
		}
		switch {
		case lib == "c++_shared" || lib == "c++" || lib == "stdc++":
			return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: linking %q is not supported on-device — aixfy links c++_static (like desktop); remove it from target_link_libraries", lib)
		case strings.Contains(lib, "::"):
			return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: linking %q (a namespaced imported target) is outside the on-device compiler's CMake subset — build on desktop for full CMake", lib)
		case strings.HasPrefix(lib, "-"):
			libs = append(libs, lib)
		case strings.HasSuffix(lib, ".so") || strings.HasSuffix(lib, ".a"):
			p := lib
			if !filepath.IsAbs(p) {
				p = filepath.Join(projectDir, "cpp", p)
			}
			if _, err := os.Stat(p); err != nil {
				return nil, nil, fmt.Errorf("cpp/CMakeLists.txt: linked library %s does not exist", p)
			}
			libs = append(libs, p)
		default:
			libs = append(libs, "-l"+lib)
		}
	}
	return libs, mergedObjects, nil
}

// objectUpToDate reports whether an object file can be reused:
// it exists, the flags stamp matches, and neither the source
// nor any header in its depfile is newer than the object.
func objectUpToDate(object, depfile, stamp string) bool {
	objInfo, err := os.Stat(object)
	if err != nil {
		return false
	}
	data, err := os.ReadFile(depfile + ".stamp")
	if err != nil || string(data) != stamp {
		return false
	}
	deps, err := os.ReadFile(depfile)
	if err != nil {
		return false
	}
	// Depfile: "target: dep1 dep2 \\\n dep3" with escaped spaces.
	text := strings.ReplaceAll(string(deps), "\\\n", " ")
	if i := strings.Index(text, ":"); i >= 0 {
		text = text[i+1:]
	}
	for _, dep := range strings.Fields(strings.ReplaceAll(text, "\\ ", "\x00")) {
		dep = strings.ReplaceAll(dep, "\x00", " ")
		fi, err := os.Stat(dep)
		if err != nil || fi.ModTime().After(objInfo.ModTime()) {
			return false
		}
	}
	return true
}

// compileCppNativeDirect is the on-device compile path. It
// returns the same NativeLib entries the CMake path returns.
func compileCppNativeDirect(projectDir string, cfg *config.Config, tc nativeToolchain) ([]NativeLib, error) {
	cppDir := filepath.Join(projectDir, "cpp")
	cmakeLists := filepath.Join(cppDir, "CMakeLists.txt")
	if _, err := os.Stat(cmakeLists); err != nil {
		if cfg.Native.Compile != nil && *cfg.Native.Compile {
			return nil, fmt.Errorf("native.compile is true but cpp/CMakeLists.txt does not exist — write one (see the NativeCppTest fixture: cmake_minimum_required(VERSION 3.10) + add_library(<name> SHARED <sources...>)), or set native.compile: false")
		}
		return nil, fmt.Errorf("cpp/CMakeLists.txt does not exist — C/C++ compilation is enabled but there is no CMake build script")
	}
	sources, err := findCppSources(projectDir)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("native C/C++ compilation is enabled but cpp/ contains no C/C++ source files (.c/.cpp/.cc/.cxx/.s/.S) — add a source file, or set native.compile: false to build without native code (never a silent success with no native code)")
	}
	proj, err := parseCMakeSubset(projectDir, cmakeLists)
	if err != nil {
		return nil, err
	}
	targetProps, err := parseCMakeTargetProps(cmakeLists)
	if err != nil {
		return nil, err
	}
	if len(cfg.NativeCompileABIs()) == 0 {
		return nil, fmt.Errorf("native.target_abis lists only armeabi, which cannot be compiled (support was removed in NDK r17) — ship it prebuilt via native.jni_libs, or add a buildable ABI (armeabi-v7a, arm64-v8a, x86_64)")
	}
	platform := cfg.NativePlatform()
	if platform > 35 {
		return nil, fmt.Errorf("native.platform %d is newer than the bundled on-device sysroot (API 35) — set native.platform to 35 or lower for on-device builds, or build on desktop", platform)
	}
	if platform < 21 {
		platform = 21
	}

	// Resolve every target's sources up front: a missing source
	// fails before any compiler runs, naming the file.
	type resolvedTarget struct {
		t       *cmakeTarget
		sources []string // absolute
	}
	var resolved []resolvedTarget
	for _, t := range proj.targets {
		if t.kind == "IMPORTED" {
			continue
		}
		rt := resolvedTarget{t: t}
		for _, s := range t.sources {
			s = strings.ReplaceAll(s, "\x00ABI\x00", "")
			if !cppSourceExts[strings.ToLower(filepath.Ext(s))] {
				continue // headers listed as sources, like CMake allows
			}
			p := s
			if !filepath.IsAbs(p) {
				p = filepath.Join(cppDir, p)
			}
			if _, err := os.Stat(p); err != nil {
				return nil, fmt.Errorf("cpp/CMakeLists.txt: source %q for target %q does not exist", s, t.name)
			}
			if _, err := resolveInsideProject(projectDir, p); err != nil {
				return nil, fmt.Errorf("C/C++ source %q escapes the project directory", p)
			}
			rt.sources = append(rt.sources, p)
		}
		if len(rt.sources) == 0 && (t.kind == "SHARED" || t.kind == "MODULE") {
			return nil, fmt.Errorf("cpp/CMakeLists.txt: target %q lists no C/C++ sources — add one, e.g. add_library(%s SHARED %s.cpp)", t.name, t.name, t.name)
		}
		resolved = append(resolved, rt)
	}

	var out []NativeLib
	for _, abi := range cfg.NativeCompileABIs() {
		tgt, ok := directTargetForABI(abi)
		if !ok {
			return nil, fmt.Errorf("native.target_abis lists %q, which the on-device compiler cannot build (arm64-v8a, armeabi-v7a, x86_64) — ship it prebuilt via native.jni_libs", abi)
		}
		buildDir := filepath.Join(projectDir, ".AIXFY", "build", "native", abi, "direct")
		if err := os.MkdirAll(buildDir, 0755); err != nil {
			return nil, fmt.Errorf("cannot create the native build directory %s: %v", buildDir, err)
		}
		// Compile jobs for every target (shared + static/object
		// dependencies), parallel across sources.
		var jobs []*directCompileJob
		objectsByTarget := map[string][]string{}
		for _, rt := range resolved {
			for _, src := range rt.sources {
				rel, _ := filepath.Rel(cppDir, src)
				objName := rt.t.name + "-" + strings.NewReplacer("/", "_", "\\", "_", ".", "_").Replace(rel) + ".o"
				object := filepath.Join(buildDir, objName)
				depfile := object + ".d"
				args := directCompileFlags(tc, tgt, platform, rt.t, proj, src, object, depfile)
				// Per-ABI include placeholders.
				for i, a := range args {
					args[i] = strings.ReplaceAll(a, "\x00ABI\x00", abi)
				}
				sum := sha256.Sum256([]byte(strings.Join(args, "\n") + tc.fingerprintID()))
				stamp := hex.EncodeToString(sum[:])
				argv0 := "clang"
				if isCppSource(src) {
					argv0 = "clang++"
				}
				jobs = append(jobs, &directCompileJob{
					abi: abi, target: rt.t, source: src, object: object,
					args: args, argv0: argv0,
					needsRun: !objectUpToDate(object, depfile, stamp),
					stamp:    stamp,
				})
				objectsByTarget[rt.t.name] = append(objectsByTarget[rt.t.name], object)
			}
		}
		if err := runDirectCompileJobs(tc, jobs, projectDir); err != nil {
			return nil, err
		}
		// Link each shared target.
		for _, rt := range resolved {
			if rt.t.kind != "SHARED" && rt.t.kind != "MODULE" {
				continue
			}
			props := targetProps[rt.t.name]
			prefix := "lib"
			if props.prefix != nil {
				prefix = *props.prefix
			}
			outName := rt.t.name
			if props.outputName != "" {
				outName = props.outputName
			}
			soName := prefix + outName + ".so"
			soPath := filepath.Join(buildDir, soName)
			libs, merged, err := resolveDirectLinkLibs(projectDir, proj, rt.t, abi, objectsByTarget)
			if err != nil {
				return nil, err
			}
			objects := append(append([]string(nil), objectsByTarget[rt.t.name]...), merged...)
			linkArgs := directLinkArgs(tc, tgt, abi, platform, rt.t, proj, objects, soPath, soName, libs)
			pr := &utils.ProcessRunner{Timeout: runCMakeTimeout, Dir: projectDir, Argv0: "ld.lld"}
			if out, err := pr.RunOutput(tc.lld, linkArgs, tc.env()); err != nil {
				return nil, fmt.Errorf("C/C++ link failed for target %q (%s) with the bundled lld: %v\n%s", rt.t.name, abi, err, cmakeOutputTail(out))
			}
			info, err := os.Stat(soPath)
			if err != nil {
				return nil, fmt.Errorf("the bundled linker produced no %s for ABI %s: %v", soName, abi, err)
			}
			if err := checkELFMatchesABI(soPath, abi); err != nil {
				return nil, fmt.Errorf("compiled native library %s (%s): %v", soName, abi, err)
			}
			out = append(out, NativeLib{
				Entry:        "cpp/" + abi + "/" + soName,
				ABI:          abi,
				Name:         soName,
				AbsPath:      soPath,
				Size:         info.Size(),
				StrippedSize: info.Size(),
			})
		}
	}
	return out, nil
}

// runDirectCompileJobs compiles the stale objects in parallel
// (bounded by CPU count, capped so a phone is not swamped).
func runDirectCompileJobs(tc nativeToolchain, jobs []*directCompileJob, projectDir string) error {
	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	errs := make([]error, len(jobs))
	for i, job := range jobs {
		if !job.needsRun {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, job *directCompileJob) {
			defer wg.Done()
			defer func() { <-sem }()
			pr := &utils.ProcessRunner{Timeout: runCMakeTimeout, Dir: projectDir, Argv0: job.argv0}
			out, err := pr.RunOutput(tc.clang, job.args, tc.env())
			if err != nil {
				errs[i] = fmt.Errorf("C/C++ compile failed for %s (%s) with the bundled clang: %v\n%s",
					job.source, job.abi, err, cmakeOutputTail(out))
				return
			}
			_ = os.WriteFile(job.object+".d.stamp", []byte(job.stamp), 0644)
		}(i, job)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}
