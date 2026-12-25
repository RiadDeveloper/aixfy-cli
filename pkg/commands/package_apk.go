package commands

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/spf13/cobra"
)

// `aixfy package-apk` — the hidden command that builds the Aixfy
// Android app itself as a signed APK.
//
// Hidden on purpose (Hidden: true, and NOT in README): only the
// owner builds this APK — the command name is not advertised,
// and a release build additionally needs his signing keystore
// (see the signing rules below). The app shell and the Termux
// files it packages live under apk/ in the install tree; the
// CLI binary it ships is the same binary this command runs
// from, built for Android (GOOS=android GOARCH=arm64), so new
// CLI commands appear in the app automatically — there is no
// separate app-side command list to update.
//
// Pipeline (mirrors the proven `aixfy apk` pipeline in apk.go,
// reusing its helpers wherever they fit — findBuildToolsPathForGOOS,
// ensureApkKeystore, apkDexClasses, apkDirHasFiles, runTool,
// apkJavaEnv, apkJavaArgs, tailLines, checkELFMatchesABI):
//  1. template (shell manifest + Java + res, Termux files),
//     CLI bundle zip, Gradle launcher jar
//  2. Go Android binary -> lib/arm64-v8a/libaixfy.so
//     (16 KB ELF alignment checked, like every shipped .so)
//  3. aapt2 compile + link (writes R.java), javac shell + R.java,
//     D8 dex
//  4. assemble (linked package + dex + .so + assets), zipalign
//     with the pure-Go implementation in zipalign.go, sign,
//     verify (apksigner, zipalign -c, aapt2 badging, dex classes)
//
// Signing — there is NO unsigned build, ever:
//   - --keystore <release keystore>: release-signed. Password
//     from --keystore-pass or AIXFY_APK_KEYSTORE_PASS (flag
//     wins); --key-pass defaults to the keystore password.
//     The keystore itself is never committed (see
//     apk/Aixfy APK/packaging/signing.md).
//   - --debug: a debug keystore generated on first use at
//     ~/.aixfy/apk-debug.keystore (outside the repo, same shape
//     as the test APK's debug keystore) and reused after.
//   - neither: the command refuses loudly, before building
//     anything — a silent unsigned APK must never exist.
//
// Seam: this file (plus its test), the one registration line in
// runner.go, the release.sh step, and docs under apk/ are the
// only places that may mention this command — see
// TestPackageApkSeam. Removing the APK means deleting apk/,
// this file, the runner line and the release.sh step.

// apkTemplateDirName is the folder under apk/ that holds the app
// shell, the Termux files and the packaging notes.
const apkTemplateDirName = "Aixfy APK"

// packageApkTemplateEnv is how the app points the on-device CLI at
// the template it extracted from the APK assets (TermuxSetup sets
// it); the desktop path is the install-tree lookup below.
const packageApkTemplateEnv = "AIXFY_APK_TEMPLATE"

// packageApkGradleJar is the Gradle launcher jar shipped as an
// asset so Gradle works on-device.
const packageApkGradleJar = "aixfy-gradle-9.9.4.jar"

// packageApkBundleName is the release bundle zip shipped as an
// asset (the CLI input the app extracts).
const packageApkBundleName = "aixfy-android-bundle.zip"

// packageApkIdentityAsset is the content-identity asset stamped
// into the APK next to the bundle: one key=sha256hex line per
// payload setup extracts (bundle, template, bootstrap,
// aapt2libs). The shell (TermuxSetup/BundleIdentity) decides
// extraction freshness from these hashes, never versionCode —
// versionCode is frozen at 2 across v1.0.0 replace releases, so
// versionCode markers left the extracted trees stale forever.
const packageApkIdentityAsset = "cli/aixfy-content.identity"

// packageApkBundleManifest is the bundle zip entry holding the
// bundle's signed manifest (every bundle file with its SHA-256).
// Hashing it identifies the whole bundle content without
// hashing the ~400 MB zip.
const packageApkBundleManifest = "aixfy-android-bundle.manifest.json"

var (
	packageApkOutputFlag       string
	packageApkKeystoreFlag     string
	packageApkKeystorePassFlag string
	packageApkKeyPassFlag      string
	packageApkKeyAliasFlag     string
	packageApkDebugFlag        bool
	packageApkTemplateFlag     string
	packageApkBundleFlag       string
	packageApkVersionCodeFlag  int
)

// newPackageApkCmd builds the hidden `aixfy package-apk` command.
// A fresh command is built per root command (like every other
// subcommand in runner.go), so flag state never leaks between runs.
func newPackageApkCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "package-apk",
		Short:  "Builds the signed Aixfy Android app APK (hidden: only the owner builds this APK).",
		Long:   "Builds the Aixfy Android app as a signed APK from the shell template under apk/ in the install tree, embedding the CLI itself (built for Android arm64) plus the CLI bundle zip, the Termux bootstrap and the Gradle launcher jar.\n\nSigning (one is required — there is no unsigned build):\n  --keystore <file>  release-sign with that keystore (password from --keystore-pass or AIXFY_APK_KEYSTORE_PASS)\n  --debug             debug-sign with a generated keystore at ~/.aixfy/apk-debug.keystore",
		Hidden: true,
		Args:   noPositionalArgs,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			os.Exit(runPackageApkCommand(fs, lgr, lib, packageApkOptions{
				output:       packageApkOutputFlag,
				keystore:     packageApkKeystoreFlag,
				keystorePass: packageApkKeystorePassFlag,
				keyPass:      packageApkKeyPassFlag,
				keyAlias:     packageApkKeyAliasFlag,
				debug:        packageApkDebugFlag,
				template:     packageApkTemplateFlag,
				bundle:       packageApkBundleFlag,
				versionCode:  packageApkVersionCodeFlag,
			}))
		},
	}
	cmd.Flags().StringVar(&packageApkOutputFlag, "output", "", "Write the APK to this path instead of out/aixfy.apk.")
	cmd.Flags().StringVar(&packageApkKeystoreFlag, "keystore", "", "Release keystore to sign with (never committed; see apk/Aixfy APK/packaging/signing.md).")
	cmd.Flags().StringVar(&packageApkKeystorePassFlag, "keystore-pass", "", "Release keystore password (or set AIXFY_APK_KEYSTORE_PASS).")
	cmd.Flags().StringVar(&packageApkKeyPassFlag, "key-pass", "", "Key password (defaults to the keystore password).")
	cmd.Flags().StringVar(&packageApkKeyAliasFlag, "key-alias", "AndroidKey", "Alias of the signing key in the keystore.")
	cmd.Flags().BoolVar(&packageApkDebugFlag, "debug", false, "Sign with a generated debug keystore at ~/.aixfy/apk-debug.keystore instead of a release keystore.")
	cmd.Flags().StringVar(&packageApkTemplateFlag, "template", "", "Shell template dir (default: apk/\"Aixfy APK\" under the install root).")
	cmd.Flags().StringVar(&packageApkBundleFlag, "bundle", "", "CLI bundle zip to embed (default: the release bundle, dist-release/aixfy-android-bundle.zip).")
	cmd.Flags().IntVar(&packageApkVersionCodeFlag, "version-code", 0, "versionCode for the APK (default: the one in apk/Aixfy APK/packaging/version.txt).")
	return cmd
}

// packageApkOptions carries the parsed flags for the pipeline.
type packageApkOptions struct {
	output       string
	keystore     string
	keystorePass string
	keyPass      string
	keyAlias     string
	debug        bool
	template     string
	bundle       string
	versionCode  int
}

// runPackageApkCommand runs the pipeline and reports like
// runApkCommand does: errors on stderr with the command name,
// exit 0 only when a verified APK is on disk.
func runPackageApkCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService, opts packageApkOptions) int {
	outPath, err := buildPackageApk(fs, lib, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy package-apk: %v\n", err)
		return 1
	}
	_ = outPath
	return 0
}

// packageApkManifest is the shell manifest reduced to what the
// build and the verify step need: the package, the SDK range,
// and every component class the dex must define.
type packageApkManifest struct {
	pkg        string
	minSdk     int
	targetSdk  int
	classes    []string // fully-qualified activity/service/receiver/provider classes
	launchable string   // MAIN/LAUNCHER activity, "" when the manifest declares none
}

// parsePackageApkManifest reads a shell AndroidManifest.xml.
// Relative android:name values (".MainActivity", "MainActivity")
// resolve against the manifest package, like aapt2 does.
func parsePackageApkManifest(data []byte, source string) (*packageApkManifest, error) {
	m := &packageApkManifest{minSdk: 1}
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	var curActivity string
	var curMain, curLauncher bool
	inIntentFilter := false
	seen := map[string]bool{}
	addClass := func(name string) {
		if name == "" {
			return
		}
		fqcn := name
		if strings.HasPrefix(name, ".") {
			fqcn = m.pkg + name
		} else if !strings.Contains(name, ".") {
			fqcn = m.pkg + "." + name
		}
		if !seen[fqcn] {
			seen[fqcn] = true
			m.classes = append(m.classes, fqcn)
		}
	}
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("cannot parse %s: %v", source, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			attr := func(local string) string {
				for _, a := range t.Attr {
					if a.Name.Local == local {
						return a.Value
					}
				}
				return ""
			}
			switch t.Name.Local {
			case "manifest":
				m.pkg = attr("package")
			case "uses-sdk":
				if v := attr("minSdkVersion"); v != "" {
					n, err := strconv.Atoi(v)
					if err != nil {
						return nil, fmt.Errorf("%s: minSdkVersion %q is not a number", source, v)
					}
					m.minSdk = n
				}
				if v := attr("targetSdkVersion"); v != "" {
					n, err := strconv.Atoi(v)
					if err != nil {
						return nil, fmt.Errorf("%s: targetSdkVersion %q is not a number", source, v)
					}
					m.targetSdk = n
				}
			case "activity", "service", "receiver", "provider":
				name := attr("name")
				addClass(name)
				if t.Name.Local == "activity" {
					curActivity = name
					if strings.HasPrefix(name, ".") {
						curActivity = m.pkg + name
					} else if !strings.Contains(name, ".") {
						curActivity = m.pkg + "." + name
					}
					curMain, curLauncher = false, false
				}
			case "intent-filter":
				inIntentFilter = true
			case "action":
				if inIntentFilter && attr("name") == "android.intent.action.MAIN" {
					curMain = true
				}
			case "category":
				if inIntentFilter && attr("name") == "android.intent.category.LAUNCHER" {
					curLauncher = true
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "intent-filter":
				inIntentFilter = false
			case "activity":
				if curMain && curLauncher && curActivity != "" {
					m.launchable = curActivity
				}
				curActivity = ""
			}
		}
	}
	if m.pkg == "" {
		return nil, fmt.Errorf("%s: no package attribute on <manifest> — the shell manifest must declare the app's package", source)
	}
	return m, nil
}

