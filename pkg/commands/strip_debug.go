package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"aixfy/pkg/utils"
)

// stripDebugAttributes runs the embedded ASM pass (stripDebugJava)
// over a jar in place: SourceFile, SourceDebugExtension,
// LineNumberTable, LocalVariableTable and LocalVariableTypeTable
// are removed from every class, and nothing else is touched. It runs only on the
// R8 path, after execR8 installs the shrunk jar (and after the
// .kotlin_module restore, so the jar that ships is exactly the
// jar that was stripped). The single-file Java launch needs
// asm-9.11.1.jar on the classpath, like obfuscateStrings.
func (bc *BuildCommand) stripDebugAttributes(jarPath string) error {
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by R8 debug-attribute stripping): %w", err)
	}

	javaFile := filepath.Join(bc.fs.BuildFilesDir(), "StripDebug.java")
	if err := os.WriteFile(javaFile, []byte(stripDebugJava), 0644); err != nil {
		return err
	}
	defer os.Remove(javaFile)

	pr := &utils.ProcessRunner{LogCallback: bc.logLine}
	args := []string{
		"-cp", asmJar,
		javaFile,
		jarPath,
	}

	return pr.RunExecutable(bc.javaExe(), args, nil)
}
