package commands

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// `aixfy size` — a size breakdown of a built .aix, read-only.
//
// A .aix is a zip, and the number that matters for the Designer
// is the file on disk (4 MB — MaxAixSizeBytes), but the file on
// disk is compressed, so a bare `ls -l` never says WHERE the size
// went. This command opens the .aix and shows, largest first,
// what each part costs in uncompressed bytes — the two jars that
// carry the code (classes.jar, files/AndroidRuntime.jar), the
// shipped libraries under aars/, the assets, everything else under
// files/, and any other top-level group — plus the biggest classes
// inside each jar, so the author can see which class (or library)
// to shrink.
//
// Two honest distinctions the output keeps apart, because
// conflating them would make the numbers not add up:
//
//   - The breakdown sizes are UNCOMPRESSED entry sizes: that is
//     what is inside the .aix, what `unzip -l` reports, and what
//     the groups sum to. The table footer is that sum.
//   - The Designer limit counts the FILE on disk, which is
//     smaller (the zip is deflated). So the headroom line is
//     computed from the file size, and a second line reconciles
//     the two: entries total (uncompressed) vs file on disk, and
//     how much compression saved.
//
// Top classes: files/AndroidRuntime.jar is a plain jar, so each
// .class entry's size is read straight from the zip. classes.jar
// is a dex jar — its classes live in classes.dex, not as .class
// files — so the dex is parsed (see dex_sizes.go) and each class
// is sized by its own code (class_data + method code items), an
// estimate: the shared string/type pools are not attributed to
// any class, so the per-class sizes sum to less than the dex
// itself. A class with no code sizes 0.
//
// The command is read-only: it never writes to the .aix or the
// project. A missing or unreadable .aix fails loudly (exit 1); a
// jar inside that cannot be read for its top classes warns
// loudly on stderr but still prints the breakdown (exit 0) — the
// group sizes come from the outer zip and are unaffected.
//
// Usage: `aixfy size [file.aix]` — with no argument the .aix in
// out/ is sized (exactly one must be there; several means the
// path must be given explicitly), the same input convention as
// `aixfy check`. `--verbose` (`-v`, the global flag) lists every
// entry in the .aix, largest first, instead of only the groups;
// the default stays compact.

// sizeTopClasses is how many of the biggest classes each jar
// section lists by default.
const sizeTopClasses = 10

// sizeGroup is one row of the breakdown: a top-level group of
// .aix entries, its uncompressed size, and how many entries it
// holds.
type sizeGroup struct {
	name    string
	size    int64
	entries int
}

// sizeClass is one class and its size in bytes — an exact .class
// entry size for files/AndroidRuntime.jar, an estimated code size
// for classes.jar (see dex_sizes.go).
type sizeClass struct {
	name string
	size int64
}

// sizeResult is the breakdown of one .aix.
type sizeResult struct {
	path string
	// fileSize is the .aix file on disk — what the Designer limit
	// counts.
	fileSize int64
	// uncompressedTotal is the sum of every entry's uncompressed
	// size — what the groups sum to.
	uncompressedTotal int64
	groups            []sizeGroup
	// entries is every entry in the .aix, largest first (only
	// printed with --verbose).
	entries []zipEntrySize
	// runtimeClasses are the biggest .class entries in
	// files/AndroidRuntime.jar; dexClasses the biggest classes
	// in classes.jar's dex. Either is empty when that jar is
	// absent from the .aix.
	runtimeClasses []sizeClass
	dexClasses     []sizeClass
	// dexSize is the uncompressed size of the classes.dex file
	// inside classes.jar (0 when there is no dex jar); the
	// per-class dex sizes sum to less than this — the gap is the
	// shared string/type pools.
	dexSize int64
	// warnings name jars that could not be read — or are absent
	// entirely — for their top classes; the breakdown itself is
	// unaffected.
	warnings []string
}

// runSizeCommand resolves the .aix to size, breaks it down, and
// prints the result. It returns the process exit code: 0 on a
// printed breakdown, 1 when the .aix cannot be read at all.
func runSizeCommand(args []string) int {
	path, err := resolveAixTarget(args, "size")
	if err != nil {
		if jsonEnabled() {
			printJSONError("size", err.Error())
		} else {
			fmt.Fprintf(os.Stderr, "aixfy size: %v\n", err)
		}
		return 1
	}
	result, err := sizeAix(path)
	if err != nil {
		if jsonEnabled() {
			printJSONError("size", err.Error())
		} else {
			fmt.Fprintf(os.Stderr, "aixfy size: %v\n", err)
		}
		return 1
	}
	if jsonEnabled() {
		printJSONResult(os.Stdout, sizeResultJSON(result))
		return 0
	}
	for _, w := range result.warnings {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
	}
	printSizeResult(result, verboseFlag)
	return 0
}