// parsePackageApkVersion reads packaging/version.txt
// (versionCode=<int>, versionName=<string>, one per line).
func parsePackageApkVersion(data []byte, source string) (int, string, error) {
	code := 0
	name := ""
	seenCode, seenName := false, false
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return 0, "", fmt.Errorf("%s line %d: cannot parse %q — want key=value", source, i+1, line)
		}
		switch strings.TrimSpace(key) {
		case "versionCode":
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 1 {
				return 0, "", fmt.Errorf("%s line %d: versionCode %q is not a positive integer", source, i+1, value)
			}
			code, seenCode = n, true
		case "versionName":
			name = strings.TrimSpace(value)
			if name == "" {
				return 0, "", fmt.Errorf("%s line %d: versionName is empty", source, i+1)
			}
			seenName = true
		default:
			return 0, "", fmt.Errorf("%s line %d: unknown key %q (want versionCode or versionName)", source, i+1, strings.TrimSpace(key))
		}
	}
	if !seenCode {
		return 0, "", fmt.Errorf("%s: no versionCode — add `versionCode=<n>` (increment it per release)", source)
	}
	if !seenName {
		return 0, "", fmt.Errorf("%s: no versionName — add `versionName=<name>`", source)
	}
	return code, name, nil
}

// packageApkTemplate is a resolved, validated shell template.
type packageApkTemplate struct {
	dir          string
	manifest     *packageApkManifest
	manifestPath string
	javaFiles    []string
	resDir       string // "" when the shell ships no res/
	bootstrapZip string
	// No first-run.sh / packages.txt: Android 10+ refuses to exec
	// prefix binaries, so first-run apt can never run (see
	// TermuxSetup); aapt2 ships as a native library instead.
	aapt2LibsDir string // dir holding aapt2's .so closure, or "" when absent
	// terminalLibsDir holds bash/busybox's .so closure for the
	// editor terminal panel (apk/Aixfy APK/terminal-libs/).
	terminalLibsDir string
	// nativeToolchainZip is the on-device C/C++ toolchain asset
	// (closure + resource + trimmed sysroot); the clang/lld/
	// strip binaries ship as native libraries instead.
	nativeToolchainZip string
	// xzJar is the XZ decoder the shell uses to open the
	// compressed setup payloads (shell/libs/xz.jar).
	xzJar       string
	versionCode int
	versionName string
}

// resolvePackageApkTemplate resolves the template dir (--template
// flag, else the AIXFY_APK_TEMPLATE env var the app sets on-device,
// else apk/ in the install tree via the FileService lookup) and
// validates every file the pipeline needs, failing loudly on the
// first missing one — a build around a half-present template
// must never produce an APK that looks complete.
func resolvePackageApkTemplate(fs *services.FileService, templateFlag string, versionCodeFlag int) (*packageApkTemplate, error) {
	dir := templateFlag
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv(packageApkTemplateEnv))
	}
	if dir == "" {
		p, err := fs.ResolveFilePath("apk", apkTemplateDirName)
		if err != nil {
			return nil, fmt.Errorf("cannot find the app template (%q under the install root: %v) — pass --template, or restore apk/ from git", filepath.Join("apk", apkTemplateDirName), err)
		}
		dir = p
	}
	t := &packageApkTemplate{dir: dir}
	manifestPath := filepath.Join(dir, "shell", "AndroidManifest.xml")
	manifestData, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read the shell manifest %s: %v — the template needs shell/AndroidManifest.xml", manifestPath, err)
	}
	t.manifestPath = manifestPath
	m, err := parsePackageApkManifest(manifestData, manifestPath)
	if err != nil {
		return nil, err
	}
	t.manifest = m
	// The shell Java: every *.java under shell/ and termux/
	// (TermuxSetup.java lives under termux/ but is a shell
	// class). Sorted, so the javac invocation is deterministic.
	for _, sub := range []string{"shell", "termux"} {
		root := filepath.Join(dir, sub)
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(path, ".java") {
				t.javaFiles = append(t.javaFiles, path)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("cannot list the shell Java under %s: %v", root, err)
		}
	}
	sort.Strings(t.javaFiles)
	if len(t.javaFiles) == 0 {
		return nil, fmt.Errorf("the template at %s holds no shell Java (*.java under shell/ or termux/) — nothing to compile", dir)
	}
	if resDir := filepath.Join(dir, "shell", "res"); apkDirHasFiles(resDir) {
		t.resDir = resDir
	}
	// The Termux files the shell reads out of assets at runtime
	// (TermuxSetup.BOOTSTRAP_ASSET): the bootstrap zip must be
	// present. first-run.sh / packages.txt used to be required
	// here too, until 2026-12-08 proved prefix exec is blocked
	// on Android 10+ and the whole first-run apt path was
	// deleted; aapt2 now ships as a native library instead.
	t.bootstrapZip = filepath.Join(dir, "termux", "bootstrap", "bootstrap-aarch64.zip")
	if _, err := os.Stat(t.bootstrapZip); err != nil {
		return nil, fmt.Errorf("cannot find the Termux bootstrap %s: %v — the template needs termux/bootstrap/bootstrap-aarch64.zip", t.bootstrapZip, err)
	}
	// aapt2's shared-library closure (apk/Aixfy APK/aapt2-libs/):
	// required, like the bootstrap — the app copies it into
	// <filesDir>/usr/lib/aapt2 at setup, and `aixfy apk` prepends
	// that dir to LD_LIBRARY_PATH for the aapt2 child. Missing
	// files fail here, naming the fetch script, instead of
	// shipping an APK whose aapt2 dies at dlopen on the phone.
	t.aapt2LibsDir = filepath.Join(dir, "aapt2-libs")
	if fi, err := os.Stat(t.aapt2LibsDir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("cannot find the aapt2 library closure %s — fetch it with scripts/fetch-aapt2-libs.sh (see apk/Aixfy APK/aapt2-libs/README.md)", t.aapt2LibsDir)
	}
	// The on-device C/C++ toolchain zip (apk/Aixfy APK/
	// native-toolchain/toolchain.zip): required, like the aapt2
	// closure — setup extracts it into the prefix and the CLI
	// compiles C/C++ with the native-library clang/lld against
	// it. Missing fails here naming the fetch script instead of
	// shipping an APK whose native builds die on the phone.
	t.terminalLibsDir = filepath.Join(dir, "terminal-libs")
	if fi, err := os.Stat(t.terminalLibsDir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("cannot find the terminal library closure %s — fetch it with scripts/fetch-terminal.sh (see apk/Aixfy APK/terminal-libs/README.md)", t.terminalLibsDir)
	}
	t.nativeToolchainZip = filepath.Join(dir, "native-toolchain", "toolchain.zip")
	if fi, err := os.Stat(t.nativeToolchainZip); err != nil || fi.IsDir() {
		return nil, fmt.Errorf("cannot find the native toolchain %s — fetch it with scripts/fetch-native-toolchain.sh (see apk/Aixfy APK/native-toolchain/README.md)", t.nativeToolchainZip)
	}
	t.xzJar = filepath.Join(dir, "shell", "libs", "xz.jar")
	if fi, err := os.Stat(t.xzJar); err != nil || fi.IsDir() {
		return nil, fmt.Errorf("cannot find the XZ decoder %s — the shell needs it to open the compressed setup payloads", t.xzJar)
	}
	versionPath := filepath.Join(dir, "packaging", "version.txt")
	versionData, err := os.ReadFile(versionPath)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %v — the template needs packaging/version.txt (versionCode + versionName)", versionPath, err)
	}
	code, name, err := parsePackageApkVersion(versionData, versionPath)
	if err != nil {
		return nil, err
	}
	if versionCodeFlag != 0 {
		if versionCodeFlag < 1 {
			return nil, fmt.Errorf("--version-code %d is not a positive integer", versionCodeFlag)
		}
		code = versionCodeFlag
	}
	t.versionCode, t.versionName = code, name
	return t, nil
}

// resolvePackageApkBundle resolves the CLI bundle zip to embed:
// an explicit --bundle, else the release bundle next to the
// checkout (dist-release/) or at the install root.
func resolvePackageApkBundle(fs *services.FileService, bundleFlag string) (string, error) {
	if bundleFlag != "" {
		if _, err := os.Stat(bundleFlag); err != nil {
			return "", fmt.Errorf("cannot find the CLI bundle %s: %v", bundleFlag, err)
		}
		return bundleFlag, nil
	}
	tried := []string{}
	for _, candidate := range []string{
		filepath.Join(fs.Cwd, "dist-release", packageApkBundleName),
	} {
		tried = append(tried, candidate)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	for _, sub := range [][]string{{packageApkBundleName}, {"dist-release", packageApkBundleName}} {
		if p, err := fs.ResolveFilePath(sub...); err == nil {
			return p, nil
		} else {
			tried = append(tried, filepath.Join(sub...))
		}
	}
	return "", fmt.Errorf("cannot find the CLI bundle %s (checked: %s) — build it with ./scripts/release.sh --android-bundle, or pass --bundle", packageApkBundleName, strings.Join(tried, ", "))
}

// resolvePackageApkGradleJar resolves the Gradle launcher jar to
// embed. A 1 KB-or-smaller file is a Git LFS pointer, not the
// jar — fail fast naming `git lfs pull`, like release.sh does,
// instead of shipping the pointer as an asset.
func resolvePackageApkGradleJar(fs *services.FileService) (string, error) {
	p, err := fs.ResolveFilePath("tools", packageApkGradleJar)
	if err != nil {
		return "", fmt.Errorf("cannot find the Gradle launcher jar tools/%s (%v) — restore it from git", packageApkGradleJar, err)
	}
	if fi, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("cannot stat the Gradle launcher jar %s: %v", p, err)
	} else if fi.Size() <= 1000 {
		return "", fmt.Errorf("the Gradle launcher jar %s is %d bytes — that is a Git LFS pointer, not the jar; run `git lfs pull` first", p, fi.Size())
	}
	return p, nil
}

