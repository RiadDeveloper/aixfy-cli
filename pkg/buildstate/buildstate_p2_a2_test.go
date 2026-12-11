package buildstate

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// P2 fix A2-2 (T5 8c): the fingerprint hashed config, sources, assets,
// deps, last_sync.json, tool jars, the JDK and the aixfy binary — but
// not android.jar, the provided runtime jars (AndroidRuntime.jar and
// friends), or the cached remote artifact contents. Swapping one of
// those under the build left the fingerprint unchanged, so the next
// build skipped as "up to date" with a stale .aix.

func TestP2_A2_FingerprintCoversRuntimeJars(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	androidJar := filepath.Join(fs.Cwd, "lib", "android", "android-36", "android.jar")
	runtimeJar := filepath.Join(fs.Cwd, "lib", "appinventor", "AndroidRuntime.jar")
	for _, p := range []string{androidJar, runtimeJar} {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte("jar-v1"), 0644); err != nil {
			t.Fatalf("write jar: %v", err)
		}
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(androidJar, []byte("jar-v2"), 0644); err != nil {
		t.Fatalf("rewrite android.jar: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after android.jar edit: %v", err)
	}
	if edited == base {
		t.Fatalf("android.jar content edit did not change the fingerprint")
	}
	if err := os.WriteFile(runtimeJar, []byte("jar-v2"), 0644); err != nil {
		t.Fatalf("rewrite AndroidRuntime.jar: %v", err)
	}
	edited2, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after AndroidRuntime.jar edit: %v", err)
	}
	if edited2 == edited {
		t.Fatalf("AndroidRuntime.jar content edit did not change the fingerprint")
	}
}

// TestP2_A2_FingerprintCoversRuntimeJarsNewLayout is the new-layout
// twin of TestP2_A2_FingerprintCoversRuntimeJars: on a new-layout
// install the runtime trees live at platform/android-36 and runtime/,
// d8.jar at optimizers/r8/d8.jar and the Kotlin compiler at
// compilers/kotlin-compiler/. The old code hashed the OLD-layout
// names (android, appinventor, tools/d8.jar, kotlin-compiler), which
// resolve to nothing on a new-layout install, so swapping any of
// those jars left the fingerprint unchanged and the next build
// skipped as "up to date" on a stale .aix.
func TestP2_A2_FingerprintCoversRuntimeJarsNewLayout(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	// Kotlin on (S9): the compiler jar is a fingerprint input
	// only when Kotlin can run — the fixture enables it here so
	// the edit below must move the fingerprint.
	cfg.Kotlin.Enabled = true
	files := map[string]string{
		"platform/android-36/android.jar":                      "android-v1",
		"runtime/AndroidRuntime.jar":                           "runtime-v1",
		"optimizers/r8/d8.jar":                                 "d8-v1",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar": "kotlinc-v1",
	}
	for rel, content := range files {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	for rel, content := range files {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte(content+"-edited"), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", rel, err)
		}
		edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
		if err != nil {
			t.Fatalf("ComputeFingerprint after %s edit: %v", rel, err)
		}
		if edited == base {
			t.Fatalf("%s content edit did not change the fingerprint", rel)
		}
		base = edited
	}
}

func TestP2_A2_FingerprintCoversCachedArtifacts(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	// A cached remote artifact: last_sync.json names the coordinate,
	// the per-project deps box maps it to the jar file on disk.
	jarPath := filepath.Join(fs.Cwd, "cached", "gson-2.10.1.jar")
	if err := os.MkdirAll(filepath.Dir(jarPath), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(jarPath, []byte("gson-v1"), 0644); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	if err := os.MkdirAll(fs.DotAIXFYDir(), 0755); err != nil {
		t.Fatalf("mkdir .AIXFY: %v", err)
	}
	syncJSON := `{"dependencies":["com.google.code.gson:gson:2.10.1"],"shared_deps":[],"provided_dependencies":["com.example:prov:1.0.0"],"compile_time":[],"excludes":[],"kotlin_enabled":false,"kotlin_version":"2.4.21","resolver":"gradle","repositories":[]}` + "\n"
	if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "last_sync.json"), []byte(syncJSON), 0644); err != nil {
		t.Fatalf("write last_sync.json: %v", err)
	}
	depsJSON := `{"com.google.code.gson:gson:2.10.1":{"coordinate":"com.google.code.gson:gson:2.10.1","scope":"compile","artifactFile":` + strconv.Quote(jarPath) + `,"sourcesJar":"","dependencies":null,"packaging":"jar"}}` + "\n"
	if err := os.WriteFile(filepath.Join(fs.DotAIXFYDir(), "deps.json"), []byte(depsJSON), 0644); err != nil {
		t.Fatalf("write deps.json: %v", err)
	}
	// A provided dependency lives only in the shared cache box, not
	// in the per-project box.
	provJar := filepath.Join(fs.Cwd, "cached", "prov-1.0.0.jar")
	if err := os.WriteFile(provJar, []byte("prov-v1"), 0644); err != nil {
		t.Fatalf("write provided jar: %v", err)
	}
	cacheDir := filepath.Join(fs.Cwd, "lib", "cache")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	provJSON := `{"com.example:prov:1.0.0":{"coordinate":"com.example:prov:1.0.0","scope":"provided","artifactFile":` + strconv.Quote(provJar) + `,"sourcesJar":"","dependencies":null,"packaging":"jar"}}` + "\n"
	if err := os.WriteFile(filepath.Join(cacheDir, "ai2-provided-deps.json"), []byte(provJSON), 0644); err != nil {
		t.Fatalf("write provided box: %v", err)
	}

	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(jarPath, []byte("gson-v2"), 0644); err != nil {
		t.Fatalf("rewrite cached jar: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after cached jar edit: %v", err)
	}
	if edited == base {
		t.Fatalf("cached artifact content edit did not change the fingerprint")
	}
	if err := os.WriteFile(provJar, []byte("prov-v2"), 0644); err != nil {
		t.Fatalf("rewrite provided jar: %v", err)
	}
	edited2, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after provided jar edit: %v", err)
	}
	if edited2 == edited {
		t.Fatalf("provided cached artifact content edit did not change the fingerprint")
	}
}
