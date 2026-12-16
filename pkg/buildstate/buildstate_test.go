package buildstate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

func fingerprintTestFS(t *testing.T) (*services.FileService, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	// Hermetic: NewFileService falls back to ambient AIXFY_HOME when
	// neither the exe dir nor the cwd holds a tool tree, so a set
	// AIXFY_HOME would make the fingerprint read the REAL shared
	// cache box instead of the fixture's, and tests asserting on
	// fixture-only state would fail on the machine's environment.
	t.Setenv("AIXFY_HOME", dir)
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	cfg := &config.Config{Version: "1.0", MinSDK: 7}
	if err := os.MkdirAll(fs.SrcDir(), 0755); err != nil {
		t.Fatalf("mkdir src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(fs.SrcDir(), "Foo.java"), []byte("class Foo {}"), 0644); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := os.WriteFile(fs.ConfigFile(), []byte("version: '1.0'\n"), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return fs, cfg
}

// TestFingerprintCoversLicenseAndEpoch: editing the license file or
// changing SOURCE_DATE_EPOCH must change the fingerprint.
func TestFingerprintCoversLicenseAndEpoch(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	cfg.License = "LICENSE.txt"
	licPath := filepath.Join(fs.Cwd, "LICENSE.txt")
	if err := os.WriteFile(licPath, []byte("license v1"), 0644); err != nil {
		t.Fatalf("write license: %v", err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(licPath, []byte("license v2"), 0644); err != nil {
		t.Fatalf("rewrite license: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after license edit: %v", err)
	}
	if edited == base {
		t.Fatalf("license edit did not change the fingerprint")
	}
	t.Setenv("SOURCE_DATE_EPOCH", "1234567890")
	withEpoch, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint with SOURCE_DATE_EPOCH: %v", err)
	}
	if withEpoch == edited {
		t.Fatalf("SOURCE_DATE_EPOCH did not change the fingerprint")
	}
}

// TestFingerprintCacheReusesHashes: the per-file content-hash
// cache (speed round) must return the same fingerprint as hashing
// from scratch, and a changed source file must still change the
// fingerprint — the cache is keyed by size+mtime, so a normal edit
// (new mtime) re-hashes. The cache file itself must exist after a
// compute — at the SHARED location (S8), not under .AIXFY — and
// must survive `aixfy clean` (removing .AIXFY) so the next build
// still reuses the hashes.
func TestFingerprintCacheReusesHashes(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	cachePath := filepath.Join(SharedCacheDir(fs), "fingerprint-cache.json")
	if st, err := os.Stat(cachePath); err != nil || st.Size() == 0 {
		t.Fatalf("shared fingerprint cache file missing or empty after compute: %v", err)
	}
	// The old per-project location must NOT be written anymore.
	if _, err := os.Stat(filepath.Join(fs.BuildDir(), "fingerprint-cache.json")); err == nil {
		t.Fatal("fingerprint cache was written to the legacy per-project path instead of the shared one")
	}
	again, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint again: %v", err)
	}
	if again != base {
		t.Fatal("second fingerprint differs from the first with no changes — the cache corrupted the value")
	}
	// `aixfy clean` wipes .AIXFY: the shared cache must survive it.
	if err := os.RemoveAll(fs.DotAIXFYDir()); err != nil {
		t.Fatalf("remove .AIXFY: %v", err)
	}
	afterClean, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after clean: %v", err)
	}
	if afterClean != base {
		t.Fatal("fingerprint changed after `aixfy clean` with no input changes — the shared cache did not survive")
	}
	if st, err := os.Stat(cachePath); err != nil || st.Size() == 0 {
		t.Fatalf("shared fingerprint cache file missing or empty after clean + recompute: %v", err)
	}
	srcPath := filepath.Join(fs.SrcDir(), "Foo.java")
	if err := os.WriteFile(srcPath, []byte("class Foo { int x; }"), 0644); err != nil {
		t.Fatalf("rewrite source: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after source edit: %v", err)
	}
	if edited == base {
		t.Fatal("source edit did not change the fingerprint — the cache served a stale hash")
	}
	if err := os.WriteFile(srcPath, []byte("class Foo {}"), 0644); err != nil {
		t.Fatalf("restore source: %v", err)
	}
	restored, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after restore: %v", err)
	}
	if restored != base {
		t.Fatal("restoring the source did not restore the fingerprint")
	}
}