// packageApkBundleHasEntry reports whether the bundle zip holds the
// named entry. Bundles built after the release.sh change already
// carry the Gradle launcher jar under tools/, so the standalone
// asset is only needed for older bundles.
func packageApkBundleHasEntry(bundlePath, name string) (bool, error) {
	r, err := zip.OpenReader(bundlePath)
	if err != nil {
		return false, err
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == name {
			return true, nil
		}
	}
	return false, nil
}

// packageApkBundleIdentity identifies the bundle CONTENT: the
// SHA-256 of its signed manifest entry, which itself hashes
// every file in the bundle (release.sh generates it from the
// bundle stage), so any changed jar, binary or JDK file changes
// the identity and an unchanged bundle keeps it. A bundle with
// no manifest entry (hand-packed) falls back to hashing the
// whole zip — slower, still exact.
func packageApkBundleIdentity(bundlePath string) (string, error) {
	r, err := zip.OpenReader(bundlePath)
	if err != nil {
		return "", err
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name != packageApkBundleManifest {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("cannot read %s in the CLI bundle %s: %v", packageApkBundleManifest, bundlePath, err)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, rc)
		rc.Close()
		if copyErr != nil {
			return "", fmt.Errorf("cannot read %s in the CLI bundle %s: %v", packageApkBundleManifest, bundlePath, copyErr)
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}
	return packageApkFileIdentity(bundlePath)
}

// packageApkFileIdentity is the SHA-256 of one file, streamed.
func packageApkFileIdentity(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("cannot hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// packageApkAssetsIdentity hashes a set of assets as name\0bytes\0
// in name order, so the identity covers both the file set and
// every file's content (a renamed or added template file counts).
func packageApkAssetsIdentity(assets []packageApkAsset) (string, error) {
	sorted := append([]packageApkAsset(nil), assets...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].name < sorted[j].name })
	h := sha256.New()
	for _, asset := range sorted {
		h.Write([]byte(asset.name))
		h.Write([]byte{0})
		if asset.data != nil {
			h.Write(asset.data)
		} else {
			f, err := os.Open(asset.path)
			if err != nil {
				return "", fmt.Errorf("cannot hash asset %s (%s): %v", asset.name, asset.path, err)
			}
			_, copyErr := io.Copy(h, f)
			f.Close()
			if copyErr != nil {
				return "", fmt.Errorf("cannot hash asset %s (%s): %v", asset.name, asset.path, copyErr)
			}
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// packageApkContentIdentity renders the identity asset text:
// one key=sha256hex line per extracted payload, in the order
// the shell's BundleIdentity expects them. Deterministic for
// identical inputs — a replace release whose payloads did not
// change produces the identical asset, and the phone skips
// every re-extraction.
func packageApkContentIdentity(bundlePath, bootstrapZip, nativeToolchainZip string, templateAssets, aapt2LibAssets, terminalLibAssets []packageApkAsset) (string, error) {
	bundle, err := packageApkBundleIdentity(bundlePath)
	if err != nil {
		return "", fmt.Errorf("cannot identify the CLI bundle %s: %v", bundlePath, err)
	}
	template, err := packageApkAssetsIdentity(templateAssets)
	if err != nil {
		return "", err
	}
	bootstrap, err := packageApkFileIdentity(bootstrapZip)
	if err != nil {
		return "", fmt.Errorf("cannot identify the Termux bootstrap %s: %v", bootstrapZip, err)
	}
	aapt2libs, err := packageApkAssetsIdentity(aapt2LibAssets)
	if err != nil {
		return "", err
	}
	nativetoolchain, err := packageApkFileIdentity(nativeToolchainZip)
	if err != nil {
		return "", fmt.Errorf("cannot identify the native toolchain %s: %v", nativeToolchainZip, err)
	}
	terminallibs, err := packageApkAssetsIdentity(terminalLibAssets)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("bundle=%s\ntemplate=%s\nbootstrap=%s\naapt2libs=%s\nnativetoolchain=%s\nterminallibs=%s\n",
		bundle, template, bootstrap, aapt2libs, nativetoolchain, terminallibs), nil
}

// collectPackageApkTemplateAssets walks the template tree for the
// files the app needs on-device to rebuild itself (shell sources +
// res, Termux files, packaging notes). They land in the APK under
// assets/apk-template/; the app extracts them on first run
// (TermuxSetup) and points AIXFY_APK_TEMPLATE at them, so
// `aixfy package-apk` works on the phone too. The bootstrap zip is
// skipped — it already ships as its own asset.
func collectPackageApkTemplateAssets(templateDir string) ([]packageApkAsset, error) {
	var assets []packageApkAsset
	for _, sub := range []string{"shell", "termux", "packaging"} {
		root := filepath.Join(templateDir, sub)
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(templateDir, path)
			if err != nil {
				return err
			}
			if sub == "termux" && strings.HasPrefix(rel, filepath.Join("termux", "bootstrap")) {
				return nil
			}
			assets = append(assets, packageApkAsset{
				name: filepath.ToSlash(filepath.Join("apk-template", rel)),
				path: path,
			})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("cannot list the template files under %s: %v", root, err)
		}
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].name < assets[j].name })
	return assets, nil
}

// locatePackageApkTools resolves every tool the pipeline needs,
// failing loudly on the first missing one. It is locateApkTools
// minus the extension runtime jars (AndroidRuntime, kawa, the
// support jars): the app shell compiles against android.jar
// only, so a missing runtime jar must not fail this build.
func locatePackageApkTools(fs *services.FileService, lib *services.LibService) (*apkTools, error) {
	t := &apkTools{}
	javaHome, err := fs.JavaHomeDir()
	if err != nil {
		return nil, fmt.Errorf("no JDK found (%v) — package-apk needs javac and java: install a JDK 17+ and set JAVA_HOME to it, or put java on PATH", err)
	}
	t.javaHome = javaHome
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	// Same shape as locateApkTools (apk.go): javac runs through
	// the JVM bridge on Android (fs.JavacExe — the runner), and
	// the existence check still stats the bundled javac, which is
	// never executed.
	if _, err := os.Stat(filepath.Join(javaHome, "bin", "javac"+exeSuffix)); err != nil {
		return nil, fmt.Errorf("no javac in the JDK at %q — package-apk compiles the shell with javac: install a full JDK (not a JRE)", javaHome)
	}
	t.javac = fs.JavacExe()
	if t.javac == "" {
		return nil, fmt.Errorf("no JVM bridge (jvm-runner) found — package-apk compiles the shell with javac through the runner: reinstall the app so the bundle contains the runner")
	}
	t.java = fs.JavaExe()
	if t.java == "" {
		return nil, fmt.Errorf("no java executable found for the JDK at %q — package-apk runs D8 and apksigner with java", javaHome)
	}
	androidJar, err := lib.AndroidJarPath()
	if err != nil {
		return nil, fmt.Errorf("no android.jar found (%v) — package-apk compiles against the bundled Android SDK: restore platform/android-36/android.jar from git", err)
	}
	t.androidJar = androidJar
	d8Jar, err := lib.R8Jar()
	if err != nil {
		return nil, fmt.Errorf("no D8 jar found (%v) — package-apk dexes with the bundled D8: restore optimizers/r8/d8.jar from git", err)
	}
	t.d8Jar = d8Jar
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
	// PATH), the wrapper script as fallback on desktop only. On
	// Android the script is unusable — the Termux one execs PATH
	// java, which does not exist in the app — so a missing jar
	// fails loudly here instead of dying at sign time.
	if jar, err := findBuildToolsJar(fs, "apksigner.jar", runtime.GOOS); err == nil {
		t.apksignerJar = jar
	} else if runtime.GOOS != "android" {
		if script, err2 := findBuildToolsBinary(fs, "apksigner", runtime.GOOS); err2 == nil {
			t.apksignerScript = script
		} else {
			return nil, err
		}
	} else {
		return nil, err
	}
	return t, nil
}

// signPackageApk signs the zipaligned APK with the given
// keystore and credentials — via `java -jar apksigner.jar` when
// the jar is present, else the apksigner wrapper script. Unlike
// signApk (debug keystore, fixed alias/password), the alias and
// passwords are parameters: a release keystore has its own.
//
// The three scheme flags are spelled out on purpose, not left to
// apksigner's defaults: the APK carries a v1 (JAR) signature as
// well as v2+v3, so the widest range of installers verifies it.
// (apksigner's `verify --verbose` reports "v1: false" for
// minSdk >= 24 even when the v1 signature is present and valid —
// it skips v1 verification then; jarsigner -verify confirms it.)
func signPackageApk(tools *apkTools, keystorePath, alias, storePass, keyPass, inApk, outApk, workDir string, javaEnv []string) error {
	common := []string{
		"sign",
		"--v1-signing-enabled", "true",
		"--v2-signing-enabled", "true",
		"--v3-signing-enabled", "true",
		"--ks", keystorePath,
		"--ks-key-alias", alias,
		"--ks-pass", "pass:" + storePass,
		"--key-pass", "pass:" + keyPass,
		"--out", outApk,
		inApk,
	}
	if tools.apksignerJar != "" {
		args := apkJavaArgs(tools, workDir, "-jar", tools.apksignerJar)
		args = append(args, common...)
		if err := runTool(tools.java, args, javaEnv); err != nil {
			return fmt.Errorf("apksigner failed to sign the APK: %v", err)
		}
		return nil
	}
	exe, args := apksignerScriptCmd(tools.apksignerScript, common)
	if err := runTool(exe, args, javaEnv); err != nil {
		return fmt.Errorf("apksigner failed to sign the APK: %v", err)
	}
	return nil
}

// verifyPackageApk checks the finished APK five ways, and fails
// loudly on the first failure — an APK that fails any of these
// is not reported as a success:
//   - apksigner verify (the signature is valid),
//   - zipalign -c -P 16 (the alignment survived signing: 4-byte
//     for all entries, 16 KB for stored .so files),
//   - aapt2 dump badging (package, versionCode and SDK versions
//     are what the manifest + version.txt said, and the
//     launchable activity is present),
//   - the dex defines every component class the manifest declares,
//   - the content-identity asset is present and byte-identical
//     to the identity computed from the packed payloads (setup
//     freshness on the phone depends on it).
func verifyPackageApk(tools *apkTools, manifest *packageApkManifest, versionCode int, apkPath, workDir string, javaEnv []string, contentIdentity string) error {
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
	if _, err := runToolOutput(tools.zipalign, []string{"-c", "-P", "16", "-v", "4", apkPath}, javaEnv); err != nil {
		return fmt.Errorf("zipalign check failed on %s (the APK is not 4-byte aligned, or a .so is not 16 KB aligned): %v", apkPath, err)
	}
	badging, err := runAapt2Output(tools.aapt2, []string{"dump", "badging", apkPath}, javaEnv)
	if err != nil {
		return fmt.Errorf("aapt2 dump badging failed on %s: %v", apkPath, err)
	}
	if !strings.Contains(badging, "package: name='"+manifest.pkg+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK package is not %s:\n%s", manifest.pkg, tailLines(badging, 10))
	}
	if !strings.Contains(badging, "versionCode='"+strconv.Itoa(versionCode)+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK versionCode is not %d:\n%s", versionCode, tailLines(badging, 10))
	}
	if !strings.Contains(badging, "minSdkVersion:'"+strconv.Itoa(manifest.minSdk)+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK minSdk is not %d:\n%s", manifest.minSdk, tailLines(badging, 10))
	}
	if manifest.targetSdk != 0 && !strings.Contains(badging, "targetSdkVersion:'"+strconv.Itoa(manifest.targetSdk)+"'") {
		return fmt.Errorf("aapt2 dump badging says the APK targetSdk is not %d:\n%s", manifest.targetSdk, tailLines(badging, 10))
	}
	if manifest.launchable != "" && !strings.Contains(badging, "launchable-activity: name='"+manifest.launchable+"'") {
		return fmt.Errorf("aapt2 dump badging finds no launchable %s activity in %s:\n%s", manifest.launchable, apkPath, tailLines(badging, 10))
	}
	classes, err := apkDexClasses(apkPath)
	if err != nil {
		return fmt.Errorf("cannot read the dex in %s: %v", apkPath, err)
	}
	for _, class := range manifest.classes {
		if !classes[class] {
			return fmt.Errorf("the dex in %s holds no %s class — the shell class did not make it into the APK", apkPath, class)
		}
	}
	if err := verifyPackageApkIdentity(apkPath, contentIdentity); err != nil {
		return err
	}
	return nil
}

// verifyPackageApkIdentity reads the content-identity asset back
// out of the finished APK and compares it byte for byte with
// the identity computed from the payloads that were packed.
func verifyPackageApkIdentity(apkPath, contentIdentity string) error {
	r, err := zip.OpenReader(apkPath)
	if err != nil {
		return fmt.Errorf("cannot open %s to verify the content identity: %v", apkPath, err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name != "assets/"+packageApkIdentityAsset {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("cannot read the content identity in %s: %v", apkPath, err)
		}
		data, readErr := io.ReadAll(rc)
		rc.Close()
		if readErr != nil {
			return fmt.Errorf("cannot read the content identity in %s: %v", apkPath, readErr)
		}
		if string(data) != contentIdentity {
			return fmt.Errorf("the content identity in %s does not match the packed payloads:\nAPK:\n%scomputed:\n%s", apkPath, data, contentIdentity)
		}
		return nil
	}
	return fmt.Errorf("%s holds no assets/%s — setup on the phone would fall back to versionCode markers and leave extracted trees stale", apkPath, packageApkIdentityAsset)
}

// verifyPackageApkDexComplete checks that every .class file
// javac produced has a matching class def in the dex files D8
// wrote to dexDir — and fails loudly naming every missing
// class. D8 does no shrinking in this pipeline, so any class
// absent from the dex is a build defect, not a size decision;
// on the phone it would surface only as a
// NoClassDefFoundError the first time the editor touches that
// class. The check reuses the pure-Go dex parser in dex.go, so
// it runs identically in this sandbox and on any release
// machine — no dexdump or other build-tools binary needed.
func verifyPackageApkDexComplete(classFiles []string, classesDir, dexDir string) error {
	expected := make([]string, 0, len(classFiles))
	for _, path := range classFiles {
		rel, err := filepath.Rel(classesDir, path)
		if err != nil {
			return fmt.Errorf("cannot make class file %s relative to %s: %v", path, classesDir, err)
		}
		name, ok := classNameFromZipEntry(filepath.ToSlash(rel))
		if !ok {
			continue
		}
		expected = append(expected, name)
	}
	inDex, err := dexClassesInDir(dexDir)
	if err != nil {
		return err
	}
	if missing := missingDexClasses(expected, inDex); len(missing) > 0 {
		return fmt.Errorf("D8 dropped %d of %d javac classes from the dex — the APK would crash with NoClassDefFoundError on first use of: %s", len(missing), len(expected), strings.Join(missing, ", "))
	}
	return nil
}

// verifyAppRegexIcuSafe scans every .java file under appDir for
// Pattern.compile(...) literals and rejects any regex Android's
// regex engine (ICU) would refuse to compile. Desktop OpenJDK
// accepts a lone unescaped '}' — and a '{' that starts no valid
// quantifier — as a literal, so such a pattern compiles and runs
// fine in this sandbox; on the phone the class's static
// initializer throws PatternSyntaxException, surfacing as
// ExceptionInInitializerError on first open and
// NoClassDefFoundError on every later tap (seen 2026-12-08 in
// CompletionHelper's snippet-placeholder patterns, whose
// trailing '}' ICU rejected at index 16). The scan checks each
// string-literal segment of a Pattern.compile call; a
// dynamically built part (a variable, as in SyntaxHighlighter's
// C_PATTERN) is skipped — such parts must come from
// Pattern.quote, which escapes everything. It returns the
// number of literal segments checked, so a caller can tell a
// clean tree apart from a tree the scanner silently missed.
func verifyAppRegexIcuSafe(appDir string) (int, error) {
	checked := 0
	err := filepath.WalkDir(appDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".java") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v", path, err)
		}
		for _, lit := range patternCompileLiterals(string(src)) {
			checked++
			if bad := icuUnsafeBrace(lit.value); bad != "" {
				return fmt.Errorf("ICU-unsafe regex in %s:%d: %s in %q — Android's regex engine (ICU) rejects it, so the class would fail to load on the phone (ExceptionInInitializerError, then NoClassDefFoundError); escape the brace (desktop JDK accepts it, which is why this slipped through)", path, lit.line, bad, lit.value)
			}
		}
		return nil
	})
	if err != nil {
		return checked, err
	}
	return checked, nil
}

