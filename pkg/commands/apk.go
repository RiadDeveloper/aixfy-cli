package commands

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// `aixfy apk` — a one-command test APK for the extension in out/,
// so the developer can install it on a phone and see the component
// actually load, without opening the Designer.
//
// The pipeline mirrors MIT's own build-server tasks
// (appinventor-sources, buildserver/.../tasks/android/), step for
// step, cut down to the one-screen case:
//
//   - CreateManifest: the manifest is written from the extension's
//     component_build_infos.json — permissions, activities,
//     receivers, providers, services, metadata, features and
//     queries, verbatim, with %packageName% replaced — plus the
//     main activity and the FileProvider MIT always adds, and
//     MultiDexApplication as the application class (the dex is
//     multidex, like MIT's).
//   - XmlConfig: res/xml/provider_paths.xml and
//     res/xml/network_security_config.xml are written with MIT's
//     exact contents.
//   - AttachAarLibs / MergeResources: every .aar in the .aix is
//     exploded; its res/ is compiled with aapt2 and linked as one
//     -R overlay per AAR (the way Gradle overlays library
//     resources — a file-level merge would drop one AAR's whole
//     values.xml when another AAR has the same path), its jni/
//     .so files go to lib/<abi>/, its assets/ merge into the app
//     assets. AARs are deduped by manifest package name exactly
//     like MIT (first one wins, the rest are skipped with a note)
//     — except the support libraries, which aixfy only ships as
//     jars: an extension AAR whose package is a support package
//     is NOT skipped wholesale, because its resources are not
//     bundled anywhere else; instead its classes.jar is filtered
//     to the classes no earlier dex input already provides, so D8
//     never sees a duplicate class.
//   - GenerateClasses / RunD8: the test screen is compiled with
//     javac against android.jar, the runtime jars and the
//     extension's jars, then everything is dexed with the bundled
//     D8 (d8.jar) — android.jar as --lib, the extension's
//     minSdk as --min-api, and MIT's own main-dex keep list
//     (runtime.*, kawa.**, appcompat.**, ...) plus the test
//     screen and every component type. The link also writes
//     R.java for the app package and R.txt for the app, and
//     one R.java per library package is generated from each
//     AAR's R.txt with values resolved from the app's R.txt
//     — MIT's AARLibraries.writeRClasses, via AGP's
//     SymbolWriter — then all R classes are compiled with
//     javac and dexed with the rest: the library code reads
//     its resources through R fields, so an APK without them
//     dies with NoClassDefFoundError on the first resource
//     read — the startup provider reads
//     androidx.startup.R$string before any activity starts.
//   - RunAapt2: aapt2 compile + link, with MIT's link flags
//     (minus --proto-format, which is the AAB path).
//   - RunZipAlign / RunApkSigner: zipalign -f 4, then apksigner
//     with a locally generated debug keystore (alias AndroidKey,
//     password android — MIT's own debug-keystore shape), kept
//     under .AIXFY/apk/ so reinstalls keep the same signature.
//     A release keystore is never used here.
//
// The test screen itself is deliberately NOT a real App Inventor
// screen: there is no YAIL, no blocks, and no event dispatch.
// It is one class, Screen1 extends Form, whose $define() — the
// hook Form.onCreateFinish() calls to add the screen's
// components — creates one instance of every component in the
// .aix (by reflection, through the (ComponentContainer)
// constructor MIT requires) and shows one Label line per
// component saying whether it loaded. A component whose
// constructor throws does not kill the app: the failure is shown
// on screen and the rest still load.
//
// Input: the .aix in out/ (exactly one must be there — the same
// rule as `aixfy check`), or a path given explicitly. With no
// .aix in out/ the extension is built first (plain `aixfy build`
// defaults); --build rebuilds even when one is there. The .aix
// is validated with `aixfy check` first — an .aix the Designer
// would refuse is refused here too, with the same defects named.
//
// Output: out/<name>-test.apk (or --output), signed and
// zipaligned, verified with apksigner verify, zipalign -c,
// aapt2 dump badging, and a dex read proving the screen, every
// component class, and every R class the dex code reads are in
// the dex.
//
// What this does NOT do (honest limits): the APK is verified
// structurally only — installing and launching it on a phone
// cannot be checked in this sandbox, so on-device behaviour
// stays UNVERIFIED until someone installs it. The screen
// instantiates components but runs no blocks, so a component
// that only fails when a block runs is not caught here. The
// support libraries' AAR resources are not bundled with aixfy
// (only their jars) — except appcompat's: the test APK links the
// appcompat AAR's resources so the AppTheme style MIT's runtime
// requires resolves (without it the app crashed on launch, see
// buildApkManifest). Any other support AAR resource an extension
// AAR does not itself ship is still missing from the APK — the
// same resources MIT merges from its support AARs.

// apkMinSdkFloor is the lowest minSdk a test APK is built with.
// An extension may declare androidMinSdk 7 (PropTest does), but
// D8 and the multidex install need API 21+, and no phone that
// runs a test APK today is below 21 — so the declared value is
// honoured when it is higher, and floored at 21 otherwise.
const apkMinSdkFloor = 21

// apkTargetSdk is the target SDK the test APK is built against:
// the bundled compile SDK (platform/android-36), the same value
// MIT writes (YaVersion.TARGET_SDK_VERSION = 36).
const apkTargetSdk = 36

// apkSupportJars is the exact list of jars MIT dexes into every
// app (its buildserver reads them from jars.txt in
// lib/android/support/): the App Inventor runtime, kawa, and the
// support libraries. Every one ships in aixfy's runtime/; a
// missing one fails the command loudly instead of letting D8 die
// later on a missing superclass.
var apkSupportJars = []string{
	"annotation.jar",
	"annotation-experimental.jar",
	"appcompat.jar",
	"asynclayoutinflater.jar",
	"collection.jar",
	"constraintlayout.jar",
	"constraintlayout-solver.jar",
	"coordinatorlayout.jar",
	"core.jar",
	"core-common.jar",
	"core-runtime.jar",
	"cursoradapter.jar",
	"customview.jar",
	"documentfile.jar",
	"drawerlayout.jar",
	"fragment.jar",
	"interpolator.jar",
	"legacy-support-core-ui.jar",
	"legacy-support-core-utils.jar",
	"lifecycle-common.jar",
	"lifecycle-livedata.jar",
	"lifecycle-livedata-core.jar",
	"lifecycle-runtime.jar",
	"lifecycle-viewmodel.jar",
	"loader.jar",
	"localbroadcastmanager.jar",
	"print.jar",
	"slidingpanelayout.jar",
	"swiperefreshlayout.jar",
	"vectordrawable.jar",
	"vectordrawable-animated.jar",
	"versionedparcelable.jar",
	"viewpager.jar",
}

// apkSupportAarPackages is the package name of every support AAR
// in MIT's lib/android/support/ (read from each AAR's own
// AndroidManifest.xml — vectordrawable and
// vectordrawable-animated genuinely share androidx.vectordrawable).
// An extension AAR with one of these packages duplicates a
// support library: its classes are filtered out of the dex (see
// the header comment), never skipped wholesale.
var apkSupportAarPackages = map[string]bool{
	"androidx.annotation.experimental": true,
	"androidx.appcompat":               true,
	"androidx.arch.core":               true,
	"androidx.asynclayoutinflater":     true,
	"androidx.cardview":                true,
	"androidx.constraintlayout.widget": true,
	"androidx.coordinatorlayout":       true,
	"androidx.core":                    true,
	"androidx.cursoradapter":           true,
	"androidx.customview":              true,
	"androidx.documentfile":            true,
	"androidx.drawerlayout":            true,
	"androidx.fragment":                true,
	"androidx.interpolator":            true,
	"androidx.legacy.coreui":           true,
	"androidx.legacy.coreutils":        true,
	"androidx.lifecycle":               true,
	"androidx.lifecycle.livedata":      true,
	"androidx.lifecycle.livedata.core": true,
	"androidx.lifecycle.viewmodel":     true,
	"androidx.loader":                  true,
	"androidx.localbroadcastmanager":   true,
	"androidx.print":                   true,
	"androidx.recyclerview":            true,
	"androidx.slidingpanelayout":       true,
	"androidx.swiperefreshlayout":      true,
	"androidx.vectordrawable":          true,
	"androidx.versionedparcelable":     true,
	"androidx.viewpager":               true,
}

// apkMainDexKeeps is MIT's own main-dex keep list from RunD8
// (USE_D8_PROGUARD_RULES): the runtime, kawa, the FileProvider
// and the appcompat/collection/vectordrawable packages that must
// be in classes.dex for the app to start before multidex
// installs the rest. The test screen and the extension's
// component types are appended per build.
var apkMainDexKeeps = []string{
	"com.google.appinventor.components.runtime.*",
	"com.google.appinventor.components.runtime.**.*",
	"kawa.**.*",
	"androidx.core.content.FileProvider",
	"androidx.appcompat.**.*",
	"androidx.collection.*",
	"androidx.vectordrawable.**.*",
}

// apkThemeAars is the trio of AARs whose resources the test APK
// links for its AppTheme (see buildApkManifest) — appcompat
// 1.6.1's own declared compile-scope dependencies, same
// versions as its POM:
//   - appcompat: the AppTheme parent itself.
//   - appcompat-resources: appcompat's abc_* resources
//     (tints, drawables, layouts) — the parent theme's own
//     building blocks.
//   - core 1.9.0: defines the `alpha` attribute appcompat's
//     colour files reference through res-auto (app:alpha), which
//     neither appcompat 1.6.1 nor appcompat-resources 1.6.1
//     declares anymore — a bare extension with no other AARs
//     fails aapt2 link on exactly that attribute. It also
//     supplies the androidx.core classes the AppCompat runtime
//     calls into (ContextCompat and friends), so without it the
//     theme fix would only trade the launch crash for a
//     NoClassDefFoundError at setContentView.
//
// 1.6.1 is the version this tool itself treats as canonical
// (the "usual spelling" in shared_deps.go). The trio is NOT
// resources-only: their classes go through the same duplicate
// filtering as extension AARs (see finishApkAar) — classes the
// runtime jars already provide are dropped, the rest are dexed. That matters:
// runtime/appcompat.jar lacks ResourceManagerInternal and
// friends from appcompat-resources, which the AppCompat runtime
// code calls into; dexing only the resources would trade the
// theme crash for a NoClassDefFoundError at setContentView.
var apkThemeAars = []struct {
	coord string
	pkg   string
}{
	{"androidx.appcompat:appcompat:1.6.1", "androidx.appcompat"},
	{"androidx.appcompat:appcompat-resources:1.6.1", "androidx.appcompat.resources"},
	{"androidx.core:core:1.9.0", "androidx.core"},
}

// apkSupportAars is the trio of MIT support AARs whose
// resources the runtime jars' code reads through R fields
// that no extension or theme AAR declares — the same AARs
// MIT merges into every app from lib/android/support/
// (appcompat-1.0.0.aar, constraintlayout-1.1.3.aar,
// coordinatorlayout-1.0.0.aar; the versions match the
// runtime jars, which were refreshed from the same MIT
// master):
//   - appcompat 1.0.0: the _dark/_light text-select-handle
//     drawables, abc_vector_test and
//     abc_input_method_navigation_guard, and the
//     StateListDrawable / AnimatedStateListDrawableCompat
//     styleables. The runtime's appcompat.jar (1.0.0) reads
//     them — the _dark ones in AppCompatDrawableManager's
//     static initializer and abc_vector_test in
//     checkVectorDrawableSetup, both of which run while the
//     first activity starts — while the 1.6.1/1.4.1 AARs
//     removed those resources years ago, so no R.txt in the
//     build declared them and the app died with
//     NoSuchFieldError before drawing anything.
//   - constraintlayout 1.1.3: the ConstraintLayout_Layout
//     and ConstraintSet styleables the runtime's
//     constraintlayout.jar reads in its LayoutParams
//     constructors.
//   - coordinatorlayout 1.0.0: the CoordinatorLayout attr,
//     style and styleables its LayoutParams read.
//
// MIT merges these AARs' resources into every app, so its
// R classes define all of those fields; aixfy's apk build
// never merged them, which is why the fields were
// unresolvable. Only these three are listed: they are the
// ones the dex's referenced R fields actually need
// (verified by comparing the dex's R references against
// every R.txt in the build — the other 27 support AARs'
// fields all resolve through the extension or theme AARs
// already). If a future runtime jar reads a field from
// another support AAR, the R-field check in verifyApk names
// it loudly instead of shipping a crashing APK.
// They are resources-only for this build: their classes are
// never dexed — the runtime jars already provide every one
// of them, and dexing them again would only duplicate
// classes D8 already has. They link at the LOWEST overlay
// priority (before the theme AARs), so a newer AAR's
// resource always wins a shared name and these only supply
// the names nothing newer carries.
var apkSupportAars = []struct {
	coord string
	pkg   string
}{
	{"androidx.appcompat:appcompat:1.0.0", "androidx.appcompat"},
	{"androidx.constraintlayout:constraintlayout:1.1.3", "androidx.constraintlayout.widget"},
	{"androidx.coordinatorlayout:coordinatorlayout:1.0.0", "androidx.coordinatorlayout"},
}

// apkOptions are the `aixfy apk` flags.
type apkOptions struct {
	// aixPath is an explicit .aix path, or "" to use out/.
	aixPath string
	// buildFirst rebuilds the extension before packaging it.
	buildFirst bool
	// output overrides the APK path (default out/<name>-test.apk).
	output string
}

// runApkCommand builds the test APK and prints the result. It
// returns the process exit code: 0 when a signed, zipaligned,
// verified APK was written, 1 otherwise.
func runApkCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService, args []string, opts apkOptions) int {
	if len(args) > 1 {
		fmt.Fprintf(os.Stderr, "aixfy apk: want `aixfy apk [file.aix]` — at most one .aix path\n")
		return 1
	}
	if len(args) == 1 {
		opts.aixPath = args[0]
	}
	// --build with an explicit .aix used to be silently ignored
	// (the explicit path returned before the build step): the
	// user asked for a rebuild and packaged the stale file.
	// The two asks contradict — name both ways out.
	if opts.buildFirst && opts.aixPath != "" {
		fmt.Fprintf(os.Stderr, "aixfy apk: --build cannot be combined with an explicit .aix path (%s) — drop --build to package that file, or drop the path to build first and package the result\n", opts.aixPath)
		return 1
	}
	aixPath, err := resolveApkTarget(fs, lgr, lib, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
	// Take the same build lock `aixfy build` holds: from here on
	// the command RemoveAlls the per-slug work dir and generates
	// the shared debug keystore, so a concurrent build, clean or
	// second `aixfy apk` would race it. The lock is taken only
	// AFTER resolveApkTarget returns: that step may run the
	// extension build first, and the build takes the lock itself
	// — the lock is not re-entrant, so holding it across the
	// build would deadlock the command into a lock-held error.
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
	defer unlock()
	// The .aix must be one the Designer would import — refuse
	// it here with the same defects named, instead of building
	// an APK around a broken extension.
	result := checkAix(aixPath)
	for _, w := range result.warnings {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
	}
	if len(result.errors) > 0 {
		fmt.Fprintf(os.Stderr, "aixfy apk: %s would NOT import into the Designer, so no test APK was built:\n", result.path)
		for _, e := range result.errors {
			fmt.Fprintf(os.Stderr, "  - %s\n", e)
		}
		return 1
	}
	ext, err := readApkExt(aixPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
	for _, w := range ext.warnings {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
	}
	// D-R2: conditional manifest entries are decided here, not
	// silently — the warning names what was dropped and what
	// was included unconditionally.
	if w := apkConditionalWarning(ext); w != "" {
		fmt.Fprintln(os.Stderr, w)
	}
	tools, err := locateApkTools(fs, lib)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
	if tools.goZipalign {
		fmt.Fprintln(os.Stderr, "NOTE: no zipalign binary on this phone — aligning with the built-in Go zipalign (same 4-byte alignment as the platform tool).")
	}
	workDir := filepath.Join(fs.DotAIXFYDir(), "apk", ext.slug)
	if err := os.RemoveAll(workDir); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: cannot clean work dir %s: %v\n", workDir, err)
		return 1
	}
	if err := os.MkdirAll(workDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: cannot create work dir %s: %v\n", workDir, err)
		return 1
	}
	fmt.Printf("Building test APK for %s (%d component%s) from %s\n", ext.label, len(ext.components), pluralS(len(ext.components)), aixPath)
	if err := buildApk(fs, lgr, ext, tools, workDir, opts); err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
	return 0
}

// resolveApkTarget picks the .aix to package: an explicit path,
// or the single .aix in out/. With no .aix in out/ — or with
// --build — the extension is built first with plain `aixfy build`
// defaults, then the .aix is resolved again.
func resolveApkTarget(fs *services.FileService, lgr *services.Logger, lib *services.LibService, opts apkOptions) (string, error) {
	if opts.aixPath != "" {
		path := opts.aixPath
		if !strings.HasSuffix(strings.ToLower(path), ".aix") {
			return "", fmt.Errorf("%q is not a .aix file — the test APK is built from a built extension", path)
		}
		fi, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("cannot read %q: %v", path, err)
		}
		if fi.IsDir() {
			return "", fmt.Errorf("%q is a directory, not a .aix file", path)
		}
		return path, nil
	}
	if opts.buildFirst {
		if err := runExtensionBuild(fs, lgr, lib); err != nil {
			return "", err
		}
	}
	matches, err := globAixFiles(filepath.Join(fs.Cwd, "out"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 && !opts.buildFirst {
		fmt.Println("No .aix in out/ — building the extension first.")
		if err := runExtensionBuild(fs, lgr, lib); err != nil {
			return "", err
		}
		matches, err = globAixFiles(filepath.Join(fs.Cwd, "out"))
		if err != nil {
			return "", err
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no .aix in out/ even after building — run `aixfy build` and check its output")
	case 1:
		return matches[0], nil
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = filepath.Base(m)
		}
		sort.Strings(names)
		return "", fmt.Errorf("out/ holds %d .aix files (%s) — pass the one to package explicitly (`aixfy apk out/<name>.aix`)", len(matches), strings.Join(names, ", "))
	}
}

// runExtensionBuild runs a plain `aixfy build` (no flags — the
// same defaults as running it by hand) and fails loudly when it
// does, naming the build as the cause instead of letting the APK
// steps die later on a missing .aix.
func runExtensionBuild(fs *services.FileService, lgr *services.Logger, lib *services.LibService) error {
	builder := NewBuildCommand(fs, lgr, lib)
	if rc := builder.Run(false, false, false, false, false, false, false, false, false, 0, false, false, false); rc != 0 {
		return fmt.Errorf("the extension build failed (exit %d) — fix the build first, then run `aixfy apk` again", rc)
	}
	return nil
}

// apkExt is everything the APK build needs out of the .aix:
// the components, and the union of every build-info key across
// them, already deduped and with %packageName% substituted.
type apkExt struct {
	aixPath string
	pkgDir  string
	slug    string
	// outBase is the .aix file's base name without ".aix" — the
	// test APK's file name is out/<outBase>-test.apk.
	outBase           string
	appPackage        string
	label             string
	components        []checkComponent
	minSdk            int
	permissions       []string
	customPermissions []string
	activities        []string
	receivers         []string
	providers         []string
	services          []string
	metadata          []string
	activityMetadata  []string
	features          []string
	queries           []string
	// libraries are the .aar/.jar file names from the build
	// infos, in sorted order.
	libraries []string
	// assets are the build-info asset names.
	assets []string
	// xmls are "dir/name:content" strings from the build infos.
	xmls []string
	// nativeLibs are the .aix's files/<abi>/*.so entries.
	nativeLibs []apkNativeLib
	// permConstraints are the merged "permissionConstraints"
	// (D-R3): permission -> constraint, maxSdkVersion taking the
	// maximum across components (MIT's MaxReducer in
	// CreateManifest.outputPermissionConstraints) and
	// usesPermissionFlags unioned. A declared maxSdkVersion
	// replaces the hardcoded 29 the manifest writer used to
	// apply to WRITE_EXTERNAL_STORAGE (see buildApkManifest).
	permConstraints map[string]apkPermConstraint
	// conditionalDropped names the conditional manifest entries
	// the test APK leaves out (D-R2): receivers, services,
	// providers and queries, each with the block whose
	// condition would have decided it. conditionalPermissions
	// names the conditional permissions the test APK includes
	// unconditionally, and conditionalPermissionsDropped the
	// conditional permissions it leaves out (they sit only in
	// the conditionals object, not in the extension's
	// permissions — UsesFull's ConditionalValue location
	// permissions are exactly this shape).
	// conditionalConstraintBlocks names the blocks whose
	// conditional permission constraints are not applied. There
	// is no .aia project to evaluate the conditions against, so
	// the manifest cannot be "correct" — but the choice must be
	// loud, not silent.
	conditionalDropped            []string
	conditionalPermissions        []string
	conditionalPermissionsDropped []string
	conditionalConstraintBlocks   []string
	// conditionalPermPairs is the raw (block, permission) list
	// apkCollectConditionals records; readApkExt partitions it
	// into conditionalPermissions / conditionalPermissionsDropped
	// once every component's permissions are known.
	conditionalPermPairs []apkConditionalPerm
	// warnings are non-fatal notes readApkExt found (a native
	// library under an ABI the test APK does not ship, D-R9).
	warnings []string
}

// apkPermConstraint is one entry of the build infos'
// "permissionConstraints" object: maxSdkVersion only when > 0,
// usesPermissionFlags only when non-empty (MIT's PCD shape,
// as the processor emits it). The fields are exported with
// JSON tags — encoding/json cannot populate unexported ones.
type apkPermConstraint struct {
	MaxSdkVersion       int    `json:"maxSdkVersion"`
	UsesPermissionFlags string `json:"usesPermissionFlags"`
}

// apkConditionals is the "conditionals" object of one build-info
// entry: block name -> entries, for the five keys MIT supports
// conditionals for (permissions, broadcast receivers, queries,
// services, content providers).
type apkConditionals struct {
	Permissions           map[string][]string       `json:"permissions"`
	BroadcastReceivers    map[string][]string       `json:"broadcastReceivers"`
	Services              map[string][]string       `json:"services"`
	ContentProviders      map[string][]string       `json:"contentProviders"`
	Queries               map[string][]string       `json:"queries"`
	PermissionConstraints map[string]map[string]any `json:"permissionConstraints"`
}

type apkNativeLib struct {
	abi  string
	name string
	// zipPath is the entry's path inside the .aix.
	zipPath string
}

// apkKnownABIs are the ABIs a .so may ship under in the .aix
// (the same set the build validates in native.jni_libs).
var apkKnownABIs = map[string]bool{
	"arm64-v8a":   true,
	"armeabi-v7a": true,
	"x86":         true,
	"x86_64":      true,
}

// apkDescriptorEntry finds the component descriptor the way
// MIT reads it: components.json (or the legacy component.json)
// under the extension's package directory. A descriptor under
// a package directory wins over a stray top-level copy, and
// components.json wins over component.json — first-in-zip-order
// would let either stray copy stand in for the real one.
func apkDescriptorEntry(zr *zip.ReadCloser) *zip.File {
	for _, want := range []string{"components.json", "component.json"} {
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || filepath.Base(f.Name) != want {
				continue
			}
			if strings.Contains(f.Name, "/") {
				return f
			}
		}
	}
	for _, want := range []string{"components.json", "component.json"} {
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || filepath.Base(f.Name) != want {
				continue
			}
			return f
		}
	}
	return nil
}

