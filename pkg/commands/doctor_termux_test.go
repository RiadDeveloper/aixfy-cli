package commands

import (
	"strings"
	"testing"
)

// isTermux: TERMUX_VERSION alone is enough, and so is a Termux
// $PREFIX — a user who cleared one still has the other. A plain
// Linux/macOS machine has neither.
func TestIsTermux(t *testing.T) {
	t.Setenv("TERMUX_VERSION", "0.118.0")
	t.Setenv("PREFIX", "")
	if !isTermux() {
		t.Fatal("TERMUX_VERSION set but isTermux() is false")
	}
	t.Setenv("TERMUX_VERSION", "")
	t.Setenv("PREFIX", "/data/data/com.termux/files/usr")
	if !isTermux() {
		t.Fatal("Termux PREFIX set but isTermux() is false")
	}
	t.Setenv("PREFIX", "/usr")
	if isTermux() {
		t.Fatal("plain /usr PREFIX reported as Termux")
	}
}

// checkTermux without a JDK must fail with the Termux install
// command — not the desktop Temurin link checkJava gives — and
// with a JDK present it must pass with the version named.
func TestCheckTermux(t *testing.T) {
	d := testDoctorCommand(t, t.TempDir())

	// Build the fake javac FIRST, while `go` is still on PATH:
	// the no-JDK half below empties PATH, and a first fake-exe
	// build with no `go` on PATH fails (retried on the next call
	// now, but this test must not depend on that).
	binDir := t.TempDir()
	writeFakeExe(t, binDir, "javac", fakeExeBehavior{Stderr: "javac 17.0.9"})

	// No javac anywhere: fail + Termux fix.
	t.Setenv("TERMUX_VERSION", "0.118.0")
	t.Setenv("PATH", t.TempDir())
	check := d.checkTermux()
	if check.status != "fail" {
		t.Fatalf("expected fail with no JDK under Termux, got %+v", check)
	}
	if !strings.Contains(check.fix, "pkg install openjdk-17") {
		t.Fatalf("Termux JDK fix must name `pkg install openjdk-17`, got: %q", check.fix)
	}

	// A fake javac on PATH: ok + version.
	t.Setenv("PATH", binDir)
	check = d.checkTermux()
	if check.status != "ok" {
		t.Fatalf("expected ok with javac under Termux, got %+v", check)
	}
	if !strings.Contains(check.detail, "17") {
		t.Fatalf("Termux ok detail must name the javac version, got: %q", check.detail)
	}
}
