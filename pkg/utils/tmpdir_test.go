package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// badTmpPath is a TMPDIR that can never be created: its parent is a
// regular file. It stands in for the phone's inherited
// /data/data/com.termux/files/usr/tmp (nonexistent inside the Aixfy
// app, uncreatable there) without depending on the test host's
// permissions on /data.
func badTmpPath(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(blocker, "usr", "tmp")
}

func TestSanitizeTmpEnvBadTmpdirAppEnv(t *testing.T) {
	home := t.TempDir()
	env := []string{
		"AIXFY_TERMUX_ENV=1",
		"AIXFY_HOME=" + home,
		"HOME=" + home,
		"TMPDIR=" + badTmpPath(t),
	}
	out, tmpDir, replaced := sanitizeTmpEnv(env)
	if !replaced {
		t.Fatal("bad inherited TMPDIR was not replaced")
	}
	want := filepath.Join(home, "temp")
	if tmpDir != want {
		t.Fatalf("tmpDir = %q, want app-owned %q", tmpDir, want)
	}
	if v, _ := lastEnvValue(out, "TMPDIR"); v != want {
		t.Fatalf("child TMPDIR = %q, want %q", v, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("replacement tmp dir was not created: %v", err)
	}
}

func TestSanitizeTmpEnvUnsetAppEnv(t *testing.T) {
	home := t.TempDir()
	env := []string{"AIXFY_TERMUX_ENV=1", "AIXFY_HOME=" + home, "HOME=" + home}
	out, tmpDir, replaced := sanitizeTmpEnv(env)
	if !replaced || tmpDir != filepath.Join(home, "temp") {
		t.Fatalf("unset TMPDIR in app env: tmpDir=%q replaced=%v, want %q/true", tmpDir, replaced, filepath.Join(home, "temp"))
	}
	if v, _ := lastEnvValue(out, "TMPDIR"); v != tmpDir {
		t.Fatalf("child TMPDIR = %q, want %q", v, tmpDir)
	}
}

func TestSanitizeTmpEnvValidKeptAndDesktopUnsetUnchanged(t *testing.T) {
	good := filepath.Join(t.TempDir(), "mytmp")
	env := []string{"TMPDIR=" + good}
	out, tmpDir, replaced := sanitizeTmpEnv(env)
	if replaced || tmpDir != good || len(out) != len(env) {
		t.Fatalf("valid TMPDIR changed: out=%v tmpDir=%q replaced=%v", out, tmpDir, replaced)
	}
	if fi, err := os.Stat(good); err != nil || !fi.IsDir() {
		t.Fatalf("valid-but-missing TMPDIR was not created: %v", err)
	}

	env = []string{"HOME=" + t.TempDir()}
	out, tmpDir, replaced = sanitizeTmpEnv(env)
	if replaced || tmpDir != "" || len(out) != len(env) {
		t.Fatalf("desktop unset TMPDIR changed: out=%v tmpDir=%q replaced=%v", out, tmpDir, replaced)
	}
}

func TestSanitizeTmpEnvBadTempRepaired(t *testing.T) {
	home := t.TempDir()
	good := filepath.Join(home, "tmp")
	env := []string{"TMPDIR=" + good, "TEMP=" + badTmpPath(t), "TMP=" + badTmpPath(t)}
	out, tmpDir, _ := sanitizeTmpEnv(env)
	for _, key := range []string{"TEMP", "TMP"} {
		if v, _ := lastEnvValue(out, key); v != tmpDir {
			t.Fatalf("%s = %q, want repaired %q", key, v, tmpDir)
		}
	}
}

func TestJvmTmpdirArgs(t *testing.T) {
	home := t.TempDir()
	tmp := filepath.Join(home, "temp")
	appEnv := []string{"AIXFY_TERMUX_ENV=1", "AIXFY_JVM_RUNNER=/native/libaixfy_jvm_runner.so", "TMPDIR=" + tmp}

	// The embedded-Gradle shape: JVM bridge exe, -jar argv, app env.
	got := jvmTmpdirArgs("/native/libaixfy_jvm_runner.so",
		[]string{"-Djava.net.preferIPv4Stack=true", "-jar", "launcher.jar"}, appEnv, tmp, false)
	if len(got) == 0 || got[0] != "-Djava.io.tmpdir="+tmp {
		t.Fatalf("runner argv not pinned: %v", got)
	}
	// Already pinned: never duplicated.
	already := []string{"-Djava.io.tmpdir=/elsewhere", "-jar", "x.jar"}
	if got := jvmTmpdirArgs("java", already, appEnv, tmp, true); len(got) != len(already) {
		t.Fatalf("existing pin duplicated: %v", got)
	}
	// Desktop, valid TMPDIR: argv byte-identical.
	desk := []string{"-jar", "x.jar"}
	if got := jvmTmpdirArgs("java", desk, []string{"TMPDIR=" + tmp}, tmp, false); len(got) != len(desk) {
		t.Fatalf("desktop argv changed: %v", got)
	}
	// Desktop, TMPDIR had to be replaced: pin the replacement.
	if got := jvmTmpdirArgs("java", desk, []string{"TMPDIR=" + tmp}, tmp, true); got[0] != "-Djava.io.tmpdir="+tmp {
		t.Fatalf("replaced-TMPDIR argv not pinned: %v", got)
	}
	// javac takes the -J form; the --javac bridge shape takes none.
	if got := jvmTmpdirArgs("javac", []string{"@args"}, appEnv, tmp, false); got[0] != "-J-Djava.io.tmpdir="+tmp {
		t.Fatalf("javac argv not -J pinned: %v", got)
	}
	bridge := []string{"--javac", "@args"}
	if got := jvmTmpdirArgs("/native/libaixfy_jvm_runner.so", bridge, appEnv, tmp, true); len(got) != len(bridge) {
		t.Fatalf("--javac argv changed: %v", got)
	}
	// Native tools never get a JVM flag (their env is sanitised).
	clang := []string{"-c", "x.c"}
	clangGot := jvmTmpdirArgs("/native/libaixfy_clang.so", clang, appEnv, tmp, true)
	if len(clangGot) != len(clang) || strings.Contains(strings.Join(clangGot, " "), "java.io.tmpdir") {
		t.Fatalf("clang argv changed: %v", clangGot)
	}
}
