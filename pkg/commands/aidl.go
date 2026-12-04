package commands

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// AIDL support.
//
// A `.aidl` file under `src/` (same layout as the Java sources — the
// file's package must match its directory under `src/`, e.g.
// `src/com/example/myext/IMyService.aidl` with
// `package com.example.myext;`) is compiled with the `aidl` tool
// from the Android SDK build-tools to generated Java, which then
// feeds the normal javac pipeline — pre-compile pass, annotation
// processor, D8 — exactly like a hand-written .java file. MIT's own
// build server has no AIDL step; Fast and Bolt advertise it, and
// this is Aixfy's version of it.
//
// The generated Java lives in `.AIXFY/build/gen/aidl/` (a build
// intermediate, never in `src/`), so the extension code calls the
// generated stub the usual way (`IMyService.Stub`) and the
// fingerprint already covers the change: it hashes the whole `src/`
// tree, .aidl files included.
//
// The `aidl` tool is NOT bundled with Aixfy — it ships with the
// Android SDK build-tools, which most Android developers already
// have. findAidlTool looks in ANDROID_HOME/ANDROID_SDK_ROOT, then
// the Android Studio default SDK root (~/Android/Sdk, and — on
// Windows only — %LOCALAPPDATA%\Android\Sdk, on macOS only
// ~/Library/Android/sdk), then on PATH, then in a bundled
// `build-tools/` (for a future release that ships one), and
// fails loudly — naming every place checked and how to install
// it — when no tool is found. On Android the order is different
// (see findAidlToolForGOOS): a bundled build-tools/ first, then
// PATH for a Termux-style install, and the ANDROID_HOME probes
// are skipped — there are no SDK build-tools on a phone. A
// project with no .aidl files never looks for the tool at all.

// aidlExeName is the tool's file name on this OS.
func aidlExeName() string {
	if runtime.GOOS == "windows" {
		return "aidl.exe"
	}
	return "aidl"
}

// findAidlTool locates the `aidl` binary from the Android SDK
// build-tools: $ANDROID_HOME (or $ANDROID_SDK_ROOT) /build-tools/<highest
// version with an aidl executable>, then the Android Studio
// default SDK root (~/Android/Sdk on Linux — M8R4-01, the same
// root NDK discovery already probes; %LOCALAPPDATA%\Android\Sdk
// on Windows only; ~/Library/Android/sdk on macOS only), then
// `aidl` on PATH, then a bundled build-tools/ copy. The highest
// build-tools version wins — newer aidl understands newer AIDL
// syntax, and the tool is backwards compatible with older .aidl files.
func findAidlTool(fs *services.FileService) (string, error) {
	return findAidlToolForGOOS(fs, runtime.GOOS)
}

// aidlToolVersion returns the build-tools version of the `aidl`
// tool the build would use (R2-B5): the version directory under
// build-tools/ (e.g. "36.0.0") that findAidlTool resolved. A
// build-tools upgrade can change the generated Stub while every
// project input stays identical, so the version is a fingerprint
// input (same shape as D-P2-3's NDK/CMake/strip versions). An
// aidl found on PATH, or bundled without a versioned build-tools
// parent, has no version to report and contributes "" — never an
// error, so a missing aidl never blocks the fingerprint.
func aidlToolVersion(fs *services.FileService) string {
	tool, err := findAidlTool(fs)
	if err != nil || tool == "" {
		return ""
	}
	// <sdk>/build-tools/<version>/aidl: the version is the parent
	// dir's name, but only when the grandparent really is a
	// build-tools dir — a PATH aidl in some other <version>/ dir
	// must not be mistaken for a build-tools version.
	if filepath.Base(filepath.Dir(filepath.Dir(tool))) != "build-tools" {
		return ""
	}
	return filepath.Base(filepath.Dir(tool))
}