// sizeAix breaks one .aix down into groups and top classes. The
// file must be a readable zip; a truncated or corrupt zip is an
// error, not a partial breakdown — sizes from half a file would
// be worse than no sizes.
func sizeAix(path string) (*sizeResult, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read %q: %v", path, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%q is a directory, not a .aix file", path)
	}
	if err := verifyZipStructure(path); err != nil {
		return nil, fmt.Errorf("%q is not a readable .aix zip: %v", path, err)
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("%q is not a readable .aix zip: %v", path, err)
	}
	defer zr.Close()
	if err := verifyZipEntries(zr); err != nil {
		return nil, fmt.Errorf("%q is not a readable .aix zip: %v", path, err)
	}
	// An empty zip is not an extension at all: `aixfy check`
	// fails it with this wording, and size must agree instead
	// of printing an empty breakdown and exiting 0.
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("empty zip — the .aix contains no files at all, and the Designer cannot import it")
	}

	result := &sizeResult{path: path, fileSize: fi.Size()}
	byGroup := make(map[string]*sizeGroup)
	// The two code jars are found by their MIT paths, the way
	// `aixfy check`/`diff` key them (D4-L1): they live at
	// <package>/classes.jar and
	// <package>/files/AndroidRuntime.jar, with the package
	// directory taken from the descriptor entry — never by
	// group/first-in-zip-order, where a stray top-level jar
	// listed first used to win the top-classes sections. Only
	// when the descriptor carries no package directory at all
	// does the lookup fall back to the first jar by basename.
	pkgDir := sizeDescriptorPkgDir(zr)
	var dexEntry, runtimeEntry *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		size := int64(f.UncompressedSize64)
		result.uncompressedTotal += size
		result.entries = append(result.entries, zipEntrySize{name: f.Name, size: size})
		group := sizeGroupForEntry(f.Name)
		g, ok := byGroup[group]
		if !ok {
			g = &sizeGroup{name: group}
			byGroup[group] = g
		}
		g.size += size
		g.entries++
		if pkgDir != "" {
			switch f.Name {
			case pkgDir + "/classes.jar":
				if dexEntry == nil {
					dexEntry = f
				}
			case pkgDir + "/files/AndroidRuntime.jar":
				if runtimeEntry == nil {
					runtimeEntry = f
				}
			}
			continue
		}
		switch filepath.Base(f.Name) {
		case "classes.jar":
			if dexEntry == nil {
				dexEntry = f
			}
		case "AndroidRuntime.jar":
			if runtimeEntry == nil {
				runtimeEntry = f
			}
		}
	}
	jars := make(map[string][]byte)
	readJar := func(group string, entry *zip.File) {
		if entry == nil {
			// A missing jar is worse than an unreadable
			// one (D7-L5): without this the top-classes
			// sections are silently absent and a reader
			// concludes the extension has no classes at
			// all, when the jars are simply not in the
			// .aix. Warn loudly naming the jar, like diff
			// does per side, and still print the breakdown
			// with exit 0.
			result.warnings = append(result.warnings, fmt.Sprintf("no %s in the .aix — its top classes are skipped", group))
			return
		}
		data, err := readZipEntry(entry)
		if err != nil {
			result.warnings = append(result.warnings, fmt.Sprintf("cannot read %s from the .aix (%v) — top classes for that jar are skipped", group, err))
			return
		}
		jars[group] = data
	}
	readJar("classes.jar", dexEntry)
	readJar("files/AndroidRuntime.jar", runtimeEntry)
	for _, g := range byGroup {
		result.groups = append(result.groups, *g)
	}
	sort.Slice(result.groups, func(i, j int) bool {
		if result.groups[i].size != result.groups[j].size {
			return result.groups[i].size > result.groups[j].size
		}
		return result.groups[i].name < result.groups[j].name
	})
	sort.Slice(result.entries, func(i, j int) bool {
		if result.entries[i].size != result.entries[j].size {
			return result.entries[i].size > result.entries[j].size
		}
		return result.entries[i].name < result.entries[j].name
	})

	if data, ok := jars["files/AndroidRuntime.jar"]; ok {
		classes, err := jarClassSizes(data)
		if err != nil {
			result.warnings = append(result.warnings, fmt.Sprintf("files/AndroidRuntime.jar in the .aix is not a readable jar (%v) — its top classes are skipped", err))
		} else {
			result.runtimeClasses = topSizeClasses(classes, sizeTopClasses)
		}
	}
	if data, ok := jars["classes.jar"]; ok {
		classes, dexSize, err := dexJarClassSizes(data)
		if err != nil {
			result.warnings = append(result.warnings, fmt.Sprintf("classes.jar in the .aix is not a readable dex jar (%v) — its top classes are skipped", err))
		} else {
			result.dexSize = dexSize
			result.dexClasses = topSizeClasses(classes, sizeTopClasses)
		}
	}
	return result, nil
}

