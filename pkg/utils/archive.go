package utils

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Unzip extracts a ZIP file from src to dest directory.
func Unzip(src string, dest string) error {
	r, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer r.Close()

	for _, f := range r.File {
		// Store local file path
		fpath := filepath.Join(dest, f.Name)

		// Check for Zip Slip vulnerability
		if !strings.HasPrefix(fpath, filepath.Clean(dest)+string(os.PathSeparator)) && filepath.Clean(dest) != fpath {
			return fmt.Errorf("%s: illegal file path", fpath)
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
		_, copyErr := io.Copy(tmpFile, rc)
		rc.Close()
		if copyErr != nil {
			tmpFile.Close()
			_ = os.Remove(tmpName)
			return copyErr
		}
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