// shellMinSdkDenylist is the API-26+ (and later) Java surface the
// app shell must never use: minSdk is 24 (Android 7, universal
// compat), javac here compiles against android-36 so these all
// compile cleanly, and each one is a NoSuchMethodError /
// NoClassDefFoundError crash on Android 7. The 2026-12-13 review
// found the nio.file helpers in the editor doing exactly that.
// FileIo holds the API-24-safe spellings.
var shellMinSdkDenylist = []struct {
	pattern *regexp.Regexp
	what    string
}{
	{regexp.MustCompile(`java\.nio\.file`), "java.nio.file (API 26+)"},
	{regexp.MustCompile(`\bFiles\s*\.`), "Files.* (API 26+)"},
	{regexp.MustCompile(`\.toPath\s*\(`), "File.toPath() (API 26+)"},
	{regexp.MustCompile(`\bString\s*\.\s*join\s*\(`), "String.join (API 26+)"},
	{regexp.MustCompile(`java\.time\.`), "java.time (API 26+)"},
	{regexp.MustCompile(`java\.util\.Base64|(?:^|[^.\w])Base64\s*\.`), "java.util.Base64 (API 26+; use android.util.Base64)"},
	{regexp.MustCompile(`\b(?:List|Map|Set)\s*\.\s*(?:of|copyOf)\s*\(`), "List/Map/Set.of/copyOf (API 30+)"},
	{regexp.MustCompile(`\.isBlank\s*\(|\.strip(?:Leading|Trailing)?\s*\(|\.repeat\s*\(|\.lines\s*\(`), "String.isBlank/strip/repeat/lines (API 33+)"},
	{regexp.MustCompile(`requireNonNullElse`), "Objects.requireNonNullElse (API 30+)"},
	{regexp.MustCompile(`\.readAllBytes\s*\(|\.readNBytes\s*\(|\.transferTo\s*\(`), "InputStream.readAllBytes/readNBytes/transferTo (API 33+)"},
	{regexp.MustCompile(`java\.net\.http`), "java.net.http (not on Android)"},
}

// verifyShellMinSdkApis scans every .java file under appDir for
// the denylisted API-26+ spellings above and fails the build
// naming the file and line, the same way verifyAppRegexIcuSafe
// guards the ICU regex split. Comments and string/char literals
// are blanked first (line numbers preserved), so documenting a
// banned API in a comment does not trip the gate. Returns the
// number of files scanned, so a caller can tell a clean tree
// from one the scanner silently missed.
func verifyShellMinSdkApis(appDir string) (int, error) {
	scanned := 0
	err := filepath.WalkDir(appDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".java") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v", path, err)
		}
		scanned++
		code := blankJavaCommentsAndLiterals(string(src))
		for i, line := range strings.Split(code, "\n") {
			for _, banned := range shellMinSdkDenylist {
				if banned.pattern.MatchString(line) {
					return fmt.Errorf("minSdk-24 violation in %s:%d: %s — the app runs on Android 7 (API 24), where this crashes with NoSuchMethodError; use the API-24-safe spelling in FileIo", path, i+1, banned.what)
				}
			}
		}
		return nil
	})
	if err != nil {
		return scanned, err
	}
	return scanned, nil
}

