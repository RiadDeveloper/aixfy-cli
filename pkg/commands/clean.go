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

func (c *CleanCommand) Run() int {
	if !c.isAIXFYProject() {
		c.lgr.Err("Not a AIXFY project.")
		return 1
	}

	c.lgr.StartTask("Cleaning build files and caches")

	// Delete contents of .AIXFY
	dir, err := os.ReadDir(c.fs.DotAIXFYDir())
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to read build dir: %v", err))
		return 1
	}

	for _, d := range dir {
		path := filepath.Join(c.fs.DotAIXFYDir(), d.Name())
		if err := os.RemoveAll(path); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to remove %s: %v", path, err))
			return 1
		}
	}

	c.lgr.StopTask(true)
	c.lgr.Info(color.GreenString("Success!") + " Cleaned build files and caches successfully.")
	return 0
}

func (c *CleanCommand) isAIXFYProject() bool {
	configPath := c.fs.ConfigFile()
	manifestPath := filepath.Join(c.fs.SrcDir(), "AndroidManifest.xml")

	_, errConf := os.Stat(configPath)
	_, errSrc := os.Stat(c.fs.SrcDir())
	_, errManifest := os.Stat(manifestPath)
	_, errDot := os.Stat(c.fs.DotAIXFYDir())

	return errConf == nil && errSrc == nil && errManifest == nil && errDot == nil
}