// sizeDescriptorPkgDir returns the package directory of the
// .aix's descriptor entry (the directory components.json — or
// the legacy component.json — lives under), or "" when the
// descriptor is top-level. The same derivation `aixfy diff`
// uses to find the code jars by MIT path.
func sizeDescriptorPkgDir(zr *zip.ReadCloser) string {
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		if base != "components.json" && base != "component.json" {
			continue
		}
		if i := strings.LastIndexByte(f.Name, '/'); i >= 0 {
			return f.Name[:i]
		}
		return ""
	}
	return ""
}

// sizeGroupForEntry names the breakdown group one .aix entry
// belongs to. Entries sit under the package directory
// (<package>/...), so the group is the segment after it: the two
// code jars get their own groups, and everything else groups by
// its directory (aars/, assets/, files/, res/, ...) — a lone file
// at the package root (components.json) is its own group, named
// after itself. An entry with no package prefix groups the same
// way on its own first segment. A top-level
// files/AndroidRuntime.jar (the no-package-dir layout) is the
// runtime jar's group, not a bare "AndroidRuntime.jar" group —
// without this its top classes were never read (D4-L1).
func sizeGroupForEntry(name string) string {
	if name == "files/AndroidRuntime.jar" {
		return "files/AndroidRuntime.jar"
	}
	parts := strings.Split(name, "/")
	rest := parts
	if len(parts) >= 2 {
		rest = parts[1:]
	}
	if len(rest) == 1 {
		return rest[0]
	}
	if len(rest) == 2 && rest[0] == "files" && rest[1] == "AndroidRuntime.jar" {
		return "files/AndroidRuntime.jar"
	}
	return rest[0] + "/"
}

// jarClassSizes lists every .class entry of a jar's bytes with
// its uncompressed size — the exact size of the compiled class.
// Non-class entries are ignored; a class listed twice (a
// multi-release entry under META-INF/versions/) counts once, at
// the base entry's size.
func jarClassSizes(data []byte) (map[string]int64, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	out := make(map[string]int64)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name, ok := classNameFromZipEntry(f.Name)
		if !ok {
			continue
		}
		if _, seen := out[name]; !seen {
			out[name] = int64(f.UncompressedSize64)
		}
	}
	return out, nil
}

// dexJarClassSizes lists every class a dex jar's bytes define,
// with each class's estimated code size (see dex_sizes.go), and
// the uncompressed size of the dex file(s) themselves. A jar
// holding .class files instead of (or as well as) a dex lists
// those at their exact entry sizes.
func dexJarClassSizes(data []byte) (map[string]int64, int64, error) {
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, 0, err
	}
	out := make(map[string]int64)
	var dexSize int64
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if name, ok := classNameFromZipEntry(f.Name); ok {
			if _, seen := out[name]; !seen {
				out[name] = int64(f.UncompressedSize64)
			}
			continue
		}
		if !isDexEntry(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, 0, err
		}
		dex, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, 0, err
		}
		dexSize += int64(f.UncompressedSize64)
		sizes, err := dexClassCodeSizes(dex)
		if err != nil {
			return nil, 0, fmt.Errorf("cannot read %s in the jar: %v", f.Name, err)
		}
		for name, size := range sizes {
			// A class present as both a .class entry and dex
			// (a hand-built or non-D8 classes.jar) is one
			// class, not two: keep the larger of the two sizes
			// instead of adding them.
			if old, seen := out[name]; !seen || size > old {
				out[name] = size
			}
		}
	}
	return out, dexSize, nil
}

