package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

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
// launch needs asm-9.11.1.jar on the classpath, like deannotateSources —
// but the precompiled class below is what runs whenever it exists
// (it is the only form the Android JVM bridge supports).
func (bc *BuildCommand) obfuscateStrings(sourcesJarPath string, cfg *config.Config) error {
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by obfuscate_strings): %w", err)
	}
	// D-P2-8: ASM runs on the JVM classpath here — hash-check it
	// against the signed manifest.
	if err := verifyOwnJarFile(bc.fs, bc.lgr, asmJar); err != nil {
		return err
	}

	env := []string{
		"AIXFY_PROJECT_ROOT=" + bc.fs.Cwd,
		"AIXFY_VERSION=" + utils.PackageVersion,
		"AIXFY_BUILT_WITH=" + utils.BuiltWithString,
		"AIXFY_HOME=" + bc.fs.AIXFYHomeDir,
	}

	// Precompiled ObfuscateStrings
	// (tools/obfuscate-strings/ObfuscateStrings.class, built by
	// scripts/build-obfuscate-strings-class.sh from
	// aixfy-obfuscate-strings/ObfuscateStrings.java): running the
	// class is the only form the Android JVM bridge supports —
	// the old `java ObfuscateStrings.java` single-file launch
	// does not exist under the bridge (or on ART). The class is
	// also used on desktop when present: same source, same ASM,
	// same output. Only when the class is missing (a checkout
	// that predates it) does the build fall back to writing
	// ObfuscateStrings.java and launching it as a source file,
	// exactly as before.
	if classDir, err := bc.fs.ResolveFilePath("tools", "obfuscate-strings"); err == nil {
		if _, err := os.Stat(filepath.Join(classDir, "ObfuscateStrings.class")); err == nil {
			// R2-J1: the precompiled classes run as JVM code —
			// hash-check them against the signed tools manifest
			// before executing, like the ASM jar above.
			if err := bc.verifyObfuscateStringsClasses(classDir); err != nil {
				return err
			}
			pr := &utils.ProcessRunner{LogCallback: bc.logLine}
			cp := asmJar + string(filepath.ListSeparator) + classDir
			args := append(fastJVMArgs(),
				"-cp", cp,
				"ObfuscateStrings",
				sourcesJarPath,
			)
			return pr.RunExecutable(bc.javaExe(), args, env)
		}
	}

	// Android: the source-file fallback below cannot run under
	// the JVM bridge (`java File.java` source launch does not
	// exist there) — fail loudly naming the missing precompiled
	// class instead of dying cryptically inside the runner.
	if runtime.GOOS == "android" {
		return fmt.Errorf("tools/obfuscate-strings/ObfuscateStrings.class is missing — the Android bundle is incomplete (reinstall the app)")
	}

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "ObfuscateStrings.java")
	if err := os.WriteFile(javaFile, []byte(obfuscateStringsJava), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	args := append(fastJVMArgs(),
		"-cp", asmJar,
		javaFile,
		sourcesJarPath,
	)

	return pr.RunExecutable(bc.javaExe(), args, env)
}
