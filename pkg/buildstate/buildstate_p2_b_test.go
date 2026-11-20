package buildstate

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B9: WriteLastBuild writes atomically (no torn file) and round-trips.
func TestP2B9_WriteLastBuildRoundTrip(t *testing.T) {
	fs, _ := fingerprintTestFS(t)
	st := LastBuild{Version: "1.0", Fingerprint: "fp", AixFile: "out.aix"}
	if err := WriteLastBuild(fs, st); err != nil {
		t.Fatalf("WriteLastBuild: %v", err)
	}
	got, err := ReadLastBuild(fs)
	if err != nil {
		t.Fatalf("ReadLastBuild: %v", err)
	}
	if got.Version != "1.0" || got.Fingerprint != "fp" || got.AixFile != "out.aix" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	// No temp file left behind next to last-build.json.
	entries, err := os.ReadDir(fs.BuildDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

// B10: hashDir streams files (same hash as a direct SHA-256) — a large
// file must hash correctly without being slurped into one ReadFile.
func TestP2B10_HashDirStreamsLargeFile(t *testing.T) {
	dir := t.TempDir()
	big := make([]byte, 1<<20)
	for i := range big {
		big[i] = byte(i % 251)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), big, 0644); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	if err := hashDir(&sb, dir); err != nil {
		t.Fatalf("hashDir: %v", err)
	}
	want := hex.EncodeToString(func() []byte { s := sha256.Sum256(big); return s[:] }())
	if !strings.Contains(sb.String(), "file:big.bin:"+want) {
		t.Fatalf("hashDir output must carry the streaming SHA-256 %s, got %q", want, sb.String())
	}
}
