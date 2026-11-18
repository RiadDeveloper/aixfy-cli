package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type MigrateCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewMigrateCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *MigrateCommand {
	return &MigrateCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

// getProvidedDeps resolves compiler and runtime dependencies provided by App Inventor
func (m *MigrateCommand) getProvidedDeps() ([]string, []string) {
	artifacts, err := m.lib.ProvidedDependencies(nil)
	var providedDepJars []string
	var providedDepSources []string
	if err == nil {
		for _, art := range artifacts {
			jar, err := art.ClassesJar()
			if err == nil {
				providedDepJars = append(providedDepJars, jar)
			}
			if art.SourcesJar != "" {
				providedDepSources = append(providedDepSources, art.SourcesJar)
			}
		}
	}
	// The annotation processor jar is a build tool, not a compile
	// dependency, so it is deliberately NOT in any editor list (same
	// as `aixfy create`).
	return providedDepJars, providedDepSources
}

// refreshMigratedEditorFiles regenerates the editor files for a
// freshly migrated project: ScaffoldConfigs writes the IntelliJ and
// Eclipse files but no VS Code files, so run the same create-missing
// step + VS Code refresh `aixfy ide` runs. An editor-file failure
// only warns — the migration itself already succeeded.
func (m *MigrateCommand) refreshMigratedEditorFiles(destDir string) {
	fs2, err := services.NewFileService(destDir, m.lgr)
	if err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	lib2, err := services.NewLibService(fs2, m.lgr)
	if err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	cfg, err := config.LoadConfig(fs2.ConfigFile())
	if err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	fs2.SetJavaHome(cfg.JavaHome)
	provided, err := lib2.ProvidedDependencies(cfg)
	if err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	ext, err := lib2.ExtensionDependencies(cfg, false, true, true)
	if err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	deps := NewDepsCommand(fs2, m.lgr, lib2)
	if err := deps.ensureEditorFiles(provided, ext); err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
		return
	}
	if err := refreshIDEFiles(fs2, lib2, cfg); err != nil {
		m.lgr.Warn(fmt.Sprintf("Could not refresh editor files for the migrated project: %v", err))
	}
}

// RunRush migrates a Rush project to AIXFY
func (m *MigrateCommand) RunRush(projectDir string, inPlace bool, minSdkOverride int) int {
	if strings.HasSuffix(strings.ToLower(projectDir), "rush.yml") {
		projectDir = filepath.Dir(projectDir)
	}
	rushYmlPath := filepath.Join(projectDir, "rush.yml")
	if _, err := os.Stat(rushYmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("rush.yml file not found in: %s", projectDir))
		return 1
	}

	m.lgr.StartTask("Migrating Rush project")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateRush(rushYmlPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir, _ := filepath.Rel(m.fs.Cwd, destDir)
	fmt.Println()
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  🎉        %s\n", color.New(color.FgGreen, color.Bold).Sprint("RUSH PROJECT MIGRATED SUCCESSFULLY!"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  📁 Directory: %s\n\n", color.BlueString(relDir))
	fmt.Println("  👉 Next steps:")
	if relDir != "." && relDir != "" {
		fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	}
	fmt.Printf("    2. Run %s to build your migrated extension!\n", color.YellowString("aixfy build"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Println()

	return 0
}

// RunTemplate migrates a legacy extension template project to AIXFY
func (m *MigrateCommand) RunTemplate(buildXmlPath, extensionAixPath string, minSdkOverride int) int {
	if _, err := os.Stat(buildXmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("build.xml file not found at: %s", buildXmlPath))
		return 1
	}
	if _, err := os.Stat(extensionAixPath); err != nil {
		m.lgr.Err(fmt.Sprintf("extension aix file not found at: %s", extensionAixPath))
		return 1
	}

	m.lgr.StartTask("Migrating legacy template project")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateTemplateLegacy(buildXmlPath, extensionAixPath, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir, _ := filepath.Rel(m.fs.Cwd, destDir)
	fmt.Println()
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  🎉        %s\n", color.New(color.FgGreen, color.Bold).Sprint("TEMPLATE PROJECT MIGRATED SUCCESSFULLY!"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  📁 Directory: %s\n\n", color.BlueString(relDir))
	fmt.Println("  👉 Next steps:")
	fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	fmt.Printf("    2. Run %s to build your migrated extension!\n", color.YellowString("aixfy build"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Println()

	return 0
}

// RunAI2 migrates an AI2 source-style project using target mappings
func (m *MigrateCommand) RunAI2(buildXmlPath, extensionAixPath string, minSdkOverride int) int {
	if _, err := os.Stat(buildXmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("build.xml file not found at: %s", buildXmlPath))
		return 1
	}
	if _, err := os.Stat(extensionAixPath); err != nil {
		m.lgr.Err(fmt.Sprintf("extension aix file not found at: %s", extensionAixPath))
		return 1
	}

	m.lgr.StartTask("Migrating AI2 source project")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateTemplateAI2(buildXmlPath, extensionAixPath, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir, _ := filepath.Rel(m.fs.Cwd, destDir)
	fmt.Println()
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  🎉        %s\n", color.New(color.FgGreen, color.Bold).Sprint("AI2 SOURCE PROJECT MIGRATED SUCCESSFULLY!"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  📁 Directory: %s\n\n", color.BlueString(relDir))
	fmt.Println("  👉 Next steps:")
	fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	fmt.Printf("    2. Run %s to build your migrated extension!\n", color.YellowString("aixfy build"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Println()

	return 0
}

// RunFast migrates a FAST-CLI project to AIXFY
func (m *MigrateCommand) RunFast(projectDir string, inPlace bool, minSdkOverride int) int {
	if strings.HasSuffix(strings.ToLower(projectDir), "fast.yml") {
		projectDir = filepath.Dir(projectDir)
	}
	fastYmlPath := filepath.Join(projectDir, "fast.yml")
	if _, err := os.Stat(fastYmlPath); err != nil {
		m.lgr.Err(fmt.Sprintf("fast.yml file not found in: %s", projectDir))
		return 1
	}

	m.lgr.StartTask("Migrating FAST-CLI project")

	providedJars, providedSources := m.getProvidedDeps()

	destDir, err := utils.MigrateFast(fastYmlPath, inPlace, minSdkOverride, m.fs.Cwd, providedJars, providedSources)
	if err != nil {
		m.lgr.StopTask(false)
		m.lgr.Err(fmt.Sprintf("Migration failed: %v", err))
		return 1
	}

	m.refreshMigratedEditorFiles(destDir)

	m.lgr.StopTask(true)

	relDir, _ := filepath.Rel(m.fs.Cwd, destDir)
	fmt.Println()
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  🎉        %s\n", color.New(color.FgGreen, color.Bold).Sprint("FAST PROJECT MIGRATED SUCCESSFULLY!"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Printf("  📁 Directory: %s\n\n", color.BlueString(relDir))
	fmt.Println("  👉 Next steps:")
	if relDir != "." && relDir != "" {
		fmt.Printf("    1. %s into %s\n", color.YellowString("cd"), color.BlueString(relDir))
	}
	fmt.Printf("    2. Run %s to build your migrated extension!\n", color.YellowString("aixfy build"))
	fmt.Println("  ✨ ══════════════════════════════════════════════════ ✨")
	fmt.Println()

	return 0
}
