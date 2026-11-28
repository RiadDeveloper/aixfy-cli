package commands

// Audit repro tests (2026-11-21) for the aarrename batch:
// D7 — providedResDefs failure silently disables exclusion.
// D8 — two repackaged AARs with the same basename overwrite each other.
//
// Both tests FAIL on the unfixed code and PASS after the fix.

import (
	"archive/zip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// writeTestAar writes a minimal AAR zip with the given entries to path.
func writeTestAar(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create test AAR %s: %v", path, err)
	}
	zw := zip.NewWriter(f)
	for name, content := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create entry %s: %v", name, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("write entry %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close test AAR: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close test AAR file: %v", err)
	}
}

// testLibWithProvidedAar builds a FileService + LibService rooted at a
// temp dir whose lib/appinventor/ holds the given provided AAR files.
func testLibWithProvidedAar(t *testing.T, provided map[string]string) (*BuildCommand, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	appinventorDir := filepath.Join(dir, "lib", "appinventor")
	if err := os.MkdirAll(appinventorDir, 0755); err != nil {
		t.Fatalf("mkdir appinventor dir: %v", err)
	}
	for name, content := range provided {
		if err := os.WriteFile(filepath.Join(appinventorDir, name), []byte(content), 0644); err != nil {
			t.Fatalf("write provided file %s: %v", name, err)
		}
	}
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	lib, err := services.NewLibService(fs, services.NewLogger())
	if err != nil {
		t.Fatalf("NewLibService: %v", err)
	}
	bc := &BuildCommand{fs: fs, lib: lib, lgr: services.NewLogger()}
	return bc, &config.Config{}
}

// TestAuditProvidedResDefsFailure (D7): a provided AAR whose resource
// definitions cannot be collected must FAIL the build (or warn loudly)
// — silently skipping it renames resources the provided AARs define,
// splitting one shared resource into two.
func TestAuditProvidedResDefsFailure(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "broken.aar")
	writeTestAar(t, broken, map[string]string{
		"AndroidManifest.xml": `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.broken" />`,
		// Malformed values XML: collectResDefs must error on this.
		"res/values/values.xml": `<resources><string name="a">oops</resources>`,
	})
	data, err := os.ReadFile(broken)
	if err != nil {
		t.Fatalf("read broken AAR: %v", err)
	}
	bc, cfg := testLibWithProvidedAar(t, map[string]string{"broken.aar": string(data)})
	if _, err := bc.providedResDefs(cfg); err == nil {
		t.Fatalf("providedResDefs silently ignored the uncollectable provided AAR broken.aar — expected a loud error")
	} else {
		t.Logf("providedResDefs failed loudly as required: %v", err)
	}
}

// TestAuditProvidedResDefsUnzipFailure (D7): a provided AAR that cannot
// even be unzipped must fail loudly too, not be skipped silently.
func TestAuditProvidedResDefsUnzipFailure(t *testing.T) {
	bc, cfg := testLibWithProvidedAar(t, map[string]string{"garbage.aar": "this is not a zip file at all"})
	if _, err := bc.providedResDefs(cfg); err == nil {
		t.Fatalf("providedResDefs silently ignored the unreadable provided AAR garbage.aar — expected a loud error")
	} else {
		t.Logf("providedResDefs failed loudly as required: %v", err)
	}
}