// apkBuildInfosEntry finds the build-infos file the way MIT
// reads it: files/component_build_infos.json (or the legacy
// files/component_build_info.json) under the extension's
// package directory. A copy under the package directory wins
// over a stray top-level copy, and the plural name wins over
// the singular — first-in-zip-order would let either stray
// copy stand in for the real one. Only when no such path
// exists does the lookup fall back to the first file by
// basename.
func apkBuildInfosEntry(zr *zip.ReadCloser, pkgDir string) *zip.File {
	if pkgDir != "" {
		for _, want := range []string{"component_build_infos.json", "component_build_info.json"} {
			for _, f := range zr.File {
				if f.FileInfo().IsDir() {
					continue
				}
				if f.Name == pkgDir+"/files/"+want {
					return f
				}
			}
		}
	}
	for _, want := range []string{"component_build_infos.json", "component_build_info.json"} {
		for _, f := range zr.File {
			if f.FileInfo().IsDir() || filepath.Base(f.Name) != want {
				continue
			}
			return f
		}
	}
	return nil
}

// readApkExt opens the .aix and pulls out the components and
// every build-info key the manifest, resources and dex need.
// The .aix has already passed checkAix, so a structural surprise
// here is an error, never a silent skip.
func readApkExt(aixPath string) (*apkExt, error) {
	zr, err := zip.OpenReader(aixPath)
	if err != nil {
		return nil, fmt.Errorf("cannot open %q: %v", aixPath, err)
	}
	defer zr.Close()
	ext := &apkExt{aixPath: aixPath, minSdk: apkMinSdkFloor}
	ext.slug = apkSlugFromAixName(filepath.Base(aixPath))
	ext.outBase = strings.TrimSuffix(filepath.Base(aixPath), ".aix")
	ext.appPackage = "aixfy.test." + apkPackageFromAixName(filepath.Base(aixPath))

	descFile := apkDescriptorEntry(zr)
	if descFile == nil {
		return nil, fmt.Errorf("%q holds no components.json — it cannot have passed `aixfy check`", aixPath)
	}
	// The package directory comes from the descriptor entry's
	// own path — the same MIT-path keying `aixfy check` uses
	// (D2-L2) — never from the first zip entry: a foreign
	// .aix leading with another top-level dir (META-INF/, say)
	// used to misdirect every path below (the .so scan silently
	// dropped the extension's real libs, and resource prep
	// failed with a misleading "cannot read components.json").
	pkgDir := ""
	if i := strings.LastIndexByte(descFile.Name, '/'); i >= 0 {
		pkgDir = descFile.Name[:i]
	}
	ext.pkgDir = pkgDir
	descData, err := readZipEntry(descFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read components.json from %q: %v", aixPath, err)
	}
	descs, err := parseMITJSONArray(descData, "components.json")
	if err != nil {
		return nil, err
	}
	for _, d := range descs {
		typ, ok := nonEmptyString(d, "type")
		if !ok {
			continue
		}
		name, ok := nonEmptyString(d, "name")
		if !ok {
			name = typ
		}
		version := ""
		if v, ok := d["version"]; ok && v != nil {
			version = fmt.Sprint(v)
		}
		ext.components = append(ext.components, checkComponent{name: name, typ: typ, version: version})
	}
	if len(ext.components) == 0 {
		return nil, fmt.Errorf("%q declares no components", aixPath)
	}
	ext.label = ext.components[0].name + " test"

	// The build infos are resolved the way the descriptor is
	// (D4-L2): files/component_build_infos.json — then the
	// legacy singular — under the descriptor's package
	// directory first, falling back to the first file by
	// basename only when no such path exists. A stray
	// top-level copy listed first used to win here and make
	// apk fail (or silently build from the wrong infos) on a
	// file `aixfy check` passes.
	infoFile := apkBuildInfosEntry(zr, pkgDir)
	if infoFile == nil {
		return nil, fmt.Errorf("%q holds no component_build_infos.json — it cannot have passed `aixfy check`", aixPath)
	}
	infoData, err := readZipEntry(infoFile)
	if err != nil {
		return nil, fmt.Errorf("cannot read component_build_infos.json from %q: %v", aixPath, err)
	}
	infos, err := parseMITJSONArray(infoData, "component_build_infos.json")
	if err != nil {
		return nil, err
	}
	sub := func(s string) string { return strings.ReplaceAll(s, "%packageName%", ext.appPackage) }
	seen := func() map[string]bool { return make(map[string]bool) }
	addAll := func(dst *[]string, seenSet map[string]bool, vals []string) {
		for _, v := range vals {
			v = sub(v)
			if v == "" || seenSet[v] {
				continue
			}
			seenSet[v] = true
			*dst = append(*dst, v)
		}
	}
	permSeen, actSeen, recvSeen, provSeen, svcSeen := seen(), seen(), seen(), seen(), seen()
	metaSeen, actMetaSeen, featSeen, querySeen := seen(), seen(), seen(), seen()
	libSeen, assetSeen, xmlSeen := seen(), seen(), seen()
	for _, info := range infos {
		if v, ok := stringArray(info, "androidMinSdk"); ok {
			for _, s := range v {
				if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil && n > ext.minSdk {
					ext.minSdk = n
				}
			}
		}
		if v, ok := stringArray(info, "permissions"); ok {
			addAll(&ext.permissions, permSeen, v)
		}
		if v, ok := stringArray(info, "activities"); ok {
			addAll(&ext.activities, actSeen, v)
		}
		if v, ok := stringArray(info, "broadcastReceivers"); ok {
			addAll(&ext.receivers, recvSeen, v)
		}
		if v, ok := stringArray(info, "broadcastReceiver"); ok {
			// Legacy @SimpleBroadcastReceiver strings are
			// "ClassName,action1,action2,..." — MIT writes
			// them as a receiver with an intent-filter (see
			// CreateManifest); keep the raw string and let
			// the manifest writer render it the same way.
			for _, s := range v {
				s = sub(s)
				if s == "" || recvSeen["legacy:"+s] {
					continue
				}
				recvSeen["legacy:"+s] = true
				ext.receivers = append(ext.receivers, "legacy:"+s)
			}
		}
		if v, ok := stringArray(info, "contentProviders"); ok {
			addAll(&ext.providers, provSeen, v)
		}
		if v, ok := stringArray(info, "services"); ok {
			addAll(&ext.services, svcSeen, v)
		}
		if v, ok := stringArray(info, "metadata"); ok {
			addAll(&ext.metadata, metaSeen, v)
		}
		if v, ok := stringArray(info, "activityMetadata"); ok {
			addAll(&ext.activityMetadata, actMetaSeen, v)
		}
		if v, ok := stringArray(info, "features"); ok {
			for _, s := range v {
				s = sub(s)
				if s == "" {
					continue
				}
				name := apkFeatureName(s)
				if name == "" {
					continue
				}
				// Same feature twice: required=true wins,
				// like the manifest merger (and like the
				// build's own feature dedup).
				if _, dup := featSeen[name]; dup {
					if apkFeatureRequired(s) {
						for i, f := range ext.features {
							if apkFeatureName(f) == name {
								ext.features[i] = s
							}
						}
					}
					continue
				}
				featSeen[name] = true
				ext.features = append(ext.features, s)
			}
		}
		if v, ok := stringArray(info, "queries"); ok {
			addAll(&ext.queries, querySeen, v)
		}
		// D-R3: "permissionConstraints" — the extension's
		// declared constraints on its permissions (e.g.
		// WRITE_EXTERNAL_STORAGE maxSdkVersion 28). Merged
		// across components: maxSdkVersion takes the maximum
		// (MIT's MaxReducer), usesPermissionFlags are unioned.
		if v, ok := info["permissionConstraints"]; ok {
			if raw, err := json.Marshal(v); err == nil {
				var cons map[string]apkPermConstraint
				if err := json.Unmarshal(raw, &cons); err == nil {
					if ext.permConstraints == nil {
						ext.permConstraints = make(map[string]apkPermConstraint)
					}
					for perm, c := range cons {
						merged := ext.permConstraints[perm]
						if c.MaxSdkVersion > merged.MaxSdkVersion {
							merged.MaxSdkVersion = c.MaxSdkVersion
						}
						merged.UsesPermissionFlags = apkUnionPermissionFlags(merged.UsesPermissionFlags, c.UsesPermissionFlags)
						ext.permConstraints[perm] = merged
					}
				}
			}
		}
		// D-R2: "conditionals" — entries that only apply when
		// a block's condition holds in a real project. The
		// test APK has no project to evaluate against, so the
		// components are dropped and the permissions are kept
		// — and both choices are recorded here for the loud
		// warning (see apkConditionalWarning), never silently.
		if v, ok := info["conditionals"]; ok {
			if raw, err := json.Marshal(v); err == nil {
				var cond apkConditionals
				if err := json.Unmarshal(raw, &cond); err == nil {
					apkCollectConditionals(ext, cond)
				}
			}
		}
		if v, ok := stringArray(info, "libraries"); ok {
			addAll(&ext.libraries, libSeen, v)
		}
		if v, ok := stringArray(info, "assets"); ok {
			addAll(&ext.assets, assetSeen, v)
		}
		if v, ok := stringArray(info, "xmls"); ok {
			for _, s := range v {
				if s == "" || xmlSeen[s] {
					continue
				}
				xmlSeen[s] = true
				ext.xmls = append(ext.xmls, s)
			}
		}
	}
	sort.Strings(ext.libraries)
	// D-R2: only now is ext.permissions complete, so only now
	// can the conditional permissions be split into included
	// and dropped.
	apkPartitionConditionalPerms(ext)
	// Custom permissions: any permission the app uses that
	// lives under its own package must be DECLARED in the
	// manifest, or components naming it in android:permission
	// never resolve — collect them from the uses-permission
	// list and from android:permission="..." attributes in the
	// fragments.
	customSeen := make(map[string]bool)
	permAttr := regexp.MustCompile(`android:permission\s*=\s*"([^"]+)"`)
	collectCustom := func(s string) {
		for _, m := range permAttr.FindAllStringSubmatch(s, -1) {
			if strings.HasPrefix(m[1], ext.appPackage+".") && !customSeen[m[1]] {
				customSeen[m[1]] = true
				ext.customPermissions = append(ext.customPermissions, m[1])
			}
		}
	}
	for _, p := range ext.permissions {
		if strings.HasPrefix(p, ext.appPackage+".") && !customSeen[p] {
			customSeen[p] = true
			ext.customPermissions = append(ext.customPermissions, p)
		}
	}
	for _, frags := range [][]string{ext.activities, ext.receivers, ext.providers, ext.services} {
		for _, f := range frags {
			collectCustom(f)
		}
	}
	sort.Strings(ext.customPermissions)
	// Native libraries ship in the .aix at
	// <package>/files/<abi>/<name>.so — find them by listing
	// the zip, not by trusting any build-info key.
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".so") {
			continue
		}
		parts := strings.Split(f.Name, "/")
		var abi, name string
		switch {
		case pkgDir != "" && len(parts) == 4 && parts[0] == pkgDir && parts[1] == "files":
			abi, name = parts[2], parts[3]
		case pkgDir == "" && len(parts) == 3 && parts[0] == "files":
			// A top-level descriptor: the libs sit at
			// files/<abi>/<name>.so with no package dir.
			abi, name = parts[1], parts[2]
		default:
			continue
		}
		if !apkKnownABIs[abi] {
			// D-R9: an ABI the test APK does not ship (e.g.
			// armeabi) — the library is dropped below, and
			// the drop is recorded here so it is loud, not
			// silent (see also finishApkAar for AAR jni/).
			ext.warnings = append(ext.warnings, fmt.Sprintf("the .aix ships native library files/%s/%s, but ABI %s is not one the test APK ships (arm64-v8a, armeabi-v7a, x86, x86_64) — the library is dropped from the test APK", abi, name, abi))
			continue
		}
		ext.nativeLibs = append(ext.nativeLibs, apkNativeLib{abi: abi, name: name, zipPath: f.Name})
	}
	sort.Slice(ext.nativeLibs, func(i, j int) bool {
		if ext.nativeLibs[i].abi != ext.nativeLibs[j].abi {
			return ext.nativeLibs[i].abi < ext.nativeLibs[j].abi
		}
		return ext.nativeLibs[i].name < ext.nativeLibs[j].name
	})
	return ext, nil
}

// apkFeatureHasGlEsVersion reports whether a <uses-feature>
// fragment carries android:glEsVersion. Together with
// apkFeatureName it decides validity (D-R6): aapt2 forbids
// android:name and android:glEsVersion in the same
// <uses-feature>, so a fragment carrying both can never link.
func apkFeatureHasGlEsVersion(fragment string) bool {
	return regexp.MustCompile(`android:glEsVersion\s*=\s*"[^"]*"`).MatchString(fragment)
}

// apkFeatureInvalid reports whether a <uses-feature> fragment
// can never produce a working app: it names a feature AND
// declares a GL ES version, which aapt2 rejects at link time
// ("cannot define both android:name and android:glEsVersion").
// A glEsVersion-only fragment (no name) is the valid OpenGL ES
// requirement form and passes.
func apkFeatureInvalid(fragment string) bool {
	return apkFeatureName(fragment) != "" && apkFeatureHasGlEsVersion(fragment)
}

// apkUnionPermissionFlags unions two usesPermissionFlags values
// (D-R3): flag names split on "," or "|", deduped, sorted, and
// joined with "|" — the separator Android's manifest uses for
// flag lists. Either side may be empty.
func apkUnionPermissionFlags(a, b string) string {
	seen := make(map[string]bool)
	var out []string
	for _, v := range []string{a, b} {
		for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == '|' }) {
			f = strings.TrimSpace(f)
			if f != "" && !seen[f] {
				seen[f] = true
				out = append(out, f)
			}
		}
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

// apkCollectConditionals records one build-info entry's
// "conditionals" on ext (D-R2). Block names are visited in
// sorted order and entries deduped, so the warning is stable
// no matter how many components repeat the same conditional.
func apkCollectConditionals(ext *apkExt, cond apkConditionals) {
	seen := func(list []string, s string) bool {
		for _, e := range list {
			if e == s {
				return true
			}
		}
		return false
	}
	sortedKeys := func(m map[string][]string) []string {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return keys
	}
	addDropped := func(kind string, frags map[string][]string) {
		for _, block := range sortedKeys(frags) {
			for _, f := range frags[block] {
				s := fmt.Sprintf("%s for block %q: %s", kind, block, apkCondenseFragment(f))
				if !seen(ext.conditionalDropped, s) {
					ext.conditionalDropped = append(ext.conditionalDropped, s)
				}
			}
		}
	}
	addDropped("conditional receiver", cond.BroadcastReceivers)
	addDropped("conditional service", cond.Services)
	addDropped("conditional content provider", cond.ContentProviders)
	addDropped("conditional query", cond.Queries)
	// Permissions are recorded as (block, permission) pairs
	// here and partitioned later (apkPartitionConditionalPerms),
	// once every component's top-level permissions are known:
	// only a conditional permission the extension also declares
	// unconditionally reaches the manifest.
	for _, block := range sortedKeys(cond.Permissions) {
		for _, p := range cond.Permissions[block] {
			pair := apkConditionalPerm{block: block, perm: p}
			found := false
			for _, e := range ext.conditionalPermPairs {
				if e == pair {
					found = true
					break
				}
			}
			if !found {
				ext.conditionalPermPairs = append(ext.conditionalPermPairs, pair)
			}
		}
	}
	if len(cond.PermissionConstraints) > 0 {
		blocks := make([]string, 0, len(cond.PermissionConstraints))
		for b := range cond.PermissionConstraints {
			blocks = append(blocks, b)
		}
		sort.Strings(blocks)
		for _, b := range blocks {
			if !seen(ext.conditionalConstraintBlocks, b) {
				ext.conditionalConstraintBlocks = append(ext.conditionalConstraintBlocks, b)
			}
		}
	}
}

// apkConditionalPerm is one conditional permission: the
// permission name and the block whose condition guards it.
type apkConditionalPerm struct {
	block string
	perm  string
}

// apkPartitionConditionalPerms splits the recorded conditional
// permissions into the ones the test APK includes (the
// extension also declares them in its top-level permissions,
// so they reach the manifest) and the ones it leaves out (they
// sit only in the conditionals object). It runs after the
// build-info loop, when ext.permissions is complete.
func apkPartitionConditionalPerms(ext *apkExt) {
	inPerms := make(map[string]bool, len(ext.permissions))
	for _, p := range ext.permissions {
		inPerms[p] = true
	}
	for _, pair := range ext.conditionalPermPairs {
		s := fmt.Sprintf("%s (block %q)", pair.perm, pair.block)
		if inPerms[pair.perm] {
			ext.conditionalPermissions = append(ext.conditionalPermissions, s)
		} else {
			ext.conditionalPermissionsDropped = append(ext.conditionalPermissionsDropped, s)
		}
	}
	ext.conditionalPermPairs = nil
}

// apkCondenseFragment shortens a manifest fragment to one line
// for a warning: the first line, trimmed, cut to 120 characters.
func apkCondenseFragment(f string) string {
	f = strings.TrimSpace(f)
	if i := strings.IndexByte(f, '\n'); i >= 0 {
		f = strings.TrimSpace(f[:i])
	}
	if len(f) > 120 {
		f = f[:117] + "..."
	}
	return f
}

