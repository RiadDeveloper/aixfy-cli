package commands

import (
	"archive/zip"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestRestoreJetified: on a failed jetify run, every file this run
// already rewrote is restored from its backup.
func TestRestoreJetified(t *testing.T) {
	dir := t.TempDir()
	orig := filepath.Join(dir, "lib.jar")
	backup := filepath.Join(dir, "lib.jar.bak")
	if err := os.WriteFile(backup, []byte("original-bytes"), 0644); err != nil {
		t.Fatalf("write backup: %v", err)
	}
	if err := os.WriteFile(orig, []byte("jetified-bytes"), 0644); err != nil {
		t.Fatalf("write jetified: %v", err)
	}
	j := &JetifyCommand{}
	j.restoreJetified([]jetifiedEntry{
		{Path: orig, BackedUp: true, BackupPath: backup},
		{Path: filepath.Join(dir, "local.jar"), BackedUp: false},
	})
	data, err := os.ReadFile(orig)
	if err != nil {
		t.Fatalf("read restored: %v", err)
	}
	if string(data) != "original-bytes" {
		t.Fatalf("restoreJetified left %q, want original bytes", data)
	}
}

// modernClass is a minimal class compiled with javac --release 17
// (class file major version 61), i.e. `public class Modern { public
// String hello() { return "hi"; } }`. It carries no android.support
// references: the point is only that Jetifier's ASM must be able to
// READ it at all.
const modernClassB64 = "yv66vgAAAD0AEQoAAgADBwAEDAAFAAYBABBqYXZhL2xhbmcvT2JqZWN0AQAGPGluaXQ+AQADKClWCAAIAQACaGkHAAoBAAZNb2Rlcm4BAARDb2RlAQAPTGluZU51bWJlclRhYmxlAQAFaGVsbG8BABQoKUxqYXZhL2xhbmcvU3RyaW5nOwEAClNvdXJjZUZpbGUBAAtNb2Rlcm4uamF2YQAhAAkAAgAAAAAAAgABAAUABgABAAsAAAAdAAEAAQAAAAUqtwABsQAAAAEADAAAAAYAAQAAAAEAAQANAA4AAQALAAAAGwABAAEAAAADEgewAAAAAQAMAAAABgABAAAAAgABAA8AAAACABA="

// TestJetifierReadsModernClassFiles guards the 2026-11-19 Jetifier fix:
// the jetifier.jar shipped before it bundled ASM 6, whose ClassReader
// rejected any class file newer than Java 9 (major 53) with
// IllegalArgumentException at ClassReader.<init>(ClassReader.java:160).
// Jetifier walks every nested archive, including lint.jar inside an AAR,
// and androidx.activity:activity:1.6.0 ships lint classes compiled to
// Java 11 (major 55), so `aixfy jetify` crashed on stock DepTest. The
// jar now bundles Jetifier 1.0.0-beta10 with ASM 9.7 (reads up to major
// 67). If this test starts failing, the bundled jar has regressed to an
// old ASM again — rebuild it with scripts/rebuild-jetifier-jar.sh.
func TestJetifierReadsModernClassFiles(t *testing.T) {
	java, err := exec.LookPath("java")
	if err != nil {
		t.Skip("no java on PATH")
	}
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	jar := filepath.Join(filepath.Dir(thisFile), "..", "..", "tools", "jetifier.jar")
	if _, err := os.Stat(jar); err != nil {
		t.Skipf("bundled jetifier.jar not present: %v", err)
	}

	classBytes, err := base64.StdEncoding.DecodeString(modernClassB64)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(classBytes) < 8 || classBytes[6] != 0 || classBytes[7] != 61 {
		t.Fatalf("fixture is not a Java 17 class file (major 61)")
	}
	inJar := filepath.Join(t.TempDir(), "modern.jar")
	f, err := os.Create(inJar)
	if err != nil {
		t.Fatalf("create fixture jar: %v", err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("Modern.class")
	if err != nil {
		t.Fatalf("add fixture class: %v", err)
	}
	if _, err := w.Write(classBytes); err != nil {
		t.Fatalf("write fixture class: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close fixture jar: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close fixture jar file: %v", err)
	}

	outJar := inJar + ".out.jar"
	cmd := exec.Command(java, "-jar", jar, "-i", inJar, "-o", outJar)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("jetifier failed on a Java 17 class file: %v\n%s", err, out)
	}
	if _, err := os.Stat(outJar); err != nil {
		t.Fatalf("jetifier produced no output jar: %v", err)
	}
}

// TestDedupeJetifyPaths (B-P2-22): the same jar spelled three ways
// (clean, with ".." and "./" segments, through a symlinked parent
// dir) dedups to one entry; a genuinely different jar survives.
func TestDedupeJetifyPaths(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "deps")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	x := filepath.Join(sub, "x.jar")
	y := filepath.Join(sub, "y.jar")
	for _, p := range []string{x, y} {
		if err := os.WriteFile(p, []byte("jar"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	in := []string{
		x,
		filepath.Join(sub, "..", "deps", "x.jar"),
		filepath.Join(sub, ".", "x.jar"),
		filepath.Join(link, "x.jar"),
		x, // exact duplicate
		y,
	}
	got := dedupeJetifyPaths(in)
	if len(got) != 2 {
		t.Fatalf("dedupeJetifyPaths returned %d entries, want 2: %v", len(got), got)
	}
	wantX, err := filepath.EvalSymlinks(x)
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != wantX {
		t.Fatalf("first entry = %q, want canonical x.jar %q", got[0], wantX)
	}
	wantY, err := filepath.EvalSymlinks(y)
	if err != nil {
		t.Fatal(err)
	}
	if got[1] != wantY {
		t.Fatalf("second entry = %q, want %q", got[1], wantY)
	}
}
