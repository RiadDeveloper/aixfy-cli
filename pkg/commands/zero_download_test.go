package commands

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// Zero-download fresh setup (2026-12-14, widened 2026-12-15): a
// project whose only roots are bundled coordinates (the Xtend
// runtime pair, or the Kotlin stdlib at the bundled version
// declared by hand) syncs offline from the install tree — no
// Gradle spawn, no network — and a broken bundle fails loudly
// as an incomplete install instead of silently downloading.

func TestOnlyBundledRoots(t *testing.T) {
	pair := services.XtendRuntimeLibCoords()
	stdlib := "org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion
	if !onlyBundledRoots(pair, nil) {
		t.Fatal("the injected pair must count as bundled-only roots")
	}
	if !onlyBundledRoots([]string{pair[0], pair[0], pair[1]}, nil) {
		t.Fatal("duplicates of the pair must count as bundled-only roots")
	}
	if !onlyBundledRoots([]string{stdlib}, nil) {
		t.Fatal("a declared bundled stdlib must count as bundled-only roots")
	}
	if !onlyBundledRoots(nil, []string{stdlib}) {
		t.Fatal("a compile_time bundled stdlib (provided root) must count as bundled-only roots")
	}
	if !onlyBundledRoots(append(append([]string(nil), pair...), stdlib), []string{"org.jetbrains:annotations:13.0"}) {
		t.Fatal("a mixed Xtend+Kotlin bundled root set must count as bundled-only roots")
	}
	if onlyBundledRoots(nil, nil) {
		t.Fatal("no roots is the empty-project path, not the bundled path")
	}
	if onlyBundledRoots(append(append([]string(nil), pair...), "com.squareup.retrofit2:retrofit:2.11.0"), nil) {
		t.Fatal("a real user dependency must keep the configured resolver")
	}
	if onlyBundledRoots(pair, []string{"com.squareup.retrofit2:retrofit:2.11.0"}) {
		t.Fatal("a provided user dependency must keep the configured resolver")
	}
	// Common libraries bundled in compilers/common-runtime
	// (2026-12-23): the exact versions most projects declare
	// resolve offline; any other version is a real dependency.
	if !onlyBundledRoots([]string{stdlib, "com.squareup.okhttp3:okhttp:4.12.0"}, nil) {
		t.Fatal("stdlib + bundled okhttp must count as bundled-only roots")
	}
	if !onlyBundledRoots([]string{"com.google.code.gson:gson:2.10.1"}, nil) {
		t.Fatal("bundled gson must count as a bundled-only root")
	}
	if onlyBundledRoots([]string{"com.squareup.okhttp3:okhttp:4.11.0"}, nil) {
		t.Fatal("another okhttp version is a real dependency, not the bundled one")
	}
	if onlyBundledRoots([]string{"org.eclipse.xtend:org.eclipse.xtend.lib:2.37.0"}, nil) {
		t.Fatal("another Xtend version is not the bundled pair")
	}
	if onlyBundledRoots([]string{"org.jetbrains.kotlin:kotlin-stdlib:1.9.24"}, nil) {
		t.Fatal("a user-pinned stdlib version is a real dependency, not the bundled one")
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
	if err := dc.syncProjectDeps(cfg, nil, services.XtendRuntimeLibCoords(), false, false); err != nil {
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

// A Kotlin project still declaring the bundled stdlib by hand
// (the old template shape) syncs offline from
// compilers/kotlin-runtime: no Gradle spawn, no download, in
// either scope (dependencies: compile root, compile_time:
// provided root).
func TestSyncDeclaredBundledStdlibOfflineNoGradle(t *testing.T) {
	stdlib := "org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion
	for _, tc := range []struct {
		name     string
		provided []string
		compile  []string
	}{
		{"compile root", nil, []string{stdlib}},
		{"provided root", []string{stdlib}, nil},
		{"mixed with xtend pair", nil, append(services.XtendRuntimeLibCoords(), stdlib)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := t.TempDir()
			root := ideRepoRoot(t)
			symlinkRepoToolTree(t, root, dir)
			t.Setenv("HOME", home)
			t.Setenv("AIXFY_HOME", dir)
			deadProxyEnv(t)
			if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: DeclaredStdlib\n"), 0o644); err != nil {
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
			cfg.Resolver = "gradle" // the desktop default: must not spawn Gradle
			if err := dc.syncProjectDeps(cfg, tc.provided, tc.compile, false, false); err != nil {
				t.Fatalf("declared-stdlib sync (offline, dead proxy): %v", err)
			}
			foundStdlib := false
			for _, k := range lib.ExtensionDepsBox.Keys() {
				art, err := lib.ExtensionDepsBox.Get(k)
				if err != nil || art == nil {
					t.Fatalf("box entry %s: art=%v err=%v", k, art, err)
				}
				if strings.Contains(filepath.ToSlash(art.ArtifactFile), "compilers/kotlin-runtime/") &&
					strings.Contains(art.Coordinate, "kotlin-stdlib") {
					foundStdlib = true
				}
				if !strings.Contains(filepath.ToSlash(art.ArtifactFile), "compilers/xtend-runtime/") &&
					!strings.Contains(filepath.ToSlash(art.ArtifactFile), "compilers/kotlin-runtime/") {
					t.Errorf("artifact %s resolved outside the bundled trees: %s", k, art.ArtifactFile)
				}
			}
			if !foundStdlib {
				t.Fatalf("stdlib not resolved from compilers/kotlin-runtime, box keys %v", lib.ExtensionDepsBox.Keys())
			}
			if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
				t.Fatal("declared-stdlib sync extracted the Gradle distribution (~/.aixfy-gradle exists)")
			}
		})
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
	err = dc.syncProjectDeps(cfg, nil, services.XtendRuntimeLibCoords(), false, false)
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

// TestFreshTreeCreateBuildZeroDownload is the fresh-PC regression
// test (Z5, 2026-12-14): a fresh install tree (tool dirs only —
// no dependencies/ store, no cache/), a fresh HOME, and a dead
// proxy for both Go and the JVMs, then create + build a default
// project per language. Every leg must succeed with zero network
// fetches and no Gradle distribution extraction. Skipped in
// -short mode and when no JDK is available; the sync-level legs
// above cover the routing in those runs.
func TestFreshTreeCreateBuildZeroDownload(t *testing.T) {
	if testing.Short() {
		t.Skip("fresh-tree create+build per language is a full-build test; skipped in -short mode")
	}
	javaHome := os.Getenv("JAVA_HOME")
	if javaHome == "" {
		if p, err := exec.LookPath("java"); err == nil {
			javaHome = filepath.Dir(filepath.Dir(p))
		}
	}
	if javaHome == "" {
		t.Skip("no JDK available (JAVA_HOME unset, no java on PATH)")
	}
	root := ideRepoRoot(t)
	for _, lang := range []string{"Java", "Kotlin", "Xtend"} {
		t.Run(lang, func(t *testing.T) {
			install := t.TempDir()
			home := t.TempDir()
			work := t.TempDir()
			symlinkRepoToolTree(t, root, install)
			t.Setenv("HOME", home)
			t.Setenv("AIXFY_HOME", install)
			t.Setenv("JAVA_HOME", javaHome)
			t.Setenv("JAVA_TOOL_OPTIONS", "-Dhttp.proxyHost=127.0.0.1 -Dhttp.proxyPort=9 -Dhttps.proxyHost=127.0.0.1 -Dhttps.proxyPort=9")
			t.Setenv("AIXFY_NO_DAEMON", "1")
			t.Setenv("AIXFY_UPGRADE_CHECK", "")
			deadProxyEnv(t)

			name := "Fresh" + lang
			fs, err := services.NewFileService(work, services.NewLogger())
			if err != nil {
				t.Fatal(err)
			}
			lib, err := services.NewLibService(fs, services.NewLogger())
			if err != nil {
				t.Fatal(err)
			}
			if code := NewCreateCommand(fs, services.NewLogger(), lib).Run(name, "com.example", "Test", lang, 4, false, false); code != 0 {
				t.Fatalf("create %s project: exit %d", lang, code)
			}
			projDir := filepath.Join(work, name)
			fs2, err := services.NewFileService(projDir, services.NewLogger())
			if err != nil {
				t.Fatal(err)
			}
			lib2, err := services.NewLibService(fs2, services.NewLogger())
			if err != nil {
				t.Fatal(err)
			}
			builder := NewBuildCommand(fs2, services.NewLogger(), lib2)
			var code int
			out, errOut := captureStdoutStderr(t, func() {
				code = builder.Run(false, false, false, false, false, false, false, false, false, 0, false, false, false)
			})
			out += errOut
			if code != 0 {
				t.Fatalf("fresh %s build: exit %d\n%s", lang, code, out)
			}
			aix, _ := filepath.Glob(filepath.Join(projDir, "out", "*.aix"))
			if len(aix) != 1 {
				t.Fatalf("fresh %s build: want one .aix in out/, got %v\n%s", lang, aix, out)
			}
			if strings.Contains(out, "Resolving dependencies with Gradle") || strings.Contains(out, "Downloading ") {
				t.Fatalf("fresh %s build downloaded or spawned Gradle:\n%s", lang, out)
			}
			if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
				t.Fatalf("fresh %s build extracted the Gradle distribution (~/.aixfy-gradle exists)", lang)
			}
			// No jar may land in the dependency store: everything a
			// default project needs ships in the install tree.
			store := filepath.Join(install, "dependencies")
			_ = filepath.Walk(store, func(path string, info os.FileInfo, err error) error {
				if err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(path), ".jar") {
					t.Errorf("fresh %s build downloaded a jar into the store: %s", lang, path)
				}
				return nil
			})
		})
	}
}

// A fresh project declaring the bundled common libraries
// (kotlin-stdlib + okhttp, or gson alone, or okhttp alone in a
// Java project) syncs offline from compilers/common-runtime:
// no Gradle spawn, no download (phone report 2026-12-23: the
// embedded Gradle launch wasted a long wait on exactly this
// root set).
func TestSyncBundledCommonLibrariesOfflineNoGradle(t *testing.T) {
	stdlib := "org.jetbrains.kotlin:kotlin-stdlib:" + utils.DefaultKtVersion
	for _, tc := range []struct {
		name  string
		roots []string
	}{
		{"stdlib+okhttp", []string{stdlib, "com.squareup.okhttp3:okhttp:4.12.0"}},
		{"okhttp alone", []string{"com.squareup.okhttp3:okhttp:4.12.0"}},
		{"gson alone", []string{"com.google.code.gson:gson:2.10.1"}},
		{"xtend pair+okhttp+gson", append(services.XtendRuntimeLibCoords(),
			"com.squareup.okhttp3:okhttp:4.12.0", "com.google.code.gson:gson:2.10.1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			home := t.TempDir()
			root := ideRepoRoot(t)
			symlinkRepoToolTree(t, root, dir)
			t.Setenv("HOME", home)
			t.Setenv("AIXFY_HOME", dir)
			deadProxyEnv(t)
			if err := os.WriteFile(filepath.Join(dir, "aixfy.yml"), []byte("name: CommonLibs\n"), 0o644); err != nil {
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
			cfg.Resolver = "gradle" // the default: must not spawn Gradle
			if err := dc.syncProjectDeps(cfg, nil, tc.roots, false, false); err != nil {
				t.Fatalf("bundled common-libraries sync (offline, dead proxy): %v", err)
			}
			if len(lib.ExtensionDepsBox.Keys()) == 0 {
				t.Fatal("bundled common-libraries sync resolved nothing")
			}
			for _, k := range lib.ExtensionDepsBox.Keys() {
				art, err := lib.ExtensionDepsBox.Get(k)
				if err != nil || art == nil {
					t.Fatalf("box entry %s: art=%v err=%v", k, art, err)
				}
				p := filepath.ToSlash(art.ArtifactFile)
				if !strings.Contains(p, "compilers/common-runtime/") &&
					!strings.Contains(p, "compilers/kotlin-runtime/") &&
					!strings.Contains(p, "compilers/xtend-runtime/") {
					t.Errorf("artifact %s resolved outside the bundled trees: %s", k, art.ArtifactFile)
				}
			}
			if _, err := os.Stat(filepath.Join(home, ".aixfy-gradle")); !os.IsNotExist(err) {
				t.Fatal("bundled common-libraries sync extracted the Gradle distribution (~/.aixfy-gradle exists)")
			}
		})
	}
}