// findAidlToolForGOOS is findAidlTool parameterised by GOOS (same
// pattern as findNDKWithPathForGOOS): the Windows and macOS
// default-SDK probes only run when goos is "windows" / "darwin",
// and tests can exercise them on Linux by passing the GOOS
// explicitly.
func findAidlToolForGOOS(fs *services.FileService, goos string) (string, error) {
	// Android (Phase 1): no SDK build-tools exist on the phone.
	// The only aidl that can ever run here is one bundled with
	// the app (build-tools/ in the tool tree, shipped as a native
	// lib), or one on PATH (a Termux-style install, where it is a
	// native ARM binary that can run). The ANDROID_HOME /
	// ANDROID_SDK_ROOT probes below are skipped — they mean
	// nothing in the app. Without either, fail loudly naming the
	// limitation.
	if goos == "android" {
		if bundled, ok := fs.ResolveLibPath("build-tools"); ok {
			if tool := findAidlInBuildTools(bundled); tool != "" {
				return tool, nil
			}
		}
		if tool, err := exec.LookPath(aidlExeName()); err == nil {
			return tool, nil
		}
		return "", fmt.Errorf("AIDL is not supported yet on Android: the `aidl` tool is not bundled with the app, so projects with .aidl files cannot build on the phone yet — build them on desktop, or wait for a later phase that ships a native `aidl` binary with the app")
	}
	checked := []string{}

	// 1. Android SDK from the environment.
	for _, envName := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
		if sdkRoot := strings.TrimSpace(os.Getenv(envName)); sdkRoot != "" {
			checked = append(checked, envName+"="+sdkRoot)
			if tool := findAidlInBuildTools(filepath.Join(sdkRoot, "build-tools")); tool != "" {
				return tool, nil
			}
		}
	}

	// 1b. The Android Studio default SDK root (~/Android/Sdk) —
	// M8R4-01, the same root NDK discovery already probes
	// (findNDKWithPathForGOOS) and the build-tools lookup now
	// probes too. A stock Studio install on Linux sets no
	// ANDROID_HOME, so without this step a default install's
	// aidl was never found. Probed on every desktop OS, like
	// the NDK does.
	if sdkRoot := defaultHomeSDKRoot(); sdkRoot != "" {
		checked = append(checked, "~/Android/Sdk="+sdkRoot)
		if tool := findAidlInBuildTools(filepath.Join(sdkRoot, "build-tools")); tool != "" {
			return tool, nil
		}
	}

	// 2. On Windows, the Android Studio default SDK root
	// (%LOCALAPPDATA%\Android\Sdk) — see defaultWindowsSDKRoot
	// in native.go. A stock Studio install sets no ANDROID_HOME,
	// so this is the only way a default install is found.
	if goos == "windows" {
		if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" {
			checked = append(checked, "LOCALAPPDATA="+sdkRoot)
			if tool := findAidlInBuildTools(filepath.Join(sdkRoot, "build-tools")); tool != "" {
				return tool, nil
			}
		}
	}

	// 2b. On macOS, the Android Studio default SDK root
	// (~/Library/Android/sdk) — see defaultDarwinSDKRoot in
	// native.go. Same reason as Windows: a stock Studio install
	// sets no ANDROID_HOME, so this is the only way a default
	// install is found.
	if goos == "darwin" {
		if sdkRoot := defaultDarwinSDKRoot(); sdkRoot != "" {
			checked = append(checked, "~/Library/Android/sdk="+sdkRoot)
			if tool := findAidlInBuildTools(filepath.Join(sdkRoot, "build-tools")); tool != "" {
				return tool, nil
			}
		}
	}

	// 3. On PATH (e.g. a build-tools dir the user added themselves).
	if tool, err := exec.LookPath(aidlExeName()); err == nil {
		return tool, nil
	}
	checked = append(checked, "PATH")

	// 4. Bundled with the Aixfy install (a future release may ship
	// build-tools under lib/; today this directory does not exist
	// and the check simply misses).
	if bundled, ok := fs.ResolveLibPath("build-tools"); ok {
		checked = append(checked, bundled)
		if tool := findAidlInBuildTools(bundled); tool != "" {
			return tool, nil
		}
	}

	return "", fmt.Errorf("the `aidl` tool was not found (checked: %s) — AIDL sources need the Android SDK build-tools: install them with `sdkmanager \"build-tools;36.0.0\"` (or Android Studio's SDK Manager) and set ANDROID_HOME to the SDK root, or put `aidl` on PATH", strings.Join(checked, ", "))
}

