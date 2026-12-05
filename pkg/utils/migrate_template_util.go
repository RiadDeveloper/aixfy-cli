package utils

import (
	"archive/zip"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// EscapeJavaString escapes a value for embedding in a Java/Kotlin
// string literal: backslashes first, then quotes and control
// characters. The old builders only escaped `"`, so a `\`, newline or
// tab in a description/license/helpUrl injected a raw newline into
// the generated source and broke compilation.
//
// `$` is escaped as `\u0024`, NOT as `\$`: `$` starts a string
// template in Kotlin (`$name`, `${...}`), so a description like
// "Costs $5" breaks a Kotlin source file — but `\$` is an illegal
// escape in Java, and this function feeds both languages, so the
// `\u` form (valid in both, and invisible to Kotlin's template
// scanner, which only sees a literal `$` in the source) is the one
// that works everywhere. U+2028/U+2029 are Unicode line separators:
// javac 17 and kotlinc both accept them raw inside a literal, but
// other tooling that reads the generated source (editors, linters,
// anything splitting lines on them) treats the literal as ended
// mid-line, so they are escaped too — the runtime value is
// identical either way.
func EscapeJavaString(v string) string {
	var b strings.Builder
	for _, r := range v {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\u0024`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\u2028', '\u2029':
			// U+2028 LINE SEPARATOR / U+2029 PARAGRAPH
			// SEPARATOR: Unicode line separators — escaped so
			// no line-splitting reader ever sees the literal
			// end mid-line (see the function comment).
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			if r < 0x20 {
				// Any other control character: a raw byte in a
				// string literal breaks compilation (or worse,
				// silently changes the value) — \u escape it.
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// classLineRe matches any class declaration line, Java or Kotlin:
// public/final/abstract/open/sealed/data/internal class <Name>.
var classLineRe = regexp.MustCompile(`^\s*(?:public\s+)?(?:final\s+|abstract\s+|open\s+|sealed\s+|data\s+|internal\s+)*class\s+[A-Za-z_][A-Za-z0-9_]*`)

// ComponentMetadata represents the component structure in components.json
type ComponentMetadata struct {
	Name          string `json:"name"`
	IconName      string `json:"iconName"`
	HelpUrl       string `json:"helpUrl"`
	LicenseName   string `json:"licenseName"`
	VersionName   string `json:"versionName"`
	Version       int    `json:"version"`
	HelpString    string `json:"helpString"`
	AndroidMinSdk int    `json:"androidMinSdk"`
}

// flexInt decodes a JSON number or a numeric string: the processor
// (MetadataGenerator.kt puts version.toString()) and MIT both write
// version/androidMinSdk as strings ("1", "7"), while hand-written
// fixtures use numbers. A missing field is 0.
func flexInt(raw json.RawMessage) (int, error) {
	if len(raw) == 0 {
		return 0, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return n, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return 0, err
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("not a number: %q", s)
	}
	return v, nil
}

// UnmarshalJSON accepts version/androidMinSdk as a JSON number or a
// numeric string (see flexInt). Without it ReadAixMetadata failed
// on every real .aix with "cannot unmarshal string into Go struct
// field .0.version of type int".
func (m *ComponentMetadata) UnmarshalJSON(data []byte) error {
	type Alias ComponentMetadata
	aux := &struct {
		Version       json.RawMessage `json:"version"`
		AndroidMinSdk json.RawMessage `json:"androidMinSdk"`
		*Alias
	}{Alias: (*Alias)(m)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	v, err := flexInt(aux.Version)
	if err != nil {
		return fmt.Errorf("invalid version in components.json: %v", err)
	}
	m.Version = v
	v, err = flexInt(aux.AndroidMinSdk)
	if err != nil {
		return fmt.Errorf("invalid androidMinSdk in components.json: %v", err)
	}
	m.AndroidMinSdk = v
	return nil
}

// ComponentBuildInfo represents the build info in component_build_infos.json
type ComponentBuildInfo struct {
	Type               string   `json:"type"`
	AndroidMinSdk      []string `json:"androidMinSdk"`
	Permissions        []string `json:"permissions"`
	Activities         []string `json:"activities"`
	BroadcastReceiver  []string `json:"broadcastReceiver"`
	BroadcastReceivers []string `json:"broadcastReceivers"`
	ContentProviders   []string `json:"contentProviders"`
	Metadata           []string `json:"metadata"`
	Services           []string `json:"services"`
	ActivityMetadata   []string `json:"activityMetadata"`
	Queries            []string `json:"queries"`
	// Native holds the "native" build-info array: .so file names
	// plus MIT's ABI suffix (-v7a / -v8a / -x8a, unsuffixed for
	// armeabi), as emitted by the annotation processor from
	// @UsesNativeLibraries. The old "nativeLibs" key never existed
	// in MIT source and is not read by the build server.
	Native []string `json:"native"`
	// The @Uses* keys, as emitted by the annotation processor
	// (and, for "libraries", extended by the build with the
	// shipped AAR / shared-jar names). "libraries" is written
	// by the processor even when empty: MIT's
	// ExternalComponentGenerator reads it with
	// getJSONArray("libraries"), which throws when the key is
	// missing.
	Libraries []string `json:"libraries"`
	Assets    []string `json:"assets"`
	Xmls      []string `json:"xmls"`
	Features  []string `json:"features"`
	// PermissionConstraints holds the "permissionConstraints"
	// object: permission name -> its constraint. Omitted by the
	// processor when a component has no constraints.
	PermissionConstraints map[string]PermissionConstraint `json:"permissionConstraints"`
	// Conditionals holds the "conditionals" object: block name ->
	// per-key arrays, plus "permissionConstraints" as block name
	// -> permission name -> constraint. Kept as raw JSON because
	// the two shapes share one object.
	Conditionals map[string]map[string]json.RawMessage `json:"conditionals"`
}

// PermissionConstraint is one entry of the "permissionConstraints"
// build-info object, as MIT renders it: maxSdkVersion only when
// > 0, usesPermissionFlags only when non-empty.
type PermissionConstraint struct {
	MaxSdkVersion       int    `json:"maxSdkVersion,omitempty"`
	UsesPermissionFlags string `json:"usesPermissionFlags,omitempty"`
}

// Ant XML structures for build.xml parsing
type AntCopy struct {
	File   string `xml:"file,attr"`
	ToFile string `xml:"toFile,attr"`
}

// UnmarshalXML accepts both spellings of the copy destination
// attribute: Ant's own spelling is lowercase `tofile` (and MIT's
// extension template uses it), but many build.xml files in the wild
// write camelCase `toFile`. encoding/xml matches attribute names
// case-sensitively, so the struct tag alone only ever parsed one of
// the two — with the other spelling ToFile came out empty, the
// mapping was skipped, and every library was reported unmapped.
func (c *AntCopy) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	type antCopy AntCopy // alias avoids recursion into this method
	var v antCopy
	if err := d.DecodeElement(&v, &start); err != nil {
		return err
	}
	*c = AntCopy(v)
	if c.ToFile == "" {
		for _, attr := range start.Attr {
			if strings.EqualFold(attr.Name.Local, "tofile") {
				c.ToFile = attr.Value
				break
			}
		}
	}
	return nil
}

type AntTarget struct {
	Name   string    `xml:"name,attr"`
	Copies []AntCopy `xml:"copy"`
}

type AntProject struct {
	Targets []AntTarget `xml:"target"`
}

// maxAixMetadataBytes caps one metadata JSON entry read from a
// .aix (D-P2-30): ReadAixMetadata used to io.ReadAll each entry
// unbounded, so a crafted .aix with a gigabytes-large
// components.json (highly compressible, tiny on disk) exhausted
// memory. Real metadata is kilobytes even for the biggest
// extensions, so 10 MiB is a generous budget — the same size as
// the release-JSON cap — and the failure names the entry instead
// of dying with an out-of-memory kill.
const maxAixMetadataBytes = 10 << 20

// readAixMetadataEntry reads one zip entry with the metadata cap:
// LimitReader(limit+1) so an entry that would push past the limit
// is detected instead of silently truncated.
func readAixMetadataEntry(rc io.ReadCloser, entryName string) ([]byte, error) {
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxAixMetadataBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxAixMetadataBytes {
		return nil, fmt.Errorf("%s exceeds the %d-byte metadata size limit", entryName, maxAixMetadataBytes)
	}
	return data, nil
}

// ReadAixMetadata extracts metadata from AIX ZIP
func ReadAixMetadata(aixPath string) ([]ComponentMetadata, []ComponentBuildInfo, error) {
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return nil, nil, err
	}
	defer r.Close()

	if len(r.File) == 0 {
		return nil, nil, fmt.Errorf("empty aix zip file")
	}

	// The root directory is the directory holding components.json,
	// not the first zip entry: a zip whose first entry is a stray
	// file used to look metadata up under a bogus root and report
	// "no components found" although the metadata was right there.
	// (The old len(firstParts)==0 guard could never trigger —
	// strings.Split always returns at least one element.)
	rootDir := ""
	foundComponents := false
	for _, f := range r.File {
		if f.Name == "components.json" {
			rootDir = ""
			foundComponents = true
			break
		}
		if strings.HasSuffix(f.Name, "/components.json") {
			rootDir = strings.TrimSuffix(f.Name, "/components.json")
			foundComponents = true
			break
		}
	}
	if !foundComponents {
		return nil, nil, fmt.Errorf("no components.json in .aix file %s", aixPath)
	}

	compPath := "components.json"
	infosPath := "files/component_build_infos.json"
	if rootDir != "" {
		compPath = rootDir + "/" + compPath
		infosPath = rootDir + "/" + infosPath
	}

	var components []ComponentMetadata
	var buildInfos []ComponentBuildInfo

	for _, f := range r.File {
		if f.Name == compPath {
			rc, err := f.Open()
			if err != nil {
				return nil, nil, err
			}
			data, err := readAixMetadataEntry(rc, compPath)
			if err != nil {
				return nil, nil, err
			}
			if err := json.Unmarshal(data, &components); err != nil {
				return nil, nil, fmt.Errorf("failed to parse components.json: %v", err)
			}
		}

		if f.Name == infosPath {
			rc, err := f.Open()
			if err != nil {
				return nil, nil, err
			}
			data, err := readAixMetadataEntry(rc, infosPath)
			if err != nil {
				return nil, nil, err
			}
			if err := json.Unmarshal(data, &buildInfos); err != nil {
				return nil, nil, fmt.Errorf("failed to parse component_build_infos.json: %v", err)
			}
		}
	}

	// P0-4: a .aix with components.json but no component_build_infos.json
	// used to return (components, nil, nil); callers index buildInfos[0]
	// and panic. Missing/empty build infos are an error now.
	if len(components) > 0 && len(buildInfos) == 0 {
		return nil, nil, fmt.Errorf(".aix has components.json but no component_build_infos.json — the .aix is incomplete")
	}
	for _, info := range buildInfos {
		if !strings.Contains(info.Type, ".") {
			return nil, nil, fmt.Errorf("component_build_infos.json has a component type without a package: %q", info.Type)
		}
	}

	return components, buildInfos, nil
}

// ExtractAixAssets extracts assets/ and aiwebres/ from AIX to destination directory
func ExtractAixAssets(aixPath string, destAssetsDir string) error {
	r, err := zip.OpenReader(aixPath)
	if err != nil {
		return err
	}
	defer r.Close()

	if len(r.File) == 0 {
		return fmt.Errorf("empty aix zip file")
	}
	// Same zip-bomb budget as Unzip: a crafted .aix with millions
	// of tiny entries, or entries expanding far past the archive
	// size, used to fill the disk unchecked.
	if len(r.File) > MaxUnzipEntries {
		return fmt.Errorf("%s: %d entries exceeds the %d-entry limit", aixPath, len(r.File), MaxUnzipEntries)
	}
	// The root directory is the directory holding the assets/ or
	// aiwebres/ tree, not the first zip entry: a zip whose first
	// entry is a stray file used to extract nothing at all, silently.
	// A flat .aix (assets/ at the top level) has an empty root. When
	// several entries match, the shallowest root wins, so a nested
	// sub/assets/ tree cannot shadow the real one.
	rootDir := ""
	foundAssets := false
	for _, f := range r.File {
		cand := ""
		candOK := false
		for _, marker := range []string{"/assets/", "/aiwebres/"} {
			if idx := strings.Index(f.Name, marker); idx >= 0 {
				cand, candOK = f.Name[:idx], true
				break
			}
		}
		if !candOK && (strings.HasPrefix(f.Name, "assets/") || strings.HasPrefix(f.Name, "aiwebres/")) {
			cand, candOK = "", true
		}
		if candOK && (!foundAssets || len(cand) < len(rootDir)) {
			rootDir, foundAssets = cand, true
		}
	}
	if !foundAssets {
		return nil
	}

	assetsPrefix := rootDir + "/assets/"
	aiwebresPrefix := rootDir + "/aiwebres/"
	if rootDir == "" {
		assetsPrefix = "assets/"
		aiwebresPrefix = "aiwebres/"
	}

	var total int64
	for _, f := range r.File {
		// A symlink entry must never be extracted (same rule
		// utils.Unzip uses, D-P2-31): its content is the link
		// target, and a link pointing outside dest must not be
		// materialised — even as a regular file carrying the
		// target text, which is what the old code produced
		// silently. Checked before the IsDir skip so a symlink
		// directory entry is refused too.
		if f.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink entries are not extracted", f.Name)
		}
		if f.FileInfo().IsDir() {
			continue
		}

		var relPath string
		if strings.HasPrefix(f.Name, assetsPrefix) {
			relPath = f.Name[len(assetsPrefix):]
		} else if strings.HasPrefix(f.Name, aiwebresPrefix) {
			relPath = f.Name[len(aiwebresPrefix):]
		} else {
			continue
		}

		destPath := filepath.Join(destAssetsDir, relPath)
		// ZipSlip guard (same rule utils.Unzip uses): a zip entry
		// like "../../evil" must never escape the destination dir.
		cleanDest := filepath.Clean(destAssetsDir) + string(os.PathSeparator)
		if !strings.HasPrefix(filepath.Clean(destPath), cleanDest) && filepath.Clean(destPath) != filepath.Clean(destAssetsDir) {
			return fmt.Errorf("aix entry %q escapes the assets directory", f.Name)
		}
		// A pre-existing symlink in any parent component would be
		// followed by MkdirAll and by the temp file below, landing
		// the extracted asset outside the destination.
		if err := checkNoSymlinkParents(destAssetsDir, filepath.Dir(destPath)); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(destPath), 0755); err != nil {
			return err
		}

		rc, err := f.Open()
		if err != nil {
			return err
		}

		// Atomic copy (temp file in the destination directory,
		// renamed into place, same pattern as CopyFile): a failed
		// copy used to leave a truncated asset behind and the
		// migration carried on with it.
		tmp, err := os.CreateTemp(filepath.Dir(destPath), ".aixfy-copy-*")
		if err != nil {
			rc.Close()
			return err
		}
		tmpName := tmp.Name()
		// Cap the copy at the remaining budget (+1 so an entry
		// that would push the total over the limit is detected
		// instead of silently truncated).
		remaining := MaxUnzipBytes - total
		written, err := io.Copy(tmp, io.LimitReader(rc, remaining+1))
		rc.Close()
		if err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return err
		}
		if written > remaining {
			tmp.Close()
			os.Remove(tmpName)
			return fmt.Errorf("%s: uncompressed size exceeds the %d-byte limit", aixPath, MaxUnzipBytes)
		}
		total += written
		if mode := f.Mode().Perm(); mode != 0 {
			tmp.Chmod(mode)
		}
		if err := tmp.Sync(); err != nil {
			tmp.Close()
			os.Remove(tmpName)
			return err
		}
		if err := tmp.Close(); err != nil {
			os.Remove(tmpName)
			return err
		}
		if err := os.Rename(tmpName, destPath); err != nil {
			os.Remove(tmpName)
			return err
		}
	}

	return nil
}

// GenerateAndroidManifest creates AndroidManifest.xml from build info.
// Multi-component extensions get ONE <application> holding every
// component's tags: the old code emitted a <component><application>
// nest per component, which is not valid AndroidManifest XML.
// Permissions are de-duplicated across components, and tag backslashes
// are preserved (only the JSON `\/` escape is unescaped — the old code
// stripped every backslash, mangling e.g. regexes in metadata values).
func GenerateAndroidManifest(buildInfos []ComponentBuildInfo, destProjectDir string) error {
	var sb strings.Builder
	sb.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	sb.WriteString("<manifest xmlns:android=\"http://schemas.android.com/apk/res/android\"\n")

	if len(buildInfos) == 0 {
		return fmt.Errorf("no component build info found")
	}
	for _, info := range buildInfos {
		if !strings.Contains(info.Type, ".") {
			return fmt.Errorf("invalid build info component type: %s", info.Type)
		}
	}
	firstType := buildInfos[0].Type
	lastDot := strings.LastIndex(firstType, ".")
	packageName := firstType[:lastDot]

	sb.WriteString("  package=\"")
	sb.WriteString(packageName)
	sb.WriteString("\">\n\n")

	cleanTag := func(tag string) string {
		cleaned := strings.TrimSpace(tag)
		cleaned = strings.ReplaceAll(cleaned, "\\/", "/")
		cleaned = strings.ReplaceAll(cleaned, "\n", "")
		return cleaned
	}

	sb.WriteString("  <application>\n")
	anyTags := false
	for _, info := range buildInfos {
		componentName := info.Type[strings.LastIndex(info.Type, ".")+1:]
		sb.WriteString("    <!-- component: " + componentName + " -->\n")
		var tags []string
		tags = append(tags, info.Activities...)
		tags = append(tags, info.BroadcastReceiver...)
		tags = append(tags, info.BroadcastReceivers...)
		tags = append(tags, info.ContentProviders...)
		tags = append(tags, info.Metadata...)
		tags = append(tags, info.Services...)
		tags = append(tags, info.ActivityMetadata...)
		for _, tag := range tags {
			anyTags = true
			sb.WriteString("    ")
			sb.WriteString(cleanTag(tag))
			sb.WriteString("\n")
		}
	}
	if !anyTags {
		sb.WriteString("    <!-- You can use any manifest tag that goes inside the <application> tag -->\n")
		sb.WriteString("    <!-- <service android:name=\"com.example.MyService\"> ... </service> -->\n")
	}
	sb.WriteString("  </application>\n\n")

	seenPerms := make(map[string]bool)
	var perms []string
	for _, info := range buildInfos {
		for _, perm := range info.Permissions {
			if !seenPerms[perm] {
				seenPerms[perm] = true
				perms = append(perms, perm)
			}
		}
	}
	if len(perms) == 0 {
		sb.WriteString("  <!-- <uses-permission android:name=\"android.permission.INTERNET\"/> -->\n")
	} else {
		for _, perm := range perms {
			sb.WriteString("  <uses-permission android:name=\"")
			sb.WriteString(perm)
			sb.WriteString("\"/>\n")
		}
		sb.WriteString("\n")
	}

	anyQueries := false
	for _, info := range buildInfos {
		if len(info.Queries) > 0 {
			anyQueries = true
		}
	}
	if !anyQueries {
		sb.WriteString("  <!-- <queries> ... </queries> -->\n")
	} else {
		sb.WriteString("  <queries>\n")
		for _, info := range buildInfos {
			for _, q := range info.Queries {
				cleaned := cleanTag(q)
				cleaned = strings.ReplaceAll(cleaned, "<intent / >", "<intent>")
				sb.WriteString("    ")
				sb.WriteString(cleaned)
				sb.WriteString("\n")
			}
		}
		sb.WriteString("  </queries>\n")
	}

	sb.WriteString("</manifest>")

	manifestPath := filepath.Join(destProjectDir, "src", "AndroidManifest.xml")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		return err
	}
	// D-P2-32: back up a hand-written manifest before
	// overwriting it — the old code destroyed it with no copy
	// anywhere. backupIfExists keeps the first
	// <path>.pre-aixfy.bak (the same convention the migration
	// scaffold uses for README/.gitignore/editor files).
	if err := backupIfExists(manifestPath); err != nil {
		return err
	}
	if err := os.WriteFile(manifestPath, []byte(sb.String()), 0644); err != nil {
		// The write failed midway (e.g. disk full) and may
		// have truncated the original: put the backup back
		// and say so, instead of leaving a half-written
		// manifest behind.
		if rerr := restoreManifestBackup(manifestPath); rerr != nil {
			return fmt.Errorf("failed to write %s: %v (failed to restore backup: %v)", manifestPath, err, rerr)
		}
		return fmt.Errorf("failed to write %s: %v (original restored from backup)", manifestPath, err)
	}
	return nil
}

// restoreManifestBackup copies <path>.pre-aixfy.bak back over
// path after a failed overwrite. CopyFile is atomic (temp file +
// rename) and preserves the backup's permission bits. When the
// backup predates this run (backupIfExists keeps the first one),
// the restored content is that first backup — the hand-written
// original — not the just-overwritten generated file, which a
// re-run regenerates.
func restoreManifestBackup(path string) error {
	bak := path + ".pre-aixfy.bak"
	if _, err := os.Stat(bak); err != nil {
		return err
	}
	return CopyFile(bak, path)
}

// StripLegacyAnnotations removes legacy class annotations.
// The annotation block ends at its closing paren (balanced-paren
// tracking), or at the next class declaration as a safety net — the
// old code only stopped skipping on a line with `public class` +
// `extends` + `AndroidNonvisibleComponent`, so a visible component, a
// Kotlin class, a multi-line header or a method-level annotation
// deleted the rest of the file.
func StripLegacyAnnotations(filePath string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	// Paren counting runs on comment- and literal-stripped source
	// (D-P2-29): a paren inside a comment or a string/char literal
	// is not a paren — counting it ended the skip too early (a
	// `)` in a comment left the annotation's tail behind as broken
	// code) or ran it too long (a `(` in a comment, or in `'('`,
	// deleted the real code after the annotation). The stripped
	// lines are only used for counting and for the class-declaration
	// safety net; the original lines are what get kept or dropped,
	// and the legacy import/annotation detection below still reads
	// the original lines (a comment line never starts with `@`,
	// so it cannot match there).
	codeLines := strings.Split(stripJavaLiterals(stripJavaComments(string(data))), "\n")
	var newLines []string
	skipping := false
	parenDepth := 0

	// parenDelta counts '(' minus ')' on one already-stripped line
	// — comments, strings, char literals and text blocks are blank
	// there, so there is no string state left to track. (The old
	// version tracked `"` state per line with an odd-backslash
	// rule; that logic now lives in stripJavaLiterals, which
	// handles escapes, char literals and multi-line raw strings.)
	parenDelta := func(line string) int {
		depth := 0
		for i := 0; i < len(line); i++ {
			switch line[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
		}
		return depth
	}

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)

		if skipping {
			// Safety net: a class declaration ends the annotation
			// block whatever its shape — keep the line. The check
			// runs on the stripped line so a `class` mention
			// inside a string or text block cannot end the skip
			// early (same blindness as D-P2-27).
			if classLineRe.MatchString(strings.TrimSpace(codeLines[i])) {
				skipping = false
				newLines = append(newLines, line)
				continue
			}
			parenDepth += parenDelta(codeLines[i])
			if parenDepth <= 0 {
				skipping = false
			}
			continue
		}

		isLegacyImport := strings.HasPrefix(trimmed, "import") && (strings.Contains(trimmed, "com.google.appinventor.components.annotations.androidmanifest.") ||
			strings.Contains(trimmed, "com.google.appinventor.components.common.ComponentCategory") ||
			(strings.Contains(trimmed, "com.google.appinventor.components.annotations.") && (strings.Contains(trimmed, "PermissionConstraint") ||
				strings.Contains(trimmed, "SimpleBroadcastReceiver") ||
				strings.Contains(trimmed, "SimpleObject") ||
				strings.Contains(trimmed, "SimplePropertyCopier") ||
				strings.Contains(trimmed, "UsesActivities") ||
				strings.Contains(trimmed, "UsesActivityMetadata") ||
				strings.Contains(trimmed, "UsesApplicationMetadata") ||
				strings.Contains(trimmed, "UsesInfoMetaData") ||
				strings.Contains(trimmed, "UsesAssets") ||
				strings.Contains(trimmed, "UsesBroadcastReceivers") ||
				strings.Contains(trimmed, "UsesContentProviders") ||
				strings.Contains(trimmed, "UsesLibraries") ||
				strings.Contains(trimmed, "UsesNativeLibraries") ||
				strings.Contains(trimmed, "UsesPermissions") ||
				strings.Contains(trimmed, "UsesQueries") ||
				strings.Contains(trimmed, "UsesServices") ||
				strings.Contains(trimmed, "UsesCoreLibraryDesugaring") ||
				strings.Contains(trimmed, "UsesApplicationAttributes") ||
				strings.Contains(trimmed, "UsesFeatures") ||
				strings.Contains(trimmed, "package-info"))))

		isLegacyAnnotation := strings.HasPrefix(trimmed, "@") && (strings.HasPrefix(trimmed, "@DesignerComponent") ||
			strings.HasPrefix(trimmed, "@PermissionConstraint") ||
			strings.HasPrefix(trimmed, "@SimpleBroadcastReceiver") ||
			strings.HasPrefix(trimmed, "@SimpleObject") ||
			strings.HasPrefix(trimmed, "@SimplePropertyCopier") ||
			strings.HasPrefix(trimmed, "@UsesActivities") ||
			strings.HasPrefix(trimmed, "@UsesActivityMetadata") ||
			strings.HasPrefix(trimmed, "@UsesApplicationMetadata") ||
			strings.Contains(trimmed, "@UsesInfoMetaData") ||
			strings.HasPrefix(trimmed, "@UsesAssets") ||
			strings.HasPrefix(trimmed, "@UsesBroadcastReceivers") ||
			strings.HasPrefix(trimmed, "@UsesContentProviders") ||
			strings.HasPrefix(trimmed, "@UsesLibraries") ||
			strings.HasPrefix(trimmed, "@UsesNativeLibraries") ||
			strings.HasPrefix(trimmed, "@UsesPermissions") ||
			strings.HasPrefix(trimmed, "@UsesQueries") ||
			strings.HasPrefix(trimmed, "@UsesServices") ||
			strings.HasPrefix(trimmed, "@package-info") ||
			strings.Contains(trimmed, "@UsesCoreLibraryDesugaring") ||
			strings.Contains(trimmed, "@UsesApplicationAttributes") ||
			strings.Contains(trimmed, "@UsesFeatures"))

		if isLegacyImport {
			continue
		}

		if isLegacyAnnotation {
			parenDepth = parenDelta(codeLines[i])
			if parenDepth > 0 {
				// Multi-line annotation: skip until the parens balance.
				skipping = true
			}
			continue
		}

		newLines = append(newLines, line)
	}

	return os.WriteFile(filePath, []byte(strings.Join(newLines, "\n")), 0644)
}

// InjectDesignerComponent prepends DesignerComponent annotation and handles imports
func InjectDesignerComponent(filePath string, designerComponent string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	// The class search runs on comment- AND literal-stripped
	// source: a `class <Name>` inside a string literal (or a text
	// block line starting with `class <Name>`) is not a
	// declaration, and matching it injected the annotation at the
	// wrong place (D-P2-27).
	codeLines := strings.Split(stripJavaLiterals(stripJavaComments(string(data))), "\n")

	// The annotation belongs on the component class, which is named
	// after the file — not on the first class line, which may be a
	// helper declared above it. Fall back to the first class
	// declaration when the file's class is not found by name.
	className := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	target := -1
	nameRe := regexp.MustCompile(`\bclass\s+` + regexp.QuoteMeta(className) + `\b`)
	for i, line := range codeLines {
		if nameRe.MatchString(line) {
			target = i
			break
		}
	}
	if target == -1 {
		for i, line := range codeLines {
			if classLineRe.MatchString(strings.TrimSpace(line)) {
				target = i
				break
			}
		}
	}
	if target == -1 {
		return fmt.Errorf("no class declaration found in %s — cannot inject @DesignerComponent", filePath)
	}

	var newLines []string
	for i, line := range lines {
		if i == target {
			newLines = append(newLines, designerComponent)
		}
		newLines = append(newLines, line)
	}

	srcContent := strings.Join(newLines, "\n")
	// A comment mentioning the import used to count as the import,
	// so no import was added and the annotation failed to compile.
	// A string literal mentioning it is the same blind spot
	// (D-P2-27): only real code counts.
	if !strings.Contains(stripJavaLiterals(stripJavaComments(srcContent)), "annotations.DesignerComponent") {
		importStr := "import com.google.appinventor.components.annotations.DesignerComponent;"
		if hasExtFold(filePath, ".kt") {
			importStr = "import com.google.appinventor.components.annotations.DesignerComponent"
		}
		// Insert after the package line — or at the top of the
		// file when there is none (a default-package file). The
		// old code silently added no import in that case.
		lines = strings.Split(srcContent, "\n")
		var finalLines []string
		importAdded := false
		for _, l := range lines {
			finalLines = append(finalLines, l)
			if !importAdded && strings.HasPrefix(strings.TrimSpace(l), "package ") {
				finalLines = append(finalLines, "", importStr)
				importAdded = true
			}
		}
		if !importAdded {
			finalLines = append([]string{importStr, ""}, finalLines...)
		}
		srcContent = strings.Join(finalLines, "\n")
	}

	return os.WriteFile(filePath, []byte(srcContent), 0644)
}

// ParseUsesLibraries parses @UsesLibraries annotation from code.
// The search runs on comment- and literal-stripped source
// (D-P2-35): a commented-out annotation — `// @UsesLibraries(...)`
// or inside `/* ... */` — used to be read as if it were live,
// and so did `@UsesLibraries` mentioned inside a string literal.
// Both strippers blank with spaces, preserving byte positions, so
// the annotation and its parens are located in the stripped text
// while the library names are read from the original at the same
// offsets. A quoted string inside a comment within the parens is
// skipped too (it is blank in the comment-stripped text).
func ParseUsesLibraries(filePath string) (map[string]bool, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	content := string(data)
	// code is the searchable text: comments and string/char
	// literals blanked, positions unchanged. noComments keeps
	// literals intact and blanks only comments, so a quoted
	// name found in the original can be checked against it.
	code := stripJavaLiterals(stripJavaComments(content))
	noComments := stripJavaComments(content)
	libs := make(map[string]bool)

	reStr := regexp.MustCompile(`"([^"]+)"`)
	cursor := 0
	for {
		rel := strings.Index(code[cursor:], "@UsesLibraries")
		if rel == -1 {
			break
		}
		idx := cursor + rel
		relParen := strings.Index(code[idx:], "(")
		if relParen == -1 {
			break
		}
		start := idx + relParen

		parenCount := 1
		end := -1
		for i := start + 1; i < len(code); i++ {
			if code[i] == '(' {
				parenCount++
			} else if code[i] == ')' {
				parenCount--
				if parenCount == 0 {
					end = i
					break
				}
			}
		}
		if end == -1 {
			break
		}

		decl := content[start+1 : end]
		for _, m := range reStr.FindAllStringSubmatchIndex(decl, -1) {
			libName := strings.TrimSpace(decl[m[2]:m[3]])
			if libName == "" {
				continue
			}
			// The name must survive comment-stripping at the
			// same span: a quoted string inside a comment in
			// the parens is spaces there, not the name.
			abs := start + 1 + m[2]
			if noComments[abs:abs+m[3]-m[2]] != decl[m[2]:m[3]] {
				continue
			}
			// Preserve case: library file names are case-sensitive
			// on Linux. Callers lowercase only when comparing
			// against a lowercased lookup map.
			libs[libName] = true
		}
		cursor = end + 1
	}
	return libs, nil
}

// designerComponentIconName resolves the icon name a migrated
// @DesignerComponent would declare: a leading aiwebres/ is the
// asset-directory marker, anything else is the name as declared.
// "" means the metadata names no icon at all — the caller must
// omit iconName, never invent "icon.png" (B8R6-03).
func designerComponentIconName(meta ComponentMetadata) string {
	return strings.TrimPrefix(meta.IconName, "aiwebres/")
}

// iconAssetExists reports whether the icon the metadata names is
// among the assets extracted into assetsDir. An empty assetsDir
// means "no asset information" and counts as absent — declaring
// an icon that may not exist is the bug (B8R6-03), so the safe
// answer is to omit it. A directory at the icon path is absent
// too. The basename is tried as well: an icon declared with a
// directory prefix the extraction flattened still resolves.
func iconAssetExists(assetsDir, icon string) bool {
	if assetsDir == "" || icon == "" {
		return false
	}
	for _, cand := range []string{icon, filepath.Base(icon)} {
		if fi, err := os.Stat(filepath.Join(assetsDir, filepath.FromSlash(cand))); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

// BuildDesignerComponentString creates the @DesignerComponent annotation block
func BuildDesignerComponentString(meta ComponentMetadata, assetsDir string) string {
	// Only a LEADING aiwebres/ is the asset directory marker;
	// ReplaceAll also cut it out of the middle of a name
	// ("myaiwebres/icon.png" became "myicon.png").
	//
	// B8R6-03 (the Rush rule, M8R4-02, for template/AI2): the
	// annotation names an icon only when the file it names is
	// among the extracted assets. The old code always emitted
	// iconName — defaulting an empty meta.IconName to "icon.png"
	// — so a migrated project with no icon file reported success
	// and then failed its first build naming the missing icon.
	// An empty meta.IconName omits the member instead of
	// inventing one, and a named-but-absent icon omits it too.
	icon := designerComponentIconName(meta)
	desc := EscapeJavaString(meta.HelpString)
	license := EscapeJavaString(meta.LicenseName)
	help := EscapeJavaString(meta.HelpUrl)

	members := []string{
		fmt.Sprintf("version = %d", meta.Version),
		fmt.Sprintf(`versionName = "%s"`, EscapeJavaString(meta.VersionName)),
		fmt.Sprintf(`description = "%s"`, desc),
	}
	if license != "" {
		members = append(members, fmt.Sprintf(`licenseName = "%s"`, license))
	}
	if help != "" {
		members = append(members, fmt.Sprintf(`helpUrl = "%s"`, help))
	}
	if iconAssetExists(assetsDir, icon) {
		members = append(members, fmt.Sprintf(`iconName = "%s"`, EscapeJavaString(icon)))
	}

	return "@DesignerComponent(\n        " + strings.Join(members, ",\n        ") + "\n)"
}

// processMigratedSources walks srcPkgDir recursively and cleans up
// every Java/Kotlin source file. A file whose class name is in compMap
// is a component: its @UsesLibraries are collected, its legacy
// annotations are stripped and @DesignerComponent is injected. Any
// other source file is a helper: its legacy annotations are stripped
// too. The old code read only the direct files of srcPkgDir, so a
// helper in a subpackage kept @UsesLibraries/@UsesPermissions/... —
// annotations that are not in annotations.jar — and the migrated
// project failed to compile. A missing srcPkgDir is not an error
// (the old code skipped it silently); a walk error is.
// distinctPackagePaths returns the distinct package directories
// (slash-joined, in first-seen order) of every component in the
// build infos. A multi-package .aix has components in more than
// one package; processing only buildInfos[0]'s package left the
// others' sources copied but never cleaned up.
func distinctPackagePaths(buildInfos []ComponentBuildInfo) []string {
	seen := make(map[string]bool)
	var paths []string
	for _, info := range buildInfos {
		lastDot := strings.LastIndex(info.Type, ".")
		if lastDot < 0 {
			continue
		}
		p := filepath.Join(strings.Split(info.Type[:lastDot], ".")...)
		if !seen[p] {
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths
}

func processMigratedSources(srcPkgDir string, compMap map[string]ComponentMetadata, assetsDir string) (allUsesLibs map[string]bool, isKotlin bool, err error) {
	allUsesLibs = make(map[string]bool)
	if _, err := os.Stat(srcPkgDir); err != nil {
		return allUsesLibs, false, nil
	}
	err = filepath.WalkDir(srcPkgDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == "aiwebres" {
				return filepath.SkipDir
			}
			return nil
		}
		if !hasExtFold(d.Name(), ".java") && !hasExtFold(d.Name(), ".kt") {
			return nil
		}
		if hasExtFold(d.Name(), ".kt") {
			isKotlin = true
		}

		nameNoExt := strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
		meta, isComponent := compMap[nameNoExt]
		if isComponent {
			// Parse uses libraries
			libs, err := ParseUsesLibraries(path)
			if err == nil {
				for lib := range libs {
					allUsesLibs[lib] = true
				}
			}

			// Strip annotations
			if err := StripLegacyAnnotations(path); err != nil {
				return fmt.Errorf("failed to strip annotations from %s: %v", path, err)
			}

			// Inject DesignerComponent
			designerCompStr := BuildDesignerComponentString(meta, assetsDir)
			// B8R6-03: when the metadata names an icon that never
			// made it into the extracted assets, the annotation
			// above omits iconName (the Rush rule, M8R4-02) —
			// say so with the same "will have no icon" warning
			// Rush prints, instead of reporting success while
			// the migrated project silently has no icon.
			if icon := designerComponentIconName(meta); icon != "" && !iconAssetExists(assetsDir, icon) {
				fmt.Fprintf(os.Stderr, "warning: @DesignerComponent iconName %q not found in the migrated project — the migrated extension will have no icon\n", icon)
			}
			if err := InjectDesignerComponent(path, designerCompStr); err != nil {
				return fmt.Errorf("failed to inject DesignerComponent into %s: %v", path, err)
			}
			return nil
		}

		// Helper file: strip legacy annotations so it compiles.
		if err := StripLegacyAnnotations(path); err != nil {
			return fmt.Errorf("failed to strip annotations from %s: %v", path, err)
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return allUsesLibs, isKotlin, nil
}

// copyTemplateBackup copies the named entries of templateDir (dirs
// or files, relative to templateDir) into
// <templateDir>/<backupName> WITHOUT removing the originals, and
// returns the backup dir. Entries that do not exist are skipped, so
// the caller can list every entry the migration might read or
// overwrite and let the missing ones fall away. A pre-existing
// non-empty backup dir fails loudly instead of merging with a stale
// backup — the migration must never silently mix two projects' files.
//
// The originals are removed separately, by removeTemplateOriginals,
// only after the rollback is armed (see the callers): the old code
// copied and removed one entry at a time inside this function, so
// a copy failure on the second entry left the first already moved
// and the project half-moved with no rollback (D-P2-25/D-P2-36).
// A copy failure here leaves every original in place — the partial
// backup dir is removed and the error says nothing was moved.
func copyTemplateBackup(templateDir, backupName string, entries []string) (string, error) {
	backupDir := filepath.Join(templateDir, backupName)
	if err := checkBackupDirFree(backupDir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(backupDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create %s folder: %v", backupName, err)
	}
	for _, e := range entries {
		src := filepath.Join(templateDir, e)
		fi, err := os.Stat(src)
		if err != nil {
			continue
		}
		dst := filepath.Join(backupDir, e)
		if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
			os.RemoveAll(backupDir)
			return "", fmt.Errorf("failed to back up %s: %v (nothing was moved; the original project is untouched)", e, err)
		}
		if fi.IsDir() {
			if err := CopyDir(src, dst); err != nil {
				os.RemoveAll(backupDir)
				return "", fmt.Errorf("failed to back up directory %s: %v (nothing was moved; the original project is untouched)", e, err)
			}
		} else {
			if err := CopyFile(src, dst); err != nil {
				os.RemoveAll(backupDir)
				return "", fmt.Errorf("failed to back up %s: %v (nothing was moved; the original project is untouched)", e, err)
			}
		}
	}
	return backupDir, nil
}

// removeTemplateOriginals removes the backed-up entries from
// templateDir, after their copies are safely in the backup. It runs
// only under the armed rollback (see the callers): a failure here
// is restored from the complete backup instead of leaving the
// project half-moved.
func removeTemplateOriginals(templateDir string, entries []string) error {
	for _, e := range entries {
		src := filepath.Join(templateDir, e)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := os.RemoveAll(src); err != nil {
			return fmt.Errorf("failed to remove original %s after backup: %v", e, err)
		}
	}
	return nil
}

// rollbackTemplateInPlace undoes an in-place template/AI2 migration
// whose backup phase already succeeded and whose later step failed:
// it removes the partial destination outputs (src/assets/deps), drops
// the scaffold files (restoring any it overwrote from their
// .pre-aixfy.bak copies), copies the backed-up entries back, and
// removes the backup dir. On any restore failure it returns an error
// and leaves the backup dir in place so the author can restore by
// hand. Same shape as rollbackInPlaceMigration, but the backup holds
// the template's own entries (components/src/lib/build.xml/.aix)
// instead of src/assets/deps/out + a yml file.
func rollbackTemplateInPlace(templateDir, backupDir string, backedUp []string, preexisting map[string]bool) error {
	// 1. Remove the partial dest outputs.
	for _, d := range []string{"src", "assets", "deps"} {
		if err := os.RemoveAll(filepath.Join(templateDir, d)); err != nil {
			return fmt.Errorf("rollback: failed to remove partial %s: %v", d, err)
		}
	}
	for _, f := range migrateScaffoldRootFiles {
		if err := restoreScaffoldedFile(filepath.Join(templateDir, f), preexisting[f]); err != nil {
			return err
		}
	}
	if err := rollbackIdeaDir(filepath.Join(templateDir, ".idea"), preexisting); err != nil {
		return err
	}
	// 2. Copy the backup contents back.
	for _, e := range backedUp {
		src := filepath.Join(backupDir, e)
		fi, err := os.Stat(src)
		if err != nil {
			continue
		}
		dst := filepath.Join(templateDir, e)
		if fi.IsDir() {
			if err := CopyDir(src, dst); err != nil {
				return fmt.Errorf("rollback: failed to restore %s from backup: %v", e, err)
			}
		} else {
			if err := CopyFile(src, dst); err != nil {
				return fmt.Errorf("rollback: failed to restore %s from backup: %v", e, err)
			}
		}
	}
	// 3. Remove the backup dir.
	if err := os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("rollback: failed to remove backup dir %s: %v", backupDir, err)
	}
	return nil
}

// MigrateTemplateLegacy migrates a legacy template project to the AIXFY layout
func MigrateTemplateLegacy(buildXmlPath, extensionAixPath string, inPlace bool, minSdkOverride int, cwd string, providedJars, providedSources []string) (destProjectDir string, err error) {
	// On failure, remove the half-migrated destination instead of
	// leaving a broken project behind. The path is kept in a
	// separate local: every error return is `return "", ...`, which
	// blanks the named destProjectDir before deferred calls run, so
	// the deferred cleanup used to remove nothing at all.
	createdDest := false
	destToClean := ""
	defer func() {
		if err != nil && createdDest {
			os.RemoveAll(destToClean)
		}
	}()
	// 1. Read aix metadata
	components, buildInfos, err := ReadAixMetadata(extensionAixPath)
	if err != nil {
		return "", fmt.Errorf("failed to parse AIX metadata: %v", err)
	}

	if len(components) == 0 {
		return "", fmt.Errorf("no components found in AIX")
	}

	// 2. Determine target project directory name (using first component name)
	projectName := components[0].Name
	if strings.ContainsAny(projectName, `/\`) || projectName == "" || projectName == "." || projectName == ".." {
		return "", fmt.Errorf("invalid component name %q in .aix metadata", projectName)
	}
	// The template dir (absolute: buildXmlPath may be relative).
	absBuildXml, err := filepath.Abs(buildXmlPath)
	if err != nil {
		absBuildXml = buildXmlPath
	}
	templateDir := filepath.Dir(absBuildXml)
	absAix, _ := filepath.Abs(extensionAixPath)
	aixInside := filepath.Dir(absAix) == templateDir
	// The root the migration reads sources and libraries from: the
	// template dir out of place, the backup dir in place (the
	// originals were moved there).
	srcRoot := templateDir
	if inPlace {
		// Migrate inside the source dir, like rush/fast: the
		// template dir becomes the project dir, and the legacy
		// entries move into Template-LegacySource first (P1-02).
		// assets/deps are backed up too — the migration creates
		// them, and a rollback that removes them must never delete
		// an original.
		destProjectDir = templateDir
		backedUp := []string{"src", "lib", "assets", "deps", "build.xml"}
		if aixInside {
			backedUp = append(backedUp, filepath.Base(absAix))
		}
		var backupDir string
		backupDir, err = copyTemplateBackup(templateDir, "Template-LegacySource", backedUp)
		if err != nil {
			return "", err
		}
		// The backup is complete: arm the rollback BEFORE removing
		// the originals, so a failure in the removal below — or in
		// any later step — rolls the project back instead of
		// leaving it half-moved (see MigrateFast). The
		// half-migrated-destination cleanup above stays armed
		// but never fires in place (createdDest stays false).
		scaffoldPreexisting := snapshotScaffoldTargets(templateDir)
		defer func() {
			if err != nil {
				if rerr := rollbackTemplateInPlace(templateDir, backupDir, backedUp, scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()
		if err := removeTemplateOriginals(templateDir, backedUp); err != nil {
			return "", err
		}
		srcRoot = backupDir
		if aixInside {
			extensionAixPath = filepath.Join(backupDir, filepath.Base(absAix))
		}
	} else {
		// FV2-01 follow-up: same dest-collision shape as
		// migrate rush/fast — the destination is named after
		// the component, so running from the template dir's
		// parent points it at the source dir itself.
		destProjectDir = outOfPlaceDest(cwd, projectName, templateDir)

		if _, err := os.Stat(destProjectDir); err == nil {
			if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
				return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
			}
		}

		if err := os.MkdirAll(destProjectDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create destination dir: %v", err)
		}
		createdDest = true
		destToClean = destProjectDir
	}

	// 3. Copy src files
	templateSrc := filepath.Join(srcRoot, "src")
	destSrc := filepath.Join(destProjectDir, "src")
	if fi, err := os.Stat(templateSrc); err == nil && fi.IsDir() {
		if err := CopyDir(templateSrc, destSrc); err != nil {
			return "", fmt.Errorf("failed to copy src files: %v", err)
		}
	} else {
		return "", fmt.Errorf("source template does not have a 'src' directory")
	}

	// 4. Extract assets/aiwebres
	destAssets := filepath.Join(destProjectDir, "assets")
	if err := os.MkdirAll(destAssets, 0755); err != nil {
		return "", fmt.Errorf("failed to create assets folder: %v", err)
	}
	if err := ExtractAixAssets(extensionAixPath, destAssets); err != nil {
		// Warn but do not fail: a missing icon/assets must not
		// block the migration, but the user has to know — without
		// this warning the migration reported success while the
		// migrated project silently had no icon or assets.
		fmt.Fprintf(os.Stderr, "warning: failed to extract assets from %s: %v — migrated project will have no icon/assets\n", extensionAixPath, err)
	}

	// 5. Parse components and clean up files. Every distinct
	// package in the .aix is processed, not just buildInfos[0]'s:
	// a multi-package extension used to leave the other packages'
	// sources copied but never processed (no annotation cleanup,
	// no UsesLibs collection, no aiwebres removal).
	compMap := make(map[string]ComponentMetadata)
	for _, comp := range components {
		compMap[comp.Name] = comp
	}

	allUsesLibs := make(map[string]bool)
	isKotlin := false
	for _, packagePath := range distinctPackagePaths(buildInfos) {
		srcPkgDir := filepath.Join(destSrc, packagePath)
		libs, kotlin, err := processMigratedSources(srcPkgDir, compMap, destAssets)
		if err != nil {
			return "", err
		}
		for lib := range libs {
			allUsesLibs[lib] = true
		}
		isKotlin = isKotlin || kotlin

		// Delete template aiwebres if copied
		if err := os.RemoveAll(filepath.Join(srcPkgDir, "aiwebres")); err != nil {
			return "", fmt.Errorf("failed to remove template aiwebres directory: %v", err)
		}
	}

	// 6. Copy dependencies
	templateDeps := filepath.Join(srcRoot, "lib", "deps")
	destDeps := filepath.Join(destProjectDir, "deps")
	if err := os.MkdirAll(destDeps, 0755); err != nil {
		return "", fmt.Errorf("failed to create deps folder: %v", err)
	}
	if fi, err := os.Stat(templateDeps); err == nil && fi.IsDir() {
		if err := CopyDir(templateDeps, destDeps); err != nil {
			return "", fmt.Errorf("failed to copy dependencies: %v", err)
		}
	}

	// 7. Reconstruct AndroidManifest.xml
	if err := GenerateAndroidManifest(buildInfos, destProjectDir); err != nil {
		return "", fmt.Errorf("failed to generate AndroidManifest.xml: %v", err)
	}

	// Determine minSdk. The floor is 7, like Rush/Fast, `aixfy
	// create` and the processor (which coerces to at least 7) —
	// the old floor of 14 silently raised extensions whose .aix
	// declared a lower minimum.
	minSdk := 7
	for _, comp := range components {
		if comp.AndroidMinSdk > minSdk {
			minSdk = comp.AndroidMinSdk
		}
	}
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}

	// Collect dependencies filenames (sorted: allUsesLibs is a map,
	// so ranging over it is nondeterministic and the generated
	// aixfy.yml used to change order on every run).
	var depsList []string
	for lib := range allUsesLibs {
		// Verify if it exists in destDeps
		if _, err := os.Stat(filepath.Join(destDeps, lib)); err == nil {
			depsList = append(depsList, lib)
		} else if _, err := os.Stat(filepath.Join(destDeps, lib+".jar")); err == nil {
			depsList = append(depsList, lib+".jar")
		} else if _, err := os.Stat(filepath.Join(destDeps, lib+".aar")); err == nil {
			depsList = append(depsList, lib+".aar")
		} else {
			// Fallback: list as is
			if hasExtFold(lib, ".jar") || hasExtFold(lib, ".aar") {
				depsList = append(depsList, lib)
			} else {
				depsList = append(depsList, lib+".jar")
			}
		}
	}
	sort.Strings(depsList)

	// 8. Scaffold IDE config files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{"migrated"},
		components[0].VersionName,
		minSdk,
		isKotlin,
		depsList,
		nil,
		providedJars,
		providedSources,
		nil,
		nil,
		nil,
		nil,
		"",
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}

// MigrateTemplateAI2 migrates an AI2 source-style project using the build.xml libraries mapping
func MigrateTemplateAI2(buildXmlPath, extensionAixPath string, inPlace bool, minSdkOverride int, cwd string, providedJars, providedSources []string) (destProjectDir string, err error) {
	// On failure, remove the half-migrated destination instead of
	// leaving a broken project behind. The path is kept in a
	// separate local: every error return is `return "", ...`, which
	// blanks the named destProjectDir before deferred calls run, so
	// the deferred cleanup used to remove nothing at all.
	createdDest := false
	destToClean := ""
	defer func() {
		if err != nil && createdDest {
			os.RemoveAll(destToClean)
		}
	}()
	// 1. Read aix metadata
	components, buildInfos, err := ReadAixMetadata(extensionAixPath)
	if err != nil {
		return "", fmt.Errorf("failed to parse AIX metadata: %v", err)
	}

	if len(components) == 0 {
		return "", fmt.Errorf("no components found in AIX")
	}

	// 2. Determine target project directory name (using first component name)
	projectName := components[0].Name
	if strings.ContainsAny(projectName, `/\`) || projectName == "" || projectName == "." || projectName == ".." {
		return "", fmt.Errorf("invalid component name %q in .aix metadata", projectName)
	}
	// The template dir (absolute: buildXmlPath may be relative).
	absBuildXml, err := filepath.Abs(buildXmlPath)
	if err != nil {
		absBuildXml = buildXmlPath
	}
	templateDir := filepath.Dir(absBuildXml)
	absAix, _ := filepath.Abs(extensionAixPath)
	aixInside := filepath.Dir(absAix) == templateDir
	// The root the migration reads sources and libraries from: the
	// template dir out of place, the backup dir in place (the
	// originals were moved there).
	srcRoot := templateDir
	if inPlace {
		// Migrate inside the source dir, like rush/fast: the
		// template dir becomes the project dir, and the legacy
		// entries move into AI2-LegacySource first (P1-02). lib is
		// backed up only when the components dir exists — that is
		// the only layout where lib lives inside the template dir;
		// otherwise libDir is the parent's lib and stays untouched.
		destProjectDir = templateDir
		backedUp := []string{"components", "src", "assets", "deps", "build.xml"}
		if _, err := os.Stat(filepath.Join(templateDir, "components")); err == nil {
			backedUp = append(backedUp, "lib")
		}
		if aixInside {
			backedUp = append(backedUp, filepath.Base(absAix))
		}
		var backupDir string
		backupDir, err = copyTemplateBackup(templateDir, "AI2-LegacySource", backedUp)
		if err != nil {
			return "", err
		}
		// The backup is complete: arm the rollback BEFORE removing
		// the originals, so a failure in the removal below — or in
		// any later step — rolls the project back instead of
		// leaving it half-moved (see MigrateFast).
		scaffoldPreexisting := snapshotScaffoldTargets(templateDir)
		defer func() {
			if err != nil {
				if rerr := rollbackTemplateInPlace(templateDir, backupDir, backedUp, scaffoldPreexisting); rerr != nil {
					err = fmt.Errorf("%v; rollback failed: %v (originals are in %s — restore them by hand)", err, rerr, backupDir)
				} else {
					err = fmt.Errorf("%v (project restored to its original layout)", err)
				}
			}
		}()
		if err := removeTemplateOriginals(templateDir, backedUp); err != nil {
			return "", err
		}
		srcRoot = backupDir
		// The build.xml copy-mappings parse and the .aix asset
		// extraction below read from the backup now.
		buildXmlPath = filepath.Join(backupDir, "build.xml")
		if aixInside {
			extensionAixPath = filepath.Join(backupDir, filepath.Base(absAix))
		}
	} else {
		// FV2-01 follow-up: same dest-collision shape as
		// migrate rush/fast — the destination is named after
		// the component, so running from the template dir's
		// parent points it at the source dir itself.
		destProjectDir = outOfPlaceDest(cwd, projectName, templateDir)

		if _, err := os.Stat(destProjectDir); err == nil {
			if entries, err := os.ReadDir(destProjectDir); err == nil && len(entries) > 0 {
				return "", fmt.Errorf("destination directory %s already exists and is not empty", destProjectDir)
			}
		}

		if err := os.MkdirAll(destProjectDir, 0755); err != nil {
			return "", fmt.Errorf("failed to create destination dir: %v", err)
		}
		createdDest = true
		destToClean = destProjectDir
	}

	// Determine where components/src or root src is
	var templateSrc string
	var libDir string
	if _, err := os.Stat(filepath.Join(srcRoot, "components")); err == nil {
		templateSrc = filepath.Join(srcRoot, "components", "src")
		libDir = filepath.Join(srcRoot, "lib")
	} else {
		templateSrc = filepath.Join(srcRoot, "src")
		libDir = filepath.Join(filepath.Dir(templateDir), "lib")
	}

	// 3. Copy src files
	destSrc := filepath.Join(destProjectDir, "src")
	if fi, err := os.Stat(templateSrc); err == nil && fi.IsDir() {
		if err := CopyDir(templateSrc, destSrc); err != nil {
			return "", fmt.Errorf("failed to copy src files: %v", err)
		}
	} else {
		return "", fmt.Errorf("source template does not have a 'src' directory at %s", templateSrc)
	}

	// 4. Extract assets/aiwebres
	destAssets := filepath.Join(destProjectDir, "assets")
	if err := os.MkdirAll(destAssets, 0755); err != nil {
		return "", fmt.Errorf("failed to create assets folder: %v", err)
	}
	if err := ExtractAixAssets(extensionAixPath, destAssets); err != nil {
		// Warn but do not fail: a missing icon/assets must not
		// block the migration, but the user has to know — without
		// this warning the migration reported success while the
		// migrated project silently had no icon or assets.
		fmt.Fprintf(os.Stderr, "warning: failed to extract assets from %s: %v — migrated project will have no icon/assets\n", extensionAixPath, err)
	}

	// 5. Parse components and clean up files. Every distinct
	// package in the .aix is processed, not just buildInfos[0]'s:
	// a multi-package extension used to leave the other packages'
	// sources copied but never processed (no annotation cleanup,
	// no UsesLibs collection, no aiwebres removal).
	compMap := make(map[string]ComponentMetadata)
	for _, comp := range components {
		compMap[comp.Name] = comp
	}

	allUsesLibs := make(map[string]bool)
	isKotlin := false
	for _, packagePath := range distinctPackagePaths(buildInfos) {
		srcPkgDir := filepath.Join(destSrc, packagePath)
		libs, kotlin, err := processMigratedSources(srcPkgDir, compMap, destAssets)
		if err != nil {
			return "", err
		}
		for lib := range libs {
			allUsesLibs[lib] = true
		}
		isKotlin = isKotlin || kotlin

		// Delete template aiwebres if copied
		if err := os.RemoveAll(filepath.Join(srcPkgDir, "aiwebres")); err != nil {
			return "", fmt.Errorf("failed to remove template aiwebres directory: %v", err)
		}
	}

	// 6. Copy libraries using build.xml copy mappings
	destDeps := filepath.Join(destProjectDir, "deps")
	if err := os.MkdirAll(destDeps, 0755); err != nil {
		return "", fmt.Errorf("failed to create deps folder: %v", err)
	}

	if len(allUsesLibs) > 0 {
		if _, err := os.Stat(libDir); err != nil {
			return "", fmt.Errorf("lib directory is absent at: %s", libDir)
		}

		buildXmlBytes, err := os.ReadFile(buildXmlPath)
		if err != nil {
			return "", fmt.Errorf("failed to read build.xml: %v", err)
		}

		var antProject AntProject
		if err := xml.Unmarshal(buildXmlBytes, &antProject); err != nil {
			return "", fmt.Errorf("failed to parse build.xml: %v", err)
		}

		// Parse copy mappings inside CopyComponentLibraries target
		copyMap := make(map[string]string)
		for _, target := range antProject.Targets {
			if target.Name == "CopyComponentLibraries" {
				for _, cp := range target.Copies {
					toFileFilename := filepath.Base(strings.ReplaceAll(cp.ToFile, "\\", "/"))
					sourceRelPath := strings.ReplaceAll(cp.File, "\\", "/")
					// Only a LEADING known property is stripped:
					// ReplaceAll also cut it out of the middle of
					// a path. Anything else in ${...} form is an
					// unknown property — reject it here instead of
					// failing later with a misleading "library
					// absent at <path with ${...} in it>".
					sourceRelPath = strings.TrimPrefix(sourceRelPath, "${public.deps.dir}/")
					sourceRelPath = strings.TrimPrefix(sourceRelPath, "${lib.dir}/")
					if strings.Contains(sourceRelPath, "${") {
						return "", fmt.Errorf("copy entry for %q in build.xml uses unknown property in %q (known: ${public.deps.dir}, ${lib.dir})", toFileFilename, cp.File)
					}
					// A `..` segment in the mapped source is a
					// traversal attempt even when Clean collapses
					// it back inside the lib dir (same rule as
					// the asset check in build.go): the build.xml
					// author controls this path, and the copy
					// reads it into the migrated project — a
					// `../secret.jar` used to copy any file the
					// builder could read into deps/.
					for _, seg := range strings.Split(sourceRelPath, "/") {
						if seg == ".." {
							return "", fmt.Errorf("copy entry for %q in build.xml escapes the lib directory: %q contains a \"..\" segment", toFileFilename, cp.File)
						}
					}

					if toFileFilename != "" && sourceRelPath != "" {
						key := strings.ToLower(toFileFilename)
						// Two entries mapping different sources to
						// the same toFile (case-insensitively) used
						// to collapse silently — the last one won
						// and the first library never reached the
						// migrated project.
						if prev, ok := copyMap[key]; ok && prev != sourceRelPath {
							return "", fmt.Errorf("duplicate toFile %q in build.xml CopyComponentLibraries: mapped from both %q and %q", toFileFilename, prev, sourceRelPath)
						}
						copyMap[key] = sourceRelPath
					}
				}
			}
		}

		// Copy mapped libraries. A @UsesLibraries lib with no
		// CopyComponentLibraries mapping used to be silently skipped
		// AND dropped from depsList, so the migration reported
		// success while the built extension missed a library.
		// Fail loudly, naming the unmapped libs.
		var unmapped []string
		for lib := range allUsesLibs {
			var mappedKey string
			if hasExtFold(lib, ".jar") || hasExtFold(lib, ".aar") {
				mappedKey = lib
			} else {
				mappedKey = lib + ".jar" // default fallback
			}

			// copyMap keys are lowercased (build.xml file names are
			// compared case-insensitively); the lib name itself
			// keeps its case for the file system.
			if relPath, ok := copyMap[strings.ToLower(mappedKey)]; ok {
				// Relpath could be split by '/'
				parts := strings.Split(relPath, "/")
				srcLibPath := filepath.Join(append([]string{libDir}, parts...)...)
				destLibPath := filepath.Join(destDeps, mappedKey)

				// Belt and braces for the copy itself: the
				// joined source must stay inside the lib dir
				// and the destination inside deps/, whatever
				// spelling the build.xml or the @UsesLibraries
				// name used (the `..` segment check above
				// rejects the obvious form at parse time; this
				// guards the actual filesystem operation).
				cleanLibDir := filepath.Clean(libDir)
				if cleanSrc := filepath.Clean(srcLibPath); cleanSrc != cleanLibDir && !strings.HasPrefix(cleanSrc, cleanLibDir+string(filepath.Separator)) {
					return "", fmt.Errorf("copy entry for %q in build.xml escapes the lib directory: %q resolves outside %s", mappedKey, relPath, libDir)
				}
				cleanDestDeps := filepath.Clean(destDeps)
				if cleanDst := filepath.Clean(destLibPath); cleanDst != cleanDestDeps && !strings.HasPrefix(cleanDst, cleanDestDeps+string(filepath.Separator)) {
					return "", fmt.Errorf("library %q escapes the deps directory", mappedKey)
				}

				if _, err := os.Stat(srcLibPath); err == nil {
					// A failed copy used to be ignored and the
					// library silently dropped from depsList, so
					// the migration reported success while the
					// built extension missed the library — the
					// exact failure mode the unmapped-lib check
					// above tries to prevent. Fail loudly,
					// naming the library.
					if err := CopyFile(srcLibPath, destLibPath); err != nil {
						return "", fmt.Errorf("failed to copy library %s from %s: %v", mappedKey, srcLibPath, err)
					}
				} else {
					// Check without suffix or search
					return "", fmt.Errorf("library %s mapped from build.xml is absent at: %s", mappedKey, srcLibPath)
				}
			} else {
				unmapped = append(unmapped, lib)
			}
		}
		if len(unmapped) > 0 {
			sort.Strings(unmapped)
			return "", fmt.Errorf("@UsesLibraries libraries with no CopyComponentLibraries mapping in build.xml (not copied, would be missing from the build): %s", strings.Join(unmapped, ", "))
		}
	}

	// 7. Reconstruct AndroidManifest.xml
	if err := GenerateAndroidManifest(buildInfos, destProjectDir); err != nil {
		return "", fmt.Errorf("failed to generate AndroidManifest.xml: %v", err)
	}

	// Determine minSdk. The floor is 7, like Rush/Fast, `aixfy
	// create` and the processor (which coerces to at least 7) —
	// the old floor of 14 silently raised extensions whose .aix
	// declared a lower minimum.
	minSdk := 7
	for _, comp := range components {
		if comp.AndroidMinSdk > minSdk {
			minSdk = comp.AndroidMinSdk
		}
	}
	if minSdkOverride > 0 {
		minSdk = minSdkOverride
	}

	// Collect dependencies filenames (sorted: map order is random).
	var depsList []string
	for lib := range allUsesLibs {
		var mappedKey string
		if hasExtFold(lib, ".jar") || hasExtFold(lib, ".aar") {
			mappedKey = lib
		} else {
			mappedKey = lib + ".jar"
		}
		if _, err := os.Stat(filepath.Join(destDeps, mappedKey)); err == nil {
			depsList = append(depsList, mappedKey)
		}
	}
	sort.Strings(depsList)

	// 8. Scaffold IDE config files
	err = ScaffoldConfigs(
		destProjectDir,
		projectName,
		[]string{"migrated"},
		components[0].VersionName,
		minSdk,
		isKotlin,
		depsList,
		nil,
		providedJars,
		providedSources,
		nil,
		nil,
		nil,
		nil,
		"",
	)
	if err != nil {
		return "", fmt.Errorf("failed to scaffold configuration files: %v", err)
	}

	return destProjectDir, nil
}
