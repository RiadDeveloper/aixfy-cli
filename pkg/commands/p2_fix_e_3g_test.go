package commands

// P2 fix-E repro test (2026-11-21, T4 aarrename 3g): checkNativeNames
// silently skipped an unreadable .so (and swallowed walk errors), so
// native code that finds classes by name shipped unchecked.

import (
	"aixfy/pkg/services"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FP2-14: a .so calling FindClass("com/foo/Bar") — the
// slash-separated internal form — used to ship unchecked: the JNI
// scan only saw Java_… symbols, L…; descriptors and dotted
// com.foo.Bar names. A renamed class the native code looks up by
// that name must fail loudly like the other three shapes, unless
// its package is in original_names.
func TestFixE_CheckNativeNamesSlashForm(t *testing.T) {
	dir := t.TempDir()
	jniDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(jniDir, 0755); err != nil {
		t.Fatal(err)
	}
	// A plausible .so string table: a FindClass argument, a
	// RegisterNatives-style entry, and a bare path that must NOT
	// trip the check (no such class in the AAR).
	so := "FindClass\x00com/foo/Bar\x00com/foo/Bar$Inner\x00usr/lib/foo\x00java/lang/Object\x00"
	if err := os.WriteFile(filepath.Join(jniDir, "libfoo.so"), []byte(so), 0644); err != nil {
		t.Fatal(err)
	}
	writeFixEClassesJar(t, filepath.Join(dir, "classes.jar"), "com/foo/Bar.class", "com/foo/Bar$Inner.class")
	bc := &BuildCommand{lgr: services.NewLogger()}
	err := bc.checkNativeNames(dir, nil)
	if err == nil {
		t.Fatalf("slash-form FindClass(\"com/foo/Bar\") must fail the JNI check, got nil error")
	}
	if !strings.Contains(err.Error(), "com.foo") {
		t.Fatalf("the error must name the offending package, got: %v", err)
	}
	// The same package in original_names silences it.
	if err := bc.checkNativeNames(dir, []string{"com.foo"}); err != nil {
		t.Fatalf("original_names must silence the slash-form check, got: %v", err)
	}
}

// FP2-14 (negative): a slash-form string naming no class in the AAR
// — a framework class, or a bare path — must not trip the check.
func TestFixE_CheckNativeNamesSlashFormNoFalsePositive(t *testing.T) {
	dir := t.TempDir()
	jniDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(jniDir, 0755); err != nil {
		t.Fatal(err)
	}
	so := "FindClass\x00java/lang/Object\x00usr/lib/foo\x00com/other/Missing\x00"
	if err := os.WriteFile(filepath.Join(jniDir, "libfoo.so"), []byte(so), 0644); err != nil {
		t.Fatal(err)
	}
	writeFixEClassesJar(t, filepath.Join(dir, "classes.jar"), "com/foo/Bar.class")
	bc := &BuildCommand{lgr: services.NewLogger()}
	if err := bc.checkNativeNames(dir, nil); err != nil {
		t.Fatalf("slash-form strings naming no shipped class must not trip the check, got: %v", err)
	}
}

func TestFixE_CheckNativeNamesUnreadableSo(t *testing.T) {
	dir := t.TempDir()
	jniDir := filepath.Join(dir, "jni", "arm64-v8a")
	if err := os.MkdirAll(jniDir, 0755); err != nil {
		t.Fatal(err)
	}
	// A dangling symlink: ReadFile fails, so the old code skipped it
	// silently and reported no offenders.
	if err := os.Symlink(filepath.Join(dir, "does-not-exist.so"), filepath.Join(jniDir, "libfoo.so")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	writeFixEClassesJar(t, filepath.Join(dir, "classes.jar"), "com/foo/Bar.class")
	bc := &BuildCommand{lgr: services.NewLogger()}
	err := bc.checkNativeNames(dir, nil)
	if err == nil {
		t.Fatalf("an unreadable .so must fail the JNI check loudly, not be skipped silently")
	}
	if !strings.Contains(err.Error(), "libfoo.so") {
		t.Fatalf("the error must name the unreadable .so: %v", err)
	}
}