// TestAuditRepackageSameBasename (D8): two different coordinates with
// the same AAR file name must get different repacked names, or the
// second repack overwrites the first one's output file.
func TestAuditRepackageSameBasename(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	// components.json so extensionPackageDot() resolves.
	rawDir := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		t.Fatalf("mkdir raw dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "components.json"), []byte(`[{"type": "com.example.deps.deptest.DepTest"}]`), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	// Two extracted AARs, same file name, different groups/packages.
	artA := resolver.Artifact{Coordinate: "com.example.a:foo:1.0", ArtifactFile: filepath.Join(dir, "a", "foo-1.0.aar"), Packaging: "aar"}
	artB := resolver.Artifact{Coordinate: "com.example.b:foo:1.0", ArtifactFile: filepath.Join(dir, "b", "foo-1.0.aar"), Packaging: "aar"}
	for _, art := range []resolver.Artifact{artA, artB} {
		extracted := filepath.Join(filepath.Dir(art.ArtifactFile), "foo-1.0")
		if err := os.MkdirAll(extracted, 0755); err != nil {
			t.Fatalf("mkdir extracted dir: %v", err)
		}
		pkg := "com.example.a"
		if art.Coordinate == artB.Coordinate {
			pkg = "com.example.b"
		}
		manifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="` + pkg + `" />`
		if err := os.WriteFile(filepath.Join(extracted, "AndroidManifest.xml"), []byte(manifest), 0644); err != nil {
			t.Fatalf("write manifest: %v", err)
		}
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAarArts: []resolver.Artifact{artA, artB}}
	cfg := &config.Config{RepackageAars: []string{"com.example.a:foo", "com.example.b:foo"}}
	plans, err := bc.planRepackage(cfg)
	if err != nil {
		t.Fatalf("planRepackage: %v", err)
	}
	if len(plans) != 2 {
		t.Fatalf("expected 2 plans, got %d", len(plans))
	}
	if plans[0].repackedName == plans[1].repackedName {
		t.Fatalf("both plans got the same repacked name %q — the second repack would overwrite the first", plans[0].repackedName)
	}
	t.Logf("repacked names differ: %q vs %q", plans[0].repackedName, plans[1].repackedName)
	// The disambiguator must not change the single-AAR case.
	if !strings.HasSuffix(plans[0].repackedName, "foo-1.0.aar") || !strings.HasSuffix(plans[1].repackedName, "foo-1.0.aar") {
		t.Fatalf("repacked names lost the original file name: %q, %q", plans[0].repackedName, plans[1].repackedName)
	}
}

// TestAuditProvidedResDefsSameBasename (B-P2-26): two provided AARs
// with the same file basename — one from the runtime dir, one from
// the cached provided-deps box — must both have their resource
// definitions collected, and a styleable declared by both must keep
// the UNION of their attrs. The old code extracted both into
// provided-aars/<stem>, so the second AAR's defs were never
// collected, and its styleable attrs overwrote the first's.
func TestAuditProvidedResDefsSameBasename(t *testing.T) {
	// AAR A lives in the runtime dir (Coordinate = file name).
	aarA := filepath.Join(t.TempDir(), "foo-1.0.aar")
	writeTestAar(t, aarA, map[string]string{
		"AndroidManifest.xml":   `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.a" />`,
		"res/values/values.xml": `<resources><string name="from_a">a</string><declare-styleable name="Shared"><attr name="attr_a"/></declare-styleable></resources>`,
	})
	dataA, err := os.ReadFile(aarA)
	if err != nil {
		t.Fatalf("read AAR A: %v", err)
	}
	bc, cfg := testLibWithProvidedAar(t, map[string]string{"foo-1.0.aar": string(dataA)})
	// AAR B has the same file basename but a different coordinate,
	// arriving through the cached provided-deps box.
	aarB := filepath.Join(t.TempDir(), "foo-1.0.aar")
	writeTestAar(t, aarB, map[string]string{
		"AndroidManifest.xml":   `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.b" />`,
		"res/values/values.xml": `<resources><string name="from_b">b</string><declare-styleable name="Shared"><attr name="attr_b"/></declare-styleable></resources>`,
	})
	if err := bc.lib.Ai2ProvidedDepsBox.Put("com.example.b:foo:1.0", resolver.Artifact{
		Coordinate:   "com.example.b:foo:1.0",
		ArtifactFile: aarB,
		Packaging:    "aar",
	}); err != nil {
		t.Fatalf("seed provided-deps box: %v", err)
	}
	defs, err := bc.providedResDefs(cfg)
	if err != nil {
		t.Fatalf("providedResDefs: %v", err)
	}
	if !defs.defined[resDef{typ: "string", name: "from_a"}] {
		t.Fatalf("providedResDefs lost AAR A's definition (string, from_a)")
	}
	if !defs.defined[resDef{typ: "string", name: "from_b"}] {
		t.Fatalf("providedResDefs lost AAR B's definition (string, from_b) — same-basename AARs share one extraction dir")
	}
	shared := defs.styleables["Shared"]
	if !slices.Contains(shared, "attr_a") || !slices.Contains(shared, "attr_b") {
		t.Fatalf("styleable Shared attrs = %v, want the union [attr_a attr_b]", shared)
	}
}

