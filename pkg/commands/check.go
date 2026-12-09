package commands

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"aixfy/pkg/services"
)

// `aixfy check` — a Designer import dry-run: validate a built .aix
// exactly the way MIT's Designer and build server would read it,
// BEFORE the developer uploads it, so an import-time failure is
// caught here with the file and the field named instead of as a
// bare "import failed" in the Designer.
//
// Every check is grounded in MIT's own code (appinventor-sources),
// never invented:
//
//   - The file must be a readable, non-empty .aix zip: the Designer
//     only accepts the .aix extension (ComponentImportWizard) and
//     the server extracts it with a ZipInputStream, assuming a
//     non-empty zip (ComponentServiceImpl.extractContents).
//   - It must contain a component descriptor, components.json (or
//     the legacy singular component.json, which the server upgrades
//     in place): without one the import fails with "Uploaded file
//     does not contain any component definition files."
//     (ComponentServiceImpl.importToProject).
//   - The descriptor must parse as one JSON object {...} or an
//     array [...] of them, each with a non-empty "type" and "name"
//     (ComponentServiceImpl.readComponents / makeComponentMap —
//     anything else throws "Content was not a valid component
//     descriptor file"), and the array must not be empty ("No valid
//     component descriptors found in the extension.").
//   - component_build_infos.json (or legacy component_build_info
//     .json) must be present under files/: the build server throws
//     "No component_build_info.json in extension for <type>" without
//     it (ReadBuildInfo), and every descriptor type needs an entry
//     there — the entry is what carries the component's libraries,
//     permissions, assets and manifest pieces to the app build
//     (ReadBuildInfo / LoadComponentInfo). Each entry must carry a
//     "type"; the array keys (permissions, libraries, ...) are
//     optional per LoadComponentInfo's optJSONArray reads.
//   - classes.jar must be present, and every declared component
//     type must exist as a class in BOTH jars that carry the
//     component's own code, because MIT reads them in two different
//     places: files/AndroidRuntime.jar is on the app-build compile
//     classpath (GenerateClasses puts
//     <extCompDir>/files/AndroidRuntime.jar there, so a class
//     missing from it fails the APK build), and classes.jar is what
//     the Companion loads for live testing (ReplForm.loadComponents
//     throws "Extension ... does not exist" without the file, and
//     cannot load a class it does not hold). The classes in
//     classes.jar live in classes.dex, not as .class files — both
//     aixfy and MIT dex the extension into that jar (see dex.go) —
//     so the check parses the dex. Each missing class
//     fails naming the exact jar and the MIT consumer that needs
//     it — checking the union of all jars would let a class missing
//     from one jar pass because the other jar still holds it.
//   - Every "libraries" entry in the build infos must name a file
//     the .aix actually ships under aars/ or files/: the server
//     reads each library from <extCompDir>/aars/<name> or
//     <extCompDir>/files/<name> (AttachAarLibs / GenerateClasses).
//   - Every "assets" entry must exist at <package>/assets/<name>:
//     the server copies it from there into the APK
//     (AttachCompAssets) and a missing file fails the app build.
//   - Every descriptor's "categoryString" must be "EXTENSION":
//     the Designer reads it with properties.get("categoryString")
//     when importing (ComponentDatabase), and
//     AbstractPalettePanel.showCategory returns false for
//     UNINITIALIZED (the component imports but never appears),
//     puts any other valid category in that drawer's palette
//     instead of Extension, and ComponentCategory.valueOf throws
//     on an unknown string. An extension is an extension: any
//     other value is an import defect, not a warning.
//   - Size is checked against the 4 MB Designer limit
//     (MaxAixSizeBytes), but oversize is a LOUD WARNING, never a
//     failure — same rule as the build itself: the build succeeds
//     and publishes an oversize .aix, and check mirrors that. A
//     .aix within 500 KB of the limit warns too, so the author
//     hears about it before the next dependency tips it over.
//
// Duplicate component types fail: the server collapses them into
// one entry (makeComponentMap / getExtensionClasses use a set),
// so the second component would silently never reach the
// Designer.
//
// Usage: `aixfy check [file.aix]` — with no argument the .aix in
// out/ is checked (exactly one must be there; several means the
// path must be given explicitly). Exit 0 means every check
// passed; exit 1 means at least one real defect, named in the
// output. Warnings (oversize, a build-info entry with no matching
// descriptor) print loudly but do not fail the check.

// checkComponent is one component descriptor from components.json,
// as the Designer would see it.
type checkComponent struct {
	name    string
	typ     string
	version string
}

// checkResult is the outcome of checking one .aix: every defect
// found (errors fail the check), every warning (prints loudly,
// passes), and the components for the pass summary.
type checkResult struct {
	path       string
	size       int64
	components []checkComponent
	warnings   []string
	errors     []string
}

