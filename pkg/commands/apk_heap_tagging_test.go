package commands

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestApkHeapTaggingOptOut pins the vivo Y33s / Android 13 build-abort
// fix (2026-12-09): the same APK builds fine on the Galaxy A50
// (Android 11) but javac aborts on the vivo with "Pointer tag for
// 0x... was truncated" + "signal: aborted" during "Compiling
// sources". Android 11+ tags native heap pointers in the top byte
// (scudo TBI heap tagging) on devices whose kernel supports
// Top-Byte Ignore, and bionic aborts when a tagged pointer is
// freed after its tag was stripped; the bundled OpenJDK's native
// code does exactly that. The opt-out has two halves, and both
// must stay in place:
//
//  1. The shell manifest disables tagging for the app process
//     (Google's documented escape hatch:
//     android:allowNativeHeapPointerTagging="false").
//  2. The JVM runner disables it in-process for every JVM child
//     (mallopt M_BIONIC_SET_HEAP_TAGGING_LEVEL /
//     M_HEAP_TAGGING_LEVEL_NONE, looked up with dlsym so the
//     API-24 runner still loads on Android 7) — the manifest
//     flag only reaches the zygote-spawned app process, not
//     this exec'd JVM child, and the crash happens in the JVM.
//
// The Java cannot run in this sandbox (no Android runtime), so
// this pins the source contract instead of runtime behaviour.
func TestApkHeapTaggingOptOut(t *testing.T) {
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

	t.Run("ManifestDisablesPointerTagging", func(t *testing.T) {
		src := read(filepath.Join("apk", "Aixfy APK", "shell", "AndroidManifest.xml"))
		if !strings.Contains(src, `android:allowNativeHeapPointerTagging="false"`) {
			t.Error("shell AndroidManifest.xml must set android:allowNativeHeapPointerTagging=\"false\" on <application> — " +
				"the documented escape hatch for the tagged-pointer abort on TBI-capable devices (vivo Y33s, Android 13)")
		}
		// The manifest must still parse: the flag must not break
		// the package-apk manifest reader (or aapt2 at release).
		if _, err := parsePackageApkManifest([]byte(src), "AndroidManifest.xml"); err != nil {
			t.Errorf("shell manifest with the tagging flag must still parse: %v", err)
		}
	})

	t.Run("RunnerDisablesTaggingInProcess", func(t *testing.T) {
		src := read(filepath.Join("aixfy-jvm-runner", "jvm_runner.c"))
		if !strings.Contains(src, "M_BIONIC_SET_HEAP_TAGGING_LEVEL") ||
			!strings.Contains(src, "M_HEAP_TAGGING_LEVEL_NONE") {
			t.Error("jvm_runner.c must reference M_BIONIC_SET_HEAP_TAGGING_LEVEL / M_HEAP_TAGGING_LEVEL_NONE — " +
				"the in-process opt-out for the JVM child")
		}
		if !strings.Contains(src, `dlsym(RTLD_DEFAULT, "mallopt")`) {
			t.Error("jvm_runner.c must look mallopt up with dlsym — a link-time reference would break loading " +
				"on Android 7.0/7.1 (mallopt only exists in bionic from API 26, the runner targets API 24)")
		}
		if direct := regexp.MustCompile(`(?m)^[ \t]*mallopt\(`).FindString(src); direct != "" {
			t.Error("jvm_runner.c must not call mallopt directly — it must go through the dlsym'd function pointer")
		}
		// The opt-out must run at the top of main(), before any
		// JVM work — and before the re-exec in ensure_ld_path(),
		// which re-enters main().
		callAt := strings.Index(src, "disable_heap_pointer_tagging();")
		if callAt < 0 {
			t.Fatal("jvm_runner.c main() must call disable_heap_pointer_tagging()")
		}
		if startAt := strings.Index(src, "start_jvm(jdk, libjvm"); startAt >= 0 && callAt > startAt {
			t.Error("disable_heap_pointer_tagging() must run before start_jvm() in main()")
		}
		if mainAt := strings.Index(src, "int main(int argc, char **argv)"); mainAt >= 0 && callAt < mainAt {
			t.Error("disable_heap_pointer_tagging() must be called from inside main(), not before it")
		}
	})
}
