package commands

import (
	"archive/zip"
	"bytes"
	"encoding/json"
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
	fs        *services.FileService
	lgr       *services.Logger
	lib       *services.LibService
	outputAix string
	stopwatch time.Time
}

func NewBuildCommand(fs *services.FileService, lgr *services.Logger, lib *services.LibService) *BuildCommand {
	return &BuildCommand{
		fs:  fs,
		lgr: lgr,
		lib: lib,
	}
}

func (bc *BuildCommand) Run(optimize bool) int {
	bc.stopwatch = time.Now()
	bc.lgr.StartTask("Initializing build")

	cfg, err := config.LoadConfig(bc.fs.ConfigFile())
	if err != nil {
		bc.lgr.StopTask(false)
		bc.logFinalLine(false)
		return 1
	}
	bc.lgr.StopTask(true)

	// Check if dependencies need sync
	needDevSync := bc.devDepsNeedSync()
	var extDeps []resolver.Artifact
	var needProjectSync bool
	if cfg != nil {
		extDeps, _ = bc.lib.ExtensionDependencies(cfg, false, true, true)
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		needProjectSync = dc.doProjectDepsNeedSync(cfg, extDeps)
	}

	if needDevSync || needProjectSync {
		dc := NewDepsCommand(bc.fs, bc.lgr, bc.lib)
		if code := dc.RunSync(false, false, false); code != 0 {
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
	if err := bc.copyLicense(cfg); err != nil {
		bc.catchAndStop(err)
		return 1
	}

	artJarPath, err := bc.createArtJar(cfg)
	if err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

	if cfg.Desugar {
		bc.lgr.StartTask("Desugaring Java 8 language features")
		if err := bc.execDesugarer(artJarPath, cfg); err != nil {
			bc.catchAndStop(err)
			return 1
		}
		bc.lgr.StopTask(true)
	}

	if optimize {
		runProguard := true
		if cfg != nil && cfg.Proguard != nil {
			runProguard = *cfg.Proguard
		}

		if runProguard {
			bc.lgr.StartTask("Optimizing and obfuscating the bytecode")
			if err := bc.execProGuard(cfg, artJarPath); err != nil {
				bc.catchAndStop(err)
				return 1
			}
			bc.lgr.StopTask(true)
		} else {
			bc.lgr.Info("Obfuscation requested but ProGuard is disabled in configuration (proguard: false). Skipping ProGuard step.")
		}
	}

	bc.lgr.StartTask("Generating DEX bytecode")
	if err := bc.execD8(cfg, artJarPath); err != nil {
		bc.catchAndStop(err)
		return 1
	}
	bc.lgr.StopTask(true)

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

func (bc *BuildCommand) createArtJar(cfg *config.Config) (string, error) {
	artJarPath := filepath.Join(bc.fs.BuildRawDir(), "files", "AndroidRuntime.jar")
	os.MkdirAll(filepath.Dir(artJarPath), 0755)

	out, err := os.Create(artJarPath)
	if err != nil {
		return "", err
	}
	defer out.Close()

	zw := zip.NewWriter(out)
	defer zw.Close()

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

	if len(requiredJars) > 0 {
		bc.lgr.Info("Merging dependencies into a single JAR...")
		addedPaths := make(map[string]bool)

		for _, jarPath := range requiredJars {
			zr, err := zip.OpenReader(jarPath)
			if err != nil {
				bc.lgr.Warn(fmt.Sprintf("Failed to read JAR: %s", jarPath))
				continue
			}

			for _, file := range zr.File {
				if file.FileInfo().IsDir() {
					continue
				}
				if strings.HasPrefix(file.Name, "META-INF") {
					continue
				}
				if !strings.HasSuffix(file.Name, ".class") {
					continue
				}

				if addedPaths[file.Name] {
					continue
				}
				addedPaths[file.Name] = true

				w, err := zw.Create(file.Name)
				if err != nil {
					zr.Close()
					return "", err
				}
				rc, err := file.Open()
				if err != nil {
					zr.Close()
					return "", err
				}
				io.Copy(w, rc)
				rc.Close()
			}
			zr.Close()
		}
	}

	// Add compiled local classes
	classesDir := bc.fs.BuildClassesDir()
	filepath.WalkDir(classesDir, func(path string, d os.DirEntry, err error) error {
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

				io.Copy(w, f)
			}
		}
		return nil
	})

	return artJarPath, nil
}

func (bc *BuildCommand) execDesugarer(artJarPath string, cfg *config.Config) error {
	outputJar := filepath.Join(bc.fs.BuildRawDir(), "files", "AndroidRuntime.dsgr.jar")

	jh, _ := bc.fs.JavaHomeDir()
	bootclasspath := filepath.Join(jh, "jmods", "java.base.jmod")
	if _, err := os.Stat(filepath.Join(jh, "jre", "lib", "rt.jar")); err == nil {
		bootclasspath = filepath.Join(jh, "jre", "lib", "rt.jar")
	}

	provided, _ := bc.lib.ProvidedDependencies(cfg)
	var classpathJars []string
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
				classpathJars = append(classpathJars, jar)
			}
		}
	}

	desugarerArgs := []string{
		"--desugar_try_with_resources_if_needed",
		"--copy_bridges_from_classpath",
		"--bootclasspath_entry", getShortPath(bootclasspath),
		"--input", getShortPath(artJarPath),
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

	copyFile(outputJar, artJarPath)
	os.Remove(outputJar)
	return nil
}