// findAidlInBuildTools returns the aidl executable from the highest
// versioned directory under a build-tools root, or "" when none of
// the directories holds one. Version directories sort numerically
// ("36.0.0" beats "35.0.0" beats "34.0.0"), not lexically.
func findAidlInBuildTools(buildToolsDir string) string {
	entries, err := os.ReadDir(buildToolsDir)
	if err != nil {
		return ""
	}
	var versions []string
	for _, e := range entries {
		if e.IsDir() {
			versions = append(versions, e.Name())
		}
	}
	sort.Slice(versions, func(i, j int) bool {
		return compareBuildToolsVersion(versions[i], versions[j]) > 0
	})
	for _, v := range versions {
		candidate := filepath.Join(buildToolsDir, v, aidlExeName())
		// Existence + not-a-directory only — never the exec bit:
		// on Windows os.Stat reports no exec bits at all (Go maps
		// only the read-only bit), so an 0111 check rejects every
		// aidl.exe. On Windows the .exe suffix is already in the
		// name (aidlExeName), so no extra check is needed there.
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// compareBuildToolsVersion orders dotted numeric versions ("36.0.0"
// > "35.0.0", "36.0.0" > "36.0.0-rc1"): split on ".", compare each
// numeric component, and a non-numeric tail sorts below the same
// numeric prefix. Unparseable names sort below parseable ones, so a
// stray directory never wins over a real version.
func compareBuildToolsVersion(a, b string) int {
	parse := func(v string) ([]int, bool) {
		parts := strings.Split(v, ".")
		nums := make([]int, 0, len(parts))
		for _, p := range parts {
			digits := p
			for i, r := range p {
				if r < '0' || r > '9' {
					digits = p[:i]
					break
				}
			}
			if digits == "" {
				return nil, false
			}
			n, err := strconv.Atoi(digits)
			if err != nil {
				return nil, false
			}
			nums = append(nums, n)
		}
		return nums, true
	}
	an, aOK := parse(a)
	bn, bOK := parse(b)
	switch {
	case aOK && !bOK:
		return 1
	case !aOK && bOK:
		return -1
	case !aOK && !bOK:
		return strings.Compare(a, b)
	}
	for i := 0; i < len(an) && i < len(bn); i++ {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(an) < len(bn):
		return -1
	case len(an) > len(bn):
		return 1
	default:
		// Equal numeric components: a bare release sorts above
		// the same version with a pre-release suffix (C8) —
		// "36.0.0" beats "36.0.0-rc1" — and two suffixed versions
		// keep the old lexical order ("36.0.0-rc1" < "36.0.0-rc2").
		// The previous strings.Compare on the whole version put
		// the longer RC string first, so findAidlInBuildTools
		// picked an RC build-tools over the release of the same
		// version. The doc comment above already claimed the
		// release wins; now the code delivers it.
		aPre, bPre := hasPreReleaseSuffix(a), hasPreReleaseSuffix(b)
		switch {
		case !aPre && bPre:
			return 1
		case aPre && !bPre:
			return -1
		default:
			return strings.Compare(a, b)
		}
	}
}

// hasPreReleaseSuffix reports whether a version string carries a
// pre-release suffix after its numeric components ("-rc1" in
// "36.0.0-rc1"). Any component containing a non-digit character
// counts; the numeric parse above already strips such tails.
func hasPreReleaseSuffix(v string) bool {
	for _, p := range strings.Split(v, ".") {
		for _, r := range p {
			if r < '0' || r > '9' {
				return true
			}
		}
	}
	return false
}

// compileAidlFiles runs the `aidl` tool over every .aidl file and
// returns the generated .java files, which the caller feeds into the
// normal javac pipeline. Each file is compiled with `-I <src/>` so
// imports of other .aidl files in the project resolve, and the
// generated Java lands under the gen dir by package path. A missing
// tool or a bad .aidl file fails loudly with the file named — never
// a silent skip, because a missing generated stub would only die
// later in javac with a confusing "cannot find symbol".
func (bc *BuildCommand) compileAidlFiles(aidlFiles []string) ([]string, error) {
	tool, err := findAidlTool(bc.fs)
	if err != nil {
		return nil, err
	}

	genDir := bc.fs.BuildGenAidlDir()
	if err := os.RemoveAll(genDir); err != nil {
		return nil, fmt.Errorf("failed to clean AIDL output dir %s: %w", genDir, err)
	}
	if err := os.MkdirAll(genDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create AIDL output dir %s: %w", genDir, err)
	}

	for _, aidlFile := range aidlFiles {
		args := []string{
			"--lang=java",
			"-I" + getShortPath(bc.fs.SrcDir()),
			"-o" + getShortPath(genDir),
			// Never shorten the .aidl path itself: isSourceFile
			// covers .aidl, so shortPaths leaves it unchanged —
			// a direct getShortPath here turned ".aidl" into
			// ".AID" on 8.3 volumes and aidl rejected it, the
			// same failure 0a207ef fixed for .java files. The
			// src/gen dirs above are not sources, so they still
			// shorten normally.
			shortPaths([]string{aidlFile})[0],
		}
		pr := &utils.ProcessRunner{LogCallback: bc.logLine}
		if err := pr.RunExecutable(tool, args, nil); err != nil {
			return nil, fmt.Errorf("aidl failed on %s: %w (the .aidl file's package must match its directory under src/, e.g. src/com/example/myext/IMyService.aidl with \"package com.example.myext;\")", aidlFile, err)
		}
	}

	var generated []string
	walkErr := filepath.WalkDir(genDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(path), ".java") {
			generated = append(generated, path)
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("failed to list generated AIDL sources in %s: %w", genDir, walkErr)
	}
	if len(generated) == 0 {
		return nil, fmt.Errorf("aidl produced no Java for %d .aidl file(s) — check that each file declares an interface with a package matching its directory under src/", len(aidlFiles))
	}
	sort.Strings(generated)
	bc.lgr.Info(fmt.Sprintf("Compiled %d AIDL file(s) -> %d generated Java file(s)", len(aidlFiles), len(generated)))
	return generated, nil
}
