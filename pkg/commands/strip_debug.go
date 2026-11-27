package commands

import (
	"fmt"
	"os"
	"path/filepath"

	"aixfy/pkg/utils"
)

// stripKotlinMetadata runs the embedded ASM pass (stripDebugJava)
// in meta-only mode over a jar in place: the kotlin.Metadata
// annotation is dropped from every class except @Serializable
// ones, and not at all when kotlin-reflect is in the jar — debug
// attributes are left untouched. Run calls it on the merged jar
// BEFORE either shrinker, when Kotlin metadata is kept
// (keepKotlin): with the annotations gone before shrinking, the
// shrinkers cannot keep extra code alive through them either
// (ProGuard/R8 keep the Kotlin runtime classes the metadata
// references — ~50 stdlib classes in OneSignal — even though
// nothing at runtime reads the metadata). The post-shrink strip
// below then only has the debug attributes left to do on the R8
// path, and nothing at all left to do on the ProGuard path.
func (bc *BuildCommand) stripKotlinMetadata(jarPath string) error {
	return bc.runStripTool(jarPath, "meta-only")
}

// stripDebugAttributes runs the embedded ASM pass (stripDebugJava)
// over a jar in place: SourceFile, SourceDebugExtension,
// LineNumberTable, LocalVariableTable and LocalVariableTypeTable
// are removed from every class, and so is the kotlin.Metadata
// annotation — except on @Serializable classes, and not at all
// when kotlin-reflect is in the jar (see strip_debug_java.go for
// the why). Nothing else is touched. It runs on the R8 path,
// after execR8 installs the shrunk jar (and after the
// .kotlin_module restore, so the jar that ships is exactly the
// jar that was stripped). The ProGuard path does not run it: the
// pre-shrink strip above already removed the metadata, and
// ProGuard strips the debug attributes by default. The
// single-file Java launch needs asm-9.11.1.jar on the classpath,
// like obfuscateStrings.
func (bc *BuildCommand) stripDebugAttributes(jarPath string) error {
	return bc.runStripTool(jarPath)
}

func (bc *BuildCommand) runStripTool(jarPath string, extraArgs ...string) error {
	asmJar, err := bc.fs.ResolveFilePath("tools", "asm-9.11.1.jar")
	if err != nil {
		return fmt.Errorf("failed to locate asm-9.11.1.jar (needed by shrunk-jar stripping): %w", err)
	}
	// D-P2-8: ASM runs on the JVM classpath here — hash-check it
	// against the signed manifest.
	if err := verifyOwnJarFile(bc.fs, bc.lgr, asmJar); err != nil {
		return err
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
	args = append(args, extraArgs...)

	return pr.RunExecutable(bc.javaExe(), args, nil)
}