// apkConditionalWarning renders the loud warning for the
// conditional entries (D-R2), or "" when the .aix declares
// none: the test APK drops every conditional component, includes
// the conditional permissions the extension also declares
// unconditionally, and drops the rest, because there is no
// project to evaluate the conditions against — a MIT app build
// includes each entry only when its block's condition holds, so
// the test APK is not the app the Designer would build.
func apkConditionalWarning(ext *apkExt) string {
	if len(ext.conditionalDropped) == 0 && len(ext.conditionalPermissions) == 0 && len(ext.conditionalPermissionsDropped) == 0 && len(ext.conditionalConstraintBlocks) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("WARNING: this extension declares conditional manifest entries, and the test APK cannot evaluate their conditions — there is no project to check them against:\n")
	for _, s := range ext.conditionalDropped {
		fmt.Fprintf(&b, "  - %s — DROPPED from the test manifest (a MIT app build includes it only when the block's condition holds)\n", s)
	}
	for _, s := range ext.conditionalPermissions {
		fmt.Fprintf(&b, "  - conditional permission %s — INCLUDED in the test manifest unconditionally (a MIT app build includes it only when the block's condition holds)\n", s)
	}
	for _, s := range ext.conditionalPermissionsDropped {
		fmt.Fprintf(&b, "  - conditional permission %s — DROPPED from the test manifest (it is only in the conditionals, not in the extension's permissions, so it never reaches the manifest)\n", s)
	}
	for _, block := range ext.conditionalConstraintBlocks {
		fmt.Fprintf(&b, "  - conditional permission constraints for block %q — NOT APPLIED (a MIT app build applies them only when the block's condition holds)\n", block)
	}
	b.WriteString("  The test APK therefore requests permissions whose condition may be false while omitting receivers/services whose condition may be true — it is not the app the Designer would build.")
	return b.String()
}

// apkFeatureName pulls the android:name out of a <uses-feature>
// fragment, for dedup. Empty when the fragment names nothing.
func apkFeatureName(fragment string) string {
	m := regexp.MustCompile(`android:name\s*=\s*"([^"]+)"`).FindStringSubmatch(fragment)
	if m == nil {
		return ""
	}
	return m[1]
}

// apkFeatureRequired reports whether a <uses-feature> fragment
// declares android:required="true" (absent counts as true,
// like the merger — but a fragment that says false must not
// override one that says true).
func apkFeatureRequired(fragment string) bool {
	m := regexp.MustCompile(`android:required\s*=\s*"([^"]+)"`).FindStringSubmatch(fragment)
	if m == nil {
		return true
	}
	return strings.EqualFold(m[1], "true")
}

// apkSlugFromAixName derives the test-app slug from the .aix
// file name: lowercase it, then encode every character that
// could collapse two names into one — a dot becomes "_d", a
// hyphen "_h", an underscore "__" (so a literal "_d" or "_h" in
// a name can never masquerade as an encoded dot or hyphen), and
// anything else outside [a-z0-9] becomes "_x" plus six hex
// digits — and make sure it starts with a letter, so
// "com.example.props.proptest-v1.0.aix" becomes
// "com_dexample_dprops_dproptest_hv1_d0" and the app package
// is aixfy.test.com_dexample_dprops_dproptest_hv1_d0.
// The FULL name is the slug, not just the last segment: two
// extensions whose file names share a trailing segment
// (com.example.props.proptest-v1.0.aix vs
// com.other.proptest-v2.0.aix) used to map to the same slug,
// package and output file, silently overwriting each other's
// test APK — and the old derivation made it worse, stripping a
// "-v<digit>" suffix and deleting all dots, so com.example.x vs
// comexample.x and foo-v2.aix vs foo.aix collided too. Nothing
// is stripped or deleted now: the version suffix stays (it
// distinguishes two files), and the encoding is injective, so
// distinct .aix names always map to distinct slugs, packages,
// work dirs and output files. (Slugs change shape with this: a
// test APK built before reinstalls as a separate app, since its
// package differs — uninstall the old one if it lingers.)
func apkSlugFromAixName(base string) string {
	base = strings.TrimSuffix(base, ".aix")
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.':
			b.WriteString("_d")
		case r == '-':
			b.WriteString("_h")
		case r == '_':
			b.WriteString("__")
		default:
			fmt.Fprintf(&b, "_x%06x", r)
		}
	}
	slug := b.String()
	if slug == "" {
		return "ext"
	}
	if slug[0] >= '0' && slug[0] <= '9' {
		slug = "ext" + slug
	}
	return slug
}

// apkPackageFromAixName derives the test app's Android package
// suffix from the .aix file name: the dotted extension package
// stays dotted — "com.riaddeveloper.devicetools.aix" becomes
// com.riaddeveloper.devicetools, so the app package reads
// aixfy.test.com.riaddeveloper.devicetools — because dots are
// legal package separators and the encoded slug
// (com_driaddeveloper_ddevicetools) only ever looked mangled.
// Every other character uses the slug's encoding, so the mapping
// stays injective: a hyphen is "_h", an underscore "__", anything
// else outside [a-z0-9] is "_x" plus six hex digits. One
// exception: a dot is encoded as "_d" when the segment after it
// does not start with a letter — a dot before a digit ("-v1.0")
// would otherwise leave a digit-leading segment, which Android
// forbids. A leading digit is prefixed with "ext", like the slug.
// If any segment still would not start with a letter (a name
// starting with "_" or "-", say), the whole name falls back to
// the encoded slug — today's exact shape for such names.
func apkPackageFromAixName(base string) string {
	base = strings.TrimSuffix(base, ".aix")
	runes := []rune(strings.ToLower(base))
	var b strings.Builder
	for i, r := range runes {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == '.':
			if i+1 < len(runes) && runes[i+1] >= 'a' && runes[i+1] <= 'z' {
				b.WriteRune('.')
			} else {
				b.WriteString("_d")
			}
		case r == '-':
			b.WriteString("_h")
		case r == '_':
			b.WriteString("__")
		default:
			fmt.Fprintf(&b, "_x%06x", r)
		}
	}
	pkg := b.String()
	if pkg == "" {
		return "ext"
	}
	if pkg[0] >= '0' && pkg[0] <= '9' {
		pkg = "ext" + pkg
	}
	for _, seg := range strings.Split(pkg, ".") {
		if seg == "" || seg[0] < 'a' || seg[0] > 'z' {
			return apkSlugFromAixName(base)
		}
	}
	return pkg
}

// apkToolTimeout caps a single external-tool invocation in the
// APK pipeline (D-R8): javac, D8, aapt2, zipalign, apksigner,
// keytool (via its main class — see ensureApkKeystore). The pipeline already knows this failure class — the
// CMake runner got the same 30-minute cap (runCMakeTimeout) —
// but runTool ran with no deadline at all, so a hung D8 or
// aapt2 hung `aixfy apk` forever with no output and no recovery.
// 30 minutes is far above any healthy run (the slowest observed
// sandbox run took ~5.6 minutes end to end, D8 alone over 2),
// so a timeout here means the tool really is stuck, and the
// error says so instead of looking like a slow build. A var, not
// a const, so the test can shrink it to prove the timeout fires.
var apkToolTimeout = 30 * time.Minute

type apkTools struct {
	javaHome   string
	javac      string
	java       string
	androidJar string
	d8Jar      string
	aapt2      string
	zipalign   string
	// goZipalign, when set, means no zipalign binary was found
	// and the pipeline aligns + verifies with the pure-Go
	// aligner in zipalign.go instead (see locateApkTools):
	// Android only — on desktop a missing zipalign still fails
	// loudly, because the SDK build-tools are installable there.
	goZipalign bool
	// apksignerJar is build-tools/<ver>/lib/apksigner.jar (run
	// with java -jar); apksignerScript is the apksigner wrapper
	// (needs java on PATH) and is only used when the jar is
	// absent. At least one must be set.
	apksignerJar    string
	apksignerScript string
	runtimeJar      string
	kawaJar         string
	supportJars     []string
}

// locateApkTools resolves every tool the pipeline needs, failing
// loudly on the first missing one — naming the tool, where it
// was looked for, and where it comes from — so a machine without
// the Android SDK build-tools never gets a fake success.
func locateApkTools(fs *services.FileService, lib *services.LibService) (*apkTools, error) {
	return locateApkToolsForGOOS(fs, lib, runtime.GOOS)
}

// locateApkToolsForGOOS is locateApkTools parameterised by GOOS
// (same pattern as findBuildToolsPathForGOOS): the Android
// zipalign fallback below is unit-testable on desktop, where
// runtime.GOOS never says android.
func locateApkToolsForGOOS(fs *services.FileService, lib *services.LibService, goos string) (*apkTools, error) {
	t := &apkTools{}
	javaHome, err := fs.JavaHomeDir()
	if err != nil {
		return nil, fmt.Errorf("no JDK found (%v) — the test APK needs javac and java: install a JDK 17+ and set JAVA_HOME to it, or put java on PATH", err)
	}
	t.javaHome = javaHome
	exeSuffix := ""
	if goos == "windows" {
		exeSuffix = ".exe"
	}
	// javac runs through the JVM bridge on Android (fs.JavacExe —
	// the runner; the bundled <jdk>/bin/javac is a files-dir binary
	// the app cannot exec) and is the real javac elsewhere. The
	// existence check still stats the bundled javac: it proves a
	// full JDK is present, but that path is never executed.
	if _, err := os.Stat(filepath.Join(javaHome, "bin", "javac"+exeSuffix)); err != nil {
		return nil, fmt.Errorf("no javac in the JDK at %q — the test APK compiles its test screen with javac: install a full JDK (not a JRE)", javaHome)
	}
	t.javac = fs.JavacExe()
	if t.javac == "" {
		return nil, fmt.Errorf("no JVM bridge (jvm-runner) found — the test APK compiles its test screen with javac through the runner: reinstall the app so the bundle contains the runner")
	}
	t.java = fs.JavaExe()
	if t.java == "" {
		return nil, fmt.Errorf("no java executable found for the JDK at %q — the test APK runs D8 and apksigner with java", javaHome)
	}
	androidJar, err := lib.AndroidJarPath()
	if err != nil {
		return nil, fmt.Errorf("no android.jar found (%v) — the test APK compiles against the bundled Android SDK: restore platform/android-36/android.jar from git", err)
	}
	t.androidJar = androidJar
	d8Jar, err := lib.R8Jar()
	if err != nil {
		return nil, fmt.Errorf("no D8 jar found (%v) — the test APK dexes with the bundled D8: restore optimizers/r8/d8.jar from git", err)
	}
	t.d8Jar = d8Jar
	runtimeJar, err := fs.ResolveFilePath("runtime", "AndroidRuntime.jar")
	if err != nil {
		return nil, fmt.Errorf("no runtime/AndroidRuntime.jar found — the test APK dexes the App Inventor runtime into the app: restore runtime/AndroidRuntime.jar from git")
	}
	t.runtimeJar = runtimeJar
	kawaJar, err := fs.ResolveFilePath("runtime", "kawa-1.11-modified.jar")
	if err != nil {
		return nil, fmt.Errorf("no runtime/kawa-1.11-modified.jar found — the test APK dexes the kawa runtime MIT's apps run on: restore it from git")
	}
	t.kawaJar = kawaJar
	for _, name := range apkSupportJars {
		p, err := fs.ResolveFilePath("runtime", name)
		if err != nil {
			return nil, fmt.Errorf("no runtime/%s found — the test APK dexes MIT's support jars into the app: restore it from git", name)
		}
		t.supportJars = append(t.supportJars, p)
	}
	if aapt2, err := findBuildToolsBinary(fs, "aapt2", goos); err != nil {
		return nil, err
	} else {
		t.aapt2 = aapt2
	}
	if zipalign, err := findBuildToolsBinary(fs, "zipalign", goos); err != nil {
		// Android only: no Termux package ships a zipalign
		// binary (verified against the termux-main Packages
		// file: aapt2, android-tools and apksigner carry no
		// zipalign, and no zipalign package exists), and the
		// app bundles no build-tools/ — so `aixfy apk` could
		// never run on the phone while the external tool was
		// required. Fall back to the pure-Go aligner in
		// zipalign.go, already proven by the command that
		// ships the app itself aligned with it. Desktop keeps
		// the loud failure: a missing zipalign there means
		// the SDK build-tools are not installed.
		if goos == "android" {
			t.goZipalign = true
		} else {
			return nil, err
		}
	} else {
		t.zipalign = zipalign
	}
	// apksigner: the jar first (java -jar needs no java on
	// PATH), the wrapper script as fallback on desktop only. On
	// Android the script is unusable — the Termux one execs PATH
	// java, which does not exist in the app — so a missing jar
	// fails loudly here instead of dying at sign time.
	if jar, err := findBuildToolsJar(fs, "apksigner.jar", goos); err == nil {
		t.apksignerJar = jar
	} else if goos != "android" {
		if script, err2 := findBuildToolsBinary(fs, "apksigner", goos); err2 == nil {
			t.apksignerScript = script
		} else {
			return nil, err
		}
	} else {
		return nil, err
	}
	return t, nil
}

// buildToolsExeName is the file name of a build-tools binary on
// this OS: apksigner ships as apksigner.bat on Windows (the rest
// are .exe there), plain names elsewhere.
func buildToolsExeName(tool, goos string) string {
	if goos == "windows" {
		if tool == "apksigner" {
			return "apksigner.bat"
		}
		return tool + ".exe"
	}
	return tool
}

// defaultHomeSDKRoot is the Android Studio default SDK root on
// Linux, ~/Android/Sdk — read from the user home, never a
// hardcoded /home/... prefix, so it follows the user no matter
// where their profile lives. A stock Studio install sets no
// ANDROID_HOME, so without this probe a default install is
// invisible to build-tools/aidl discovery — the exact gap the
// Windows (%LOCALAPPDATA%\Android\Sdk) and macOS
// (~/Library/Android/sdk) probes were added to fix. It lives
// here, not in native.go next to those two, because this batch
// (M8R4-01) may only touch apk.go/aidl.go/doctor.go; NDK
// discovery already probes this same root unconditionally (see
// findNDKWithPathForGOOS). "" when the home directory cannot be
// resolved.
func defaultHomeSDKRoot() string {
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, "Android", "Sdk")
	}
	return ""
}

// findBuildToolsBinary locates a binary from the Android SDK
// build-tools — the same probe order as findAidlTool: the SDK
// from ANDROID_HOME/ANDROID_SDK_ROOT, then aixfy's bundled-SDK
// location (~/workspace/tools/android-sdk, the same root NDK
// discovery probes), then the Android Studio default SDK root
// (~/Android/Sdk on Linux, %LOCALAPPDATA%\Android\Sdk on
// Windows, ~/Library/Android/sdk on macOS), then PATH, then a
// bundled build-tools/ in the tool tree. The highest build-tools
// version wins. A missing tool fails loudly naming every place
// checked and how to install it.
func findBuildToolsBinary(fs *services.FileService, tool, goos string) (string, error) {
	return findBuildToolsPathForGOOS(fs, tool, goos, false)
}

// findBuildToolsJar locates a jar under build-tools/<ver>/lib/
// (apksigner.jar) with the same probes as the binaries.
func findBuildToolsJar(fs *services.FileService, jar, goos string) (string, error) {
	return findBuildToolsPathForGOOS(fs, jar, goos, true)
}

func findBuildToolsPathForGOOS(fs *services.FileService, name, goos string, isJar bool) (string, error) {
	exeName := name
	if !isJar {
		exeName = buildToolsExeName(name, goos)
	}
	what := "the `" + name + "` tool"
	if isJar {
		what = "the `" + name + "` jar"
	}
	// Android (D-R4): no SDK build-tools exist on the phone, and
	// the ANDROID_HOME / ANDROID_SDK_ROOT probes below mean
	// nothing in the app — the old code skipped them, then
	// printed advice (sdkmanager, ANDROID_HOME) that cannot work
	// on Android at all. Like findAidlToolForGOOS, the only
	// sources here are a bundled build-tools/ in the tool tree
	// (checked FIRST, so the app's own copy wins over a stale
	// PATH entry) and PATH (a Termux-style install) — and the
	// failure says so honestly instead of misdirecting the user
	// to desktop tooling.
	if goos == "android" {
		// AIXFY_AAPT2 first, aapt2 only: the app sets it to
		// <nativeLibraryDir>/libaapt2.so (TermuxSetup.env()),
		// the native-lib seam aapt2 ships through — Android 10+
		// only lets an app exec from nativeLibraryDir, so the
		// files-dir / PATH copies are unusable there. The file
		// must exist and be executable; anything else (unset,
		// missing, non-executable — e.g. a build that did not
		// ship libaapt2.so) falls through to the probes below
		// instead of failing here.
		if name == "aapt2" && !isJar {
			if p := strings.TrimSpace(os.Getenv("AIXFY_AAPT2")); p != "" {
				if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode().Perm()&0111 != 0 {
					return p, nil
				}
			}
		}
		if bundled, ok := fs.ResolveLibPath("build-tools"); ok {
			if tool := findInBuildTools(bundled, exeName, isJar); tool != "" {
				return tool, nil
			}
		}
		// Termux installs some build-tools jars outside
		// build-tools/<ver>/lib/: the apksigner package puts its
		// jar at $PREFIX/share/java/apksigner.jar (its build.sh
		// installs the SDK's lib/apksigner.jar there) and only a
		// `java -jar` wrapper script at $PREFIX/bin/apksigner.
		// LookPath("apksigner.jar") never matches that location,
		// so probe it directly — the jar is the only usable form
		// on the phone (the script execs PATH java, which does
		// not exist in the app), and it runs through the runner
		// like every other jar. PREFIX is set by TermuxSetup.env()
		// in the app and by Termux itself.
		if isJar {
			if prefix := strings.TrimSpace(os.Getenv("PREFIX")); prefix != "" {
				jar := filepath.Join(prefix, "share", "java", name)
				if _, err := os.Stat(jar); err == nil {
					return jar, nil
				}
			}
		}
		if tool, err := exec.LookPath(exeName); err == nil {
			return tool, nil
		}
		checked := "the app's bundled build-tools, $PREFIX/share/java for jars, and PATH"
		if name == "aapt2" && !isJar {
			checked = "AIXFY_AAPT2, the app's bundled build-tools, and PATH"
		}
		return "", fmt.Errorf("%s was not found on this phone (checked %s) — on Android there is no sdkmanager and ANDROID_HOME is ignored, so the test APK needs build-tools bundled with the app or on PATH: build the test APK on desktop, or wait for a later phase that ships native build-tools with the app", what, checked)
	}
	checked := []string{}
	if goos != "android" {
		for _, envName := range []string{"ANDROID_HOME", "ANDROID_SDK_ROOT"} {
			if sdkRoot := strings.TrimSpace(os.Getenv(envName)); sdkRoot != "" {
				checked = append(checked, envName+"="+sdkRoot)
				if tool := findInBuildTools(filepath.Join(sdkRoot, "build-tools"), exeName, isJar); tool != "" {
					return tool, nil
				}
			}
		}
		// Aixfy's bundled-SDK location (~/workspace/tools/
		// android-sdk) — the same root NDK discovery probes
		// (findNDKWithPathForGOOS) and doctor's knownSDKRoots
		// lists. Without this step the build-tools in that SDK
		// were invisible while its NDK was found, so doctor
		// warned "aapt2 not found" with a working aapt2 sitting
		// in the same SDK root. Probed on every desktop OS,
		// like the NDK does.
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			sdkRoot := filepath.Join(home, "workspace", "tools", "android-sdk")
			checked = append(checked, "bundled-SDK="+sdkRoot)
			if tool := findInBuildTools(filepath.Join(sdkRoot, "build-tools"), exeName, isJar); tool != "" {
				return tool, nil
			}
		}
		// M8R4-01: the Android Studio default SDK root
		// (~/Android/Sdk) — the same root NDK discovery already
		// probes (findNDKWithPathForGOOS). A stock Studio
		// install on Linux sets no ANDROID_HOME, so without
		// this probe a default install's build-tools were
		// invisible and `aixfy apk` failed with "aapt2 not
		// found" while the tools sat right there. Probed on
		// every desktop OS, like the NDK does — a ~/Android/Sdk
		// on Windows/macOS is unusual but harmless to check.
		if sdkRoot := defaultHomeSDKRoot(); sdkRoot != "" {
			checked = append(checked, "~/Android/Sdk="+sdkRoot)
			if tool := findInBuildTools(filepath.Join(sdkRoot, "build-tools"), exeName, isJar); tool != "" {
				return tool, nil
			}
		}
		if goos == "windows" {
			if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" {
				checked = append(checked, "LOCALAPPDATA="+sdkRoot)
				if tool := findInBuildTools(filepath.Join(sdkRoot, "build-tools"), exeName, isJar); tool != "" {
					return tool, nil
				}
			}
		}
		// macOS default SDK root (~/Library/Android/sdk) — same
		// reason as Windows: a stock Studio install sets no
		// ANDROID_HOME, so this is the only way a default
		// install is found.
		if goos == "darwin" {
			if sdkRoot := defaultDarwinSDKRoot(); sdkRoot != "" {
				checked = append(checked, "~/Library/Android/sdk="+sdkRoot)
				if tool := findInBuildTools(filepath.Join(sdkRoot, "build-tools"), exeName, isJar); tool != "" {
					return tool, nil
				}
			}
		}
	}
	if tool, err := exec.LookPath(exeName); err == nil {
		return tool, nil
	}
	checked = append(checked, "PATH")
	if bundled, ok := fs.ResolveLibPath("build-tools"); ok {
		checked = append(checked, bundled)
		if tool := findInBuildTools(bundled, exeName, isJar); tool != "" {
			return tool, nil
		}
	}
	return "", fmt.Errorf("%s was not found (checked: %s) — the test APK needs the Android SDK build-tools: install them with `sdkmanager \"build-tools;36.0.0\"` (or Android Studio's SDK Manager) and set ANDROID_HOME to the SDK root, or put `%s` on PATH", what, strings.Join(checked, ", "), exeName)
}