func (bc *BuildCommand) execProGuard(cfg *config.Config, artJarPath string) error {
	rulesFile := filepath.Join(bc.fs.SrcDir(), "proguard-rules.pro")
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

	args := []string{
		"-cp", strings.Join(pgJars, getCpSeparator()),
		"proguard.ProGuard",
		"-injars", artJarPath,
		"-outjars", optimizedJar,
		"-libraryjars", strings.Join(libraryJars, getCpSeparator()),
	}

	// Append dependencies proguard.txt rules from AARs
	deps, _ := bc.lib.ExtensionDependencies(cfg, false, false, true)
	for _, art := range deps {
		if art.Packaging == "aar" {
			ruleTxt := filepath.Join(filepath.Dir(art.ArtifactFile), strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile)), "proguard.txt")
			if _, err := os.Stat(ruleTxt); err == nil {
				args = append(args, "-include", ruleTxt)
			}
		}
	}

	args = append(args, "@"+rulesFile)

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
		"--no-desugaring",
		"--output", filepath.Join(bc.fs.BuildRawDir(), "classes.jar"),
		artJarPath,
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
	defer outFile.Close()

	zw := zip.NewWriter(outFile)
	defer zw.Close()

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

	if err == nil {
		bc.lgr.Info("Generated AIX file at " + color.BlueString(filepath.Base(aixFile)))
	}
	return err
}

func (bc *BuildCommand) javaExe() string {
	jh := os.Getenv("JAVA_HOME")
	if jh != "" {
		return filepath.Join(jh, "bin", "java")
	}
	return "java"
}

func (bc *BuildCommand) javacExe() string {
	jh := os.Getenv("JAVA_HOME")
	if jh != "" {
		return filepath.Join(jh, "bin", "javac")
	}
	return "javac"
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

func (bc *BuildCommand) devDepsNeedSync() bool {
	if _, err1 := bc.lib.ProcessorJar(); err1 == nil {
		if _, err2 := bc.lib.DesugarJar(); err2 == nil {
			return false
		}
	}
	ai2RuntimeCoord := "io.github.RiadDeveloper.AIXFY:runtime:" + utils.Ai2RuntimeVersion
	art, err := bc.lib.Ai2ProvidedDepsBox.Get(ai2RuntimeCoord)
	if err != nil || art == nil {
		return true
	}
	art2, err := bc.lib.BuildLibsBox.Get(services.AIXFYApCoord)
	if err != nil || art2 == nil {
		return true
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
