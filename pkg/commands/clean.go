package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"aixfy/pkg/services"

	"github.com/fatih/color"
)

type CleanCommand struct {
	fs  *services.FileService
	lgr *services.Logger
}

func NewCleanCommand(fs *services.FileService, lgr *services.Logger) *CleanCommand {
	return &CleanCommand{
		fs:  fs,
		lgr: lgr,
	}
}

func (c *CleanCommand) Run(cleanOut bool) int {
	if !c.isAIXFYProject() {
		c.lgr.Err("Not a AIXFY project.")
		return 1
	}

	// Take the same build lock `aixfy build` holds: cleaning under a
	// running build would delete the dirs it is writing to.
	unlock, err := acquireBuildLock(c.fs)
	if err != nil {
		c.lgr.Err(err.Error())
		return 1
	}
	defer unlock()

	c.lgr.StartTaskWhy("Clean", "removing build files and caches")

	// Delete contents of .AIXFY if it exists
	if err := c.cleanDotAIXFY(); err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(err.Error())
		return 1
	}

	// Delete out directory if requested and exists
	if cleanOut {
		outDir := filepath.Join(c.fs.Cwd, "out")
		if _, err := os.Stat(outDir); err == nil {
			if err := os.RemoveAll(outDir); err != nil {
				c.lgr.StopTask(false)
				c.lgr.Err(fmt.Sprintf("Failed to remove out directory: %v", err))
				return 1
			}
		}
	}

	c.lgr.StopTask(true)
	c.lgr.Info(color.GreenString("Success!") + " Cleaned build files and caches successfully.")
	return 0
}

// cleanDotAIXFY removes everything under .AIXFY except the build
// lock file, which the caller holds (release() removes it at the
// end), and the shared debug keystore (see cleanApkDir). A
// directory that cannot be read used to be silently skipped while
// clean still reported success.
func (c *CleanCommand) cleanDotAIXFY() error {
	// Redirected build scratch (project on Android shared
	// storage — see FileService.buildScratchDir) lives outside
	// .AIXFY; clean removes it too, or it would outlive every
	// clean and the next build would reuse stale intermediates
	// the user just asked to delete.
	if scratch := c.fs.BuildScratchDir(); scratch != "" {
		if err := os.RemoveAll(filepath.Dir(scratch)); err != nil {
			return fmt.Errorf("could not remove build scratch %s: %w", scratch, err)
		}
	}
	dotAixfy := c.fs.DotAIXFYDir()
	if _, err := os.Stat(dotAixfy); err != nil {
		return nil // nothing to clean
	}
	dir, err := os.ReadDir(dotAixfy)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", dotAixfy, err)
	}
	for _, d := range dir {
		// Never delete the lock file itself while holding
		// it — release() removes it at the end.
		if d.Name() == buildLockFileName {
			continue
		}
		path := filepath.Join(dotAixfy, d.Name())
		if d.Name() == "apk" && d.IsDir() {
			// The apk dir holds the per-slug work dirs (clean
			// those) plus the shared debug keystore — that
			// one stays, or the next `aixfy apk` signs with a
			// fresh key and cannot install over the test app
			// already on the phone (see apk.go).
			if err := c.cleanApkDir(path); err != nil {
				return err
			}
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("Failed to remove %s: %v", path, err)
		}
	}
	return nil
}

// cleanApkDir removes everything under .AIXFY/apk/ except the
// shared debug keystore (debug.keystore): the keystore is what
// keeps a rebuilt test APK's signature stable across rebuilds,
// and a routine clean must not rotate it. The dir itself is
// removed when nothing is left in it.
func (c *CleanCommand) cleanApkDir(apkDir string) error {
	entries, err := os.ReadDir(apkDir)
	if err != nil {
		return fmt.Errorf("could not read %s: %w", apkDir, err)
	}
	for _, e := range entries {
		if e.Name() == "debug.keystore" {
			continue
		}
		path := filepath.Join(apkDir, e.Name())
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("Failed to remove %s: %v", path, err)
		}
	}
	// Nothing left but (maybe) the keystore: drop the empty dir.
	_ = os.Remove(apkDir)
	return nil
}

func (c *CleanCommand) isAIXFYProject() bool {
	configPath := c.fs.ConfigFile()
	_, errConf := os.Stat(configPath)
	return errConf == nil
}