// runCheckCommand resolves the .aix to check, runs every Designer
// import check on it, and prints the result. It returns the
// process exit code: 0 when the .aix would import, 1 when a real
// defect was found. The human-readable report goes through the
// Logger (warnings get the "⚠ warn" prefix like every other
// warning) instead of raw fmt prints; the JSON path below is
// untouched — it is the --format=json contract.
func runCheckCommand(args []string, lgr *services.Logger) int {
	path, err := resolveCheckTarget(args)
	if err != nil {
		if jsonEnabled() {
			printJSONError("check", err.Error())
		} else {
			lgr.Err("aixfy check: " + err.Error())
		}
		return 1
	}
	result := checkAix(path)
	if jsonEnabled() {
		if len(result.errors) > 0 {
			printJSONResult(os.Stderr, checkResultJSON(result))
			return 1
		}
		printJSONResult(os.Stdout, checkResultJSON(result))
		return 0
	}
	for _, w := range result.warnings {
		lgr.Warn(w)
	}
	if len(result.errors) > 0 {
		lgr.Err(fmt.Sprintf("aixfy check: FAIL — %s would NOT import into the Designer:", result.path))
		for _, e := range result.errors {
			lgr.Log("  - " + e)
		}
		return 1
	}
	lgr.Log(fmt.Sprintf("PASS: %s (%s, %d component%s)", result.path, formatBytes(result.size), len(result.components), pluralS(len(result.components))))
	for _, c := range result.components {
		if c.version != "" {
			lgr.Log(fmt.Sprintf("  %s — %s (v%s)", c.name, c.typ, c.version))
		} else {
			lgr.Log(fmt.Sprintf("  %s — %s", c.name, c.typ))
		}
	}
	lgr.Log("Designer import checks passed: descriptor, build info, classes, libraries, assets all good.")
	return 0
}

func pluralS(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// resolveCheckTarget picks the .aix to check: an explicit path, or
// the single .aix in out/ when no argument is given.
func resolveCheckTarget(args []string) (string, error) {
	return resolveAixTarget(args, "check")
}

// globAixFiles lists the .aix files in dir, matching the
// extension case-insensitively: filepath.Glob("*.aix") is
// case-sensitive on every OS, so an out/FOO.AIX was missed by
// the no-argument discovery while an explicit .AIX path was
// accepted.
func globAixFiles(dir string) ([]string, error) {
	entries, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, e := range entries {
		if strings.HasSuffix(strings.ToLower(e), ".aix") {
			matches = append(matches, e)
		}
	}
	return matches, nil
}

// resolveAixTarget picks the .aix for a command that reads one:
// an explicit path, or the single .aix in out/ when no argument
// is given. cmdName is the invoking command ("check", "size",
// ...) so the errors name the command the developer ran. The
// no-argument lookup honours the global --dir flag like every
// other command: it reads out/ under getCwd(), not under the
// shell's working directory.
func resolveAixTarget(args []string, cmdName string) (string, error) {
	if len(args) > 0 {
		path := args[0]
		if !strings.HasSuffix(strings.ToLower(path), ".aix") {
			return "", fmt.Errorf("%q is not a .aix file — the Designer only imports .aix files", path)
		}
		fi, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("cannot read %q: %v", path, err)
		}
		if fi.IsDir() {
			return "", fmt.Errorf("%q is a directory, not a .aix file", path)
		}
		return path, nil
	}
	matches, err := globAixFiles(filepath.Join(getCwd(), "out"))
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no .aix in out/ — run `aixfy build` first, or pass the .aix path explicitly (`aixfy %s path/to/file.aix`)", cmdName)
	case 1:
		return matches[0], nil
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = filepath.Base(m)
		}
		sort.Strings(names)
		return "", fmt.Errorf("out/ holds %d .aix files (%s) — pass the one to %s explicitly (`aixfy %s out/<name>.aix`)", len(matches), strings.Join(names, ", "), cmdName, cmdName)
	}
}

// checkAix runs every Designer import check on one .aix file and
// collects ALL defects instead of stopping at the first, so the
// developer sees everything wrong in one run. Checks that depend
// on a missing input are skipped (their absence is already the
// reported defect).
func checkAix(path string) *checkResult {
	result := &checkResult{path: path}
	if fi, err := os.Stat(path); err == nil {
		result.size = fi.Size()
	}
	zr, err := zip.OpenReader(path)
	if err != nil {
		result.errors = append(result.errors, fmt.Sprintf("not a readable .aix zip: %v — the file is truncated or not a zip at all, and the Designer cannot import it", err))
		return result
	}
	defer zr.Close()
	// A truncated zip can still "open": Go finds the end-of-directory
	// record of an inner STORED jar (classes.jar carries its own)
	// and returns that jar's entries as the outer file's — all
	// readable, all valid. Two structural checks catch that: the
	// outer end-of-directory record must sit at the very end of
	// the file, and its central directory must end where the
	// record begins. Only then is every entry read (CRC and
	// decompression), so corruption is reported as corruption
	// instead of as missing files.
	if err := verifyZipStructure(path); err != nil {
		result.errors = append(result.errors, fmt.Sprintf("not a readable .aix zip: %v — the file is truncated or corrupt, and the Designer cannot import it", err))
		return result
	}
	if err := verifyZipEntries(zr); err != nil {
		result.errors = append(result.errors, fmt.Sprintf("not a readable .aix zip: %v — the file is truncated or corrupt, and the Designer cannot import it", err))
		return result
	}
	if len(zr.File) == 0 {
		result.errors = append(result.errors, "empty zip — the .aix contains no files at all, and the Designer cannot import it")
		return result
	}
	// The four files MIT reads live at fixed paths under the
	// extension's package directory (<package>/components.json,
	// <package>/files/component_build_infos.json,
	// <package>/classes.jar,
	// <package>/files/AndroidRuntime.jar), so the lookup is keyed
	// by the path with that first segment stripped — a stray copy
	// at any other path (top level of the package dir, under
	// files/, or under another package) no longer satisfies it.
	// entryTop records the stripped segment for each key, so the
	// four files can also be checked to live under ONE package
	// directory (see checkAixPackageDirs).
	entries := make(map[string]*zip.File)
	entryTop := make(map[string]string)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rel, top := aixRelPath(f.Name)
		if _, ok := entries[rel]; !ok {
			entries[rel] = f
			entryTop[rel] = top
		}
	}

	components := checkDescriptors(entries, result)
	result.components = components
	buildInfos := checkBuildInfos(entries, result)
	checkAixPackageDirs(entries, entryTop, result)
	if len(components) > 0 && len(buildInfos) > 0 {
		checkDescriptorBuildInfoMatch(components, buildInfos, result)
	}
	classesJar, androidRuntime := checkClassJars(entries, result)
	if len(components) > 0 && (classesJar != nil || androidRuntime != nil) {
		checkComponentClasses(components, classesJar, androidRuntime, result)
	}
	// The descriptor's package directory is the only directory
	// MIT reads libraries, assets and native libs from (D5-L1,
	// D5-L2): the checks below are scoped to it.
	pkgDir, pkgKnown := descriptorPackageDir(entries, entryTop)
	if len(buildInfos) > 0 {
		checkBuildInfoLibraries(buildInfos, zr, result, pkgDir, pkgKnown)
		checkBuildInfoAssets(buildInfos, zr, result, pkgDir, pkgKnown)
		checkBuildInfoFeatures(buildInfos, result)
		checkAarNativeLibs(buildInfos, zr, result, pkgDir, pkgKnown)
	}
	checkAixNativeLibs(zr, result, pkgDir, pkgKnown)
	checkAixSize(path, result)
	return result
}

