package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"aixfy/pkg/config"
	"aixfy/pkg/utils"
)

// obfuscateStrings runs the embedded ASM pass (obfuscateStringsJava)
// over the sources jar in place: LDC string constants in the
// extension's own classes become decryptor calls, and the decryptor
// helper is injected. It runs after compile, deannotate and the
// desugarer, and before the merge — so the merged AndroidRuntime.jar
// (and the DEX) carry the obfuscated classes, while dependencies,
// which merge in later, are never touched. The single-file Java
// launch needs asm-9.11.1.jar on the classpath, like deannotateSources.
func (bc *BuildCommand) obfuscateStrings(sourcesJarPath string, cfg *config.Config) error {
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by obfuscate_strings): %w", err)
	}

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "ObfuscateStrings.java")
	if err := os.WriteFile(javaFile, []byte(obfuscateStringsJava), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	args := []string{
		"-cp", asmJar,
		javaFile,
		sourcesJarPath,
	}

	return pr.RunExecutable(bc.javaExe(), args, env)
}
