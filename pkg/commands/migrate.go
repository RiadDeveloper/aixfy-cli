package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
	"gopkg.in/yaml.v3"
)

type OldVersion struct {
	Number interface{} `yaml:"number"`
	Name   interface{} `yaml:"name"`
}

type OldAssets struct {
	Icon  string   `yaml:"icon"`
	Other []string `yaml:"other"`
}

type OldKotlin struct {
	Enable bool `yaml:"enable"`
}

type OldDesugar struct {
	Enable      bool `yaml:"enable"`
	DesugarDeps bool `yaml:"desugar_deps"`
}

type OldRelease struct {
	Optimize bool `yaml:"optimize"`
}

type OldBuild struct {
	Desugar *OldDesugar `yaml:"desugar"`
	Kotlin  *OldKotlin  `yaml:"kotlin"`
	Release *OldRelease `yaml:"release"`
}

type OldConfig struct {
	Name        string      `yaml:"name"`
	Description string      `yaml:"description"`
	Version     OldVersion  `yaml:"version"`
	Assets      OldAssets   `yaml:"assets"`
	Release     *OldRelease `yaml:"release"`
	Build       *OldBuild   `yaml:"build"`
	Deps        []string    `yaml:"deps"`
	Authors     []string    `yaml:"authors"`
	LicenseUrl  string      `yaml:"license_url"`
	License     string      `yaml:"license"`
	MinSdk      *int        `yaml:"min_sdk"`
	Homepage    string      `yaml:"homepage"`
}

type MigrateCommand struct {
	fs      *services.FileService
	lgr     *services.Logger
	depsCmd *DepsCommand
}

func NewMigrateCommand(fs *services.FileService, lgr *services.Logger, depsCmd *DepsCommand) *MigrateCommand {
	return &MigrateCommand{
		fs:      fs,
		lgr:     lgr,
		depsCmd: depsCmd,
	}
}

func LoadOldConfig(filePath string, lgr *services.Logger) (*OldConfig, error) {
	lgr.Dbg(fmt.Sprintf("Loading config from %s", filePath))
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	var cfg OldConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func (mc *MigrateCommand) Run() int {
	mc.lgr.StartTask("Initializing")

	oldConfig, err := LoadOldConfig(mc.fs.ConfigFile(), mc.lgr)
	if err != nil {
		mc.lgr.Err(fmt.Sprintf("Failed to load old config: %v", err))
		mc.lgr.StopTask(false)
		return 1
	}

	var versionStr string
	if oldConfig.Version.Name != nil {
		versionStr = fmt.Sprintf("%v", oldConfig.Version.Name)
	} else if oldConfig.Version.Number != nil {
		versionStr = fmt.Sprintf("%v", oldConfig.Version.Number)
	} else {
		versionStr = "1"
	}

	minSdk := 7
	if oldConfig.MinSdk != nil {
		minSdk = *oldConfig.MinSdk
	}

	desugar := false
	if oldConfig.Build != nil && oldConfig.Build.Desugar != nil {
		desugar = oldConfig.Build.Desugar.Enable
	}

	enableKotlin := false
	if oldConfig.Build != nil && oldConfig.Build.Kotlin != nil {
		enableKotlin = oldConfig.Build.Kotlin.Enable
	}

	newConfig := &config.Config{
		Version:      versionStr,
		MinSDK:       minSdk,
		Homepage:     oldConfig.Homepage,
		License:      oldConfig.License,
		Desugar:      desugar,
		Assets:       oldConfig.Assets.Other,
		Dependencies: oldConfig.Deps,
		Kotlin: config.KotlinConfig{
			CompilerVersion: utils.DefaultKtVersion,
		},
	}
	if newConfig.Assets == nil {
		newConfig.Assets = []string{}
	}
	if newConfig.Dependencies == nil {
		newConfig.Dependencies = []string{}
	}

	mc.lgr.StopTask(true)

	mc.lgr.StartTask("Parsing old source files")

	var srcFilePath string
	err = filepath.WalkDir(mc.fs.SrcDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			base := filepath.Base(path)
			ext := filepath.Ext(base)
			nameWithoutExt := strings.TrimSuffix(base, ext)
			if nameWithoutExt == oldConfig.Name {
				srcFilePath = path
				return filepath.SkipAll
			}
		}
		return nil
	})

	if err != nil || srcFilePath == "" {
		mc.lgr.Err("Unable to find the main extension source file.")
		mc.lgr.Log(color.GreenString("help  ") + fmt.Sprintf("Make sure that the name of the main source file matches with `name` field in aixfy.yml: `%s`", oldConfig.Name))
		mc.lgr.StopTask(false)
		return 1
	}

	mc.lgr.Info("Main extension source file found: " + srcFilePath)

	if err := mc.editSourceFile(srcFilePath, oldConfig); err != nil {
		mc.lgr.Err("Failed to edit source file: " + err.Error())
		mc.lgr.StopTask(false)
		return 1
	}
	mc.lgr.StopTask(true)

	mc.lgr.StartTask("Updating config file (aixfy.yml)")

	if err := mc.updateConfig(newConfig, enableKotlin); err != nil {
		mc.lgr.Err("Failed to update config file: " + err.Error())
		mc.lgr.StopTask(false)
		return 1
	}

	mc.deleteOldHiveBoxes()
	mc.lgr.StopTask(true)

	// No need to start a task here since the sync command does that on its own.
	if code := mc.depsCmd.RunSync(false, false, false); code != 0 {
		return code
	}

	return 0
}

