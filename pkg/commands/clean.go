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

	c.lgr.StartTask("Cleaning build files and caches")

	// Delete contents of .AIXFY if it exists
	dotAixfy := c.fs.DotAIXFYDir()
	if _, err := os.Stat(dotAixfy); err == nil {
		dir, err := os.ReadDir(dotAixfy)
		if err == nil {
			for _, d := range dir {
				// Never delete the lock file itself while holding
				// it — release() removes it at the end.
				if d.Name() == buildLockFileName {
					continue
				}
				path := filepath.Join(dotAixfy, d.Name())
				if err := os.RemoveAll(path); err != nil {
					c.lgr.StopTask(false)
					c.lgr.Err(fmt.Sprintf("Failed to remove %s: %v", path, err))
					return 1
				}
			}
		}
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

func (c *CleanCommand) isAIXFYProject() bool {
	configPath := c.fs.ConfigFile()
	_, errConf := os.Stat(configPath)
	return errConf == nil
}
