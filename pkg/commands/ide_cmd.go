package commands

import (
	"fmt"
	"os"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/spf13/cobra"
)

// IdeCommand regenerates editor files for the current project from
// the dependencies as resolved right now — for old projects created
// before VS Code support, or after hand-editing the editor files.
// Editor selects which editors to regenerate (see editorAll below);
// the default regenerates all three, exactly as before.
type IdeCommand struct {
	fs     *services.FileService
	lgr    *services.Logger
	lib    *services.LibService
	editor int
}

func NewIdeCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *IdeCommand {
	return &IdeCommand{fs: fs, lgr: lgr, lib: lib, editor: editorAll}
}

// Editor values for `aixfy ide --ide` — the same mapping `aixfy
// create --ide` uses (0=intellij, 1=eclipse, 3=vscode, 4=all three).
const (
	editorIntellij = 0
	editorEclipse  = 1
	editorVSCode   = 3
	editorAll      = 4
)

// parseIdeEditor maps an --ide value to its editor number, like the
// --ide switch in the create command.
func parseIdeEditor(ideOpt string) (int, error) {
	switch strings.ToLower(ideOpt) {
	case "all":
		return editorAll, nil
	case "intellij":
		return editorIntellij, nil
	case "eclipse":
		return editorEclipse, nil
	case "vscode":
		return editorVSCode, nil
	default:
		return 0, fmt.Errorf("invalid --ide value %q: expected intellij, eclipse, vscode or all", ideOpt)
	}
}

// ideEditorNames names the editors an --ide value regenerates, for
// the final log line.
func ideEditorNames(editor int) string {
	switch editor {
	case editorIntellij:
		return "IntelliJ"
	case editorEclipse:
		return "Eclipse"
	case editorVSCode:
		return "VS Code"
	default:
		return "IntelliJ, Eclipse and VS Code"
	}
}

func newIdeCmd() *cobra.Command {
	var ideOpt string
	var ideYmlFlag string
	var ideCmd = &cobra.Command{
		Use:   "ide",
		Short: "Regenerates the IntelliJ, Eclipse and VS Code editor files for this project.",
		// No positionals: ide works on the current project. NoArgs
		// makes a stray argument a loud error instead of silently
		// ignoring it.
		Args: noPositionalArgs,
		Long: `Regenerates editor files for the current project from the resolved
dependencies: IntelliJ (.idea/libraries), Eclipse (.classpath) and
VS Code (.vscode/settings.json).

Useful for old projects created before VS Code support, or after
hand-editing the editor files. With --ide all (default) or --ide
vscode, the VS Code files are created; IntelliJ and Eclipse files
are created when missing and refreshed when present. Pass --ide
intellij|eclipse|vscode|all (default all)
to regenerate only one editor's files.

VS Code notes: open the project folder root in VS Code (not a
subfolder), and use the Hybrid or Standard Java language server mode —
dependency completion does not work in LightWeight mode.`,
		Run: func(cmd *cobra.Command, args []string) {
			editor, err := parseIdeEditor(ideOpt)
			if err != nil {
				// Errors go to stderr with the cobra-style prefix
				// (P2-11): this used to print to stdout, so scripts
				// capturing stderr missed the reason.
				fmt.Fprintln(os.Stderr, "Error: "+err.Error()+".")
				os.Exit(1)
			}

			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd := getCwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			if err := applyYmlFlag(fs, ideYmlFlag); err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			lib, err := services.NewLibService(fs, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			ide := NewIdeCommand(fs, lgr, lib)
			ide.editor = editor
			os.Exit(ide.Run())
		},
	}
	ideCmd.Flags().StringVar(&ideOpt, "ide", "all", "Which editor configs to regenerate: intellij, eclipse, vscode or all.")
	ideCmd.Flags().StringVar(&ideYmlFlag, "yml", "", "Load the config from this file instead of aixfy.yml (e.g. --yml alt.yml). Relative to the project directory, or absolute.")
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

	// --ide filters which editors regenerate: IntelliJ and Eclipse
	// share ensureEditorFiles (it takes the same editor value), VS
	// Code is refreshIDEFiles on its own.
	wantIntellij := c.editor == editorIntellij || c.editor == editorAll
	wantEclipse := c.editor == editorEclipse || c.editor == editorAll
	wantVSCode := c.editor == editorVSCode || c.editor == editorAll

	deps := NewDepsCommand(c.fs, c.lgr, c.lib)
	if wantIntellij || wantEclipse {
		if err := deps.ensureEditorFiles(providedList, extDeps, c.editor); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to create editor files: %v", err))
			return 1
		}
	}

	if wantIntellij {
		if err := deps.updateIntellijLibIndex(providedList, extDeps); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to update IntelliJ library files: %v", err))
			return 1
		}
	}

	if wantEclipse {
		if err := deps.updateEclipseClasspath(providedList, extDeps); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to update Eclipse classpath: %v", err))
			return 1
		}
	}

	if wantVSCode {
		if err := refreshIDEFiles(c.fs, c.lib, cfg); err != nil {
			c.lgr.StopTask(false)
			c.lgr.Err(fmt.Sprintf("Failed to regenerate editor files: %v", err))
			return 1
		}
	}

	c.lgr.StopTask(true)
	c.lgr.Log("Editor files regenerated — " + ideEditorNames(c.editor) + " (created when missing, refreshed when present).")
	return 0
}