func (mc *MigrateCommand) editSourceFile(srcFile string, oldConfig *OldConfig) error {
	var re *regexp.Regexp
	var err error
	ext := filepath.Ext(srcFile)
	if ext == ".java" {
		re, err = regexp.Compile(`[^\n]*class\s+[^\n]+extends\s+AndroidNonvisibleComponent[^\n]*`)
	} else {
		re, err = regexp.Compile(`(?s)[^\n]*class\s+[^\n]+?\s*\(.*?\)\s*:\s*AndroidNonvisibleComponent[^\n]*`)
	}
	if err != nil {
		return err
	}

	contentBytes, err := os.ReadFile(srcFile)
	if err != nil {
		return err
	}
	fileContent := string(contentBytes)

	matchedStr := re.FindString(fileContent)
	if matchedStr == "" {
		mc.lgr.Err("Unable to process src file: " + srcFile)
		mc.lgr.Log(color.GreenString("help  ") + "Are you sure that it is a valid extension source file?")
		return fmt.Errorf("no AndroidNonvisibleComponent class found")
	}

	description := oldConfig.Description
	if description == "" {
		description = fmt.Sprintf("Extension component for %s. Built with <3 and AIXFY.", oldConfig.Name)
	}

	annotation := fmt.Sprintf(`// FIXME: You might want to shorten this by importing @DesignerComponent annotation.
@com.google.appinventor.components.annotations.DesignerComponent(
    version = 1,
    description = "%s",
    iconName = "%s"
)
`, description, oldConfig.Assets.Icon)

	newContent := strings.Replace(fileContent, matchedStr, annotation+matchedStr, 1)
	return os.WriteFile(srcFile, []byte(newContent), 0644)
}

func (mc *MigrateCommand) deleteOldHiveBoxes() {
	dir, err := os.ReadDir(mc.fs.DotAIXFYDir())
	if err != nil {
		return // If dir doesn't exist, nothing to delete
	}
	for _, entry := range dir {
		if !entry.IsDir() {
			ext := filepath.Ext(entry.Name())
			if ext == ".hive" || ext == ".lock" {
				os.Remove(filepath.Join(mc.fs.DotAIXFYDir(), entry.Name()))
			}
		}
	}
}

func (mc *MigrateCommand) updateConfig(cfg *config.Config, enableKotlin bool) error {
	var sb strings.Builder

	sb.WriteString("# This is the version name of your extension. You should update it everytime you\n")
	sb.WriteString("# publish a new version of your extension.\n")
	fmt.Fprintf(&sb, "version: '%s'\n\n", cfg.Version)

	sb.WriteString("# The minimum Android SDK level your extension supports. Minimum SDK defined in\n")
	sb.WriteString("# AndroidManifest.xml is ignored, you should always define it here.\n")
	fmt.Fprintf(&sb, "min_sdk: %d\n\n", cfg.MinSDK)

	if cfg.Homepage != "" {
		sb.WriteString("# Homepage of your extension. This may be the announcement thread on community \n")
		sb.WriteString("# forums or a link to your GitHub repository.\n")
		fmt.Fprintf(&sb, "homepage: '%s'\n\n", cfg.Homepage)
	}

	if cfg.License != "" {
		sb.WriteString("# Path to the license file of your extension. This should be a path to a local file\n")
		sb.WriteString("# or link to something hosted online.\n")
		fmt.Fprintf(&sb, "license: '%s'\n\n", cfg.License)
	}

	if len(cfg.Assets) > 0 {
		sb.WriteString("# Assets that your extension needs. Every asset file must be stored in the assets\n")
		sb.WriteString("# directory as well as declared here. Assets can be of any type.\n")
		sb.WriteString("assets:\n")
		for _, asset := range cfg.Assets {
			fmt.Fprintf(&sb, "  - %s\n", asset)
		}
		sb.WriteString("\n")
	}

	if cfg.Desugar {
		sb.WriteString("# Desuagring allows you to use Java 8 language features in your extension. You \n")
		sb.WriteString("# also need to enable desugaring if any of your dependencies use Java 8 language\n")
		sb.WriteString("# features.\n")
		sb.WriteString("desugar: true\n\n")
	}

	if enableKotlin {
		sb.WriteString("# Kotlin specific configuration.\n")
		sb.WriteString("kotlin:\n")
		fmt.Fprintf(&sb, "  compiler_version: '%s'\n\n", cfg.Kotlin.CompilerVersion)
	}

	if len(cfg.Dependencies) > 0 || enableKotlin {
		sb.WriteString("# External libraries your extension depends on. These can be local JARs / AARs\n")
		sb.WriteString("# stored in the \"deps\" directory or coordinates of remote Maven artifacts in\n")
		sb.WriteString("# <groupId>:<artifactId>:<version> format. \n")
		sb.WriteString("dependencies:\n")
		if enableKotlin {
			fmt.Fprintf(&sb, "  - org.jetbrains.kotlin:kotlin-stdlib:%s\n", cfg.Kotlin.CompilerVersion)
		}
		for _, dep := range cfg.Dependencies {
			if dep != ".placeholder" {
				fmt.Fprintf(&sb, "  - %s\n", dep)
			}
		}
		sb.WriteString("\n")
	}

	return os.WriteFile(mc.fs.ConfigFile(), []byte(sb.String()), 0644)
}