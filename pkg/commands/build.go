package commands

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"

	"github.com/fatih/color"
)

type BuildCommand struct {
	fs           *services.FileService
	lgr          *services.Logger
	lib          *services.LibService
	outputAix    string
	stopwatch    time.Time
	keepKotlin   bool
	keepManifest bool
	blocks       bool
	keepSvg      bool
}

func NewBuildCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *BuildCommand {
	return &BuildCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

func (bc *BuildCommand) Run(debugBuild, pgBuild, r8Build, zipOptimize, r8Dex, blocks, keepManifest, useGradle, useMaven bool, minSdk int, kt bool, shadowBlocks, keepSvg bool) int {
	bc.keepKotlin = kt
	bc.keepManifest = keepManifest
	bc.blocks = blocks
	bc.keepSvg = keepSvg

	bc.stopwatch = time.Now()
	bc.lgr.StartTask("Initializing build")

	cfg, err := config.LoadConfig(bc.fs.ConfigFile())
	if err != nil {
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	bc.lgr.StopTask(true)

	// Apply command line overrides
	if useGradle {
		cfg.Resolver = "gradle"
	} else if useMaven {
		cfg.Resolver = "maven"
	}
	if minSdk > 0 {
		cfg.MinSDK = minSdk
	}
	if shadowBlocks {
		cfg.ShadowBlocks = true
	}

	// Check if dependencies need sync
	needDevSync := bc.devDepsNeedSync(cfg)
	var extDeps []resolver.Artifact
	var needProjectSync bool
	if cfg != nil {
		extDeps, _ = bc.lib.ExtensionDependencies(cfg, false, true, true)
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		needProjectSync = dc.doProjectDepsNeedSync(cfg, extDeps)
	}

	if needDevSync || needProjectSync {
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		if code := dc.RunSync(false, false, false, useGradle, useMaven); code != 0 {
			bc.logFinalLine(false)
			return code
		}
	}

	bc.lgr.StartTask("Compiling sources")
	if err := bc.mergeManifests(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	if err := bc.compile(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

	bc.lgr.StartTask("Processing")
	componentsJson := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	buildInfosJson := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	if _, errC := os.Stat(componentsJson); os.IsNotExist(errC) {
		bc.lgr.Err("Unable to find components.json or component_build_infos.json")
		bc.lgr.Log("Make sure you have annotated your extension with @DesignerComponent annotation", color.GreenString("help "))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	if _, errB := os.Stat(buildInfosJson); os.IsNotExist(errB) {
		bc.lgr.Err("Unable to find components.json or component_build_infos.json")
		bc.lgr.Log("Make sure you have annotated your extension with @DesignerComponent annotation", color.GreenString("help "))
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}

	if err := bc.copyAssets(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyXmls(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	if err := bc.copyLicense(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	if cfg.AutoVersion {
		if err := bc.incrementComponentVersions(); err != nil {
			bc.catchAndStop(err)
			return 1
		}
	}

	if cfg.GenDocs {
		if err := bc.generateDocs(cfg); err != nil {
			bc.catchAndStop(err)
			return 1
		}
	}

	sourcesJarPath, err := bc.packageSourcesJar()
	if err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

	if bc.blocks {
		bc.lgr.StartTask("Generating blocks as PNGs")
		if err := bc.generateBlocklyImages(cfg); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	}

	if cfg.Deannonate {
		bc.lgr.StartTask("Removing annotations from sources")
		if err := bc.deannotateSources(sourcesJarPath, cfg); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	}

	if cfg.Desugar {
		bc.lgr.StartTask("Desugaring Java 8 language features")
		if err := bc.execDesugarer(sourcesJarPath, cfg); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	}

	bc.lgr.StartTask("Merging dependencies and compiled sources")
	artJarPath, err := bc.mergeToAndroidRuntimeJar(sourcesJarPath, cfg, zipOptimize)
	if err != nil {
		bc.catchAndStop(err)
		return 1
	}
	os.Remove(sourcesJarPath)
	bc.lgr.StopTask(true)

	runR8 := r8Build || r8Dex
	if !pgBuild && !r8Build && !r8Dex && cfg != nil {
		runR8 = cfg.R8
	}

	runProguard := pgBuild
	if !pgBuild && !r8Build && !r8Dex && cfg != nil && cfg.Proguard != nil {
		runProguard = *cfg.Proguard
	}

	if runR8 {
		bc.lgr.StartTask("Optimizing and obfuscating the bytecode using R8")
		if err := bc.execR8(cfg, artJarPath); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	} else if runProguard {
		bc.lgr.StartTask("Optimizing and obfuscating the bytecode using ProGuard")
		if err := bc.execProGuard(cfg, artJarPath); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)

		bc.lgr.StartTask("Generating DEX bytecode")
		if err := bc.execD8(cfg, artJarPath); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	} else {
		bc.lgr.StartTask("Generating DEX bytecode")
		if err := bc.execD8(cfg, artJarPath); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	}

	bc.lgr.StartTask("Packaging the extension")
	if err := bc.assemble(); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

	bc.logFinalLine(true)
	return 0
}

func (bc *BuildCommand) catchAndStop(err error) {
	if err != nil && err.Error() != "" {
		bc.lgr.Dbg(err.Error())
	}
	bc.lgr.StopTask(false)
	bc.logFinalLine(false)
}

func (bc *BuildCommand) logFinalLine(success bool) {
	elapsed := time.Since(bc.stopwatch).Seconds()
	timeStr := fmt.Sprintf("%.2fs", elapsed)

	if success {
		sizeStr := ""
		if bc.outputAix != "" {
			info, err := os.Stat(bc.outputAix)
			if err == nil {
				bytes := info.Size()
				if bytes > 1024*1024 {
					sizeStr = fmt.Sprintf(" (%.2f MB)", float64(bytes)/(1024*1024))
				} else {
					sizeStr = fmt.Sprintf(" (%.1f KB)", float64(bytes)/1024)
				}
			}
		}

		relPath, _ := filepath.Rel(bc.fs.Cwd, bc.outputAix)
		if relPath == "" {
			relPath = "out/*.aix"
		}

		bc.lgr.Log("")
		bc.lgr.Log(color.CyanString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("🎉            " + color.New(color.FgGreen, color.Bold).Sprint("BUILD SUCCESSFUL!"))
		bc.lgr.Log(color.CyanString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("📦 Output:  ") + color.BlueString(relPath) + color.New(color.FgHiBlack).Sprint(sizeStr))
		bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("⏱️  Time:    ") + color.MagentaString(timeStr))
		bc.lgr.Log(color.CyanString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("")
	} else {
		bc.lgr.Log("")
		bc.lgr.Log(color.RedString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("💥               " + color.New(color.FgRed, color.Bold).Sprint("BUILD FAILED"))
		bc.lgr.Log(color.RedString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("  " + color.YellowString("❌ Please check the error logs above."))
		bc.lgr.Log("  " + color.New(color.FgHiBlack).Sprint("⏱️  Time:    ") + color.MagentaString(timeStr))
		bc.lgr.Log(color.RedString("✨ ══════════════════════════════════════════════════ ✨"))
		bc.lgr.Log("")
	}
}

func (bc *BuildCommand) mergeManifests(cfg *config.Config) error {
	deps, err := bc.lib.ExtensionDependencies(cfg, false, false, true)
	if err != nil {
		return err
	}

	var manifests []string
	for _, art := range deps {
		if art.Scope == resolver.ScopeRuntime || art.Scope == resolver.ScopeCompile {
			if art.Packaging == "aar" {
				manifest := filepath.Join(filepath.Dir(art.ArtifactFile), strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile)), "AndroidManifest.xml")
				if _, err := os.Stat(manifest); err == nil {
					manifests = append(manifests, manifest)
				}
			}
		}
	}

	mainManifest := filepath.Join(bc.fs.SrcDir(), "AndroidManifest.xml")
	outputManifest := filepath.Join(bc.fs.BuildFilesDir(), "AndroidManifest.xml")

	if len(manifests) == 0 {
		bc.lgr.Dbg("No manifests found in dependencies; skipping manifest merge")
		os.Remove(outputManifest)
		return nil
	}

	// Always merge for now (clean compiles update check)
	bc.lgr.Info("Merging Android manifests...")

	classpathJars, err := bc.lib.ManifMergerJars()
	if err != nil {
		return err
	}
	androidJar, err := bc.lib.AndroidJarPath()
	if err != nil {
		return err
	}
	classpathJars = append(classpathJars, androidJar)

	args := []string{
		"-cp", strings.Join(classpathJars, getCpSeparator()),
		"com.android.manifmerger.Merger",
		"--main", mainManifest,
		"--libs", strings.Join(manifests, getCpSeparator()),
		"--property", fmt.Sprintf("MIN_SDK_VERSION=%d", cfg.MinSDK),
		"--out", outputManifest,
		"--log", "INFO",
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	return pr.RunExecutable(bc.javaExe(), args, []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	})
}

func (bc *BuildCommand) compile(cfg *config.Config) error {
	var javaFiles []string
	var ktFiles []string

	filepath.WalkDir(bc.fs.SrcDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if filepath.Ext(path) == ".java" {
				javaFiles = append(javaFiles, path)
			} else if filepath.Ext(path) == ".kt" {
				ktFiles = append(ktFiles, path)
			}
		}
		return nil
	})

	fileCount := len(javaFiles) + len(ktFiles)
	bc.lgr.Info(fmt.Sprintf("Picked %d source file(s)", fileCount))

	deps, err := bc.lib.ExtensionDependencies(cfg, true, true, true)
	if err != nil {
		return err
	}

	var compileClasspath []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range deps {
		idx[deps[i].Coordinate] = &deps[i]
	}

	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeProvided {
			jars := art.ClasspathJars(idx)
			for _, jar := range jars {
				if !seen[jar] && jar != "" {
					seen[jar] = true
					compileClasspath = append(compileClasspath, jar)
				}
			}
		}
	}
	compileClasspath = bc.deduplicateClasspathJars(compileClasspath)

	if cfg.Kotlin.Enabled {
		ktRuntimeJars, err := bc.lib.KotlinRuntimeJars(cfg.Kotlin.CompilerVersion)
		if err == nil {
			for _, jar := range ktRuntimeJars {
				if !seen[jar] && jar != "" {
					seen[jar] = true
					compileClasspath = append(compileClasspath, jar)
				}
			}
		} else {
			bc.lgr.Warn(fmt.Sprintf("Failed to resolve Kotlin runtime JARs for compilation: %v", err))
		}
	}

	if len(ktFiles) > 0 {
		if err := bc.compileKtFiles(compileClasspath, cfg.Kotlin.CompilerVersion, ktFiles); err != nil {
			return err
		}
	}

	if len(javaFiles) > 0 {
		if err := bc.compileJavaFiles(compileClasspath, cfg.Desugar, javaFiles); err != nil {
			return err
		}
	}

	return nil
}

func (bc *BuildCommand) compileJavaFiles(classpath []string, supportJava8 bool, files []string) error {
	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return err
	}

	javaVer := "1.7"
	if supportJava8 {
		javaVer = "1.8"
	}

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	// Pre-compile pass: compile classes without annotation processing so that custom OptionList enums
	// are available in the classloader for the annotation processor in the second pass.
	preArgsList := []string{
		"-source", javaVer,
		"-target", javaVer,
		"-encoding", "UTF8",
		"-d", bc.fs.BuildClassesDir(),
		"-cp", strings.Join(append(classpath, procClasspath), getCpSeparator()),
		"-proc:none",
		"-nowarn",
	}
	preArgsList = append(preArgsList, files...)

	preArgsFile := filepath.Join(bc.fs.BuildFilesDir(), "javac_pre.args")
	if err := writeArgsFile(preArgsFile, preArgsList); err != nil {
		return err
	}

	prPre := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	if err := prPre.RunExecutable(bc.javacExe(), []string{"@" + preArgsFile}, env); err != nil {
		return err
	}

	argsList := []string{
		"-source", javaVer,
		"-target", javaVer,
		"-encoding", "UTF8",
		"-d", bc.fs.BuildClassesDir(),
		"-cp", strings.Join(append(classpath, procClasspath), getCpSeparator()),
		"-processorpath", procClasspath,
	}
	argsList = append(argsList, files...)

	// Save args to file
	if err := writeArgsFile(bc.fs.JavacArgsFile(), argsList); err != nil {
		return err
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	return pr.RunExecutable(bc.javacExe(), []string{"@" + bc.fs.JavacArgsFile()}, env)
}

func (bc *BuildCommand) compileKtFiles(classpath []string, ktVer string, files []string) error {
	// Kapt compiler workaround
	kaptJars, err := bc.lib.KaptJars(ktVer)
	if err != nil || len(kaptJars) == 0 {
		return fmt.Errorf("kapt jar not resolved: %v", err)
	}
	kaptJar := kaptJars[0]
	duplicateKaptJar := filepath.Join(filepath.Dir(kaptJar), "kotlin-annotation-processing.jar")
	if filepath.Clean(kaptJar) != filepath.Clean(duplicateKaptJar) {
		copyFile(kaptJar, duplicateKaptJar)
	}

	toolsJarPath := ""
	jh, err := bc.fs.JavaHomeDir()
	if err == nil {
		tj := filepath.Join(jh, "lib", "tools.jar")
		if _, err := os.Stat(tj); err == nil {
			toolsJarPath = tj
		}
	}

	kotlincJars, err := bc.lib.KotlincJars(ktVer)
	if err != nil {
		return err
	}

	javaClasspath := append([]string{}, kotlincJars...)
	javaClasspath = append(javaClasspath, kaptJars...)
	if toolsJarPath != "" {
		javaClasspath = append(javaClasspath, toolsJarPath)
	}

	procClasspath, err := bc.lib.ProcessorJar()
	if err != nil {
		return err
	}

	kotlincArgs := []string{
		"-cp", strings.Join(append(classpath, procClasspath), getCpSeparator()),
		"-Kapt-classes=" + bc.fs.BuildKaptDir(),
		"-Kapt-sources=" + bc.fs.BuildKaptDir(),
		"-Kapt-stubs=" + bc.fs.BuildKaptDir(),
		"-Kapt-classpath=" + procClasspath,
		"-Kapt-mode=compile",
		"-Kapt-strip-metadata=true",
		"-Kapt-use-light-analysis=true",
		"-no-stdlib",
		"-d", bc.fs.BuildClassesDir(),
	}
	kotlincArgs = append(kotlincArgs, files...)

	argsFile := bc.fs.KotlincArgsFile()
	if err := writeArgsFile(argsFile, kotlincArgs); err != nil {
		return err
	}

	javaArgs := []string{
		"-cp", strings.Join(javaClasspath, getCpSeparator()),
		"org.jetbrains.kotlin.kapt.cli.KaptCli",
		"@" + argsFile,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	return pr.RunExecutable(bc.javaExe(), javaArgs, []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	})
}

func (bc *BuildCommand) packageSourcesJar() (string, error) {
	sourcesJarPath := filepath.Join(bc.fs.BuildRawDir(), "files", "sources.jar")
	os.MkdirAll(filepath.Dir(sourcesJarPath), 0755)

	out, err := os.Create(sourcesJarPath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	zw := zip.NewWriter(out)
	defer zw.Close()

	classesDir := bc.fs.BuildClassesDir()
	err = filepath.WalkDir(classesDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			ext := filepath.Ext(path)
			if ext == ".class" && !strings.Contains(path, "META-INF") {
				rel, _ := filepath.Rel(classesDir, path)
				rel = strings.ReplaceAll(rel, "\\", "/")

				w, err := zw.Create(rel)
				if err != nil {
					return err
				}

				f, err := os.Open(path)
				if err != nil {
					return err
				}
				defer f.Close()

				_, err = io.Copy(w, f)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return sourcesJarPath, nil
}

func (bc *BuildCommand) mergeToAndroidRuntimeJar(sourcesJarPath string, cfg *config.Config, zipOptimize bool) (string, error) {
	artJarPath := filepath.Join(bc.fs.BuildRawDir(), "files", "AndroidRuntime.jar")
	os.MkdirAll(filepath.Dir(artJarPath), 0755)

	out, err := os.Create(artJarPath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	// Determine compression method: use Deflate if -o flag set OR total jar size > 4MB
	compressMethod := zip.Store
	if zipOptimize {
		compressMethod = zip.Deflate
	} else {
		// Check total size of all dependency jars to decide dynamically
		depsForSize, _ := bc.lib.ExtensionDependencies(cfg, false, false, true)
		var totalSize int64
		for _, art := range depsForSize {
			if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeRuntime {
				if cJar, err := art.ClassesJar(); err == nil && cJar != "" {
					if fi, err := os.Stat(cJar); err == nil {
						totalSize += fi.Size()
					}
				}
			}
		}
		if totalSize > 4*1024*1024 {
			compressMethod = zip.Deflate
		}
	}

	zw := zip.NewWriter(out)
	defer zw.Close()

	// 1. Copy classes from sources.jar
	zr, err := zip.OpenReader(sourcesJarPath)
	if err != nil {
		return "", fmt.Errorf("failed to open sources jar: %w", err)
	}
	defer zr.Close()

	addedPaths := make(map[string]bool)

	for _, file := range zr.File {
		if file.FileInfo().IsDir() {
			continue
		}
		if strings.HasPrefix(file.Name, "META-INF") {
			if !bc.keepKotlin || !strings.Contains(strings.ToLower(file.Name), "kotlin") {
				continue
			}
		}
		if !strings.HasSuffix(file.Name, ".class") {
			continue
		}

		addedPaths[file.Name] = true
		hdr := &zip.FileHeader{
			Name:   file.Name,
			Method: compressMethod,
		}
		hdr.SetModTime(file.Modified)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return "", err
		}
		rc, err := file.Open()
		if err != nil {
			return "", err
		}
		_, err = io.Copy(w, rc)
		rc.Close()
		if err != nil {
			return "", err
		}
	}

	// 2. Merge dependencies
	deps, err := bc.lib.ExtensionDependencies(cfg, false, false, true)
	if err != nil {
		return "", err
	}

	var requiredJars []string
	for _, art := range deps {
		if art.Scope == resolver.ScopeCompile || art.Scope == resolver.ScopeRuntime {
			cJar, err := art.ClassesJar()
			if err == nil && cJar != "" {
				requiredJars = append(requiredJars, cJar)
			}
		}
	}

	if cfg.Kotlin.Enabled {
		ktRuntimeJars, err := bc.lib.KotlinRuntimeJars(cfg.Kotlin.CompilerVersion)
		if err == nil {
			for _, jar := range ktRuntimeJars {
				requiredJars = append(requiredJars, jar)
			}
		} else {
			bc.lgr.Warn(fmt.Sprintf("Failed to resolve Kotlin runtime JARs for merging: %v", err))
		}
	}

	if len(requiredJars) > 0 {
		bc.lgr.Info("Merging dependencies into a single JAR...")

		providedClasses := make(map[string]bool)
		if cfg.FilterMitClasses {
			provDeps, err := bc.lib.ProvidedDependencies(cfg)
			if err == nil {
				for _, art := range provDeps {
					artJar := art.ArtifactFile
					if artJar == "" {
						artJar, _ = art.ClassesJar()
					}
					if artJar != "" {
						if r, err := zip.OpenReader(artJar); err == nil {
							for _, f := range r.File {
								if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
									providedClasses[f.Name] = true
								}
							}
							r.Close()
						}
					}
				}
			}
		}

		for _, jarPath := range requiredJars {
			depZr, err := zip.OpenReader(jarPath)
			if err != nil {
				bc.lgr.Warn(fmt.Sprintf("Failed to read JAR: %s", jarPath))
				continue
			}

			for _, file := range depZr.File {
				if file.FileInfo().IsDir() {
					continue
				}
				if strings.HasPrefix(file.Name, "META-INF") {
					if !bc.keepKotlin || !strings.Contains(strings.ToLower(file.Name), "kotlin") {
						continue
					}
				}
				if !strings.HasSuffix(file.Name, ".class") {
					continue
				}

				if addedPaths[file.Name] {
					continue
				}
				if cfg.FilterMitClasses && providedClasses[file.Name] {
					bc.lgr.Dbg(fmt.Sprintf("Filtering out class already provided by AI2: %s", file.Name))
					continue
				}
				addedPaths[file.Name] = true

				hdr := &zip.FileHeader{
					Name:   file.Name,
					Method: compressMethod,
				}
				hdr.SetModTime(file.Modified)
				w, err := zw.CreateHeader(hdr)
				if err != nil {
					depZr.Close()
					return "", err
				}
				rc, err := file.Open()
				if err != nil {
					depZr.Close()
					return "", err
				}
				_, err = io.Copy(w, rc)
				rc.Close()
				if err != nil {
					depZr.Close()
					return "", err
				}
			}
			depZr.Close()
		}
	}

	return artJarPath, nil
}

func (bc *BuildCommand) execDesugarer(sourcesJarPath string, cfg *config.Config) error {
	outputJar := filepath.Join(bc.fs.BuildRawDir(), "files", "sources.dsgr.jar")

	jh, _ := bc.fs.JavaHomeDir()
	bootclasspath := filepath.Join(jh, "jmods", "java.base.jmod")
	if _, err := os.Stat(filepath.Join(jh, "jre", "lib", "rt.jar")); err == nil {
		bootclasspath = filepath.Join(jh, "jre", "lib", "rt.jar")
	}

	provided, _ := bc.lib.ProvidedDependencies(cfg)
	extDeps, _ := bc.lib.ExtensionDependencies(cfg, false, true, true)
	allDeps := append(provided, extDeps...)

	var classpathJars []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range allDeps {
		idx[allDeps[i].Coordinate] = &allDeps[i]
	}

	for _, art := range allDeps {
		jars := art.ClasspathJars(idx)
		for _, jar := range jars {
			if !seen[jar] && jar != "" {
				seen[jar] = true
				classpathJars = append(classpathJars, jar)
			}
		}
	}
	classpathJars = bc.deduplicateClasspathJars(classpathJars)

	desugarerArgs := []string{
		"--desugar_try_with_resources_if_needed",
		"--copy_bridges_from_classpath",
		"--bootclasspath_entry", getShortPath(bootclasspath),
		"--input", getShortPath(sourcesJarPath),
		"--output", getShortPath(outputJar),
	}
	for _, dep := range classpathJars {
		desugarerArgs = append(desugarerArgs, "--classpath_entry", getShortPath(dep))
	}
	desugarerArgs = append(desugarerArgs, "--min_sdk_version", fmt.Sprintf("%d", cfg.MinSDK))

	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "desugar.args")
	if err := writeArgsFile(argsFile, desugarerArgs); err != nil {
		return err
	}

	tempDumpDir, _ := os.MkdirTemp(bc.fs.BuildFilesDir(), "dump")
	defer os.RemoveAll(tempDumpDir)

	desugarJar, err := bc.lib.DesugarJar()
	if err != nil {
		return err
	}

	args := []string{}
	if bc.getJavaMajorVersion() >= 9 {
		args = append(args, "--add-opens", "java.base/java.lang.invoke=ALL-UNNAMED")
	}
	args = append(args,
		"-Djdk.internal.lambda.dumpProxyClasses="+tempDumpDir,
		"-cp", desugarJar,
		"com.google.devtools.build.android.desugar.Desugar",
		"@"+argsFile,
	)

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	if err := pr.RunExecutable(bc.javaExe(), args, nil); err != nil {
		return err
	}

	copyFile(outputJar, sourcesJarPath)
	os.Remove(outputJar)
	return nil
}

func (bc *BuildCommand) execProGuard(cfg *config.Config, artJarPath string) error {
	optimizedJar := filepath.Join(filepath.Dir(artJarPath), "AndroidRuntime.optimized.jar")

	pgJars, err := bc.lib.PgJars()
	if err != nil {
		return err
	}

	provided, _ := bc.lib.ProvidedDependencies(cfg)
	var libraryJars []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range provided {
		idx[provided[i].Coordinate] = &provided[i]
	}

	for _, art := range provided {
		jars := art.ClasspathJars(idx)
		for _, jar := range jars {
			if !seen[jar] && jar != "" {
				seen[jar] = true
				libraryJars = append(libraryJars, jar)
			}
		}
	}
	libraryJars = bc.deduplicateClasspathJars(libraryJars)
	libraryJars = bc.deduplicateStrictClasspathJars(libraryJars)

	androidJar, err := bc.lib.AndroidJarPath()
	if err != nil {
		return err
	}
	libraryJars = bc.filterJarsAgainstLibJar(libraryJars, androidJar)
	libraryJars = append([]string{androidJar}, libraryJars...)

	rules := bc.gatherProguardRules(cfg)
	tempRulesFile := filepath.Join(bc.fs.BuildFilesDir(), "proguard-rules-temp.pro")
	if err := os.WriteFile(tempRulesFile, []byte(strings.Join(rules, "\n")), 0644); err != nil {
		return err
	}
	defer os.Remove(tempRulesFile)

	args := []string{
		"-cp", strings.Join(pgJars, getCpSeparator()),
		"proguard.ProGuard",
		"-injars", artJarPath,
		"-outjars", optimizedJar,
		"-libraryjars", strings.Join(libraryJars, getCpSeparator()),
		"-include", tempRulesFile,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	if err := pr.RunExecutable(bc.javaExe(), args, nil); err != nil {
		return err
	}

	copyFile(optimizedJar, artJarPath)
	os.Remove(optimizedJar)
	return nil
}

func (bc *BuildCommand) execD8(cfg *config.Config, artJarPath string) error {
	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		return err
	}

	androidJar, err := bc.lib.AndroidJarPath()
	if err != nil {
		return err
	}

	args := []string{
		"-cp", r8Jar,
		"com.android.tools.r8.D8",
		"--min-api", fmt.Sprintf("%d", cfg.MinSDK),
		"--lib", androidJar,
		"--release",
	}
	if !cfg.Desugar {
		args = append(args, "--no-desugaring")
	}
	args = append(args,
		"--output", filepath.Join(bc.fs.BuildRawDir(), "classes.jar"),
		artJarPath,
	)

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	return pr.RunExecutable(bc.javaExe(), args, nil)
}

func (bc *BuildCommand) execR8(cfg *config.Config, artJarPath string) error {
	r8Jar, err := bc.lib.R8Jar()
	if err != nil {
		return err
	}

	androidJar, err := bc.lib.AndroidJarPath()
	if err != nil {
		return err
	}

	provided, _ := bc.lib.ProvidedDependencies(cfg)
	var libraryJars []string
	seen := make(map[string]bool)
	idx := make(map[string]*resolver.Artifact)
	for i := range provided {
		idx[provided[i].Coordinate] = &provided[i]
	}

	for _, art := range provided {
		jars := art.ClasspathJars(idx)
		for _, jar := range jars {
			if !seen[jar] && jar != "" {
				seen[jar] = true
				libraryJars = append(libraryJars, jar)
			}
		}
	}
	libraryJars = bc.deduplicateClasspathJars(libraryJars)
	libraryJars = bc.deduplicateStrictClasspathJars(libraryJars)
	libraryJars = bc.filterJarsAgainstLibJar(libraryJars, androidJar)

	rules := bc.gatherProguardRules(cfg)

	// Write rules to a temporary rules file
	tempRulesFile := filepath.Join(bc.fs.BuildFilesDir(), "r8-rules.pro")
	if err := os.WriteFile(tempRulesFile, []byte(strings.Join(rules, "\n")), 0644); err != nil {
		return err
	}
	defer os.Remove(tempRulesFile)

	classesJarOutput := filepath.Join(bc.fs.BuildRawDir(), "classes.jar")

	// Construct args
	r8Args := []string{
		"--lib", getShortPath(androidJar),
		"--release",
		"--min-api", fmt.Sprintf("%d", cfg.MinSDK),
	}
	if !cfg.Desugar {
		r8Args = append(r8Args, "--no-desugaring")
	}
	for _, cp := range libraryJars {
		r8Args = append(r8Args, "--classpath", getShortPath(cp))
	}
	r8Args = append(r8Args,
		"--output", getShortPath(classesJarOutput),
		"--pg-compat",
		"--pg-conf", getShortPath(tempRulesFile),
		getShortPath(artJarPath),
	)

	argsFile := filepath.Join(bc.fs.BuildFilesDir(), "r8.args")
	if err := writeArgsFile(argsFile, r8Args); err != nil {
		return err
	}
	defer os.Remove(argsFile)

	args := []string{
		"-cp", r8Jar,
		"com.android.tools.r8.R8",
		"@" + argsFile,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	return pr.RunExecutable(bc.javaExe(), args, nil)
}

func (bc *BuildCommand) assemble() error {
	componentsFile := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	bytes, err := os.ReadFile(componentsFile)
	if err != nil {
		return err
	}

	var comps []map[string]interface{}
	if err := json.Unmarshal(bytes, &comps); err != nil {
		return err
	}

	if len(comps) == 0 {
		return fmt.Errorf("no component metadata found in components.json")
	}

	fullType, ok := comps[0]["type"].(string)
	if !ok {
		return fmt.Errorf("component type is missing or invalid")
	}

	// package name is prefix (e.g. com.example.MyExtension -> com.example)
	idx := strings.LastIndex(fullType, ".")
	if idx == -1 {
		return fmt.Errorf("invalid package type format")
	}
	org := fullType[:idx]

	outDir := filepath.Join(bc.fs.Cwd, "out")
	os.MkdirAll(outDir, 0755)

	aixFile := filepath.Join(outDir, org+".aix")
	bc.outputAix = aixFile

	outFile, err := os.Create(aixFile)
	if err != nil {
		return err
	}
	var outFileClosed bool
	defer func() {
		if !outFileClosed {
			outFile.Close()
		}
	}()

	zw := zip.NewWriter(outFile)
	var zwClosed bool
	defer func() {
		if !zwClosed {
			zw.Close()
		}
	}()

	rawDir := bc.fs.BuildRawDir()
	err = filepath.WalkDir(rawDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(rawDir, path)
			rel = strings.ReplaceAll(rel, "\\", "/")

			// Store in subfolder matching package path inside zip
			zipPath := org + "/" + rel

			w, err := zw.Create(zipPath)
			if err != nil {
				return err
			}

			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()

			io.Copy(w, f)
		}
		return nil
	})

	zwClosed = true
	if closeErr := zw.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	outFileClosed = true
	if closeErr := outFile.Close(); closeErr != nil && err == nil {
		err = closeErr
	}

	if err == nil {
		bc.lgr.Info("Generated AIX file at " + color.BlueString(filepath.Base(aixFile)))

		// Update extension.txt size placeholder if it exists
		extTxtFile := filepath.Join(outDir, "extension.txt")
		if fi, statErr := os.Stat(extTxtFile); statErr == nil && !fi.IsDir() {
			if docBytes, readErr := os.ReadFile(extTxtFile); readErr == nil {
				docContent := string(docBytes)
				if aixFi, aixStatErr := os.Stat(aixFile); aixStatErr == nil {
					aixSize := aixFi.Size()
					var sizeStr string
					aixSizeKB := float64(aixSize) / 1024.0
					if aixSizeKB >= 1024.0 {
						sizeStr = fmt.Sprintf("%.2f MB", aixSizeKB/1024.0)
					} else {
						sizeStr = fmt.Sprintf("%.2f KB", aixSizeKB)
					}
					// Replace placeholder line
					placeholder := "💾 **Size:** :aix-size: KB"
					replacement := "💾 **Size:** " + sizeStr
					if strings.Contains(docContent, placeholder) {
						docContent = strings.Replace(docContent, placeholder, replacement, -1)
						_ = os.WriteFile(extTxtFile, []byte(docContent), 0644)
					}
				}
			}
		}
	}
	return err
}

func (bc *BuildCommand) javaExe() string {
	return bc.fs.JavaExe()
}

func (bc *BuildCommand) javacExe() string {
	return bc.fs.JavacExe()
}

func getCpSeparator() string {
	if runtime.GOOS == "windows" {
		return ";"
	}
	return ":"
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

func (bc *BuildCommand) copyAssets(cfg *config.Config) error {
	if len(cfg.Assets) == 0 {
		return nil
	}
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	assetsDestDir := filepath.Join(bc.fs.BuildRawDir(), "assets")
	os.MkdirAll(assetsDestDir, 0755)

	for _, el := range cfg.Assets {
		src := filepath.Join(assetsDir, el)
		dest := filepath.Join(assetsDestDir, el)
		if _, err := os.Stat(src); err == nil {
			if err := copyFile(src, dest); err != nil {
				return err
			}
		} else {
			return fmt.Errorf("asset %s does not exist", el)
		}
	}
	return nil
}

func (bc *BuildCommand) copyLicense(cfg *config.Config) error {
	if cfg.License == "" || strings.HasPrefix(cfg.License, "http://") || strings.HasPrefix(cfg.License, "https://") {
		return nil
	}
	src := filepath.Join(bc.fs.Cwd, cfg.License)
	destDir := filepath.Join(bc.fs.BuildRawDir(), "aiwebres")
	os.MkdirAll(destDir, 0755)
	dest := filepath.Join(destDir, "LICENSE")

	if _, err := os.Stat(src); err == nil {
		return copyFile(src, dest)
	}
	return nil
}

func (bc *BuildCommand) copyXmls(cfg *config.Config) error {
	if len(cfg.Xmls) == 0 {
		return nil
	}
	assetsDir := filepath.Join(bc.fs.Cwd, "assets")
	for _, el := range cfg.Xmls {
		src := filepath.Join(assetsDir, el)
		dest := filepath.Join(bc.fs.BuildRawDir(), el)
		if _, err := os.Stat(src); err == nil {
			if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
				return err
			}
			if err := copyFile(src, dest); err != nil {
				return err
			}
		} else {
			return fmt.Errorf("xml resource %s does not exist in assets directory", el)
		}
	}
	return nil
}

func (bc *BuildCommand) incrementComponentVersions() error {
	componentsFile := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	if _, err := os.Stat(componentsFile); os.IsNotExist(err) {
		return nil
	}

	bytes, err := os.ReadFile(componentsFile)
	if err != nil {
		return err
	}

	var comps []map[string]interface{}
	if err := json.Unmarshal(bytes, &comps); err != nil {
		return err
	}

	incrVersion := func(v interface{}) interface{} {
		switch val := v.(type) {
		case float64:
			return val + 1
		case int:
			return val + 1
		case string:
			if i, err := strconv.Atoi(val); err == nil {
				return strconv.Itoa(i + 1)
			}
		}
		return v
	}

	for _, comp := range comps {
		if v, ok := comp["version"]; ok {
			comp["version"] = incrVersion(v)
		}
	}

	updatedBytes, err := json.MarshalIndent(comps, "", "  ")
	if err != nil {
		return err
	}

	if err := os.WriteFile(componentsFile, updatedBytes, 0644); err != nil {
		return err
	}

	buildInfosFile := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	if _, err := os.Stat(buildInfosFile); err == nil {
		infoBytes, err := os.ReadFile(buildInfosFile)
		if err == nil {
			var buildInfos map[string]interface{}
			if err := json.Unmarshal(infoBytes, &buildInfos); err == nil {
				for _, infoVal := range buildInfos {
					if infoMap, ok := infoVal.(map[string]interface{}); ok {
						if v, ok := infoMap["version"]; ok {
							infoMap["version"] = incrVersion(v)
						}
					}
				}
				updatedInfoBytes, err := json.MarshalIndent(buildInfos, "", "  ")
				if err == nil {
					_ = os.WriteFile(buildInfosFile, updatedInfoBytes, 0644)
				}
			}
		}
	}

	return nil
}

func (bc *BuildCommand) deannotateSources(sourcesJarPath string, cfg *config.Config) error {
	desugarJar, err := bc.fs.ResolveFilePath("tools", "desugar.jar")
	if err != nil {
		return fmt.Errorf("failed to locate desugar.jar: %w", err)
	}

	deannotateCode := `import org.objectweb.asm.*;
import java.io.*;
import java.nio.file.*;
import java.util.zip.*;
import java.util.*;

public class Deannotate {
    private static final Set<String> STRIP_ANNOTATIONS = new HashSet<>(Arrays.asList(
        "Lcom/google/appinventor/components/annotations/Asset;",
        "Lcom/google/appinventor/components/annotations/IsColor;",
        "Lcom/google/appinventor/components/annotations/Shadow;",
        "Lcom/google/appinventor/components/annotations/DefaultValue;",
        "Lcom/google/appinventor/components/annotations/Options;",
        "Lcom/google/appinventor/components/annotations/DesignerComponent;",
        "Lcom/google/appinventor/components/annotations/Component;",
        "Lcom/google/appinventor/components/annotations/SimpleObject;",
        "Lcom/google/appinventor/components/annotations/DesignerProperty;",
        "Lcom/google/appinventor/components/annotations/Designer;",
        "Lcom/google/appinventor/components/annotations/SimpleProperty;",
        "Lcom/google/appinventor/components/annotations/Property;",
        "Lcom/google/appinventor/components/annotations/SimplePropertyCopier;",
        "Lcom/google/appinventor/components/annotations/SimpleFunction;",
        "Lcom/google/appinventor/components/annotations/Function;",
        "Lcom/google/appinventor/components/annotations/SimpleEvent;",
        "Lcom/google/appinventor/components/annotations/Event;",
        "Lcom/google/appinventor/components/annotations/PropertyCategory;",
        "Lcom/google/appinventor/components/common/ComponentCategory;",
        "Lcom/google/appinventor/components/common/ShadowType;",
        "Lcom/google/appinventor/components/common/DefaultValueType;",
        "Lcom/google/appinventor/components/common/PropertyTypeConstants;"
    ));

    public static void main(String[] args) throws Exception {
        Path jarPath = Paths.get(args[0]);
        boolean kotlinEnabled = Boolean.parseBoolean(args[1]);

        Path tempJarPath = jarPath.resolveSibling(jarPath.getFileName().toString().replace(".jar", "_temp.jar"));

        try (ZipInputStream zis = new ZipInputStream(new BufferedInputStream(Files.newInputStream(jarPath)));
             ZipOutputStream zos = new ZipOutputStream(new BufferedOutputStream(Files.newOutputStream(tempJarPath)))) {

            ZipEntry entry;
            byte[] buffer = new byte[4096];
            while ((entry = zis.getNextEntry()) != null) {
                String name = entry.getName();
                ZipEntry outEntry = new ZipEntry(name);
                outEntry.setTime(entry.getTime());
                zos.putNextEntry(outEntry);

                if (name.endsWith(".class")) {
                    ByteArrayOutputStream baos = new ByteArrayOutputStream();
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        baos.write(buffer, 0, len);
                    }
                    byte[] classBytes = baos.toByteArray();
                    byte[] modifiedBytes = deannotateClass(classBytes, kotlinEnabled);
                    zos.write(modifiedBytes);
                } else {
                    int len;
                    while ((len = zis.read(buffer)) != -1) {
                        zos.write(buffer, 0, len);
                    }
                }
                zos.closeEntry();
            }
        }

        Files.delete(jarPath);
        Files.move(tempJarPath, jarPath);
    }

    private static byte[] deannotateClass(byte[] classBytes, final boolean kotlinEnabled) {
        ClassReader cr = new ClassReader(classBytes);
        ClassWriter cw = new ClassWriter(0);

        ClassVisitor cv = new ClassVisitor(Opcodes.ASM9, cw) {
            private boolean shouldStrip(String desc) {
                if (kotlinEnabled) {
                    return desc.equals("Lcom/google/appinventor/components/annotations/SimpleObject;");
                }
                return STRIP_ANNOTATIONS.contains(desc);
            }

            @Override
            public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                if (shouldStrip(desc)) {
                    return null;
                }
                return super.visitAnnotation(desc, visible);
            }

            @Override
            public FieldVisitor visitField(int access, String name, String desc, String signature, Object value) {
                FieldVisitor fv = super.visitField(access, name, desc, signature, value);
                return new FieldVisitor(Opcodes.ASM9, fv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }
                };
            }

            @Override
            public MethodVisitor visitMethod(int access, String name, String desc, String signature, String[] exceptions) {
                MethodVisitor mv = super.visitMethod(access, name, desc, signature, exceptions);
                return new MethodVisitor(Opcodes.ASM9, mv) {
                    @Override
                    public AnnotationVisitor visitAnnotation(String desc, boolean visible) {
                        if (shouldStrip(desc)) {
                            return null;
                        }
                        return super.visitAnnotation(desc, visible);
                    }
                };
            }
        };

        cr.accept(cv, 0);
        return cw.toByteArray();
    }
}`

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "Deannotate.java")
	if err := os.WriteFile(javaFile, []byte(deannotateCode), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	args := []string{
		"-cp", desugarJar,
		javaFile,
		sourcesJarPath,
		strconv.FormatBool(cfg.Kotlin.Enabled),
	}

	return pr.RunExecutable(bc.javaExe(), args, env)
}

func (bc *BuildCommand) generateBlocklyImages(cfg *config.Config) error {
	fastJar, err := bc.fs.ResolveFilePath("tools", "fast.jar")
	if err != nil {
		return fmt.Errorf("failed to locate fast.jar: %w", err)
	}

	componentsJson := filepath.Join(bc.fs.BuildRawDir(), "components.json")

	generateBlocksCode := `import com.jewel.fast.repacked.BF;
import com.jewel.fast.repacked.cT;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.nio.charset.StandardCharsets;

public class GenerateBlocks {
    public static void main(String[] args) throws Exception {
        if (args.length < 4) {
            System.err.println("Usage: GenerateBlocks <componentsJson> <keepSvg> <projectDir> <shadowBlocks>");
            System.exit(1);
        }
        Path componentsJson = Paths.get(args[0]);
        boolean keepSvg = Boolean.parseBoolean(args[1]);
        Path projectDir = Paths.get(args[2]);
        boolean shadowBlocks = Boolean.parseBoolean(args[3]);
        
        String jsonContent = new String(Files.readAllBytes(componentsJson), StandardCharsets.UTF_8);
        BF bf = new BF(jsonContent);
        
        new cT(bf, keepSvg, projectDir, shadowBlocks);
    }
}`

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "GenerateBlocks.java")
	if err := os.WriteFile(javaFile, []byte(generateBlocksCode), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.lgr.ParseAndLog}
	args := []string{
		"-cp", fastJar,
		javaFile,
		componentsJson,
		strconv.FormatBool(bc.keepSvg),
		bc.fs.Cwd,
		strconv.FormatBool(cfg.ShadowBlocks),
	}

	return pr.RunExecutable(bc.javaExe(), args, env)
}

func (bc *BuildCommand) generateDocs(cfg *config.Config) error {
	componentsFile := filepath.Join(bc.fs.BuildRawDir(), "components.json")
	if _, err := os.Stat(componentsFile); os.IsNotExist(err) {
		return nil
	}

	bytes, err := os.ReadFile(componentsFile)
	if err != nil {
		return err
	}

	var comps []map[string]interface{}
	if err := json.Unmarshal(bytes, &comps); err != nil {
		return err
	}

	if len(comps) == 0 {
		return nil
	}

	fullType, _ := comps[0]["type"].(string)
	idx := strings.LastIndex(fullType, ".")
	if idx == -1 {
		return fmt.Errorf("invalid package type format")
	}
	packageName := fullType[:idx]

	outDir := filepath.Join(bc.fs.Cwd, "out")
	os.MkdirAll(outDir, 0755)
	docFile := filepath.Join(outDir, "extension.txt")

	var lines []string
	isMulti := len(comps) > 1

	getString := func(m map[string]interface{}, key string) string {
		if val, ok := m[key]; ok {
			if s, ok := val.(string); ok {
				return s
			}
		}
		return ""
	}

	getBool := func(m map[string]interface{}, key string) bool {
		if val, ok := m[key]; ok {
			if b, ok := val.(bool); ok {
				return b
			}
			if s, ok := val.(string); ok {
				return s == "true"
			}
		}
		return false
	}

	getList := func(m map[string]interface{}, key string) []interface{} {
		if val, ok := m[key]; ok {
			if lst, ok := val.([]interface{}); ok {
				return lst
			}
		}
		return nil
	}

	getMap := func(m map[string]interface{}, key string) map[string]interface{} {
		if val, ok := m[key]; ok {
			if mp, ok := val.(map[string]interface{}); ok {
				return mp
			}
		}
		return nil
	}

	enumMap := make(map[string][]string)
	addedEnums := make(map[string]bool)

	addEnumListToDoc := func(key string, optNames []string) string {
		enumMap[key] = optNames
		var formatted []string
		for _, name := range optNames {
			if strings.HasPrefix(name, "<del>") {
				formatted = append(formatted, name)
			} else {
				formatted = append(formatted, "`"+name+"`")
			}
		}
		return strings.Join(formatted, ", ")
	}

	addEnumHelper := func(param map[string]interface{}) string {
		helper := getMap(param, "helper")
		if helper != nil {
			helperType := getString(helper, "type")
			data := getMap(helper, "data")
			if data != nil {
				if helperType == "OPTION_LIST" {
					key := getString(data, "key")
					tag := getString(data, "tag")
					options := getList(data, "options")
					var optNames []string
					for _, optVal := range options {
						if optMap, ok := optVal.(map[string]interface{}); ok {
							optName := getString(optMap, "name")
							isDeprecated := getBool(optMap, "deprecated")
							if isDeprecated {
								optNames = append(optNames, "<del>"+optName+"</del>")
							} else {
								optNames = append(optNames, optName)
							}
						}
					}
					enumMap[tag] = optNames
					return key + " <small><mark>(helper blocks)</mark></small>"
				} else if helperType == "ASSET" {
					key := getString(data, "key")
					return key + " <small><mark>(asset blocks)</mark></small>"
				}
			}
		}
		return ""
	}

	trackParamFilter := func(param map[string]interface{}, paramName string) {
		helper := getMap(param, "helper")
		if helper != nil {
			data := getMap(helper, "data")
			if data != nil {
				filter := getList(data, "filter")
				if len(filter) > 0 {
					var fltNames []string
					for _, f := range filter {
						fltNames = append(fltNames, fmt.Sprintf("%v", f))
					}
					enumMap[paramName+"-"] = fltNames
				}
			}
		}
	}

	formatType := func(t string) string {
		if strings.HasSuffix(t, "Enum") && strings.Contains(t, ".helpers.") {
			lastDot := strings.LastIndex(t, ".")
			name := t[lastDot+1:]
			return name[:len(name)-4]
		}
		return t
	}

	p := 0
	formatParamTable := func(params []interface{}) []string {
		if len(params) == 0 {
			return nil
		}
		var tbl []string
		hasExample := false
		for _, pVal := range params {
			pMap, ok := pVal.(map[string]interface{})
			if !ok {
				continue
			}
			if getString(pMap, "shadowValue") != "" || getString(pMap, "isColor") != "" {
				hasExample = true
			}
		}

		if hasExample {
			tbl = append(tbl, "| Parameter | Type | Example")
			tbl = append(tbl, "| - | - | - |")
		} else {
			tbl = append(tbl, "| Parameter | Type")
			tbl = append(tbl, "| - | - |")
		}

		for _, pVal := range params {
			pMap, ok := pVal.(map[string]interface{})
			if !ok {
				continue
			}
			pName := getString(pMap, "name")
			pType := formatType(getString(pMap, "type"))
			helperStr := addEnumHelper(pMap)
			trackParamFilter(pMap, pName)

			displayType := pType
			if helperStr != "" {
				displayType = helperStr
			} else if getString(pMap, "isColor") != "" {
				displayType = "color"
			} else if getString(pMap, "shadowType") == "any" {
				displayType = "any"
			}

			if hasExample {
				example := getString(pMap, "shadowValue")
				if example == "" {
					example = getString(pMap, "isColor")
				}
				tbl = append(tbl, fmt.Sprintf("| %s | %s | %s", pName, displayType, example))
			} else {
				tbl = append(tbl, fmt.Sprintf("| %s | %s", pName, displayType))
			}
		}
		return tbl
	}

	appendComponentDetails := func(comp map[string]interface{}, compName string) {
		p++ // Increment header ID for components
		lines = append(lines, fmt.Sprintf("# <kbd>🧩 %s</kbd>", compName))
		if getString(comp, "helpString") != "" {
			lines = append(lines, getString(comp, "helpString"))
		}
		lines = append(lines, "")

		// Events
		events := getList(comp, "events")
		if len(events) > 0 {
			eventWord := "Event"
			if len(events) > 1 {
				eventWord = "Events"
			}
			p++
			lines = append(lines, fmt.Sprintf("## <kbd>%s:</kbd>", eventWord))
			lines = append(lines, fmt.Sprintf("**%s** has total %d %s.", compName, len(events), strings.ToLower(eventWord)))
			lines = append(lines, "")
			for idx, evVal := range events {
				ev := evVal.(map[string]interface{})
				evName := getString(ev, "name")
				isDep := getBool(ev, "deprecated")
				p++
				if isDep {
					lines = append(lines, fmt.Sprintf("### %d. <del>%s</del>", idx+1, evName))
				} else {
					lines = append(lines, fmt.Sprintf("### %d. %s", idx+1, evName))
				}
				if getString(ev, "description") != "" {
					lines = append(lines, getString(ev, "description"))
					lines = append(lines, "")
				} else {
					lines = append(lines, "")
				}

				tbl := formatParamTable(getList(ev, "params"))
				if len(tbl) > 0 {
					lines = append(lines, tbl...)
					lines = append(lines, "")
				}
			}
		}

		// Methods
		methods := getList(comp, "methods")
		if len(methods) > 0 {
			methodWord := "Method"
			if len(methods) > 1 {
				methodWord = "Methods"
			}
			p++
			lines = append(lines, fmt.Sprintf("## <kbd>%s:</kbd>", methodWord))
			lines = append(lines, fmt.Sprintf("**%s** has total %d %s.", compName, len(methods), strings.ToLower(methodWord)))
			lines = append(lines, "")
			for idx, mVal := range methods {
				m := mVal.(map[string]interface{})
				mName := getString(m, "name")
				isDep := getBool(m, "deprecated")
				p++
				if isDep {
					lines = append(lines, fmt.Sprintf("### %d. <del>%s</del>", idx+1, mName))
				} else {
					lines = append(lines, fmt.Sprintf("### %d. %s", idx+1, mName))
				}
				if getString(m, "description") != "" {
					lines = append(lines, getString(m, "description"))
					lines = append(lines, "")
				} else {
					lines = append(lines, "")
				}
				if getString(m, "returnType") != "" {
					lines = append(lines, fmt.Sprintf("* Return type: `%s`", formatType(getString(m, "returnType"))))
					lines = append(lines, "")
				}

				tbl := formatParamTable(getList(m, "params"))
				if len(tbl) > 0 {
					lines = append(lines, tbl...)
					lines = append(lines, "")
				}
			}
		}

		// Designer Properties
		properties := getList(comp, "properties")
		if len(properties) > 0 {
			p++
			lines = append(lines, "## <kbd>Designer:</kbd>")
			propWord := " designer property."
			if len(properties) > 1 {
				propWord = " designer properties."
			}
			lines = append(lines, fmt.Sprintf("**%s** has total %d%s", compName, len(properties), propWord))
			lines = append(lines, "")
			for idx, propVal := range properties {
				prop := propVal.(map[string]interface{})
				pName := getString(prop, "name")
				p++
				lines = append(lines, fmt.Sprintf("### %d. %s", idx+1, pName))
				lines = append(lines, "")
				lines = append(lines, fmt.Sprintf("* Input type: `%s`", getString(prop, "editorType")))
				
				defVal := getString(prop, "defaultValue")
				if defVal != "" {
					if strings.HasPrefix(defVal, "&") && len(defVal) > 4 {
						defVal = defVal[4:]
					}
					lines = append(lines, fmt.Sprintf("* Default value: `%s`", defVal))
				}

				if getString(prop, "editorType") == "choices" {
					args := getList(prop, "editorArgs")
					if len(args) > 0 {
						var argList []string
						for _, a := range args {
							argList = append(argList, fmt.Sprintf("`%v`", a))
						}
						lines = append(lines, fmt.Sprintf("* Arguments: %s", strings.Join(argList, ", ")))
					}
				}
				lines = append(lines, "")
			}
		}

		// Block Properties
		blockProperties := getList(comp, "blockProperties")
		if len(blockProperties) > 0 {
			countGetters := 0
			countSetters := 0
			for _, bpVal := range blockProperties {
				bp := bpVal.(map[string]interface{})
				rw := getString(bp, "rw")
				if rw != "invisible" {
					if rw == "read-write" || rw == "write-only" {
						countSetters++
					}
					if rw == "read-write" || rw == "read-only" {
						countGetters++
					}
				}
			}

			if countSetters > 0 {
				p++
				lines = append(lines, fmt.Sprintf("## <kbd>%s:</kbd>", "Setters"))
				setterWord := " setter property."
				if countSetters > 1 {
					setterWord = " setter properties."
				}
				lines = append(lines, fmt.Sprintf("**%s** has total %d%s", compName, countSetters, setterWord))
				lines = append(lines, "")
				sIdx := 0
				for _, bpVal := range blockProperties {
					bp := bpVal.(map[string]interface{})
					rw := getString(bp, "rw")
					if rw == "invisible" || (rw != "read-write" && rw != "write-only") {
						continue
					}
					sIdx++
					bpName := getString(bp, "name")
					isDep := getBool(bp, "deprecated")
					p++
					if isDep {
						lines = append(lines, fmt.Sprintf("### %d. <del>%s</del>", sIdx, bpName))
					} else {
						lines = append(lines, fmt.Sprintf("### %d. %s", sIdx, bpName))
					}
					if getString(bp, "description") != "" {
						lines = append(lines, getString(bp, "description"))
					}
					lines = append(lines, "")

					displayType := formatType(getString(bp, "type"))
					if getString(bp, "isColor") != "" {
						displayType = "color"
					} else if getString(bp, "shadowType") != "" && getString(bp, "shadowType") != "any" && getString(bp, "shadowType") != "getter" && getString(bp, "shadowType") != "method" && getString(bp, "shadowType") != "variable" {
						displayType = getString(bp, "shadowType")
					}
					lines = append(lines, fmt.Sprintf("* Input type: `%s`", displayType))

					helper := getMap(bp, "helper")
					if helper != nil {
						helperType := getString(helper, "type")
						data := getMap(helper, "data")
						if data != nil {
							if helperType == "ASSET" {
								lines = append(lines, "* Helper type: `asset`")
								filter := getList(data, "filter")
								if len(filter) > 0 {
									var fltList []string
									for _, f := range filter {
										fltList = append(fltList, fmt.Sprintf("`%v`", f))
									}
									lines = append(lines, fmt.Sprintf("* Acceptable types: %s", strings.Join(fltList, ", ")))
								}
							} else {
								key := getString(data, "key")
								lines = append(lines, fmt.Sprintf("* Helper type: `%s`", key))
								options := getList(data, "options")
								var optNames []string
								for _, optVal := range options {
									if optMap, ok := optVal.(map[string]interface{}); ok {
										optName := getString(optMap, "name")
										isDeprecated := getBool(optMap, "deprecated")
										if isDeprecated {
											optNames = append(optNames, "<del>"+optName+"</del>")
										} else {
											optNames = append(optNames, optName)
										}
									}
								}
								lines = append(lines, fmt.Sprintf("* Helper enums: %s", addEnumListToDoc(key, optNames)))
							}
						}
					}

					shVal := getString(bp, "shadowValue")
					if shVal != "" {
						shType := getString(bp, "shadowType")
						if shType != "getter" && shType != "method" && shType != "variable" {
							lines = append(lines, fmt.Sprintf("* Example value: `%s`", shVal))
						}
					}
					lines = append(lines, "")
				}
			}

			if countGetters > 0 {
				p++
				lines = append(lines, fmt.Sprintf("## <kbd>%s:</kbd>", "Getters"))
				getterWord := " getter property."
				if countGetters > 1 {
					getterWord = " getter properties."
				}
				lines = append(lines, fmt.Sprintf("**%s** has total %d%s", compName, countGetters, getterWord))
				lines = append(lines, "")
				gIdx := 0
				for _, bpVal := range blockProperties {
					bp := bpVal.(map[string]interface{})
					rw := getString(bp, "rw")
					if rw == "invisible" || (rw != "read-write" && rw != "read-only") {
						continue
					}
					gIdx++
					bpName := getString(bp, "name")
					isDep := getBool(bp, "deprecated")
					p++
					if isDep {
						lines = append(lines, fmt.Sprintf("### %d. <del>%s</del>", gIdx, bpName))
					} else {
						lines = append(lines, fmt.Sprintf("### %d. %s", gIdx, bpName))
					}
					if getString(bp, "description") != "" {
						lines = append(lines, getString(bp, "description"))
					}
					lines = append(lines, "")
					lines = append(lines, fmt.Sprintf("* Return type: `%s`", formatType(getString(bp, "type"))))
					lines = append(lines, "")
				}
			}
		}
	}

	if !isMulti {
		comp := comps[0]
		compName := getString(comp, "name")
		lines = append(lines, "<div align=\"center\">")
		lines = append(lines, fmt.Sprintf("<h1><kbd>🧩 %s</kbd></h1>", compName))
		lines = append(lines, "An extension for MIT App Inventor 2.<br>")
		if getString(comp, "helpString") != "" {
			lines = append(lines, getString(comp, "helpString"))
		}
		lines = append(lines, "</div>")
		lines = append(lines, "")
		p++ // specs header
		lines = append(lines, "## 📝 Specifications")
		lines = append(lines, "* **")
		lines = append(lines, fmt.Sprintf("📦 **Package:** %s", packageName))
		lines = append(lines, "💾 **Size:** :aix-size: KB")
		if getString(comp, "versionName") != "" {
			lines = append(lines, fmt.Sprintf("⚙️ **Version:** %s", getString(comp, "versionName")))
		}
		lines = append(lines, fmt.Sprintf("📱 **Minimum API Level:** %s", getString(comp, "androidMinSdk")))
		lines = append(lines, fmt.Sprintf("📅 **Updated On:** [date=%s timezone=\"%s\"]", time.Now().Format("2006-01-02"), time.Local.String()))
		if getString(comp, "helpUrl") != "" && strings.HasPrefix(getString(comp, "helpUrl"), "http") {
			lines = append(lines, fmt.Sprintf("🔗 **Help URL:** [Learn more](%s)", getString(comp, "helpUrl")))
		}
		if getString(comp, "licenseName") != "" && strings.HasPrefix(getString(comp, "licenseName"), "http") {
			lines = append(lines, fmt.Sprintf("⚖️ **License:** [Terms & Conditions](%s)", getString(comp, "licenseName")))
		}
		lines = append(lines, "💻 **Built & documented using:** [FAST](https://community.appinventor.mit.edu/t/fast-an-efficient-way-to-build-publish-extensions/129103?u=jewel) <small><mark>v6.6.0</mark></small>")
		lines = append(lines, "")
		appendComponentDetails(comp, compName)
	} else {
		var primaryComp map[string]interface{}
		primaryIdx := -1
		pkgParts := strings.Split(packageName, ".")
		lastPkgPart := pkgParts[len(pkgParts)-1]

		for idx, compVal := range comps {
			comp := compVal
			compName := getString(comp, "name")
			if strings.EqualFold(compName, lastPkgPart) {
				primaryComp = comp
				primaryIdx = idx
				break
			}
		}

		if primaryComp == nil {
			primaryComp = comps[0]
			primaryIdx = 0
		}

		primaryName := getString(primaryComp, "name")

		lines = append(lines, "<div align=\"center\" >")
		lines = append(lines, fmt.Sprintf("<h1><kbd>🏃‍♂️ %s</kbd></h1>", primaryName))
		lines = append(lines, "An extension for MIT App Inventor 2.")
		lines = append(lines, "</div>")
		lines = append(lines, "")
		p++ // specs header
		lines = append(lines, "## 📝 Specifications")
		lines = append(lines, "* **")
		lines = append(lines, fmt.Sprintf("📦 **Package:** %s", packageName))
		lines = append(lines, "💾 **Size:** :aix-size: KB")
		if getString(primaryComp, "versionName") != "" {
			lines = append(lines, fmt.Sprintf("⚙️ **Version:** %s", getString(primaryComp, "versionName")))
		}
		lines = append(lines, fmt.Sprintf("📱 **Minimum API Level:** %s", getString(primaryComp, "androidMinSdk")))
		lines = append(lines, fmt.Sprintf("📅 **Updated On:** [date=%s timezone=\"%s\"]", time.Now().Format("2006-01-02"), time.Local.String()))
		if getString(primaryComp, "helpUrl") != "" && strings.HasPrefix(getString(primaryComp, "helpUrl"), "http") {
			lines = append(lines, fmt.Sprintf("🔗 **Help URL:** [Learn more](%s)", getString(primaryComp, "helpUrl")))
		}
		if getString(primaryComp, "licenseName") != "" && strings.HasPrefix(getString(primaryComp, "licenseName"), "http") {
			lines = append(lines, fmt.Sprintf("⚖️ **License:** [Terms & Conditions](%s)", getString(primaryComp, "licenseName")))
		}
		lines = append(lines, "💻 **Built & documented using:** [FAST](https://community.appinventor.mit.edu/t/fast-an-efficient-way-to-build-publish-extensions/129103?u=jewel) <small><mark>v6.6.0</mark></small>")
		lines = append(lines, "* **")
		lines = append(lines, "")

		p++ // multi-components header
		lines = append(lines, "### 🤝 Multi-Components")
		
		for _, compVal := range comps {
			comp := compVal
			compName := getString(comp, "name")
			lines = append(lines, fmt.Sprintf("[#kbd]%s[#kbd]", compName))
		}
		lines = append(lines, "")

		compHeaderID := make(map[string]int)

		p++ // primary component h1
		compHeaderID[primaryName] = p
		appendComponentDetails(primaryComp, primaryName)

		for idx, compVal := range comps {
			if idx == primaryIdx {
				continue
			}
			comp := compVal
			compName := getString(comp, "name")
			p++ // component h1
			compHeaderID[compName] = p
			appendComponentDetails(comp, compName)
		}

		listIdx := 0
		for i, line := range lines {
			if strings.HasPrefix(line, "[#kbd]") && strings.HasSuffix(line, "[#kbd]") {
				compName := line[6 : len(line)-6]
				listIdx++
				savedP := compHeaderID[compName]
				lines[i] = fmt.Sprintf("%d. [%s](#kbd-%skbd-%d)", listIdx, compName, strings.ToLower(compName), savedP)
			}
		}
	}

	for tag, items := range enumMap {
		if !addedEnums[tag] {
			addedEnums[tag] = true
			var formattedItems []string
			for _, item := range items {
				if strings.HasPrefix(item, "<del>") {
					formattedItems = append(formattedItems, item)
				} else {
					formattedItems = append(formattedItems, "`"+item+"`")
				}
			}
			label := "Enums for"
			cleanTag := tag
			if strings.HasSuffix(tag, "-") {
				label = "Acceptable types for"
				cleanTag = tag[:len(tag)-1]
			}
			lines = append(lines, fmt.Sprintf("* %s **%s**: %s", label, cleanTag, strings.Join(formattedItems, ", ")))
		}
	}
	lines = append(lines, "")

	outputContent := strings.Join(lines, "\n")
	return os.WriteFile(docFile, []byte(outputContent), 0644)
}

func (bc *BuildCommand) devDepsNeedSync(cfg *config.Config) bool {
	if _, err1 := bc.lib.ProcessorJar(); err1 != nil {
		return true
	}
	if _, err2 := bc.lib.DesugarJar(); err2 != nil {
		return true
	}

	if cfg != nil && cfg.Kotlin.Enabled {
		ktVer := cfg.Kotlin.CompilerVersion
		if ktVer == "" {
			ktVer = "1.8.0"
		}
		compCoord := services.KotlinGroupId + ":kotlin-compiler-embeddable:" + ktVer
		kaptCoord := services.KotlinGroupId + ":kotlin-annotation-processing-embeddable:" + ktVer

		// Check runtime jars
		if _, err := bc.lib.KotlinRuntimeJars(ktVer); err != nil {
			return true
		}
		// Check compiler
		if art, err := bc.lib.BuildLibsBox.Get(compCoord); err != nil || art == nil {
			return true
		}
		// Check kapt
		if art, err := bc.lib.BuildLibsBox.Get(kaptCoord); err != nil || art == nil {
			return true
		}
	}

	return false
}

func writeArgsFile(path string, args []string) error {
	var lines []string
	for _, arg := range args {
		// Convert all backslashes to forward slashes to avoid escape sequence issues
		normalized := strings.ReplaceAll(arg, "\\", "/")

		if strings.Contains(normalized, " ") {
			// Double quote and escape double quotes
			escaped := strings.ReplaceAll(normalized, "\"", "\\\"")
			lines = append(lines, `"`+escaped+`"`)
		} else {
			lines = append(lines, normalized)
		}
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0644)
}

func (bc *BuildCommand) getJavaMajorVersion() int {
	cmd := exec.Command(bc.javaExe(), "-version")
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return 8
	}
	output := out.String()
	idx := strings.Index(output, "version \"")
	if idx == -1 {
		return 8
	}
	start := idx + len("version \"")
	end := strings.Index(output[start:], "\"")
	if end == -1 {
		return 8
	}
	verStr := output[start : start+end]
	if strings.HasPrefix(verStr, "1.") {
		parts := strings.Split(verStr, ".")
		if len(parts) > 1 {
			if v, err := strconv.Atoi(parts[1]); err == nil {
				return v
			}
		}
	} else {
		parts := strings.Split(verStr, ".")
		if len(parts) > 0 {
			if v, err := strconv.Atoi(parts[0]); err == nil {
				return v
			}
		}
	}
	return 8
}

func (bc *BuildCommand) deduplicateClasspathJars(jarPaths []string) []string {
	type JarInfo struct {
		path    string
		classes []string
	}

	var jars []JarInfo
	for _, path := range jarPaths {
		r, err := zip.OpenReader(path)
		if err != nil {
			jars = append(jars, JarInfo{path: path, classes: nil})
			continue
		}
		var classes []string
		for _, f := range r.File {
			if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
				classes = append(classes, f.Name)
			}
		}
		r.Close()
		jars = append(jars, JarInfo{path: path, classes: classes})
	}

	seenClasses := make(map[string]string)
	var finalJars []string

	for _, jar := range jars {
		if len(jar.classes) == 0 {
			finalJars = append(finalJars, jar.path)
			continue
		}

		dupCount := 0
		for _, cls := range jar.classes {
			if _, exists := seenClasses[cls]; exists {
				dupCount++
			}
		}

		overlap := float64(dupCount) / float64(len(jar.classes))
		if overlap > 0.9 {
			bc.lgr.Dbg(fmt.Sprintf("Filtering out duplicate classpath jar: %s (%.1f%% overlap with existing classpath)", filepath.Base(jar.path), overlap*100))
			continue
		}

		for _, cls := range jar.classes {
			seenClasses[cls] = jar.path
		}
		finalJars = append(finalJars, jar.path)
	}

	return finalJars
}

// deduplicateStrictClasspathJars is a strict version of deduplicateClasspathJars
// that removes any jar where even a single class already exists in a previously-seen jar.
// This is required for R8/ProGuard library classpaths where ANY duplicate class is fatal.
func (bc *BuildCommand) deduplicateStrictClasspathJars(jarPaths []string) []string {
	seenClasses := make(map[string]bool)
	var finalJars []string

	for _, path := range jarPaths {
		r, err := zip.OpenReader(path)
		if err != nil {
			finalJars = append(finalJars, path)
			continue
		}
		var classes []string
		for _, f := range r.File {
			if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
				classes = append(classes, f.Name)
			}
		}
		r.Close()

		if len(classes) == 0 {
			finalJars = append(finalJars, path)
			continue
		}

		hasDup := false
		for _, cls := range classes {
			if seenClasses[cls] {
				hasDup = true
				break
			}
		}
		if hasDup {
			bc.lgr.Dbg(fmt.Sprintf("Strict dedup: removing duplicate classpath jar: %s", filepath.Base(path)))
			continue
		}
		for _, cls := range classes {
			seenClasses[cls] = true
		}
		finalJars = append(finalJars, path)
	}
	return finalJars
}

// filterJarsAgainstLibJar removes from jarPaths any jar that contains classes
// already present in libJar (e.g. android.jar). R8 and ProGuard both reject
// duplicate class definitions across --lib and --classpath entries.
func (bc *BuildCommand) filterJarsAgainstLibJar(jarPaths []string, libJar string) []string {
	// Build the set of all class names in the lib jar
	libClasses := make(map[string]bool)
	if r, err := zip.OpenReader(libJar); err == nil {
		for _, f := range r.File {
			if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
				libClasses[f.Name] = true
			}
		}
		r.Close()
	}

	if len(libClasses) == 0 {
		return jarPaths
	}

	var result []string
	for _, path := range jarPaths {
		r, err := zip.OpenReader(path)
		if err != nil {
			result = append(result, path)
			continue
		}
		dupCount := 0
		total := 0
		for _, f := range r.File {
			if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
				total++
				if libClasses[f.Name] {
					dupCount++
				}
			}
		}
		r.Close()
		if total > 0 && float64(dupCount)/float64(total) > 0.1 {
			bc.lgr.Dbg(fmt.Sprintf("Removing classpath jar shadowed by lib jar: %s (%d/%d classes overlap with android.jar)", filepath.Base(path), dupCount, total))
			continue
		}
		result = append(result, path)
	}
	return result
}

