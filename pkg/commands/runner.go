package commands

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
)

var (
	verboseFlag bool
	colorFlag   bool
	versionFlag bool
)

func Execute() {
	var rootCmd = &cobra.Command{
		Use:   "aixfy",
		Short: "Aixfy is a fast and feature rich extension builder for MIT App Inventor 2. Developed by Riad.",
		Long:  `Aixfy CLI tool migrated from Dart to Go.`,
		Run: func(cmd *cobra.Command, args []string) {
			if versionFlag {
				fmt.Printf("Running on version %s\n", color.CyanString(utils.PackageVersion))
				os.Exit(0)
			}

			// Initialize Services
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag

			cwd, _ := os.Getwd()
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

			printLogo()
			runInteractiveMenu(fs, lgr, lib)
		},
	}

	rootCmd.Flags().BoolVarP(&verboseFlag, "verbose", "v", false, "Turns on verbose logging.")
	rootCmd.Flags().BoolVarP(&colorFlag, "color", "c", true, "Whether output should be colorized or not.")
	rootCmd.Flags().BoolVarP(&versionFlag, "version", "V", false, "Prints the current version name.")

	// Register Subcommands
	registerSubcommands(rootCmd)

	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

func registerSubcommands(rootCmd *cobra.Command) {
	// Build Command
	var optimizeFlag bool
	var buildCmd = &cobra.Command{
		Use:   "build",
		Short: "Builds the extension project in current working directory.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			lgr.Debug = verboseFlag
			cwd, _ := os.Getwd()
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

			builder := NewBuildCommand(fs, lgr, lib)
			os.Exit(builder.Run(optimizeFlag))
		},
	}
	buildCmd.Flags().BoolVarP(&optimizeFlag, "optimize", "o", false, "Optimizes extension's code using ProGuard.")

	// Clean Command
	var cleanCmd = &cobra.Command{
		Use:   "clean",
		Short: "Deletes old build files and caches.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}
			cleaner := NewCleanCommand(fs, lgr)
			os.Exit(cleaner.Run())
		},
	}

	// Create Command
	var packageOpt string
	var languageOpt string
	var createCmd = &cobra.Command{
		Use:   "create [name]",
		Short: "Scaffolds a new extension project in the current working directory.",
		Args:  cobra.ExactArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			name := args[0]
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			reader := bufio.NewReader(os.Stdin)
			if packageOpt == "" {
				fmt.Print("Package name (e.g. com.example): ")
				input, _ := reader.ReadString('\n')
				packageOpt = strings.TrimSpace(input)
			}

			if languageOpt == "" {
				fmt.Print("Language (Java / Kotlin): ")
				input, _ := reader.ReadString('\n')
				languageOpt = strings.TrimSpace(input)
			}

			scaffolder := NewCreateCommand(fs, lgr, lib)
			os.Exit(scaffolder.Run(name, packageOpt, languageOpt, 2)) // default to both Eclipse and IntelliJ configs
		},
	}
	createCmd.Flags().StringVarP(&packageOpt, "package", "p", "", "The organization name in reverse domain name notation.")
	createCmd.Flags().StringVarP(&languageOpt, "language", "l", "", "The language for the starter template (Java or Kotlin).")

	// Deps Command Router
	var depsCmd = &cobra.Command{
		Use:   "deps",
		Short: "Work with project dependencies.",
	}

	var devDepsFlag bool
	var projectDepsFlag bool
	var forceDepsFlag bool
	var syncCmd = &cobra.Command{
		Use:   "sync",
		Short: "Syncs dev and project dependencies.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			deps := NewDepsCommand(fs, lgr, lib)
			os.Exit(deps.RunSync(devDepsFlag, projectDepsFlag, forceDepsFlag))
		},
	}
	syncCmd.Flags().BoolVarP(&devDepsFlag, "dev-deps", "d", false, "Syncs only the dev-dependencies.")
	syncCmd.Flags().BoolVarP(&projectDepsFlag, "project-deps", "p", false, "Syncs only the project dependencies.")
	syncCmd.Flags().BoolVarP(&forceDepsFlag, "force", "f", false, "Forcefully syncs all the dependencies.")

	var treeCmd = &cobra.Command{
		Use:   "tree",
		Short: "Prints the dependency graph of the current extension project.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			deps := NewDepsCommand(fs, lgr, lib)
			os.Exit(deps.RunTree())
		},
	}

	depsCmd.AddCommand(syncCmd, treeCmd)

	// Upgrade Command
	var forceUpgradeFlag bool
	var accessTokenOpt string
	var upgradeCmd = &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrades AIXFY to the latest available version.",
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
			fs, err := services.NewFileService(cwd, lgr)
			if err != nil {
				lgr.Err(err.Error())
				os.Exit(1)
			}

			upgrader := NewUpgradeCommand(fs, lgr)
			os.Exit(upgrader.Run(forceUpgradeFlag, accessTokenOpt))
		},
	}
	upgradeCmd.Flags().BoolVarP(&forceUpgradeFlag, "force", "f", false, "Upgrades AIXFY even if you're using the latest version.")
	upgradeCmd.Flags().StringVarP(&accessTokenOpt, "access-token", "t", "", "Your GitHub access token.")

	// Migrate Command
	var minSdkOverride int
	var inPlaceFlag bool

	var migrateCmd = &cobra.Command{
		Use:   "migrate",
		Short: "Migrates a legacy extension project to the AIXFY layout.",
	}

	var migrateRushCmd = &cobra.Command{
		Use:   "rush [project-dir]",
		Short: "Migrates a Rush project to AIXFY.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			projectDir := cwd
			if len(args) > 0 {
				projectDir = args[0]
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunRush(projectDir, inPlaceFlag, minSdkOverride))
		},
	}
	migrateRushCmd.Flags().BoolVarP(&inPlaceFlag, "in-place", "i", true, "Performs migration in-place, backing up old folders into Rush-LegacySource.")
	migrateRushCmd.Flags().IntVarP(&minSdkOverride, "min-sdk", "m", 0, "Overrides the minimum Android SDK api level.")

	var migrateTemplateCmd = &cobra.Command{
		Use:   "template <build-xml-path> <extension-aix-path>",
		Short: "Migrates a legacy template project to AIXFY.",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunTemplate(args[0], args[1], minSdkOverride))
		},
	}
	migrateTemplateCmd.Flags().IntVarP(&minSdkOverride, "min-sdk", "m", 0, "Overrides the minimum Android SDK api level.")

	var migrateAI2Cmd = &cobra.Command{
		Use:   "ai2 <build-xml-path> <extension-aix-path>",
		Short: "Migrates an App Inventor 2 source project to AIXFY.",
		Args:  cobra.ExactArgs(2),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunAI2(args[0], args[1], minSdkOverride))
		},
	}
	migrateAI2Cmd.Flags().IntVarP(&minSdkOverride, "min-sdk", "m", 0, "Overrides the minimum Android SDK api level.")

	var migrateFastCmd = &cobra.Command{
		Use:   "fast [project-dir]",
		Short: "Migrates a FAST-CLI project to AIXFY.",
		Args:  cobra.MaximumNArgs(1),
		Run: func(cmd *cobra.Command, args []string) {
			lgr := services.NewLogger()
			cwd, _ := os.Getwd()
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

			projectDir := cwd
			if len(args) > 0 {
				projectDir = args[0]
			}

			migrator := NewMigrateCommand(fs, lgr, lib)
			os.Exit(migrator.RunFast(projectDir, inPlaceFlag, minSdkOverride))
		},
	}
	migrateFastCmd.Flags().BoolVarP(&inPlaceFlag, "in-place", "i", true, "Performs migration in-place, replacing fast.yml with aixfy.yml and backing up original folders into Fast-LegacySource.")
	migrateFastCmd.Flags().IntVarP(&minSdkOverride, "min-sdk", "m", 0, "Overrides the minimum Android SDK api level.")

	migrateCmd.AddCommand(migrateRushCmd, migrateTemplateCmd, migrateAI2Cmd, migrateFastCmd)

	rootCmd.AddCommand(buildCmd, cleanCmd, createCmd, depsCmd, upgradeCmd, migrateCmd)
}

