package commands

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// `aixfy diff <old.aix> <new.aix>` — compare two built .aix files
// and print a readable summary of what changed between them, grouped
// the way release notes are: components added/removed/renamed and
// version changes, blocks added/removed/changed, classes added/
// removed, and the size delta per entry group. Read-only: it never
// writes to either .aix or the project. Two positional arguments are
// required; anything else (missing/extra arguments, unreadable files)
// fails loudly with usage.
//
// What each section compares:
//
//   - Components and blocks come from components.json (one JSON object
//     or an array of them, as MIT reads it), diffed by component type
//     with the version guard's own logic (diffGuardComponents in
//     version_guard.go): a block is a method, event or block property,
//     identified by kind + name, and "changed" means its signature
//     changed — parameters or return type for a method, parameters for
//     an event, type or read/write mode for a property. Description or
//     deprecation-only edits are not block changes, so they stay
//     silent here exactly as they do in the guard. A version change is
//     a version that compares higher or lower by the guard's dotted
//     comparison ("1.10" > "1.9", "1" == "1.0"), so a "1" -> "1.0"
//     rewrite is not reported as a change.
//   - Classes come from the two jars that carry code: classes.jar
//     (a dex jar — the classes live in classes.dex, parsed with the
//     dex parser in dex.go, exactly as `aixfy check` reads it) and
//     files/AndroidRuntime.jar (a plain jar of .class files). The two
//     jars are compared separately, because they hold different sets:
//     the runtime jar carries the merged libraries, the dex jar does
//     not. A jar that cannot be read is not treated as empty — that
//     would report every class on the other side as added or removed —
//     so that jar's class comparison is skipped, with a loud warning
//     naming the jar and the reason.
//   - Sizes come from the outer zip: the header line compares the two
//     files on disk (what the Designer limit counts), and the size
//     section compares uncompressed entry sizes per group, with the
//     same grouping `aixfy size` uses (sizeGroupForEntry). Only groups
//     whose size actually changed are listed, largest absolute change
//     first.
//
// Output discipline: identical .aix files print "No differences"
// and exit 0 — diffing a file against itself, or two byte-identical
// builds, is a successful comparison with an empty result, not an
// error. Lists are capped (diffMaxListItems per section) with an
// "... and N more" line, because diffing two unrelated extensions
// lists every block and class of both — the summary must stay
// scannable, and the cap keeps it that way. The cap counts items,
// never hides a whole section: a section with more items than the
// cap still names its first items and says how many more there are.
//
// Usage: `aixfy diff old.aix new.aix`

// diffMaxListItems caps how many items one printed section lists
// before an "... and N more" line. Two unrelated extensions differ
// in hundreds of blocks and classes; without the cap the summary
// would be a wall of names instead of release notes.
const diffMaxListItems = 20

// diffBlockChange is one block that differs between the two .aix
// files: the component it belongs to, its kind ("method", "event"
// or "property"), its name, whether it was "added", "removed" or
// "changed", and the canonical signatures (Old and New for
// "changed" only, New for "added", Old for "removed").
type diffBlockChange struct {
	Component string
	Kind      string
	Name      string
	Change    string
	Old       string
	New       string
}

// diffClassChange is one class that differs between the two .aix
// files, in one of the code jars: Jar is "classes.jar" or
// "files/AndroidRuntime.jar", Change is "added" or "removed".
type diffClassChange struct {
	Jar    string
	Name   string
	Change string
}

// diffGroupDelta is one entry group's uncompressed size in the old
// and the new .aix. Groups that did not change are never listed.
type diffGroupDelta struct {
	Name string
	Old  int64
	New  int64
}

// diffDelta is the signed change of one group, new minus old.
func (g diffGroupDelta) diffDelta() int64 { return g.New - g.Old }

// diffAixData is everything `aixfy diff` reads out of one .aix:
// its file size, its components, the classes in each code jar, and
// its per-group uncompressed sizes. DexCompared and
// RuntimeCompared say whether that jar's class list is trustworthy:
// false when the jar was missing or unreadable, in which case the
// class set is empty and must NOT be diffed against the other side.
type diffAixData struct {
	path            string
	size            int64
	components      []map[string]interface{}
	dexClasses      map[string]bool
	runtimeClasses  map[string]bool
	dexCompared     bool
	runtimeCompared bool
	groups          map[string]int64
	uncompressed    int64
	// jarWarnings names the code jars that could not be read for
	// their class lists, so the caller can warn loudly.
	jarWarnings []string
}

