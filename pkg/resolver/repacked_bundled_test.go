package resolver

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A bundled jar repacked at setup has different bytes than the
// published jar, so its shipped .sha1 sidecar no longer matches.
// The offline download must serve it anyway and repair the
// sidecar, not fail the build.
func TestOfflineBundledRepackedJarChecksum(t *testing.T) {
	bundled := t.TempDir()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("com/example/Lib.class")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("fake class bytes")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	writeBundledArtifact(t, bundled, "com.example", "lib", "1.0", buf.String(), bundledTestPom("com.example", "lib", "1.0"))
	jarPath := filepath.Join(bundled, "com", "example", "lib", "1.0", "lib-1.0.jar")
	// Sidecar for the published bytes, not the repacked ones.
	if err := os.WriteFile(jarPath+".sha1", []byte(computeSHA1([]byte("published jar bytes"))+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ar, hits := newBundledTestResolver(t, bundled)
	ar.Offline = true
	got, err := ar.DownloadArtifact(Artifact{Coordinate: "com.example:lib:1.0", Packaging: "jar"})
	if err != nil {
		t.Fatalf("DownloadArtifact(offline, repacked bundled jar): %v", err)
	}
	if got != jarPath {
		t.Fatalf("downloaded path = %q, want bundled jar %q", got, jarPath)
	}
	sidecar, err := os.ReadFile(jarPath + ".sha1")
	if err != nil {
		t.Fatal(err)
	}
	if want := computeSHA1(buf.Bytes()); !strings.Contains(string(sidecar), want) {
		t.Fatalf("sidecar not repaired: %q, want it to hold %s", sidecar, want)
	}
	if hits.Load() != 0 {
		t.Fatalf("offline repacked jar touched the network: %d requests", hits.Load())
	}
}

// Coroutines 1.6.x built against atomicfu 0.17.x; the table must
// know it or every such project gets a false ProGuard warning.
func TestCoroutinesAtomicfuTable16(t *testing.T) {
	want := map[string]string{
		"1.6.0": "0.17.0",
		"1.6.1": "0.17.0",
		"1.6.2": "0.17.2",
		"1.6.3": "0.17.3",
		"1.6.4": "0.17.3",
	}
	for coroutines, atomicfu := range want {
		if got := coroutinesAtomicfuVersions[coroutines]; got != atomicfu {
			t.Errorf("coroutines %s: atomicfu = %q, want %q", coroutines, got, atomicfu)
		}
	}
}
