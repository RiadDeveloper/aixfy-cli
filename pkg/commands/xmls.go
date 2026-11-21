package commands

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// XmlFile is one validated `xmls:` entry: the project-relative,
// slash-separated resource path (e.g. "xml/my_layout.xml") and the
// file's contents verbatim.
type XmlFile struct {
	RelPath string
	Content string
}

// xmlResPathPattern is MIT's own rule for a custom-XML path, copied
// from XmlConfig.createXmls in appinventor-sources
// (buildserver/.../tasks/android/XmlConfig.java): an optional
// resource directory — one of layout, values, drawable, mipmap,
// xml, color, menu, animator, anim, with an optional qualifier
// suffix such as values-v21 — and a file name starting with a
// lowercase letter, containing only letters, digits, '-', '+' and
// '_', ending in .xml. The build server rejects anything else at
// app-build time with "invalid path or name", so the extension
// build rejects it here instead, with the file named.
var xmlResPathPattern = regexp.MustCompile(`^(?:(layout|values|drawable|mipmap|xml|color|menu|animator|anim)[a-zA-Z0-9-+_]*/)?[a-z][a-zA-Z0-9-+_]*\.xml$`)

// ValidateXmls resolves and validates the `xmls:` entries from
// aixfy.yml. Each entry is a path relative to the project directory
// (e.g. "xml/my_layout.xml"); the entry doubles as the Android
// resource path the file is written to at app-build time, so it
// must satisfy MIT's res-path rule above. Every failure names the
// file and the problem — a missing file, a non-.xml file, a
// malformed file, a duplicate, an absolute path, or a path escaping
// the project directory fails the build loudly here, never silently
// skipped. An empty list returns (nil, nil) and changes nothing.
func ValidateXmls(projectDir string, xmls []string) ([]XmlFile, error) {
	if len(xmls) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(xmls))
	out := make([]XmlFile, 0, len(xmls))
	for _, entry := range xmls {
		if entry == "" {
			return nil, fmt.Errorf("xmls: entry must not be empty")
		}
		// Absolute paths: filepath.IsAbs catches the Unix form;
		// also catch a Windows drive letter and a UNC prefix,
		// which IsAbs misses on Linux.
		if filepath.IsAbs(entry) || (len(entry) >= 2 && entry[1] == ':') {
			return nil, fmt.Errorf("xml file %q must be a path relative to the project directory, not absolute", entry)
		}
		// Normalize separators first: a Windows-style `..\x.xml`
		// is a traversal on Windows even though `\` is a legal
		// filename character on Linux, and this tool builds for
		// Windows too.
		rel := filepath.ToSlash(filepath.Clean(strings.ReplaceAll(entry, "\\", "/")))
		if strings.HasPrefix(rel, "/") {
			return nil, fmt.Errorf("xml file %q must be a path relative to the project directory, not absolute", entry)
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, fmt.Errorf("xml file %q escapes the project directory", entry)
		}
		if seen[rel] {
			return nil, fmt.Errorf("xml file %q is listed more than once in xmls", entry)
		}
		seen[rel] = true
		if !strings.HasSuffix(rel, ".xml") {
			return nil, fmt.Errorf("xml file %q must end in .xml", entry)
		}
		if !xmlResPathPattern.MatchString(rel) {
			return nil, fmt.Errorf("xml file %q is not a valid Android resource path: the directory must be one of layout, values, drawable, mipmap, xml, color, menu, animator, anim (with an optional qualifier such as values-v21), and the file name must start with a lowercase letter and contain only letters, digits, '-', '+' and '_'", entry)
		}
		abs := filepath.Join(projectDir, filepath.FromSlash(rel))
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("xml file %q does not exist", entry)
		}
		if info.IsDir() {
			return nil, fmt.Errorf("xml file %q is a directory, not a file", entry)
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			return nil, fmt.Errorf("xml file %q cannot be read: %v", entry, err)
		}
		if err := checkWellFormedXML(data); err != nil {
			return nil, fmt.Errorf("xml file %q is not well-formed XML: %v", entry, err)
		}
		out = append(out, XmlFile{RelPath: rel, Content: string(data)})
	}
	return out, nil
}

// checkWellFormedXML rejects anything that is not a single-rooted,
// well-formed XML document: unclosed or mismatched tags, a second
// root element, an empty file, or a file with no root element.
func checkWellFormedXML(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(data))
	depth := 0
	roots := 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if roots == 0 {
				return fmt.Errorf("no root element")
			}
			if roots > 1 {
				return fmt.Errorf("multiple root elements")
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
}

// XmlsBuildInfoStrings renders validated entries the way MIT's
// ComponentProcessor renders @UsesXmls (ComponentProcessor.java,
// xmlElementToString): one "dir/name:content" string per file, in
// listed order. The build server splits each string on the first
// ':' and writes the content to res/<dir>/<name> — so the content,
// not just the name, travels inside component_build_infos.json.
func XmlsBuildInfoStrings(entries []XmlFile) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.RelPath+":"+e.Content)
	}
	return out
}
