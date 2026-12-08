package services

import (
	"os"
	"path/filepath"
	"testing"
)

// Pins the tool-tree resolution the Android phone build depends on:
// the app extracts the CLI bundle into a tool tree and points the
// CLI at it (AIXFY_ANDROID_HOME on Android, AIXFY_HOME here — the
// resolution underneath is the same code: NewFileService picks the
// home dir, toolRoot()/ResolveLibPath() find the tree among
// exeDir/cwd/AIXFYHomeDir, BundledJDKHome() returns
// ResolveLibPath("jdk") on Android). A phone `aixfy build` failed
// with "no bundled OpenJDK found" because the app never extracted
// the bundle — no tree at all — not because this resolution is
// wrong; these tests pin the correct behaviour so a regression in
// it is caught here instead of on a phone.

// makeFakeToolTree builds a minimal new-layout tool tree under dir:
// the marker dirs that make IsToolTreeDir true, the compile SDK,
// and — unless withJDK is false — the bundled JDK exactly as the
// Android bundle ships it (jdk/lib/server/libjvm.so, the file the
// Android JavaExe path stats before accepting the JDK).
func makeFakeToolTree(t *testing.T, dir string, withJDK bool) {
	t.Helper()
	files := []string{
		"platform/android-36/android.jar",
		"runtime/AndroidRuntime.jar",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar",
		"optimizers/r8/d8.jar",
		"tools/aixfy-processor.jar",
	}
	if withJDK {
		files = append(files, "jdk/lib/server/libjvm.so")
	}
	for _, rel := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fake"), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// newFileServiceWithHome builds a FileService whose cwd holds no
// tool tree, with AIXFY_HOME pointing at tree — so the tree can
// only be found through the home dir, the way the phone's
// AIXFY_ANDROID_HOME points at the extracted bundle.
func newFileServiceWithHome(t *testing.T, tree string) *FileService {
	t.Helper()
	t.Setenv("AIXFY_HOME", tree)
	t.Setenv("AIXFY_DATA_DIR", "")
	t.Setenv("AIXFY_ANDROID_HOME", "")
	fs, err := NewFileService(t.TempDir(), NewDiscardingLogger())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestResolveLibPathJDKViaAIXFYHome(t *testing.T) {
	tree := t.TempDir()
	makeFakeToolTree(t, tree, true)
	fs := newFileServiceWithHome(t, tree)

	if filepath.Clean(fs.AIXFYHomeDir) != filepath.Clean(tree) {
		t.Errorf("AIXFYHomeDir = %q, want the fake tree %s", fs.AIXFYHomeDir, tree)
	}
	root, ok := fs.toolRoot()
	if !ok || filepath.Clean(root) != filepath.Clean(tree) {
		t.Errorf("toolRoot() = %q, %v, want the fake tree %s", root, ok, tree)
	}
	got, ok := fs.ResolveLibPath("jdk")
	if !ok || filepath.Clean(got) != filepath.Clean(filepath.Join(tree, "jdk")) {
		t.Errorf("ResolveLibPath(\"jdk\") = %q, %v, want %s", got, ok, filepath.Join(tree, "jdk"))
	}
	// The exact file the Android JDK check stats
	// (lib/server/libjvm.so under the bundled JDK home).
	got, ok = fs.ResolveLibPath("jdk", "lib", "server", "libjvm.so")
	if !ok || filepath.Clean(got) != filepath.Clean(filepath.Join(tree, "jdk", "lib", "server", "libjvm.so")) {
		t.Errorf("ResolveLibPath(jdk lib/server/libjvm.so) = %q, %v, want the bundled libjvm.so", got, ok)
	}
	// The compile SDK, passed as one slash-joined string.
	got, ok = fs.ResolveLibPath("platform/android-36/android.jar")
	if !ok || filepath.Clean(got) != filepath.Clean(filepath.Join(tree, "platform", "android-36", "android.jar")) {
		t.Errorf("ResolveLibPath(\"platform/android-36/android.jar\") = %q, %v, want the android-36 jar", got, ok)
	}
}

// The exact phone failure mode: a tool tree that exists but ships
// no jdk/ (the app never extracted the bundle's JDK) must make the
// JDK resolution fail — that failure is what surfaces as "no
// bundled OpenJDK found" — while the rest of the tree still
// resolves, so the missing JDK is the only thing wrong.
func TestResolveLibPathJDKMissingFails(t *testing.T) {
	tree := t.TempDir()
	makeFakeToolTree(t, tree, false)
	fs := newFileServiceWithHome(t, tree)

	root, ok := fs.toolRoot()
	if !ok || filepath.Clean(root) != filepath.Clean(tree) {
		t.Fatalf("toolRoot() = %q, %v, want the fake tree %s (tree without jdk/ is still a tool tree)", root, ok, tree)
	}
	if got, ok := fs.ResolveLibPath("jdk"); ok {
		t.Errorf("ResolveLibPath(\"jdk\") = %q, want it to fail on a tree with no jdk/", got)
	}
	if got, ok := fs.ResolveLibPath("jdk", "lib", "server", "libjvm.so"); ok {
		t.Errorf("ResolveLibPath(jdk lib/server/libjvm.so) = %q, want it to fail on a tree with no jdk/", got)
	}
	// The tree itself is fine — only the JDK is missing.
	got, ok := fs.ResolveLibPath("platform/android-36/android.jar")
	if !ok || filepath.Clean(got) != filepath.Clean(filepath.Join(tree, "platform", "android-36", "android.jar")) {
		t.Errorf("ResolveLibPath(\"platform/android-36/android.jar\") = %q, %v, want the android-36 jar even without jdk/", got, ok)
	}
}

// JavaHomeErrorText must blame aixfy.yml on desktop (where java_home
// is the JDK) and never on Android (where java_home is ignored and
// the bundled JDK is the JDK): the phone used to fail builds with
// "Invalid java_home in aixfy.yml: no bundled OpenJDK found" for a
// bundle that was never extracted. The Android branch (bare error)
// cannot run on linux -- the phone test verifies it.
func TestJavaHomeErrorText(t *testing.T) {
	fs := newFileServiceWithHome(t, t.TempDir())
	err := fs.JavaHomeErrorText(os.ErrNotExist)
	want := "Invalid java_home in aixfy.yml: " + os.ErrNotExist.Error()
	if err != want {
		t.Errorf("JavaHomeErrorText = %q, want %q", err, want)
	}
}