// verifyZipStructure checks the outer zip's end-of-central-directory
// record (PK\x05\x06) really closes the file: it must be the last
// record (allowing only its own comment after it), and the central
// directory it points at must end where the record begins. A
// truncated file fails here even when an inner STORED jar's own
// end-of-directory record lets the zip open with that jar's
// entries. Returns nil for a structurally sound zip.
func verifyZipStructure(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size := fi.Size()
	// The record is at most a 64 KB comment away from EOF.
	tail := size
	if tail > 65557 {
		tail = 65557
	}
	buf := make([]byte, tail)
	if _, err := f.ReadAt(buf, size-tail); err != nil {
		return err
	}
	// Scan backwards for the LAST end-of-directory signature: a
	// valid zip's own record is the last one in the file.
	off := -1
	for i := len(buf) - 22; i >= 0; i-- {
		if buf[i] == 'P' && buf[i+1] == 'K' && buf[i+2] == 0x05 && buf[i+3] == 0x06 {
			off = i
			break
		}
	}
	if off < 0 {
		return fmt.Errorf("no end-of-central-directory record found")
	}
	absOff := size - tail + int64(off)
	commentLen := int64(binary.LittleEndian.Uint16(buf[off+20:]))
	if absOff+22+commentLen != size {
		return fmt.Errorf("end-of-central-directory record ends %d bytes before the end of the file", size-(absOff+22+commentLen))
	}
	cdSize := int64(binary.LittleEndian.Uint32(buf[off+12:]))
	cdOffset := int64(binary.LittleEndian.Uint32(buf[off+16:]))
	if cdOffset+cdSize != absOff {
		return fmt.Errorf("central directory (offset %d, size %d) does not end where the end-of-central-directory record begins (%d)", cdOffset, cdSize, absOff)
	}
	return nil
}

// verifyZipEntries reads every entry of an opened zip to the end,
// so a truncated or corrupt file fails here with the real cause
// instead of passing the open and failing later as missing files.
func verifyZipEntries(zr *zip.ReadCloser) error {
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("cannot read entry %q: %v", f.Name, err)
		}
		_, err = io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return fmt.Errorf("cannot read entry %q: %v", f.Name, err)
		}
	}
	return nil
}

// parseMITJSONArray parses a JSON document the way MIT's
// ComponentServiceImpl.readComponents does: one object {...} or an
// array [...] of objects, anything else an error naming the file.
func parseMITJSONArray(data []byte, fileName string) ([]map[string]interface{}, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s is empty — not a valid component descriptor file", fileName)
	}
	var raw json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%s does not parse as JSON: %v", fileName, err)
	}
	var arr []map[string]interface{}
	switch trimmed[0] {
	case '{':
		var obj map[string]interface{}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Errorf("%s does not parse as JSON: %v", fileName, err)
		}
		arr = []map[string]interface{}{obj}
	case '[':
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("%s does not parse as JSON: %v", fileName, err)
		}
	default:
		return nil, fmt.Errorf("%s is not a valid component descriptor file — MIT expects one JSON object {...} or an array [...] of them", fileName)
	}
	return arr, nil
}

// nonEmptyString pulls a required non-empty string field out of a
// parsed JSON object, or reports it missing.
// categoryCheckConsequence names what MIT's Designer does with a
// non-EXTENSION categoryString, grounded in appinventor-sources:
// AbstractPalettePanel.showCategory returns false for
// UNINITIALIZED, FUTURE (unless the future-features flag is on)
// and INTERNAL (unless internal components are shown) — the
// component imports but never appears; any other valid category
// lands it in that drawer's palette instead of Extension; and
// ComponentCategory.valueOf throws on an unknown string, so the
// palette cannot load the component at all.
func categoryCheckConsequence(cat string) string {
	switch cat {
	case "UNINITIALIZED":
		return "MIT's palette hides UNINITIALIZED components outright (AbstractPalettePanel.showCategory returns false for it), so the import looks successful and the component never appears"
	case "FUTURE":
		return "MIT's palette hides FUTURE components unless the future-features flag is enabled, so the import looks successful and the component never appears"
	case "INTERNAL":
		return "MIT's palette hides INTERNAL components unless internal components are shown, so the import looks successful and the component never appears"
	case "USERINTERFACE", "LAYOUT", "MEDIA", "ANIMATION", "MAPS", "CHARTS", "DATASCIENCE", "SENSORS", "SOCIAL", "STORAGE", "CONNECTIVITY", "LEGOMINDSTORMS", "EXPERIMENTAL":
		return fmt.Sprintf("MIT's Designer puts it in the %s drawer instead of Extension, where nobody looks for an extension", cat)
	default:
		return fmt.Sprintf("ComponentCategory.valueOf(%q) throws in MIT's Designer, so the palette cannot load the component at all", cat)
	}
}