// TestFingerprintCoversXmls: editing an `xmls:` file's contents
// (without touching aixfy.yml) must change the fingerprint, or the
// incremental build would keep reporting the old .aix as up to date.
func TestFingerprintCoversXmls(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	cfg.Xmls = []string{"xml/my_layout.xml"}
	xmlPath := filepath.Join(fs.Cwd, "xml", "my_layout.xml")
	if err := os.MkdirAll(filepath.Dir(xmlPath), 0755); err != nil {
		t.Fatalf("mkdir xml: %v", err)
	}
	if err := os.WriteFile(xmlPath, []byte("<root><a/></root>"), 0644); err != nil {
		t.Fatalf("write xml: %v", err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(xmlPath, []byte("<root><a/><b/></root>"), 0644); err != nil {
		t.Fatalf("rewrite xml: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after xml edit: %v", err)
	}
	if edited == base {
		t.Fatalf("xml content edit did not change the fingerprint")
	}
}

// TestFingerprintCoversResAndAppAssets: editing a `res/` file or
// an `app_assets` file's contents (without touching aixfy.yml)
// must change the fingerprint, or the incremental build would keep
// reporting the old .aix as up to date.
func TestFingerprintCoversResAndAppAssets(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	resPath := filepath.Join(fs.Cwd, "res", "layout", "main.xml")
	if err := os.MkdirAll(filepath.Dir(resPath), 0755); err != nil {
		t.Fatalf("mkdir res: %v", err)
	}
	if err := os.WriteFile(resPath, []byte("<root><a/></root>"), 0644); err != nil {
		t.Fatalf("write res xml: %v", err)
	}
	cfg.AppAssets = []string{"app_assets/logo.png"}
	assetPath := filepath.Join(fs.Cwd, "app_assets", "logo.png")
	if err := os.MkdirAll(filepath.Dir(assetPath), 0755); err != nil {
		t.Fatalf("mkdir app_assets: %v", err)
	}
	if err := os.WriteFile(assetPath, []byte("PNG-v1"), 0644); err != nil {
		t.Fatalf("write app asset: %v", err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(resPath, []byte("<root><a/><b/></root>"), 0644); err != nil {
		t.Fatalf("rewrite res xml: %v", err)
	}
	editedRes, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after res edit: %v", err)
	}
	if editedRes == base {
		t.Fatalf("res/ content edit did not change the fingerprint")
	}
	if err := os.WriteFile(assetPath, []byte("PNG-v2"), 0644); err != nil {
		t.Fatalf("rewrite app asset: %v", err)
	}
	editedAsset, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after app asset edit: %v", err)
	}
	if editedAsset == editedRes {
		t.Fatalf("app_assets content edit did not change the fingerprint")
	}
}

// TestVerifyLastBuildAix: a recorded .aix that was replaced or
// truncated must fail verification, so the build runs again.
func TestVerifyLastBuildAix(t *testing.T) {
	dir := t.TempDir()
	aix := filepath.Join(dir, "out.aix")
	if err := os.WriteFile(aix, []byte("good-aix-bytes"), 0644); err != nil {
		t.Fatalf("write aix: %v", err)
	}
	size, sha, err := HashFile(aix)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	st := &LastBuild{Fingerprint: "fp", AixFile: aix, AixSize: size, AixSHA256: sha}
	if ok, why := VerifyLastBuildAix(st); !ok {
		t.Fatalf("untouched .aix failed verification: %s", why)
	}
	// Truncated in place: same path, different size/hash.
	if err := os.WriteFile(aix, []byte("x"), 0644); err != nil {
		t.Fatalf("truncate aix: %v", err)
	}
	if ok, _ := VerifyLastBuildAix(st); ok {
		t.Fatalf("truncated .aix passed verification")
	}
	// Deleted: fails too.
	if err := os.Remove(aix); err != nil {
		t.Fatalf("remove aix: %v", err)
	}
	if ok, _ := VerifyLastBuildAix(st); ok {
		t.Fatalf("deleted .aix passed verification")
	}
	// A record without size/hash cannot prove the file is this
	// build's output — it would verify ANY file at the path — so
	// it must fail verification and force a rebuild (P2-18).
	if err := os.WriteFile(aix, []byte("whatever"), 0644); err != nil {
		t.Fatalf("rewrite aix: %v", err)
	}
	legacy := &LastBuild{Fingerprint: "fp", AixFile: aix}
	if ok, _ := VerifyLastBuildAix(legacy); ok {
		t.Fatalf("record with no size/hash passed verification")
	}
	// One field present is enough to check against: a size-only
	// record still catches a replaced file of a different size
	// (the file on disk is 8 bytes; the record says 9).
	sizeOnly := &LastBuild{Fingerprint: "fp", AixFile: aix, AixSize: 9}
	if ok, _ := VerifyLastBuildAix(sizeOnly); ok {
		t.Fatalf("size-only record passed verification for a file of a different size")
	}
}

// TestVerifyLastBuildAixForProject (A8R8-03): a record whose .aix
// lives outside the project must fail verification even when the
// file on disk still matches the recorded size and hash — it is
// another project's output. This is the copied-project case:
// cp -r copies last-build.json with it, still pointing at the
// original project's out/, and the fingerprint matches (identical
// inputs), so without the project-boundary check the copy's first
// build would "succeed" without compiling anything.
func TestVerifyLastBuildAixForProject(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	other := filepath.Join(root, "proj2")
	for _, d := range []string{filepath.Join(proj, "out"), filepath.Join(other, "out")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	own := filepath.Join(proj, "out", "x.aix")
	if err := os.WriteFile(own, []byte("own-aix-bytes"), 0644); err != nil {
		t.Fatalf("write own aix: %v", err)
	}
	size, sha, err := HashFile(own)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	// The project's own .aix verifies.
	if ok, why := VerifyLastBuildAixForProject(&LastBuild{Fingerprint: "fp", AixFile: own, AixSize: size, AixSHA256: sha}, proj); !ok {
		t.Fatalf("own .aix failed project verification: %s", why)
	}
	// Another project's .aix — byte-identical size and hash and
	// all — does not: the record is foreign to this project.
	foreign := filepath.Join(other, "out", "x.aix")
	if err := os.WriteFile(foreign, []byte("own-aix-bytes"), 0644); err != nil {
		t.Fatalf("write foreign aix: %v", err)
	}
	if ok, why := VerifyLastBuildAixForProject(&LastBuild{Fingerprint: "fp", AixFile: foreign, AixSize: size, AixSHA256: sha}, proj); ok {
		t.Fatalf("foreign .aix passed project verification")
	} else if !strings.Contains(why, "outside this project") {
		t.Fatalf("foreign .aix rejected for the wrong reason: %s", why)
	}
	// The sibling-prefix trap: "/proj2/..." starts with "/proj"
	// as a string, but it is not under "/proj".
	if AixFileInProject(&LastBuild{AixFile: foreign}, proj) {
		t.Fatalf("sibling dir %q counted as inside project %q", other, proj)
	}
	// A relative recorded path reads as relative to the project.
	if !AixFileInProject(&LastBuild{AixFile: filepath.Join("out", "x.aix")}, proj) {
		t.Fatalf("project-relative recorded path counted as outside the project")
	}
	if AixFileInProject(&LastBuild{AixFile: filepath.Join("..", "proj2", "out", "x.aix")}, proj) {
		t.Fatalf("escaping relative recorded path counted as inside the project")
	}
	if AixFileInProject(nil, proj) || AixFileInProject(&LastBuild{}, proj) || AixFileInProject(&LastBuild{AixFile: own}, "") {
		t.Fatalf("nil/empty record or project must never count as in-project")
	}
}

// TestLastBuildRoundTripsEmptyFingerprint (A8R8-02): a build whose
// fingerprint failed still records its auto_version floors and
// .aix identity, with an empty fingerprint — and that empty
// fingerprint must never equal a computed one, so the incremental
// skip stays disabled while the floor advances.
func TestLastBuildRoundTripsEmptyFingerprint(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	fp, err := ComputeFingerprint(fs, cfg, FingerprintOptions{})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if fp == "" {
		t.Fatalf("computed fingerprint must not be empty")
	}
	aix := filepath.Join(fs.Cwd, "out", "x.aix")
	if err := os.MkdirAll(filepath.Dir(aix), 0755); err != nil {
		t.Fatalf("mkdir out: %v", err)
	}
	if err := os.WriteFile(aix, []byte("aix-bytes"), 0644); err != nil {
		t.Fatalf("write aix: %v", err)
	}
	size, sha, err := HashFile(aix)
	if err != nil {
		t.Fatalf("HashFile: %v", err)
	}
	want := LastBuild{
		Version: "1.0", Fingerprint: "", AixFile: aix,
		AixSize: size, AixSHA256: sha,
		ComponentVersion:  "2",
		ComponentVersions: map[string]string{"com.example.Foo": "2"},
	}
	if err := WriteLastBuild(fs, want); err != nil {
		t.Fatalf("write last build: %v", err)
	}
	st, err := ReadLastBuild(fs)
	if err != nil {
		t.Fatalf("read last build: %v", err)
	}
	if st.Fingerprint != "" {
		t.Fatalf("empty fingerprint must round-trip as empty, got %q", st.Fingerprint)
	}
	if st.Fingerprint == fp {
		t.Fatalf("empty fingerprint must never equal a computed one")
	}
	if st.ComponentVersion != "2" || len(st.ComponentVersions) != 1 || st.ComponentVersions["com.example.Foo"] != "2" {
		t.Fatalf("auto_version floors must round-trip with an empty fingerprint, got %+v", st)
	}
	if st.AixSize != size || st.AixSHA256 != sha {
		t.Fatalf(".aix size/hash must round-trip with an empty fingerprint, got %+v", st)
	}
}

// TestHashDirFailsOnUnreadable: an unreadable file must fail the
// fingerprint loudly instead of being silently skipped.
func TestHashDirFailsOnUnreadable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a"), 0644); err != nil {
		t.Fatalf("write a: %v", err)
	}
	// A dangling symlink: WalkDir lists it, ReadFile fails.
	if err := os.Symlink(filepath.Join(dir, "missing-target"), filepath.Join(dir, "broken.txt")); err != nil {
		t.Skip("cannot create symlinks here: " + err.Error())
	}
	h := discardWriter{}
	if err := hashDir(h, dir); err == nil {
		t.Fatalf("hashDir silently skipped an unreadable file")
	}
	// A missing directory is still fine.
	if err := hashDir(h, filepath.Join(dir, "no-such-dir")); err != nil {
		t.Fatalf("hashDir on a missing dir: %v", err)
	}
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// TestFingerprintCoversCpp: editing a C/C++ source (without
// touching aixfy.yml) must change the fingerprint, or the
// incremental build would keep reporting the old .aix as up to
// date while the compiled .so is stale.
func TestFingerprintCoversCpp(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	cppPath := filepath.Join(fs.Cwd, "cpp", "native.cpp")
	if err := os.MkdirAll(filepath.Dir(cppPath), 0755); err != nil {
		t.Fatalf("mkdir cpp: %v", err)
	}
	if err := os.WriteFile(cppPath, []byte("int f() { return 1; }"), 0644); err != nil {
		t.Fatalf("write cpp: %v", err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(cppPath, []byte("int f() { return 2; }"), 0644); err != nil {
		t.Fatalf("rewrite cpp: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after cpp edit: %v", err)
	}
	if edited == base {
		t.Fatalf("cpp content edit did not change the fingerprint")
	}
}

// TestFingerprintCoversToolJars: swapping any output-changing tool
// jar under the install must change the fingerprint, or the
// incremental build would keep reporting the old .aix as up to
// date while the new tool's output differs. The jars are faked
// under the project dir, which the compilers/ + optimizers/ dirs
// mark as a tool tree, so ResolveFilePath finds them there.
// The fixture enables the gated tools (S9): desugar on (min_sdk 7
// < 24, so rt.jar + the desugarer jar are hashed), Xtend on, and
// ProGuard on (`proguard: true`, so its jar dir is hashed —
// gated 2026-12-17 like the other shrinker/language jars), so
// every jar in the map is actually a fingerprint input here —
// the skip side of the gates is covered by
// TestFingerprintSkipsUnusedToolJars.
func TestFingerprintCoversToolJars(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	cfg.Desugar = true
	cfg.Xtend = true
	proguardOn := true
	cfg.Proguard = &proguardOn
	toolJars := map[string]string{
		"tools/asm-9.11.1.jar": "asm-v1",
		"tools/jetifier.jar":   "jetifier-v1",
		"tools/rt.jar":         "rt-v1",
		"compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar": "xtend-v1",
		"optimizers/proguard/proguard-7.10.0.jar":                  "proguard-v1",
		"compilers/kotlinc/2.4.21/lib/kotlin-compiler.jar":         "kotlinc-v1",
	}
	for rel, content := range toolJars {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	for rel, content := range toolJars {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte(content+"-edited"), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", rel, err)
		}
		edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
		if err != nil {
			t.Fatalf("ComputeFingerprint after editing %s: %v", rel, err)
		}
		if edited == base {
			t.Fatalf("editing tool jar %s did not change the fingerprint", rel)
		}
		// Restore, so each case is measured against the same base.
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("restore %s: %v", rel, err)
		}
	}
}

// TestFingerprintSkipsUnusedToolJars (S9): a tool jar its tool
// never runs must NOT invalidate the fingerprint — a rebuilt
// Gradle launcher, rt.jar, Kotlin compiler or Xtend compiler jar
// changes nothing for a Java-only, desugar-off, --maven project,
// so editing one must leave the fingerprint untouched, while
// editing a jar that always runs (the processor) still moves it.
func TestFingerprintSkipsUnusedToolJars(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	cfg.Resolver = "maven"
	gatedJars := map[string]string{
		filepath.Join("tools", services.GradleLauncherJar): "gradle-v1",
		"tools/rt.jar": "rt-v1",
		"compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar":     "kotlinc-v1",
		"compilers/xtend-compiler/aixfy-xtend-compiler-2.38.0.jar": "xtend-v1",
	}
	alwaysJar := filepath.Join("tools", "aixfy-processor.jar")
	all := map[string]string{alwaysJar: "processor-v1"}
	for rel, content := range gatedJars {
		all[rel] = content
	}
	for rel, content := range all {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	for rel, content := range gatedJars {
		p := filepath.Join(fs.Cwd, filepath.FromSlash(rel))
		if err := os.WriteFile(p, []byte(content+"-edited"), 0644); err != nil {
			t.Fatalf("rewrite %s: %v", rel, err)
		}
		edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
		if err != nil {
			t.Fatalf("ComputeFingerprint after editing %s: %v", rel, err)
		}
		if edited != base {
			t.Fatalf("editing unused tool jar %s changed the fingerprint", rel)
		}
		if err := os.WriteFile(p, []byte(content), 0644); err != nil {
			t.Fatalf("restore %s: %v", rel, err)
		}
	}
	p := filepath.Join(fs.Cwd, alwaysJar)
	if err := os.WriteFile(p, []byte("processor-v2"), 0644); err != nil {
		t.Fatalf("rewrite processor jar: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after editing processor jar: %v", err)
	}
	if edited == base {
		t.Fatalf("editing the processor jar did not change the fingerprint")
	}
}

// TestFingerprintSkipsUnusedToolJarsKotlinSource (S9): the Kotlin
// compiler jar IS a fingerprint input for a project with .kt
// sources even when no `kotlin:` key enables it — compile()
// compiles .kt files whenever they exist (R2-B4).
func TestFingerprintSkipsUnusedToolJarsKotlinSource(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	ktPath := filepath.Join(fs.SrcDir(), "Bar.kt")
	if err := os.WriteFile(ktPath, []byte("class Bar"), 0644); err != nil {
		t.Fatalf("write Bar.kt: %v", err)
	}
	jarRel := "compilers/kotlin-compiler/kotlin-compiler-2.4.21.jar"
	p := filepath.Join(fs.Cwd, filepath.FromSlash(jarRel))
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte("kotlinc-v1"), 0644); err != nil {
		t.Fatalf("write jar: %v", err)
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	if err := os.WriteFile(p, []byte("kotlinc-v2"), 0644); err != nil {
		t.Fatalf("rewrite jar: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after edit: %v", err)
	}
	if edited == base {
		t.Fatalf("editing the Kotlin compiler jar did not change the fingerprint for a project with .kt sources")
	}
}

// (tools/deannotate/Deannotate.class) and the build-libs (dev-tools)
// box — a rebuilt class or a re-downloaded Xtend fallback engine jar
// used to leave the fingerprint untouched, so an incremental build
// skipped on the previous good .aix.
func TestFingerprintCoversDeannotateAndBuildLibs(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)

	// A tool-tree marker: ResolveFilePath only looks under roots
	// that actually hold a tool tree, and a bare tools/ dir alone
	// is not one — same shape as TestFingerprintCoversToolJars,
	// whose compilers//optimizers/ fixtures mark the tree.
	if err := os.MkdirAll(filepath.Join(fs.Cwd, "compilers"), 0755); err != nil {
		t.Fatalf("mkdir compilers marker: %v", err)
	}

	classPath := filepath.Join(fs.Cwd, "tools", "deannotate", "Deannotate.class")
	if err := os.MkdirAll(filepath.Dir(classPath), 0755); err != nil {
		t.Fatalf("mkdir deannotate: %v", err)
	}
	if err := os.WriteFile(classPath, []byte("deannotate-v1"), 0644); err != nil {
		t.Fatalf("write Deannotate.class: %v", err)
	}

	// The engine jar lives outside the project dir, so nothing but
	// the build-libs box entry can see it.
	engineJar := filepath.Join(t.TempDir(), "engine.jar")
	if err := os.WriteFile(engineJar, []byte("engine-v1"), 0644); err != nil {
		t.Fatalf("write engine jar: %v", err)
	}
	boxDir := SharedCacheDir(fs)
	if err := os.MkdirAll(boxDir, 0755); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	box := map[string]map[string]string{
		"org.eclipse.xtend:org.eclipse.xtend.core:2.38.0": {"artifactFile": engineJar},
	}
	boxBytes, err := json.Marshal(box)
	if err != nil {
		t.Fatalf("marshal box: %v", err)
	}
	if err := os.WriteFile(filepath.Join(boxDir, "build-libs.json"), boxBytes, 0644); err != nil {
		t.Fatalf("write build-libs box: %v", err)
	}

	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}

	if err := os.WriteFile(classPath, []byte("deannotate-v2"), 0644); err != nil {
		t.Fatalf("rewrite Deannotate.class: %v", err)
	}
	edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after editing Deannotate.class: %v", err)
	}
	if edited == base {
		t.Fatalf("editing Deannotate.class did not change the fingerprint")
	}
	if err := os.WriteFile(classPath, []byte("deannotate-v1"), 0644); err != nil {
		t.Fatalf("restore Deannotate.class: %v", err)
	}

	if err := os.WriteFile(engineJar, []byte("engine-v2"), 0644); err != nil {
		t.Fatalf("rewrite engine jar: %v", err)
	}
	edited, err = ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint after editing build-libs jar: %v", err)
	}
	if edited == base {
		t.Fatalf("editing a build-libs box jar did not change the fingerprint")
	}
}