func printLogo() {
	line1 := color.New(color.FgCyan, color.Bold).Sprint(`    ___    _         __`)
	line2 := color.New(color.FgCyan, color.Bold).Sprint(`   /   |  (_)  _  __/ /_  __`)
	line3 := color.New(color.FgBlue, color.Bold).Sprint(`  / /| | / /  | |/_/ __/ / / /`)
	line4 := color.New(color.FgBlue, color.Bold).Sprint(` / ___ |/ /  _>  </ /_/ /_/ /`)
	line5 := color.New(color.FgMagenta, color.Bold).Sprint(`/_/  |_/_/  /_/|_|\__/\__, /`)
	line6 := color.New(color.FgMagenta, color.Bold).Sprint(`                     /____/`)

	fmt.Println()
	fmt.Printf("  %s\n", line1)
	fmt.Printf("  %s\n", line2)
	fmt.Printf("  %s\n", line3)
	fmt.Printf("  %s\n", line4)
	fmt.Printf("  %s\n", line5)
	fmt.Printf("  %s\n", line6)
	fmt.Println(color.New(color.FgHiBlack).Sprint("  ◆═════════════════════════════════════════════════════◆"))
	fmt.Printf("  │ %s │\n", color.New(color.FgCyan, color.Bold).Sprintf("   AIXFY Extension Builder CLI - Version %-10s", utils.PackageVersion))
	fmt.Println(color.New(color.FgHiBlack).Sprint("  ◆═════════════════════════════════════════════════════◆"))
	fmt.Println()
}