func nonEmptyString(obj map[string]interface{}, key string) (string, bool) {
	v, ok := obj[key]
	if !ok || v == nil {
		return "", false
	}
	s, ok := v.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}

// aixRelPath strips the extension's package directory (the
// first path segment) from a .aix entry name, returning the
// path MIT reads from and the stripped segment. An entry at
// the top level of the zip has no package directory, so its
// top is "".
func aixRelPath(name string) (rel, top string) {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:], name[:i]
	}
	return name, ""
}

// descriptorPackageDir returns the package directory the
// descriptor (components.json, or legacy component.json) lives
// under — the directory MIT reads every other file from — and
// whether a descriptor was found at all. A top-level
// descriptor has package directory "".
func descriptorPackageDir(entries map[string]*zip.File, entryTop map[string]string) (string, bool) {
	key := "components.json"
	if _, ok := entries[key]; !ok {
		key = "component.json"
	}
	top, ok := entryTop[key]
	if !ok {
		return "", false
	}
	return top, true
}

// aixEntryUnderPkg returns the path MIT reads an .aix entry
// from (the path with the package directory stripped), but
// only when the entry really lives under the descriptor's
// package directory (D5-L1, D5-L2): a library, asset or native
// lib filed under any other top-level directory is dead weight
// MIT never reads, so it must neither satisfy a listing nor be
// validated as if it were the extension's own. When the
// package directory is not known (no descriptor at all — the
// file already fails for that), the old first-segment strip
// applies, so no extra noise is added to that failure.
func aixEntryUnderPkg(name, pkgDir string, pkgKnown bool) (string, bool) {
	rel, top := aixRelPath(name)
	if !pkgKnown || top == pkgDir {
		return rel, true
	}
	return "", false
}

// checkAixPackageDirs requires the four files MIT reads — the
// descriptor, the build infos and the two jars — to live under
// ONE package directory in the .aix. The build server reads
// them all from a single directory
// (assets/external_comps/<package>/), so a descriptor from
// another package than the build infos (or a stray top-level
// copy of any of them) imports into the Designer and then fails
// the app build. Files that are missing altogether already have
// their own error and are skipped here.
func checkAixPackageDirs(entries map[string]*zip.File, entryTop map[string]string, result *checkResult) {
	descKey := "components.json"
	if _, ok := entries[descKey]; !ok {
		descKey = "component.json"
	}
	biKey := "files/component_build_infos.json"
	if _, ok := entries[biKey]; !ok {
		biKey = "files/component_build_info.json"
	}
	keys := []string{descKey, biKey, "classes.jar", "files/AndroidRuntime.jar"}
	var found []string
	distinct := make(map[string]bool)
	for _, k := range keys {
		f, ok := entries[k]
		if !ok {
			continue
		}
		found = append(found, f.Name)
		distinct[entryTop[k]] = true
	}
	if len(found) < 2 {
		return
	}
	if len(distinct) == 1 {
		for top := range distinct {
			if top != "" {
				return
			}
		}
	}
	result.errors = append(result.errors, fmt.Sprintf("the .aix's descriptor, build infos and jars do not all sit under one package directory (%s) — MIT's build server reads them all from a single directory (assets/external_comps/<package>/), so the app build fails even though the Designer imports the .aix; keep every file under the same <package>/ directory", strings.Join(found, ", ")))
}

// checkDescriptors validates components.json (or legacy
// component.json): it must exist, parse, hold at least one
// descriptor, and every descriptor needs a non-empty "type" and
// "name". Duplicate types fail.
func checkDescriptors(entries map[string]*zip.File, result *checkResult) []checkComponent {
	f, fileName := entries["components.json"], "components.json"
	if f == nil {
		f, fileName = entries["component.json"], "component.json"
	}
	if f == nil {
		result.errors = append(result.errors, "no components.json (or legacy component.json) in the .aix — the Designer refuses the upload: \"Uploaded file does not contain any component definition files.\"")
		return nil
	}
	data, err := readZipEntry(f)
	if err != nil {
		result.errors = append(result.errors, fmt.Sprintf("cannot read %s from the .aix: %v", fileName, err))
		return nil
	}
	descs, err := parseMITJSONArray(data, fileName)
	if err != nil {
		result.errors = append(result.errors, err.Error())
		return nil
	}
	if len(descs) == 0 {
		result.errors = append(result.errors, fmt.Sprintf("%s holds no component descriptors — the Designer refuses the upload: \"No valid component descriptors found in the extension.\"", fileName))
		return nil
	}
	var components []checkComponent
	seenTypes := make(map[string]string)
	for i, d := range descs {
		typ, ok := nonEmptyString(d, "type")
		if !ok {
			result.errors = append(result.errors, fmt.Sprintf("%s entry %d has no \"type\" — every component descriptor must name its fully-qualified class (MIT reads it with getString(\"type\"))", fileName, i))
			continue
		}
		name, ok := nonEmptyString(d, "name")
		if !ok {
			result.errors = append(result.errors, fmt.Sprintf("%s entry %d (type %s) has no \"name\" — every component descriptor must name the component (MIT reads it with getString(\"name\"))", fileName, i, typ))
			continue
		}
		cat, catOK := nonEmptyString(d, "categoryString")
		if !catOK {
			result.errors = append(result.errors, fmt.Sprintf("%s entry %d (type %s, %s) has no \"categoryString\" — MIT's Designer reads it with properties.get(\"categoryString\") when importing the component, so the component cannot reach any palette drawer; an extension's category must be ComponentCategory.EXTENSION", fileName, i, typ, name))
			continue
		}
		if cat != "EXTENSION" {
			result.errors = append(result.errors, fmt.Sprintf("%s entry %d (type %s, %s) has categoryString %q, not \"EXTENSION\" — %s", fileName, i, typ, name, cat, categoryCheckConsequence(cat)))
			continue
		}
		if prev, dup := seenTypes[typ]; dup {
			result.errors = append(result.errors, fmt.Sprintf("duplicate component type %q in %s (%s and %s declare it) — MIT collapses duplicate types into one entry, so the second component would silently never reach the Designer", typ, fileName, prev, name))
			continue
		}
		seenTypes[typ] = name
		version := ""
		if v, ok := d["version"]; ok && v != nil {
			version = fmt.Sprint(v)
		}
		components = append(components, checkComponent{name: name, typ: typ, version: version})
	}
	return components
}