// A2-L1: the fingerprint must cover every precompiled tool class
// file, not just the main class per tool — editing ONLY an inner
// class (e.g. StripDebug$1, whose visitor holds the real logic,
// while StripDebug.class itself stays byte-identical) must change
// the fingerprint, or the next build skips as "up to date" and
// ships the previous .aix with the old tool behaviour once.
func TestFingerprintCoversToolInnerClasses(t *testing.T) {
	fs, cfg := fingerprintTestFS(t)
	if err := os.MkdirAll(filepath.Join(fs.Cwd, "compilers"), 0755); err != nil {
		t.Fatalf("mkdir compilers marker: %v", err)
	}
	// All ten class files the signed tools manifest lists.
	toolClasses := map[string][]string{
		"deannotate":        {"Deannotate.class", "Deannotate$1.class", "Deannotate$1$1.class", "Deannotate$1$2.class"},
		"strip-debug":       {"StripDebug.class", "StripDebug$1.class", "StripDebug$2.class"},
		"obfuscate-strings": {"ObfuscateStrings.class", "ObfuscateStrings$ObfuscatingVisitor.class", "ObfuscateStrings$ObfuscatingVisitor$1.class"},
	}
	for dir, names := range toolClasses {
		for _, name := range names {
			p := filepath.Join(fs.Cwd, "tools", dir, name)
			if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
				t.Fatalf("mkdir %s: %v", dir, err)
			}
			if err := os.WriteFile(p, []byte(name+"-v1"), 0644); err != nil {
				t.Fatalf("write %s/%s: %v", dir, name, err)
			}
		}
	}
	base, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
	if err != nil {
		t.Fatalf("ComputeFingerprint: %v", err)
	}
	// Edit ONLY one inner class per tool, leaving every main
	// class byte-identical: each edit alone must move the
	// fingerprint.
	innerEdits := map[string]string{
		"deannotate":        "Deannotate$1.class",
		"strip-debug":       "StripDebug$1.class",
		"obfuscate-strings": "ObfuscateStrings$ObfuscatingVisitor.class",
	}
	for dir, name := range innerEdits {
		p := filepath.Join(fs.Cwd, "tools", dir, name)
		if err := os.WriteFile(p, []byte(name+"-v2"), 0644); err != nil {
			t.Fatalf("rewrite %s/%s: %v", dir, name, err)
		}
		edited, err := ComputeFingerprint(fs, cfg, FingerprintOptions{MinSdk: 7})
		if err != nil {
			t.Fatalf("ComputeFingerprint after editing %s/%s: %v", dir, name, err)
		}
		if edited == base {
			t.Fatalf("editing inner class %s/%s did not change the fingerprint", dir, name)
		}
		if err := os.WriteFile(p, []byte(name+"-v1"), 0644); err != nil {
			t.Fatalf("restore %s/%s: %v", dir, name, err)
		}
	}
}
