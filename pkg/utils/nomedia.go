package utils

import (
	"os"
	"path/filepath"
)

// EnsureNoMedia drops an empty .nomedia into dir when it has none.
// Android's media scanner skips a folder holding one, and every
// folder under it, so generated block PNGs and project images stay
// out of the gallery. The files themselves are untouched: a file
// manager still shows them. Best-effort — hiding from the gallery
// must never fail a build, and a missing dir is left missing.
func EnsureNoMedia(dir string) {
	if dir == "" {
		return
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return
	}
	path := filepath.Join(dir, ".nomedia")
	if _, err := os.Stat(path); err == nil {
		return
	}
	_ = os.WriteFile(path, nil, 0644)
}