// findInBuildTools returns the tool from the highest versioned
// directory under a build-tools root, or "" when none holds it.
// Version directories sort numerically ("36.0.0" beats "35.0.0"),
// reusing the aidl version comparison.
func findInBuildTools(buildToolsDir, exeName string, isJar bool) string {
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
		var candidate string
		if isJar {
			candidate = filepath.Join(buildToolsDir, v, "lib", exeName)
		} else {
			candidate = filepath.Join(buildToolsDir, v, exeName)
		}
		if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
			return candidate
		}
	}
	return ""
}

// runTool runs an external tool, capturing its combined output.
// On failure the error carries the tail of the output (last 30
// lines) so the real cause is visible instead of a bare
// "exit status 1". extraEnv is appended to the environment.
// A hung tool is killed after apkToolTimeout (D-R8) and the error
// says it timed out, so a stuck D8/aapt2/apksigner is
// distinguishable from a slow one.
func runTool(exe string, args []string, extraEnv []string) error {
	return runToolEnv(exe, args, append(os.Environ(), extraEnv...))
}

// runToolEnv is runTool with a fully-built environment — the
// caller owns the merge. Used by runAapt2, where LD_LIBRARY_PATH
// must be REPLACED (the loader reads the first entry it sees),
// not appended as a second entry that would silently lose.
func runToolEnv(exe string, args []string, env []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), apkToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = utils.SanitizeTmpEnv(env)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%s timed out after %s — the tool produced no result in that time and was killed; it may be hung (a healthy run finishes well inside this limit)", filepath.Base(exe), apkToolTimeout)
	}
	if err != nil {
		return fmt.Errorf("%s failed: %v\n%s", filepath.Base(exe), err, tailLines(string(out), 30))
	}
	return nil
}

// runToolOutput is runTool, but returns the combined output on
// success (for tools whose output is parsed, like aapt2 dump).
func runToolOutput(exe string, args []string, extraEnv []string) (string, error) {
	return runToolOutputEnv(exe, args, append(os.Environ(), extraEnv...))
}

// runToolOutputEnv is runToolOutput with a fully-built
// environment (see runToolEnv).
func runToolOutputEnv(exe string, args []string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), apkToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = utils.SanitizeTmpEnv(env)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("%s timed out after %s — the tool produced no result in that time and was killed; it may be hung (a healthy run finishes well inside this limit)", filepath.Base(exe), apkToolTimeout)
	}
	if err != nil {
		return "", fmt.Errorf("%s failed: %v\n%s", filepath.Base(exe), err, tailLines(string(out), 30))
	}
	return string(out), nil
}

// apkAapt2LibsDir returns the dir holding aapt2's shared-library
// closure on the phone, from AIXFY_AAPT2_LIBS (set by
// TermuxSetup.env() to <filesDir>/usr/lib/aapt2), or "" when unset
// (desktop, or an app build from before the seam).
func apkAapt2LibsDir() string {
	return strings.TrimSpace(os.Getenv("AIXFY_AAPT2_LIBS"))
}

// apkAapt2Env returns the environment for an aapt2 child: the
// ambient environment with LD_LIBRARY_PATH replaced by the aapt2
// libs dir first and the previous value after it (so the prefix
// lib dir still resolves libz and friends), plus javaEnv. When
// the libs dir is unset (desktop) it is the plain environment
// and nothing changes. Only aapt2 runs get this — every other
// child keeps the ambient LD_LIBRARY_PATH untouched, so the
// proven JVM-runner path never sees a new library dir.
func apkAapt2Env(javaEnv []string) []string {
	dir := apkAapt2LibsDir()
	if dir == "" {
		return append(os.Environ(), javaEnv...)
	}
	ld := dir
	if ambient := os.Getenv("LD_LIBRARY_PATH"); ambient != "" {
		ld += ":" + ambient
	}
	env := []string{}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "LD_LIBRARY_PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "LD_LIBRARY_PATH="+ld)
	return append(env, javaEnv...)
}

// runAapt2 runs aapt2 with apkAapt2Env (see above): compile,
// link, and dump badging all need the closure on the phone.
// runAapt2Output is runAapt2, but returns the combined output.
func runAapt2(exe string, args []string, javaEnv []string) error {
	return runToolEnv(exe, args, apkAapt2Env(javaEnv))
}

func runAapt2Output(exe string, args []string, javaEnv []string) (string, error) {
	return runToolOutputEnv(exe, args, apkAapt2Env(javaEnv))
}

// alignApk aligns the unsigned APK: the platform zipalign when
// one was resolved, else the pure-Go aligner (zipAlignFile) —
// see locateApkTools: on Android no zipalign binary exists at
// all, so the Go aligner is the only way `aixfy apk` runs there.
// The Go aligner produces the same 4-byte alignment (16 KB for
// stored .so files) as `zipalign -f 4`, and it is already proven
// by the command that ships the app itself aligned with it.
func alignApk(tools *apkTools, unsignedApk, alignedApk string, javaEnv []string) error {
	if tools.goZipalign {
		return zipAlignFile(unsignedApk, alignedApk)
	}
	return runTool(tools.zipalign, []string{"-f", "4", unsignedApk, alignedApk}, javaEnv)
}