// diffResult is the comparison of two .aix files: the per-component
// diffs (from the version guard — they carry Added/Removed/Renamed,
// the old and new versions, and the block changes), the flattened
// block changes, the class changes, and the per-group size deltas.
type diffResult struct {
	oldPath    string
	newPath    string
	oldSize    int64
	newSize    int64
	components []guardComponentDiff
	blocks     []diffBlockChange
	classes    []diffClassChange
	groups     []diffGroupDelta
	oldUncomp  int64
	newUncomp  int64
	warnings   []string
	// dexCompared / runtimeCompared say whether that jar's
	// classes were compared on BOTH sides (both jars readable).
	// printDiffClasses reads these flags — never the warning
	// text — to decide a jar was skipped: an .aix filename
	// containing "classes.jar" used to match a warning about
	// the other jar and hide real class changes.
	dexCompared     bool
	runtimeCompared bool
}

// diffIdentical reports whether the two .aix files differ in
// nothing this command compares: no component added, removed or
// renamed, no version change, no block change, no class change,
// no group size change, and no file-size change. The file size
// is compared separately because two files with the same entries
// at the same uncompressed sizes can still compress to different
// sizes (different entry bytes, timestamps, or compression), so
// the group check does not cover it — without the size check a
// rebuild like that prints its size delta followed by "No
// differences".
func (r *diffResult) diffIdentical() bool {
	if r.oldSize != r.newSize {
		return false
	}
	if len(r.blocks) > 0 || len(r.classes) > 0 || len(r.groups) > 0 {
		return false
	}
	for _, d := range r.components {
		if d.Added || d.Removed || d.Renamed {
			return false
		}
		if d.OldCategory != d.NewCategory {
			return false
		}
		if compareGuardVersions(d.NewVersion, d.OldVersion) != 0 {
			return false
		}
	}
	return true
}

// runDiffCommand diffs two .aix files and prints the summary. It
// returns the process exit code: 0 with the summary (including
// "No differences" for identical files), 1 when the arguments are
// wrong or either file cannot be read at all.
func runDiffCommand(args []string) int {
	if len(args) != 2 {
		msg := fmt.Sprintf("want exactly two .aix files (`aixfy diff <old.aix> <new.aix>`) — got %d argument%s", len(args), pluralS(len(args)))
		if jsonEnabled() {
			printJSONError("diff", msg)
		} else {
			fmt.Fprintf(os.Stderr, "aixfy diff: %s\n", msg)
		}
		return 1
	}
	result, err := diffAix(args[0], args[1])
	if err != nil {
		if jsonEnabled() {
			printJSONError("diff", err.Error())
		} else {
			fmt.Fprintf(os.Stderr, "aixfy diff: %v\n", err)
		}
		return 1
	}
	if jsonEnabled() {
		printJSONResult(os.Stdout, diffResultJSON(result))
		return 0
	}
	for _, w := range result.warnings {
		fmt.Fprintf(os.Stderr, "WARNING: %s\n", w)
	}
	printDiffResult(os.Stdout, result)
	return 0
}

// diffAix reads both .aix files and compares them. A file that is
// not a readable .aix zip, or holds no components.json, is an
// error — there is nothing meaningful to compare without the
// descriptors. A jar inside that cannot be read is a warning, not
// an error: the rest of the comparison (blocks, versions, sizes)
// is unaffected, and only that jar's class comparison is skipped.
func diffAix(oldPath, newPath string) (*diffResult, error) {
	oldData, err := readDiffAix(oldPath)
	if err != nil {
		return nil, err
	}
	newData, err := readDiffAix(newPath)
	if err != nil {
		return nil, err
	}
	result := &diffResult{
		oldPath:   oldPath,
		newPath:   newPath,
		oldSize:   oldData.size,
		newSize:   newData.size,
		oldUncomp: oldData.uncompressed,
		newUncomp: newData.uncompressed,
	}
	result.warnings = append(result.warnings, oldData.warnings()...)
	result.warnings = append(result.warnings, newData.warnings()...)
	result.components = diffGuardComponents(oldData.components, newData.components)
	for _, d := range result.components {
		for _, b := range d.Blocks {
			result.blocks = append(result.blocks, diffBlockChange{
				Component: d.Name, Kind: b.Kind, Name: b.Name,
				Change: b.Change, Old: b.Old, New: b.New,
			})
		}
	}
	sort.Slice(result.blocks, func(i, j int) bool {
		if result.blocks[i].Component != result.blocks[j].Component {
			return result.blocks[i].Component < result.blocks[j].Component
		}
		if result.blocks[i].Kind != result.blocks[j].Kind {
			return result.blocks[i].Kind < result.blocks[j].Kind
		}
		return result.blocks[i].Name < result.blocks[j].Name
	})
	result.classes = diffClassSets("classes.jar", oldData.dexClasses, newData.dexClasses, oldData.dexCompared, newData.dexCompared)
	result.classes = append(result.classes, diffClassSets("files/AndroidRuntime.jar", oldData.runtimeClasses, newData.runtimeClasses, oldData.runtimeCompared, newData.runtimeCompared)...)
	result.dexCompared = oldData.dexCompared && newData.dexCompared
	result.runtimeCompared = oldData.runtimeCompared && newData.runtimeCompared
	result.groups = diffGroupSizes(oldData.groups, newData.groups)
	return result, nil
}

