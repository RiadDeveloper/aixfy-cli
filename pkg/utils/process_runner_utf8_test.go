package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// NEW-9: a child JVM runs UTF-8 whatever the locale is, so a
// non-ASCII source path survives a POSIX locale. The flag and the
// locale both live in ProcessRunner (process_runner.go); these
// tests pin the shape of each.

// java gets -Dfile.encoding=UTF-8 first: JVM options must precede
// the main class, and every java argv this tool builds starts with
// a dash flag.
func TestJVMUTF8ArgsJavaPrependsFlag(t *testing.T) {
	args := []string{"-cp", "some.jar", "com.example.Main"}
	got := jvmUTF8Args("/usr/lib/jvm/java-17/bin/java", args)
	want := []string{"-Dfile.encoding=UTF-8", "-cp", "some.jar", "com.example.Main"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("jvmUTF8Args(java) = %v, want %v", got, want)
	}
}

// javac gets the -J form: -J passes a launcher flag to javac's JVM.
func TestJVMUTF8ArgsJavacPrependsJFlag(t *testing.T) {
	args := []string{"@/some/javac.args"}
	got := jvmUTF8Args("/usr/lib/jvm/java-17/bin/javac", args)
	if len(got) != 2 || got[0] != "-J-Dfile.encoding=UTF-8" || got[1] != "@/some/javac.args" {
		t.Fatalf("jvmUTF8Args(javac) = %v, want [-J-Dfile.encoding=UTF-8 @/some/javac.args]", got)
	}
}

// Windows launcher names (.exe) count too — locale variables mean
// nothing to the JVM there, so the flag is the whole fix.
func TestJVMUTF8ArgsWindowsExe(t *testing.T) {
	got := jvmUTF8Args(`C:\jdk-17\bin\java.exe`, []string{"-version"})
	if len(got) != 2 || got[0] != "-Dfile.encoding=UTF-8" {
		t.Fatalf("jvmUTF8Args(java.exe) = %v, want the flag prepended", got)
	}
	got = jvmUTF8Args(`C:\jdk-17\bin\javac.exe`, []string{"-version"})
	if len(got) != 2 || got[0] != "-J-Dfile.encoding=UTF-8" {
		t.Fatalf("jvmUTF8Args(javac.exe) = %v, want the -J flag prepended", got)
	}
}

// A flag already present is never duplicated.
func TestJVMUTF8ArgsDoesNotDuplicate(t *testing.T) {
	args := []string{"-Dfile.encoding=UTF-8", "-cp", "x.jar", "Main"}
	if got := jvmUTF8Args("java", args); len(got) != len(args) {
		t.Fatalf("jvmUTF8Args duplicated an existing -Dfile.encoding: %v", got)
	}
	args = []string{"-J-Dfile.encoding=UTF-8", "@/x.args"}
	if got := jvmUTF8Args("javac", args); len(got) != len(args) {
		t.Fatalf("jvmUTF8Args duplicated an existing -J-Dfile.encoding: %v", got)
	}
}

// Non-JVM children are untouched: aidl, cmake, git and friends
// never see a JVM flag or a forced locale.
func TestJVMUTF8ArgsNonJVMUntouched(t *testing.T) {
	for _, exe := range []string{"aidl", "cmake", "git", "/usr/bin/strip", "aixfy-jvm-runner"} {
		args := []string{"-version"}
		if got := jvmUTF8Args(exe, args); len(got) != 1 || got[0] != "-version" {
			t.Fatalf("jvmUTF8Args(%s) = %v, want the args unchanged", exe, got)
		}
	}
}

// The Android bridge's --javac marker keeps first position: a -J
// flag after it would be handed to javac's main, which rejects it
// as unknown. (Unreachable while isJVMExe gates on the basename —
// the runner binary is never java/javac — but the marker must
// never lose first position if that ever changes.)
func TestJVMUTF8ArgsJavacMarkerKeepsFirstPosition(t *testing.T) {
	args := []string{"--javac", "@/some/javac.args"}
	got := jvmUTF8Args("javac", args)
	if len(got) != 2 || got[0] != "--javac" {
		t.Fatalf("jvmUTF8Args with --javac marker = %v, want the marker first and untouched", got)
	}
}