func tailLines(s string, n int) string {
	// A JVM tool failure (apksigner) must not dump its stack
	// trace into the error: frames are stripped outside
	// -v/--verbose, the cause lines stay (see failureTail).
	if !verboseFlag {
		s, _ = utils.StripStackTraceLines(s)
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// apkJavaEnv returns the environment additions for a java run:
// java's temp dir under the work dir (the sandbox /tmp is a
// 512 MB tmpfs and nearly full) and java on PATH (the apksigner
// wrapper script needs it).
func apkJavaEnv(tools *apkTools, workDir string) []string {
	tmpDir := filepath.Join(workDir, "tmp")
	_ = os.MkdirAll(tmpDir, 0755)
	path := filepath.Join(tools.javaHome, "bin") + string(os.PathListSeparator) + os.Getenv("PATH")
	return []string{
		"PATH=" + path,
		"TMPDIR=" + tmpDir,
	}
}

// apkJavaArgs prefixes a java invocation with the temp-dir flag.
func apkJavaArgs(tools *apkTools, workDir string, args ...string) []string {
	tmpDir := filepath.Join(workDir, "tmp")
	_ = os.MkdirAll(tmpDir, 0755)
	out := []string{"-Djava.io.tmpdir=" + tmpDir}
	return append(out, args...)
}

// buildApk runs the whole pipeline inside workDir and writes
// the finished APK (default out/<name>-test.apk, or --output).
// Every step fails loudly with the step and the tool named;
// nothing here ever claims an APK exists when one was not
// produced.
// apkStepLog prints one line per build phase — step number,
// name, elapsed so far — so a long APK build (aapt2, D8,
// signing, verification: minutes on a phone) never sits silent
// between "Building..." and the result. Shared by `aixfy apk`
// and the hidden APK-packaging pipeline.
type apkStepLog struct {
	lgr   *services.Logger
	start time.Time
	n     int
	total int
}

func newApkStepLog(lgr *services.Logger, total int) *apkStepLog {
	if lgr == nil {
		lgr = services.NewLogger()
	}
	return &apkStepLog{lgr: lgr, start: time.Now(), total: total}
}

func (s *apkStepLog) step(name string) {
	s.n++
	s.lgr.Info(fmt.Sprintf("[%d/%d] %s (%.1fs elapsed)", s.n, s.total, name, time.Since(s.start).Seconds()))
}

func buildApk(fs *services.FileService, lgr *services.Logger, ext *apkExt, tools *apkTools, workDir string, opts apkOptions) error {
	steps := newApkStepLog(lgr, 9)
	javaEnv := apkJavaEnv(tools, workDir)

	// 1. Unpack the .aix.
	steps.step("Unpacking the .aix")
	extDir := filepath.Join(workDir, "ext")
	if err := extractApkAix(ext, extDir); err != nil {
		return err
	}
	// 2. The test screen.
	srcDir := filepath.Join(workDir, "src")
	classesDir := filepath.Join(workDir, "classes")
	if err := os.MkdirAll(classesDir, 0755); err != nil {
		return fmt.Errorf("cannot create classes dir %s: %v", classesDir, err)
	}
	screenJava, err := writeApkScreen(ext, srcDir)
	if err != nil {
		return err
	}
	// 3. AARs: explode, dedupe by package, filter duplicate
	// classes, collect res dirs, assets and jni libs — plus
	// the theme AARs (appcompat, appcompat-resources, core)
	// when the extension ships none of them, and MIT's
	// support AARs (appcompat 1.0.0, constraintlayout 1.1.3,
	// coordinatorlayout 1.0.0), whose resources the runtime
	// jars' code reads through R fields no newer AAR declares.
	steps.step("Preparing AARs")
	aars, err := prepareApkAars(fs, ext, tools, extDir, workDir)
	if err != nil {
		return err
	}
	// 4. Resources: the extension's own xmls + the two files
	// MIT always writes, then one aapt2 compile per res dir.
	resDir := filepath.Join(workDir, "res")
	steps.step("Compiling resources with aapt2")
	resZips, assetsDir, err := prepareApkResources(ext, tools, extDir, aars, resDir, workDir, javaEnv)
	if err != nil {
		return err
	}
	// 5. Manifest.
	manifestPath := filepath.Join(workDir, "AndroidManifest.xml")
	if err := os.WriteFile(manifestPath, []byte(buildApkManifest(ext)), 0644); err != nil {
		return fmt.Errorf("cannot write the test manifest %s: %v", manifestPath, err)
	}
	// 6. Compile the test screen.
	steps.step("Compiling the test screen")
	if err := compileApkScreen(ext, tools, screenJava, classesDir, aars, workDir, javaEnv); err != nil {
		return err
	}
	// 7. aapt2 link — which writes the app's R.java and the
	// app's R.txt (the final merged resource IDs, see linkApk).
	genDir := filepath.Join(workDir, "gen")
	if err := os.MkdirAll(genDir, 0755); err != nil {
		return fmt.Errorf("cannot create R.java dir %s: %v", genDir, err)
	}
	symbolsDir := filepath.Join(workDir, "symbols")
	if err := os.MkdirAll(symbolsDir, 0755); err != nil {
		return fmt.Errorf("cannot create R.txt dir %s: %v", symbolsDir, err)
	}
	symbolsFile := filepath.Join(symbolsDir, "R.txt")
	linkedApk := filepath.Join(workDir, "app.ap_")
	steps.step("Linking resources with aapt2")
	if err := linkApk(tools, manifestPath, resZips, assetsDir, linkedApk, workDir, genDir, symbolsFile, javaEnv); err != nil {
		return err
	}
	// 8. Generate one R.java per library package from its
	// AAR's R.txt, with values resolved from the app's R.txt
	// (see generateApkLibraryRClasses), then compile every
	// generated R class into the same classes dir the screen
	// went to, so D8 dexes them with it.
	steps.step("Generating R classes")
	if err := generateApkLibraryRClasses(aars, ext.appPackage, filepath.Join(symbolsDir, "R.txt"), genDir); err != nil {
		return err
	}
	if err := compileApkRClasses(tools, genDir, classesDir, javaEnv); err != nil {
		return err
	}
	// 9. D8.
	dexDir := filepath.Join(workDir, "dex")
	if err := os.MkdirAll(dexDir, 0755); err != nil {
		return fmt.Errorf("cannot create dex dir %s: %v", dexDir, err)
	}
	steps.step("Dexing with D8")
	if err := dexApk(ext, tools, classesDir, aars, dexDir, workDir, javaEnv); err != nil {
		return err
	}
	// 10. Assemble, zipalign, sign.
	unsignedApk := filepath.Join(workDir, "unsigned.apk")
	steps.step("Assembling, aligning and signing")
	if err := assembleApk(linkedApk, dexDir, ext, aars, unsignedApk); err != nil {
		return err
	}
	alignedApk := filepath.Join(workDir, "aligned.apk")
	if err := alignApk(tools, unsignedApk, alignedApk, javaEnv); err != nil {
		return fmt.Errorf("zipalign failed on the test APK: %v", err)
	}
	// The debug keystore lives OUTSIDE the per-slug work dir on
	// purpose: workDir is wiped with os.RemoveAll on every run,
	// so a keystore inside it would be regenerated each time and
	// a rebuilt test APK could never install over the previous
	// one (signature mismatch). One shared keystore under
	// .AIXFY/apk/ keeps the same signature across rebuilds.
	keystorePath := filepath.Join(fs.DotAIXFYDir(), "apk", "debug.keystore")
	if err := ensureApkKeystore(tools, keystorePath, workDir, javaEnv); err != nil {
		return err
	}
	signedApk := filepath.Join(workDir, "signed.apk")
	if err := signApk(tools, keystorePath, alignedApk, signedApk, workDir, javaEnv); err != nil {
		return err
	}
	outPath := opts.output
	if outPath == "" {
		outPath = filepath.Join(fs.Cwd, "out", ext.outBase+"-test.apk")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return fmt.Errorf("cannot create output dir %s: %v", filepath.Dir(outPath), err)
	}
	if err := copyFileBytes(signedApk, outPath); err != nil {
		return fmt.Errorf("cannot write the test APK to %s: %v", outPath, err)
	}
	// 11. Verify the finished APK — and only then report
	// success. A verification failure here means the file in
	// out/ is not a shippable test APK, so it is removed again.
	steps.step("Verifying the APK")
	if err := verifyApk(ext, tools, aars, outPath, workDir, javaEnv); err != nil {
		_ = os.Remove(outPath)
		return err
	}
	fi, _ := os.Stat(outPath)
	fmt.Printf("Test APK: %s (%s)\n", outPath, formatBytes(fi.Size()))
	fmt.Printf("  package %s, minSdk %d, targetSdk %d, %d component%s, signed (debug keystore), zipaligned\n", ext.appPackage, ext.minSdk, apkTargetSdk, len(ext.components), pluralS(len(ext.components)))
	for _, c := range ext.components {
		fmt.Printf("  %s — %s\n", c.name, c.typ)
	}
	fmt.Println("Verified: apksigner signature OK, zipalign OK, badging OK, every component class is in the dex, and every R class and R field the code reads is defined (R symbols no R.txt in the build declares are warned about above — nothing can generate them, and they are read only on paths a test app never takes).")
	fmt.Println("Not verified: installing and launching on a phone — install it and check the screen shows every component as loaded.")
	return nil
}

// extractApkAix unpacks the .aix into dir, rejecting entries
// that escape it (a zip-slip in a hand-made .aix must not write
// outside the work dir).
func extractApkAix(ext *apkExt, dir string) error {
	zr, err := zip.OpenReader(ext.aixPath)
	if err != nil {
		return fmt.Errorf("cannot open %q: %v", ext.aixPath, err)
	}
	defer zr.Close()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("cannot create %s: %v", dir, err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := filepath.Clean("/" + f.Name)
		target := filepath.Join(dir, clean)
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(os.PathSeparator)) {
			return fmt.Errorf("the .aix holds entry %q, which escapes the work dir — refusing to unpack it", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return fmt.Errorf("cannot create %s: %v", filepath.Dir(target), err)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("cannot read %q from the .aix: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("cannot read %q from the .aix: %v", f.Name, err)
		}
		if err := os.WriteFile(target, data, 0644); err != nil {
			return fmt.Errorf("cannot unpack %q: %v", f.Name, err)
		}
	}
	return nil
}

// apkJavaString escapes a string for a Java string literal.
func apkJavaString(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString("\\\\")
		case '"':
			b.WriteString("\\\"")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// apkScreenSource renders the test screen for the extension:
// Screen1 extends Form, and $define() creates one instance of
// every component and shows one Label line per component saying
// whether it loaded. A failing constructor is caught per
// component and shown, never fatal.
func apkScreenSource(ext *apkExt) string {
	var b strings.Builder
	b.WriteString("// Generated by `aixfy apk` - a one-screen test harness for the\n")
	b.WriteString("// extension. It is NOT a real App Inventor screen: no YAIL, no\n")
	b.WriteString("// blocks, no event dispatch. $define() creates one instance of\n")
	b.WriteString("// every component in the .aix and shows whether each one loaded.\n")
	fmt.Fprintf(&b, "package %s;\n\n", ext.appPackage)
	b.WriteString("import com.google.appinventor.components.runtime.ComponentContainer;\n")
	b.WriteString("import com.google.appinventor.components.runtime.Form;\n")
	b.WriteString("import com.google.appinventor.components.runtime.Label;\n\n")
	b.WriteString("public class Screen1 extends Form {\n")
	b.WriteString("  @Override\n")
	b.WriteString("  protected void $define() {\n")
	fmt.Fprintf(&b, "    Label title = new Label(this);\n    title.Text(\"%s\");\n", apkJavaString(ext.label+" - aixfy test app"))
	for _, c := range ext.components {
		fmt.Fprintf(&b, "    {\n")
		fmt.Fprintf(&b, "      Label row = new Label(this);\n")
		fmt.Fprintf(&b, "      try {\n")
		fmt.Fprintf(&b, "        Class<?> cls = Class.forName(\"%s\");\n", apkJavaString(c.typ))
		fmt.Fprintf(&b, "        cls.getConstructor(ComponentContainer.class).newInstance(this);\n")
		fmt.Fprintf(&b, "        row.Text(\"%s\");\n", apkJavaString(c.name+" ("+c.typ+"): loaded OK"))
		fmt.Fprintf(&b, "      } catch (Throwable t) {\n")
		fmt.Fprintf(&b, "        row.Text(\"%s\" + t);\n", apkJavaString(c.name+" ("+c.typ+"): FAILED - "))
		fmt.Fprintf(&b, "      }\n")
		fmt.Fprintf(&b, "    }\n")
	}
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}

// writeApkScreen writes the generated Screen1.java under
// src/<appPackage path>/ and returns its path.
func writeApkScreen(ext *apkExt, srcDir string) (string, error) {
	pkgDir := filepath.Join(srcDir, filepath.FromSlash(strings.ReplaceAll(ext.appPackage, ".", "/")))
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create screen source dir %s: %v", pkgDir, err)
	}
	path := filepath.Join(pkgDir, "Screen1.java")
	if err := os.WriteFile(path, []byte(apkScreenSource(ext)), 0644); err != nil {
		return "", fmt.Errorf("cannot write the test screen %s: %v", path, err)
	}
	return path, nil
}

// apkXmlEscape escapes text for an XML attribute value.
func apkXmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// buildApkManifest renders the test app's AndroidManifest.xml
// from the extension's build infos, mirroring MIT's
// CreateManifest: permissions, features, queries, the
// application element (MultiDexApplication, FileProvider, the
// Screen1 activity), and every manifest fragment verbatim —
// deduped across components, because every component repeats
// the same fragments and aapt2 refuses the same activity,
// receiver, provider or service twice.
func buildApkManifest(ext *apkExt) string {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	fmt.Fprintf(&b, "<manifest xmlns:android=\"http://schemas.android.com/apk/res/android\" package=\"%s\" android:versionCode=\"1\" android:versionName=\"1.0\">\n", apkXmlEscape(ext.appPackage))
	for _, f := range ext.features {
		b.WriteString("  " + strings.TrimSpace(f) + "\n")
	}
	for _, p := range ext.permissions {
		extra := ""
		if c, ok := ext.permConstraints[p]; ok {
			// D-R3: the extension's own declared constraint
			// (see CreateManifest.outputPermissionConstraints,
			// which writes the declared attributes onto the
			// <uses-permission> element). A declared
			// maxSdkVersion replaces the hardcoded 29 below —
			// writing both would put the same attribute twice
			// in one element, which aapt2 rejects — and any
			// other declared constraint (usesPermissionFlags)
			// is written too, instead of being silently lost.
			if c.MaxSdkVersion > 0 {
				extra += fmt.Sprintf(" android:maxSdkVersion=\"%d\"", c.MaxSdkVersion)
			}
			if c.UsesPermissionFlags != "" {
				extra += fmt.Sprintf(" android:usesPermissionFlags=\"%s\"", apkXmlEscape(c.UsesPermissionFlags))
			}
		} else if p == "android.permission.WRITE_EXTERNAL_STORAGE" && ext.minSdk < 29 {
			// MIT adds maxSdkVersion 29 here (the permission
			// is meaningless past KitKat, and the app does
			// not use legacy file access).
			extra = " android:maxSdkVersion=\"29\""
		}
		fmt.Fprintf(&b, "  <uses-permission android:name=\"%s\"%s />\n", apkXmlEscape(p), extra)
	}
	for _, p := range ext.customPermissions {
		fmt.Fprintf(&b, "  <permission android:name=\"%s\" android:protectionLevel=\"signature\" />\n", apkXmlEscape(p))
	}
	fmt.Fprintf(&b, "  <uses-sdk android:minSdkVersion=\"%d\" android:targetSdkVersion=\"%d\" />\n", ext.minSdk, apkTargetSdk)
	if len(ext.queries) > 0 {
		b.WriteString("  <queries>\n")
		for _, q := range ext.queries {
			b.WriteString("    " + strings.TrimSpace(q) + "\n")
		}
		b.WriteString("  </queries>\n")
	}
	// MIT writes android:theme="@style/AppTheme" on the
	// application element (CreateManifest): Form runs through
	// AppInventorCompatActivity, whose AppCompatDelegate throws
	// at setContentView without an AppCompat theme — a test APK
	// built without it opened to a white screen and crashed
	// back to the home screen on a real phone (2026-11-29).
	// The style itself is generated with the resources below
	// and its parent comes from the appcompat AAR overlay.
	fmt.Fprintf(&b, "  <application android:name=\"com.google.appinventor.components.runtime.multidex.MultiDexApplication\" android:label=\"%s\" android:theme=\"@style/AppTheme\" android:debuggable=\"true\" android:networkSecurityConfig=\"@xml/network_security_config\" android:requestLegacyExternalStorage=\"true\" android:preserveLegacyExternalStorage=\"true\">\n", apkXmlEscape(ext.label))
	b.WriteString("    <uses-library android:name=\"org.apache.http.legacy\" android:required=\"false\" />\n")
	// D-R7: MIT writes android:launchMode="singleTask" on the
	// main activity when the project contains the NearField
	// component (CreateManifest.java:290-297), so an
	// NDEF_DISCOVERED intent is delivered to the running
	// activity instead of restarting it (which would re-run
	// $define() and re-instantiate every component). The test
	// APK is never a Companion build, so the !isForCompanion
	// half of MIT's condition always holds here.
	launchMode := ""
	for _, c := range ext.components {
		if c.typ == "com.google.appinventor.components.runtime.NearField" {
			launchMode = ` android:launchMode="singleTask"`
			break
		}
	}
	fmt.Fprintf(&b, "    <activity android:name=\".Screen1\"%s android:exported=\"true\" android:screenOrientation=\"portrait\" android:windowSoftInputMode=\"stateHidden\" android:configChanges=\"orientation|screenSize|keyboardHidden|keyboard|screenLayout|smallestScreenSize\">\n", launchMode)
	b.WriteString("      <intent-filter>\n")
	b.WriteString("        <action android:name=\"android.intent.action.MAIN\" />\n")
	b.WriteString("        <category android:name=\"android.intent.category.LAUNCHER\" />\n")
	b.WriteString("      </intent-filter>\n")
	for _, m := range ext.activityMetadata {
		b.WriteString("      " + strings.TrimSpace(m) + "\n")
	}
	b.WriteString("    </activity>\n")
	writeFrags := func(frags []string) {
		for _, f := range frags {
			if strings.HasPrefix(f, "legacy:") {
				// "ClassName,action1,action2,..." — MIT's
				// legacy @SimpleBroadcastReceiver form.
				parts := strings.Split(strings.TrimPrefix(f, "legacy:"), ",")
				if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
					continue
				}
				fmt.Fprintf(&b, "    <receiver android:name=\"%s\" android:exported=\"true\">\n", apkXmlEscape(strings.TrimSpace(parts[0])))
				if len(parts) > 1 {
					b.WriteString("      <intent-filter>\n")
					for _, action := range parts[1:] {
						action = strings.TrimSpace(action)
						if action == "" {
							continue
						}
						fmt.Fprintf(&b, "        <action android:name=\"%s\" />\n", apkXmlEscape(action))
					}
					b.WriteString("      </intent-filter>\n")
				}
				b.WriteString("    </receiver>\n")
				continue
			}
			b.WriteString("    " + strings.TrimSpace(f) + "\n")
		}
	}
	writeFrags(ext.activities)
	writeFrags(ext.receivers)
	writeFrags(ext.providers)
	writeFrags(ext.metadata)
	writeFrags(ext.services)
	// The FileProvider MIT adds to every app (Sdk >= 24 cannot
	// pass file: URLs otherwise); its @xml/provider_paths is
	// written with the resources below.
	fmt.Fprintf(&b, "    <provider android:name=\"androidx.core.content.FileProvider\" android:authorities=\"%s.provider\" android:exported=\"false\" android:grantUriPermissions=\"true\">\n", apkXmlEscape(ext.appPackage))
	b.WriteString("      <meta-data android:name=\"android.support.FILE_PROVIDER_PATHS\" android:resource=\"@xml/provider_paths\" />\n")
	b.WriteString("    </provider>\n")
	b.WriteString("  </application>\n")
	b.WriteString("</manifest>\n")
	return b.String()
}

// apkAar is one exploded extension AAR, ready to dex and link.
type apkAar struct {
	name string
	// pkg is the AAR manifest's package, lowercased (MIT's
	// dedup key).
	pkg string
	// tag is the collision-proof work tag for this AAR's
	// exploded dir, filtered jar and resource tag (see
	// apkAarWorkTag): two AARs whose basenames differ only by
	// case (Foo.aar vs foo.aar) used to explode into the same
	// directory and overwrite each other on a
	// case-insensitive filesystem.
	tag string
	dir string
	// classesJar is the (possibly duplicate-filtered) classes
	// jar to dex, or "" when every class was already provided
	// by an earlier dex input.
	classesJar string
	// resDir is the exploded res/ dir, or "" when the AAR
	// carries no resources.
	resDir string
	// hasAssets / hasJni report exploded assets/ and jni/ dirs.
	hasAssets bool
	hasJni    bool
}

// prepareApkAars explodes every .aar in the .aix, dedupes by
// manifest package like MIT's AttachAarLibs (first one wins —
// the rest are skipped with a note), and filters each AAR's
// classes.jar down to the classes no earlier dex input already
// provides, so D8 never sees a duplicate class. Resources,
// assets and jni libs are kept from every AAR that survives
// the package dedup, even when all its classes were filtered.
func prepareApkAars(fs *services.FileService, ext *apkExt, tools *apkTools, extDir, workDir string) ([]apkAar, error) {
	// The classes D8 already gets from the runtime jars, the
	// support jars, the extension's own AndroidRuntime.jar and
	// its plain-jar libraries — anything in here must not come
	// from an AAR as well.
	provided, err := apkDexProvidedClasses(tools, filepath.Join(extDir, ext.pkgDir, "files", "AndroidRuntime.jar"), apkPlainJarPaths(extDir, ext))
	if err != nil {
		return nil, err
	}
	seenPkgs := make(map[string]bool)
	var aars []apkAar
	for _, lib := range ext.libraries {
		if !strings.HasSuffix(strings.ToLower(lib), ".aar") {
			continue
		}
		aarPath := filepath.Join(extDir, ext.pkgDir, "aars", lib)
		if _, err := os.Stat(aarPath); err != nil {
			// The .aix passed `aixfy check`, which requires
			// every library to ship — so this is a bug, not
			// a user error, and it says so.
			return nil, fmt.Errorf("internal error: library %q is listed in component_build_infos.json but missing from the unpacked .aix at %s", lib, aarPath)
		}
		pkg, err := apkAarPackage(aarPath)
		if err != nil {
			return nil, err
		}
		if seenPkgs[pkg] {
			fmt.Printf("Skipping duplicate AAR %s (package %s already attached — MIT dedupes AARs by package, first one wins)\n", lib, pkg)
			continue
		}
		seenPkgs[pkg] = true
		aar := apkAar{name: lib, pkg: pkg}
		// Extension AARs were already .so-checked by checkAix
		// (which gates this command), so their unknown-ABI
		// warnings are dropped here — printing them again
		// would say the same thing twice. A hard failure
		// still fails here.
		if _, err := finishApkAar(aarPath, &aar, provided, workDir); err != nil {
			return nil, err
		}
		aars = append(aars, aar)
	}
	// Theme AARs: appcompat + appcompat-resources, whose
	// resources the AppTheme style's parent resolves against
	// (see apkThemeAars). Each one is added only when no
	// attached AAR already carries its package — an extension
	// that ships its own appcompat (AdMob does) already
	// provides the theme. They run through the same finishing
	// as extension AARs, so their classes are duplicate-filtered
	// against the runtime instead of dexed twice.
	var themeAars []apkAar
	for _, th := range apkThemeAars {
		if !apkThemeAarMissing(aars, th.pkg) {
			continue
		}
		aarPath, err := resolveApkAarFile(fs, th.coord, "the AppTheme style needs its resources, and without them the app crashes on launch")
		if err != nil {
			return nil, err
		}
		aar := apkAar{name: filepath.Base(aarPath), pkg: th.pkg}
		// Theme AARs come from the resolver/bundled copies, not
		// from the .aix, so checkAix never saw them — their
		// unknown-ABI warnings are printed here.
		if warns, err := finishApkAar(aarPath, &aar, provided, workDir); err != nil {
			return nil, err
		} else {
			apkWarnAarSo(warns)
		}
		themeAars = append(themeAars, aar)
	}
	// Support AARs (see apkSupportAars): MIT's own support
	// libraries, whose resources the runtime jars' code reads
	// through R fields. They are exploded for their res/ and
	// R.txt only — never dexed — and they link first, at the
	// lowest overlay priority, so the theme and extension
	// AARs win any shared name. A support AAR is added even
	// when an extension or theme AAR already carries its
	// package (appcompat 1.0.0 vs 1.6.1): the package dedup
	// above is about which classes to dex, and these carry
	// no classes into the dex at all — what matters is their
	// resources, which the newer AAR dropped.
	var supportAars []apkAar
	for _, sup := range apkSupportAars {
		aarPath, err := resolveApkAarFile(fs, sup.coord, "the runtime jars' code reads resources only MIT's support AARs still ship (the old appcompat drawables and styleables), and without them the app crashes on launch with NoSuchFieldError")
		if err != nil {
			return nil, err
		}
		aar := apkAar{name: filepath.Base(aarPath), pkg: sup.pkg}
		if err := explodeApkSupportAar(aarPath, &aar, workDir); err != nil {
			return nil, err
		}
		supportAars = append(supportAars, aar)
	}
	// Support AARs first, then theme AARs, so the support
	// resources have the lowest overlay priority — the
	// extension's AARs and the app's own res win any
	// conflict, the way Gradle orders libraries before the
	// app.
	return append(supportAars, append(themeAars, aars...)...), nil
}

// finishApkAar explodes one AAR and finishes it for the build:
// its classes.jar is duplicate-filtered against the classes D8
// already gets (see apkDexProvidedClasses), its res/assets/jni
// dirs are recorded. The kept classes join `provided`, so a
// later AAR never dexes the same class twice.
// inspectAarSoEntries validates the jni/<abi>/*.so entries of
// an opened AAR zip (D-R1): every .so under a known ABI must be
// a real ELF shared object for that ABI with 16 KB page-size
// alignment — checkELFMatchesABI, the same check the build runs
// over the extension's own native.jni_libs. A misaligned .so
// fails loudly naming the AAR and the entry: Android 15+
// devices with 16 KB pages refuse to load it, so the app would
// die on launch with no build-time trace, and no later step
// (apksigner, zipalign, badging, dex checks) can see it. A .so
// under an ABI the test APK does not ship (apkKnownABIs — e.g.
// armeabi) is not an error: it is reported in the returned
// warnings and dropped later (D-R9), so the drop is loud
// instead of silent. Entries are extracted to a temp dir for
// the check; the dir is removed before returning.
func inspectAarSoEntries(zr *zip.Reader, aarName string) ([]string, error) {
	var warnings []string
	tmpDir, err := os.MkdirTemp("", "aixfy-aar-so-*")
	if err != nil {
		return nil, fmt.Errorf("cannot create temp dir to check the native libraries in AAR %s: %v", aarName, err)
	}
	defer os.RemoveAll(tmpDir)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".so") {
			continue
		}
		if !strings.HasPrefix(f.Name, "jni/") {
			continue
		}
		parts := strings.Split(f.Name, "/")
		if len(parts) != 3 {
			warnings = append(warnings, fmt.Sprintf("AAR %s ships native library %s under an unexpected layout — the test APK only packs jni/<abi>/<name>.so, so it is dropped", aarName, f.Name))
			continue
		}
		abi, name := parts[1], parts[2]
		if !apkKnownABIs[abi] {
			warnings = append(warnings, fmt.Sprintf("AAR %s ships native library jni/%s/%s, but ABI %s is not one the test APK ships (arm64-v8a, armeabi-v7a, x86, x86_64) — the library is dropped from the test APK", aarName, abi, name, abi))
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return warnings, fmt.Errorf("cannot read native library jni/%s/%s from AAR %s: %v", abi, name, aarName, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return warnings, fmt.Errorf("cannot read native library jni/%s/%s from AAR %s: %v", abi, name, aarName, err)
		}
		tmp := filepath.Join(tmpDir, abi+"-"+name)
		if err := os.WriteFile(tmp, data, 0644); err != nil {
			return warnings, fmt.Errorf("cannot stage native library jni/%s/%s from AAR %s for checking: %v", abi, name, aarName, err)
		}
		if err := checkELFMatchesABI(tmp, abi); err != nil {
			if errors.Is(err, errELFAlignment) {
				warnings = append(warnings, fmt.Sprintf("AAR %s ships native library jni/%s/%s, which %v — this is a third-party library the author cannot rebuild, so the build continues; it still loads on ordinary devices, but update the dependency when a 16 KB aligned release exists", aarName, abi, name, err))
				continue
			}
			return warnings, fmt.Errorf("AAR %s ships native library jni/%s/%s, which %v", aarName, abi, name, err)
		}
	}
	return warnings, nil
}

// validateAarNativeLibs opens one AAR file and validates its
// jni/ .so entries (see inspectAarSoEntries). Warnings
// (unknown ABIs, unexpected layouts) are returned for the caller
// to print; a misaligned or wrong-ABI .so is an error.
func validateAarNativeLibs(aarPath string) ([]string, error) {
	zr, err := zip.OpenReader(aarPath)
	if err != nil {
		return nil, fmt.Errorf("cannot open AAR %s: %v", filepath.Base(aarPath), err)
	}
	defer zr.Close()
	return inspectAarSoEntries(&zr.Reader, filepath.Base(aarPath))
}

// apkWarnAarSo prints the unknown-ABI warnings from an AAR .so
// check to stderr, in the same shape as the other apk warnings.
func apkWarnAarSo(warnings []string) {
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
	}
}

// finishApkAar explodes one AAR and filters its classes.jar.
// It returns the unknown-ABI .so warnings for the caller to
// print (or drop — the extension-AAR caller drops them because
// checkAix already warned); a misaligned .so is an error.
// apkAarWorkTag derives one AAR's work tag from the full path
// of the file being exploded: the basename (minus .aar) plus a
// short hash of the whole path, in the same spirit as the B2-L6
// hash-suffix fix for IntelliJ library files. Two AARs whose
// basenames differ only by case live at different paths, so
// their tags — and therefore their exploded dirs, filtered jars
// and resource tags — can never collide on a case-insensitive
// filesystem, while the same file always gets the same tag.
func apkAarWorkTag(aarPath string) string {
	sum := sha256.Sum256([]byte(aarPath))
	return strings.TrimSuffix(filepath.Base(aarPath), ".aar") + "-" + hex.EncodeToString(sum[:])[:8]
}

func finishApkAar(aarPath string, aar *apkAar, provided map[string]bool, workDir string) ([]string, error) {
	aar.tag = apkAarWorkTag(aarPath)
	aar.dir = filepath.Join(workDir, "aars", aar.tag)
	if err := extractZipFile(aarPath, aar.dir); err != nil {
		return nil, fmt.Errorf("cannot explode AAR %s: %v", aar.name, err)
	}
	// D-R1/D-R9: a misaligned .so inside the AAR must fail here
	// — before minutes of D8 work — not ship silently into the
	// test APK; a .so under an unknown ABI only warns (it is
	// dropped at assemble time, loudly now).
	soWarns, err := validateAarNativeLibs(aarPath)
	if err != nil {
		return nil, err
	}
	classesJar := filepath.Join(aar.dir, "classes.jar")
	if fi, err := os.Stat(classesJar); err == nil && !fi.IsDir() {
		filtered, kept, dropped, err := apkFilterClassesJar(classesJar, provided, filepath.Join(workDir, "aars-filtered", aar.tag+"-filtered.jar"))
		if err != nil {
			return nil, fmt.Errorf("cannot filter duplicate classes out of %s: %v", aar.name, err)
		}
		if kept == 0 {
			fmt.Printf("AAR %s: all %d classes already provided by the runtime or the extension — dexing none of them\n", aar.name, dropped)
		} else if dropped > 0 {
			fmt.Printf("AAR %s: %d duplicate classes filtered out, %d kept\n", aar.name, dropped, kept)
		}
		if kept > 0 {
			aar.classesJar = filtered
		}
		for name := range filteredClasses(filtered, kept) {
			provided[name] = true
		}
	}
	if st, err := os.Stat(filepath.Join(aar.dir, "res")); err == nil && st.IsDir() {
		aar.resDir = filepath.Join(aar.dir, "res")
	}
	if st, err := os.Stat(filepath.Join(aar.dir, "assets")); err == nil && st.IsDir() {
		aar.hasAssets = true
	}
	if st, err := os.Stat(filepath.Join(aar.dir, "jni")); err == nil && st.IsDir() {
		aar.hasJni = true
	}
	return soWarns, nil
}

// apkThemeAarMissing reports whether the test APK still needs
// the theme AAR for one package: false when an attached AAR
// already carries it — its own res/ already provides what the
// AppTheme parent needs.
func apkThemeAarMissing(aars []apkAar, pkg string) bool {
	for _, aar := range aars {
		if aar.pkg == pkg {
			return false
		}
	}
	return true
}

// apkBundledAarName derives the bundled file name for one of the
// AARs the test APK needs (D-R10): "group:artifact:version" ->
// "artifact-version.aar", the file name under tools/apk-aars/.
// False when the coordinate is not a plain group:artifact:version.
func apkBundledAarName(coord string) (string, bool) {
	parts := strings.Split(coord, ":")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", false
	}
	return parts[1] + "-" + parts[2] + ".aar", true
}