// checkBuildInfos validates files/component_build_infos.json (or
// legacy files/component_build_info.json): it must exist and
// parse, and every entry needs a "type". The entries are returned
// for the cross-checks (descriptor match, libraries, assets).
func checkBuildInfos(entries map[string]*zip.File, result *checkResult) []map[string]interface{} {
	f, fileName := entries["files/component_build_infos.json"], "files/component_build_infos.json"
	if f == nil {
		f, fileName = entries["files/component_build_info.json"], "files/component_build_info.json"
	}
	if f == nil {
		result.errors = append(result.errors, "no files/component_build_infos.json (or legacy files/component_build_info.json) in the .aix — MIT's build server throws \"No component_build_info.json in extension\" for the component and the app build fails")
		return nil
	}
	data, err := readZipEntry(f)
	if err != nil {
		result.errors = append(result.errors, fmt.Sprintf("cannot read %s from the .aix: %v", fileName, err))
		return nil
	}
	infos, err := parseMITJSONArray(data, fileName)
	if err != nil {
		result.errors = append(result.errors, err.Error())
		return nil
	}
	if len(infos) == 0 {
		result.errors = append(result.errors, fmt.Sprintf("%s holds no component build info entries — every component needs one", fileName))
		return nil
	}
	var out []map[string]interface{}
	seen := make(map[string]bool)
	for i, info := range infos {
		typ, ok := nonEmptyString(info, "type")
		if !ok {
			result.errors = append(result.errors, fmt.Sprintf("%s entry %d has no \"type\" — every build-info entry must name its component (MIT reads it with getString(\"type\"))", fileName, i))
			continue
		}
		if seen[typ] {
			result.errors = append(result.errors, fmt.Sprintf("duplicate build-info entry for type %q in %s", typ, fileName))
			continue
		}
		seen[typ] = true
		out = append(out, info)
	}
	return out
}

// checkDescriptorBuildInfoMatch requires every descriptor type to
// have a build-info entry (without one the build server has no
// libraries, permissions or manifest pieces for the component),
// and warns about build-info entries no descriptor claims.
func checkDescriptorBuildInfoMatch(components []checkComponent, buildInfos []map[string]interface{}, result *checkResult) {
	have := make(map[string]bool)
	for _, info := range buildInfos {
		if typ, ok := info["type"].(string); ok {
			have[typ] = true
		}
	}
	for _, c := range components {
		if !have[c.typ] {
			result.errors = append(result.errors, fmt.Sprintf("component %q (%s) has no entry in component_build_infos.json — MIT's build server reads the component's libraries, permissions and manifest pieces from there, so the app build cannot use this component", c.name, c.typ))
		}
	}
	for typ := range have {
		found := false
		for _, c := range components {
			if c.typ == typ {
				found = true
				break
			}
		}
		if !found {
			result.warnings = append(result.warnings, fmt.Sprintf("component_build_infos.json has an entry for type %q but components.json declares no such component — the entry is dead weight the Designer never shows", typ))
		}
	}
}

// checkClassJars requires the two jars that carry the component's
// own code to be present — classes.jar (Companion) and
// files/AndroidRuntime.jar (app-build classpath) — and returns the
// classes each one holds, as fully-qualified names. classes.jar is
// a dex jar (its classes live in classes.dex — see dex.go), while
// files/AndroidRuntime.jar is a plain jar of .class files.
func checkClassJars(entries map[string]*zip.File, result *checkResult) (map[string]bool, map[string]bool) {
	readJar := func(base, what string, list func([]byte) (map[string]bool, error)) map[string]bool {
		f := entries[base]
		if f == nil {
			result.errors = append(result.errors, fmt.Sprintf("no %s in the .aix — %s", what, jarMissingWhy(base)))
			return nil
		}
		data, err := readZipEntry(f)
		if err != nil {
			result.errors = append(result.errors, fmt.Sprintf("cannot read %s from the .aix: %v", what, err))
			return nil
		}
		names, err := list(data)
		if err != nil {
			result.errors = append(result.errors, fmt.Sprintf("%s in the .aix is not a readable jar: %v", what, err))
			return nil
		}
		return names
	}
	classesJar := readJar("classes.jar", "classes.jar", dexJarClassNames)
	androidRuntime := readJar("files/AndroidRuntime.jar", "files/AndroidRuntime.jar", jarBytesClassNames)
	return classesJar, androidRuntime
}

// jarMissingWhy names the MIT consumer that breaks when a jar is
// missing from the .aix.
func jarMissingWhy(base string) string {
	switch base {
	case "classes.jar":
		return "the Companion loads the component from classes.jar (ReplForm.loadComponents throws \"Extension ... does not exist\" without it), so live testing this extension fails"
	default:
		return "MIT's build server puts files/AndroidRuntime.jar on the app-build compile classpath (GenerateClasses), so the APK build fails without it"
	}
}

