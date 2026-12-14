package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Zero-download fresh setup (2026-12-14): a default Xtend project
// (only the bundled runtime pair as roots) syncs offline from the
// install tree — no Gradle spawn, no network — and a broken
// bundle fails loudly as an incomplete install instead of
// silently downloading.

func TestOnlyBundledXtendRoots(t *testing.T) {
	pair := services.XtendRuntimeLibCoords()
	if !onlyBundledXtendRoots(pair, nil) {
		t.Fatal("the injected pair must count as bundled-only roots")
	}
	if !onlyBundledXtendRoots([]string{pair[0], pair[0], pair[1]}, nil) {
		t.Fatal("duplicates of the pair must count as bundled-only roots")
	}
	if onlyBundledXtendRoots(nil, nil) {
		t.Fatal("no roots is the empty-project path, not the bundled path")
	}
	if onlyBundledXtendRoots(append(append([]string(nil), pair...), "com.google.code.gson:gson:2.10.1"), nil) {
		t.Fatal("a real user dependency must keep the configured resolver")
	}
	if onlyBundledXtendRoots(pair, []string{"com.google.code.gson:gson:2.10.1"}) {
		t.Fatal("a provided user dependency must keep the configured resolver")
	}
	if onlyBundledXtendRoots([]string{"org.eclipse.xtend:org.eclipse.xtend.lib:2.37.0"}, nil) {
		t.Fatal("another Xtend version is not the bundled pair")
	}
}

// deadProxyEnv points every proxy variable at a dead port, so any
// network fetch in the sync fails visibly instead of succeeding.
func deadProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY"} {
		t.Setenv(k, "http://127.0.0.1:9")
	}
}

func TestSyncDefaultXtendOfflineNoGradle(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	root := ideRepoRoot(t)
	symlinkRepoToolTree(t, root, dir)
	t.Setenv("HOME", home)
	t.Setenv("AIXFY_HOME", dir)
	deadProxyEnv(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: FreshXtend\nxtend: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	cfg := config.NewDefaultConfig()
	cfg.Xtend = true
	cfg.Resolver = "gradle" // the desktop default: must not spawn Gradle
	if err := dc.syncProjectDeps(cfg, nil, services.XtendRuntimeLibCoords(), false, false, false); err != nil {
		t.Fatalf("default Xtend sync (offline, dead proxy): %v", err)
	}
	keys := lib.ExtensionDepsBox.Keys()
	if len(keys) != 10 {
		t.Fatalf("bundled Xtend closure = %d artifacts, want 10: %v", len(keys), keys)
	}
	for _, k := range keys {
		art, err := lib.ExtensionDepsBox.Get(k)
		if err != nil || art == nil {
			t.Fatalf("box entry %s: art=%v err=%v", k, art, err)
		}
		if !strings.Contains(filepath.ToSlash(art.ArtifactFile), "compilers/xtend-runtime/") {
			t.Errorf("artifact %s resolved outside the bundled tree: %s", k, art.ArtifactFile)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
		t.Fatal("default Xtend sync extracted the Gradle distribution (~/.aixfy-gradle exists)")
	}
}

func TestSyncDefaultXtendBrokenBundleFailsLoudly(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	// A tool-tree marker but no compilers/xtend-runtime: a broken
	// or partial install.
	if err := os.MkdirAll(filepath.Join(dir, "platform"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AIXFY_HOME", dir)
	deadProxyEnv(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: FreshXtend\nxtend: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)
	cfg := config.NewDefaultConfig()
	cfg.Xtend = true
	cfg.Resolver = "gradle"
	err = dc.syncProjectDeps(cfg, nil, services.XtendRuntimeLibCoords(), false, false, false)
	if err == nil {
		t.Fatal("broken bundled Xtend runtime must fail loudly, not download")
	}
	if !strings.Contains(err.Error(), "reinstall Aixfy") || !strings.Contains(err.Error(), "Nothing was downloaded") {
		t.Fatalf("broken-bundle error must name the reinstall fix, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
		t.Fatal("broken-bundle sync spawned Gradle (~/.aixfy-gradle exists)")
	}
}

func TestBundledToolchainFetchCoords(t *testing.T) {
	ai2 := map[resolver.Scope][]string{
		resolver.ScopeCompile: {
			"org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion,
			"org.jetbrains.kotlin:kotlin-stdlib:1.9.24", // user-pinned: not bundled toolchain
			"com.google.code.gson:gson:2.10.1",          // cached user artifact: not toolchain
		},
	}
	tools := map[resolver.Scope][]string{
		resolver.ScopeCompile: {
			services.R8Coord,
			services.R8Coord, // duplicate collapses
			services.XtendCoreCoord,
			services.KotlinGroupId + ":kotlin-compiler-embeddable:1.9.24",
		},
	}
	got := bundledToolchainFetchCoords(ai2, tools)
	want := []string{
		services.R8Coord,
		services.XtendCoreCoord,
		"org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion,
	}
	// Sorted order.
	if len(got) != len(want) {
		t.Fatalf("bundledToolchainFetchCoords = %v, want %v (as a set)", got, want)
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			if g == w {
				found = true
			}
		}
		if !found {
			t.Fatalf("bundledToolchainFetchCoords = %v, missing %s", got, w)
		}
	}
	if got := bundledToolchainFetchCoords(nil, nil); len(got) != 0 {
		t.Fatalf("empty fetch lists: got %v", got)
	}
}

// A plain sync on a broken install (no tool tree at all) must fail
// loudly with the reinstall fix and download nothing; the explicit
// repair path (`aixfy sync --self`) must NOT hit that gate — it
// attempts the fetch (and fails here only because the proxy is
// dead), proving explicit repair still works.
func TestPlainSyncBrokenInstallNoToolchainDownload(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	// Partial install: platform + runtime present (so provided
	// deps resolve), compilers/optimizers/tools missing — the
	// shape that used to silently download the toolchain.
	root := ideRepoRoot(t)
	for _, d := range []string{"platform", "runtime"} {
		if err := os.Symlink(filepath.Join(root, d), filepath.Join(dir, d)); err != nil {
			t.Skip("cannot create symlinks here: " + err.Error())
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("AIXFY_HOME", dir)
	deadProxyEnv(t)
	if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: FreshKotlin\nkotlin:\n  enabled: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatal(err)
	}
	dc := NewDepsCommand(fs, services.NewLogger(), lib)

	var code int
	out, errOut := captureStdoutStderr(t, func() {
		code = dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{})
	})
	out += errOut
	if code == 0 {
		t.Fatal("plain sync on a broken install must fail, not download the toolchain")
	}
	if !strings.Contains(out, "install is incomplete") || !strings.Contains(out, "reinstall Aixfy") || !strings.Contains(out, "Nothing was downloaded") {
		t.Fatalf("plain-sync broken-install output must name the reinstall fix, got:\n%s", out)
	}

	// Explicit repair: --self inside the project scopes to dev
	// deps and may fetch. With a dead proxy it fails on the fetch
	// itself, never on the incomplete-install gate.
	out, errOut = captureStdoutStderr(t, func() {
		code = dc.RunSyncWithOptions(false, false, false, false, false, SyncOptions{Self: true})
	})
	out += errOut
	if code == 0 {
		t.Fatal("explicit repair with a dead proxy must fail on the fetch")
	}
	if strings.Contains(out, "A plain sync/build does not download the toolchain") {
		t.Fatalf("explicit --self repair hit the plain-sync gate:\n%s", out)
	}
}
