package resolver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Zero-download fresh setup (2026-12-14): an Offline resolver must
// serve the bundled closure and fail loudly on a gap, without a
// single remote request. The fixture remote 404s and counts hits
// (newBundledTestResolver), so any network attempt is visible.

func TestOfflineResolverServesBundledWithoutNetwork(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	ar, hits := newBundledTestResolver(t, bundled)
	ar.Offline = true

	resolved, err := ar.ResolveArtifact("com.example:lib:1.0", ScopeCompile, nil)
	if err != nil {
		t.Fatalf("ResolveArtifact(offline, bundled): %v", err)
	}
	if len(resolved) != 1 {
		t.Fatalf("expected one resolved artifact, got %v", resolved)
	}
	if _, err := ar.DownloadArtifact(resolved[0]); err != nil {
		t.Fatalf("DownloadArtifact(offline, bundled): %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("offline bundled resolution touched the network: %d remote requests", hits.Load())
	}
}

func TestOfflineResolverGapFailsWithoutNetwork(t *testing.T) {
	bundled := t.TempDir()
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "fake-jar-bytes", bundledTestPom("com.example", "lib", "1.0"))
	ar, hits := newBundledTestResolver(t, bundled)
	ar.Offline = true

	// A POM gap: another version is not in the bundle.
	if _, err := ar.ResolveArtifact("com.example:lib:2.0", ScopeCompile, nil); err == nil {
		t.Fatal("offline resolution of a non-bundled version must fail, not download")
	} else if !strings.Contains(err.Error(), "offline") {
		t.Fatalf("offline gap error must say remote repositories are disabled, got %v", err)
	}
	// An artifact-file gap: POM present, jar deleted.
	jarPath := filepath.Join(bundled, "com", "example", "lib", "1.0", "lib-1.0.jar")
	if err := os.Remove(jarPath); err != nil {
		t.Fatal(err)
	}
	if _, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"}); err == nil {
		t.Fatal("offline download of a missing bundled jar must fail, not download")
	} else if !strings.Contains(err.Error(), "offline") {
		t.Fatalf("offline jar-gap error must say remote repositories are disabled, got %v", err)
	}
	// Sources are optional: offline skips them silently and writes
	// no missing-sources marker for a check that never ran.
	if got, err := ar.DownloadSourcesJar(Artifact{Coordinate: "com.example:other:1.0", Packaging: "jar"}); err != nil || got != "" {
		t.Fatalf("offline sources jar = (%q, %v), want (\"\", nil)", got, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("offline gap handling touched the network: %d remote requests", hits.Load())
	}
}

func TestVerifyBundledClosure(t *testing.T) {
	bundled := t.TempDir()
	// lib depends on dep; both bundled: closure verifies.
	depPom := bundledTestPom("com.example", "dep", "1.0")
	libPom := `<project><modelVersion>4.0.0</modelVersion><groupId>com.example</groupId><artifactId>lib</artifactId><version>1.0</version><dependencies><dependency><groupId>com.example</groupId><artifactId>dep</artifactId><version>1.0</version></dependency></dependencies></project>`
	writeBundledArtifact(t, bundled, "com.example", "dep", "1.0", "dep-jar", depPom)
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", "lib-jar", libPom)
	ar, hits := newBundledTestResolver(t, bundled)
	if err := ar.VerifyBundledClosure([]string{"com.example:lib:1.0"}); err != nil {
		t.Fatalf("VerifyBundledClosure(complete bundle): %v", err)
	}
	// Remove the transitive jar: the closure is broken even though
	// every POM still resolves.
	if err := os.Remove(filepath.Join(bundled, "com", "example", "dep", "1.0", "dep-1.0.jar")); err != nil {
		t.Fatal(err)
	}
	if err := ar.VerifyBundledClosure([]string{"com.example:lib:1.0"}); err == nil {
		t.Fatal("VerifyBundledClosure must fail when a transitive bundled jar is missing")
	} else if !strings.Contains(err.Error(), "com.example:dep:1.0") {
		t.Fatalf("closure error must name the missing artifact, got %v", err)
	}
	// No bundled dir at all is a loud failure too.
	ar.SetBundledRepository("")
	if err := ar.VerifyBundledClosure([]string{"com.example:lib:1.0"}); err == nil {
		t.Fatal("VerifyBundledClosure with no bundled dir must fail")
	}
	if hits.Load() != 0 {
		t.Fatalf("closure verification touched the network: %d remote requests", hits.Load())
	}
}