// checkComponentClasses requires every declared component type to
// exist as a class in BOTH classes.jar and files/AndroidRuntime.jar
// (see checkClassJars for why each one matters on its own), with a
// "did you mean" hint from the real contents of the jar that lacks
// it.
func checkComponentClasses(components []checkComponent, classesJar, androidRuntime map[string]bool, result *checkResult) {
	checkOne := func(classes map[string]bool, jarName, consumer string) {
		if classes == nil {
			return
		}
		sorted := make([]string, 0, len(classes))
		for name := range classes {
			sorted = append(sorted, name)
		}
		sort.Strings(sorted)
		for _, c := range components {
			if classes[c.typ] {
				continue
			}
			line := fmt.Sprintf("component %q declares type %q but %s holds no such class — %s", c.name, c.typ, jarName, consumer)
			if sug := suggestClasses(c.typ, sorted); len(sug) > 0 {
				quoted := make([]string, len(sug))
				for i, s := range sug {
					quoted[i] = fmt.Sprintf("%q", s)
				}
				line += fmt.Sprintf("; did you mean %s?", strings.Join(quoted, " or "))
			} else {
				line += "; no class with a similar name exists in that jar — check the spelling and the package"
			}
			result.errors = append(result.errors, line)
		}
	}
	checkOne(classesJar, "classes.jar", "the Companion loads the component's class from classes.jar for live testing (ReplForm.loadComponents)")
	checkOne(androidRuntime, "files/AndroidRuntime.jar", "MIT's build server compiles the app against files/AndroidRuntime.jar (GenerateClasses)")
}

// stringArray pulls an optional array of strings out of a parsed
// JSON object; a non-array or non-string entry is a defect naming
// the key, since MIT reads these keys as JSONArrays of strings.
func stringArray(obj map[string]interface{}, key string) ([]string, bool) {
	v, ok := obj[key]
	if !ok || v == nil {
		return nil, true
	}
	arr, ok := v.([]interface{})
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, e := range arr {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// checkBuildInfoLibraries requires every "libraries" entry to name
// a file the .aix ships under aars/ or files/ — that is where MIT
// reads each library from at app-build time, verbatim from the
// build-info string. The shipped set is keyed by the full path
// under the package dir (<package>/aars/<name>), not by basename:
// a bare basename used to pass a library shipped only at
// aars/sub/gone.aar (MIT reads aars/gone.aar and the app build
// fails), and to fail an entry "sub/gone.aar" that exists exactly
// where MIT reads it. The directory is suffix-specific (D6-L1):
// MIT reads a .aar only from aars/ (AttachAarLibs) and a .jar
// only from files/ (GenerateClasses), so a listed .aar shipped
// only under files/ — or a listed .jar shipped only under aars/
// — fails here naming the directory it belongs in. Any other
// suffix keeps the either-dir rule.
func checkBuildInfoLibraries(buildInfos []map[string]interface{}, zr *zip.ReadCloser, result *checkResult, pkgDir string, pkgKnown bool) {
	shipped := make(map[string]bool)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		// Entries live under the package dir
		// (<package>/aars/<name>); strip that first segment so
		// the key is the path MIT reads from — and only entries
		// under the descriptor's package dir count (D5-L2), so
		// a library filed under another top-level directory
		// never satisfies a listing MIT reads only from
		// <package>/aars/ or <package>/files/.
		rel, ok := aixEntryUnderPkg(f.Name, pkgDir, pkgKnown)
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		if len(parts) >= 2 && (parts[0] == "aars" || parts[0] == "files") {
			shipped[rel] = true
		}
	}
	for _, info := range buildInfos {
		typ, _ := info["type"].(string)
		libs, ok := stringArray(info, "libraries")
		if !ok {
			result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q has a \"libraries\" value that is not an array of strings", typ))
			continue
		}
		for _, lib := range libs {
			if lib == "" {
				continue
			}
			// MIT reads each library from exactly one
			// directory, by suffix (D6-L1): a .aar only
			// from aars/, a .jar only from files/. The
			// either-dir check below is only for a suffix
			// neither consumer claims.
			dir := "aars/ or files/"
			ok := shipped["aars/"+lib] || shipped["files/"+lib]
			switch {
			case strings.HasSuffix(strings.ToLower(lib), ".aar"):
				dir = "aars/"
				ok = shipped["aars/"+lib]
			case strings.HasSuffix(strings.ToLower(lib), ".jar"):
				dir = "files/"
				ok = shipped["files/"+lib]
			}
			if !ok {
				result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q lists library %q but the .aix ships no such file under %s — MIT's build server reads every library from there and the app build fails without it", typ, lib, dir))
			}
		}
	}
}

// checkBuildInfoAssets requires every "assets" entry to exist at
// <package>/assets/<name> in the .aix — that is where MIT copies
// it from into the APK at app-build time.
func checkBuildInfoAssets(buildInfos []map[string]interface{}, zr *zip.ReadCloser, result *checkResult, pkgDir string, pkgKnown bool) {
	shipped := make(map[string]bool)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		// Assets live at <package>/assets/<name>: key by the
		// full path with the package directory stripped, so an
		// asset filed under files/ (or under any directory
		// that merely contains an `assets` segment) no longer
		// satisfies a listing MIT reads only from assets/ —
		// and only entries under the descriptor's package dir
		// count at all (D5-L2).
		if rel, ok := aixEntryUnderPkg(f.Name, pkgDir, pkgKnown); ok && strings.HasPrefix(rel, "assets/") {
			shipped[rel] = true
		}
	}
	for _, info := range buildInfos {
		typ, _ := info["type"].(string)
		assets, ok := stringArray(info, "assets")
		if !ok {
			result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q has an \"assets\" value that is not an array of strings", typ))
			continue
		}
		for _, asset := range assets {
			if asset == "" {
				continue
			}
			if !shipped["assets/"+asset] {
				result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q lists asset %q but the .aix ships no file at <package>/assets/%s — MIT's build server copies every listed asset from there into the APK and the app build fails without it", typ, asset, filepath.Base(asset)))
			}
		}
	}
}

