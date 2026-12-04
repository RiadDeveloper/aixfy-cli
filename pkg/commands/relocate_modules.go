package commands

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// dropStaleKotlinModules removes the .kotlin_module entries from a
// relocated jar whose bytes name a package whose classes were
// relocated (A4-L4). The relocator rewrites class names everywhere
// they matter — bytecode, string constants, META-INF/services —
// but a .kotlin_module file is binary Kotlin module metadata: per
// package fragment it lists the module's top-level declarations
// with their (pre-relocation) class names, so after relocation
// those names point at classes that no longer exist under them.
// A7-L4: the readers that use those names are the Kotlin compiler
// and IDEs, which read .kotlin_module files when the jar is on a
// compile classpath — NOT kotlin-reflect at runtime. No class in
// kotlin-reflect 1.9.20 or 2.4.21 (or the merged stdlib) contains
// the literal ".kotlin_module" or "ModuleMapping", so no code path
// in the shipped stack can open one; reflect resolves top-level
// declarations through the facade classes' @Metadata directly
// (verified live: deleting every .kotlin_module file leaves
// reflect output byte-identical). The drop therefore keeps the
// jar consistent for the compiler/IDE view, not for a runtime
// reader: a stale module would point those readers at classes
// that no longer exist under those names. Rewriting the payload
// would need a protobuf implementation of the module format;
// instead the stale entries are dropped with a loud warning
// naming the module and the package, so tools reading the module
// see "no module" instead of a stale one.
// The declarations themselves stay callable as plain classes; only
// lookup through the module finds nothing.
//
// relocatedClasses are the internal class names the relocation
// moved (com/example/lib/Foo). A module names a package, never a
// single class — the format stores the package as one dotted
// string (kotlin.collections) and the file-facade simple names
// separately — so the check is per package: a module is stale when
// its bytes contain the dotted name of any relocated class's
// package (a subpackage counts: its classes moved too). A module
// for an untouched package is kept, and so is the extension's own
// module (its classes are never relocated). The jar is rewritten
// only when at least one module is dropped; otherwise it is left
// byte-identical. warn is called once per dropped module.
func dropStaleKotlinModules(jarPath string, relocatedClasses map[string]bool, warn func(string)) ([]string, error) {
	return dropStaleKotlinModulesNamed(jarPath, relocatedClasses, warn, func(name string, pkgs []string) string {
		return fmt.Sprintf("Dropping stale Kotlin module %s from the relocated jar: it names relocated package(s) %s, whose classes moved — a Kotlin compiler or IDE reading this jar would resolve the module's top-level declarations to classes that no longer exist under those names; the declarations stay callable as plain classes, but lookup through the module will find nothing", name, strings.Join(pkgs, ", "))
	})
}

// dropStaleKotlinModulesAfterShrink is the same drop for the
// shrinker paths (A5-L2): the .kotlin_module files restored after
// R8/ProGuard ran name the classes the shrinker renamed or removed.
// movedClasses are the pre-shrink internal class names that are no
// longer in the jar under those names (renamed or removed — the
// module cannot tell them apart, and both make its names stale).
// The warning names the shrinker instead of a relocation, so a
// build log never claims a relocation moved the classes.
func dropStaleKotlinModulesAfterShrink(jarPath string, movedClasses map[string]bool, shrinker string, warn func(string)) ([]string, error) {
	return dropStaleKotlinModulesNamed(jarPath, movedClasses, warn, func(name string, pkgs []string) string {
		return fmt.Sprintf("Dropping stale Kotlin module %s from the shrunk jar: it names package(s) %s, whose classes %s renamed or removed — a Kotlin compiler or IDE reading this jar would resolve the module's top-level declarations to classes that no longer exist under those names; the declarations stay callable as plain classes, but lookup through the module will find nothing", name, strings.Join(pkgs, ", "), shrinker)
	})
}

