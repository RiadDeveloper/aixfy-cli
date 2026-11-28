package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aixfy/pkg/resolver"
)

// FIMP-16: R8Jar's CacheBox fallback returned a manifest-unverified
// jar with no warning, unlike every sibling accessor. It now warns
// via warnJarOutsideManifest.
func TestFIMP16_R8JarBoxFallbackWarns(t *testing.T) {
	jarPath := filepath.Join(t.TempDir(), "d8-9.5.33.jar")
	if err := os.WriteFile(jarPath, []byte("fake-d8"), 0644); err != nil {
		t.Fatal(err)
	}
	ls := testFindCachedLib(t, map[string]resolver.Artifact{
		R8Coord: {Coordinate: R8Coord, ArtifactFile: jarPath, Packaging: "jar"},
	})
	// warnJarOutsideManifest fires once per process per key; reset
	// it so this test observes the warning regardless of test order.
	jarWarnMu.Lock()
	jarWarned = map[string]bool{}
	jarWarnMu.Unlock()

	var got string
	out := captureNilLoggerStdout(t, func() {
		var err error
		got, err = ls.R8Jar()
		if err != nil {
			t.Fatalf("R8Jar() fallback failed: %v", err)
		}
	})
	if got != jarPath {
		t.Fatalf("R8Jar() = %q, want the CacheBox jar %q", got, jarPath)
	}
	if !strings.Contains(out, "outside the signed manifest") || !strings.Contains(out, jarPath) {
		t.Fatalf("R8Jar() fallback printed %q, want a box-fallback warning naming %q", out, jarPath)
	}
}