// diffClassSets diffs one jar's class sets between the two .aix
// files. When either side could not be read the comparison is
// skipped outright (an empty set is not evidence that every class
// was added or removed) and no changes are reported for that jar.
func diffClassSets(jar string, old, new map[string]bool, oldOK, newOK bool) []diffClassChange {
	if !oldOK || !newOK {
		return nil
	}
	var changes []diffClassChange
	for name := range old {
		if !new[name] {
			changes = append(changes, diffClassChange{Jar: jar, Name: name, Change: "removed"})
		}
	}
	for name := range new {
		if !old[name] {
			changes = append(changes, diffClassChange{Jar: jar, Name: name, Change: "added"})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Change != changes[j].Change {
			// Added before removed: what is new in this build
			// reads first.
			return changes[i].Change < changes[j].Change
		}
		return changes[i].Name < changes[j].Name
	})
	return changes
}

// diffGroupSizes diffs the per-group uncompressed sizes: the union
// of both sides' groups, keeping only the groups whose size
// changed, largest absolute change first (ties by name, so the
// order is stable run to run).
func diffGroupSizes(old, new map[string]int64) []diffGroupDelta {
	seen := make(map[string]bool)
	var out []diffGroupDelta
	for name, oldSize := range old {
		seen[name] = true
		if newSize := new[name]; newSize != oldSize {
			out = append(out, diffGroupDelta{Name: name, Old: oldSize, New: newSize})
		}
	}
	for name, newSize := range new {
		if seen[name] {
			continue
		}
		out = append(out, diffGroupDelta{Name: name, Old: 0, New: newSize})
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := out[i].diffDelta(), out[j].diffDelta()
		ai, aj := diffAbs(di), diffAbs(dj)
		if ai != aj {
			return ai > aj
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// diffAbs is the absolute value of a byte delta.
func diffAbs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// readDiffAix reads one .aix file into a diffAixData: its file size,
// its components.json descriptors, the classes in each code jar, and
// its per-group uncompressed sizes. The file must be a readable zip
// with a component descriptor — anything else is an error, because
// a diff without descriptors is a diff of nothing. A missing or
// unreadable code jar is recorded on the result (Compared false),
// not an error: the rest of the file still diffs fine.
func readDiffAix(path string) (*diffAixData, error) {
	if !strings.HasSuffix(strings.ToLower(path), ".aix") {
		return nil, fmt.Errorf("%q is not a .aix file — `aixfy diff` compares .aix files", path)
	}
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
	comps, err := readGuardComponentsFromAix(path)
	if err != nil {
		return nil, err
	}
	data := &diffAixData{
		path:       path,
		size:       fi.Size(),
		components: comps,
		groups:     make(map[string]int64),
	}
	// The code jars are found by their MIT paths, the way
	// `aixfy check` keys them (D2-L2): they live at
	// <package>/classes.jar and
	// <package>/files/AndroidRuntime.jar, and the package
	// directory comes from the descriptor entry — never from
	// zip order, where a stray top-level copy listed first
	// would be compared instead of the extension's own jar.
	// Only when the descriptor carries no package directory
	// at all does the lookup fall back to the first jar by
	// basename.
	pkgDir := ""
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(f.Name)
		if base != "components.json" && base != "component.json" {
			continue
		}
		if i := strings.LastIndexByte(f.Name, '/'); i >= 0 {
			pkgDir = f.Name[:i]
		}
		break
	}
	var dexEntry, runtimeEntry *zip.File
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		size := int64(f.UncompressedSize64)
		data.uncompressed += size
		group := sizeGroupForEntry(f.Name)
		data.groups[group] += size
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
	data.dexClasses, data.dexCompared = diffJarClasses(dexEntry, "classes.jar", data)
	data.runtimeClasses, data.runtimeCompared = diffJarClasses(runtimeEntry, "files/AndroidRuntime.jar", data)
	return data, nil
}

// warnings returns the per-jar read problems of one .aix, so they
// can be reported together with the other side's.
func (d *diffAixData) warnings() []string { return d.jarWarnings }

// diffJarClasses reads one code jar's class list out of the .aix.
// A missing jar, or one that cannot be read, returns Compared
// false and records the reason on the data, so the caller can warn
// loudly instead of diffing an empty set.
func diffJarClasses(entry *zip.File, displayName string, data *diffAixData) (map[string]bool, bool) {
	if entry == nil {
		data.jarWarnings = append(data.jarWarnings, fmt.Sprintf("%s holds no %s — that jar's classes are not compared", filepath.Base(data.path), displayName))
		return nil, false
	}
	raw, err := readZipEntry(entry)
	if err != nil {
		data.jarWarnings = append(data.jarWarnings, fmt.Sprintf("cannot read %s from %s (%v) — that jar's classes are not compared", displayName, filepath.Base(data.path), err))
		return nil, false
	}
	var list func([]byte) (map[string]bool, error)
	if displayName == "classes.jar" {
		list = dexJarClassNames
	} else {
		list = jarBytesClassNames
	}
	names, err := list(raw)
	if err != nil {
		data.jarWarnings = append(data.jarWarnings, fmt.Sprintf("%s in %s is not a readable jar (%v) — that jar's classes are not compared", displayName, filepath.Base(data.path), err))
		return nil, false
	}
	return names, true
}

// printDiffResult prints the comparison: the header (both files and
// the size delta), then the grouped sections — components, blocks,
// classes, sizes — one line per item, sorted, capped. Identical
// files print "No differences" after the header and nothing else.
func printDiffResult(w io.Writer, r *diffResult) {
	fmt.Fprintf(w, "Diff: %s -> %s\n", r.oldPath, r.newPath)
	fmt.Fprintf(w, "Size: %d B (%s) -> %d B (%s) (%s)\n", r.oldSize, formatBytes(r.oldSize), r.newSize, formatBytes(r.newSize), formatSignedDiff(r.newSize-r.oldSize))
	if r.diffIdentical() {
		fmt.Fprintf(w, "\nNo differences between %s and %s.\n", filepath.Base(r.oldPath), filepath.Base(r.newPath))
		return
	}
	fmt.Fprintln(w)
	printDiffComponents(w, r)
	printDiffBlocks(w, r)
	printDiffClasses(w, r)
	printDiffSizes(w, r)
}

// printDiffComponents prints the component lines: added, removed,
// renamed, and version-changed components. A component that only
// changed blocks appears in the Blocks section, not here.
func printDiffComponents(w io.Writer, r *diffResult) {
	var lines []string
	for _, d := range r.components {
		switch {
		case d.Added:
			lines = append(lines, fmt.Sprintf("  + %s (%s) — new component (v%s), %d block%s", d.Name, d.Type, guardVersionDisplay(d.NewVersion), len(d.Blocks), pluralS(len(d.Blocks))))
		case d.Removed:
			lines = append(lines, fmt.Sprintf("  - %s (%s) — removed, had %d block%s", d.Name, d.Type, len(d.Blocks), pluralS(len(d.Blocks))))
		default:
			var notes []string
			if d.Renamed {
				notes = append(notes, fmt.Sprintf("renamed from %s", d.OldName))
			}
			if d.OldCategory != d.NewCategory {
				notes = append(notes, fmt.Sprintf("category %s -> %s", guardCategoryDisplay(d.OldCategory), guardCategoryDisplay(d.NewCategory)))
			}
			if compareGuardVersions(d.NewVersion, d.OldVersion) != 0 {
				notes = append(notes, fmt.Sprintf("version %s -> %s", guardVersionDisplay(d.OldVersion), guardVersionDisplay(d.NewVersion)))
			}
			if len(notes) > 0 {
				lines = append(lines, fmt.Sprintf("  ~ %s (%s) — %s", d.Name, d.Type, strings.Join(notes, "; ")))
			}
		}
	}
	if len(lines) == 0 {
		return
	}
	fmt.Fprintln(w, "Components:")
	for _, line := range cappedDiffLines(lines) {
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w)
}

// printDiffBlocks prints every block change, one line per block:
// added, removed, or signature-changed, naming the component, the
// kind and the signature.
func printDiffBlocks(w io.Writer, r *diffResult) {
	if len(r.blocks) == 0 {
		return
	}
	fmt.Fprintln(w, "Blocks:")
	lines := make([]string, 0, len(r.blocks))
	for _, b := range r.blocks {
		switch b.Change {
		case "added":
			lines = append(lines, fmt.Sprintf("  + %s %s %s", b.Component, b.Kind, b.New))
		case "removed":
			lines = append(lines, fmt.Sprintf("  - %s %s %s", b.Component, b.Kind, b.Old))
		case "changed":
			lines = append(lines, fmt.Sprintf("  ~ %s %s %s -> %s", b.Component, b.Kind, b.Old, b.New))
		}
	}
	for _, line := range cappedDiffLines(lines) {
		fmt.Fprintln(w, line)
	}
	fmt.Fprintln(w)
}

// printDiffClasses prints the class changes per code jar, added and
// removed, sorted by name. A jar that was not compared on either
// side prints a one-line note saying so instead of a list.
func printDiffClasses(w io.Writer, r *diffResult) {
	for _, jar := range []string{"classes.jar", "files/AndroidRuntime.jar"} {
		var lines []string
		for _, c := range r.classes {
			if c.Jar != jar {
				continue
			}
			switch c.Change {
			case "added":
				lines = append(lines, fmt.Sprintf("  + %s", c.Name))
			case "removed":
				lines = append(lines, fmt.Sprintf("  - %s", c.Name))
			}
		}
		// A jar with no changes on either side still counts as
		// compared when both sides read fine — it just has
		// nothing to report. Only a jar whose classes were not
		// compared on both sides was skipped; that is carried
		// as a structured flag on the result, not re-derived
		// from the warning text (an .aix filename containing
		// "classes.jar" used to match a warning about the
		// other jar and hide this jar's real changes).
		skipped := true
		if jar == "classes.jar" {
			skipped = !r.dexCompared
		} else {
			skipped = !r.runtimeCompared
		}
		if skipped {
			fmt.Fprintf(w, "Classes (%s):\n  (not compared — see the warning above)\n\n", jar)
			continue
		}
		if len(lines) == 0 {
			continue
		}
		fmt.Fprintf(w, "Classes (%s):\n", jar)
		for _, line := range cappedDiffLines(lines) {
			fmt.Fprintln(w, line)
		}
		fmt.Fprintln(w)
	}
}

// printDiffSizes prints the per-group uncompressed size deltas,
// largest absolute change first, plus the uncompressed total —
// the line that reconciles the groups with the file sizes in the
// header (the files on disk are deflated, the groups are not).
func printDiffSizes(w io.Writer, r *diffResult) {
	if len(r.groups) == 0 {
		return
	}
	fmt.Fprintln(w, "Size by group (uncompressed):")
	for _, g := range r.groups {
		fmt.Fprintf(w, "  %s: %d B -> %d B (%s)\n", g.Name, g.Old, g.New, formatSignedDiff(g.diffDelta()))
	}
	fmt.Fprintf(w, "  Total (uncompressed): %d B -> %d B (%s)\n", r.oldUncomp, r.newUncomp, formatSignedDiff(r.newUncomp-r.oldUncomp))
	fmt.Fprintln(w)
}

// cappedDiffLines caps a section's lines at diffMaxListItems,
// appending an "... and N more" line when items were cut.
func cappedDiffLines(lines []string) []string {
	if len(lines) <= diffMaxListItems {
		return lines
	}
	out := append([]string(nil), lines[:diffMaxListItems]...)
	out = append(out, fmt.Sprintf("  ... and %d more", len(lines)-diffMaxListItems))
	return out
}

// formatSignedDiff renders a signed byte delta the way the size
// lines show it: "+845 B" for a small change, "+12.50 KB (+12800 B)"
// for a bigger one, "-3 B" for a shrink, "0 B" for none.
func formatSignedDiff(delta int64) string {
	if delta == 0 {
		return "0 B"
	}
	sign := "+"
	if delta < 0 {
		sign = "-"
	}
	if diffAbs(delta) < 1024 {
		return fmt.Sprintf("%s%d B", sign, diffAbs(delta))
	}
	return fmt.Sprintf("%s%s (%s%d B)", sign, formatBytes(diffAbs(delta)), sign, diffAbs(delta))
}