// resolveApkAarFile fetches one AAR and returns its file path.
// Bundled first (D-R10): the six AARs the test APK needs (the
// theme trio in apkThemeAars, the support trio in apkSupportAars)
// ship in the tool tree under tools/apk-aars/, so a fresh install
// builds a test APK with no network at all — every other input
// (android.jar, runtime jars, D8) was already bundled, and these
// were the only fetch left. The resolver (local Maven store
// first, Google Maven on a miss — the resolver's defaults include
// dl.google.com) is the fallback, for a tree that predates the
// bundled copies. `why` names what breaks without it, so a fetch
// failure says exactly what the test APK loses. A missing AAR
// fails loudly naming the coordinate — a test APK without it
// builds fine but crashes on launch, which is worse than no APK.
func resolveApkAarFile(fs *services.FileService, coord, why string) (string, error) {
	if name, ok := apkBundledAarName(coord); ok {
		if p, ok := fs.ResolveLibPath("tools", "apk-aars", name); ok {
			return p, nil
		}
	}
	res := resolver.NewArtifactResolver(nil)
	defer res.CloseHttpConn()
	aarPath, err := res.DownloadArtifact(resolver.Artifact{
		Coordinate: coord,
		Packaging:  "aar",
	})
	if err != nil {
		return "", fmt.Errorf("cannot fetch the AAR %s — %s: %v (run `aixfy sync` or check the network and retry)", coord, why, err)
	}
	return aarPath, nil
}

// explodeApkSupportAar explodes one support AAR for its
// resources and R.txt only (see apkSupportAars): its classes
// are never dexed — the runtime jars provide them all — so
// there is no duplicate filtering to run and no classesJar
// is ever set. Only resDir is recorded: none of the three
// ships assets/ or jni/, and their classes must never reach
// the dex, the javac classpath or the assemble step (every
// one of those skips an AAR with no classesJar, no assets
// and no jni). The exploded dir lives under aars-support/,
// apart from the extension and theme AARs under aars/, so a
// support AAR never collides with a newer AAR of the same
// name.
func explodeApkSupportAar(aarPath string, aar *apkAar, workDir string) error {
	aar.tag = apkAarWorkTag(aarPath)
	aar.dir = filepath.Join(workDir, "aars-support", aar.tag)
	if err := extractZipFile(aarPath, aar.dir); err != nil {
		return fmt.Errorf("cannot explode AAR %s: %v", aar.name, err)
	}
	if st, err := os.Stat(filepath.Join(aar.dir, "res")); err == nil && st.IsDir() {
		aar.resDir = filepath.Join(aar.dir, "res")
	}
	return nil
}

// filteredClasses lists the classes in a filtered jar (or
// nothing when kept == 0 and the file was never written).
func filteredClasses(path string, kept int) map[string]bool {
	out := make(map[string]bool)
	if kept == 0 {
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	names, err := jarBytesClassNames(data)
	if err != nil {
		return out
	}
	return names
}

// apkPlainJarPaths lists the extension's plain-jar libraries
// (the .jar entries of its libraries list, under files/) — the
// same jars dexApk feeds to D8, so their classes must count as
// provided when AAR classes are duplicate-filtered.
func apkPlainJarPaths(extDir string, ext *apkExt) []string {
	var jars []string
	for _, lib := range ext.libraries {
		if strings.HasSuffix(strings.ToLower(lib), ".jar") {
			jars = append(jars, filepath.Join(extDir, ext.pkgDir, "files", lib))
		}
	}
	return jars
}

// apkDexProvidedClasses lists every class the dex inputs other
// than the AARs already provide: the runtime jar, kawa, the 32
// support jars, the extension's own AndroidRuntime.jar, and its
// plain-jar libraries. The list is the dedup set for AAR
// classes.jar filtering — a class in here must not come from an
// AAR as well, or D8 fails on the duplicate. The plain jars
// belong here because dexApk feeds them to D8 too: without them
// an AAR embedding the same classes as a shipped plain jar
// (e.g. gson in files/) would dex those classes twice.
func apkDexProvidedClasses(tools *apkTools, extAndroidRuntimeJar string, plainJars []string) (map[string]bool, error) {
	provided := make(map[string]bool)
	jars := append([]string{tools.runtimeJar, tools.kawaJar}, tools.supportJars...)
	jars = append(jars, extAndroidRuntimeJar)
	jars = append(jars, plainJars...)
	for _, jarPath := range jars {
		data, err := os.ReadFile(jarPath)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %v", jarPath, err)
		}
		names, err := dexJarClassNames(data)
		if err != nil {
			return nil, fmt.Errorf("cannot list classes in %s: %v", jarPath, err)
		}
		for name := range names {
			provided[name] = true
		}
	}
	return provided, nil
}

// apkAarPackage reads the package attribute out of an AAR's
// AndroidManifest.xml. AAR manifests ship as text XML (aapt2
// only compiles manifests for APKs/AABs), so a plain XML parse
// does it; a binary manifest fails loudly instead of guessing.
func apkAarPackage(aarPath string) (string, error) {
	zr, err := zip.OpenReader(aarPath)
	if err != nil {
		return "", fmt.Errorf("cannot open AAR %s: %v", filepath.Base(aarPath), err)
	}
	defer zr.Close()
	var manifest *zip.File
	for _, f := range zr.File {
		if f.Name == "AndroidManifest.xml" {
			manifest = f
			break
		}
	}
	if manifest == nil {
		return "", fmt.Errorf("AAR %s holds no AndroidManifest.xml — MIT refuses AARs without a package name, and so does this build", filepath.Base(aarPath))
	}
	data, err := readZipEntry(manifest)
	if err != nil {
		return "", fmt.Errorf("cannot read AndroidManifest.xml from AAR %s: %v", filepath.Base(aarPath), err)
	}
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("<?xml")) && !bytes.HasPrefix(bytes.TrimSpace(data), []byte("<manifest")) {
		return "", fmt.Errorf("AAR %s holds a binary AndroidManifest.xml, which this build cannot read — repackage the AAR with a text manifest", filepath.Base(aarPath))
	}
	pkg, err := apkManifestPackage(data)
	if err != nil {
		return "", fmt.Errorf("AAR %s: %v", filepath.Base(aarPath), err)
	}
	return strings.ToLower(pkg), nil
}

// extractZipFile unpacks a zip (an .aar) into dir, rejecting
// entries that escape it.
func extractZipFile(zipPath, dir string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer zr.Close()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		clean := filepath.Clean("/" + f.Name)
		target := filepath.Join(dir, clean)
		if !strings.HasPrefix(target, filepath.Clean(dir)+string(os.PathSeparator)) {
			return fmt.Errorf("entry %q escapes the AAR dir", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(target, data, 0644); err != nil {
			return err
		}
	}
	return nil
}

// apkFilterClassesJar writes a copy of a classes.jar holding
// only the classes NOT already in provided, and returns its
// path plus the kept/dropped counts. The copy keeps the
// original entries' order and compression; only .class entries
// are filtered (anything else — META-INF/services, resources
// — is copied through, since the dex ignores it and aapt2
// never sees it).
func apkFilterClassesJar(jarPath string, provided map[string]bool, outPath string) (string, int, int, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return "", 0, 0, err
	}
	defer zr.Close()
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return "", 0, 0, err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return "", 0, 0, err
	}
	zw := zip.NewWriter(f)
	kept, dropped := 0, 0
	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		name, ok := classNameFromZipEntry(entry.Name)
		if ok && provided[name] {
			dropped++
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			zw.Close()
			f.Close()
			return "", 0, 0, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			zw.Close()
			f.Close()
			return "", 0, 0, err
		}
		hdr := &zip.FileHeader{Name: entry.Name, Method: entry.Method, Modified: time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			f.Close()
			return "", 0, 0, err
		}
		if _, err := w.Write(data); err != nil {
			zw.Close()
			f.Close()
			return "", 0, 0, err
		}
		if ok {
			kept++
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return "", 0, 0, err
	}
	if err := f.Close(); err != nil {
		return "", 0, 0, err
	}
	return outPath, kept, dropped, nil
}

// prepareApkResources writes the app's resources and assets:
// the extension's xmls strings to res/<dir>/<name>, MIT's two
// always-written xml files, and the merged assets dir
// (components.json, the extension's assets, every surviving
// AAR's assets). Each res dir is compiled with aapt2 to its
// own .zip, returned in link order — the app's own res last,
// so it wins any overlay conflict. The assets dir is returned
// for aapt2 link -A.
func prepareApkResources(ext *apkExt, tools *apkTools, extDir string, aars []apkAar, resDir, workDir string, javaEnv []string) ([]string, string, error) {
	// The app's own res: xmls + provider_paths +
	// network_security_config.
	appRes := filepath.Join(resDir, "app")
	xmlDir := filepath.Join(appRes, "xml")
	if err := os.MkdirAll(xmlDir, 0755); err != nil {
		return nil, "", fmt.Errorf("cannot create res dir %s: %v", xmlDir, err)
	}
	// Two xmls entries at the same res path used to overwrite
	// each other silently (last wins); like the AAR assets
	// below, the first one now wins with a note naming both.
	seenXmls := make(map[string]string)
	for _, s := range ext.xmls {
		i := strings.IndexByte(s, ':')
		if i < 0 {
			return nil, "", fmt.Errorf("component_build_infos.json holds a malformed xmls entry %q — MIT's form is \"dir/name:content\"", s)
		}
		rel, content := s[:i], s[i+1:]
		if first, dup := seenXmls[rel]; dup {
			fmt.Printf("xmls entry %q writes res/%s, already written by %q — keeping the first\n", s, rel, first)
			continue
		}
		seenXmls[rel] = s
		// Three res paths are always written by MIT's own
		// generated files below; an xmls entry at one of them
		// would be silently overwritten, so the test APK would
		// carry the generated content instead of the
		// extension's — fail loudly naming the entry.
		switch rel {
		case "xml/provider_paths.xml", "xml/network_security_config.xml", "values/styles.xml":
			return nil, "", fmt.Errorf("component_build_infos.json holds an xmls entry %q at the reserved res path %q — MIT always generates that file for the test app, so the extension's content would be silently overwritten; rename the xmls entry", s, rel)
		}
		clean := filepath.Clean("/" + rel)
		target := filepath.Join(appRes, clean)
		if !strings.HasPrefix(target, filepath.Clean(appRes)+string(os.PathSeparator)) {
			return nil, "", fmt.Errorf("component_build_infos.json holds an xmls entry %q, which escapes res/ — refusing it", s)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return nil, "", err
		}
		if err := os.WriteFile(target, []byte(content), 0644); err != nil {
			return nil, "", fmt.Errorf("cannot write res file %s: %v", target, err)
		}
	}
	// MIT's XmlConfig contents, verbatim.
	providerPaths := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<paths xmlns:android=\"http://schemas.android.com/apk/res/android\">\n   <files-path name=\"internal_files\" path=\".\"/>\n   <external-path name=\"external_files\" path=\".\"/>\n</paths>\n"
	if err := os.WriteFile(filepath.Join(xmlDir, "provider_paths.xml"), []byte(providerPaths), 0644); err != nil {
		return nil, "", err
	}
	networkConfig := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<network-security-config>\n<base-config cleartextTrafficPermitted=\"true\">\n<trust-anchors>\n<certificates src=\"system\"/>\n</trust-anchors>\n</base-config>\n</network-security-config>\n"
	if err := os.WriteFile(filepath.Join(xmlDir, "network_security_config.xml"), []byte(networkConfig), 0644); err != nil {
		return nil, "", err
	}
	// MIT's AppTheme (CreateManifest writes
	// android:theme="@style/AppTheme" on the application): the
	// parent is all the AppCompatDelegate needs — it inherits
	// every AppCompatTheme attribute the delegate checks at
	// setContentView. MIT's project template adds color items
	// (colorPrimary/colorPrimaryDark/colorAccent) and
	// switchStyle/cardViewStyle on top; those need @color
	// definitions and the ClassicSwitch/CardView styles, so
	// this stays parent-only — a test harness has no brand
	// colours to match, and a missing reference would fail the
	// link instead of the launch.
	valuesDir := filepath.Join(appRes, "values")
	if err := os.MkdirAll(valuesDir, 0755); err != nil {
		return nil, "", err
	}
	appTheme := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources>\n    <style name=\"AppTheme\" parent=\"Theme.AppCompat.Light.DarkActionBar\" />\n</resources>\n"
	if err := os.WriteFile(filepath.Join(valuesDir, "styles.xml"), []byte(appTheme), 0644); err != nil {
		return nil, "", err
	}
	// Assets: components.json at the top, the extension's
	// assets under assets/<package>/ (MIT's AttachCompAssets
	// layout), and every surviving AAR's assets/ merged in
	// (first one wins on a name clash, with a note).
	assetsDir := filepath.Join(workDir, "assets")
	if err := os.MkdirAll(assetsDir, 0755); err != nil {
		return nil, "", fmt.Errorf("cannot create assets dir %s: %v", assetsDir, err)
	}
	compJSON, err := os.ReadFile(filepath.Join(extDir, ext.pkgDir, "components.json"))
	if err != nil {
		compJSON, err = os.ReadFile(filepath.Join(extDir, ext.pkgDir, "component.json"))
	}
	if err != nil {
		return nil, "", fmt.Errorf("cannot read components.json from the unpacked .aix: %v", err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "components.json"), compJSON, 0644); err != nil {
		return nil, "", err
	}
	extAssetsDir := filepath.Join(assetsDir, ext.pkgDir)
	if err := os.MkdirAll(extAssetsDir, 0755); err != nil {
		return nil, "", err
	}
	// Two assets with the same basename in different subdirs
	// used to overwrite each other silently (last wins) when
	// flattened into assets/<package>/; like the AAR assets
	// below, the first one now wins with a note naming both.
	seenExtAssets := make(map[string]string)
	for _, asset := range ext.assets {
		src := filepath.Join(extDir, ext.pkgDir, "assets", asset)
		if _, err := os.Stat(src); err != nil {
			src = filepath.Join(extDir, ext.pkgDir, "assets", filepath.Base(asset))
		}
		if _, err := os.Stat(src); err != nil {
			return nil, "", fmt.Errorf("component_build_infos.json lists asset %q but the unpacked .aix holds no such file under %s/assets/", asset, ext.pkgDir)
		}
		base := filepath.Base(asset)
		if first, dup := seenExtAssets[base]; dup {
			fmt.Printf("asset %q stages as %s, already shipped by %q — keeping the first\n", asset, base, first)
			continue
		}
		seenExtAssets[base] = asset
		if err := copyFileBytes(src, filepath.Join(extAssetsDir, base)); err != nil {
			return nil, "", fmt.Errorf("cannot stage asset %q: %v", asset, err)
		}
	}
	// Warn about res/ files the .aix stages raw: MIT never
	// merges them into the app, and neither does this build.
	if st, err := os.Stat(filepath.Join(extDir, ext.pkgDir, "res")); err == nil && st.IsDir() {
		fmt.Fprintf(os.Stderr, "WARNING: the .aix stages files under %s/res/ that MIT never merges into an app — they are left out of the test APK too\n", ext.pkgDir)
	}
	seenAssets := make(map[string]bool)
	for _, aar := range aars {
		if !aar.hasAssets {
			continue
		}
		aarAssets := filepath.Join(aar.dir, "assets")
		// D-R5: a failed copy used to be swallowed — the
		// WalkDir return was discarded, so a failed
		// copyFileBytes (disk full, permission, I/O error)
		// or MkdirAll aborted the walk silently and the APK
		// shipped without that AAR's asset while still
		// passing verifyApk, which never checks assets. A
		// copy failure now fails the build loudly naming the
		// AAR and the asset, like the extension's own assets
		// ten lines above. seenAssets is set only AFTER a
		// successful copy, so a failed copy does not also
		// block a later AAR's copy of the same asset.
		if err := filepath.WalkDir(aarAssets, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(aarAssets, path)
			target := filepath.Join(assetsDir, rel)
			if seenAssets[rel] {
				fmt.Printf("AAR %s: asset %s already shipped by an earlier AAR — keeping the first\n", aar.name, rel)
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return err
			}
			if err := copyFileBytes(path, target); err != nil {
				return err
			}
			seenAssets[rel] = true
			return nil
		}); err != nil {
			return nil, "", fmt.Errorf("cannot stage assets from AAR %s: %v", aar.name, err)
		}
	}
	// aapt2 compile, one res dir at a time: AARs in sorted
	// order, the app's own res last so it wins overlays.
	// (Compiling each AAR's res separately — the way Gradle
	// does it — is what makes two AARs' values.xml files
	// coexist: a file-level merge would drop one AAR's whole
	// values.xml when another AAR has the same path.)
	var resZips []string
	compileRes := func(dir, tag string) error {
		if !apkDirHasFiles(dir) {
			return nil
		}
		out := filepath.Join(workDir, "res-zips", tag+".zip")
		if err := os.MkdirAll(filepath.Dir(out), 0755); err != nil {
			return err
		}
		if err := runAapt2(tools.aapt2, []string{"compile", "--dir", dir, "-o", out, "--no-crunch"}, javaEnv); err != nil {
			return fmt.Errorf("aapt2 compile failed on the %s resources in %s: %v", tag, dir, err)
		}
		resZips = append(resZips, out)
		return nil
	}
	for _, aar := range aars {
		if aar.resDir == "" {
			continue
		}
		// The resource tag is the AAR's work tag (set by
		// finishApkAar / explodeApkSupportAar); an AAR built
		// by hand in a test carries no tag, so it falls back
		// to the bare basename exactly as before.
		tag := aar.tag
		if tag == "" {
			tag = strings.TrimSuffix(aar.name, ".aar")
		}
		if err := compileRes(aar.resDir, "aar-"+tag); err != nil {
			return nil, "", err
		}
	}
	if err := compileRes(appRes, "app"); err != nil {
		return nil, "", err
	}
	return resZips, assetsDir, nil
}

// apkDirHasFiles reports whether a directory holds any file
// (aapt2 compile refuses an empty res dir).
func apkDirHasFiles(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = true
			return filepath.SkipAll
		}
		return err
	})
	return found
}

// copyFileBytes copies a file byte for byte.
func copyFileBytes(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0644)
}

// apkManifestForTest is a tiny helper kept for the unit tests:
// the manifest of an apkExt, as text.
func apkManifestForTest(ext *apkExt) string { return buildApkManifest(ext) }

// apkJavacClasspath is the compile classpath for the test
// screen: android.jar, the runtime jars, the support jars, the
// extension's own AndroidRuntime.jar, its plain-jar libraries,
// and every surviving AAR's classes.jar. Duplicate classes are
// fine for javac (first one wins), so the AAR jars go in
// unfiltered here — only the D8 inputs are filtered.
func apkJavacClasspath(ext *apkExt, tools *apkTools, extDir string, aars []apkAar) string {
	sep := string(os.PathListSeparator)
	parts := []string{tools.androidJar, tools.runtimeJar, tools.kawaJar}
	parts = append(parts, tools.supportJars...)
	parts = append(parts, filepath.Join(extDir, ext.pkgDir, "files", "AndroidRuntime.jar"))
	for _, lib := range ext.libraries {
		if strings.HasSuffix(strings.ToLower(lib), ".jar") {
			parts = append(parts, filepath.Join(extDir, ext.pkgDir, "files", lib))
		}
	}
	for _, aar := range aars {
		if aar.classesJar != "" {
			// The filtered jar for javac too: its classes
			// are the ones that survive into the dex, and
			// the screen only ever references the runtime
			// and the extension through reflection anyway.
			parts = append(parts, aar.classesJar)
		}
	}
	return strings.Join(parts, sep)
}

// apkJavacArgs marks a javac invocation for the JVM bridge: on
// Android javac IS the runner, which needs the explicit --javac
// marker — these args start with -encoding, not @file, so the
// runner cannot infer javac from the argv shape (see
// pkg/utils/process_runner_android.go, which only marks @file
// args). Elsewhere javac is the real binary and takes the args
// as-is. goos is a parameter so the marker is unit-testable on
// desktop.
func apkJavacArgs(goos string, args []string) []string {
	if goos != "android" {
		return args
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, "--javac")
	return append(out, args...)
}

// compileApkScreen compiles the generated Screen1.java with
// javac. A failure names the screen file and carries javac's
// own output — a broken generated screen is a bug in this
// command, and the developer should see exactly what javac
// rejected.
func compileApkScreen(ext *apkExt, tools *apkTools, screenJava, classesDir string, aars []apkAar, workDir string, javaEnv []string) error {
	extDir := filepath.Join(workDir, "ext")
	cp := apkJavacClasspath(ext, tools, extDir, aars)
	args := []string{
		"-encoding", "UTF-8",
		"-cp", cp,
		"-d", classesDir,
		screenJava,
	}
	if err := runTool(tools.javac, apkJavacArgs(runtime.GOOS, args), javaEnv); err != nil {
		return fmt.Errorf("javac failed on the generated test screen %s: %v", screenJava, err)
	}
	return nil
}

