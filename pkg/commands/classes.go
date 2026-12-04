package commands

import (
	"archive/zip"
	"fmt"
	"os"
	"sort"
	"strings"
)

// `aixfy classes` — list the classes inside a jar, an AAR or a
// built .aix, so a developer writing a manifest (or an
// @UsesActivities / @UsesServices / ... annotation) can see the
// exact fully-qualified names the jar actually carries, instead
// of guessing — and instead of finding a typo only when the app
// crashes at runtime. The build-time manifest check
// (manifest_classes.go) is the loud backstop; this is the
// look-it-up-first helper. It needs no project and no sync: the
// file is read as-is.
//
// Usage: `aixfy classes <file> [filter]` — file is a .jar, .aar
// or .aix; filter is a case-insensitive substring matched
// against the class names. Class names go to stdout (one per
// line, sorted, so the output pipes into grep); the count goes
// to stderr. No match for a filter exits 1.
// aixHasCodeEntries reports whether the .aix zip holds any .jar
// or .aar entry at all — the code jars a class listing could come
// from. A jar-less .aix is not an error (the file may be a valid
// descriptor-only package), but "0 classes" without a note sends
// the author looking for a manifest typo that does not exist.
func aixHasCodeEntries(aixPath string) (bool, error) {
	zr, err := zip.OpenReader(aixPath)
	if err != nil {
		return false, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := strings.ToLower(f.Name)
		if strings.HasSuffix(name, ".jar") || strings.HasSuffix(name, ".aar") {
			return true, nil
		}
	}
	return false, nil
}

func runClassesCommand(file, filter string) int {
	var classes map[string]bool
	var err error
	switch {
	case strings.HasSuffix(strings.ToLower(file), ".jar"):
		classes, err = listJarClasses(file)
	case strings.HasSuffix(strings.ToLower(file), ".aar"):
		classes, err = aarClassNames(file)
	case strings.HasSuffix(strings.ToLower(file), ".aix"):
		classes, err = aixClassNames(file)
	default:
		fmt.Fprintf(os.Stderr, "aixfy classes: %q is not a .jar, .aar or .aix file\n", file)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "aixfy classes: cannot read %q: %v\n", file, err)
		return 1
	}
	// B8-05: an .aix with no code jars at all says "0 classes"
	// with no note — the same silent-absence shape `size`/`diff`
	// already warn about. Warn, and keep exit 0: the file read
	// fine, there is simply nothing to list.
	if strings.HasSuffix(strings.ToLower(file), ".aix") {
		if hasCode, cerr := aixHasCodeEntries(file); cerr == nil && !hasCode {
			fmt.Fprintf(os.Stderr, "WARNING: %s holds no .jar/.aar entries — no classes to list\n", file)
		}
	}
	names := make([]string, 0, len(classes))
	for name := range classes {
		names = append(names, name)
	}
	sort.Strings(names)
	shown := 0
	for _, name := range names {
		if filter != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(filter)) {
			continue
		}
		fmt.Println(name)
		shown++
	}
	if filter != "" && shown == 0 {
		fmt.Fprintf(os.Stderr, "aixfy classes: no class matching %q in %s (%d classes total)\n", filter, file, len(names))
		return 1
	}
	// B8R7-01: with a filter the summary used to print the file
	// total as if it were the listed count — the list above it
	// holds only the matches. Report the shown count, with the
	// total in parentheses (mirroring the no-match wording);
	// unfiltered runs keep the plain total.
	if filter != "" {
		fmt.Fprintf(os.Stderr, "%d classes matching %q in %s (%d total)\n", shown, filter, file, len(names))
		return 0
	}
	fmt.Fprintf(os.Stderr, "%d classes in %s\n", len(names), file)
	return 0
}