func (bc *BuildCommand) getManifestClasses() []string {
	manifestPath := filepath.Join(bc.fs.BuildFilesDir(), "AndroidManifest.xml")
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil
	}

	type ManifestComponent struct {
		Name string `xml:"http://schemas.android.com/apk/res/android name,attr"`
	}
	type ManifestApplication struct {
		Activities []ManifestComponent `xml:"activity"`
		Services   []ManifestComponent `xml:"service"`
		Receivers  []ManifestComponent `xml:"receiver"`
		Providers  []ManifestComponent `xml:"provider"`
	}
	type ManifestXML struct {
		Application ManifestApplication `xml:"application"`
	}

	var m ManifestXML
	if err := xml.Unmarshal(data, &m); err != nil {
		return nil
	}

	var classes []string
	addClasses := func(components []ManifestComponent) {
		for _, c := range components {
			if c.Name != "" {
				classes = append(classes, c.Name)
			}
		}
	}
	addClasses(m.Application.Activities)
	addClasses(m.Application.Services)
	addClasses(m.Application.Receivers)
	addClasses(m.Application.Providers)

	return classes
}

func (bc *BuildCommand) gatherProguardRules(cfg *config.Config) []string {
	var rules []string
	rules = append(rules, "# Default rules provided by AIXFY")
	rules = append(rules, "-keep class * extends com.google.appinventor.components.runtime.AndroidNonvisibleComponent {")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "}")
	rules = append(rules, "-keep class * extends com.google.appinventor.components.runtime.AndroidViewComponent {")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "}")
	rules = append(rules, "-keepnames class * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keep class * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keepclassmembers enum * implements com.google.appinventor.components.common.OptionList {")
	rules = append(rules, "    enum *;")
	rules = append(rules, "    public protected *;")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keepclassmembers enum * {")
	rules = append(rules, "    public static **[] values();")
	rules = append(rules, "    public static ** valueOf(java.lang.String);")
	rules = append(rules, "}")
	rules = append(rules, "-keeppackagenames gnu.kawa**, gnu.expr**")
	rules = append(rules, "-dontwarn java.lang.invoke.LambdaMetafactory")
	rules = append(rules, "-dontwarn kotlin.**")
	rules = append(rules, "-dontwarn org.jetbrains.annotations.**")
	rules = append(rules, "-dontnote android.net.**,com.google.**,kotlin**,org.apache.**")
	rules = append(rules, "-dontnote proguard.configuration.ConfigurationLogger")
	rules = append(rules, "-dontnote com.google.devtools.build.android.desugar.runtime.ThrowableExtension")
	rules = append(rules, "-dontnote kotlin.reflect.TypesJVMKt")

	// Add local rules file from project if exists
	localRules := filepath.Join(bc.fs.SrcDir(), "proguard-rules.pro")
	if _, err := os.Stat(localRules); err == nil {
		content, _ := os.ReadFile(localRules)
		rules = append(rules, string(content))
	}

	// Add collected rules from AARs if collect_rules is enabled
	if cfg.CollectRules {
		deps, _ := bc.lib.ExtensionDependencies(cfg, false, false, true)
		for _, art := range deps {
			if art.Packaging == "aar" {
				ruleTxt := filepath.Join(filepath.Dir(art.ArtifactFile), strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile)), "proguard.txt")
				if _, err := os.Stat(ruleTxt); err == nil {
					content, _ := os.ReadFile(ruleTxt)
					rules = append(rules, string(content))
				}
			}
		}
	}

	if bc.keepManifest {
		manifestClasses := bc.getManifestClasses()
		if len(manifestClasses) > 0 {
			rules = append(rules, "# Manifest components kept using -m / --keep-manifest")
			for _, cls := range manifestClasses {
				rules = append(rules, fmt.Sprintf("-keep class %s { *; }", cls))
			}
		}
	}

	return rules
}