// checkBuildInfoFeatures fails the check on a <uses-feature>
// that can never link (D-R6): android:name together with
// android:glEsVersion, which aapt2 rejects at link time
// ("cannot define both android:name and android:glEsVersion").
// The build fails on the same fragment before producing the
// .aix (validateBuildInfoFeatures); the check catches a
// hand-made or older .aix that carries one anyway. A
// glEsVersion-only fragment (no name) is the valid OpenGL ES
// requirement form and passes.
func checkBuildInfoFeatures(buildInfos []map[string]interface{}, result *checkResult) {
	for _, info := range buildInfos {
		typ, _ := info["type"].(string)
		feats, ok := stringArray(info, "features")
		if !ok {
			if _, present := info["features"]; present {
				result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q has a \"features\" value that is not an array of strings", typ))
			}
			continue
		}
		for _, f := range feats {
			if apkFeatureInvalid(f) {
				result.errors = append(result.errors, fmt.Sprintf("component_build_infos.json entry for %q declares %s — a <uses-feature> cannot carry both android:name and android:glEsVersion (aapt2 rejects it at link time), so no APK can ever be built from this extension: drop glEsVersion (or drop name) in the @FeatureElement annotation", typ, strings.TrimSpace(f)))
			}
		}
	}
}

// checkAarNativeLibs validates the jni/ .so files inside every
// .aar the .aix ships (D-R1): a misaligned .so fails the check —
// the extension would crash on 16 KB page-size devices in a
// real MIT-built app too, not just in the test APK — and a .so
// under an ABI the test APK does not ship only warns (D-R9).
// An AAR the build infos list but the .aix does not ship is
// already reported by checkBuildInfoLibraries and skipped here.
func checkAarNativeLibs(buildInfos []map[string]interface{}, zr *zip.ReadCloser, result *checkResult, pkgDir string, pkgKnown bool) {
	// AARs are keyed three ways: by full zip path, by the path
	// under aars/ (so a build-info entry like "sub/x.aar"
	// finds <package>/aars/sub/x.aar), and by basename (the
	// bare names the build writes). Basename-only keying used
	// to miss a pathed library entry entirely — and silently
	// skip its native-lib inspection — and to collapse two
	// same-basename AARs to last-wins.
	aars := make(map[string]*zip.File)
	aarsByRel := make(map[string]*zip.File)
	aarsByBase := make(map[string]*zip.File)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(f.Name), ".aar") {
			continue
		}
		// Only AARs under the descriptor's package dir are
		// MIT's to read (D5-L2): one filed under another
		// top-level directory must not be inspected as if it
		// were the listed library. The rel path is the path
		// under the package dir, so "aars" is its first
		// segment when it is one at all.
		rel, ok := aixEntryUnderPkg(f.Name, pkgDir, pkgKnown)
		if !ok {
			continue
		}
		parts := strings.Split(rel, "/")
		idx := -1
		for i, p := range parts {
			if p == "aars" {
				idx = i
				break
			}
		}
		if idx < 0 {
			continue
		}
		aars[f.Name] = f
		if rel := strings.Join(parts[idx+1:], "/"); rel != "" {
			if _, ok := aarsByRel[rel]; !ok {
				aarsByRel[rel] = f
			}
		}
		if base := parts[len(parts)-1]; base != "" {
			if _, ok := aarsByBase[base]; !ok {
				aarsByBase[base] = f
			}
		}
	}
	seen := make(map[string]bool)
	for _, info := range buildInfos {
		libs, ok := stringArray(info, "libraries")
		if !ok {
			continue
		}
		for _, lib := range libs {
			if !strings.HasSuffix(strings.ToLower(lib), ".aar") || seen[lib] {
				continue
			}
			seen[lib] = true
			f := aars[lib]
			if f == nil {
				f = aarsByRel[lib]
			}
			if f == nil {
				f = aarsByBase[filepath.Base(lib)]
			}
			if f == nil {
				// A library the build infos list but no
				// lookup finds is named loudly instead of
				// silently skipped: its native libraries
				// were never inspected.
				result.warnings = append(result.warnings, fmt.Sprintf("component_build_infos.json lists AAR %q but the .aix holds no such AAR — its native libraries were not inspected", lib))
				continue
			}
			data, err := readZipEntry(f)
			if err != nil {
				result.errors = append(result.errors, fmt.Sprintf("cannot read AAR %q from the .aix: %v", lib, err))
				continue
			}
			inner, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				result.errors = append(result.errors, fmt.Sprintf("AAR %q in the .aix is not a readable zip: %v", lib, err))
				continue
			}
			warns, err := inspectAarSoEntries(inner, lib)
			result.warnings = append(result.warnings, warns...)
			if err != nil {
				result.errors = append(result.errors, err.Error())
			}
		}
	}
}