func runInteractiveMenu(fs *services.FileService, lgr *services.Logger, lib *services.LibService) {
	hasConfig := false
	if _, err := os.Stat(fs.ConfigFile()); err == nil {
		hasConfig = true
	}

	var cfg *config.Config
	if hasConfig {
		cfg, _ = config.LoadConfig(fs.ConfigFile())
	}

	if cfg != nil {
		fmt.Println(color.New(color.FgHiBlack).Sprint("  ╭───────────────────────────────────────────────────╮"))
		fmt.Printf("  │ %-65s │\n", color.New(color.FgCyan, color.Bold).Sprint("📂 Project Summary"))
		fmt.Println(color.New(color.FgHiBlack).Sprint("  │ ─────────────────────────────────────────────────── │"))

		formatRow := func(label, val string, colorFn func(string) string) {
			lbl := "  • " + label + ": "
			rem := 45 - len(lbl)
			valPad := fmt.Sprintf("%-*s", rem, val)
			fmt.Printf("  │ %s%s │\n", color.New(color.FgHiBlack).Sprint("│  ")+color.New(color.FgHiBlack).Sprint(lbl), colorFn(valPad))
		}

		formatRow("Directory", filepath.Base(fs.Cwd), func(s string) string { return color.New(color.FgCyan, color.Bold).Sprint(s) })
		formatRow("Version", cfg.Version, func(s string) string { return color.GreenString(s) })
		formatRow("Min SDK", strconv.Itoa(cfg.MinSDK), func(s string) string { return color.MagentaString(s) })
		lang := "Java"
		if cfg.Kotlin.CompilerVersion != "" {
			lang = "Kotlin (" + cfg.Kotlin.CompilerVersion + ")"
		}
		formatRow("Language", lang, func(s string) string { return color.CyanString(s) })
		libCount := len(cfg.Dependencies) + len(cfg.ProvidedDependencies)
		formatRow("Libraries", strconv.Itoa(libCount)+" package(s)", func(s string) string { return color.BlueString(s) })

		obfuscation := "Disabled"
		if cfg.Proguard != nil && *cfg.Proguard {
			obfuscation = "Enabled"
		}
		formatRow("Obfuscation", obfuscation, func(s string) string {
			if strings.HasPrefix(s, "Enabled") {
				return color.GreenString(s)
			}
			return color.RedString(s)
		})

		fmt.Println(color.New(color.FgHiBlack).Sprint("  ╰───────────────────────────────────────────────────╯"))
	} else {
		fmt.Println(color.New(color.FgHiBlack).Sprint("  ╭───────────────────────────────────────────────────╮"))
		fmt.Printf("  │ %-65s │\n", color.New(color.FgYellow, color.Bold).Sprint("💡 Getting Started"))
		fmt.Println(color.New(color.FgHiBlack).Sprint("  │ ─────────────────────────────────────────────────── │"))
		fmt.Printf("  │ %-65s │\n", color.New(color.FgHiBlack).Sprint("  You are not currently in an AIXFY project folder."))
		fmt.Printf("  │ %-65s │\n", color.New(color.FgHiBlack).Sprint("  Select 'Create new extension project' to begin!"))
		fmt.Println(color.New(color.FgHiBlack).Sprint("  ╰───────────────────────────────────────────────────╯"))
	}
	fmt.Println()

	options := []string{
		"🛠️  Build extension project",
		"🧹  Clean build files and caches",
		"✨  Create new extension project",
		"📦  Work with project dependencies",
		"🚀  Upgrade AIXFY CLI",
		"📖  Show usage help",
		"❌  Exit",
	}

	fmt.Println("Select a command to execute:")
	for i, opt := range options {
		fmt.Printf("  [%d] %s\n", i+1, opt)
	}
	fmt.Println()

	reader := bufio.NewReader(os.Stdin)
	var choice int
	for {
		fmt.Print("Enter selection (1-7): ")
		input, _ := reader.ReadString('\n')
		input = strings.TrimSpace(input)
		val, err := strconv.Atoi(input)
		if err == nil && val >= 1 && val <= 7 {
			choice = val - 1
			break
		}
		fmt.Println(color.RedString("Invalid selection. Try again."))
	}

	switch choice {
	case 0: // Build
		fmt.Println("\nSelect build mode:")
		fmt.Println("  [1] ⚡ Standard Build")
		fmt.Println("  [2] 🔒 Optimized Build (shrinks & obfuscates using ProGuard)")
		var optChoice int
		for {
			fmt.Print("Enter selection (1-2): ")
			input, _ := reader.ReadString('\n')
			input = strings.TrimSpace(input)
			val, err := strconv.Atoi(input)
			if err == nil && val >= 1 && val <= 2 {
				optChoice = val - 1
				break
			}
		}

		fmt.Println("\nEnable verbose logging?")
		fmt.Println("  [1] No (standard logs)")
		fmt.Println("  [2] Yes (detailed/debug logs)")
		var verboseChoice int
		for {
			fmt.Print("Enter selection (1-2): ")
			input, _ := reader.ReadString('\n')
			input = strings.TrimSpace(input)
			val, err := strconv.Atoi(input)
			if err == nil && val >= 1 && val <= 2 {
				verboseChoice = val - 1
				break
			}
		}

		lgr.Debug = verboseChoice == 1
		builder := NewBuildCommand(fs, lgr, lib)
		os.Exit(builder.Run(optChoice == 1))

	case 1: // Clean
		cleaner := NewCleanCommand(fs, lgr)
		os.Exit(cleaner.Run())

	case 2: // Create
		fmt.Print("\nEnter your extension name: ")
		nameInput, _ := reader.ReadString('\n')
		name := strings.TrimSpace(nameInput)

		fmt.Print("Package name (e.g. com.example): ")
		pkgInput, _ := reader.ReadString('\n')
		pkg := strings.TrimSpace(pkgInput)

		fmt.Println("\nLanguage:")
		fmt.Println("  [1] Java")
		fmt.Println("  [2] Kotlin")
		var langChoice string
		for {
			fmt.Print("Enter selection (1-2): ")
			input, _ := reader.ReadString('\n')
			input = strings.TrimSpace(input)
			if input == "1" {
				langChoice = "Java"
				break
			} else if input == "2" {
				langChoice = "Kotlin"
				break
			}
		}

		fmt.Println("\nIDE Configuration:")
		fmt.Println("  [1] IntelliJ Idea")
		fmt.Println("  [2] Eclipse")
		fmt.Println("  [3] Both")
		var ideChoice int
		for {
			fmt.Print("Enter selection (1-3): ")
			input, _ := reader.ReadString('\n')
			input = strings.TrimSpace(input)
			val, err := strconv.Atoi(input)
			if err == nil && val >= 1 && val <= 3 {
				ideChoice = val - 1
				break
			}
		}

		scaffolder := NewCreateCommand(fs, lgr, lib)
		os.Exit(scaffolder.Run(name, pkg, langChoice, ideChoice))

	case 3: // Deps
		fmt.Println("\nChoose dependencies action:")
		fmt.Println("  [1] 🔄 Sync - Synchronize dependencies")
		fmt.Println("  [2] 🌳 Tree - Show dependency tree")
		var actionChoice int
		for {
			fmt.Print("Enter selection (1-2): ")
			input, _ := reader.ReadString('\n')
			input = strings.TrimSpace(input)
			if input == "1" || input == "2" {
				actionChoice, _ = strconv.Atoi(input)
				break
			}
		}

		deps := NewDepsCommand(fs, lgr, lib)
		if actionChoice == 1 {
			os.Exit(deps.RunSync(false, false, false))
		} else {
			os.Exit(deps.RunTree())
		}

	case 4: // Upgrade
		upgrader := NewUpgradeCommand(fs, lgr)
		os.Exit(upgrader.Run(false, ""))

	case 5: // Usage
		fmt.Println("\nRun the tool with individual commands to see specific options:")
		fmt.Println("  aixfy build --help")
		fmt.Println("  aixfy create --help")
		fmt.Println("  aixfy clean --help")
		fmt.Println("  aixfy deps --help")
		fmt.Println("  aixfy upgrade --help")

	case 6: // Exit
		fmt.Println(color.New(color.FgHiBlack).Sprint("Goodbye!"))
		os.Exit(0)
	}
}
