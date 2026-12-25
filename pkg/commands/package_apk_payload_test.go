package commands

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writePayloadTestZip(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// The payload conversion keeps every file, opens big jars up
// for the solid stream, and marks them for repacking.
func TestConvertPackageApkPayload(t *testing.T) {
	if _, err := exec.LookPath("xz"); err != nil {
		t.Skip("xz not available")
	}
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "big.jar")
	big := make([]byte, 300000)
	rand.New(rand.NewSource(1)).Read(big)
	writePayloadTestZip(t, jarPath, map[string][]byte{"A.class": big, "sub/": nil})
	jarData, err := os.ReadFile(jarPath)
	if err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(dir, "payload.zip")
	writePayloadTestZip(t, zipPath, map[string][]byte{
		"lib/big.jar": jarData,
		"readme.txt":  []byte("hello"),
	})

	p, err := convertPackageApkPayload(zipPath,
		"cli/payload.tar.xz", "cli/payload.zip", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !p.xz || p.asset.name != "cli/payload.tar.xz" {
		t.Fatalf("expected xz payload, got %+v", p.asset)
	}
	if p.sizes["lib/big.jar"] != int64(len(jarData)) {
		t.Fatalf("size map wrong: %v", p.sizes)
	}

	// Decompress and read the tar back.
	xzData, err := os.ReadFile(p.asset.path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("xz", "-dc")
	cmd.Stdin = bytes.NewReader(xzData)
	tarData, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(tarData))
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		seen[hdr.Name] = true
		content, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Name == "lib/big.jar" {
			if hdr.PAXRecords["aixfy.repack"] != "zip" {
				t.Fatalf("big jar not marked for repack: %v", hdr.PAXRecords)
			}
			// Stored form: entries uncompressed, content same.
			zr, err := zip.NewReader(bytes.NewReader(content), int64(len(content)))
			if err != nil {
				t.Fatal(err)
			}
			// No data descriptors: Java's ZipInputStream
			// refuses them on stored entries.
			for i := 0; i+30 < len(content); {
				if content[i] != 'P' || content[i+1] != 'K' {
					break
				}
				if content[i+3] != 4 {
					break
				}
				flags := int(content[i+6]) | int(content[i+7])<<8
				if flags&0x8 != 0 {
					t.Fatalf("stored entry at %d has a data descriptor", i)
				}
				nameLen := int(content[i+26]) | int(content[i+27])<<8
				extraLen := int(content[i+28]) | int(content[i+29])<<8
				size := int(content[i+18]) | int(content[i+19])<<8 |
					int(content[i+20])<<16 | int(content[i+21])<<24
				i += 30 + nameLen + extraLen + size
			}
			if len(zr.File) != 2 {
				t.Fatalf("jar entries = %d, want 2", len(zr.File))
			}
			var classFile *zip.File
			for _, f := range zr.File {
				if f.Method != zip.Store {
					t.Fatalf("jar entry %s not stored", f.Name)
				}
				if f.Name == "A.class" {
					classFile = f
				}
			}
			rc, _ := classFile.Open()
			got, _ := io.ReadAll(rc)
			rc.Close()
			if !bytes.Equal(got, big) {
				t.Fatal("jar entry content changed")
			}
		}
		if hdr.Name == "readme.txt" && string(content) != "hello" {
			t.Fatalf("readme changed: %q", content)
		}
	}
	if !seen["lib/big.jar"] || !seen["readme.txt"] {
		t.Fatalf("missing entries: %v", seen)
	}
	if !strings.Contains(string(packageApkPayloadInfo(p, p, p)), "bundle_total=") {
		t.Fatal("payload info missing totals")
	}
}