// checkAixNativeLibs validates the extension's own native
// libraries (files/<abi>/*.so in the .aix, D-R1): the build
// validates native.jni_libs, but a hand-made .aix can carry a
// misaligned .so past the build — and the check is the gate
// before `aixfy apk`, so it fails here too. A .so under an
// ABI the test APK does not ship only warns (D-R9).
func checkAixNativeLibs(zr *zip.ReadCloser, result *checkResult, pkgDir string, pkgKnown bool) {
	tmpDir, err := os.MkdirTemp("", "aixfy-aix-so-*")
	if err != nil {
		result.errors = append(result.errors, fmt.Sprintf("cannot create temp dir to check the native libraries in the .aix: %v", err))
		return
	}
	defer os.RemoveAll(tmpDir)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".so") {
			continue
		}
		// A native lib is carried only at <package>/files/<abi>/
		// <name>.so under the descriptor's package directory —
		// or, for a top-level descriptor, at top-level
		// files/<abi>/<name>.so with no package directory
		// (D4-L3). That is the two shapes `aixfy apk` stages,
		// and no more (D5-L1): a .so under any other top-level
		// directory (otherpkg/files/<abi>/) is dead weight
		// neither MIT nor `apk` ever reads, so the 4-part
		// case is scoped to the package dir. The 3-part
		// top-level case stays as it was (D4-L3 pins it):
		// a top-level files/<abi>/*.so is validated
		// whichever layout the descriptor uses.
		parts := strings.Split(f.Name, "/")
		var abi, name, display string
		switch {
		case len(parts) == 4 && parts[1] == "files" && (!pkgKnown || parts[0] == pkgDir):
			abi, name, display = parts[2], parts[3], f.Name
		case len(parts) == 3 && parts[0] == "files":
			abi, name, display = parts[1], parts[2], f.Name
		default:
			continue
		}
		if !apkKnownABIs[abi] {
			result.warnings = append(result.warnings, fmt.Sprintf("the .aix ships native library %s, but ABI %s is not one the test APK ships (arm64-v8a, armeabi-v7a, x86, x86_64) — the library is dropped from the test APK", display, abi))
			continue
		}
		data, err := readZipEntry(f)
		if err != nil {
			result.errors = append(result.errors, fmt.Sprintf("cannot read native library %s from the .aix: %v", display, err))
			continue
		}
		tmp := filepath.Join(tmpDir, abi+"-"+name)
		if err := os.WriteFile(tmp, data, 0644); err != nil {
			result.errors = append(result.errors, fmt.Sprintf("cannot stage native library %s for checking: %v", display, err))
			continue
		}
		if err := checkELFMatchesABI(tmp, abi); err != nil {
			result.errors = append(result.errors, fmt.Sprintf("native library %s in the .aix %v — the app will crash on 16 KB page-size devices unless the library is rebuilt or dropped", display, err))
		}
	}
}

// aixSizeHeadroomWarnBytes is the headroom below the 4 MB Designer
// limit at which `aixfy check` warns even though the .aix still
// imports: at 3.61 MB only ~405 KB of headroom is left, and the
// next dependency added can push the extension over the limit with
// no warning until it is already too big (M-3). Warning only, never
// a failure — like the oversize warning below and the build's own
// rule.
const aixSizeHeadroomWarnBytes = 500 * 1024

// checkAixSize warns loudly when the .aix is over the 4 MB
// Designer limit, naming the size and the biggest entries — but
// never fails the check, mirroring the build's own rule that an
// oversize .aix still builds and publishes. It also warns when the
// .aix is under the limit but within aixSizeHeadroomWarnBytes of
// it, so an author shipping close to the limit hears about it
// before the next dependency tips it over.
func checkAixSize(path string, result *checkResult) {
	if result.size > MaxAixSizeBytes {
		var b strings.Builder
		fmt.Fprintf(&b, "%s is %s, OVER the 4 MB Designer limit (%d bytes) — the Designer refuses extensions over 4 MB, so this .aix cannot be imported until you shrink it", filepath.Base(path), formatBytes(result.size), MaxAixSizeBytes)
		if libs := nativeLibsFromAix(path); len(libs) > 0 {
			var nativeTotal int64
			fmt.Fprintf(&b, "; native libraries:")
			for _, lib := range libs {
				nativeTotal += lib.StrippedSize
				fmt.Fprintf(&b, " %s (%s) %s", lib.Name, lib.ABI, formatBytes(lib.StrippedSize))
			}
			fmt.Fprintf(&b, " — native total %s", formatBytes(nativeTotal))
		}
		if top, err := largestZipEntries(path, 5); err == nil && len(top) > 0 {
			fmt.Fprintf(&b, "; biggest entries in the .aix:")
			for _, e := range top {
				fmt.Fprintf(&b, " %s %s", e.name, formatBytes(e.size))
			}
		}
		fmt.Fprintf(&b, ". Shrink the extension: strip the .so files (on by default), ship fewer ABIs with native.target_abis, or shrink the Java side with R8 (R8: true).")
		result.warnings = append(result.warnings, b.String())
		return
	}
	if headroom := MaxAixSizeBytes - result.size; headroom < aixSizeHeadroomWarnBytes {
		var b strings.Builder
		fmt.Fprintf(&b, "%s is %s, only %s under the 4 MB Designer limit — the next dependency you add may push it over, and the Designer refuses extensions over 4 MB", filepath.Base(path), formatBytes(result.size), formatBytes(headroom))
		if top, err := largestZipEntries(path, 5); err == nil && len(top) > 0 {
			fmt.Fprintf(&b, "; biggest entries in the .aix:")
			for _, e := range top {
				fmt.Fprintf(&b, " %s %s", e.name, formatBytes(e.size))
			}
		}
		fmt.Fprintf(&b, ". Shrink the extension: ship fewer ABIs with native.target_abis, or shrink the Java side with R8 (R8: true).")
		result.warnings = append(result.warnings, b.String())
	}
}