// topSizeClasses returns the n biggest classes, largest first
// (ties broken by name, so the order is stable run to run).
func topSizeClasses(classes map[string]int64, n int) []sizeClass {
	out := make([]sizeClass, 0, len(classes))
	for name, size := range classes {
		out = append(out, sizeClass{name: name, size: size})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].size != out[j].size {
			return out[i].size > out[j].size
		}
		return out[i].name < out[j].name
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// printSizeResult prints the breakdown: the file size and the
// Designer headroom first, then the groups table (uncompressed,
// largest first), then the biggest classes in each jar. With
// --verbose every entry is listed too, largest first.
func printSizeResult(r *sizeResult, verbose bool) {
	fmt.Printf("Size: %s — %d B (%s)\n", r.path, r.fileSize, formatBytes(r.fileSize))
	if r.fileSize <= MaxAixSizeBytes {
		fmt.Printf("Designer limit: 4.00 MB (%d B) — %d B (%s) headroom\n", MaxAixSizeBytes, MaxAixSizeBytes-r.fileSize, formatBytes(MaxAixSizeBytes-r.fileSize))
	} else {
		fmt.Printf("Designer limit: 4.00 MB (%d B) — %d B (%s) OVER the limit; the Designer refuses extensions over 4 MB, so this .aix cannot be imported until you shrink it\n", MaxAixSizeBytes, r.fileSize-MaxAixSizeBytes, formatBytes(r.fileSize-MaxAixSizeBytes))
	}
	fmt.Println()
	fmt.Println("Breakdown (uncompressed sizes, largest first):")
	width := 0
	for _, g := range r.groups {
		if len(g.name) > width {
			width = len(g.name)
		}
	}
	for _, g := range r.groups {
		share := 0.0
		if r.uncompressedTotal > 0 {
			share = 100 * float64(g.size) / float64(r.uncompressedTotal)
		}
		fmt.Printf("  %-*s  %10d B  %8s  %5.1f%%  (%d %s)\n", width, g.name, g.size, formatBytes(g.size), share, g.entries, pluralizeEntries(g.entries))
	}
	fmt.Printf("  %-*s  %10d B  %8s  %5.1f%%\n", width, "Total (uncompressed)", r.uncompressedTotal, formatBytes(r.uncompressedTotal), 100.0)
	if r.uncompressedTotal > r.fileSize {
		fmt.Printf("File on disk: %d B (%s) — compression saves %d B (%s)\n", r.fileSize, formatBytes(r.fileSize), r.uncompressedTotal-r.fileSize, formatBytes(r.uncompressedTotal-r.fileSize))
	} else if r.uncompressedTotal < r.fileSize {
		fmt.Printf("File on disk: %d B (%s) — zip overhead adds %d B (%s) over the entries\n", r.fileSize, formatBytes(r.fileSize), r.fileSize-r.uncompressedTotal, formatBytes(r.fileSize-r.uncompressedTotal))
	}
	if verbose {
		fmt.Println()
		fmt.Println("All entries (uncompressed, largest first):")
		ewidth := 0
		for _, e := range r.entries {
			if len(e.name) > ewidth {
				ewidth = len(e.name)
			}
		}
		for _, e := range r.entries {
			fmt.Printf("  %-*s  %10d B  %8s\n", ewidth, e.name, e.size, formatBytes(e.size))
		}
	}
	printTopClasses("Largest classes in files/AndroidRuntime.jar", r.runtimeClasses, "")
	if len(r.dexClasses) > 0 {
		note := ""
		if r.dexSize > 0 {
			note = fmt.Sprintf(" (dex is %s uncompressed; per-class sizes are code estimates)", formatBytes(r.dexSize))
		}
		printTopClasses("Largest classes in classes.jar (dex code size, approximate)", r.dexClasses, note)
	}
}

// pluralizeEntries renders "1 entry" / "n entries".
func pluralizeEntries(n int) string {
	if n == 1 {
		return "entry"
	}
	return "entries"
}

// printTopClasses prints one jar's biggest-classes section, or
// nothing when the jar holds no classes at all.
func printTopClasses(title string, classes []sizeClass, note string) {
	if len(classes) == 0 {
		return
	}
	fmt.Println()
	fmt.Printf("%s:%s\n", title, note)
	width := 0
	for _, c := range classes {
		if len(c.name) > width {
			width = len(c.name)
		}
	}
	for _, c := range classes {
		fmt.Printf("  %-*s  %10d B  %8s\n", width, c.name, c.size, formatBytes(c.size))
	}
}
