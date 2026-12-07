package commands

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestApkLdLibraryPathContract pins the JVM loader-path fix
// (2026-12-08): the bundled JDK's libandroid-spawn.so needs
// libc++_shared.so and libzip.so/libjli.so need libz.so.1, and
// neither lives in the JDK tree — only in the Termux prefix lib
// dir (<filesDir>/usr/lib). TermuxSetup.env() is the single place
// that puts that dir on LD_LIBRARY_PATH for every CLI spawn, and
// the JVM runner preserves it after the JDK dirs.
//
// The Java cannot run in this sandbox (no Android runtime), so
// this pins the source contract instead of runtime behaviour:
// the env entry, the spawn paths that inherit it, the runner
// preservation it relies on, and the bootstrap contents it
// points at. A change to any side of the contract fails here
// first, instead of as a dlopen failure on the phone.
func TestApkLdLibraryPathContract(t *testing.T) {
	root, err := findPackageApkModuleRoot()
	if err != nil {
		t.Fatalf("findPackageApkModuleRoot: %v", err)
	}
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}

	t.Run("TermuxSetupEnvSetsPrefixLib", func(t *testing.T) {
		src := read(filepath.Join("apk", "Aixfy APK", "termux", "TermuxSetup.java"))
		envStart := strings.Index(src, "public static Map<String, String> env(Context ctx)")
		if envStart < 0 {
			t.Fatal("TermuxSetup.env() not found")
		}
		envBody := src[envStart:]
		// The put must live inside env(), before the proxy block
		// that ends it — not somewhere else in the file.
		proxyAt := strings.Index(envBody, "String proxyUrl = readProxyUrl(ctx)")
		if proxyAt < 0 {
			t.Fatal("env() proxy block not found — cannot bound the env() body")
		}
		envBody = envBody[:proxyAt]
		want := regexp.MustCompile(`(?s)env\.put\("LD_LIBRARY_PATH",\s*new File\(prefix, "lib"\)\.getAbsolutePath\(\)\)`)
		if !want.MatchString(envBody) {
			t.Error("TermuxSetup.env() must put LD_LIBRARY_PATH to new File(prefix, \"lib\") — " +
				"the prefix lib dir is where libc++_shared.so and libz.so.1 live")
		}
		if n := strings.Count(src, `env.put("LD_LIBRARY_PATH"`); n != 1 {
			t.Errorf("TermuxSetup.java sets LD_LIBRARY_PATH %d times, want exactly 1 (a second put would shadow the first)", n)
		}
	})

	t.Run("CliBridgeInheritsEnvWithoutOverride", func(t *testing.T) {
		src := read(filepath.Join("apk", "Aixfy APK", "shell", "CliBridge.java"))
		if !strings.Contains(src, "TermuxSetup.env(ctx)") {
			t.Error("CliBridge must build the CLI spawn env from TermuxSetup.env(ctx)")
		}
		// Code must never put/remove LD_LIBRARY_PATH after the
		// putAll(termuxEnv): the doc comment may name it, but no
		// env.put/env.remove call may touch it.
		if m := regexp.MustCompile(`env\.(put|remove)\("LD_LIBRARY_PATH"`).FindString(src); m != "" {
			t.Errorf("CliBridge must not override LD_LIBRARY_PATH after inheriting it from TermuxSetup.env(): found %q", m)
		}
	})

	t.Run("BuildServiceSpawnsNothing", func(t *testing.T) {
		src := read(filepath.Join("apk", "Aixfy APK", "shell", "AixfyBuildService.java"))
		if strings.Contains(src, "ProcessBuilder") || strings.Contains(src, "Runtime.getRuntime") {
			t.Error("AixfyBuildService must not spawn processes — it only holds a foreground notification; " +
				"a spawn here would bypass TermuxSetup.env() and its LD_LIBRARY_PATH")
		}
	})

	t.Run("RunnerPreservesAmbientLdPath", func(t *testing.T) {
		src := read(filepath.Join("aixfy-jvm-runner", "jvm_runner.c"))
		if !strings.Contains(src, "strcat(np, old)") {
			t.Error("jvm_runner.c ensure_ld_path() must append the inherited LD_LIBRARY_PATH after the JDK dirs — " +
				"the TermuxSetup.env() fix relies on that preservation, it is not optional")
		}
	})

	t.Run("BootstrapShipsPrefixLibs", func(t *testing.T) {
		zipPath := filepath.Join(root, "apk", "Aixfy APK", "termux", "bootstrap", "bootstrap-aarch64.zip")
		r, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("open bootstrap zip: %v", err)
		}
		defer r.Close()
		entries := map[string]uint64{}
		var symlinks string
		for _, f := range r.File {
			entries[f.Name] = f.UncompressedSize64
			if f.Name == "SYMLINKS.txt" {
				rc, err := f.Open()
				if err != nil {
					t.Fatalf("open SYMLINKS.txt: %v", err)
				}
				data, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatalf("read SYMLINKS.txt: %v", err)
				}
				symlinks = string(data)
			}
		}
		// libc++_shared.so: the lib libandroid-spawn.so needs.
		if size, ok := entries["lib/libc++_shared.so"]; !ok || size == 0 {
			t.Error("bootstrap zip must ship lib/libc++_shared.so (libandroid-spawn.so needs it)")
		} else if size != 1292904 {
			t.Errorf("lib/libc++_shared.so size = %d, want 1292904 (bootstrap 0.118.3) — a changed bootstrap needs a re-audit", size)
		}
		// libz.so.1.3.1 + the libz.so.1 symlink: libzip.so/libjli.so need libz.so.1.
		if size, ok := entries["lib/libz.so.1.3.1"]; !ok || size == 0 {
			t.Error("bootstrap zip must ship lib/libz.so.1.3.1 (libzip.so/libjli.so need libz.so.1)")
		}
		if !strings.Contains(symlinks, "libz.so.1.3.1\u2190./lib/libz.so.1") {
			t.Error("bootstrap SYMLINKS.txt must map libz.so.1 to libz.so.1.3.1 — without the symlink the prefix has no libz.so.1 for libzip.so/libjli.so")
		}
	})
}
