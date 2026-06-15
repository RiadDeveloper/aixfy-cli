package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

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
	procJar, errProc := m.lib.ProcessorJar()
	if errProc == nil && procJar != "" {
		providedDepJars = append(providedDepJars, procJar)
	}
	return providedDepJars, providedDepSources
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