// apkRTxtSymbol is one symbol from an R.txt file (aapt's
// symbol-table format, written by aapt2 link with
// --output-text-symbols and shipped in every AAR):
//
//	int <type> <name> <value>
//	int[] styleable <name> { <v>, <v>, ... }
//	int styleable <name>_<attr> <index>
type apkRTxtSymbol struct {
	array bool   // int[] (a styleable array) vs int
	typ   string // drawable, string, styleable, ...
	name  string
	value string // hex resource ID, index, or "{ v, v, ... }"
}

// apkRTxtIdent is the identifier shape aapt guarantees for
// R.txt types and names. It is checked before any symbol is
// written into a generated R.java, so a crafted R.txt can
// never inject code into the generated file.
var apkRTxtIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var apkRTxtIntValue = regexp.MustCompile(`^(0[xX][0-9a-fA-F]+|[0-9]+)$`)

var apkRTxtArrayValue = regexp.MustCompile(`^\{\s*((0[xX][0-9a-fA-F]+|[0-9]+)(\s*,\s*(0[xX][0-9a-fA-F]+|[0-9]+))*)?\s*\}$`)

// parseApkRTxt parses R.txt bytes into symbols. Blank lines
// and #-comments are skipped; anything else must match one
// of the three shapes above.
func parseApkRTxt(data []byte, source string) ([]apkRTxtSymbol, error) {
	var symbols []apkRTxtSymbol
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var sym apkRTxtSymbol
		if strings.HasPrefix(line, "int[] ") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "int[] "))
			parts := strings.SplitN(rest, " ", 3)
			if len(parts) != 3 || parts[0] != "styleable" {
				return nil, fmt.Errorf("R.txt %s line %d: cannot parse %q — want \"int[] styleable <name> { ... }\"", source, i+1, line)
			}
			sym = apkRTxtSymbol{array: true, typ: parts[0], name: parts[1], value: parts[2]}
			if !apkRTxtIdent.MatchString(sym.name) || !apkRTxtArrayValue.MatchString(sym.value) {
				return nil, fmt.Errorf("R.txt %s line %d: invalid styleable array %q", source, i+1, line)
			}
		} else if strings.HasPrefix(line, "int ") {
			rest := strings.TrimSpace(strings.TrimPrefix(line, "int "))
			parts := strings.SplitN(rest, " ", 3)
			if len(parts) != 3 {
				return nil, fmt.Errorf("R.txt %s line %d: cannot parse %q — want \"int <type> <name> <value>\"", source, i+1, line)
			}
			sym = apkRTxtSymbol{typ: parts[0], name: parts[1], value: parts[2]}
			if !apkRTxtIdent.MatchString(sym.typ) || !apkRTxtIdent.MatchString(sym.name) || !apkRTxtIntValue.MatchString(sym.value) {
				return nil, fmt.Errorf("R.txt %s line %d: invalid symbol %q", source, i+1, line)
			}
		} else {
			return nil, fmt.Errorf("R.txt %s line %d: cannot parse %q — want \"int <type> <name> <value>\" or \"int[] styleable <name> { ... }\"", source, i+1, line)
		}
		symbols = append(symbols, sym)
	}
	return symbols, nil
}

// apkRTxtTable is an R.txt file indexed for lookup: int
// values by (type, name), styleable arrays by name.
type apkRTxtTable struct {
	values map[string]string // typ + "\x00" + name -> value
	arrays map[string]string // name -> "{ v, v, ... }"
}

func newApkRTxtTable(symbols []apkRTxtSymbol) *apkRTxtTable {
	t := &apkRTxtTable{values: make(map[string]string), arrays: make(map[string]string)}
	for _, s := range symbols {
		if s.array {
			t.arrays[s.name] = s.value
		} else {
			t.values[s.typ+"\x00"+s.name] = s.value
		}
	}
	return t
}

// generateApkLibraryRClasses writes one R.java per library
// package into genDir, mirroring MIT's AARLibraries
// .writeRClasses (which delegates to AGP's SymbolWriter):
// each AAR's R.txt names the symbols its code reads, and
// each symbol's value is resolved from the app's R.txt —
// the final merged IDs from the link. An AAR with no R.txt
// has no resources and needs no R class; an AAR whose
// package is the app package is already covered by the
// app's own R.java from --java. A symbol the app table does
// not know is skipped with a warning (an AAR's R.txt can
// carry its whole dependency tree's symbols — dead entries
// no code reads), and the R-field check in verifyApk fails
// the build loudly if a skipped symbol IS read by the code.
// code was compiled against its own R.java with placeholder
// values, so the fields must stay fields (read with sget
// at runtime), never constants javac inlines.
func generateApkLibraryRClasses(aars []apkAar, appPackage, appRTxtPath, genDir string) error {
	data, err := os.ReadFile(appRTxtPath)
	if err != nil {
		return fmt.Errorf("cannot read the app's R.txt at %s — aapt2 link should have written it with --output-text-symbols: %v", appRTxtPath, err)
	}
	appSymbols, err := parseApkRTxt(data, appRTxtPath)
	if err != nil {
		return err
	}
	app := newApkRTxtTable(appSymbols)
	// Symbols per package (two AARs of one package are
	// aggregated, like MIT's SymbolWriter does per package).
	byPackage := make(map[string][]apkRTxtSymbol)
	seen := make(map[string]string) // typ + "\x00" + name -> value, per package
	for _, aar := range aars {
		if aar.dir == "" {
			continue
		}
		rtxtPath := filepath.Join(aar.dir, "R.txt")
		libData, err := os.ReadFile(rtxtPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue // no resources, no R class needed
			}
			return fmt.Errorf("cannot read R.txt from AAR %s: %v", aar.name, err)
		}
		pkg, err := apkManifestPackageFile(filepath.Join(aar.dir, "AndroidManifest.xml"), aar.name)
		if err != nil {
			return err
		}
		if pkg == appPackage {
			continue // the app's own R.java covers this package
		}
		libSymbols, err := parseApkRTxt(libData, rtxtPath)
		if err != nil {
			return fmt.Errorf("AAR %s: %v", aar.name, err)
		}
		skipped := 0
		skippedExample := ""
		for _, s := range libSymbols {
			var value string
			if s.array {
				value = app.arrays[s.name]
			} else {
				value = app.values[s.typ+"\x00"+s.name]
			}
			if value == "" {
				// An AAR's R.txt can list symbols its own
				// res/ never shipped — hsdp's 392 KB R.txt
				// carries its whole dependency tree's symbols
				// while the AAR ships four resource files.
				// Those symbols name resources the merge never
				// saw, so there is no final ID to resolve them
				// to. They are skipped: the dex code never
				// reads them (they are dead entries in a
				// merged table), and the R-field check in
				// verifyApk fails the build loudly if a skipped
				// symbol IS read by the code.
				if skippedExample == "" {
					skippedExample = s.typ + " " + s.name
				}
				skipped++
				continue
			}
			resolved := apkRTxtSymbol{array: s.array, typ: s.typ, name: s.name, value: value}
			key := pkg + "\x00" + s.typ + "\x00" + s.name
			if prev, ok := seen[key]; ok {
				if prev != value {
					return fmt.Errorf("two AARs of package %s disagree on %s %s (%s vs %s) — cannot write one R class for the package", pkg, s.typ, s.name, prev, value)
				}
				continue
			}
			seen[key] = value
			byPackage[pkg] = append(byPackage[pkg], resolved)
		}
		if skipped > 0 {
			fmt.Printf("AAR %s: skipped %d R.txt symbols the merged resources do not have (e.g. %s) — dead entries from the AAR's own merged R.txt, not read by any code; the R-field check verifies none of them is actually read\n", aar.name, skipped, skippedExample)
		}
	}
	pkgs := make([]string, 0, len(byPackage))
	for pkg := range byPackage {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	for _, pkg := range pkgs {
		if err := writeApkLibraryRJava(pkg, byPackage[pkg], genDir); err != nil {
			return err
		}
	}
	return nil
}

// apkManifestPackageFile reads an AAR manifest's package
// attribute exactly as written (case preserved) — the R
// class package must match the code's references exactly,
// unlike apkAarPackage, which lowercases for MIT's dedup.
func apkManifestPackageFile(path, aarName string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read AndroidManifest.xml from AAR %s: %v", aarName, err)
	}
	pkg, err := apkManifestPackage(data)
	if err != nil {
		return "", fmt.Errorf("AAR %s: %v", aarName, err)
	}
	return pkg, nil
}

// apkManifestPackage parses a text AndroidManifest.xml and
// returns its package attribute, case preserved.
func apkManifestPackage(data []byte) (string, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("<?xml")) && !bytes.HasPrefix(bytes.TrimSpace(data), []byte("<manifest")) {
		return "", fmt.Errorf("holds a binary AndroidManifest.xml, which this build cannot read — repackage the AAR with a text manifest")
	}
	var m struct {
		XMLName xml.Name
		Package string `xml:"package,attr"`
	}
	if err := xml.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("cannot parse AndroidManifest.xml: %v", err)
	}
	if strings.TrimSpace(m.Package) == "" {
		return "", fmt.Errorf("declares no package in its AndroidManifest.xml — MIT refuses AARs without a package name, and so does this build")
	}
	return strings.TrimSpace(m.Package), nil
}

