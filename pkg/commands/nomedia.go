package commands

import (
	"os"
	"path/filepath"

	"aixfy/pkg/utils"
)

// ensureProjectNoMedia keeps a project's images out of the Android
// gallery: .nomedia at the root covers the whole tree (assets,
// res, out/blocks), and out/ + .AIXFY/ get their own so they stay
// hidden if copied out on their own. On a phone the project sits
// in shared storage, where every generated block PNG used to land
// in the gallery. Old projects heal on their next build — no file
// is deleted, the scanner just stops indexing them.
func ensureProjectNoMedia(projectDir string) {
	if projectDir == "" {
		return
	}
	utils.EnsureNoMedia(projectDir)
	for _, sub := range []string{"out", ".AIXFY"} {
		dir := filepath.Join(projectDir, sub)
		// The build creates both anyway; making them now means
		// the marker is in place before any image is written.
		_ = os.MkdirAll(dir, 0755)
		utils.EnsureNoMedia(dir)
	}
}
