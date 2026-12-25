package jarsecurity

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
)

// Canonical hash of a file: for a zip-like file (jar, zip, aar)
// it hashes the entry names and entry contents, recursively,
// instead of the container bytes. The same jar packed with
// stored entries, deflated entries, or rebuilt by the phone
// setup from the compressed APK payload therefore hashes the
// same, while any changed class inside still changes it. A
// plain file hashes as itself.
//
// The bundle manifests carry canonical hashes (scripts/
// canonical_hash.py is the same algorithm for release.sh);
// the desktop tools manifest still carries plain file hashes
// so older binaries can upgrade. VerifyJar accepts either.
func CanonicalFileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(canonicalHash(data)), nil
}

func canonicalHash(data []byte) []byte {
	if len(data) < 4 || data[0] != 'P' || data[1] != 'K' {
		sum := sha256.Sum256(data)
		return sum[:]
	}
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(r.File) == 0 {
		sum := sha256.Sum256(data)
		return sum[:]
	}
	h := sha256.New()
	for _, f := range r.File {
		h.Write([]byte(f.Name))
		h.Write([]byte{0})
		if f.FileInfo().IsDir() {
			h.Write([]byte{0})
			continue
		}
		rc, err := f.Open()
		if err != nil {
			sum := sha256.Sum256(data)
			return sum[:]
		}
		content, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			sum := sha256.Sum256(data)
			return sum[:]
		}
		h.Write(canonicalHash(content))
		h.Write([]byte{0})
	}
	return h.Sum(nil)
}
