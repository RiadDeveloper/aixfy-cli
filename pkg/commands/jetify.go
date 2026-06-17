package commands

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/services"

	"github.com/fatih/color"
)

type JetifyCommand struct {
	fs  *services.FileService
	lgr *services.Logger
	lib *services.LibService
}

func NewJetifyCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *JetifyCommand {
	return &JetifyCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

func (j *JetifyCommand) Run(useGradle, useMaven bool) int {
	cfg, err := config.LoadConfig(j.fs.ConfigFile())
	if err != nil {
		j.lgr.Err(fmt.Sprintf("aixfy.yml is absent at: %s", j.fs.ConfigFile()))
		return 1
	}

	if useGradle {
		cfg.Resolver = "gradle"
	} else if useMaven {
		cfg.Resolver = "maven"
	}

	jetifierJar, err := j.lib.JetifierJar()
	if err != nil {
		j.lgr.Err(fmt.Sprintf("jetifier library is absent: %v", err))
		return 1
	}

	// 1. Gather files inside deps/ directory
	var filesToJetify []string
	depsDir := filepath.Join(j.fs.Cwd, "deps")
	if _, err := os.Stat(depsDir); err == nil {
		filepath.Walk(depsDir, func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && (strings.HasSuffix(path, ".jar") || strings.HasSuffix(path, ".aar")) {
				filesToJetify = append(filesToJetify, path)
			}
			return nil
		})
	}

	// 2. Gather files inside .aixfy/aars/compile and .aixfy/aars/runtime
	aarsCompileDir := filepath.Join(j.fs.Cwd, ".aixfy", "aars", "compile")
	if _, err := os.Stat(aarsCompileDir); err == nil {
		filepath.Walk(aarsCompileDir, func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && (strings.HasSuffix(path, ".jar") || strings.HasSuffix(path, ".aar")) {
				filesToJetify = append(filesToJetify, path)
			}
			return nil
		})
	}
	aarsRuntimeDir := filepath.Join(j.fs.Cwd, ".aixfy", "aars", "runtime")
	if _, err := os.Stat(aarsRuntimeDir); err == nil {
		filepath.Walk(aarsRuntimeDir, func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() && (strings.HasSuffix(path, ".jar") || strings.HasSuffix(path, ".aar")) {
				filesToJetify = append(filesToJetify, path)
			}
			return nil
		})
	}

	// 3. Gather resolved dependencies from cache
	extDeps, err := j.lib.ExtensionDependencies(cfg, false, true, true)
	if err == nil {
		for _, art := range extDeps {
			if art.ArtifactFile != "" {
				if _, err := os.Stat(art.ArtifactFile); err == nil {
					filesToJetify = append(filesToJetify, art.ArtifactFile)
				}
			}
		}
	}

	// Remove duplicates
	uniqueFiles := make(map[string]bool)
	var finalFiles []string
	for _, f := range filesToJetify {
		if !uniqueFiles[f] {
			uniqueFiles[f] = true
			finalFiles = append(finalFiles, f)
		}
	}

	if len(finalFiles) > 0 {
		j.lgr.Info(fmt.Sprintf("- Jetifying total %d dependencies", len(finalFiles)))
	} else {
		j.lgr.Info("No dependencies found to jetify.")
		return 0
	}

	javaExe := "java"
	if jh := os.Getenv("JAVA_HOME"); jh != "" {
		javaExe = filepath.Join(jh, "bin", "java")
	}

	// Jetify each file
	for _, f := range finalFiles {
		j.lgr.Info(fmt.Sprintf("  %s ...", filepath.Base(f)))

		args := []string{"-jar", jetifierJar, "-i", f, "-o", f}
		cmd := exec.Command(javaExe, args...)
		
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			j.lgr.Err(fmt.Sprintf("Failed to get stdout pipe: %v", err))
			return 1
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			j.lgr.Err(fmt.Sprintf("Failed to get stderr pipe: %v", err))
			return 1
		}

		if err := cmd.Start(); err != nil {
			j.lgr.Err(fmt.Sprintf("Failed to start Jetifier: %v", err))
			return 1
		}

		// Read output in goroutines
		go func() {
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				line := scanner.Text()
				if !strings.Contains(line, "You don't need to run Jetifier") {
					j.lgr.Warn("  - " + line)
				}
			}
			if err := scanner.Err(); err != nil {
				j.lgr.Err(fmt.Sprintf("  - Error reading stdout: %v", err))
			}
		}()

		go func() {
			scanner := bufio.NewScanner(stderr)
			for scanner.Scan() {
				line := scanner.Text()
				if !strings.Contains(line, "You don't need to run Jetifier") {
					j.lgr.Err("  - " + line)
				}
			}
			if err := scanner.Err(); err != nil {
				j.lgr.Err(fmt.Sprintf("  - Error reading stderr: %v", err))
			}
		}()

		if err := cmd.Wait(); err != nil {
			j.lgr.Err(fmt.Sprintf("Jetifier execution is failure for: %s. Error: %v", f, err))
			return 1
		}
	}

	j.lgr.Info(color.GreenString("JETIFY SUCCESSFUL"))
	return 0
}