// A POSIX locale gains LC_ALL=C.UTF-8; Go's exec keeps the last
// value for a duplicated key, so the appended value overrides an
// inherited LC_ALL=C / LC_CTYPE=POSIX.
func TestJVMUTF8EnvPOSIXLocaleGainsUTF8(t *testing.T) {
	env := []string{"PATH=/usr/bin", "LC_CTYPE=POSIX", "LANG="}
	got := jvmUTF8Env("java", env)
	found := false
	for _, kv := range got {
		if kv == "LC_ALL=C.UTF-8" {
			found = true
		}
	}
	if !found {
		t.Fatalf("jvmUTF8Env(POSIX) = %v, want LC_ALL=C.UTF-8 appended", got)
	}
}

// A locale that already names UTF-8 is left alone — forcing
// C.UTF-8 over e.g. en_US.UTF-8 would only change message
// language, not charset.
func TestJVMUTF8EnvUTF8LocaleUntouched(t *testing.T) {
	env := []string{"LC_ALL=en_US.UTF-8"}
	if got := jvmUTF8Env("java", env); len(got) != len(env) {
		t.Fatalf("jvmUTF8Env(en_US.UTF-8) = %v, want the env unchanged", got)
	}
}

// Precedence: LC_ALL beats LANG, so LC_ALL=C with LANG UTF-8 is
// still a POSIX locale and still gains the override.
func TestJVMUTF8EnvLCAllBeatsLang(t *testing.T) {
	env := []string{"LC_ALL=C", "LANG=en_US.UTF-8"}
	got := jvmUTF8Env("javac", env)
	found := false
	for _, kv := range got {
		if kv == "LC_ALL=C.UTF-8" {
			found = true
		}
	}
	if !found {
		t.Fatalf("jvmUTF8Env(LC_ALL=C, LANG=UTF-8) = %v, want LC_ALL=C.UTF-8 appended", got)
	}
}

// Non-JVM children keep their environment exactly.
func TestJVMUTF8EnvNonJVMUntouched(t *testing.T) {
	env := []string{"LC_CTYPE=POSIX"}
	if got := jvmUTF8Env("aidl", env); len(got) != len(env) {
		t.Fatalf("jvmUTF8Env(aidl) = %v, want the env unchanged", got)
	}
}

func testJDKExe(t *testing.T, name string) string {
	t.Helper()
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		p := filepath.Join(jh, "bin", name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not available (no JAVA_HOME, not on PATH)", name)
	}
	return p
}

// Live proof of the flag: `java` under a POSIX locale reports
// file.encoding UTF-8 through the real ProcessRunner path.
func TestRunOutputJavaFileEncodingUTF8UnderPOSIXLocale(t *testing.T) {
	java := testJDKExe(t, "java")
	pr := &ProcessRunner{}
	out, err := pr.RunOutput(java, []string{"-XshowSettings:properties", "-version"},
		[]string{"LC_ALL=C", "LC_CTYPE=POSIX", "LANG="})
	if err != nil {
		t.Fatalf("RunOutput java -version: %v\n%s", err, out)
	}
	if !strings.Contains(out, "file.encoding = UTF-8") {
		t.Fatalf("java under POSIX locale reports:\n%s\nwant file.encoding = UTF-8", out)
	}
}

// Live proof of the bug NEW-9 fixes: javac reads its @argfile in
// the platform charset, so a UTF-8 non-ASCII source path
// (Café.java) fails with MalformedInputException under a POSIX
// locale — unless the runner forces UTF-8. The whole build goes
// through this exact shape (javac @<argsfile>), so this is the
// failure, not a simulation of it.
func TestRunExecutableJavacNonASCIIPathUnderPOSIXLocale(t *testing.T) {
	javac := testJDKExe(t, "javac")
	dir := t.TempDir()
	src := filepath.Join(dir, "Café.java")
	if err := os.WriteFile(src, []byte("class Cafe {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "out")
	if err := os.Mkdir(outDir, 0755); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(dir, "javac.args")
	content := "-d " + outDir + "\n" + src + "\n"
	if err := os.WriteFile(argsFile, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	pr := &ProcessRunner{}
	err := pr.RunExecutable(javac, []string{"@" + argsFile},
		[]string{"LC_ALL=C", "LC_CTYPE=POSIX", "LANG="})
	if err != nil {
		t.Fatalf("javac @argfile with non-ASCII path under POSIX locale failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "Cafe.class")); err != nil {
		t.Fatalf("javac produced no Cafe.class: %v", err)
	}
}