// TestAuditRepackageSingleBasename (D8): with no collision, the
// repacked name stays the plain <ext>.repacked.<file>.aar — the
// disambiguator must not rename every repack and break existing
// layouts / reproducible builds.
func TestAuditRepackageSingleBasename(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	rawDir := filepath.Join(dir, ".AIXFY", "build", "raw")
	if err := os.MkdirAll(rawDir, 0755); err != nil {
		t.Fatalf("mkdir raw dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "components.json"), []byte(`[{"type": "com.example.deps.deptest.DepTest"}]`), 0644); err != nil {
		t.Fatalf("write components.json: %v", err)
	}
	art := resolver.Artifact{Coordinate: "com.example.a:foo:1.0", ArtifactFile: filepath.Join(dir, "a", "foo-1.0.aar"), Packaging: "aar"}
	extracted := filepath.Join(filepath.Dir(art.ArtifactFile), "foo-1.0")
	if err := os.MkdirAll(extracted, 0755); err != nil {
		t.Fatalf("mkdir extracted dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extracted, "AndroidManifest.xml"), []byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.a" />`), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	bc := &BuildCommand{fs: fs, lgr: services.NewLogger(), shippedAarArts: []resolver.Artifact{art}}
	cfg := &config.Config{RepackageAars: []string{"com.example.a:foo"}}
	plans, err := bc.planRepackage(cfg)
	if err != nil {
		t.Fatalf("planRepackage: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected 1 plan, got %d", len(plans))
	}
	want := "com.example.deps.deptest.repacked.foo-1.0.aar"
	if plans[0].repackedName != want {
		t.Fatalf("single-AAR repacked name changed: got %q, want %q", plans[0].repackedName, want)
	}
}

// FIMP-10: package='...' (single quotes) is legal XML and must read
// like package="...". The old regex only matched double quotes, so a
// valid single-quoted manifest failed loudly with "has no package
// attribute".
func TestAarManifestPackageSingleQuotes(t *testing.T) {
	cases := []struct {
		name     string
		manifest string
		want     string
		wantErr  string
	}{
		{
			"double quotes",
			`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="com.example.a" />`,
			"com.example.a", "",
		},
		{
			"single quotes",
			`<manifest xmlns:android='http://schemas.android.com/apk/res/android' package='com.example.a' />`,
			"com.example.a", "",
		},
		{
			"single quotes, package first",
			`<manifest package='com.example.b' xmlns:android="http://schemas.android.com/apk/res/android" />`,
			"com.example.b", "",
		},
		{
			"no package attribute",
			`<manifest xmlns:android="http://schemas.android.com/apk/res/android" />`,
			"", "has no package attribute",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "AndroidManifest.xml"), []byte(c.manifest), 0644); err != nil {
				t.Fatal(err)
			}
			got, err := aarManifestPackage(dir)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("aarManifestPackage = %q, err %v; want error containing %q", got, err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("aarManifestPackage: %v", err)
			}
			if got != c.want {
				t.Fatalf("aarManifestPackage = %q, want %q", got, c.want)
			}
		})
	}
}
