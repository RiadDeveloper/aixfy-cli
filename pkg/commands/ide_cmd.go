package commands

import (
	"fmt"
	"os"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// IdeCommand regenerates all editor files for the current project from
// the dependencies as resolved right now — for old projects created
// before VS Code support, or after hand-editing the editor files.
type IdeCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewIdeCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *IdeCommand {
	return &IdeCommand{fs: fs, lgr: lgr, lib: lib}
}

func newIdeCmd() *cobra.Command {
	var ideCmd = &cobra.Command{
		Use:   "ide",
		Short: "Regenerates the IntelliJ, Eclipse and VS Code editor files for this project.",
		// No positionals: ide works on the current project. NoArgs
		// makes a stray argument a loud error instead of silently
		// ignoring it.
		Args: cobra.NoArgs,
		Long: `Regenerates all editor files for the current project from the resolved
dependencies: IntelliJ (.idea/libraries), Eclipse (.classpath) and
VS Code (.vscode/settings.json).

Useful for old projects created before VS Code support, or after
hand-editing the editor files. VS Code files are always created;
IntelliJ and Eclipse files are created when missing and refreshed
when present.

VS Code notes: open the project folder root in VS Code (not a
subfolder), and use the Hybrid or Standard Java language server mode —
dependency completion does not work in LightWeight mode.`,
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			ide := NewIdeCommand(fs, lgr, lib)
			os.Exit(ide.Run())
		},
	}
	return ideCmd
}

func (c *IdeCommand) Run() int {
	cfg, err := config.LoadConfig(c.fs.ConfigFile())
	if err != nil {
		c.lgr.Err("Not in an AIXFY project: " + err.Error())
		return 1
	}
	c.fs.SetJavaHome(cfg.JavaHome)
	// Fail fast on a bad `java_home` instead of silently falling back
	// to the system JDK.
	if _, err := c.fs.JavaHomeDir(); err != nil {
		c.lgr.Err("Invalid java_home in aixfy.yml: " + err.Error())
		return 1
	}

	c.lgr.StartTask("Adding resolved dependencies to your IDE's lib index")

	// Resolve both lists up front and abort on any failure BEFORE
	// touching the IDE files: updateIntellijLibIndex prunes stale
	// library files and rewrites provided-deps.xml, and
	// updateEclipseClasspath rewrites .classpath, so a half-resolved
	// list would wipe good files and only fail afterwards.
	providedList, err := c.lib.ProvidedDependencies(cfg)
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to resolve provided dependencies: %v", err))
		return 1
	}
	extDeps, err := c.lib.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to resolve project dependencies: %v", err))
		return 1
	}
	// Stdlib version collapse (F6), same as the compile classpath:
	// the editor lists must never show a provided stdlib version
	// the build does not compile against.
	providedList = collapseProvidedStdlib(c.lib, cfg, providedList, func(msg string) { c.lgr.Warn(msg) })

	var projectAars []string
	for _, art := range extDeps {
		if services.HasExtFold(art.ArtifactFile, ".aar") {
			projectAars = append(projectAars, art.ArtifactFile)
		}
	}
	if len(projectAars) > 0 {
		if err := c.lib.ExtractAars(projectAars); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to extract project AARs: %v", err))
			return 1
		}
	}

	deps := NewDepsCommand(c.fs, c.lgr, c.lib)
	if err := deps.ensureEditorFiles(providedList, extDeps); err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to create editor files: %v", err))
		return 1
	}

	if err := deps.updateIntellijLibIndex(providedList, extDeps); err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to update IntelliJ library files: %v", err))
		return 1
	}

	if err := deps.updateEclipseClasspath(providedList, extDeps); err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to update Eclipse classpath: %v", err))
		return 1
	}

	if err := refreshIDEFiles(c.fs, c.lib, cfg); err != nil {
		c.lgr.StopTask(false)
		c.lgr.Err(fmt.Sprintf("Failed to regenerate editor files: %v", err))
		return 1
	}

	c.lgr.StopTask(true)
	c.lgr.Log("Editor files regenerated — IntelliJ, Eclipse and VS Code (created when missing, refreshed when present).")
	return 0
}