// blankJavaCommentsAndLiterals replaces comments and string/char
// literal contents with spaces, preserving newlines (and so line
// numbers). It is a scanner, not a parser: good enough to keep
// the denylist from matching prose.
func blankJavaCommentsAndLiterals(src string) string {
	out := []byte(src)
	blank := func(from, to int) {
		for i := from; i < to && i < len(out); i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	for i := 0; i < len(src); i++ {
		switch {
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '/':
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				blank(i, len(src))
				return string(out)
			}
			blank(i, i+j)
			i += j
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				blank(i, len(src))
				return string(out)
			}
			blank(i, i+2+j+2)
			i += 2 + j + 1
		case src[i] == '"' || src[i] == '\'':
			quote := src[i]
			j := i + 1
			for j < len(src) && src[j] != quote && src[j] != '\n' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			blank(i, min(j+1, len(src)))
			i = j
		}
	}
	return string(out)
}

// patternLiteral is one string-literal segment of a
// Pattern.compile(...) first argument, with its line number.
type patternLiteral struct {
	value string
	line  int
}

// patternCompileLiterals finds every Pattern.compile( call in
// src and returns the string-literal segments of its first
// argument; concatenated literals ('a' + 'b') come back as
// separate entries. A non-literal part (a variable, a method
// call, the flags argument) ends the scan of that call.
func patternCompileLiterals(src string) []patternLiteral {
	var out []patternLiteral
	i := 0
	for i < len(src) {
		idx := strings.Index(src[i:], "Pattern.compile(")
		if idx < 0 {
			break
		}
		i += idx + len("Pattern.compile(")
		for {
			j := i
			for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
				j++
			}
			if j >= len(src) || src[j] != '"' {
				break
			}
			val, end := readJavaStringLiteral(src, j)
			if end < 0 {
				break
			}
			out = append(out, patternLiteral{value: val, line: 1 + strings.Count(src[:j], "\n")})
			i = end
			j = i
			for j < len(src) && (src[j] == ' ' || src[j] == '\t' || src[j] == '\n' || src[j] == '\r') {
				j++
			}
			if j < len(src) && src[j] == '+' {
				i = j + 1
				continue
			}
			break
		}
	}
	return out
}

// readJavaStringLiteral reads the string literal starting at
// src[start] (the opening quote) and returns its unescaped
// value and the index just past the closing quote, or ("", -1)
// when the literal is unterminated.
func readJavaStringLiteral(src string, start int) (string, int) {
	var b strings.Builder
	pos := start + 1
	for pos < len(src) {
		c := src[pos]
		if c == '"' {
			return b.String(), pos + 1
		}
		if c != '\\' {
			b.WriteByte(c)
			pos++
			continue
		}
		if pos+1 >= len(src) {
			return "", -1
		}
		n := src[pos+1]
		switch n {
		case 'u':
			if pos+6 > len(src) {
				return "", -1
			}
			var r int
			for _, h := range src[pos+2 : pos+6] {
				r *= 16
				switch {
				case h >= '0' && h <= '9':
					r += int(h - '0')
				case h >= 'a' && h <= 'f':
					r += int(h-'a') + 10
				case h >= 'A' && h <= 'F':
					r += int(h-'A') + 10
				default:
					return "", -1
				}
			}
			b.WriteRune(rune(r))
			pos += 6
		case 'n':
			b.WriteByte('\n')
			pos += 2
		case 't':
			b.WriteByte('\t')
			pos += 2
		case 'r':
			b.WriteByte('\r')
			pos += 2
		case 'b':
			b.WriteByte('\b')
			pos += 2
		case 'f':
			b.WriteByte('\f')
			pos += 2
		default:
			// \\, \", \' and anything else: the escaped char
			// itself is the value (so "\\$" unescapes to "\$",
			// the two characters the regex engine sees).
			b.WriteByte(n)
			pos += 2
		}
	}
	return "", -1
}

// icuUnsafeBrace reports the first brace Android's regex
// engine (ICU) would reject in the regex string s, or "" when
// the braces are safe: a '{' must open a valid {n}, {n,} or
// {n,m} quantifier, and a '}' must be escaped. Braces inside a
// [...] character class or a \Q...\E quoted run are literals
// and are skipped, as are escaped braces.
func icuUnsafeBrace(s string) string {
	runes := []rune(s)
	inClass := false
	classFirst := false
	inQuote := false
	for i := 0; i < len(runes); i++ {
		c := runes[i]
		if c == '\\' {
			if i+1 < len(runes) {
				n := runes[i+1]
				if !inClass && n == 'Q' && !inQuote {
					inQuote = true
					i++
					continue
				}
				if inQuote && n == 'E' {
					inQuote = false
					i++
					continue
				}
				i++
			}
			continue
		}
		if inQuote {
			continue
		}
		if inClass {
			if c == ']' && !classFirst {
				inClass = false
			} else if c == '^' && classFirst {
				// still the first position; a following ']'
				// stays a literal
			} else {
				classFirst = false
			}
			continue
		}
		switch c {
		case '[':
			inClass = true
			classFirst = true
		case '{':
			j := i + 1
			digits := 0
			for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
				j++
				digits++
			}
			if digits == 0 {
				return fmt.Sprintf("unescaped '{' at index %d (starts no {n,m} quantifier)", i)
			}
			if j < len(runes) && runes[j] == ',' {
				j++
				for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
					j++
				}
			}
			if j >= len(runes) || runes[j] != '}' {
				return fmt.Sprintf("unescaped '{' at index %d (malformed {n,m} quantifier)", i)
			}
			i = j
		case '}':
			return fmt.Sprintf("unescaped '}' at index %d", i)
		}
	}
	return ""
}

// dexClassesInDir reads every *.dex in dir and returns the
// union of the classes they define.
func dexClassesInDir(dexDir string) (map[string]bool, error) {
	dexes, err := filepath.Glob(filepath.Join(dexDir, "*.dex"))
	if err != nil {
		return nil, fmt.Errorf("cannot list dex files in %s: %v", dexDir, err)
	}
	if len(dexes) == 0 {
		return nil, fmt.Errorf("no dex file in %s — D8 wrote nothing", dexDir)
	}
	sort.Strings(dexes)
	out := make(map[string]bool)
	for _, dex := range dexes {
		data, err := os.ReadFile(dex)
		if err != nil {
			return nil, fmt.Errorf("cannot read dex %s: %v", dex, err)
		}
		names, err := dexClassNames(data)
		if err != nil {
			return nil, fmt.Errorf("cannot read dex %s: %v", dex, err)
		}
		for name := range names {
			out[name] = true
		}
	}
	return out, nil
}

// missingDexClasses returns the sorted expected classes that
// no dex defines.
func missingDexClasses(expected []string, inDex map[string]bool) []string {
	var missing []string
	for _, name := range expected {
		if !inDex[name] {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return missing
}

// findPackageApkModuleRoot finds the CLI module root (the dir
// holding go.mod) by walking up from the working directory,
// then from the running binary's directory. The Android binary
// is built from that root: release.sh runs from the checkout,
// so the first probe hits; a release binary run from its
// install dir finds the checkout the same way.
func findPackageApkModuleRoot() (string, error) {
	starts := []string{}
	if cwd, err := os.Getwd(); err == nil {
		starts = append(starts, cwd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		for dir := start; ; dir = filepath.Dir(dir) {
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return dir, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
		}
	}
	return "", fmt.Errorf("cannot find the CLI module root (no go.mod above the working directory or the running binary) — run package-apk from a checkout of the CLI source")
}

// runPackageApkToolDir is runTool with a working directory: the
// Go build runs in the module root, not the caller's cwd.
func runPackageApkToolDir(exe string, args []string, dir string, extraEnv []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), apkToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = dir
	cmd.Env = utils.SanitizeTmpEnv(append(os.Environ(), extraEnv...))
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%s timed out after %s — the tool produced no result in that time and was killed; it may be hung (a healthy run finishes well inside this limit)", filepath.Base(exe), apkToolTimeout)
	}
	if err != nil {
		return fmt.Errorf("%s failed: %v\n%s", filepath.Base(exe), err, tailLines(string(out), 30))
	}
	return nil
}

// packageApkJvmRunnerLib is the name the JVM runner ships under
// in the APK's native-library dir: lib/<abi>/libaixfy_jvm_runner.so.
// The app points AIXFY_JVM_RUNNER at it (see TermuxSetup.env) —
// Android 10+ only lets an app exec from nativeLibraryDir, so the
// files-dir copy under the tool tree dies with EACCES.
const packageApkJvmRunnerLib = "libaixfy_jvm_runner.so"

// resolvePackageApkJvmRunner resolves the arm64 JVM runner binary
// to ship as a native library: tools/aixfy-jvm-runner in the module
// root, built by scripts/build-jvm-runner.sh (NDK clang, the same
// build step as the bundle's copy — the bundle keeps its own copy
// for Termux-style installs, where exec from the home dir works).
// A missing runner fails loudly naming the script; a wrong-arch or
// misaligned runner fails the same 16 KB ELF alignment check the
// CLI binary gets.
func resolvePackageApkJvmRunner() (string, error) {
	moduleRoot, err := findPackageApkModuleRoot()
	if err != nil {
		return "", err
	}
	runnerPath := filepath.Join(moduleRoot, "tools", "aixfy-jvm-runner")
	if _, err := os.Stat(runnerPath); err != nil {
		return "", fmt.Errorf("cannot find the JVM runner %s — build it with ./scripts/build-jvm-runner.sh (it ships as lib/arm64-v8a/%s in the APK)", runnerPath, packageApkJvmRunnerLib)
	}
	if err := checkELFMatchesABI(runnerPath, "arm64-v8a"); err != nil {
		return "", fmt.Errorf("the JVM runner %s failed the ELF check for arm64-v8a: %v", runnerPath, err)
	}
	return runnerPath, nil
}

// packageApkAapt2Lib is the name aapt2 ships under in the APK's
// native-library dir: lib/<abi>/libaapt2.so. The app points
// AIXFY_AAPT2 at it (see TermuxSetup.env) — Android 10+ only lets
// an app exec from nativeLibraryDir, so the apt-installed aapt2
// (which first-run.sh could never install anyway) is gone.
const packageApkAapt2Lib = "libaapt2.so"

// resolvePackageApkAapt2 resolves the arm64 aapt2 binary to ship
// as a native library: tools/aapt2 in the module root, fetched
// by scripts/fetch-aapt2-libs.sh from the Termux repo (it cannot
// be built from source). A missing binary fails loudly naming
// the script; a wrong-arch or misaligned binary fails the same
// 16 KB ELF alignment check the CLI binary gets.
func resolvePackageApkAapt2() (string, error) {
	moduleRoot, err := findPackageApkModuleRoot()
	if err != nil {
		return "", err
	}
	aapt2Path := filepath.Join(moduleRoot, "tools", "aapt2")
	if _, err := os.Stat(aapt2Path); err != nil {
		return "", fmt.Errorf("cannot find aapt2 %s — fetch it with ./scripts/fetch-aapt2-libs.sh (it ships as lib/arm64-v8a/%s in the APK)", aapt2Path, packageApkAapt2Lib)
	}
	if err := checkELFMatchesABI(aapt2Path, "arm64-v8a"); err != nil {
		return "", fmt.Errorf("aapt2 %s failed the ELF check for arm64-v8a: %v", aapt2Path, err)
	}
	return aapt2Path, nil
}

// The on-device C/C++ compiler binaries, shipped as native
// libraries like aapt2: the app points AIXFY_CLANG / AIXFY_LLD /
// AIXFY_LLVM_STRIP at them (see TermuxSetup.env) and the CLI
// drives clang directly against the extracted toolchain tree.
// Their shared-library closure, resource headers and sysroot
// ship in the toolchain.zip asset instead — only exec'd files
// must live in nativeLibraryDir.
const (
	packageApkClangLib = "libaixfy_clang.so"
	packageApkLldLib   = "libaixfy_lld.so"
	packageApkStripLib = "libaixfy_llvm_strip.so"
)

// resolvePackageApkNativeTools resolves the arm64 clang/lld/
// llvm-strip binaries to ship as native libraries:
// tools/native-{clang,lld,llvm-strip} in the module root,
// fetched by scripts/fetch-native-toolchain.sh from the Termux
// repo. A missing binary fails loudly naming the script; a
// wrong-arch or misaligned one fails the 16 KB ELF check.
func resolvePackageApkNativeTools() ([]packageApkAsset, error) {
	moduleRoot, err := findPackageApkModuleRoot()
	if err != nil {
		return nil, err
	}
	var libs []packageApkAsset
	for _, spec := range []struct{ file, lib string }{
		{"native-clang", packageApkClangLib},
		{"native-lld", packageApkLldLib},
		{"native-llvm-strip", packageApkStripLib},
	} {
		p := filepath.Join(moduleRoot, "tools", spec.file)
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("cannot find the native compiler binary %s — fetch it with ./scripts/fetch-native-toolchain.sh (it ships as lib/arm64-v8a/%s in the APK)", p, spec.lib)
		}
		if err := checkELFMatchesABI(p, "arm64-v8a"); err != nil {
			return nil, fmt.Errorf("the native compiler binary %s failed the ELF check for arm64-v8a: %v", p, err)
		}
		libs = append(libs, packageApkAsset{name: spec.lib, path: p})
	}
	return libs, nil
}

