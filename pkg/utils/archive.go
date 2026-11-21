package utils

import (
	"archive/zip"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// MaxUnzipBytes caps the total uncompressed size Unzip will extract
// and MaxUnzipEntries caps the number of entries (zip-bomb defence:
// an archive that expands to far more than its compressed size, or
// with millions of tiny entries, used to fill the disk unchecked).
// Package vars so tests can lower them.
var MaxUnzipBytes int64 = 1 << 30 // 1 GiB
var MaxUnzipEntries = 100000

// Unzip extracts a ZIP file from src to dest directory.
func Unzip(src string, dest string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	if len(r.File) > MaxUnzipEntries {
		return fmt.Errorf("%s: %d entries exceeds the %d-entry limit", src, len(r.File), MaxUnzipEntries)
	}

	var total int64
	for _, f := range r.File {
		// Store local file path
		fpath := filepath.Join(dest, f.Name)

		// Check for Zip Slip vulnerability
		if !strings.HasPrefix(fpath, filepath.Clean(dest)+string(os.PathSeparator)) && filepath.Clean(dest) != fpath {
			return fmt.Errorf("%s: illegal file path", fpath)
		}

		// A symlink entry must never be extracted: its content is
		// the link target, and a link pointing outside dest (or
		// at a sensitive path) must not be materialised — even as
		// a regular file carrying the target text, which is what
		// the old code produced silently.
		if f.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink entries are not extracted", f.Name)
		}

		if f.FileInfo().IsDir() {
			// Make Folder
			if err := os.MkdirAll(fpath, os.ModePerm); err != nil {
				return err
			}
			continue
		}

		// Make File
		if err = os.MkdirAll(filepath.Dir(fpath), os.ModePerm); err != nil {
			return err
		}

		// Open the zip entry BEFORE creating/truncating the
		// destination: the old order destroyed a previously good
		// file when the entry turned out corrupt/unreadable.
		rc, err := f.Open()
		if err != nil {
			return err
		}

		// Extract to a temp file in the destination directory and
		// rename into place, so a copy failure leaves no partial
		// file behind (and never truncates the old one first).
		tmpFile, err := os.CreateTemp(filepath.Dir(fpath), ".aixfy-unzip-*")
		if err != nil {
			rc.Close()
			return err
		}
		tmpName := tmpFile.Name()
		// Cap the copy at the remaining budget (+1 so an entry
		// that would push the total over the limit is detected
		// instead of silently truncated).
		remaining := MaxUnzipBytes - total
		written, copyErr := io.Copy(tmpFile, io.LimitReader(rc, remaining+1))
		rc.Close()
		if copyErr != nil {
			tmpFile.Close()
			_ = os.Remove(tmpName)
			return copyErr
		}
		if written > remaining {
			tmpFile.Close()
			_ = os.Remove(tmpName)
			return fmt.Errorf("%s: uncompressed size exceeds the %d-byte limit", src, MaxUnzipBytes)
		}
		total += written
		if err := tmpFile.Close(); err != nil {
			_ = os.Remove(tmpName)
			return err
		}

		// Strip setuid/setgid/sticky bits from the entry's mode: an
		// archive must never install a setuid binary. Perm() keeps
		// only the 0777 permission bits (executable scripts stay
		// executable); the setuid/setgid/sticky flags live outside
		// Perm() and are dropped. CreateTemp makes 0600, so the
		// mode is set explicitly here.
		if err := os.Chmod(tmpName, f.Mode().Perm()); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
		if err := os.Rename(tmpName, fpath); err != nil {
			_ = os.Remove(tmpName)
			return err
		}
	}
	return nil
}
