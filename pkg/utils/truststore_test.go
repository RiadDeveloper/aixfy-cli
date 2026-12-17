package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Phone bug 2026-12-18: the bundled JDK's cacerts was a
// dangling Termux symlink, so embedded Gradle HTTPS died
// trustAnchors-empty. The pin must point app-env JVMs at the
// shipped tools/cacerts, and never pin a dangling link.
func TestJvmTrustStoreArgsAppEnv(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "tools"), 0755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(home, "tools", "cacerts")
	if err := os.WriteFile(store, []byte("fake-trust-store"), 0644); err != nil {
		t.Fatal(err)
	}
	env := []string{"AIXFY_TERMUX_ENV=1", "AIXFY_HOME=" + home, "HOME=" + home}
	args := jvmTrustStoreArgs("/files/jdk/bin/java", []string{"-jar", "x.jar"}, env)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "-Djavax.net.ssl.trustStore="+store) {
		t.Fatalf("trust store not pinned: %v", args)
	}
	if !strings.Contains(joined, "-Djavax.net.ssl.trustStorePassword=changeit") {
		t.Fatalf("trust store password not pinned: %v", args)
	}
	// Never duplicated.
	again := jvmTrustStoreArgs("/files/jdk/bin/java", args, env)
	if len(again) != len(args) {
		t.Fatalf("pin duplicated: %v", again)
	}
	// Desktop argv stays byte-identical.
	desk := jvmTrustStoreArgs("/usr/bin/java", []string{"-jar", "x.jar"},
		[]string{"AIXFY_HOME=" + home, "HOME=" + home})
	if len(desk) != 2 {
		t.Fatalf("desktop argv changed: %v", desk)
	}
	// Non-JVM children untouched.
	other := jvmTrustStoreArgs("/bin/clang", []string{"-c", "x.c"}, env)
	if len(other) != 2 {
		t.Fatalf("non-JVM argv changed: %v", other)
	}
	// --javac bridge shape untouched.
	bridge := jvmTrustStoreArgs("libaixfy_jvm_runner.so", []string{"--javac", "@args"}, env)
	if len(bridge) != 2 {
		t.Fatalf("javac bridge argv changed: %v", bridge)
	}
}

func TestShippedCacertsRejectsDanglingSymlink(t *testing.T) {
	home := t.TempDir()
	sec := filepath.Join(home, "jdk", "lib", "security")
	if err := os.MkdirAll(sec, 0755); err != nil {
		t.Fatal(err)
	}
	// The original bug shape: absolute symlink to a path that
	// does not exist in this app.
	if err := os.Symlink("/data/data/com.termux/files/usr/etc/tls/certs/java/cacerts",
		filepath.Join(sec, "cacerts")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	env := []string{"AIXFY_TERMUX_ENV=1", "AIXFY_HOME=" + home, "HOME=" + home}
	if got := shippedCacerts(env); got != "" {
		t.Fatalf("dangling symlink pinned as trust store: %q", got)
	}
	args := jvmTrustStoreArgs("/files/jdk/bin/java", []string{"-jar", "x.jar"}, env)
	if len(args) != 2 {
		t.Fatalf("argv changed with no usable trust store: %v", args)
	}
	// A real JDK cacerts is found when tools/cacerts is absent.
	if err := os.Remove(filepath.Join(sec, "cacerts")); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(sec, "cacerts")
	if err := os.WriteFile(real, []byte("real"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := shippedCacerts(env); got != real {
		t.Fatalf("jdk cacerts not found: %q", got)
	}
}