// collectPackageApkAapt2Libs turns the template's aapt2-libs dir
// into APK assets under termux/aapt2-libs/, one per SONAME —
// the app copies them into <filesDir>/usr/lib/aapt2 at setup so
// the native-lib aapt2 can load. Every file must be a 16 KB
// aligned ELF .so (checked here, like the binary above): a
// misaligned or non-ELF file fails the build instead of shipping
// an APK whose aapt2 dies at dlopen. An empty dir fails too —
// a closure with zero libs means the fetch never ran.
func collectPackageApkAapt2Libs(libsDir string) ([]packageApkAsset, error) {
	entries, err := os.ReadDir(libsDir)
	if err != nil {
		return nil, fmt.Errorf("cannot list the aapt2 library closure %s: %v", libsDir, err)
	}
	var assets []packageApkAsset
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".so") && !strings.Contains(e.Name(), ".so.") {
			continue
		}
		p := filepath.Join(libsDir, e.Name())
		if err := checkELFMatchesABI(p, "arm64-v8a"); err != nil {
			return nil, fmt.Errorf("aapt2 library %s failed the ELF check for arm64-v8a: %v", p, err)
		}
		assets = append(assets, packageApkAsset{
			name: "termux/aapt2-libs/" + e.Name(),
			path: p,
		})
	}
	if len(assets) == 0 {
		return nil, fmt.Errorf("the aapt2 library closure %s holds no .so files — fetch it with scripts/fetch-aapt2-libs.sh", libsDir)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].name < assets[j].name })
	return assets, nil
}

// The editor terminal panel's exec'd binaries, shipped as native
// libraries like aapt2/clang: bash (the shell), busybox (the
// applets: ls/cat/grep/sed/find/tar/...), and aixfy-pty (the PTY
// relay that gives bash a real terminal). Their shared-library
// closure ships in terminal-libs assets instead — only exec'd
// files must live in nativeLibraryDir.
const (
	packageApkBashLib    = "libaixfy_bash.so"
	packageApkBusyboxLib = "libaixfy_busybox.so"
	packageApkPtyLib     = "libaixfy_pty.so"
)

// resolvePackageApkTerminalTools resolves the arm64 terminal
// binaries to ship as native libraries: tools/native-bash and
// tools/native-busybox (fetched by scripts/fetch-terminal.sh from
// the Termux repo) plus tools/aixfy-pty (built by
// scripts/build-pty.sh with the NDK). A missing binary fails
// loudly naming its script; a wrong-arch or misaligned binary
// fails the same 16 KB ELF check.
func resolvePackageApkTerminalTools() ([]packageApkAsset, error) {
	moduleRoot, err := findPackageApkModuleRoot()
	if err != nil {
		return nil, err
	}
	var libs []packageApkAsset
	for _, spec := range []struct{ file, lib, how string }{
		{"native-bash", packageApkBashLib, "fetch it with ./scripts/fetch-terminal.sh"},
		{"native-busybox", packageApkBusyboxLib, "fetch it with ./scripts/fetch-terminal.sh"},
		{"aixfy-pty", packageApkPtyLib, "build it with ./scripts/build-pty.sh"},
	} {
		p := filepath.Join(moduleRoot, "tools", spec.file)
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("cannot find the terminal binary %s — %s (it ships as lib/arm64-v8a/%s in the APK)", p, spec.how, spec.lib)
		}
		if err := checkELFMatchesABI(p, "arm64-v8a"); err != nil {
			return nil, fmt.Errorf("the terminal binary %s failed the ELF check for arm64-v8a: %v", p, err)
		}
		libs = append(libs, packageApkAsset{name: spec.lib, path: p})
	}
	return libs, nil
}

// collectPackageApkTerminalLibs turns the template's
// terminal-libs dir into APK assets under termux/terminal-libs/,
// one per SONAME — the app copies them into
// <filesDir>/usr/lib/terminal at setup so the native-lib
// bash/busybox can load. Same rules as the aapt2 closure: every
// file a 16 KB aligned ELF .so, empty dir fails loudly.
func collectPackageApkTerminalLibs(libsDir string) ([]packageApkAsset, error) {
	entries, err := os.ReadDir(libsDir)
	if err != nil {
		return nil, fmt.Errorf("cannot list the terminal library closure %s: %v", libsDir, err)
	}
	var assets []packageApkAsset
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".so") && !strings.Contains(e.Name(), ".so.") {
			continue
		}
		p := filepath.Join(libsDir, e.Name())
		if err := checkELFMatchesABI(p, "arm64-v8a"); err != nil {
			return nil, fmt.Errorf("terminal library %s failed the ELF check for arm64-v8a: %v", p, err)
		}
		assets = append(assets, packageApkAsset{
			name: "termux/terminal-libs/" + e.Name(),
			path: p,
		})
	}
	if len(assets) == 0 {
		return nil, fmt.Errorf("the terminal library closure %s holds no .so files — fetch it with scripts/fetch-terminal.sh", libsDir)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i].name < assets[j].name })
	return assets, nil
}

// buildPackageApkGoBinary builds the CLI itself for Android
// (GOOS=android GOARCH=arm64, CGO off) as libaixfy.so — the
// native library the shell runs from its native library dir —
// and applies the same 16 KB ELF alignment check every shipped
// .so gets (checkELFMatchesABI).
func buildPackageApkGoBinary(soPath string) error {
	goExe, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("no `go` on PATH — package-apk builds the CLI for Android itself: install Go and put it on PATH")
	}
	moduleRoot, err := findPackageApkModuleRoot()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(soPath), 0755); err != nil {
		return fmt.Errorf("cannot create the native-lib dir %s: %v", filepath.Dir(soPath), err)
	}
	env := []string{"GOOS=android", "GOARCH=arm64", "CGO_ENABLED=0"}
	if err := runPackageApkToolDir(goExe, []string{"build", "-trimpath", "-ldflags", "-s -w", "-o", soPath, "."}, moduleRoot, env); err != nil {
		return fmt.Errorf("go build of the Android CLI binary failed (module root %s): %v", moduleRoot, err)
	}
	if err := checkELFMatchesABI(soPath, "arm64-v8a"); err != nil {
		return fmt.Errorf("the Android CLI binary %s failed the 16 KB ELF alignment check: %v", soPath, err)
	}
	return nil
}

// packageApkAsset is one file shipped as an APK asset: name is
// the path inside the APK (under assets/), path is the file on disk.
type packageApkAsset struct {
	name string
	path string
	// data, when non-nil, is the asset content itself (the
	// generated content-identity asset has no file on disk).
	data []byte
}