// dropStaleKotlinModulesNamed is the shared core of the two drops
// above: it removes the .kotlin_module entries from a jar whose
// bytes name a package whose classes moved, and warns once per
// dropped module with the caller-supplied wording.
func dropStaleKotlinModulesNamed(jarPath string, movedClasses map[string]bool, warn func(string), warnMsg func(name string, pkgs []string) string) ([]string, error) {
	packages := make(map[string]bool)
	for cls := range movedClasses {
		if i := strings.LastIndex(cls, "/"); i > 0 {
			packages[strings.ReplaceAll(cls[:i], "/", ".")] = true
		}
	}
	if len(packages) == 0 {
		return nil, nil
	}

	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	// Decide the drops first, reading only the module entries: a
	// no-drop jar must be left byte-identical, so nothing is
	// written until a stale module is found.
	var dropped []string
	droppedPkgs := make(map[string][]string)
	for _, f := range zr.File {
		if !strings.HasSuffix(strings.ToLower(f.Name), ".kotlin_module") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			zr.Close()
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			zr.Close()
			return nil, err
		}
		if matched := kotlinModuleNamesRelocatedPackage(data, packages); len(matched) > 0 {
			dropped = append(dropped, f.Name)
			droppedPkgs[f.Name] = matched
		}
	}
	if len(dropped) == 0 {
		zr.Close()
		return nil, nil
	}

	// Rewrite, preserving entry order and the kept entries'
	// compressed bytes (CreateRaw + OpenRaw, the same shape
	// normalizeJar uses): only the dropped modules change the
	// jar. Entry times are pinned by the relocator already, so
	// they are copied through; extra fields and comments are
	// dropped like normalizeJar drops them (they can carry
	// wall-clock data). The temp file lives next to the jar so
	// the rename stays on one filesystem, and it is fsynced
	// before the rename (FIMP-22).
	tmpPath := jarPath + ".aixfy-drop-modules"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		zr.Close()
		return nil, err
	}
	zw := zip.NewWriter(outFile)
	dropSet := make(map[string]bool, len(dropped))
	for _, name := range dropped {
		dropSet[name] = true
	}
	copyErr := func() error {
		for _, file := range zr.File {
			if dropSet[file.Name] {
				continue
			}
			rc, err := file.OpenRaw()
			if err != nil {
				return err
			}
			hdr := &zip.FileHeader{
				Name:               file.Name,
				Method:             file.Method,
				CRC32:              file.CRC32,
				CompressedSize64:   file.CompressedSize64,
				UncompressedSize64: file.UncompressedSize64,
				// Strip setuid/setgid/sticky (0o7000) like
				// normalizeJar does: those bits must never
				// survive into a shipped artifact.
				ExternalAttrs:  file.ExternalAttrs &^ (0o7000 << 16),
				CreatorVersion: file.CreatorVersion,
				ReaderVersion:  file.ReaderVersion,
				Modified:       file.Modified,
			}
			w, err := zw.CreateRaw(hdr)
			if err != nil {
				return err
			}
			if _, err := io.Copy(w, rc); err != nil {
				return err
			}
		}
		return nil
	}()
	if copyErr != nil {
		zw.Close()
		outFile.Close()
		zr.Close()
		os.Remove(tmpPath)
		return nil, copyErr
	}
	if err := zw.Close(); err != nil {
		outFile.Close()
		zr.Close()
		os.Remove(tmpPath)
		return nil, err
	}
	if err := outFile.Sync(); err != nil {
		outFile.Close()
		zr.Close()
		os.Remove(tmpPath)
		return nil, err
	}
	if err := outFile.Close(); err != nil {
		zr.Close()
		os.Remove(tmpPath)
		return nil, err
	}
	zr.Close()
	if err := os.Rename(tmpPath, jarPath); err != nil {
		os.Remove(tmpPath)
		return nil, err
	}

	sort.Strings(dropped)
	for _, name := range dropped {
		warn(warnMsg(name, droppedPkgs[name]))
	}
	return dropped, nil
}

// kotlinModuleNamesRelocatedPackage reports which of the given
// dotted package names a .kotlin_module file's bytes contain. The
// module format stores each package fragment's package as one
// dotted string (kotlin.collections) with the file-facade simple
// names separately, so the package string is the match — never a
// full class name, which the file does not spell out. A match must
// start and end on a boundary: the byte before it is not an
// identifier character or '.', so com.example.lib does not match
// inside xcom.example.lib or foo.com.example.lib, and the byte
// after it is not an identifier character or '$', so it does not
// match inside com.example.libfoo. A following '.' is a subpackage
// (com.example.lib.sub), whose classes moved too, so it counts.
func kotlinModuleNamesRelocatedPackage(data []byte, packages map[string]bool) []string {
	pkgs := make([]string, 0, len(packages))
	for pkg := range packages {
		pkgs = append(pkgs, pkg)
	}
	sort.Strings(pkgs)
	var matched []string
	for _, pkg := range pkgs {
		needle := []byte(pkg)
		for i := 0; i+len(needle) <= len(data); {
			j := bytes.Index(data[i:], needle)
			if j < 0 {
				break
			}
			at := i + j
			beforeOK := at == 0 || !isModuleNameByte(data[at-1])
			after := at + len(needle)
			afterOK := after >= len(data) || (!isIdentByte(data[after]) && data[after] != '$')
			if beforeOK && afterOK {
				matched = append(matched, pkg)
				break
			}
			i = at + 1
		}
	}
	return matched
}

// isModuleNameByte reports whether b can continue a dotted package
// name on its left: an identifier character or the '.' separator.
func isModuleNameByte(b byte) bool {
	return isIdentByte(b) || b == '.'
}

// isIdentByte reports whether b is an ASCII identifier character.
func isIdentByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
