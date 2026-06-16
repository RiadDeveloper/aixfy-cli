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

	c.lgr.StartTask("Cleaning build files and caches")

	// Delete contents of .AIXFY if it exists
	dotAixfy := c.fs.DotAIXFYDir()
	if _, err := os.Stat(dotAixfy); err == nil {
		dir, err := os.ReadDir(dotAixfy)
		if err == nil {
			for _, d := range dir {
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