// assemblePackageApk writes the unsigned APK: every entry of the
// linked .ap_ (manifest, resources.arsc, res/), then the dex
// files, then the CLI native library STORED under
// lib/arm64-v8a/, then the JVM runner STORED under the same dir
// (libaixfy_jvm_runner.so — the app execs it from
// nativeLibraryDir; see resolvePackageApkJvmRunner), then aapt2
// STORED under the same dir (libaapt2.so — the app execs it from
// nativeLibraryDir the same way; see resolvePackageApkAapt2),
// then the assets STORED (they are already compressed zips/jar,
// and stored entries are what zipalign aligns and the app mmaps).
// Entry timestamps are fixed (1980-01-01) so two builds of the
// same inputs produce the same bytes — like assembleApk.
func assemblePackageApk(linkedApk, dexDir, soPath, runnerPath, aapt2Path string, nativeLibs, assets []packageApkAsset, outPath string) error {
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
	if len(dexes) == 0 {
		return fail(fmt.Errorf("no dex file in %s — the shell has no code", dexDir))
	}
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
	writeStoredBytes := func(name string, data []byte) error {
		hdr := &zip.FileHeader{
			Name:               name,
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
	writeStored := func(name, srcPath string) error {
		data, err := os.ReadFile(srcPath)
		if err != nil {
			return fmt.Errorf("cannot read %s: %v", srcPath, err)
		}
		return writeStoredBytes(name, data)
	}
	if err := writeStored("lib/arm64-v8a/libaixfy.so", soPath); err != nil {
		return fail(fmt.Errorf("cannot add the CLI native library: %v", err))
	}
	if err := writeStored("lib/arm64-v8a/"+packageApkJvmRunnerLib, runnerPath); err != nil {
		return fail(fmt.Errorf("cannot add the JVM runner native library: %v", err))
	}
	if err := writeStored("lib/arm64-v8a/"+packageApkAapt2Lib, aapt2Path); err != nil {
		return fail(fmt.Errorf("cannot add the aapt2 native library: %v", err))
	}
	// The on-device C/C++ compiler binaries, STORED under the
	// same dir (libaixfy_clang.so / libaixfy_lld.so /
	// libaixfy_llvm_strip.so — the app execs them from
	// nativeLibraryDir; see resolvePackageApkNativeTools).
	for _, lib := range nativeLibs {
		if err := writeStored("lib/arm64-v8a/"+lib.name, lib.path); err != nil {
			return fail(fmt.Errorf("cannot add the native compiler library %s: %v", lib.name, err))
		}
	}
	for _, asset := range assets {
		// Payload archives are already compressed and stay
		// stored; everything else (template sources, library
		// closures) deflates — AssetManager reads either form,
		// and the closures alone save several MB.
		if strings.HasSuffix(asset.name, ".tar.xz") ||
			strings.HasSuffix(asset.name, ".zip") {
			var err error
			if asset.data != nil {
				err = writeStoredBytes("assets/"+asset.name, asset.data)
			} else {
				err = writeStored("assets/"+asset.name, asset.path)
			}
			if err != nil {
				return fail(fmt.Errorf("cannot add asset %s: %v", asset.name, err))
			}
			continue
		}
		data := asset.data
		if data == nil {
			var err error
			data, err = os.ReadFile(asset.path)
			if err != nil {
				return fail(fmt.Errorf("cannot add asset %s: %v", asset.name, err))
			}
		}
		hdr := &zip.FileHeader{
			Name:     "assets/" + asset.name,
			Method:   zip.Deflate,
			Modified: fixedTime,
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return fail(err)
		}
		if _, err := w.Write(data); err != nil {
			return fail(fmt.Errorf("cannot add asset %s: %v", asset.name, err))
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// buildPackageApk runs the whole pipeline inside a fresh temp
// dir and writes the verified APK to opts.output (default
// out/aixfy.apk). It returns the output path.
func buildPackageApk(fs *services.FileService, lib *services.LibService, opts packageApkOptions) (string, error) {
	// Signing is decided FIRST, before minutes of building:
	// a refused signing mode must fail in seconds, and a build
	// that ends unsigned must never exist.
	storePass := strings.TrimSpace(opts.keystorePass)
	if storePass == "" {
		storePass = strings.TrimSpace(os.Getenv("AIXFY_APK_KEYSTORE_PASS"))
	}
	keyPass := strings.TrimSpace(opts.keyPass)
	if keyPass == "" {
		keyPass = storePass
	}
	keyAlias := opts.keyAlias
	if keyAlias == "" {
		keyAlias = "AndroidKey"
	}
	if opts.keystore != "" && opts.debug {
		return "", fmt.Errorf("refusing to build: --keystore and --debug contradict each other — pass one signing mode, not both")
	}
	if opts.keystore == "" && !opts.debug {
		return "", fmt.Errorf("refusing to build an unsigned APK: pass --keystore <release keystore> (with --keystore-pass or AIXFY_APK_KEYSTORE_PASS) or --debug for a debug-signed APK — there is no unsigned build")
	}
	if opts.keystore != "" {
		if _, err := os.Stat(opts.keystore); err != nil {
			return "", fmt.Errorf("cannot find the release keystore %s: %v", opts.keystore, err)
		}
		if storePass == "" {
			return "", fmt.Errorf("refusing to build: --keystore needs its password — pass --keystore-pass or set AIXFY_APK_KEYSTORE_PASS (the password is never printed or stored)")
		}
	}
	template, err := resolvePackageApkTemplate(fs, opts.template, opts.versionCode)
	if err != nil {
		return "", err
	}
	bundlePath, err := resolvePackageApkBundle(fs, opts.bundle)
	if err != nil {
		return "", err
	}
	// The Gradle launcher jar ships as its own asset only when the
	// bundle does not already carry it (bundles built before the
	// release.sh change that keeps tools/ in the bundle have no
	// copy — the released v1.0.0 bundle is one of those).
	bundleHasGradle, err := packageApkBundleHasEntry(bundlePath, "tools/"+packageApkGradleJar)
	if err != nil {
		return "", fmt.Errorf("cannot read the CLI bundle %s: %v", bundlePath, err)
	}
	var gradleJar string
	if !bundleHasGradle {
		gradleJar, err = resolvePackageApkGradleJar(fs)
		if err != nil {
			return "", err
		}
	}
	tools, err := locatePackageApkTools(fs, lib)
	if err != nil {
		return "", err
	}
	outPath := opts.output
	if outPath == "" {
		outPath = filepath.Join(fs.Cwd, "out", "aixfy.apk")
	}
	workDir, err := os.MkdirTemp("", "aixfy-package-apk-*")
	if err != nil {
		return "", fmt.Errorf("cannot create the build work dir: %v", err)
	}
	defer os.RemoveAll(workDir)
	javaEnv := apkJavaEnv(tools, workDir)
	fmt.Printf("Building Aixfy APK for %s (versionCode %d, versionName %s)\n", template.manifest.pkg, template.versionCode, template.versionName)
	steps := newApkStepLog(services.NewLogger(), 6)

	// 1. The CLI itself, built for Android arm64.
	soPath := filepath.Join(workDir, "jni", "arm64-v8a", "libaixfy.so")
	steps.step("Building the CLI for Android arm64")
	if err := buildPackageApkGoBinary(soPath); err != nil {
		return "", err
	}

	// 1b. The JVM runner, shipped as a second native library so
	// the app can exec it from nativeLibraryDir (see
	// resolvePackageApkJvmRunner).
	runnerPath, err := resolvePackageApkJvmRunner()
	if err != nil {
		return "", err
	}

	// 1c. aapt2, shipped as a third native library so the app can
	// exec it from nativeLibraryDir (see resolvePackageApkAapt2),
	// plus its shared-library closure as assets (see
	// collectPackageApkAapt2Libs). Both are required: the binary
	// without its closure dies at dlopen on the phone.
	aapt2Path, err := resolvePackageApkAapt2()
	if err != nil {
		return "", err
	}
	aapt2LibAssets, err := collectPackageApkAapt2Libs(template.aapt2LibsDir)
	if err != nil {
		return "", err
	}

	// 1d. The on-device C/C++ compiler (clang/lld/llvm-strip),
	// shipped as native libraries so the app can exec them from
	// nativeLibraryDir (see resolvePackageApkNativeTools), plus
	// toolchain.zip as an asset (closure + resource + sysroot,
	// extracted by setup). Both are required: the binaries
	// without the tree die at dlopen / find no sysroot.
	nativeLibs, err := resolvePackageApkNativeTools()
	if err != nil {
		return "", err
	}

	// 1e. The editor terminal (bash/busybox/aixfy-pty), shipped
	// as native libraries so the app can exec them from
	// nativeLibraryDir (see resolvePackageApkTerminalTools),
	// plus their closure as assets (see
	// collectPackageApkTerminalLibs). Both are required: the
	// binaries without the closure die at dlopen on the phone.
	terminalLibs, err := resolvePackageApkTerminalTools()
	if err != nil {
		return "", err
	}
	nativeLibs = append(nativeLibs, terminalLibs...)
	terminalLibAssets, err := collectPackageApkTerminalLibs(template.terminalLibsDir)
	if err != nil {
		return "", err
	}

	// 2. Resources: aapt2 compile (when the shell has res/),
	// then aapt2 link, which writes the app's R.java and the
	// linked package.
	steps.step("Compiling and linking resources with aapt2")
	var resZips []string
	if template.resDir != "" {
		resZip := filepath.Join(workDir, "res.zip")
		if err := runAapt2(tools.aapt2, []string{"compile", "--dir", template.resDir, "-o", resZip, "--no-crunch"}, javaEnv); err != nil {
			return "", fmt.Errorf("aapt2 compile failed on the shell resources in %s: %v", template.resDir, err)
		}
		resZips = append(resZips, resZip)
	}
	genDir := filepath.Join(workDir, "gen")
	if err := os.MkdirAll(genDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create R.java dir %s: %v", genDir, err)
	}
	symbolsFile := filepath.Join(workDir, "R.txt")
	linkedApk := filepath.Join(workDir, "app.ap_")
	linkArgs := []string{
		"link",
		"-o", linkedApk,
		"-I", tools.androidJar,
		"--java", genDir,
		"--output-text-symbols", symbolsFile,
		"--version-code", strconv.Itoa(template.versionCode),
		"--version-name", template.versionName,
	}
	for _, z := range resZips {
		linkArgs = append(linkArgs, "-R", z)
	}
	linkArgs = append(linkArgs,
		"--manifest", template.manifestPath,
		"--auto-add-overlay",
		"--no-version-vectors",
		"--no-auto-version",
		"--no-version-transitions",
		"--no-resource-deduping",
	)
	if err := runAapt2(tools.aapt2, linkArgs, javaEnv); err != nil {
		return "", fmt.Errorf("aapt2 link failed on the shell app: %v", err)
	}

	// 3. Compile the shell Java plus the generated R.java.
	classesDir := filepath.Join(workDir, "classes")
	if err := os.MkdirAll(classesDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create classes dir %s: %v", classesDir, err)
	}
	var rJava []string
	err = filepath.WalkDir(genDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".java") {
			rJava = append(rJava, path)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("cannot list the generated R.java files in %s: %v", genDir, err)
	}
	if len(rJava) == 0 {
		return "", fmt.Errorf("aapt2 link wrote no R.java under %s — the shell Java references R, so the build cannot continue", genDir)
	}

	// 2b. ICU-safe regexes: every Pattern.compile literal in
	// the shell sources must compile under Android's regex
	// engine (ICU), not just desktop OpenJDK — a lone '}' or
	// a '{' starting no quantifier is a literal on the desktop
	// but a PatternSyntaxException on the phone, thrown from a
	// static initializer at class load (2026-12-08,
	// CompletionHelper). Fail the build loudly, naming the
	// file, line and pattern, instead of shipping an APK whose
	// editor cannot open.
	if n, err := verifyAppRegexIcuSafe(template.dir); err != nil {
		return "", err
	} else if n == 0 {
		return "", fmt.Errorf("no Pattern.compile literal found under %s — the ICU regex check scanned nothing", template.dir)
	}

	// 2c. minSdk-24 APIs: the shell compiles against android-36
	// but runs on Android 7, where the API-26+ Java surface
	// (nio.file, String.join, java.time, ...) crashes with
	// NoSuchMethodError. Scan for the denylist and fail loudly
	// instead of shipping an editor that cannot open on
	// Android 7.
	if n, err := verifyShellMinSdkApis(template.dir); err != nil {
		return "", err
	} else if n == 0 {
		return "", fmt.Errorf("no shell Java found under %s — the minSdk API check scanned nothing", template.dir)
	}

	steps.step("Compiling the shell Java")
	javacArgs := []string{"-encoding", "UTF-8", "-cp", tools.androidJar + string(os.PathListSeparator) + template.xzJar, "-d", classesDir}
	javacArgs = append(javacArgs, template.javaFiles...)
	javacArgs = append(javacArgs, rJava...)
	if err := runTool(tools.javac, apkJavacArgs(runtime.GOOS, javacArgs), javaEnv); err != nil {
		return "", fmt.Errorf("javac failed on the shell Java: %v", err)
	}

	// 4. D8 dex.
	dexDir := filepath.Join(workDir, "dex")
	if err := os.MkdirAll(dexDir, 0755); err != nil {
		return "", fmt.Errorf("cannot create dex dir %s: %v", dexDir, err)
	}
	var classFiles []string
	err = filepath.WalkDir(classesDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".class") {
			classFiles = append(classFiles, path)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("cannot list the shell classes in %s: %v", classesDir, err)
	}
	if len(classFiles) == 0 {
		return "", fmt.Errorf("javac produced no classes in %s — the shell has no code", classesDir)
	}
	d8Args := apkJavaArgs(tools, workDir,
		"-Xmx2048M", "-Xss8m",
		"-cp", tools.d8Jar,
		"com.android.tools.r8.D8",
		"--lib", tools.androidJar,
		"--output", dexDir,
		"--min-api", strconv.Itoa(template.manifest.minSdk),
	)
	d8Args = append(d8Args, classFiles...)
	d8Args = append(d8Args, template.xzJar)
	steps.step("Dexing with D8")
	if err := runTool(tools.java, d8Args, javaEnv); err != nil {
		return "", fmt.Errorf("D8 failed while dexing the shell app: %v", err)
	}

	// 4b. DEX completeness: every .class javac produced must
	// have a matching class def in the dex D8 just wrote. D8
	// does no shrinking here, so a class going missing would
	// be silent — and on the phone it surfaces only as a
	// NoClassDefFoundError when the editor first touches that
	// class. Fail the build loudly, naming the missing class.
	if err := verifyPackageApkDexComplete(classFiles, classesDir, dexDir); err != nil {
		return "", err
	}

	// 5. Assemble, zipalign (pure Go), sign. The three big
	// payloads ship as solid XZ tar when xz is available
	// (package_apk_payload.go), plain zip otherwise.
	unsignedApk := filepath.Join(workDir, "unsigned.apk")
	steps.step("Compressing setup payloads")
	bundlePayload, err := convertPackageApkPayload(bundlePath,
		"cli/aixfy-android-bundle.tar.xz", "cli/"+packageApkBundleName, workDir)
	if err != nil {
		return "", err
	}
	bootstrapPayload, err := convertPackageApkPayload(template.bootstrapZip,
		"termux/bootstrap-aarch64.tar.xz", "termux/bootstrap-aarch64.zip", workDir)
	if err != nil {
		return "", err
	}
	nativePayload, err := convertPackageApkPayload(template.nativeToolchainZip,
		"termux/native-toolchain.tar.xz", "termux/native-toolchain.zip", workDir)
	if err != nil {
		return "", err
	}
	if !bundlePayload.xz {
		fmt.Println("Note: xz not found, payloads ship as plain zip (bigger APK).")
	}
	assets := []packageApkAsset{bundlePayload.asset, bootstrapPayload.asset, nativePayload.asset}
	assets = append(assets, packageApkAsset{
		name: packageApkPayloadInfoAsset,
		data: packageApkPayloadInfo(bundlePayload, bootstrapPayload, nativePayload),
	})
	if bundlePayload.manifest != nil {
		assets = append(assets, packageApkAsset{
			name: packageApkBundleManifestAsset,
			data: bundlePayload.manifest,
		})
	}
	assets = append(assets, aapt2LibAssets...)
	assets = append(assets, terminalLibAssets...)
	if gradleJar != "" {
		assets = append(assets, packageApkAsset{name: "tools/" + packageApkGradleJar, path: gradleJar})
	}
	// The template itself, so the app can rebuild itself
	// on-device (see collectPackageApkTemplateAssets).
	templateAssets, err := collectPackageApkTemplateAssets(template.dir)
	if err != nil {
		return "", err
	}
	assets = append(assets, templateAssets...)
	// The content identity: setup freshness on the phone is
	// decided by these hashes, not versionCode (frozen across
	// replace releases). Computed from the exact payloads being
	// packed, so it can never describe a different bundle.
	contentIdentity, err := packageApkContentIdentity(bundlePath,
		template.bootstrapZip, template.nativeToolchainZip, templateAssets, aapt2LibAssets, terminalLibAssets)
	if err != nil {
		return "", err
	}
	assets = append(assets, packageApkAsset{
		name: packageApkIdentityAsset,
		data: []byte(contentIdentity),
	})
	steps.step("Assembling, aligning and signing")
	if err := assemblePackageApk(linkedApk, dexDir, soPath, runnerPath, aapt2Path, nativeLibs, assets, unsignedApk); err != nil {
		return "", err
	}
	alignedApk := filepath.Join(workDir, "aligned.apk")
	if err := zipAlignFile(unsignedApk, alignedApk); err != nil {
		return "", fmt.Errorf("zipalign failed on the Aixfy APK: %v", err)
	}
	signedApk := filepath.Join(workDir, "signed.apk")
	if opts.debug {
		// The debug keystore lives OUTSIDE the repo on
		// purpose (never committed, never a release key):
		// one shared keystore under ~/.aixfy keeps the
		// same signature across rebuilds.
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot find the home directory for the debug keystore: %v", err)
		}
		keystorePath := filepath.Join(home, ".aixfy", "apk-debug.keystore")
		if err := os.MkdirAll(filepath.Dir(keystorePath), 0755); err != nil {
			return "", fmt.Errorf("cannot create the debug keystore dir %s: %v", filepath.Dir(keystorePath), err)
		}
		if err := ensureApkKeystore(tools, keystorePath, workDir, javaEnv); err != nil {
			// A concurrent first run may have created it
			// between the stat and the keytool call: the
			// file existing now means the keystore is
			// usable, whatever the error said.
			if _, statErr := os.Stat(keystorePath); statErr != nil {
				return "", err
			}
		}
		if err := signPackageApk(tools, keystorePath, "AndroidKey", "android", "android", alignedApk, signedApk, workDir, javaEnv); err != nil {
			return "", err
		}
		fmt.Printf("Signed with the DEBUG keystore at %s — do not distribute this APK as a release.\n", keystorePath)
	} else {
		if err := signPackageApk(tools, opts.keystore, keyAlias, storePass, keyPass, alignedApk, signedApk, workDir, javaEnv); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
		return "", fmt.Errorf("cannot create output dir %s: %v", filepath.Dir(outPath), err)
	}
	if err := copyFileBytes(signedApk, outPath); err != nil {
		return "", fmt.Errorf("cannot write the Aixfy APK to %s: %v", outPath, err)
	}

	// 6. Verify the finished APK — and only then report
	// success. A verification failure here means the file in
	// out/ is not shippable, so it is removed again.
	steps.step("Verifying the APK")
	if err := verifyPackageApk(tools, template.manifest, template.versionCode, outPath, workDir, javaEnv, contentIdentity); err != nil {
		_ = os.Remove(outPath)
		return "", err
	}
	fi, _ := os.Stat(outPath)
	fmt.Printf("Aixfy APK: %s (%d bytes)\n", outPath, fi.Size())
	signed := "release-signed"
	if opts.debug {
		signed = "debug-signed"
	}
	fmt.Printf("  package %s, versionCode %d, versionName %s, %s, zipaligned\n", template.manifest.pkg, template.versionCode, template.versionName, signed)
	fmt.Println("Verified: apksigner signature OK, zipalign OK, badging OK, every manifest class is in the dex, content identity matches the packed payloads.")
	for _, line := range strings.Split(strings.TrimSpace(contentIdentity), "\n") {
		fmt.Printf("  content identity %s\n", line)
	}
	fmt.Println("Not verified: installing and launching on a phone — install it and check the app opens and the CLI runs.")
	return outPath, nil
}
