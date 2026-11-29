package commands

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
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
//     screen and every component type.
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
// Output: out/<slug>-test.apk (or --output), signed and
// zipaligned, verified with apksigner verify, zipalign -c,
// aapt2 dump badging, and a dex read proving the screen and
// every component class are in the dex.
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

// apkOptions are the `aixfy apk` flags.
type apkOptions struct {
	// aixPath is an explicit .aix path, or "" to use out/.
	aixPath string
	// buildFirst rebuilds the extension before packaging it.
	buildFirst bool
	// output overrides the APK path (default out/<slug>-test.apk).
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
	aixPath, err := resolveApkTarget(fs, lgr, lib, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
	}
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
	tools, err := locateApkTools(fs, lib)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy apk: %v\n", err)
		return 1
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
	if err := buildApk(fs, ext, tools, workDir, opts); err != nil {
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
	matches, err := filepath.Glob(filepath.Join(fs.Cwd, "out", "*.aix"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 && !opts.buildFirst {
		fmt.Println("No .aix in out/ — building the extension first.")
		if err := runExtensionBuild(fs, lgr, lib); err != nil {
			return "", err
		}
		matches, err = filepath.Glob(filepath.Join(fs.Cwd, "out", "*.aix"))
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
	aixPath           string
	pkgDir            string
	slug              string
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
	byBase := make(map[string]*zip.File)
	var pkgDir string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if pkgDir == "" {
			if i := strings.IndexByte(f.Name, '/'); i > 0 {
				pkgDir = f.Name[:i]
			}
		}
		if _, ok := byBase[filepath.Base(f.Name)]; !ok {
			byBase[filepath.Base(f.Name)] = f
		}
	}
	ext := &apkExt{aixPath: aixPath, pkgDir: pkgDir, minSdk: apkMinSdkFloor}
	ext.slug = apkSlugFromAixName(filepath.Base(aixPath))
	ext.appPackage = "aixfy.test." + ext.slug

	descFile, ok := byBase["components.json"]
	if !ok {
		descFile, ok = byBase["component.json"]
	}
	if !ok {
		return nil, fmt.Errorf("%q holds no components.json — it cannot have passed `aixfy check`", aixPath)
	}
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

	infoFile, ok := byBase["component_build_infos.json"]
	if !ok {
		infoFile, ok = byBase["component_build_info.json"]
	}
	if !ok {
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
		if len(parts) != 4 || parts[0] != pkgDir || parts[1] != "files" {
			continue
		}
		if !apkKnownABIs[parts[2]] {
			continue
		}
		ext.nativeLibs = append(ext.nativeLibs, apkNativeLib{abi: parts[2], name: parts[3], zipPath: f.Name})
	}
	sort.Slice(ext.nativeLibs, func(i, j int) bool {
		if ext.nativeLibs[i].abi != ext.nativeLibs[j].abi {
			return ext.nativeLibs[i].abi < ext.nativeLibs[j].abi
		}
		return ext.nativeLibs[i].name < ext.nativeLibs[j].name
	})
	return ext, nil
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
// file name: strip the version suffix (-v1.0.0), take the last
// dot segment, lowercase it, keep [a-z0-9_], and make sure it
// starts with a letter — so "com.example.props.proptest-v1.0.aix"
// becomes "proptest" and the app package is aixfy.test.proptest.
func apkSlugFromAixName(base string) string {
	base = strings.TrimSuffix(base, ".aix")
	if i := strings.LastIndex(base, "-v"); i > 0 {
		if _, err := strconv.Atoi(string(base[i+2])); err == nil {
			base = base[:i]
		}
	}
	if i := strings.LastIndexByte(base, '.'); i >= 0 {
		base = base[i+1:]
	}
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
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

// apkTools are the external tools the APK pipeline needs.
type apkTools struct {
	javaHome   string
	javac      string
	java       string
	keytool    string
	androidJar string
	d8Jar      string
	aapt2      string
	zipalign   string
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
	t := &apkTools{}
	javaHome, err := fs.JavaHomeDir()
	if err != nil {
		return nil, fmt.Errorf("no JDK found (%v) — the test APK needs javac, java and keytool: install a JDK 17+ and set JAVA_HOME to it, or put java on PATH", err)
	}
	t.javaHome = javaHome
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	t.javac = filepath.Join(javaHome, "bin", "javac"+exeSuffix)
	if _, err := os.Stat(t.javac); err != nil {
		return nil, fmt.Errorf("no javac in the JDK at %q — the test APK compiles its test screen with javac: install a full JDK (not a JRE)", javaHome)
	}
	t.java = fs.JavaExe()
	if t.java == "" {
		return nil, fmt.Errorf("no java executable found for the JDK at %q — the test APK runs D8 and apksigner with java", javaHome)
	}
	t.keytool = filepath.Join(javaHome, "bin", "keytool"+exeSuffix)
	if _, err := os.Stat(t.keytool); err != nil {
		return nil, fmt.Errorf("no keytool in the JDK at %q — the test APK signs with a generated debug keystore: install a full JDK (not a JRE)", javaHome)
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
	if aapt2, err := findBuildToolsBinary(fs, "aapt2", runtime.GOOS); err != nil {
		return nil, err
	} else {
		t.aapt2 = aapt2
	}
	if zipalign, err := findBuildToolsBinary(fs, "zipalign", runtime.GOOS); err != nil {
		return nil, err
	} else {
		t.zipalign = zipalign
	}
	// apksigner: the jar first (java -jar needs no java on
	// PATH), the wrapper script as fallback.
	if jar, err := findBuildToolsJar(fs, "apksigner.jar", runtime.GOOS); err == nil {
		t.apksignerJar = jar
	} else if script, err2 := findBuildToolsBinary(fs, "apksigner", runtime.GOOS); err2 == nil {
		t.apksignerScript = script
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

// findBuildToolsBinary locates a binary from the Android SDK
// build-tools — the same probe order as findAidlTool: the SDK
// from ANDROID_HOME/ANDROID_SDK_ROOT, then the Android Studio
// default SDK root on Windows, then PATH, then a bundled
// build-tools/ in the tool tree. The highest build-tools version
// wins. A missing tool fails loudly naming every place checked
// and how to install it.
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
		if goos == "windows" {
			if sdkRoot := defaultWindowsSDKRoot(); sdkRoot != "" {
				checked = append(checked, "LOCALAPPDATA="+sdkRoot)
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
	what := "the `" + name + "` tool"
	if isJar {
		what = "the `" + name + "` jar"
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
func runTool(exe string, args []string, extraEnv []string) error {
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed: %v\n%s", filepath.Base(exe), err, tailLines(string(out), 30))
	}
	return nil
}

// runToolOutput is runTool, but returns the combined output on
// success (for tools whose output is parsed, like aapt2 dump).
func runToolOutput(exe string, args []string, extraEnv []string) (string, error) {
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s failed: %v\n%s", filepath.Base(exe), err, tailLines(string(out), 30))
	}
	return string(out), nil
}

func tailLines(s string, n int) string {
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
// the finished APK (default out/<slug>-test.apk, or --output).
// Every step fails loudly with the step and the tool named;
// nothing here ever claims an APK exists when one was not
// produced.
func buildApk(fs *services.FileService, ext *apkExt, tools *apkTools, workDir string, opts apkOptions) error {
	javaEnv := apkJavaEnv(tools, workDir)

	// 1. Unpack the .aix.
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
	// when the extension ships none of them.
	aars, err := prepareApkAars(ext, tools, extDir, workDir)
	if err != nil {
		return err
	}
	// 4. Resources: the extension's own xmls + the two files
	// MIT always writes, then one aapt2 compile per res dir.
	resDir := filepath.Join(workDir, "res")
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
	if err := compileApkScreen(ext, tools, screenJava, classesDir, aars, workDir, javaEnv); err != nil {
		return err
	}
	// 7. aapt2 link.
	linkedApk := filepath.Join(workDir, "app.ap_")
	if err := linkApk(tools, manifestPath, resZips, assetsDir, linkedApk, workDir, javaEnv); err != nil {
		return err
	}
	// 8. D8.
	dexDir := filepath.Join(workDir, "dex")
	if err := os.MkdirAll(dexDir, 0755); err != nil {
		return fmt.Errorf("cannot create dex dir %s: %v", dexDir, err)
	}
	if err := dexApk(ext, tools, classesDir, aars, dexDir, workDir, javaEnv); err != nil {
		return err
	}
	// 9. Assemble, zipalign, sign.
	unsignedApk := filepath.Join(workDir, "unsigned.apk")
	if err := assembleApk(linkedApk, dexDir, ext, aars, unsignedApk); err != nil {
		return err
	}
	alignedApk := filepath.Join(workDir, "aligned.apk")
	if err := runTool(tools.zipalign, []string{"-f", "4", unsignedApk, alignedApk}, javaEnv); err != nil {
		return fmt.Errorf("zipalign failed on the test APK: %v", err)
	}
	keystorePath := filepath.Join(workDir, "debug.keystore")
	if err := ensureApkKeystore(tools, keystorePath, workDir, javaEnv); err != nil {
		return err
	}
	signedApk := filepath.Join(workDir, "signed.apk")
	if err := signApk(tools, keystorePath, alignedApk, signedApk, workDir, javaEnv); err != nil {
		return err
	}
	outPath := opts.output
	if outPath == "" {
		outPath = filepath.Join(fs.Cwd, "out", ext.slug+"-test.apk")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return fmt.Errorf("cannot create output dir %s: %v", filepath.Dir(outPath), err)
	}
	if err := copyFileBytes(signedApk, outPath); err != nil {
		return fmt.Errorf("cannot write the test APK to %s: %v", outPath, err)
	}
	// 10. Verify the finished APK — and only then report
	// success. A verification failure here means the file in
	// out/ is not a shippable test APK, so it is removed again.
	if err := verifyApk(ext, tools, outPath, workDir, javaEnv); err != nil {
		_ = os.Remove(outPath)
		return err
	}
	fi, _ := os.Stat(outPath)
	fmt.Printf("Test APK: %s (%s)\n", outPath, formatBytes(fi.Size()))
	fmt.Printf("  package %s, minSdk %d, targetSdk %d, %d component%s, signed (debug keystore), zipaligned\n", ext.appPackage, ext.minSdk, apkTargetSdk, len(ext.components), pluralS(len(ext.components)))
	for _, c := range ext.components {
		fmt.Printf("  %s — %s\n", c.name, c.typ)
	}
	fmt.Println("Verified: apksigner signature OK, zipalign OK, badging OK, every component class is in the dex.")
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
		if p == "android.permission.WRITE_EXTERNAL_STORAGE" && ext.minSdk < 29 {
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
	b.WriteString("    <activity android:name=\".Screen1\" android:exported=\"true\" android:screenOrientation=\"portrait\" android:windowSoftInputMode=\"stateHidden\" android:configChanges=\"orientation|screenSize|keyboardHidden|keyboard|screenLayout|smallestScreenSize\">\n")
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
func prepareApkAars(ext *apkExt, tools *apkTools, extDir, workDir string) ([]apkAar, error) {
	// The classes D8 already gets from the runtime jars, the
	// support jars and the extension's own AndroidRuntime.jar —
	// anything in here must not come from an AAR as well.
	provided, err := apkDexProvidedClasses(tools, filepath.Join(extDir, ext.pkgDir, "files", "AndroidRuntime.jar"))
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
		if err := finishApkAar(aarPath, &aar, provided, workDir); err != nil {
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
		aarPath, err := resolveApkThemeAarFile(th.coord)
		if err != nil {
			return nil, err
		}
		aar := apkAar{name: filepath.Base(aarPath), pkg: th.pkg}
		if err := finishApkAar(aarPath, &aar, provided, workDir); err != nil {
			return nil, err
		}
		themeAars = append(themeAars, aar)
	}
	// Theme AARs first, so they have the lowest overlay
	// priority — the extension's AARs and the app's own res win
	// any conflict, the way Gradle orders libraries before the
	// app.
	return append(themeAars, aars...), nil
}

// finishApkAar explodes one AAR and finishes it for the build:
// its classes.jar is duplicate-filtered against the classes D8
// already gets (see apkDexProvidedClasses), its res/assets/jni
// dirs are recorded. The kept classes join `provided`, so a
// later AAR never dexes the same class twice.
func finishApkAar(aarPath string, aar *apkAar, provided map[string]bool, workDir string) error {
	aar.dir = filepath.Join(workDir, "aars", strings.TrimSuffix(aar.name, ".aar"))
	if err := extractZipFile(aarPath, aar.dir); err != nil {
		return fmt.Errorf("cannot explode AAR %s: %v", aar.name, err)
	}
	classesJar := filepath.Join(aar.dir, "classes.jar")
	if fi, err := os.Stat(classesJar); err == nil && !fi.IsDir() {
		filtered, kept, dropped, err := apkFilterClassesJar(classesJar, provided, filepath.Join(workDir, "aars-filtered", strings.TrimSuffix(aar.name, ".aar")+"-filtered.jar"))
		if err != nil {
			return fmt.Errorf("cannot filter duplicate classes out of %s: %v", aar.name, err)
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
	return nil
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

// resolveApkThemeAarFile fetches one theme AAR (local Maven store
// first, Google Maven on a miss — the resolver's defaults include
// dl.google.com) and returns its file path. A missing AAR fails
// loudly naming the coordinate — a test APK without it builds
// fine but crashes on launch, which is worse than no APK.
func resolveApkThemeAarFile(coord string) (string, error) {
	res := resolver.NewArtifactResolver(nil)
	defer res.CloseHttpConn()
	aarPath, err := res.DownloadArtifact(resolver.Artifact{
		Coordinate: coord,
		Packaging:  "aar",
	})
	if err != nil {
		return "", fmt.Errorf("cannot fetch the appcompat AAR %s for the test APK's theme — the AppTheme style needs its resources, and without them the app crashes on launch: %v (run `aixfy sync` or check the network and retry)", coord, err)
	}
	return aarPath, nil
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

// apkDexProvidedClasses lists every class the dex inputs other
// than the AARs already provide: the runtime jar, kawa, the 32
// support jars and the extension's own AndroidRuntime.jar. The
// list is the dedup set for AAR classes.jar filtering — a class
// in here must not come from an AAR as well, or D8 fails on the
// duplicate.
func apkDexProvidedClasses(tools *apkTools, extAndroidRuntimeJar string) (map[string]bool, error) {
	provided := make(map[string]bool)
	jars := append([]string{tools.runtimeJar, tools.kawaJar}, tools.supportJars...)
	jars = append(jars, extAndroidRuntimeJar)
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
	var m struct {
		XMLName xml.Name
		Package string `xml:"package,attr"`
	}
	if err := xml.Unmarshal(data, &m); err != nil {
		return "", fmt.Errorf("cannot parse AndroidManifest.xml from AAR %s: %v", filepath.Base(aarPath), err)
	}
	if strings.TrimSpace(m.Package) == "" {
		return "", fmt.Errorf("AAR %s declares no package in its AndroidManifest.xml — MIT refuses AARs without a package name, and so does this build", filepath.Base(aarPath))
	}
	return strings.ToLower(strings.TrimSpace(m.Package)), nil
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
	for _, s := range ext.xmls {
		i := strings.IndexByte(s, ':')
		if i < 0 {
			return nil, "", fmt.Errorf("component_build_infos.json holds a malformed xmls entry %q — MIT's form is \"dir/name:content\"", s)
		}
		rel, content := s[:i], s[i+1:]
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
	for _, asset := range ext.assets {
		src := filepath.Join(extDir, ext.pkgDir, "assets", asset)
		if _, err := os.Stat(src); err != nil {
			src = filepath.Join(extDir, ext.pkgDir, "assets", filepath.Base(asset))
		}
		if _, err := os.Stat(src); err != nil {
			return nil, "", fmt.Errorf("component_build_infos.json lists asset %q but the unpacked .aix holds no such file under %s/assets/", asset, ext.pkgDir)
		}
		if err := copyFileBytes(src, filepath.Join(extAssetsDir, filepath.Base(asset))); err != nil {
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
		_ = filepath.WalkDir(aarAssets, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(aarAssets, path)
			target := filepath.Join(assetsDir, rel)
			if seenAssets[rel] {
				fmt.Printf("AAR %s: asset %s already shipped by an earlier AAR — keeping the first\n", aar.name, rel)
				return nil
			}
			seenAssets[rel] = true
			_ = os.MkdirAll(filepath.Dir(target), 0755)
			if err := copyFileBytes(path, target); err != nil {
				return err
			}
			return nil
		})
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
		if err := runTool(tools.aapt2, []string{"compile", "--dir", dir, "-o", out, "--no-crunch"}, javaEnv); err != nil {
			return fmt.Errorf("aapt2 compile failed on the %s resources in %s: %v", tag, dir, err)
		}
		resZips = append(resZips, out)
		return nil
	}
	for _, aar := range aars {
		if aar.resDir == "" {
			continue
		}
		if err := compileRes(aar.resDir, "aar-"+strings.TrimSuffix(aar.name, ".aar")); err != nil {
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
	if err := runTool(tools.javac, args, javaEnv); err != nil {
		return fmt.Errorf("javac failed on the generated test screen %s: %v", screenJava, err)
	}
	return nil
}

// linkApk runs aapt2 link, with MIT's link flags (minus
// --proto-format, which is the AAB path): the framework jar,
// one -R per compiled res zip, the assets dir, and the
// manifest.
func linkApk(tools *apkTools, manifestPath string, resZips []string, assetsDir, outPath, workDir string, javaEnv []string) error {
	args := []string{
		"link",
		"-o", outPath,
		"-I", tools.androidJar,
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
	if err := runTool(tools.aapt2, args, javaEnv); err != nil {
		return fmt.Errorf("aapt2 link failed on the test app: %v", err)
	}
	return nil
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
func ensureApkKeystore(tools *apkTools, keystorePath, workDir string, javaEnv []string) error {
	if _, err := os.Stat(keystorePath); err == nil {
		return nil
	}
	args := []string{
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
	if err := runTool(tools.keytool, args, javaEnv); err != nil {
		return fmt.Errorf("keytool failed to generate the debug keystore %s: %v", keystorePath, err)
	}
	return nil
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
	if err := runTool(tools.apksignerScript, common, javaEnv); err != nil {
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
func verifyApk(ext *apkExt, tools *apkTools, apkPath, workDir string, javaEnv []string) error {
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
		if _, err := runToolOutput(tools.apksignerScript, []string{"verify", "--verbose", apkPath}, javaEnv); err != nil {
			return fmt.Errorf("apksigner verify failed on %s: %v", apkPath, err)
		}
	}
	if _, err := runToolOutput(tools.zipalign, []string{"-c", "-v", "4", apkPath}, javaEnv); err != nil {
		return fmt.Errorf("zipalign check failed on %s (the APK is not 4-byte aligned): %v", apkPath, err)
	}
	badging, err := runToolOutput(tools.aapt2, []string{"dump", "badging", apkPath}, javaEnv)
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
	return nil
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