// writeApkLibraryRJava writes genDir/<package path>/R.java
// for one library package: one inner class per resource
// type, one non-final field per symbol, types and names
// sorted so the output is deterministic.
func writeApkLibraryRJava(pkg string, symbols []apkRTxtSymbol, genDir string) error {
	byType := make(map[string][]apkRTxtSymbol)
	for _, s := range symbols {
		byType[s.typ] = append(byType[s.typ], s)
	}
	types := make([]string, 0, len(byType))
	for typ := range byType {
		types = append(types, typ)
	}
	sort.Strings(types)
	var b strings.Builder
	b.WriteString("/* AUTO-GENERATED FILE. DO NOT MODIFY.\n *\n * This class was automatically generated by aixfy apk\n * from the AAR's R.txt and the app's R.txt (the final\n * merged resource IDs from the aapt2 link), mirroring\n * MIT's AARLibraries.writeRClasses. It should not be\n * modified by hand.\n */\n\n")
	fmt.Fprintf(&b, "package %s;\n\n", pkg)
	b.WriteString("public final class R {\n")
	for _, typ := range types {
		syms := byType[typ]
		sort.Slice(syms, func(i, j int) bool { return syms[i].name < syms[j].name })
		fmt.Fprintf(&b, "  public static final class %s {\n", typ)
		for _, s := range syms {
			if s.array {
				fmt.Fprintf(&b, "    public static int[] %s = %s;\n", s.name, s.value)
			} else {
				fmt.Fprintf(&b, "    public static int %s = %s;\n", s.name, s.value)
			}
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	pkgDir := filepath.Join(genDir, filepath.FromSlash(strings.ReplaceAll(pkg, ".", "/")))
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		return fmt.Errorf("cannot create R.java dir %s for package %s: %v", pkgDir, pkg, err)
	}
	path := filepath.Join(pkgDir, "R.java")
	if err := os.WriteFile(path, []byte(b.String()), 0644); err != nil {
		return fmt.Errorf("cannot write the generated R.java for package %s at %s: %v", pkg, path, err)
	}
	return nil
}

// compileApkRClasses compiles the R.java files in genDir —
// the app's, from aapt2 link --java, and the libraries',
// generated from their AARs' R.txt — into the same classes
// dir the test screen went to. D8 dexes every .class file it
// finds there, so the R classes land in the dex with the
// screen. A library's R fields are non-final (AGP stopped
// inlining them), so the dexed library code reads its
// resources through sget on these classes; without them the
// first resource read throws NoClassDefFoundError. The
// generated R.java files are pure int constants and need no
// classpath.
func compileApkRClasses(tools *apkTools, genDir, classesDir string, javaEnv []string) error {
	files, err := collectRJavaFiles(genDir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("aapt2 link wrote no R.java files under %s — without R classes the dex code reads resources through fields that resolve to nothing, and the app crashes on launch; refusing to build the APK", genDir)
	}
	args := []string{"-encoding", "UTF-8", "-d", classesDir}
	args = append(args, files...)
	if err := runTool(tools.javac, apkJavacArgs(runtime.GOOS, args), javaEnv); err != nil {
		return fmt.Errorf("javac failed on the generated R classes in %s: %v", genDir, err)
	}
	return nil
}

// collectRJavaFiles lists the .java files under dir, sorted,
// so the R compile is deterministic.
func collectRJavaFiles(dir string) ([]string, error) {
	var files []string
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(strings.ToLower(path), ".java") {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("cannot list the generated R classes under %s: %v", dir, err)
	}
	sort.Strings(files)
	return files, nil
}

// linkApk runs aapt2 link, with MIT's link flags (minus
// --proto-format, which is the AAB path): the framework jar,
// one -R per compiled res zip, the assets dir, and the
// manifest. --java writes R.java for the app package into
// genDir, and --output-text-symbols writes the app's R.txt
// (the final merged resource IDs) into symbolsFile — the
// library R classes are generated from that afterwards (see
// generateApkLibraryRClasses). Without them the dex code
// reads resources through R fields that resolve to nothing,
// and the app dies with NoClassDefFoundError on the first
// resource read, before any activity starts.
func linkApk(tools *apkTools, manifestPath string, resZips []string, assetsDir, outPath, workDir, genDir, symbolsFile string, javaEnv []string) error {
	if err := runAapt2(tools.aapt2, apkLinkArgs(tools, manifestPath, resZips, assetsDir, outPath, genDir, symbolsFile), javaEnv); err != nil {
		return fmt.Errorf("aapt2 link failed on the test app: %v", err)
	}
	return nil
}

// apkLinkArgs renders the aapt2 link arguments for the test
// app, so the --java and --output-text-symbols output dirs
// are covered by a unit test.
func apkLinkArgs(tools *apkTools, manifestPath string, resZips []string, assetsDir, outPath, genDir, symbolsFile string) []string {
	args := []string{
		"link",
		"-o", outPath,
		"-I", tools.androidJar,
		"--java", genDir,
		"--output-text-symbols", symbolsFile,
	}
	for _, z := range resZips {
		args = append(args, "-R", z)
	}
	args = append(args,
		"-A", assetsDir,
		"--manifest", manifestPath,
		"--auto-add-overlay",
		"--no-version-vectors",
		"--no-auto-version",
		"--no-version-transitions",
		"--no-resource-deduping",
	)
	return args
}

// apkMainDexRules renders the --main-dex-rules file for D8:
// MIT's keep list, plus the test screen and every component
// type, so they all land in classes.dex.
func apkMainDexRules(ext *apkExt) string {
	var rules strings.Builder
	for _, k := range apkMainDexKeeps {
		fmt.Fprintf(&rules, "-keep class %s\n", k)
	}
	fmt.Fprintf(&rules, "-keep class %s.Screen1\n", ext.appPackage)
	for _, c := range ext.components {
		fmt.Fprintf(&rules, "-keep class %s\n", c.typ)
	}
	return rules.String()
}

// dexApk runs the bundled D8 over the test screen's classes,
// the runtime jars, the support jars, the extension's own
// AndroidRuntime.jar, its plain-jar libraries, and every
// surviving AAR's filtered classes.jar — mirroring MIT's RunD8
// (android.jar as --lib, the extension's minSdk as --min-api,
// MIT's main-dex keep list plus the screen and the component
// types).
func dexApk(ext *apkExt, tools *apkTools, classesDir string, aars []apkAar, dexDir, workDir string, javaEnv []string) error {
	extDir := filepath.Join(workDir, "ext")
	// D8 takes .class files, not a bare classes dir (MIT walks
	// the classes dir and adds every .class file — RunD8 does
	// exactly this with Files.walkFileTree).
	inputs := []string{tools.runtimeJar, tools.kawaJar}
	inputs = append(inputs, tools.supportJars...)
	inputs = append(inputs, filepath.Join(extDir, ext.pkgDir, "files", "AndroidRuntime.jar"))
	if err := filepath.WalkDir(classesDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".class") {
			inputs = append(inputs, path)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("cannot list the test screen classes in %s: %v", classesDir, err)
	}
	for _, lib := range ext.libraries {
		if strings.HasSuffix(strings.ToLower(lib), ".jar") {
			inputs = append(inputs, filepath.Join(extDir, ext.pkgDir, "files", lib))
		}
	}
	for _, aar := range aars {
		if aar.classesJar != "" {
			inputs = append(inputs, aar.classesJar)
		}
	}
	rulesPath := filepath.Join(workDir, "main-dex.rules")
	if err := os.WriteFile(rulesPath, []byte(apkMainDexRules(ext)), 0644); err != nil {
		return fmt.Errorf("cannot write main-dex rules %s: %v", rulesPath, err)
	}
	args := apkJavaArgs(tools, workDir,
		"-Xmx2048M", "-Xss8m",
		"-cp", tools.d8Jar,
		"com.android.tools.r8.D8",
		"--lib", tools.androidJar,
		"--output", dexDir,
		"--min-api", strconv.Itoa(ext.minSdk),
		"--main-dex-rules", rulesPath,
	)
	args = append(args, inputs...)
	if err := runTool(tools.java, args, javaEnv); err != nil {
		return fmt.Errorf("D8 failed while dexing the test app: %v", err)
	}
	dexes, _ := filepath.Glob(filepath.Join(dexDir, "*.dex"))
	if len(dexes) == 0 {
		return fmt.Errorf("D8 produced no dex file in %s — the test APK has no code", dexDir)
	}
	return nil
}

// assembleApk writes the APK zip: every entry of the linked
// .ap_ (manifest, resources.arsc, res/, assets/), then the dex
// files, then the native libraries STORED under lib/<abi>/.
// Entry timestamps are fixed (1980-01-01) so two builds of the
// same extension produce the same bytes.
func assembleApk(linkedApk, dexDir string, ext *apkExt, aars []apkAar, outPath string) error {
	fixedTime := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("cannot create %s: %v", outPath, err)
	}
	zw := zip.NewWriter(f)
	fail := func(err error) error {
		zw.Close()
		f.Close()
		return err
	}
	linked, err := zip.OpenReader(linkedApk)
	if err != nil {
		return fail(fmt.Errorf("cannot open the linked package %s: %v", linkedApk, err))
	}
	for _, entry := range linked.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			linked.Close()
			return fail(fmt.Errorf("cannot read %q from the linked package: %v", entry.Name, err))
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			linked.Close()
			return fail(fmt.Errorf("cannot read %q from the linked package: %v", entry.Name, err))
		}
		hdr := &zip.FileHeader{Name: entry.Name, Method: entry.Method, Modified: fixedTime}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			linked.Close()
			return fail(err)
		}
		if _, err := w.Write(data); err != nil {
			linked.Close()
			return fail(err)
		}
	}
	linked.Close()
	dexes, err := filepath.Glob(filepath.Join(dexDir, "*.dex"))
	if err != nil {
		return fail(err)
	}
	sort.Strings(dexes)
	for _, dex := range dexes {
		data, err := os.ReadFile(dex)
		if err != nil {
			return fail(fmt.Errorf("cannot read dex %s: %v", dex, err))
		}
		hdr := &zip.FileHeader{Name: filepath.Base(dex), Method: zip.Deflate, Modified: fixedTime}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return fail(err)
		}
		if _, err := w.Write(data); err != nil {
			return fail(err)
		}
	}
	// Native libraries: the extension's own .so files, then
	// every surviving AAR's jni/ .so files (first one wins per
	// ABI+name — the same order the AARs were processed in).
	writeSo := func(abi, name, srcPath string) error {
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("cannot read native library %s: %v", srcPath, err)
		}
		hdr := &zip.FileHeader{
			Name:               "lib/" + abi + "/" + name,
			Method:             zip.Store,
			CRC32:              crc32.ChecksumIEEE(data),
			CompressedSize64:   uint64(len(data)),
			UncompressedSize64: uint64(len(data)),
			Modified:           fixedTime,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	seenSo := make(map[string]bool)
	extDir := filepath.Join(filepath.Dir(dexDir), "ext")
	for _, lib := range ext.nativeLibs {
		key := lib.abi + "/" + lib.name
		if seenSo[key] {
			continue
		}
		seenSo[key] = true
		if err := writeSo(lib.abi, lib.name, filepath.Join(extDir, lib.zipPath)); err != nil {
			return fail(err)
		}
	}
	for _, aar := range aars {
		if !aar.hasJni {
			continue
		}
		jniDir := filepath.Join(aar.dir, "jni")
		abis, _ := os.ReadDir(jniDir)
		for _, abiDir := range abis {
			// An ABI outside apkKnownABIs is dropped here —
			// but no longer silently (D-R9): finishApkAar
			// already warned about it when the AAR was
			// exploded, naming the AAR and the library.
			if !abiDir.IsDir() || !apkKnownABIs[abiDir.Name()] {
				continue
			}
			files, _ := os.ReadDir(filepath.Join(jniDir, abiDir.Name()))
			for _, fi := range files {
				if fi.IsDir() || !strings.HasSuffix(fi.Name(), ".so") {
					continue
				}
				key := abiDir.Name() + "/" + fi.Name()
				if seenSo[key] {
					fmt.Printf("AAR %s: native library %s already shipped — keeping the first\n", aar.name, key)
					continue
				}
				seenSo[key] = true
				if err := writeSo(abiDir.Name(), fi.Name(), filepath.Join(jniDir, abiDir.Name(), fi.Name())); err != nil {
					return fail(err)
				}
			}
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ensureApkKeystore generates the debug keystore on first use
// (alias AndroidKey, password android — MIT's debug-keystore
// shape) and reuses it afterwards, so reinstalls keep the same
// signature. It is a DEBUG keystore for a test APK: it lives
// under .AIXFY/apk/ (never in the repo, never a release key).
//
// keytool runs as its main class through tools.java, NOT as the
// keytool binary: <jdk>/bin/keytool is a files-dir binary the app
// cannot exec, and the runner has no --keytool mode — but it does
// not need one. keytool's main class lives in java.base
// (sun.security.tools.keytool.Main, verified against the JDK 17
// modules image: no --add-modules needed), so the runner's plain
// java mode invokes it in-process, exactly like every other jar /
// main-class spawn in the build. tools.java is the runner on
// Android and the real java elsewhere, and the keystore it
// generates is identical either way (the keytool launcher only
// execs this class).
func ensureApkKeystore(tools *apkTools, keystorePath, workDir string, javaEnv []string) error {
	if _, err := os.Stat(keystorePath); err == nil {
		return nil
	}
	args := []string{
		"sun.security.tools.keytool.Main",
		"-genkeypair",
		"-keystore", keystorePath,
		"-alias", "AndroidKey",
		"-storepass", "android",
		"-keypass", "android",
		"-keyalg", "RSA",
		"-keysize", "2048",
		"-validity", "10000",
		"-dname", "CN=Android Debug, O=Android, C=US",
	}
	if err := runTool(tools.java, args, javaEnv); err != nil {
		return fmt.Errorf("keytool failed to generate the debug keystore %s: %v", keystorePath, err)
	}
	return nil
}

// apksignerScriptCmd returns the command to run the apksigner
// wrapper script with args. On Windows the script is
// apksigner.bat, which Go's os/exec cannot execute directly
// (CreateProcess has no .bat handling — a direct exec fails with
// "is not a valid Win32 application"), so it goes through
// cmd /C call, the same shape the Gradle stop uses. The leading
// `call` also keeps cmd from stripping quotes off a
// space-carrying script path. Elsewhere the script runs directly.
func apksignerScriptCmd(script string, args []string) (string, []string) {
	return apksignerScriptCmdFor(runtime.GOOS, script, args)
}

func apksignerScriptCmdFor(goos, script string, args []string) (string, []string) {
	if goos == "windows" {
		return "cmd.exe", append([]string{"/C", "call", script}, args...)
	}
	return script, args
}

// signApk signs the zipaligned APK with the debug keystore —
// via `java -jar apksigner.jar` when the jar is present, else
// the apksigner wrapper script.
func signApk(tools *apkTools, keystorePath, inApk, outApk, workDir string, javaEnv []string) error {
	common := []string{
		"sign",
		"--ks", keystorePath,
		"--ks-key-alias", "AndroidKey",
		"--ks-pass", "pass:android",
		"--key-pass", "pass:android",
		"--out", outApk,
		inApk,
	}
	if tools.apksignerJar != "" {
		args := apkJavaArgs(tools, workDir, "-jar", tools.apksignerJar)
		args = append(args, common...)
		if err := runTool(tools.java, args, javaEnv); err != nil {
			return fmt.Errorf("apksigner failed to sign the test APK: %v", err)
		}
		return nil
	}
	exe, args := apksignerScriptCmd(tools.apksignerScript, common)
	if err := runTool(exe, args, javaEnv); err != nil {
		return fmt.Errorf("apksigner failed to sign the test APK: %v", err)
	}
	return nil
}

// verifyApk checks the finished APK four ways, and fails
// loudly on the first failure — an APK that fails any of these
// is not reported as a success:
//   - apksigner verify (the signature is valid),
//   - zipalign -c (the alignment survived signing),
//   - aapt2 dump badging (package, SDK versions and the
//     launchable activity are what the manifest said),
//   - the dex defines Screen1 and every component class.
func verifyApk(ext *apkExt, tools *apkTools, aars []apkAar, apkPath, workDir string, javaEnv []string) error {
	if tools.apksignerJar != "" {
		args := apkJavaArgs(tools, workDir, "-jar", tools.apksignerJar, "verify", "--verbose", apkPath)
		out, err := runToolOutput(tools.java, args, javaEnv)
		if err != nil {
			return fmt.Errorf("apksigner verify failed on %s: %v", apkPath, err)
		}
		if !strings.Contains(out, "Verifies") {
			return fmt.Errorf("apksigner verify did not confirm the signature on %s:\n%s", apkPath, out)
		}
	} else {
		exe, args := apksignerScriptCmd(tools.apksignerScript, []string{"verify", "--verbose", apkPath})
		if _, err := runToolOutput(exe, args, javaEnv); err != nil {
			return fmt.Errorf("apksigner verify failed on %s: %v", apkPath, err)
		}
	}
	if tools.goZipalign {
		if err := zipAlignCheckFile(apkPath); err != nil {
			return fmt.Errorf("zipalign check failed on %s (the APK is not 4-byte aligned): %v", apkPath, err)
		}
	} else if _, err := runToolOutput(tools.zipalign, []string{"-c", "-v", "4", apkPath}, javaEnv); err != nil {
		return fmt.Errorf("zipalign check failed on %s (the APK is not 4-byte aligned): %v", apkPath, err)
	}
	badging, err := runAapt2Output(tools.aapt2, []string{"dump", "badging", apkPath}, javaEnv)
	if err != nil {
		return fmt.Errorf("aapt2 dump badging failed on %s: %v", apkPath, err)
	}
	if !strings.Contains(badging, "package: name='"+ext.appPackage+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK package is not %s:\n%s", ext.appPackage, tailLines(badging, 10))
	}
	if !strings.Contains(badging, "minSdkVersion:'"+strconv.Itoa(ext.minSdk)+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK minSdk is not %d:\n%s", ext.minSdk, tailLines(badging, 10))
	}
	if !strings.Contains(badging, "targetSdkVersion:'"+strconv.Itoa(apkTargetSdk)+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK targetSdk is not %d:\n%s", apkTargetSdk, tailLines(badging, 10))
	}
	if !strings.Contains(badging, "launchable-activity: name='"+ext.appPackage+".Screen1'") {
		return fmt.Errorf("aapt2 dump badging finds no launchable Screen1 activity in %s:\n%s", apkPath, tailLines(badging, 10))
	}
	classes, err := apkDexClasses(apkPath)
	if err != nil {
		return fmt.Errorf("cannot read the dex in %s: %v", apkPath, err)
	}
	if !classes[ext.appPackage+".Screen1"] {
		return fmt.Errorf("the dex in %s holds no %s.Screen1 class — the test screen did not make it into the APK", apkPath, ext.appPackage)
	}
	for _, c := range ext.components {
		if !classes[c.typ] {
			return fmt.Errorf("the dex in %s holds no %s class — the component did not make it into the APK", apkPath, c.typ)
		}
	}
	// R classes: the dex code reads its resources through R
	// fields, so a referenced R class the dex does not define
	// kills the app with NoClassDefFoundError on the first
	// resource read — before any activity starts (the startup
	// provider reads androidx.startup.R$string first). The
	// check covers every R class the dex references, not just
	// the startup ones. A missing R class is a build failure
	// when its package's R.txt declares that resource type —
	// the generator should have produced it. A missing R class
	// no R.txt in the build declares is warned about, not
	// failed: the resource exists in no library the build
	// knows, so there is nothing to generate it from (MIT
	// ships the same shape for code whose resources live in
	// a library the app never links, and those fields are
	// read only on paths a test app never takes — a view
	// constructor that never runs, because the screen is
	// built programmatically — and an extension that uses
	// such a view declares its AAR, which does have an
	// R.txt).
	decl, err := apkDeclaredRSymbols(aars, ext.appPackage, filepath.Join(workDir, "symbols", "R.txt"))
	if err != nil {
		return fmt.Errorf("cannot read the R.txt sources for the R check in %s: %v", apkPath, err)
	}
	referenced, err := apkDexReferencedTypes(apkPath)
	if err != nil {
		return fmt.Errorf("cannot read the dex references in %s: %v", apkPath, err)
	}
	if missing := missingRClasses(classes, referenced); len(missing) > 0 {
		failed, warned := partitionMissingRClasses(missing, decl)
		if len(warned) > 0 {
			fmt.Printf("warning: the dex in %s reads %d R classes no R.txt in the build declares (%s) — nothing can generate them, and their fields are read only on paths a test app never takes, so the APK is still shippable; if an extension ever uses those resources, it must declare the library's AAR\n", apkPath, len(warned), strings.Join(firstN(warned, 5), ", "))
		}
		if len(failed) > 0 {
			shown := failed
			extra := ""
			if len(shown) > 5 {
				extra = fmt.Sprintf(", ... (%d more)", len(shown)-5)
				shown = shown[:5]
			}
			return fmt.Errorf("the dex in %s reads %d R classes it does not define (%s%s) — the code reads resources through R fields, so the app dies with NoClassDefFoundError on the first resource read; the R classes were not generated or not dexed", apkPath, len(failed), strings.Join(shown, ", "), extra)
		}
	}
	// R fields: a referenced R field the dex does not define
	// throws NoSuchFieldError on the first read — the same
	// crash class, one step later. This is the backstop for
	// the symbols the R generator skipped (dead entries in an
	// AAR's merged R.txt): if a skipped symbol IS read by the
	// code, the build fails here instead of shipping a
	// crashing APK. The split is by declaration, not by
	// package: a field fails when its (type, name) is declared
	// in any R.txt in the build (an AAR's or the app's) — the
	// resource exists, so the generator should have produced
	// the field — and warns when it is declared in none, which
	// no generation step can fix.
	definedFields, err := apkDexDefinedFields(apkPath)
	if err != nil {
		return fmt.Errorf("cannot read the dex fields in %s: %v", apkPath, err)
	}
	referencedFields, err := apkDexReferencedFields(apkPath)
	if err != nil {
		return fmt.Errorf("cannot read the dex field references in %s: %v", apkPath, err)
	}
	if missing := missingRFields(definedFields, referencedFields); len(missing) > 0 {
		failed, warned := partitionMissingRFields(missing, decl)
		if len(warned) > 0 {
			fmt.Printf("warning: the dex in %s reads %d R fields no R.txt in the build declares (%s) — same reason as above, never read on a test app's paths\n", apkPath, len(warned), strings.Join(firstN(warned, 5), ", "))
		}
		if len(failed) > 0 {
			shown := failed
			extra := ""
			if len(shown) > 5 {
				extra = fmt.Sprintf(", ... (%d more)", len(shown)-5)
				shown = shown[:5]
			}
			return fmt.Errorf("the dex in %s reads %d R fields it does not define (%s%s) — the code reads resources through R fields, so the app dies with NoSuchFieldError on the first resource read; a skipped R.txt symbol is actually read by the code", apkPath, len(failed), strings.Join(shown, ", "), extra)
		}
	}
	return nil
}

// apkRDeclarations is the set of R symbols every R.txt in
// the build declares: the app's R.txt (the final merged IDs)
// and every AAR's R.txt (its own symbols, per package). The
// R checks partition a missing class or field by whether it
// is declared here — a declared symbol exists as a resource,
// so the generator should have produced it, and its absence
// is a build failure; an undeclared one names a resource no
// library in the build ever shipped, so no generation step
// can produce it and it is warned about instead.
type apkRDeclarations struct {
	symbols map[string]bool // typ + "\x00" + name, from every R.txt
	// typesByPackage lists, per lowercased package, the R
	// types that package's AAR R.txt declares — the app's own
	// types under the app package, from its R.txt (the
	// app's R.java defines one inner class per type in the
	// merged table).
	typesByPackage map[string]map[string]bool
}

// apkDeclaredRSymbols reads the app's R.txt and every AAR's
// R.txt into an apkRDeclarations. An AAR with no R.txt
// declares nothing. A malformed R.txt fails loudly — the
// generator already parsed these same files, so a failure
// here is a bug, not a user error.
func apkDeclaredRSymbols(aars []apkAar, appPackage, appRTxtPath string) (*apkRDeclarations, error) {
	decl := &apkRDeclarations{symbols: make(map[string]bool), typesByPackage: make(map[string]map[string]bool)}
	addSymbols := func(pkg string, symbols []apkRTxtSymbol) {
		types := decl.typesByPackage[strings.ToLower(pkg)]
		if types == nil {
			types = make(map[string]bool)
			decl.typesByPackage[strings.ToLower(pkg)] = types
		}
		for _, s := range symbols {
			decl.symbols[s.typ+"\x00"+s.name] = true
			types[s.typ] = true
		}
	}
	appData, err := os.ReadFile(appRTxtPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read the app's R.txt at %s: %v", appRTxtPath, err)
	}
	appSymbols, err := parseApkRTxt(appData, appRTxtPath)
	if err != nil {
		return nil, err
	}
	addSymbols(appPackage, appSymbols)
	for _, aar := range aars {
		if aar.dir == "" {
			continue
		}
		rtxtPath := filepath.Join(aar.dir, "R.txt")
		libData, err := os.ReadFile(rtxtPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue // no resources, declares nothing
			}
			return nil, fmt.Errorf("cannot read R.txt from AAR %s: %v", aar.name, err)
		}
		pkg, err := apkManifestPackageFile(filepath.Join(aar.dir, "AndroidManifest.xml"), aar.name)
		if err != nil {
			return nil, err
		}
		libSymbols, err := parseApkRTxt(libData, rtxtPath)
		if err != nil {
			return nil, fmt.Errorf("AAR %s: %v", aar.name, err)
		}
		addSymbols(pkg, libSymbols)
	}
	return decl, nil
}

// declaresClass reports whether an R class pkg.R$type should
// have been generated: the package's AAR R.txt declares at
// least one symbol of that type (the generator writes one
// inner class per type it sees), or, for the bare pkg.R,
// declares any symbol at all.
func (d *apkRDeclarations) declaresClass(pkg, typ string) bool {
	types := d.typesByPackage[strings.ToLower(pkg)]
	if types == nil {
		return false
	}
	if typ == "" {
		return len(types) > 0
	}
	return types[typ]
}

// apkRPackage returns the package of an R class
// (com.example.R$drawable -> com.example), or "" when the
// name is not an R class.
func apkRPackage(name string) string {
	if i := strings.Index(name, ".R$"); i >= 0 {
		return name[:i]
	}
	if strings.HasSuffix(name, ".R") {
		return name[:len(name)-2]
	}
	return ""
}

// partitionMissingRClasses splits missing R classes into the
// ones the build should have generated (failed) and the ones
// no R.txt in the build declares (warned). A "Class.field"
// entry is never a class; a plain class entry IS the class.
func partitionMissingRClasses(missing []string, decl *apkRDeclarations) (failed, warned []string) {
	for _, m := range missing {
		pkg := apkRPackage(m)
		typ := ""
		if i := strings.Index(m, ".R$"); i >= 0 {
			typ = m[i+3:]
		}
		if decl.declaresClass(pkg, typ) {
			failed = append(failed, m)
		} else {
			warned = append(warned, m)
		}
	}
	return failed, warned
}

// partitionMissingRFields splits missing "Class.field" entries
// the same way: a field fails when its (type, name) is declared
// in any R.txt in the build (an AAR's or the app's) — the
// resource exists, so the generator should have produced the
// field — and warns when it is declared in none.
func partitionMissingRFields(missing []string, decl *apkRDeclarations) (failed, warned []string) {
	for _, m := range missing {
		j := strings.LastIndex(m, ".")
		if j < 0 {
			warned = append(warned, m)
			continue
		}
		class, name := m[:j], m[j+1:]
		typ := ""
		if i := strings.Index(class, ".R$"); i >= 0 {
			typ = class[i+3:]
		}
		if typ != "" && decl.symbols[typ+"\x00"+name] {
			failed = append(failed, m)
		} else {
			warned = append(warned, m)
		}
	}
	return failed, warned
}

// firstN returns the first n entries of a sorted list (or
// all of it when shorter), for warning/error messages.
func firstN(list []string, n int) []string {
	if len(list) > n {
		return list[:n]
	}
	return list
}

// apkDexClasses lists every class the APK's dex files define.
func apkDexClasses(apkPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string]bool)
	for _, f := range zr.File {
		if !isDexEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		names, err := dexClassNames(data)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the APK: %v", f.Name, err)
		}
		for name := range names {
			out[name] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the APK holds no dex file at all")
	}
	return out, nil
}

// apkDexReferencedTypes lists every class type the APK's dex
// files reference — defined classes plus types only named by
// the code — so the R check can see a read of a class the dex
// does not define.
func apkDexReferencedTypes(apkPath string) (map[string]bool, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string]bool)
	for _, f := range zr.File {
		if !isDexEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		names, err := dexReferencedTypes(data)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the APK: %v", f.Name, err)
		}
		for name := range names {
			out[name] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the APK holds no dex file at all")
	}
	return out, nil
}

// isApkRClass reports whether a class name is an R class:
// com.example.R or com.example.R$drawable. The framework's
// own android.R is not one — it resolves against the device,
// never from the dex.
func isApkRClass(name string) bool {
	if strings.HasPrefix(name, "android.") {
		return false
	}
	if strings.HasSuffix(name, ".R") {
		return true
	}
	return strings.Contains(name, ".R$")
}

// missingRClasses returns the R classes the dex code reads but
// the dex does not define, sorted — the classes whose absence
// kills the app with NoClassDefFoundError on the first
// resource read.
func missingRClasses(defined, referenced map[string]bool) []string {
	var missing []string
	for name := range referenced {
		if isApkRClass(name) && !defined[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

// apkDexReferencedFields lists every field the APK's dex files'
// code references, as class -> field names.
func apkDexReferencedFields(apkPath string) (map[string]map[string]bool, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string]map[string]bool)
	seenDex := false
	for _, f := range zr.File {
		if !isDexEntry(f.Name) {
			continue
		}
		seenDex = true
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		names, err := dexReferencedFields(data)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the APK: %v", f.Name, err)
		}
		for class, fields := range names {
			if out[class] == nil {
				out[class] = make(map[string]bool)
			}
			for name := range fields {
				out[class][name] = true
			}
		}
	}
	if !seenDex {
		return nil, fmt.Errorf("the APK holds no dex file at all")
	}
	return out, nil
}

// apkDexDefinedFields lists every field the APK's dex files'
// classes define, as class -> field names.
func apkDexDefinedFields(apkPath string) (map[string]map[string]bool, error) {
	zr, err := zip.OpenReader(apkPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string]map[string]bool)
	seenDex := false
	for _, f := range zr.File {
		if !isDexEntry(f.Name) {
			continue
		}
		seenDex = true
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		names, err := dexDefinedFields(data)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s in the APK: %v", f.Name, err)
		}
		for class, fields := range names {
			if out[class] == nil {
				out[class] = make(map[string]bool)
			}
			for name := range fields {
				out[class][name] = true
			}
		}
	}
	if !seenDex {
		return nil, fmt.Errorf("the APK holds no dex file at all")
	}
	return out, nil
}

// missingRFields returns the R fields the dex code reads but
// the dex does not define, as "Class.field", sorted — the
// fields whose absence kills the app with NoSuchFieldError
// on the first resource read.
func missingRFields(defined, referenced map[string]map[string]bool) []string {
	var missing []string
	for class, fields := range referenced {
		if !isApkRClass(class) {
			continue
		}
		for name := range fields {
			if !defined[class][name] {
				missing = append(missing, class+"."+name)
			}
		}
	}
	sort.Strings(missing)
	return missing
}
